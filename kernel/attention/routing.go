package attention

// 去处与节流的唯一一处（§7.4 投递矩阵）：每条提醒按投递 id 认出它属于矩阵的哪一行，
// 节流属性（静默、合并方式）由下面的属性表声明，去处由 policy.Delivery.Lookup 给出两层目标，在这里解析成路由并入队。
// 日上限与暂停仍由投递队列按投递类别判（CreateGated：健康类不计日上限、不受暂停）。各模块只产出提醒（Notify 或 offer），
// 不自己判静默、不自己选路由。

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// stalePrefix starts the delivery id of the stale-item reminder (RemindGroup with a "stale:" key).
const stalePrefix = "remind:stale:"

// AgentSuffix 是两层都推时 Agent 层那条投递的 id 后缀；只推一层时 id 不带后缀。
const AgentSuffix = delivery.AgentSuffix

// Notice 是其他模块交给触达的一条提醒（健康推送、健康告警）：与触达自己产出的提醒走同一条流水线。
// ID 是幂等键：同一 ID 只提醒一次。
type Notice struct {
	ID, Item string
	Class    domain.DeliveryClass
	Priority domain.Priority
	Content  domain.DeliveryContent
	Origin   *domain.DeliveryOrigin
}

// Notify 让 n 走触达：按它所在的行判静默与合并，静默只作用于外部渠道层，放行时按矩阵选去处。在调用方的事务里运行。
func (a *Attention) Notify(tx *store.Tx, n Notice) error {
	_, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	return a.offer(tx, pol, held{id: n.ID, item: n.Item, class: n.Class, priority: n.Priority, version: 1, content: n.Content, origin: n.Origin})
}

// 合并方式。
type merge int

const (
	mergeNone  merge = iota
	mergeLow         // 低优先级提醒在合并窗口内合成一条摘要
	mergeQuiet       // 静默期间攒下的，静默结束时一起放行的合成一条
	mergeBatch       // 到点提醒：每个 Tick 到期的合成一条，另受每日件数与条数上限（proactive.max_items/max_batches）
)

type throttle struct {
	quiet bool // 受静默时段约束（临近截止的决策可豁免）
	merge merge
}

// throttles 是各行的节流属性，按投递 id 前缀认行；没列出的（各类提醒、来源即时提醒）取 reminderThrottle。
// 定时任务的产出（brief:、task:）不合并：它们按自己的行送，混进低优先级摘要会丢掉去处（§1.4 的缺陷）。
var throttles = []struct {
	prefix string
	t      throttle
}{
	{"decision:", throttle{quiet: true}},
	{"brief:", throttle{quiet: true}},
	{"task:", throttle{quiet: true}},
	{delivery.ResultPrefix, throttle{quiet: true}},      // 委派结果：一次回执一条，不并入摘要
	{delivery.AgentAnswerPrefix, throttle{quiet: true}}, // Agent 替你答了：不并入摘要，Agent 能标已读的摘要里不会夹着它（read.go）
	{schedPrefix, throttle{quiet: true, merge: mergeBatch}},
	{"push:", throttle{quiet: true, merge: mergeQuiet}}, // 来源失败、运行失败、没出来、新建议攒多了
	{"health:", throttle{}},                             // 系统告警：不判静默
}

var reminderThrottle = throttle{quiet: true, merge: mergeLow}

func throttleOf(id string) throttle {
	for _, t := range throttles {
		if strings.HasPrefix(id, t.prefix) {
			return t.t
		}
	}
	return reminderThrottle
}

func quietRoutes(tx *store.Tx, pol policy.Policy, h held) (channel, nonChannel bool, err error) {
	r, err := rowOf(tx, h)
	if err != nil {
		return false, false, err
	}
	l, err := resolve(tx, pol, r, h.priority)
	if err != nil {
		return false, false, err
	}
	channel = strings.HasPrefix(l.user, "channel:") || strings.HasPrefix(l.agent, "channel:")
	nonChannel = l.user != "" && !strings.HasPrefix(l.user, "channel:") || l.agent != "" && !strings.HasPrefix(l.agent, "channel:")
	if l.user == "" && l.agent == "" && r.floor {
		nonChannel = true
	}
	return channel, nonChannel, nil
}

