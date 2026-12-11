// Package followmsg 是跟进消息归属（设计 §9.4）：事项已委派后，PR 评论、群内追问等后续来源事件
// 经关联键回到原事项，交给负责的执行者；同一来源对象的更新写回它建出的事项。两者都不再生成重复事项。
//
//	Intercept       入站流水线在规则与判断之前调用：按关联键挂靠、或不猜并给出关联线索
//	followmsg.attach / ack / handback / release   写命令，状态在来源事件的 attach_state 上
//	Forward         连接模块（apa context）读取：把挂靠消息作为资料转给执行者，并把 pending 推进到 forwarded
//
// attach_state：pending → forwarded → processed；交回转 handed_back，关闭退回转 released，
// 后两者让事件重新进入判断流（disposition 回 pending），且不再被挂靠。
//
//   - 先看 delegation 登记的关联键（回执里的 PR），命中恰好一个"已委派的未关闭事项"就挂靠待转发；
//     关联键都未经委派登记时，再看同一去重域里带同一关联键的来源事件建出的事项（含 proposed），
//     命中恰好一个未关闭的就经 item.update 刷新它，消息直接记为 processed（不转发、不交回、关闭时不退回）。
//     只命中已关闭、或命中多个未关闭事项时不猜，走普通判断流并附线索。
//   - 代码托管对象的键（owner/repo#N）指向全局唯一的对象：本去重域里没有任何命中时，再跨去重域看一次建出事项的来源事件，
//     使通知邮件与平台事件回到同一件事。其他键只在本去重域里比较。
//   - 本人的未委派事项收到后续消息（回音，v0.2.0）：来源规则 on_update 为 attach，或键是本人经 item.relate 登记的
//     而规则没有明说 refresh 时，消息记在事项上（直接 processed，不转发），不改标题与正文；事项在 waiting 且等的是
//     人或外部时，由 system 经 item.transition 转回 open（可撤销，未到期的跟进定时随阶段变更取消）；
//     等时间的 waiting 与 proposed 只挂靠不转阶段。
//   - 上游结束（pr.merged、pr.closed、reminder.completed）挂到仍是 proposed、且来源都指向该对象的建议时，
//     由 system 经 item.transition 转 dropped（可撤销）；已接受的事项不动。
//   - 挂靠本身不拉起运行：本包不起运行、不调模型；挂靠命令继承所挂事项的链路深度，不加一。
//   - 回执确认游标（delegate.report 的 cursor）之前已转发的消息算已处理；游标是消息的落盘序号。
//   - 委派事项进入终态时，未处理（pending、forwarded）的挂靠消息退回判断流，不丢；本人事项关闭不退回。
//   - 转发白名单（§14.6）不在本包：Forward 接受调用方给的过滤函数，被过滤的消息保持原状态、不算已处理。
//
// 来源事件的两列由 sources/runner 拥有，本包只经其 SetAttachState 在命令事务里推进。
package followmsg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/budget"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 命令与审计事件（不在对外稳定的事件类型表里）。
const (
	CmdAttach   = "followmsg.attach"
	CmdAck      = "followmsg.ack"
	CmdHandback = "followmsg.handback"
	CmdRelease  = "followmsg.release"
	// CmdAttachEvent 是面向 Agent 的来源事件挂靠命令（§9.3、§9.4），与 followmsg.attach 共用 AttachInTx 落账逻辑。
	CmdAttachEvent = "inbound.attach_event"

	EvAttached   = "followmsg.attached"
	EvProcessed  = "followmsg.processed"
	EvHandedBack = "followmsg.handed_back"
	EvReleased   = "followmsg.released"
	evDisposed   = "inbound.disposed"

	systemPrinc = "kernel:followmsg"
	// Principal 是本包写事项的内核身份；摘要起草凭它识别"挂靠与来源刷新"，不为它们调模型（挂靠本身不调模型）。
	Principal = systemPrinc
)

var system = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: systemPrinc, Via: domain.ViaSource}, Level: authz.LevelWorker}

// Options 配置 Service。
type Options struct {
	Store *store.Store
	Exec  *command.Executor
	// Owner 是本人的标识，作为命令的 on_behalf_of 归属；缺省 owner。
	Owner string
	// Wake 在有消息退回判断流（交回、关闭）后调用，让入站流水线立即接手（inbound.Service.Process）；可为空。
	Wake func(context.Context) error
	// OnError 接收提交后自动处理失败的错误（OnCommit 回调没有返回值）；可为空。
	OnError func(error)
}

// Service 是跟进消息归属。
type Service struct{ o Options }

// New 返回 Service。Store、Exec 必须给出。
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Exec == nil {
		return nil, errors.New("followmsg: Store and Exec are required")
	}
	if o.Owner == "" {
		o.Owner = "owner"
	}
	return &Service{o: o}, nil
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

func conflict(why, next string) error { return domain.NewError(domain.CodeConflict, why, next) }

func decode(in json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad input: " + err.Error())
	}
	return nil
}

func closed(it domain.Item) bool {
	return it.Phase == domain.PhaseDone || it.Phase == domain.PhaseDropped
}

// live：已委派的未关闭事项，才是挂靠待转发的对象。
func live(it domain.Item) bool { return it.Kind == domain.KindDelegation && !closed(it) }

func notFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}

func unprocessed(a runner.Attachment) bool {
	return a.AttachState == runner.AttachPending || a.AttachState == runner.AttachForwarded
}

