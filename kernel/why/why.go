// Package why 是回放读模型（设计 §15.1、§15.3）：按 Event 回放一个事项或一次运行的来龙去脉，
// 含授权依据与被拒绝的命令。只读；正文（reason、payload、evidence）按凭据级别裁剪，
// 信封与授权依据对所有级别可见。Web 事项详情的时间线与 `apa why` 是同一份数据。
package why

import (
	"encoding/json"
	"sort"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/judgment/record"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Request 是一次回放。ID 是事项 id 或运行 id（即 Event 的 object）。
type Request struct {
	Actor domain.Actor
	Level authz.Level
	ID    string
}

// Step 是时间线上的一条 Event。Redacted 为真表示该条有内容因凭据级别被裁掉；
// Tombstone 为真表示内容已被物理删除抹除（与凭据无关）。
type Step struct {
	Seq         int64           `json:"seq"`
	Type        string          `json:"type"`
	Object      string          `json:"object"`
	Actor       domain.Actor    `json:"actor"`
	At          string          `json:"at"`
	ChainDepth  int             `json:"chain_depth"`
	Basis       *domain.Basis   `json:"basis,omitempty"`
	ResolvedVia string          `json:"resolved_via,omitempty"`
	Grant       string          `json:"grant,omitempty"`       // 依据授权单写入时的授权单 id，属授权依据，各级可见
	Imported    string          `json:"imported,omitempty"`    // 导入批次 id，只有导入事件才有；信封字段，各级可见
	RecordedAt  string          `json:"recorded_at,omitempty"` // 导入事件实际写入账本的时刻
	Reason      string          `json:"reason,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	// Precision and Material are lifted out of the payload when the payload is left out (OmitPayloads): the only
	// payload fields the processing trail shows by default (day-only imported changes, material sent to a model).
	Precision string          `json:"precision,omitempty"`
	Material  json.RawMessage `json:"material,omitempty"`
	Evidence  string          `json:"evidence,omitempty"`
	Redacted  bool            `json:"redacted,omitempty"`
	Tombstone bool            `json:"tombstone,omitempty"`
	// Judgment 是这条 Event 用到的判断（载荷带 judgment 字段，§8.6）：记录在就逐级展开，
	// 过了保留期只剩 Event 载荷里的结论。结论与逐级过程不含资料正文，所以各凭据级别都可见。
	Judgment *Judgment `json:"judgment,omitempty"`
}

// OmitPayloads drops the event payloads from steps, keeping precision and material (see Step). Replays and trails
// leave payloads out unless asked for (they are most of the response and the default views do not show them).
func OmitPayloads(steps []Step) {
	for i := range steps {
		s := &steps[i]
		if len(s.Payload) == 0 {
			continue
		}
		var p struct {
			Precision string          `json:"precision"`
			Material  json.RawMessage `json:"material"`
		}
		if json.Unmarshal(s.Payload, &p) == nil {
			s.Precision = p.Precision
			if len(p.Material) > 0 && string(p.Material) != "null" {
				s.Material = p.Material
			}
		}
		s.Payload = nil
	}
}

// OmitTracePayloads applies OmitPayloads to every step of a trail, its origins included.
func OmitTracePayloads(t *Trace) {
	for i := range t.Entries {
		OmitPayloads(t.Entries[i].Steps)
	}
	for i := range t.Origins {
		OmitTracePayloads(&t.Origins[i])
	}
}

// Judgment 是回放里的"判断"一行。Record 为空表示判断记录已过保留期（Expired），Answer 与 DecidedBy 取自命令 Event 的载荷。
type Judgment struct {
	ID        string         `json:"id"`
	Answer    string         `json:"answer,omitempty"`
	DecidedBy string         `json:"decided_by,omitempty"`
	Expired   bool           `json:"expired,omitempty"`
	Record    *record.Record `json:"record,omitempty"`
}

// Timeline 是回放结果。
type Timeline struct {
	ID    string `json:"id"`
	Steps []Step `json:"steps"`
	// Alerts 是来源事件命中数值条件规则的回放（§3.12）：规则、条件、上一次与本次取值、产出的投递及其当前状态。
	// 只含规则 id、条件文本、数值和投递的状态，不含来源正文，各凭据级别都可见。
	Alerts []Alert `json:"alerts,omitempty"`
}

// Alert 是一次处置里命中的数值条件。Conditions 是 [{condition, previous?, current}]，由处置命令的载荷原样取出。
type Alert struct {
	Rule        string          `json:"rule"`
	Disposition string          `json:"disposition"`
	Conditions  json.RawMessage `json:"conditions"`
	Delivery    *DeliveryRef    `json:"delivery,omitempty"`
}

// StateHeld 是尚未成为投递、被静默或合并窗口暂存的提醒在回放里的状态。
const StateHeld = "held"

// DeliveryRef 是回放里的一条投递：id 与它此刻的状态。
type DeliveryRef struct {
	ID         string `json:"id"`
	Class      string `json:"class"`
	Route      string `json:"route"`
	State      string `json:"state"`
	Suppressed string `json:"suppressed,omitempty"`
}

// evDisposed 是入站处置的 Event 类型（kernel/inbound.EvDisposed）；本包不依赖入站，字面值在此对齐。
const evDisposed = "inbound.disposed"

// content 是各凭据级别可见的正文字段。Evidence 是本人原话与会话引用，只给 Web 与 delegate。
type content struct{ reason, payload, evidence bool }

func visible(l authz.Level) content {
	switch l {
	case authz.LevelWeb, authz.LevelDelegate:
		return content{true, true, true}
	case authz.LevelWorker:
		return content{true, true, false}
	}
	return content{} // observer：只有信封与授权依据
}

// Replay 在 tx 内读取 r.ID 的全部 Event 并按 r.Level 裁剪。无 Event 返回 not_found。
func Replay(tx *store.Tx, p policy.Policy, r Request) (Timeline, error) {
	if r.ID == "" {
		return Timeline{}, domain.NewError(domain.CodeInvalidRequest, "id is empty", "pass an item or run id")
	}
	if d := authz.CanRead(authz.Request{Actor: r.Actor, Level: r.Level, Object: authz.Object{ID: r.ID}}); d.Err != nil {
		return Timeline{}, d.Err
	}
	tl := Timeline{ID: r.ID, Steps: []Step{}}
	entries, err := eventlog.ReadObject(tx, r.ID)
	if err != nil {
		return Timeline{}, err
	}
	// 建议事项自己的 Event 没有判断：把建出它的入站处置并进时间线，判断一行才跟着事项走（§15.1）。
	disposed, err := eventlog.ReadDisposedFor(tx, r.ID)
	if err != nil {
		return Timeline{}, err
	}
	entries = append(entries, disposed...)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Event.Seq < entries[j].Event.Seq })
	if len(entries) == 0 {
		return Timeline{}, domain.NewError(domain.CodeNotFound, "no events for this id", "check the id")
	}
	for _, en := range entries {
		st := StepOf(en, r.Level)
		if st.Judgment, err = judgmentOf(tx, en); err != nil {
			return Timeline{}, err
		}
		tl.Steps = append(tl.Steps, st)
		if en.Event.Type == evDisposed && !en.Tombstone {
			a, err := alertOf(tx, en)
			if err != nil {
				return Timeline{}, err
			}
			if a != nil {
				tl.Alerts = append(tl.Alerts, *a)
			}
		}
	}
	return tl, nil
}

// alertOf 取处置载荷里的数值条件与产出的投递；载荷没有条件（不是数值条件规则的处置）返回 nil。
func alertOf(tx *store.Tx, en eventlog.Entry) (*Alert, error) {
	var p struct {
		Rule        string          `json:"rule"`
		Disposition string          `json:"disposition"`
		Conditions  json.RawMessage `json:"conditions"`
		Delivery    string          `json:"delivery"`
	}
	if json.Unmarshal(en.Event.Payload, &p) != nil || len(p.Conditions) == 0 {
		return nil, nil
	}
	a := &Alert{Rule: p.Rule, Disposition: p.Disposition, Conditions: p.Conditions}
	if p.Delivery != "" {
		d, err := delivery.New(delivery.Options{}).Get(tx, p.Delivery)
		if e, ok := err.(*domain.Error); ok && e.Code == domain.CodeNotFound {
			// 提醒还被触达的静默或合并窗口拦着，没成为投递：如实写“暂存”，不让整个回放失败。
			a.Delivery = &DeliveryRef{ID: p.Delivery, State: StateHeld}
			return a, nil
		}
		if err != nil {
			return nil, err
		}
		a.Delivery = &DeliveryRef{ID: d.ID, Class: string(d.Class), Route: d.Route, State: string(d.State), Suppressed: d.Suppressed}
	}
	return a, nil
}

// judgmentOf 展开 Event 载荷里的 judgment 引用；载荷不是对象、没有该字段或已被墓碑抹除都返回 nil。
// v0.1 的 run.finished（category: judge）没有这个字段，原样作为普通 Event 显示。
func judgmentOf(tx *store.Tx, en eventlog.Entry) (*Judgment, error) {
	if en.Tombstone || len(en.Event.Payload) == 0 {
		return nil, nil
	}
	var ref record.Ref
	if json.Unmarshal(en.Event.Payload, &ref) != nil || ref.Judgment == "" {
		return nil, nil
	}
	rec, err := record.Get(tx, ref.Judgment)
	if err == nil {
		return &Judgment{ID: rec.ID, Answer: rec.Answer, DecidedBy: rec.DecidedBy, Record: &rec}, nil
	}
	if e, ok := err.(*domain.Error); ok && e.Code == domain.CodeNotFound {
		return &Judgment{ID: ref.Judgment, Answer: ref.Answer, DecidedBy: ref.DecidedBy, Expired: true}, nil
	}
	return nil, err
}

// StepOf 把一条 Event 按凭据级别裁剪成 Step；回放与审计共用，保证两处裁剪一致。
func StepOf(en eventlog.Entry, l authz.Level) Step {
	e, vis := en.Event, visible(l)
	s := Step{Seq: e.Seq, Type: e.Type, Object: e.Object, Actor: e.Actor, At: e.At.Format("2006-01-02T15:04:05.999999999Z07:00"),
		ChainDepth: e.ChainDepth, Basis: e.Basis, ResolvedVia: e.ResolvedVia, Grant: e.Grant, Imported: e.Imported, Tombstone: en.Tombstone}
	if !e.RecordedAt.IsZero() {
		s.RecordedAt = e.RecordedAt.Format("2006-01-02T15:04:05.999999999Z07:00")
	}
	if vis.reason {
		s.Reason = e.Reason
	}
	if vis.payload {
		s.Payload = e.Payload
	}
	if vis.evidence {
		s.Evidence = e.Evidence
	}
	s.Redacted = !en.Tombstone && ((e.Reason != "" && !vis.reason) || (len(e.Payload) > 0 && string(e.Payload) != "null" && !vis.payload) || (e.Evidence != "" && !vis.evidence))
	return s
}

// AuditRequest 是一次审计查询（§15.3）：按操作者、对象、类型筛选全量 Event（含被拒绝的命令）。
type AuditRequest struct {
	Actor  domain.Actor
	Level  authz.Level
	Filter eventlog.Filter
	After  int64 // 升序翻页游标：只要序号大于它的
	Before int64 // 降序翻页游标：只要序号小于它的；0 表示从最新开始
	Desc   bool  // 最新的在前；与 After 互斥
	Limit  int
}

// MaxAuditLimit 是单页上限。
const MaxAuditLimit = 500

// Audit 返回满足条件的 Event 页，默认按序号升序，Desc 时降序（最新在前），内容按 r.Level 裁剪。Limit 为 0 用 100。
func Audit(tx *store.Tx, p policy.Policy, r AuditRequest) ([]Step, error) {
	if r.Limit < 0 || r.Limit > MaxAuditLimit || r.After < 0 || r.Before < 0 || (r.Desc && r.After != 0) || (!r.Desc && r.Before != 0) {
		return nil, domain.NewError(domain.CodeInvalidRequest, "after, before or limit is out of range", "use after with ascending order, before with order=desc, and 1 <= limit <= 500")
	}
	if r.Limit == 0 {
		r.Limit = 100
	}
	if d := authz.CanRead(authz.Request{Actor: r.Actor, Level: r.Level}); d.Err != nil {
		return nil, d.Err
	}
	steps := []Step{}
	for len(steps) < r.Limit {
		var entries []eventlog.Entry
		var err error
		if r.Desc {
			entries, err = eventlog.QueryBefore(tx, r.Filter, r.Before, r.Limit)
		} else {
			entries, err = eventlog.Query(tx, r.Filter, r.After, r.Limit)
		}
		if err != nil {
			return nil, err
		}
		for _, en := range entries {
			r.After, r.Before = en.Event.Seq, en.Event.Seq
			steps = append(steps, StepOf(en, r.Level))
		}
		if len(entries) < r.Limit {
			break
		}
	}
	return steps[:min(len(steps), r.Limit)], nil
}