// row 是一条提醒在矩阵里的位置：按 keys 依次找行；floor 为真时两层都不推仍留一条 Web 未读，为假时只记在 APA。
type row struct {
	keys  []string
	floor bool
	pack  string       // 定时任务类型（推主会话时内容换成正文）；不是定时任务产出时为空
	task  *domain.Item // 定时任务的产出事项
	inst  string
	// session is the receiving conversation when the caller has resolved it already (sessionKnown): members of one merged
	// delivery share it, and the merged delivery itself belongs to no item to resolve it from.
	session      string
	sessionKnown bool
	// from 非空时只用发起方那一层（委派结果）：fromUser 只看本人层，fromAgent 只看 Agent 层；
	// fromAgent 不是主 Agent 时 main 不唤醒主会话，按该行的 Else 走。
	from, fromAgent string
}

// templateKinds 是模板型运行的事项：失败归"没出来"（与健康推送的判定一致）。
var templateKinds = map[domain.Kind]bool{domain.KindBrief: true, "routine": true}

// rowOf 认出一条提醒所在的行。
func rowOf(tx *store.Tx, h held) (row, error) {
	id := h.id
	one := func(k string) (row, error) { return row{keys: []string{k}, floor: true}, nil }
	switch {
	case strings.HasPrefix(id, "decision:"):
		return one(policy.RowDecision)
	case strings.HasPrefix(id, "agent-answer:"):
		return one(policy.RowAgentAnswered)
	case strings.HasPrefix(id, "remind:due:"), strings.HasPrefix(id, "remind:ask:"):
		return one(policy.RowOverdue)
	case strings.HasPrefix(id, "remind:followup:"):
		return one(policy.RowFollowup)
	case strings.HasPrefix(id, stalePrefix):
		return one(policy.RowStale)
	case strings.HasPrefix(id, "remind:"):
		return one(policy.RowRuleReminder)
	case strings.HasPrefix(id, schedPrefix), strings.HasPrefix(id, schedBatchPrefix):
		return one(policy.RowScheduled)
	case strings.HasPrefix(id, delivery.ResultPrefix):
		return delegationRow(tx, h.item)
	case strings.HasPrefix(id, FeedPrefix):
		return one(policy.RowFeedNotice)
	case strings.HasPrefix(id, batchResultPrefix):
		return one(policy.RowSourceResult)
	case strings.HasPrefix(id, "push:proposals:"):
		return one(policy.RowNewProposals)
	case strings.HasPrefix(id, "push:source:"):
		return one(policy.RowSourceFailing)
	case strings.HasPrefix(id, "health:"):
		return one(policy.RowHealth)
	case strings.HasPrefix(id, "push:run:"):
		it, err := items.Get(tx, h.item)
		if isNotFound(err) || err == nil && !templateKinds[it.Kind] {
			return one(policy.RowRunFailed)
		}
		if err != nil {
			return row{}, err
		}
		return taskRow(tx, it, true)
	case strings.HasPrefix(id, "brief:"), strings.HasPrefix(id, "task:"):
		it, err := items.Get(tx, h.item)
		if isNotFound(err) {
			return row{floor: strings.HasPrefix(id, "brief:")}, nil
		}
		if err != nil {
			return row{}, err
		}
		return taskRow(tx, it, false)
	}
	return one(policy.RowSourceAlert) // 规则 alert 出口与紧急建议（带出处、没有事项）
}

// 承接类别对照表（injection 包的 push-acts）里矩阵行之外的细分键（决定 137）。
const (
	actMention = "mention"                         // 讨论里 @ 了主会话
	actWake    = "wake"                            // 后台运行唤醒主会话
	byAgent    = ".agent"                          // 发起方是 Agent 的委派结果与运行失败
	actUrgent  = policy.RowSourceAlert + ".urgent" // 紧急建议（与规则 alert 同在 source_alert 行）
)

// Act 是推进主会话的一条投递的承接类别（§7.4，决定 137）：与选路由同一处按投递 id 认出矩阵的行（rowOf），
// 再按 injection 包的对照表取类别；不读正文，外部内容改不了它。唤醒、@ 主会话、发起方是 Agent 的委派结果与运行失败、
// 紧急建议各有细分键，先于所在的行查；对照表里没有的一律 inform。领取时现算，不落账。
func Act(tx *store.Tx, d domain.Delivery) (string, error) {
	id := strings.TrimSuffix(d.ID, AgentSuffix)
	switch {
	case d.Class == domain.DeliveryWake || d.Run != "":
		return inject.ActOf(actWake), nil
	case strings.HasPrefix(id, delivery.MentionPrefix):
		return inject.ActOf(actMention), nil
	case d.Origin != nil && d.Origin.Item != "":
		return inject.ActOf(actUrgent, policy.RowSourceAlert), nil
	}
	r, err := rowOf(tx, held{id: id, item: d.Item})
	if err != nil {
		return "", err
	}
	keys := r.keys
	if run := strings.HasPrefix(id, "push:run:"); run || strings.HasPrefix(id, delivery.ResultPrefix) {
		from := r.from
		if run {
			if from, _, err = originOf(tx, d.Item); err != nil {
				return "", err
			}
		}
		if from == fromAgent {
			row := map[bool]string{true: policy.RowRunFailed, false: policy.RowDelegationResult}[run]
			keys = append([]string{row + byAgent}, keys...)
		}
	}
	return inject.ActOf(keys...), nil
}