// ---- 挂靠 ----

// 命中事项后怎样处理。
type how int

const (
	forward how = iota // 已委派的事项：挂靠待转发给执行者
	refresh            // 来源对象的更新：写回它建出的事项，消息直接 processed
	echo               // 本人的事项收到后续消息（回音）：只记为挂靠消息，消息直接 processed
)

// plan 是一条事件的归属结果。item 为空表示不挂靠，hint 说明为什么不猜（可为空）。
// wakes 为真表示事项在等人或外部，收到回音应由内核转回 open。
type plan struct {
	item  string
	how   how
	wakes bool
	hint  string
}

var shortPR = regexp.MustCompile(`^([\w.-]+/[\w.-]+)#(\d+)$`)

// lookupDelegated 查委派登记的关联键。回执里的 PR 可能登记成地址（…/owner/repo/pull/N），适配器给的是
// owner/repo#N，两种写法指向同一个 PR，所以简写键再按地址后缀查一次；后缀不唯一时不猜。
func lookupDelegated(tx *store.Tx, k string) (string, bool, error) {
	id, ok, err := delegation.Lookup(tx, k)
	if ok || err != nil {
		return id, ok, err
	}
	m := shortPR.FindStringSubmatch(strings.TrimSpace(k))
	if m == nil {
		return "", false, nil
	}
	r, err := tx.Query(`SELECT DISTINCT item FROM delegation_link WHERE ref LIKE ? ESCAPE '\' LIMIT 2`,
		"%/"+likeEscape.Replace(m[1])+"/pull/"+m[2])
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	var ids []string
	for r.Next() {
		var x string
		if err := r.Scan(&x); err != nil {
			return "", false, err
		}
		ids = append(ids, x)
	}
	if err := r.Err(); err != nil || len(ids) != 1 {
		return "", false, err
	}
	return ids[0], true, nil
}

var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// resolve 按关联键找事项（设计 §9.4）：
//  1. 委派登记的关联键（回执里的 PR）或事项上登记的键命中已委派的未关闭事项：forward。
//  2. 关联键都未经委派登记时，看本人的未委派事项：同一去重域里带同一关联键的来源事件建出的事项，
//     以及本人为事项登记的键（去重域一致或登记时未限域）。命中恰好一个未关闭的就挂靠：
//     规则 on_update 为 attach，或键是本人登记的而规则没有明说 refresh，是 echo；否则是 refresh。
//
// 只命中已关闭事项或命中多个未关闭事项时不猜。已删除的事项按不存在处理。
func resolve(tx *store.Tx, ev domain.SourceEvent, onUpdate string) (plan, error) {
	if ev.AttachState == runner.AttachHandedBack || ev.AttachState == runner.AttachReleased {
		return plan{hint: fmt.Sprintf("correlation: message was %s from item %s and is not attached again", ev.AttachState, ev.Item)}, nil
	}
	var open, shut []string
	got := map[string]domain.Item{}
	registered := map[string]bool{} // 本人为事项登记的键命中
	seen := map[string]bool{}
	classify := func(ids []string, ok func(domain.Item) bool) error {
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			it, err := items.Get(tx, id)
			switch {
			case notFound(err):
			case err != nil:
				return err
			case ok(it):
				open = append(open, id)
				got[id] = it
			default:
				shut = append(shut, id)
			}
		}
		return nil
	}
	for _, k := range ev.CorrelationKeys {
		id, ok, err := lookupDelegated(tx, k)
		if err != nil {
			return plan{}, err
		}
		if ok {
			if err := classify([]string{id}, live); err != nil {
				return plan{}, err
			}
		}
		ids, err := items.Correlated(tx, ev.DedupeKey.Domain, k)
		if err != nil {
			return plan{}, err
		}
		var delegated []string
		for _, id := range ids {
			if it, err := items.Get(tx, id); err == nil && it.Kind == domain.KindDelegation {
				delegated = append(delegated, id)
			}
		}
		if err := classify(delegated, live); err != nil {
			return plan{}, err
		}
	}
	mode := forward
	// 关联键已由委派登记的（事项未关闭或已关闭）只按委派语义；都未登记才看本人的事项。
	if len(open)+len(shut) == 0 {
		own := func(it domain.Item) bool { return !closed(it) }
		for _, k := range ev.CorrelationKeys {
			ids, err := runner.Origins(tx, ev.DedupeKey.Domain, k)
			if err != nil {
				return plan{}, err
			}
			if err := classify(ids, own); err != nil {
				return plan{}, err
			}
			ids, err = items.Correlated(tx, ev.DedupeKey.Domain, k)
			if err != nil {
				return plan{}, err
			}
			for _, id := range ids {
				registered[id] = true
			}
			if err := classify(ids, own); err != nil {
				return plan{}, err
			}
		}
		// 本域没有任何命中才跨域，且只认 owner/repo#N：本域的结论（含"只命中已关闭"）不被别的来源改变。
		if len(open)+len(shut) == 0 {
			for _, k := range ev.CorrelationKeys {
				if !shortPR.MatchString(k) {
					continue
				}
				ids, err := runner.Origins(tx, "", k)
				if err != nil {
					return plan{}, err
				}
				if err := classify(ids, own); err != nil {
					return plan{}, err
				}
			}
		}
		mode = refresh
	}
	switch {
	case len(open) == 1:
		id := open[0]
		p := plan{item: id, how: mode}
		if mode == refresh && (onUpdate == "attach" || (registered[id] && onUpdate != "refresh")) {
			p.how = echo
			w := got[id].WaitingOn
			p.wakes = got[id].Phase == domain.PhaseWaiting && w != nil && (w.Kind == domain.WaitingHuman || w.Kind == domain.WaitingExternal)
		} else if mode == refresh && !registered[id] && !builtIn(tx, got[id], ev.DedupeKey.Domain) {
			p.how = echo // 这个对象的事件是按合并键并进别处建出的事项的：只记为挂靠消息，不拿它改那条事项的标题与正文
		}
		return p, nil
	case len(open) > 1:
		return plan{hint: "correlation: matches several open items (" + strings.Join(open, ", ") + "), not guessing"}, nil
	case len(shut) > 0:
		return plan{hint: "correlation: matches only closed items (" + strings.Join(shut, ", ") + "), not reopening"}, nil
	}
	return plan{}, nil
}

