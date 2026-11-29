package why

// 操作记录、运行轨迹与正在跑（§15.3）：同一套"谁 · 做了什么 · 结果"的行（与处理经过同一份 plain），按问题组织：
// 谁在什么时候改了什么（操作记录，可按 Agent、操作者、对象、运行、类型筛，规矩改动带前值后值与能否撤回，Agent 对事项的改动带能否撤销），
// 某一次运行做了什么（运行轨迹），现在谁在跑什么（正在跑）。只读，不写 Event。

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 操作记录的视图。
const (
	ViewAll      = ""         // 除运行起止之外的全部（运行起止在运行记录与运行轨迹里）
	ViewAgents   = "agents"   // Agent 做的（不含被挡下的）
	ViewRules    = "rules"    // 规矩改动（§14.3 的 3a）
	ViewRejected = "rejected" // 被挡下的命令
)

// runLifecycle 是运行起止的事件：操作记录的默认视图不列（同一件事只在运行记录一处），按运行或按类型筛时照列。
var runLifecycle = []string{domain.EvRunStarted, domain.EvRunFinished, evBgLaunched, "resume.launched", domain.EvAgentQueued}

// revertible 是 Agent 对事项的改动里能按次撤销的类型（item.revert，§14.3）；能否撤成仍由命令判定。
var revertible = map[string]bool{domain.EvItemUpdated: true, domain.EvItemPhaseChanged: true, domain.EvDecisionResolved: true}

// Row 是操作记录与运行轨迹的一行：经过里的那一行，加上它落在哪个对象（On 是事项时给标题）、哪个 Agent 做的，
// 规矩改动的前值后值与能否撤回（Change，只给能看规矩改动的调用方），以及 Agent 对事项的改动能否撤销（Revert；Resumed 为真表示回答后已续接了运行，撤不回那次运行）。
type Row struct {
	Entry
	Seq     int64        `json:"seq"`
	Object  string       `json:"object"`
	On      *ItemRef     `json:"on,omitempty"`
	Agent   string       `json:"agent,omitempty"`
	Change  *RuleChange  `json:"change,omitempty"`
	Revert  *RevertState `json:"revert,omitempty"`
	Resumed bool         `json:"resumed,omitempty"`
}

// ActivityRequest 是一次操作记录查询。Principal 匹配操作者；Agent 匹配所属 Agent（声明 id）；Rules 为真时规矩改动带前值后值。
type ActivityRequest struct {
	Actor                                     domain.Actor
	Level                                     authz.Level
	View, Agent, Principal, Object, Run, Type string
	Before                                    int64
	Limit                                     int
	Rules                                     bool
}

// Activity 是一页操作记录，最新的在前。Before 是下一页的游标（传回 before），0 表示已到最早。
type Activity struct {
	Entries []Row `json:"entries"`
	Before  int64 `json:"before,omitempty"`
}

// MaxActivityLimit 是单页上限；activityScan 是一页最多翻看的事件数（按 Agent 或视图筛时），翻满仍不够一页就交回游标。
const (
	MaxActivityLimit = 200
	activityScan     = 5000
)

// ActivityOf 返回一页操作记录。
func ActivityOf(tx *store.Tx, p policy.Policy, r ActivityRequest) (Activity, error) {
	if r.Limit < 0 || r.Limit > MaxActivityLimit || r.Before < 0 {
		return Activity{}, domain.NewError(domain.CodeInvalidRequest, "before or limit is out of range", "use 1 <= limit <= 200 and the before value from the previous page")
	}
	switch r.View {
	case ViewAll, ViewAgents, ViewRules, ViewRejected:
	default:
		return Activity{}, domain.NewError(domain.CodeInvalidRequest, "view must be agents, rules or rejected", "drop view for everything")
	}
	if r.Limit == 0 {
		r.Limit = 50
	}
	if d := authz.CanRead(authz.Request{Actor: r.Actor, Level: r.Level}); d.Err != nil {
		return Activity{}, d.Err
	}
	f := eventlog.Filter{Actor: r.Principal, Object: r.Object, Type: r.Type, Run: r.Run}
	switch {
	case r.View == ViewRejected:
		f.Type = domain.EvCommandRejected
	case r.Type == "" && r.Run == "":
		f.Skip = runLifecycle
	}
	b := newBuilder(tx, r.Level)
	out := Activity{Entries: []Row{}}
	before, scanned := r.Before, 0
	const batch = 200
	for scanned < activityScan {
		ens, err := eventlog.QueryBefore(tx, f, before, batch)
		if err != nil {
			return Activity{}, err
		}
		for _, en := range ens {
			before, scanned = en.Event.Seq, scanned+1
			if launchedByDelegation(en) {
				continue
			}
			keep, err := b.keep(en, r)
			if err != nil {
				return Activity{}, err
			}
			if !keep {
				continue
			}
			row, err := b.row(en, r.Rules)
			if err != nil {
				return Activity{}, err
			}
			if out.Entries = append(out.Entries, row); len(out.Entries) == r.Limit {
				out.Before = before
				return out, nil
			}
		}
		if len(ens) < batch {
			return out, nil
		}
	}
	out.Before = before
	return out, nil
}