// taskRow 是定时任务产出（failed 为假）或"没出来"（failed 为真）所在的行：按实例覆盖 → 按类型 → 其他。
// 简报类的产出两层都不推时仍留 Web 未读；例行任务等普通产出只记在 APA。
func taskRow(tx *store.Tx, it domain.Item, failed bool) (row, error) {
	inst, pack, found, err := instances.TaskOf(tx, it)
	if err != nil {
		return row{}, err
	}
	// Feed editions are published silently (§7.3, W30): a result the matrix sends nowhere stays only in APA, not as Web unread.
	r := row{task: &it, floor: failed || it.Kind == domain.KindBrief && !(found && pack == feedPack)}
	if found {
		r.pack, r.inst = pack, inst
		r.keys = append(r.keys, map[bool]string{false: policy.RowInstance, true: policy.RowInstanceFail}[failed]+inst)
	}
	prefix := map[bool]string{false: policy.RowTaskResult, true: policy.RowTaskFailed}[failed]
	known := found && slices.Contains(policy.TaskTypes, pack)
	if !failed && it.Kind == domain.KindBrief {
		known = found && (pack == "brief" || pack == "review" || pack == feedPack) // 简报类产出只归简报、复盘、资讯三类，其余归"其他"
	}
	if known {
		r.keys = append(r.keys, prefix+pack)
	}
	if failed || it.Kind == domain.KindBrief {
		r.keys = append(r.keys, prefix+policy.TaskOther)
	}
	return r, nil
}

// feedPack is the built-in pack whose editions are brief items published silently (W30).
const feedPack = "feed"

// layers 是一行解析出的两层路由；空串表示这一层不推。main 层已到主会话时 toMain 为真（定时任务产出据此换正文），
// 该行开启 session: origin 时 toOrigin 为真；送主 Agent 时由 receiver 定收件会话，填进 origin_session。
type layers struct {
	user, agent string
	toMain      bool
	toOrigin    bool
}

// resolve 把 r 所在行的两层目标解析成路由。主会话唤醒不了时 Agent 层改走 Else（空即 Web 未读）；
// 那时本人层已经在推就不再另落 Web 未读。
func resolve(tx *store.Tx, pol policy.Policy, r row, prio domain.Priority) (layers, error) {
	var packs map[string]string
	if r.inst != "" {
		packs = map[string]string{r.inst: r.pack}
	}
	m := pol.Disturb.Matrix(packs)
	t, _ := m.Lookup(prio, r.keys...)
	user := func(v string) string {
		switch {
		case v == "" || v == policy.UserOff:
			return ""
		case v == policy.AgentNextChat:
			return delivery.RouteInject
		case v == policy.UserDefault:
			if m.DefaultChannel == "" {
				return delivery.RouteWeb
			}
			return m.DefaultChannel
		}
		return v
	}
	l := layers{user: user(t.User)}
	switch {
	case r.from == fromUser: // 只推本人
		return l, nil
	case r.from == fromAgent: // 只推 Agent：本人层不用，主会话唤醒不了时也不改落本人层
		l.user = ""
	}
	switch t.Agent {
	case policy.AgentNextChat:
		l.agent = delivery.RouteInject
	case policy.AgentMain:
		route, blocked, err := MainRoute(tx, pol)
		if err != nil {
			return l, err
		}
		main, err := executors.MainAgent(tx, pol)
		if err != nil {
			return l, err
		}
		if r.from == fromAgent && policy.AgentKey(r.fromAgent) != main { // 发起的不是主执行者所属的 Agent：不唤醒主会话
			blocked = "not_main"
		}
		switch {
		case blocked == "":
			l.agent, l.toMain, l.toOrigin = route, true, t.Session == policy.SessionOrigin
		case t.Else != "":
			l.agent = user(t.Else)
		case l.user == "":
			l.agent = delivery.RouteWeb
		}
	}
	if l.agent == l.user {
		l.agent = ""
	}
	return l, nil
}

// emit 按 r 所在行把 d（基础 id，路由待定）写成一层或两层投递；两层都不推时按 floor 留 Web 未读或什么都不出。
// 返回是否写了投递。
func (a *Attention) emit(tx *store.Tx, pol policy.Policy, r row, prio domain.Priority, d domain.Delivery, t delivery.Target) (bool, error) {
	return a.emitWith(tx, pol, r, prio, d, t, func(string) bool { return true })
}