// builtIn 判断事项是不是由这个去重域里的来源事件建出的（§9.4 "建出的事项"）。合并键把别的来源的事件并进来时，
// 那条事件指向的是别的来源建出的事项，不是它自己建出的。没记建出它的事件（早期事项）按是处理，与原来一致。
func builtIn(tx *store.Tx, it domain.Item, dom string) bool {
	var x struct {
		SourceEvent string `json:"source_event"`
	}
	if len(it.Ext) == 0 || json.Unmarshal(it.Ext, &x) != nil || x.SourceEvent == "" {
		return true
	}
	ev, err := runner.Event(tx, x.SourceEvent)
	return err == nil && ev.DedupeKey.Domain == dom
}

// Attaches 只读预判 Intercept 会不会把事件挂靠到原事项（不写任何东西）；出错按不挂靠处理。
// When it would not attach, hint is the correlation hint Intercept would return.
func (s *Service) Attaches(ctx context.Context, ev domain.SourceEvent, onUpdate string) (bool, string) {
	var p plan
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { p, err = resolve(tx, ev, onUpdate); return }); err != nil {
		return false, ""
	}
	return p.item != "", p.hint
}

// Intercept 满足 inbound.Intercept。
func (s *Service) Intercept(ctx context.Context, ev domain.SourceEvent, onUpdate string) (bool, string, error) {
	var p plan
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { p, err = resolve(tx, ev, onUpdate); return }); err != nil {
		return false, "", err
	}
	if p.item == "" {
		return false, p.hint, nil
	}
	if p.wakes { // an item governed by an active flow keeps its phase: the attached event is the flow engine's fact signal (§9.4)
		if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
			_, governed, err := items.ActiveFlowAncestor(tx, p.item)
			p.wakes = !governed
			return err
		}); err != nil {
			return false, "", err
		}
	}
	// 先写事项、后记消息：中途失败时消息仍是 pending，下一轮重做；两条写入各有幂等键，不会重复。
	switch {
	case p.how == refresh:
		if err := s.refresh(ctx, p.item, ev); err != nil {
			return false, "", err
		}
	case p.wakes:
		if err := s.wake(ctx, p.item, ev); err != nil {
			return false, "", err
		}
	}
	in, _ := json.Marshal(attachIn{Event: ev.ID, Item: p.item, Applied: p.how != forward, Echo: p.how == echo})
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: CmdAttach, Input: in, IdemKey: "followmsg:attach:" + ev.ID,
		Chain: command.Chain{Mode: command.ChainKeep, From: p.item}, Owner: s.o.Owner})
	if err != nil {
		return false, "", err
	}
	if upstreamEnded[ev.Type] { // 挂靠已落账：关单失败只上报，不让事件重走流水线
		err = s.dropEnded(ctx, p.item, ev)
	}
	return true, "", err
}

// upstreamEnded 是表示上游对象已经结束的事件类型（§9.4）。
var upstreamEnded = map[string]bool{"pr.merged": true, "pr.closed": true, "reminder.completed": true}

// dropEnded 关掉上游已结束的建议：只动仍是 proposed、且名下每条来源事件都指向这个上游对象的事项
// （并进了别的事的建议留给本人）。带读到的版本号写入，本人刚接受的不会被关掉。
func (s *Service) dropEnded(ctx context.Context, item string, ev domain.SourceEvent) error {
	var (
		only    bool
		version int64
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if err != nil || it.Phase != domain.PhaseProposed || it.Proposal == nil {
			return err
		}
		for _, id := range it.Proposal.Sources {
			src, err := runner.Event(tx, id)
			if notFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(src.CorrelationKeys, func(k string) bool { return slices.Contains(ev.CorrelationKeys, k) }) {
				return nil
			}
		}
		only = true
		version, err = command.Version(tx, item)
		return err
	}); err != nil || !only {
		return err
	}
	in, _ := json.Marshal(map[string]string{"id": item, "to": string(domain.PhaseDropped),
		"reason": domain.T("上游已结束：来源事件 "+ev.ID+"（"+ev.Type+"）", "upstream ended: source event "+ev.ID+" ("+ev.Type+")")})
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: s.onBehalf(), Command: "item.transition", Input: in, IdemKey: "followmsg:ended:" + ev.ID,
		ExpectVersion: &version, Chain: command.Chain{Mode: command.ChainKeep, From: item}, Owner: s.o.Owner})
	return err
}