// titled 是事项引用：只给信封的级别不带标题。
func (b builder) titled(id string) (*ItemRef, error) {
	if b.envelope() {
		return &ItemRef{ID: id}, nil
	}
	return b.ref(id)
}

// envelope 报告这一级只给信封（§14.14）。
func (b builder) envelope() bool { return b.level == authz.LevelObserver }

// keep 按视图与 Agent 筛一条事件。
func (b builder) keep(en eventlog.Entry, r ActivityRequest) (bool, error) {
	ev := en.Event
	switch r.View {
	case ViewAgents:
		if ev.Actor.Type != domain.ActorAgent || ev.Type == domain.EvCommandRejected || strings.HasPrefix(ev.Actor.Principal, "rule:") {
			return false, nil
		}
	case ViewRules:
		if !isRuleChange(ev) {
			return false, nil
		}
	}
	if r.Agent == "" {
		return true, nil
	}
	a, err := b.agentOf(en)
	return a == policy.AgentKey(r.Agent), err
}

func isRuleChange(ev domain.Event) bool {
	return ev.Type == domain.EvPolicyChanged || ev.Basis != nil && ev.Basis.Tier == string(authz.GroupRules)
}

// agentOf 是一条事件所属的 Agent（声明 id）：命令管线记下的 basis.agent，没有时取运行快照里的 Agent。
func (b builder) agentOf(en eventlog.Entry) (string, error) {
	if ev := en.Event; ev.Basis != nil && ev.Basis.Agent != "" {
		return policy.AgentKey(ev.Basis.Agent), nil
	}
	if id := runOf(en); id != "" {
		rec, err := proc.Get(b.tx, id)
		if isNotFound(err) {
			return "", nil
		}
		if err != nil || rec.Run.AgentSnapshot == nil {
			return "", err
		}
		return policy.AgentKey(rec.Run.AgentID), nil
	}
	return "", nil
}

// row 把一条事件写成一行。事项上的事件与经过同一句话；其余对象（来源、策略、材料……）按事件类型。
// 只给信封的级别（observer，含外部钥匙，§14.14）只有类型、时间、操作者与对象 id：句子参数与事项标题都出自载荷与正文，不给。
func (b builder) row(en eventlog.Entry, rules bool) (Row, error) {
	ev := en.Event
	if b.envelope() {
		e := Entry{At: ev.At, Who: b.who(en), Kind: KEvent, Args: map[string]any{"type": ev.Type}, Steps: b.steps(en)}
		row := Row{Entry: e, Seq: ev.Seq, Object: ev.Object}
		if strings.HasPrefix(ev.Object, "itm_") {
			row.On = &ItemRef{ID: ev.Object}
		}
		return row, nil
	}
	var (
		e   Entry
		err error
	)
	if strings.HasPrefix(ev.Object, "itm_") {
		e, err = b.plain(en, ev.Object)
	} else {
		e = Entry{At: ev.At, Who: b.who(en), Kind: KEvent, Args: map[string]any{"type": ev.Type}, Steps: b.steps(en)}
		if ev.Type == domain.EvCommandRejected {
			e.Kind, e.Args = KRejected, nil
		}
		e.Run, err = b.run(runOf(en))
	}
	if err != nil {
		return Row{}, err
	}
	row := Row{Entry: e, Seq: ev.Seq, Object: ev.Object}
	if strings.HasPrefix(ev.Object, "itm_") {
		if row.On, err = b.ref(ev.Object); err != nil {
			return Row{}, err
		}
	}
	if row.Agent, err = b.agentOf(en); err != nil {
		return Row{}, err
	}
	if rules && !en.Tombstone && isRuleChange(ev) {
		var (
			rc RuleChange
			ok bool
		)
		if ev.Type == domain.EvPolicyChanged {
			rc, ok, err = policyChange(b.tx, ev)
		} else {
			rc, ok, err = commandChange(b.tx, ev)
		}
		if err != nil {
			return Row{}, err
		}
		if ok {
			row.Change = &rc
		}
	}
	if revertible[ev.Type] && ev.Actor.Type == domain.ActorAgent && row.On != nil && !row.On.Gone && !en.Tombstone {
		if row.Revert, row.Resumed, err = b.revertState(ev); err != nil {
			return Row{}, err
		}
	}
	if ev.Type == delivery.EvRead && ev.Actor.Type == domain.ActorAgent && !en.Tombstone { // 替本人标的已读：撤销走 POST /deliveries/{id}/unread
		if row.Revert, err = b.unreadState(ev); err != nil {
			return Row{}, err
		}
	}
	return row, nil
}