func (a *Attention) emitWith(tx *store.Tx, pol policy.Policy, r row, prio domain.Priority, d domain.Delivery, t delivery.Target, allow func(string) bool) (bool, error) {
	l, err := resolve(tx, pol, r, prio)
	if err != nil {
		return false, err
	}
	if l.user == "" && l.agent == "" {
		if !r.floor {
			return false, nil
		}
		l.user = delivery.RouteWeb
	}
	var out []domain.Delivery
	if l.user != "" && allow(l.user) {
		u := d
		u.Route = l.user
		out = append(out, u)
	}
	if l.agent != "" && allow(l.agent) {
		g := d
		g.Route = l.agent
		if l.user != "" {
			g.ID += AgentSuffix
		}
		if r.sessionKnown {
			g.OriginSession = r.session
		} else if g.OriginSession, err = receiver(tx, pol, l, held{id: d.ID, item: d.Item, origin: d.Origin}); err != nil {
			return false, err
		}
		if l.toMain && r.task != nil { // 定时任务的产出进主会话：内容换成带类别的正文
			g.Content = TaskContent(*r.task, r.pack, a.o.WebURL(r.task.ID))
		}
		told := false
		if d.Class == domain.DeliveryDecision && (g.Route == delivery.RouteInject || strings.HasPrefix(g.Route, delivery.RouteWake)) {
			if told, err = a.alreadyAsked(tx, d); err != nil {
				return false, err
			}
		}
		if !told {
			out = append(out, g)
		}
	}
	for _, x := range out {
		if _, _, err := a.o.Queue.CreateGated(tx, pol, x, t); err != nil {
			return false, err
		}
	}
	return true, nil
}

// alreadyAsked：Agent 层已经把这个事项的同一个问题（标题、问题、选项都相同）送到过，之后也没有回答过，
// 就不在对话里再说一遍（事项被无关字段改动会让决策按新版本重发）。还没送到的不算；本人层照常重发（回答链接绑定版本）。
func (a *Attention) alreadyAsked(tx *store.Tx, d domain.Delivery) (bool, error) {
	var content string
	var at int64
	if err := scan(tx, func(r *store.Rows) error { return r.Scan(&content, &at) },
		`SELECT content, created_at FROM delivery_delivery d WHERE item = ? AND class = 'decision' AND (route = ? OR route LIKE ?)
		AND (external_ref != '' OR EXISTS (SELECT 1 FROM delivery_injection WHERE delivery_id = d.id))
		ORDER BY rowid DESC LIMIT 1`, d.Item, delivery.RouteInject, delivery.RouteWake+"%"); err != nil || content == "" {
		return false, err
	}
	var old domain.DeliveryContent
	if err := json.Unmarshal([]byte(content), &old); err != nil {
		return false, err
	}
	if old.Title != d.Content.Title || old.Summary != d.Content.Summary || !slices.Equal(old.Options, d.Content.Options) {
		return false, nil
	}
	answered, err := eventlog.Query(tx, eventlog.Filter{Object: d.Item, Type: domain.EvDecisionResolved}, 0, 500)
	if err != nil {
		return false, err
	}
	for _, e := range answered {
		if e.Event.At.UnixNano() >= at {
			return false, nil
		}
	}
	return true, nil
}

// conversationSession strips the "~<uint64>" cursor suffix plugins append after compaction or restart,
// matching kernel/context so the returned id names the originating conversation itself.
func conversationSession(session string) string {
	s := strings.TrimSpace(session)
	if i := strings.LastIndexByte(s, '~'); i > 0 {
		if _, err := strconv.ParseUint(s[i+1:], 10, 64); err == nil {
			return s[:i]
		}
	}
	return s
}

// receiver is the one conversation that gets h's main-Agent layer (§7.4), empty for the main conversation: the originating
// conversation (rows with session: "origin") > the notify session of h's project > the main conversation. An originating
// session that was only assumed from the main session setting does not prove where the call came from, so it ranks last.
func receiver(tx *store.Tx, pol policy.Policy, l layers, h held) (string, error) {
	if !l.toMain || strings.HasPrefix(h.id, stalePrefix) { // stale: one text across all projects, so its anchor item decides nothing
		return "", nil
	}
	origin, assumed := "", false
	if l.toOrigin {
		var err error
		if origin, assumed, err = originSessionOf(tx, pol, h.item); err != nil || origin != "" && !assumed {
			return origin, err
		}
	}
	var session string
	var err error
	if run, ok := strings.CutPrefix(h.id, batchResultPrefix); ok {
		session, err = batchSession(tx, run)
	} else if h.origin != nil {
		session, err = projectSession(tx, h.origin.Item, h.origin.Source)
	} else {
		session, err = projectSession(tx, h.item, h.item) // a failing-source notice names the source in place of an item
	}
	if err != nil || session != "" {
		return session, err
	}
	return origin, nil
}