// onBehalf 是内核代本人写事项的身份：这些事项没有执行者，写入以本人登记该来源或该键为依据（同入站规则的自动接受）。
func (s *Service) onBehalf() command.Trusted {
	return command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: systemPrinc, Via: domain.ViaSource, OnBehalfOf: s.o.Owner}, Level: authz.LevelDelegate}
}

// wake：等回音的事项收到回音，转回 open。这是规则性的转移，操作者为 system，可经 item.revert 撤销；
// 离开 waiting 时未到期的跟进定时由主动服务随阶段变更取消。
func (s *Service) wake(ctx context.Context, item string, ev domain.SourceEvent) error {
	in, _ := json.Marshal(map[string]string{"id": item, "to": string(domain.PhaseOpen),
		"reason": domain.T(EchoReasonPrefix+"：来源事件 "+ev.ID+"（"+ev.Type+"）", EchoReasonPrefixEn+": source event "+ev.ID+" ("+ev.Type+")")})
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: s.onBehalf(), Command: "item.transition", Input: in, IdemKey: "followmsg:echo:" + ev.ID,
		Chain: command.Chain{Mode: command.ChainKeep, From: item}, Owner: s.o.Owner})
	return err
}

// refresh 用同一来源对象的新事件刷新它建出的事项：只写对象自己的规范化字段（标题、摘要、正文文本）里非空的，
// 都为空时不写。关于对象的消息（评论、评审）由规则声明 on_update: attach，走 echo，不到这里（§9.4）。
// 每个字段都只在“仍等于来源给过的值”时刷新：本人或 Agent 改过的不覆盖（§9.4）；时间靠溯源标记判断（§9.3）。
// 这些事项没有执行者，写入以本人登记该来源为依据，代本人执行（同入站规则的自动接受）。
func (s *Service) refresh(ctx context.Context, item string, ev domain.SourceEvent) error {
	var (
		it    domain.Item
		prior []domain.SourceEvent
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		if it, err = items.Get(tx, item); err != nil {
			return err
		}
		var x struct {
			SourceEvent string `json:"source_event"`
		}
		_ = json.Unmarshal(it.Ext, &x) // 没记建出它的事件时只看名下事件
		var also []string
		if x.SourceEvent != "" {
			also = []string{x.SourceEvent}
		}
		prior, err = runner.Held(tx, item, also)
		return err
	}); err != nil {
		return err
	}
	patch := map[string]string{"id": item, "reason": "source object updated by " + ev.Type + " " + ev.ID}
	next := fields(ev)
	for k, cur := range map[string]string{"title": it.Title, "summary": it.Summary, "body": it.Body} {
		fromSource := slices.ContainsFunc(prior, func(p domain.SourceEvent) bool {
			// 只认同一来源对象的事件：并进这条建议的别的来源给的值不算。
			return p.ID != ev.ID && sameObject(p, ev) && strings.TrimSpace(fields(p)[k]) == strings.TrimSpace(cur)
		})
		if next[k] != "" && fromSource {
			patch[k] = next[k]
		}
	}
	if err := s.refreshTimes(ctx, it, ev, patch); err != nil {
		return err
	}
	if len(patch) == 2 {
		return nil
	}
	in, _ := json.Marshal(patch)
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: s.onBehalf(), Command: "item.update", Input: in, IdemKey: "followmsg:update:" + ev.ID,
		Chain: command.Chain{Mode: command.ChainKeep, From: item}, Owner: s.o.Owner})
	return err
}

// fields 是来源事件写进事项的规范化字段，与建出建议时的取法一致（标题缺省取事件类型）。
func fields(ev domain.SourceEvent) map[string]string {
	title := ev.Subject
	if title == "" {
		title = ev.Type
	}
	return map[string]string{"title": title, "summary": ev.Summary, "body": budget.ProposalBody(ev.Detail, ev.ID)}
}

func sameObject(a, b domain.SourceEvent) bool {
	return a.DedupeKey.Domain == b.DedupeKey.Domain &&
		slices.ContainsFunc(a.CorrelationKeys, func(k string) bool { return slices.Contains(b.CorrelationKeys, k) })
}

// refreshTimes 把来源事件的新结构化时间写进 patch：截止与计划日期各自判断，只在当前值仍是上次来源给的值时改写，
// 并同步记下来源这次给的值；没有来源溯源标记的（模型推断、本人手改）不改（§9.2、§9.3）。
func (s *Service) refreshTimes(ctx context.Context, it domain.Item, ev domain.SourceEvent, patch map[string]string) error {
	st := ev.Schedule(time.Local)
	if len(st.From) == 0 {
		return nil
	}
	ext := map[string]string{}
	if len(it.Ext) > 0 {
		_ = json.Unmarshal(it.Ext, &ext) // 不是平铺字符串时按没有溯源标记处理，只补来源给的时间
	}
	changed := false
	if st.Deadline != nil {
		went := st.Deadline.In(time.Local).Format(time.RFC3339)
		if cur := it.Deadline; cur != nil && ext["source_deadline"] != "" && cur.In(time.Local).Format(time.RFC3339) == ext["source_deadline"] {
			patch["deadline"] = went
			ext["source_deadline"], changed = went, true
		}
	}
	if st.PlannedFor != "" && ext["source_planned_for"] != "" && it.PlannedFor == ext["source_planned_for"] && it.PlannedSlot == ext["source_planned_slot"] {
		patch["planned_for"], patch["planned_slot"] = st.PlannedFor, st.Slot
		ext["source_planned_for"], ext["source_planned_slot"], changed = st.PlannedFor, st.Slot, true
	}
	if changed {
		b, err := json.Marshal(ext)
		if err != nil {
			return err
		}
		patch["ext"] = string(b)
	}
	return nil
}