// unreadState：之后对同一条投递有过撤销（delivery.unread）就不再给撤销；能否撤成仍由命令判定。
func (b builder) unreadState(ev domain.Event) (*RevertState, error) {
	es, err := eventlog.ReadObject(b.tx, ev.Object)
	if err != nil {
		return nil, err
	}
	for _, x := range es {
		if x.Event.Seq > ev.Seq && x.Event.Type == delivery.EvUnread {
			return &RevertState{Why: RevertReverted}, nil
		}
	}
	return &RevertState{OK: true}, nil
}

// revertState：之后有撤销这一条的 item.revert 就不再给撤销；回答之后续接了运行的另标 Resumed。
func (b builder) revertState(ev domain.Event) (*RevertState, bool, error) {
	es, err := eventlog.ReadObject(b.tx, ev.Object)
	if err != nil {
		return nil, false, err
	}
	st, resumed := &RevertState{OK: true}, false
	for _, x := range es {
		if x.Event.Seq <= ev.Seq {
			continue
		}
		var p struct {
			Op      string `json:"op"`
			Reverts int64  `json:"reverts"`
		}
		if json.Unmarshal(x.Event.Payload, &p) == nil && p.Op == "revert" && p.Reverts == ev.Seq {
			st = &RevertState{Why: RevertReverted}
		}
		resumed = resumed || x.Event.Type == "resume.launched"
	}
	return st, resumed && ev.Type == domain.EvDecisionResolved, nil
}

// RevertReverted 是"已撤销过"的原因码。
const RevertReverted = "reverted"

// Origin 是一次运行由谁发起（正在跑与运行轨迹）：owner 本人（Web 上点了开工或派活），session 某个 Agent 的会话（主会话或别的会话），
// mention 讨论里 @ 了它，run 另一次运行派出的（Ref 是那次运行），schedule 定时安排（Ref 是安排 id；这个字段之前拉起的记为 rule），
// rule 规则（Ref 是规则键），source 来源处理，resume 续接，
// 账本里认不出时为 unknown。
type Origin struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref,omitempty"`
	Agent string `json:"agent,omitempty"` // session 时是发起会话所属的 Agent
}

// originOf 由拉起这次运行的那条事件认出发起方：规则拉起看 background.launched，续接看 resume.launched，
// 委派即开工与 @ 看子事项上带这次运行的 delegation.dispatched（操作者就是委派的人）。
func (b builder) originOf(run domain.Run) (*Origin, error) {
	if run.Category == domain.RunSourceBatch {
		return &Origin{Kind: "source"}, nil
	}
	es, err := eventlog.Query(b.tx, eventlog.Filter{Run: run.ID, Types: []string{evBgLaunched, "resume.launched", evDispatched}}, 0, 1)
	if err != nil || len(es) == 0 {
		return &Origin{Kind: "unknown"}, err
	}
	ev := es[0].Event
	if ev.Type == "resume.launched" {
		return &Origin{Kind: "resume"}, nil
	}
	var lp struct {
		Rule     string `json:"rule"`
		Manual   bool   `json:"manual"`
		Instance string `json:"instance"`
	}
	_ = json.Unmarshal(ev.Payload, &lp)
	a := ev.Actor
	switch {
	case ev.Basis != nil && ev.Basis.Command == "delegate.mention":
		return &Origin{Kind: "mention"}, nil
	case lp.Manual || a.Type == domain.ActorHuman:
		return &Origin{Kind: "owner"}, nil
	case lp.Instance != "":
		return &Origin{Kind: "schedule", Ref: lp.Instance}, nil
	case strings.HasPrefix(a.Principal, "rule:"):
		return &Origin{Kind: "rule", Ref: strings.TrimPrefix(a.Principal, "rule:")}, nil
	case a.Run != "":
		return &Origin{Kind: "run", Ref: a.Run}, nil
	case a.Type == domain.ActorAgent:
		o := &Origin{Kind: "session"}
		if ev.Basis != nil {
			o.Agent = policy.AgentKey(ev.Basis.Agent)
		}
		return o, nil
	}
	return &Origin{Kind: "unknown"}, nil
}