// projectSession is the notify session of the project of item, or of the default project of source when there is no such item.
func projectSession(tx *store.Tx, item, source string) (string, error) {
	var project string
	it, err := items.Get(tx, item)
	switch {
	case err == nil:
		project = it.Project
	case isNotFound(err):
		src, err := registry.Get(tx, source)
		if err != nil && !isNotFound(err) {
			return "", err
		}
		project = src.DefaultProject
	default:
		return "", err
	}
	if project == "" {
		return "", nil
	}
	p, err := projects.Get(tx, project)
	if isNotFound(err) {
		return "", nil
	}
	return p.NotifySession, err
}

// batchSession is the notify session shared by every source event of a batch run. The result is one text about the whole
// batch, so one event that belongs elsewhere (or to no such project) sends it to the main conversation.
func batchSession(tx *store.Tx, run string) (string, error) {
	evs, err := runner.InRun(tx, run)
	if err != nil {
		return "", err
	}
	session := ""
	for i, ev := range evs {
		s, err := projectSession(tx, ev.Item, ev.SourceID)
		if err != nil || s == "" || i > 0 && s != session {
			return "", err
		}
		session = s
	}
	return session, nil
}

// originSessionOf resolves the originating conversation session of an item for wake deliveries whose matrix
// row enables session: "origin". Precedence: latest flow.started (walking parent_flow for unit subflows) >
// delegation.created > item.created. Only interactive main-Agent sessions pass; any ~<cursor> suffix is stripped.
// assumed: the call named no session and the kernel filled in the main session setting.
func originSessionOf(tx *store.Tx, pol policy.Policy, item string) (session string, assumed bool, err error) {
	if item == "" || item == DigestItem || item == ScheduleItem {
		return "", false, nil
	}
	main, err := executors.MainAgent(tx, pol)
	if err != nil || main == "" {
		return "", false, err
	}
	return originSessionForMain(tx, main, item, items.MaxFlowHops)
}

func originSessionForMain(tx *store.Tx, main, item string, hops int) (session string, assumed bool, err error) {
	if item == "" || hops <= 0 {
		return "", false, nil
	}
	es, err := eventlog.QueryBefore(tx, eventlog.Filter{
		Object: item,
		Types:  []string{domain.EvFlowStarted, domain.EvDelegationCreated, domain.EvItemCreated},
	}, 0, 50)
	if err != nil || len(es) == 0 {
		return "", false, err
	}
	var flowEv, dlgEv, itemEv *domain.Event
	for i := range es {
		e := &es[i].Event
		switch e.Type {
		case domain.EvFlowStarted:
			if flowEv == nil { // descending by seq: first seen is latest
				flowEv = e
			}
		case domain.EvDelegationCreated:
			if dlgEv == nil {
				dlgEv = e
			}
		case domain.EvItemCreated:
			if itemEv == nil {
				itemEv = e
			}
		}
	}
	switch {
	case flowEv != nil:
		if s := mainAgentSession(*flowEv, main); s != "" {
			return s, flowEv.Actor.SessionAssumed, nil
		}
		var p struct {
			ParentFlow string `json:"parent_flow"`
		}
		if json.Unmarshal(flowEv.Payload, &p) == nil && p.ParentFlow != "" && p.ParentFlow != item {
			return originSessionForMain(tx, main, p.ParentFlow, hops-1)
		}
		return "", false, nil
	case dlgEv != nil:
		var snap struct {
			Item struct {
				OriginRun string `json:"origin_run"`
			} `json:"item"`
		}
		_ = json.Unmarshal(dlgEv.Payload, &snap)
		if snap.Item.OriginRun != "" {
			return "", false, nil
		}
		return mainAgentSession(*dlgEv, main), dlgEv.Actor.SessionAssumed, nil
	case itemEv != nil:
		return mainAgentSession(*itemEv, main), itemEv.Actor.SessionAssumed, nil
	}
	return "", false, nil
}

func mainAgentSession(ev domain.Event, main string) string {
	if ev.Actor.Type != domain.ActorAgent || ev.Actor.Run != "" {
		return ""
	}
	if ev.Basis == nil || policy.AgentKey(ev.Basis.Agent) != main {
		return ""
	}
	return conversationSession(ev.Actor.Session)
}