type attachIn struct {
	Event string `json:"event"`
	Item  string `json:"item"`
	// Applied 表示这是同一来源对象的更新（已写回事项）或本人事项收到的回音（已记在事项上）：消息直接记为 processed。
	Applied bool `json:"applied,omitempty"`
	// Echo 表示本人事项收到回音；事项仍是 proposed 时，回音来源记入 proposal.sources（§9.4）。
	Echo bool `json:"echo,omitempty"`
}

type ackIn struct {
	Item   string `json:"item"`
	Cursor int64  `json:"cursor"`
}

type handbackIn struct {
	Message string `json:"message"`
	Reason  string `json:"reason"`
}

type releaseIn struct {
	Item string `json:"item"`
}

// Register 登记本模块的命令，并订阅提交后的两件事：回执带游标就确认，事项关闭就退回未处理消息。
func (s *Service) Register(x *command.Executor) error {
	for _, sp := range []command.Spec{attach(), attachEvent(), ack(), handback(), release()} {
		if err := x.Register(sp); err != nil {
			return err
		}
	}
	x.OnCommit(func(c command.Commit) {
		if err := s.after(context.Background(), c); err != nil && s.o.OnError != nil {
			s.o.OnError(err)
		}
	})
	return nil
}

// closers 是可能让事项进入终态的命令（同 delegation 的 settlers，加回执）。
var closers = []string{"item.transition", "decision.answer", "item.revert", "delegate.report"}

func (s *Service) after(ctx context.Context, c command.Commit) error {
	switch {
	case c.Command == CmdHandback || c.Command == CmdRelease:
		if s.o.Wake != nil {
			return s.o.Wake(ctx)
		}
		return nil
	case !slices.Contains(closers, c.Command) || c.Object == "":
		return nil
	}
	var (
		cursor string
		shut   bool
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, c.Object)
		if err != nil {
			if de := (*domain.Error)(nil); errors.As(err, &de) && de.Code == domain.CodeNotFound {
				return nil
			}
			return err
		}
		if c.Command == "delegate.report" && it.Kind == domain.KindDelegation {
			rs, err := delegation.Reports(tx, it.ID)
			if err != nil {
				return err
			}
			if len(rs) > 0 {
				cursor = rs[len(rs)-1].Cursor
			}
		}
		// 只有委派事项的未处理消息要退回：本人事项上的挂靠消息没有执行者等着接手，关单后原样留在事项上。
		if closed(it) && it.Kind == domain.KindDelegation {
			as, err := runner.Attachments(tx, it.ID)
			shut = slices.ContainsFunc(as, unprocessed)
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	var errs []error
	if strings.TrimSpace(cursor) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(cursor), 10, 64)
		if err != nil || n < 0 {
			errs = append(errs, fmt.Errorf("followmsg: report cursor %q on %s is not a message cursor", cursor, c.Object))
		} else {
			errs = append(errs, s.do(ctx, CmdAck, c.Object, ackIn{Item: c.Object, Cursor: n}))
		}
	}
	if shut {
		errs = append(errs, s.do(ctx, CmdRelease, c.Object, releaseIn{Item: c.Object}))
	}
	return errors.Join(errs...)
}

func (s *Service) do(ctx context.Context, cmd, item string, in any) error {
	b, _ := json.Marshal(in)
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: cmd, Input: b,
		Chain: command.Chain{Mode: command.ChainKeep, From: item}, Owner: s.o.Owner})
	return err
}

// ownObject：内核自己维护挂靠状态，执行者记为内核身份，使写入属于"改自己的对象"。
func ownObject(id string) authz.Object { return authz.Object{ID: id, Assignee: systemPrinc} }

func liveItem(tx *store.Tx, id string) (domain.Item, error) {
	it, err := items.Get(tx, id)
	if err != nil {
		return it, err
	}
	if !live(it) {
		return it, conflict("item "+id+" is not an open delegated item", "re-read the item")
	}
	return it, nil
}

func emit(c *command.Ctx, typ, item, reason string, payload any) error {
	p, _ := json.Marshal(payload)
	_, err := c.Emit(domain.Event{Type: typ, Object: item, Reason: reason, Payload: p})
	return err
}

// AttachInTx 在调用方的命令事务内把来源事件挂到未关闭的事项上（§9.4）：
// 供 followmsg.attach 与来源处理线的 inbound.attach_event 共用同一段落账逻辑。
// applied 为假时状态设为 pending（挂错后可经 followmsg.handback 交回）；为真时设为 processed。
func AttachInTx(c *command.Ctx, eventID, itemID string, applied bool) error {
	it, err := items.Get(c.Tx, itemID)
	if err != nil {
		return err
	}
	if closed(it) {
		return conflict("item "+itemID+" is closed", "re-read the item")
	}
	state, reason := runner.AttachPending, "follow-up message attached"
	if applied {
		state, reason = runner.AttachProcessed, "message recorded on the item"
	}
	if err := runner.SetAttachState(c.Tx, eventID, state, itemID); err != nil {
		return err
	}
	if applied || it.Phase == domain.PhaseProposed {
		if err := addEchoSource(c, attachIn{Event: eventID, Item: itemID, Applied: applied}); err != nil {
			return err
		}
	}
	return emit(c, EvAttached, itemID, reason, map[string]string{"message": eventID})
}