// RunTrail 是一次运行的轨迹：运行记录、为哪件事跑、谁发起、执行者在哪台主机，以及这次运行写下的每一行（时间升序）。
type RunTrail struct {
	Run     domain.Run `json:"run"`
	Item    *ItemRef   `json:"item,omitempty"`
	Origin  *Origin    `json:"origin,omitempty"`
	Host    string     `json:"host,omitempty"`
	Label   string     `json:"label,omitempty"` // 执行者的显示名（名录里的标签；没有时为空，用快照里的名字）
	Entries []Row      `json:"entries"`
}

// RunTrailOf 返回一次运行的轨迹。运行记录不在时 not_found。
func RunTrailOf(tx *store.Tx, p policy.Policy, r Request, rules bool) (RunTrail, error) {
	if d := authz.CanRead(authz.Request{Actor: r.Actor, Level: r.Level}); d.Err != nil {
		return RunTrail{}, d.Err
	}
	rec, err := proc.Get(tx, r.ID)
	if err != nil {
		return RunTrail{}, err
	}
	b := newBuilder(tx, r.Level)
	t := RunTrail{Run: rec.Run, Entries: []Row{}}
	if t.Origin, err = b.originOf(rec.Run); err != nil {
		return RunTrail{}, err
	}
	if strings.HasPrefix(rec.Run.Target, "itm_") {
		if t.Item, err = b.titled(rec.Run.Target); err != nil {
			return RunTrail{}, err
		}
	}
	if t.Host, t.Label, err = hostOf(tx, rec.Run); err != nil {
		return RunTrail{}, err
	}
	ens, err := eventlog.Query(tx, eventlog.Filter{Run: r.ID}, 0, 1000) // shortcut: 一次运行至多列 1000 行，写得更多时再分页
	if err != nil {
		return RunTrail{}, err
	}
	for _, en := range ens {
		if launchedByDelegation(en) {
			continue
		}
		row, err := b.row(en, rules)
		if err != nil {
			return RunTrail{}, err
		}
		t.Entries = append(t.Entries, row)
	}
	return t, nil
}

// hostOf 取这次运行的执行者在名录里的主机与标签；快照里没有执行者或名录里已没有它时为空。
func hostOf(tx *store.Tx, run domain.Run) (host, label string, err error) {
	if run.AgentSnapshot == nil || run.Executor == "" {
		return "", "", nil
	}
	e, ok, err := executors.Get(tx, run.Executor)
	if err != nil || !ok {
		return "", "", err
	}
	return e.Host, e.Label, nil
}

// Active 是正在跑的一条：APA 拉起的排队或在跑的 Agent 运行（Run），或执行者自己派出、还在跟的派活（Dispatch，没有 Run）。
type Active struct {
	Run      *domain.Run `json:"run,omitempty"`
	Dispatch string      `json:"dispatch,omitempty"`
	Item     *ItemRef    `json:"item,omitempty"`
	Executor string      `json:"executor,omitempty"`
	Label    string      `json:"label,omitempty"`
	Host     string      `json:"host,omitempty"`
	Origin   *Origin     `json:"origin,omitempty"`
	State    string      `json:"state"` // queued、running
	Since    *time.Time  `json:"since,omitempty"`
	// Steers 是递给这次运行的话，按先后（§13.6）。
	Steers []Steer `json:"steers,omitempty"`
}