type attachEventIn struct {
	Event  string `json:"event"`
	Item   string `json:"item"`
	Reason string `json:"reason,omitempty"`
}

func attachEvent() command.Spec {
	parse := func(in json.RawMessage) (attachEventIn, error) {
		var v attachEventIn
		if err := decode(in, &v); err != nil {
			return v, err
		}
		v.Event, v.Item = strings.TrimSpace(v.Event), strings.TrimSpace(v.Item)
		if v.Event == "" || v.Item == "" {
			return v, invalid("event and item are required")
		}
		return v, nil
	}
	return command.Spec{Name: CmdAttachEvent, Action: authz.ActionManageSource, Group: authz.GroupSourceEvents,
		Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			return authz.Object{ID: v.Event}, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			ev, err := runner.Event(tx, v.Event)
			if err != nil {
				return err
			}
			d := ev.Disposition
			if d != domain.DispositionUnjudged && d != domain.DispositionExpired && d != domain.DispositionDigest && d != domain.DispositionReminded && !runner.Running(ev) {
				return conflict("source event "+v.Event+" is "+string(d)+", not running in queue, unjudged, digest or reminded", "re-read the source event")
			}
			it, err := items.Get(tx, v.Item)
			if err != nil {
				return err
			}
			if closed(it) {
				return conflict("item "+v.Item+" is closed", "re-read the item")
			}
			other, err := otherObject(tx, ev, it)
			if err != nil || !other {
				return err
			}
			e := domain.NewError(domain.CodeConflict, "source event "+v.Event+" is about another object ("+strings.Join(ev.CorrelationKeys, ", ")+") than the one item "+v.Item+
				" tracks, and nobody would act on it there: attaching would drop its own action",
				"make it its own proposal related to the item: apa source propose "+v.Event+" --related "+v.Item+
					" (from a remind-only source: apa source remind instead)")
			e.Reason = domain.ReasonDistinctObject
			return e
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			if err := AttachInTx(c, v.Event, v.Item, false); err != nil {
				return nil, err
			}
			p, _ := json.Marshal(map[string]any{"event": v.Event, "disposition": domain.DispositionAttached, "item": v.Item})
			reason := strings.TrimSpace(v.Reason)
			// 直接立项的来源（§9.3）：挂到已有事项时，处理它的 Agent 写的说明同时成为这件事的一条进展。
			if ev, err := runner.Event(c.Tx, v.Event); err != nil {
				return nil, err
			} else if mode, err := registry.HandlingMode(c.Tx, ev.SourceID); err != nil {
				return nil, err
			} else if mode == domain.HandlingCreateItem && reason != "" {
				w, err := items.AppendProgress(c.Tx, v.Item, reason, c.Caller.Actor.Principal, c.Now())
				if err != nil {
					return nil, err
				}
				if _, err := command.Bump(c.Tx, v.Item); err != nil {
					return nil, err
				}
				if _, err := c.Emit(domain.Event{Type: w.Type, Object: w.Object, Payload: w.Payload, Reason: "progress from source event " + v.Event}); err != nil {
					return nil, err
				}
			}
			if reason == "" {
				reason = "attached to item " + v.Item
			}
			_, err := c.Emit(domain.Event{Type: evDisposed, Object: v.Event, Reason: reason, Payload: p})
			return nil, err
		}}
}

// otherObject reports whether attaching ev to it would absorb an event about another upstream object (§9.4, "attaching
// does not consume an action"). It holds for every caller, the owner included: the owner who wants the link uses
// propose --related as well. Attaching only relates an event to an item; it is an outcome for the event only
// when someone acts on it there. A delegated item has its executor, who receives attached messages and can hand them
// back. On the owner's own item nobody processes an attached message, so it may only be news about the object the item
// itself tracks (runner.ObjectKeys, plus keys the owner registered on the item). An event that names no object (no
// correlation key), or an item that tracks none, cannot be told apart here and is left to the caller's judgment.
//
// Keys are compared without the dedupe domain, so one object reported by two sources (a notification mail and the code
// host) counts as one; a key the owner registered with a domain matches only that domain, as in follow-up matching.
// Items with an assignee but no delegation are not exempt: their assignee's interactive session may read the attached
// messages, but nothing there puts the new object under "For you to decide", the same line followmsg.live draws.
func otherObject(tx *store.Tx, ev domain.SourceEvent, it domain.Item) (bool, error) {
	if it.Kind == domain.KindDelegation || len(ev.CorrelationKeys) == 0 {
		return false, nil
	}
	own, err := runner.ObjectKeys(tx, it.ID)
	if err != nil {
		return false, err
	}
	regs, err := items.Correlations(tx, it.ID)
	if err != nil || len(own)+len(regs) == 0 {
		return false, err
	}
	for _, k := range ev.CorrelationKeys {
		if slices.Contains(own, k) || slices.ContainsFunc(regs, func(r items.Correlation) bool {
			return r.Key == k && (r.Domain == "" || r.Domain == ev.DedupeKey.Domain)
		}) {
			return false, nil
		}
	}
	return true, nil
}

func attach() command.Spec {
	parse := func(in json.RawMessage) (attachIn, error) {
		var v attachIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: CmdAttach, Action: authz.ActionUpdateOwn, Group: authz.GroupInternal,
		Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			return ownObject(v.Event), err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			if !v.Applied {
				_, err := liveItem(tx, v.Item)
				return err
			}
			it, err := items.Get(tx, v.Item)
			if err == nil && closed(it) {
				err = conflict("item "+v.Item+" is closed", "re-read the item")
			}
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			state, reason := runner.AttachPending, "follow-up message attached"
			if v.Applied {
				state, reason = runner.AttachProcessed, "message recorded on the item"
			}
			if err := runner.SetAttachState(c.Tx, v.Event, state, v.Item); err != nil {
				return nil, err
			}
			if v.Applied { // 回音与来源对象更新都是这条建议的消息：记进它的消息清单（§9.4），合并、归类、展示都按清单走
				if err := addEchoSource(c, v); err != nil {
					return nil, err
				}
			}
			return nil, emit(c, EvAttached, v.Item, reason, map[string]string{"message": v.Event})
		}}
}

// addEchoSource：proposed 事项收到回音或来源对象更新，只更新"来自几个来源"，阶段不变；其他阶段不动。
func addEchoSource(c *command.Ctx, v attachIn) error {
	it, err := items.Get(c.Tx, v.Item)
	if err != nil || it.Phase != domain.PhaseProposed {
		return err
	}
	w, changed, err := items.AddProposalSource(c.Tx, v.Item, v.Event, nil, c.Now())
	if err != nil || !changed {
		return err
	}
	if _, err := command.Bump(c.Tx, w.Object); err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: w.Type, Object: w.Object, Payload: w.Payload, Reason: "echo source event " + v.Event})
	return err
}

func ack() command.Spec {
	parse := func(in json.RawMessage) (ackIn, error) {
		var v ackIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: CmdAck, Action: authz.ActionUpdateOwn, Group: authz.GroupInternal,
		Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			return ownObject(v.Item), err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			as, err := runner.Attachments(c.Tx, v.Item)
			if err != nil {
				return nil, err
			}
			var done []string
			for _, a := range as {
				if a.AttachState == runner.AttachForwarded && a.Seq <= v.Cursor {
					if err := runner.SetAttachState(c.Tx, a.ID, runner.AttachProcessed, ""); err != nil {
						return nil, err
					}
					done = append(done, a.ID)
				}
			}
			if len(done) == 0 {
				return map[string]int{"processed": 0}, nil
			}
			return map[string]int{"processed": len(done)}, emit(c, EvProcessed, v.Item, "messages acknowledged by report", map[string]any{"messages": done, "cursor": v.Cursor})
		}}
}

// handback：负责该事项的执行者对同一条消息交回一次并附理由；消息进判断流，且不再被挂靠。
func handback() command.Spec {
	parse := func(in json.RawMessage) (handbackIn, error) {
		var v handbackIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: CmdHandback, Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			ev, err := runner.Event(tx, v.Message)
			if err != nil {
				return authz.Object{}, err
			}
			switch ev.AttachState {
			case runner.AttachPending, runner.AttachForwarded:
			case "":
				return authz.Object{}, invalid("message " + v.Message + " is not attached to an item")
			default: // 已交回、已退回、已处理：事件的 item 可能已被判断流改写，授权对象不再可靠，直接按状态拒绝
				return authz.Object{}, conflict("message "+v.Message+" is already "+ev.AttachState+" and cannot be handed back", "re-read the message")
			}
			it, err := items.Get(tx, ev.Item)
			if err != nil {
				return authz.Object{}, err
			}
			return authz.Object{ID: it.ID, Assignee: it.Assignee, Kind: string(it.Kind), Project: it.Project}, nil
		},
		Validate: func(_ *store.Tx, _ authz.Object, in json.RawMessage) error {
			if v, _ := parse(in); strings.TrimSpace(v.Reason) == "" {
				return invalid("reason is required")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			if err := runner.SetAttachState(c.Tx, v.Message, runner.AttachHandedBack, ""); err != nil {
				return nil, err
			}
			return nil, emit(c, EvHandedBack, c.Object.ID, v.Reason, map[string]string{"message": v.Message})
		}}
}

// release：事项进入终态时，未处理的挂靠消息退回判断流。
func release() command.Spec {
	parse := func(in json.RawMessage) (releaseIn, error) {
		var v releaseIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: CmdRelease, Action: authz.ActionUpdateOwn, Group: authz.GroupInternal,
		Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			return ownObject(v.Item), err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			it, err := items.Get(tx, v.Item)
			if err != nil {
				return err
			}
			if !closed(it) {
				return conflict("item "+v.Item+" is not closed", "release only applies to done or dropped items")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			as, err := runner.Attachments(c.Tx, v.Item)
			if err != nil {
				return nil, err
			}
			var back []string
			for _, a := range as {
				if unprocessed(a) {
					if err := runner.SetAttachState(c.Tx, a.ID, runner.AttachReleased, ""); err != nil {
						return nil, err
					}
					back = append(back, a.ID)
				}
			}
			if len(back) == 0 {
				return map[string]int{"released": 0}, nil
			}
			return map[string]int{"released": len(back)}, emit(c, EvReleased, v.Item, "item closed, unprocessed messages returned to triage", map[string]any{"messages": back})
		}}
}

// ---- 转发（apa context） ----