// Steer 是递给一次运行的一段话：谁、何时、正文、讨论里的哪条发言，以及送达状态 queued（排队中，拉起后递）、sending（正在递）、
// delivered（已送达）、failed（没送达，Fault 是类别码）。
type Steer struct {
	At      time.Time `json:"at"`
	Who     Who       `json:"who"`
	Text    string    `json:"text"`
	Item    string    `json:"item"`
	Comment string    `json:"comment"`
	State   string    `json:"state"`
	Fault   string    `json:"fault,omitempty"`
}

// steersOf 读递给运行 run（目标事项 target）的话与各自的送达结果。
func (b builder) steersOf(run, target string) ([]Steer, error) {
	es, err := eventlog.Query(b.tx, eventlog.Filter{Object: target, Run: run}, 0, 1000)
	if err != nil {
		return nil, err
	}
	var out []Steer
	at := map[string]int{}
	for _, en := range es {
		switch t := en.Event.Type; t {
		case domain.EvRunSteered, domain.EvRunSteerDelivered:
			a := steerArgs(t, en.Event.Payload)
			c, _ := a["comment"].(string)
			if t == domain.EvRunSteered {
				text, _ := a["text"].(string)
				item, _ := a["item"].(string)
				state, _ := a["delivery"].(string)
				if b.envelope() { // 外部钥匙只给信封（§14.14）：不给正文
					text = ""
				}
				at[c] = len(out)
				out = append(out, Steer{At: en.Event.At, Who: b.who(en), Text: text, Item: item, Comment: c, State: state})
				continue
			}
			if i, ok := at[c]; ok {
				out[i].State, out[i].Fault = "delivered", ""
				if a["state"] == "steer_failed" {
					out[i].State, out[i].Fault = "failed", a["fault"].(string)
				}
			}
		}
	}
	return out, nil
}

// activeCategories 是正在跑列出的运行类别：Agent 后台运行与来源批处理。
var activeCategories = []domain.RunCategory{domain.RunBackground, domain.RunTask, domain.RunSourceBatch}

// ActiveOf 返回此刻排队与在跑的全部 Agent 运行，在跑的在前、各按开始先后；之后是没有 Run 的在跟派活。
func ActiveOf(tx *store.Tx, r Request) ([]Active, error) {
	if d := authz.CanRead(authz.Request{Actor: r.Actor, Level: r.Level}); d.Err != nil {
		return nil, d.Err
	}
	recs, err := proc.List(tx) // shortcut: 全表扫描，运行记录很多时给 state 加查询
	if err != nil {
		return nil, err
	}
	b := newBuilder(tx, r.Level)
	var running, queued []Active
	for _, rec := range recs {
		run := rec.Run
		if run.State.Terminal() || !slices.Contains(activeCategories, run.Category) {
			continue
		}
		a := Active{Run: &run, State: string(run.State), Since: run.StartedAt}
		if a.Origin, err = b.originOf(run); err != nil {
			return nil, err
		}
		if strings.HasPrefix(run.Target, "itm_") {
			if a.Item, err = b.titled(run.Target); err != nil {
				return nil, err
			}
		}
		if run.AgentSnapshot != nil {
			a.Executor = run.Executor
		}
		if a.Host, a.Label, err = hostOf(tx, run); err != nil {
			return nil, err
		}
		if a.Steers, err = b.steersOf(run.ID, run.Target); err != nil {
			return nil, err
		}
		if run.State == domain.RunRunning {
			running = append(running, a)
		} else {
			queued = append(queued, a)
		}
	}
	ds, err := delegation.Running(tx)
	if err != nil {
		return nil, err
	}
	out := append(running, queued...)
	for _, d := range ds {
		if d.Run != "" {
			continue // APA 拉起的已在上面
		}
		at := d.StartedAt
		a := Active{Dispatch: d.ID, Executor: d.Executor, State: string(domain.RunRunning), Since: &at, Origin: &Origin{Kind: "session"}}
		if d.Item != "" {
			if a.Item, err = b.titled(d.Item); err != nil {
				return nil, err
			}
		}
		if e, ok, err := executors.Get(tx, d.Executor); err != nil {
			return nil, err
		} else if ok {
			a.Host, a.Label = e.Host, e.Label
		}
		out = append(out, a)
	}
	if out == nil {
		out = []Active{}
	}
	return out, nil
}