// Message 是转给执行者的一条挂靠消息：带来源与发送者，只作资料。
type Message struct {
	ID             string    `json:"id"`
	Source         string    `json:"source"`
	Sender         string    `json:"sender,omitempty"`
	SenderVerified bool      `json:"sender_verified"`
	Subject        string    `json:"subject,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	Detail         string    `json:"detail,omitempty"`
	Link           string    `json:"link,omitempty"`
	OccurredAt     time.Time `json:"occurred_at"`
}

// Forwarded 是一次转发的结果。Cursor 是本次最后一条消息的落盘序号，执行者在回执里带回即确认已处理。
type Forwarded struct {
	Cursor   string    `json:"cursor,omitempty"`
	Messages []Message `json:"messages"`
}

// MessageOf 把来源事件转成消息视图。
func MessageOf(e domain.SourceEvent) Message {
	return Message{ID: e.ID, Source: e.SourceID, Sender: e.Sender, SenderVerified: e.SenderVerified,
		Subject: e.Subject, Summary: e.Summary, Detail: e.Detail, Link: e.Link, OccurredAt: e.OccurredAt}
}

// Peek 返回与 Forward 相同的消息，但不推进状态、不给确认游标：给不负责该事项的读取者（本人在场的主会话）。
// 如果它也推进到 forwarded，未进白名单的消息可能被无人值守执行者的一次回执确认掉（§14.6）。
func Peek(tx *store.Tx, item string, keep func(domain.SourceEvent) bool) (Forwarded, error) {
	as, err := runner.Attachments(tx, item)
	if err != nil {
		return Forwarded{}, err
	}
	out := Forwarded{Messages: []Message{}}
	for _, a := range as {
		if unprocessed(a) && (keep == nil || keep(a.SourceEvent)) {
			out.Messages = append(out.Messages, MessageOf(a.SourceEvent))
		}
	}
	return out, nil
}

// Forward 返回事项上尚未确认的挂靠消息（pending 与 forwarded；已转发未确认的会再给，宁可重复也不漏），
// 并把 pending 推进到 forwarded。keep 为空表示全部转发；keep 返回假的消息不转、状态不变、不算已处理。
// 在调用方的写事务里执行（同 kcontext.Build 写会话游标）；不起运行、不记事件。
func Forward(tx *store.Tx, item string, keep func(domain.SourceEvent) bool) (Forwarded, error) {
	as, err := runner.Attachments(tx, item)
	if err != nil {
		return Forwarded{}, err
	}
	out := Forwarded{Messages: []Message{}}
	var last int64
	for _, a := range as {
		if !unprocessed(a) || (keep != nil && !keep(a.SourceEvent)) {
			continue
		}
		if a.AttachState == runner.AttachPending {
			if err := runner.SetAttachState(tx, a.ID, runner.AttachForwarded, ""); err != nil {
				return Forwarded{}, err
			}
		}
		out.Messages = append(out.Messages, MessageOf(a.SourceEvent))
		last = a.Seq
	}
	if last > 0 {
		out.Cursor = strconv.FormatInt(last, 10)
	}
	return out, nil
}

// detailLimit 是一条消息正文在注入里的字数上限；外壳文字在 injection 包的 envelope 模板（§14.10）。
const detailLimit = 2000

// 收到回音转回 open 的理由开头；简报按它认出回音（kernel/agents/task 的 echoReasonPrefix，两边须一致）。
const (
	EchoReasonPrefix   = "收到回音"
	EchoReasonPrefixEn = "Echo received"
)

// oneLine 把外部文本压成一行：换行与控制字符会让资料伪装成信封结构。
func oneLine(s string, limit int) string {
	s = inject.Defuse(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " "))
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit]) + "…"
	}
	return s
}

// Inject 渲染事项 item 的跟进消息注入文本（整段在 apa-followup 标签里，事项 id 是开标签的 item 属性）；没有消息返回空串。
func (f Forwarded) Inject(item string) string {
	if len(f.Messages) == 0 {
		return ""
	}
	var b strings.Builder
	shell := inject.Wrap(inject.TagFollowup, domain.T("跟进消息", "follow-up messages"), "item", item)
	b.WriteString(shell.Open + "\n")
	for _, m := range f.Messages {
		verified := domain.T("未核实", "unverified")
		if m.SenderVerified {
			verified = domain.T("已核实", "verified")
		}
		fmt.Fprintf(&b, domain.T("- 消息 %s | 来源 %s | 发送者 %s（%s） | %s\n", "- message %s | source %s | sender %s (%s) | %s\n"), m.ID, oneLine(m.Source, 200), oneLine(m.Sender, 200), verified, oneLine(m.Subject, 300))
		for _, t := range []struct{ label, text string }{{domain.T("摘要", "summary"), m.Summary}, {domain.T("正文", "body"), m.Detail}, {domain.T("链接", "link"), m.Link}} {
			if t.text != "" {
				fmt.Fprintf(&b, domain.T("  %s：%s\n", "  %s: %s\n"), t.label, oneLine(t.text, detailLimit))
			}
		}
	}
	if f.Cursor != "" {
		fmt.Fprintf(&b, domain.T("回执带 --ack-cursor %s 确认以上消息已处理。\n", "Report with --ack-cursor %s to confirm the messages above are handled.\n"), f.Cursor)
	}
	b.WriteString(shell.Close + "\n")
	return b.String()
}
