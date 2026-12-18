package items

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func decode(in json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad input: " + err.Error())
	}
	return nil
}

// put 把 JSON 值写进字段；null 清空为零值。
func put[T any](raw json.RawMessage, dst *T) error {
	var v T
	if string(bytes.TrimSpace(raw)) != "null" {
		if err := decode(raw, &v); err != nil {
			return err
		}
	}
	*dst = v
	return nil
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

type createIn struct {
	domain.ItemInput
	Phase    domain.Phase `json:"phase"` // 缺省 proposed：agent 的产出先进建议流
	Reason   string       `json:"reason"`
	Evidence string       `json:"evidence"`
}

type transitionIn struct {
	ID        string            `json:"id"`
	To        domain.Phase      `json:"to"`
	Reason    string            `json:"reason"`
	Evidence  string            `json:"evidence"`
	WaitingOn *domain.WaitingOn `json:"waiting_on"`
}

// relateIn 的边读作"From <type> To"；parent 的 From 是子、To 是父（与 derived_from 同向）。
type relateIn struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Type   string `json:"type"`
	Remove bool   `json:"remove"`
	Reason string `json:"reason"`
	// Key（可带 Domain）表示登记或移除一个关联键（§9.4），此时不给 To 与 Type。
	Key    string `json:"key"`
	Domain string `json:"domain"`
}

type revertIn struct {
	ID     string `json:"id"`
	Seq    int64  `json:"event"`
	Reason string `json:"reason"`
}

type ref struct {
	ID string `json:"id"`
}

func (c createIn) phase() domain.Phase {
	if c.Phase == "" {
		return domain.PhaseProposed
	}
	return c.Phase
}

func (c createIn) item(id string) domain.Item {
	in := c.ItemInput
	it := domain.Item{ID: id, Phase: c.phase(), Kind: in.Kind, Title: in.Title, Summary: in.Summary, Body: in.Body,
		StatusLabel: in.StatusLabel, Priority: in.Priority, Project: in.Project, Tags: in.Tags, Assignee: in.Assignee,
		WaitingOn: in.WaitingOn, Deadline: in.Deadline, PlannedFor: in.PlannedFor, PlannedSlot: in.PlannedSlot, DailyAt: in.DailyAt, Origin: in.Origin, Proposal: in.Proposal, Spec: in.Spec, Ext: in.Ext}
	if it.Priority == "" {
		it.Priority = domain.PriorityNormal
	}
	if in.Ask != nil {
		it.Ask = &domain.Ask{AskInput: *in.Ask}
	}
	return it
}

// parsePatch 拆出 update 输入：id、reason 之外的键都是要写的字段。
func parsePatch(in json.RawMessage) (id, reason string, patch map[string]json.RawMessage, err error) {
	if err = decode(in, &patch); err != nil {
		return
	}
	for key, dst := range map[string]*string{"id": &id, "reason": &reason} {
		if raw, ok := patch[key]; ok {
			if err = put(raw, dst); err != nil {
				return
			}
			delete(patch, key)
		}
	}
	if id == "" {
		err = invalid("item id is required")
	}
	return
}

// applyPatch 在 cur 的副本上写入给定字段；phase、kind、id 与内核字段不在可写集合内。
func applyPatch(cur domain.Item, patch map[string]json.RawMessage) (domain.Item, error) {
	if len(patch) == 0 {
		return cur, invalid("nothing to update")
	}
	it := cur
	for k, raw := range patch {
		var err error
		switch k {
		case "preferred_executor":
			err = put(raw, &it.PreferredExecutor)
		case "preferred_agent_id":
			err = invalid("preferred_agent_id was replaced by preferred_executor (an executor id, see apa executors)")
		case "title":
			err = put(raw, &it.Title)
		case "summary":
			err = put(raw, &it.Summary)
		case "body":
			err = put(raw, &it.Body)
		case "status_label":
			err = put(raw, &it.StatusLabel)
		case "priority":
			err = put(raw, &it.Priority)
		case "project":
			err = put(raw, &it.Project)
		case "tags":
			err = put(raw, &it.Tags)
		case "assignee":
			err = put(raw, &it.Assignee)
		case "waiting_on":
			err = put(raw, &it.WaitingOn)
		case "deadline":
			err = put(raw, &it.Deadline)
		case "planned_for":
			err = put(raw, &it.PlannedFor)
		case "planned_slot":
			err = put(raw, &it.PlannedSlot)
		case "daily_at":
			err = put(raw, &it.DailyAt)
		case "origin":
			if err = put(raw, &it.Origin); err == nil {
				err = checkOrigin(it.Origin)
			}
		case "spec":
			err = put(raw, &it.Spec)
		case "ext":
			err = put(raw, &it.Ext)
		case "ask":
			var a *domain.AskInput
			if err = put(raw, &a); err == nil {
				it.Ask = nil
				if a != nil { // 内核维护的风险类别、初筛标记与决定结果不因调用方改写问题而丢
					it.Ask = &domain.Ask{AskInput: *a}
					if cur.Ask != nil {
						it.Ask.AskKernelState, it.Ask.Resolution = cur.Ask.AskKernelState, cur.Ask.Resolution
					}
				}
			}
		default:
			err = invalid("field " + k + " cannot be updated")
		}
		if err != nil {
			return cur, err
		}
	}
	// 时段跟着计划日期走（§6.3）：清掉日期时一起清掉时段；这次明确写了时段却没有日期，交给 check 报错。
	if _, wrote := patch["planned_slot"]; it.PlannedFor == "" && !wrote {
		it.PlannedSlot = ""
	}
	// 每日钟点与计划日期互斥（§6.3）：排上了日期就按日期提醒，同一条命令里清掉每日钟点；这次两样都写了交给 check 报错。
	if _, wrote := patch["daily_at"]; it.PlannedFor != "" && !wrote {
		it.DailyAt = ""
	}
	return it, nil
}

// checkAskWrite 在问题被写入或改写时校验它的最小语义（§6.14 第 20 条，domain.CheckAsk）。
// 只看这次写下的问题：问题没变（改标题、写回答）时不校验，升级前留下的旧问题照常可读、可答。
func checkAskWrite(cur, next *domain.Ask) error {
	if next == nil || (cur != nil && reflect.DeepEqual(cur.AskInput, next.AskInput)) {
		return nil
	}
	if e := domain.CheckAsk(next.AskInput); e != nil {
		return e
	}
	if next.Class != "" && !next.Class.Valid() { // §7.2: an unknown class is refused on every path, as decision.request does
		return domain.ClassRequired("ask.class " + string(next.Class) + " is not an ask class")
	}
	return nil
}

// askNewBy: a new question (none before, or replacing an answered one) is written by an Agent only through
// decision.request, which checks its class and routes it (§7.2, §14.3); item.create and item.update would put it to the
// owner unrouted and, without a class, answerable by the Agent itself. The kernel and the owner on the Web may still
// write one directly. An Agent may reword the open question it already has (its class is guarded by askClassBy).
func askNewBy(c command.Caller, cur, next *domain.Ask) error {
	if next == nil || c.Actor.Type == domain.ActorSystem || c.Level == authz.LevelWeb {
		return nil
	}
	if cur != nil && (cur.Resolution == nil || reflect.DeepEqual(cur.AskInput, next.AskInput)) {
		return nil
	}
	return domain.NewError(domain.CodeInvalidRequest, "an Agent writes a question with decision.request, not by writing ask on the item",
		"use apa ask <item> --class <class> (decision.request); it routes the question and moves the item to needs_input when the owner decides")
}

// askCodeBy：问题的类别码与参数只由内核身份（及 Web 上的本人）写（§6.3），否则 agent 能把自己的问题伪装成内核的类别。
func askCodeBy(c command.Caller, cur *domain.Ask, next *domain.AskInput) error {
	if next == nil || (next.Code == "" && next.Params == nil) || c.Actor.Type == domain.ActorSystem || c.Level == authz.LevelWeb {
		return nil
	}
	if cur != nil && cur.Code == next.Code && reflect.DeepEqual(cur.Params, next.Params) {
		return nil
	}
	return invalid("ask.code and ask.params are written by the kernel only")
}

// askClassBy：未答问题的类别只有内核与 Web 本人能改（§7.2、§14.3）：Agent 改掉类别就能把只限本人回答的问题变成自己能答的。
func askClassBy(c command.Caller, cur *domain.Ask, next *domain.AskInput) error {
	if next == nil || cur == nil || cur.Resolution != nil || cur.Class == next.Class || c.Actor.Type == domain.ActorSystem || c.Level == authz.LevelWeb {
		return nil
	}
	return invalid("ask.class of an open question cannot be changed by an Agent")
}

// checkOrigin：import: 前缀的 origin.source 只由导入写入（§7.1），普通创建与更新都拒绝。
func checkOrigin(o *domain.Origin) error {
	if o != nil && strings.HasPrefix(o.Source, "import:") {
		return invalid("origin.source must not start with import: (reserved for imports)")
	}
	return nil
}

func transit(cur domain.Item, in transitionIn) (domain.Item, error) {
	next := cur
	next.Phase = in.To
	switch {
	case in.To != domain.PhaseWaiting && in.WaitingOn != nil:
		return cur, invalid("waiting_on only applies to the waiting phase")
	case in.To != domain.PhaseWaiting:
		next.WaitingOn = nil
	case in.WaitingOn != nil:
		next.WaitingOn = in.WaitingOn
	}
	return next, nil
}

type svc struct {
	kinds    *Kinds
	now      func() time.Time // the command clock: interest grouping compares expiry with now + InterestLife (§14.3)
	evidence Evidence         // whether a discovery candidate's evidence qualifies (§9.3); nil: none does
}

// check 校验事项自身：字段、项目存在、waiting_on / ask 的形状、阶段不变量（§6.14 第 3 条）、kind 的 spec schema。
func (s *svc) check(tx *store.Tx, it domain.Item) error {
	switch {
	case blank(string(it.Kind)) || strings.ContainsAny(string(it.Kind), " \t\r\n"):
		return invalid("kind is required and must not contain whitespace")
	case blank(it.Title):
		return invalid("title is required")
	case it.Priority != "" && !it.Priority.Valid():
		return invalid("unknown priority " + string(it.Priority))
	case slices.ContainsFunc(it.Tags, blank):
		return invalid("tags must not be blank")
	case it.Origin != nil && blank(it.Origin.Source):
		return invalid("origin.source is required")
	case it.Ask != nil && blank(it.Ask.Question):
		return invalid("ask.question is required")
	case it.Deadline != nil && it.Deadline.IsZero():
		return invalid("deadline must not be the zero time")
	case it.Phase == domain.PhaseWaiting && it.WaitingOn == nil:
		return invalid("waiting phase requires waiting_on")
	case it.Phase == domain.PhaseNeedsInput && it.Ask == nil:
		return invalid("needs_input phase requires ask")
	}
	if it.PlannedFor != "" {
		if err := checkDate("planned_for", it.PlannedFor); err != nil {
			return err
		}
	}
	if it.PlannedSlot != "" {
		if _, _, ok := domain.ParseSlot(it.PlannedSlot); !ok {
			return invalid("planned_slot only accepts HH:MM - HH:MM within one day, end later than start")
		}
		if it.PlannedFor == "" {
			return invalid("planned_slot requires planned_for")
		}
	}
	if it.DailyAt != "" {
		if _, ok := domain.ParseClock(it.DailyAt); !ok {
			return invalid("daily_at only accepts HH:MM (00:00-23:59)")
		}
		if it.PlannedFor != "" {
			return invalid("daily_at and planned_for are exclusive: a daily reminder has no date")
		}
	}
	if w := it.WaitingOn; w != nil {
		if !w.Kind.Valid() || blank(w.Ref) {
			return invalid("waiting_on needs a kind (human, executor, external, time) and a ref")
		}
		if w.Kind == domain.WaitingTime {
			if _, err := time.Parse(time.RFC3339, w.Ref); err != nil {
				return invalid("waiting_on.ref for kind time must be an RFC 3339 timestamp")
			}
		}
	}
	if it.Project != "" {
		if _, err := projectOf(tx, it.Project); err != nil {
			return err
		}
	}
	return s.kinds.check(it.Kind, withoutKernelKeys(it.Kind, it.Spec))
}

// projectOf 读项目；引用不存在的项目是请求错误，不是 not_found。
func projectOf(tx *store.Tx, id string) (domain.Project, error) {
	p, err := projects.Get(tx, id)
	if isNotFound(err) {
		return p, invalid("project " + id + " does not exist")
	}
	return p, err
}

// object 解析授权对象。Assignee 是当前执行者（判定"自己的事项"）；Executor 与 ProjectInfo 是写入后的
// 执行者与所属项目，交给 §14.7 的名单校验（两者都有才校验）。
func object(tx *store.Tx, cur, next domain.Item) (authz.Object, error) {
	o := authz.Object{ID: cur.ID, Assignee: cur.Assignee, Kind: string(cur.Kind), Project: cur.Project, Executor: next.Assignee}
	if next.Project != cur.Project {
		o.ToProject = &next.Project
	}
	if next.Assignee != "" && next.Project != "" {
		p, err := projectOf(tx, next.Project)
		if err != nil {
			return o, err
		}
		o.ProjectInfo = &p
		if err := annotateExecutor(tx, &o, p); err != nil {
			return o, err
		}
	}
	return o, nil
}

// withFollowers 给移到 project 的事项补上要跟着搬的后代的执行者：它们一样要在目标项目的名单内（§7.5、§14.7）。
func withFollowers(tx *store.Tx, o *authz.Object, id, project string) error {
	ds, err := descendants(tx, id)
	if err != nil {
		return err
	}
	for _, d := range ds {
		if d.Project != project && d.Assignee != "" && !slices.Contains(o.Followers, d.Assignee) {
			o.Followers = append(o.Followers, d.Assignee)
		}
	}
	if len(o.Followers) == 0 || project == "" || o.ProjectInfo != nil {
		return nil
	}
	p, err := projectOf(tx, project)
	if err != nil {
		return err
	}
	o.ProjectInfo = &p
	return annotateExecutor(tx, o, p)
}

// annotateExecutor 给名单校验补上名单内的候选（§14.7）；项目不限制时不必读。
func annotateExecutor(tx *store.Tx, o *authz.Object, p domain.Project) error {
	if !p.Restricted() {
		return nil
	}
	var err error
	o.Candidates, err = executors.Candidates(tx, p, "")
	return err
}

// BoundTo 是对象绑定，只据账本：事项的 assignee 等于该凭据，或这个委派子事项由该凭据发起
// （delegate.create 事件的操作者）。输入里的任何声明都不算。它只决定钥匙范围（自己的事项），不决定档位。
func BoundTo(tx *store.Tx, principal string, o authz.Object) (bool, error) {
	if principal == "" {
		return false, nil
	}
	if o.Assignee == principal {
		return true, nil
	}
	es, err := eventlog.ReadObject(tx, o.ID)
	if err != nil {
		return false, err
	}
	for _, e := range es {
		if e.Event.Type == domain.EvDelegationCreated {
			return e.Event.Actor.Principal == principal, nil
		}
	}
	return false, nil
}

func boundOr(tx *store.Tx, c command.Caller, o authz.Object) bool {
	ok, _ := BoundTo(tx, c.Actor.Principal, o) // 查不到按未绑定，落到更窄的范围
	return ok
}

// editActions：改自己的事项为 update_own，改他人的为 edit_any_item（§14.3）；
// 写了 assignee 或 project 再加名单校验点，使 21 号拒绝走管线留痕。
func editActions(own, wroteAssignee, wroteProject bool, first ...authz.Action) []authz.Action {
	as := first
	if len(as) == 0 {
		if own {
			as = []authz.Action{authz.ActionUpdateOwn}
		} else {
			as = []authz.Action{authz.ActionEditAnyItem}
		}
	}
	switch {
	case wroteAssignee:
		as = append(as, authz.ActionReassign)
	case wroteProject:
		as = append(as, authz.ActionMoveIntoProject)
	}
	return as
}

// marshalPayload 序列化事件 payload；版本与时间不进快照，折叠时按事件补上。
// Before leaves out body and summary when they did not change (listed in Unchanged; payload.restore puts them back).
func marshalPayload(p payload) (json.RawMessage, error) {
	p.Item = bare(p.Item)
	p.Unchanged = nil
	if p.Before != nil {
		b := bare(*p.Before)
		if b.Body != "" && b.Body == p.Item.Body {
			b.Body, p.Unchanged = "", append(p.Unchanged, "body")
		}
		if b.Summary != "" && b.Summary == p.Item.Summary {
			b.Summary, p.Unchanged = "", append(p.Unchanged, "summary")
		}
		p.Before = &b
	}
	return json.Marshal(p)
}

func emit(c *command.Ctx, typ, reason, evidence string, p payload) error {
	b, err := marshalPayload(p)
	if err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: typ, Object: p.Item.ID, Reason: reason, Evidence: evidence, Payload: b})
	return err
}

func waitTimerID(item string) string { return "wait_" + item }

// dueTimerID 是事项截止 Timer 的 id；决策超时 Timer 另有自己的 id（decisions.TimerID），两者并存互不覆盖。
func dueTimerID(item string) string { return "due_" + item }

// dueAt 是事项此刻应有的截止 Timer 时刻：已接受且未结束才计时（§6.8），其余阶段保留 deadline 字段但不计时。
func dueAt(it domain.Item) *time.Time {
	switch it.Phase {
	case domain.PhaseOpen, domain.PhaseWaiting, domain.PhaseNeedsInput, domain.PhaseReview:
		return it.Deadline
	}
	return nil
}

// syncDueTimer 只在应有时刻变化时重排：已到期的一次性 Timer 不因无关改动重新触发。
func syncDueTimer(tx *store.Tx, cur, next domain.Item) error {
	was, at := dueAt(cur), dueAt(next)
	if was == at || (was != nil && at != nil && was.Equal(*at)) {
		return nil
	}
	id := dueTimerID(next.ID)
	if err := clock.Cancel(tx, id); err != nil && !isNotFound(err) {
		return err
	}
	if at == nil {
		return nil
	}
	_, err := clock.Add(tx, domain.Timer{ID: id, Target: next.ID, Kind: domain.TimerDue, At: *at})
	return err
}

// syncTimer 让事项的 Timer 与从 cur 到 next 的变更一致（新建时 cur 为零值）：wait_until 只属于等时间的
// waiting，改时间即重排（§6.4、§6.8）；截止 Timer 见 syncDueTimer。
func syncTimer(tx *store.Tx, cur, it domain.Item) error {
	if err := syncDueTimer(tx, cur, it); err != nil {
		return err
	}
	if err := syncInterestTimer(tx, cur, it); err != nil {
		return err
	}
	id := waitTimerID(it.ID)
	if err := clock.Cancel(tx, id); err != nil && !isNotFound(err) {
		return err
	}
	if it.Phase != domain.PhaseWaiting || it.WaitingOn == nil || it.WaitingOn.Kind != domain.WaitingTime {
		return nil
	}
	at, err := time.Parse(time.RFC3339, it.WaitingOn.Ref)
	if err != nil {
		return err
	}
	_, err = clock.Add(tx, domain.Timer{ID: id, Target: it.ID, Kind: domain.TimerWaitUntil, At: at})
	return err
}

// Register 在命令执行器上登记事项命令。kinds 为 nil 表示没有登记任何 kind schema。
//
// 范围（§14.2）：以 proposed 新建所有钥匙可；其余写入改自己的事项为 update_own、改他人的为 edit_any_item。
// 档位（§14.3）：事项写入是一档；按状态变化归档——以非 proposed 新建（立项）、离开 proposed（处理建议）、
// 离开 needs_input（回答）是二档；改事项的指定 Agent、item.revert 是 3a。assignee 与 project 的写入都过名单校验。
func Register(x *command.Executor, kinds *Kinds) error { return RegisterWith(x, kinds, Options{}) }

// RegisterWith is Register with the evidence check of interest discovery (§9.3) given by the module that owns the
// source events.
func RegisterWith(x *command.Executor, kinds *Kinds, o Options) error {
	s := &svc{kinds: kinds, now: x.Now, evidence: o.Evidence}
	for _, sp := range []command.Spec{s.create(), s.update(), s.transition(), s.relate(), s.revert(), s.progress(), s.promote()} {
		if err := x.Register(sp); err != nil {
			return err
		}
	}
	return nil
}

// isSystemItemKind 报告该事项类型是否为系统级周期/简报事项（不强制归入 Inbox）。
func isSystemItemKind(k domain.Kind) bool {
	return k == domain.KindBrief || k == "routine" || k == domain.KindInterest
}

// defaultProject 为未指定项目的非系统事项兜底归入内置 Inbox；未初始化 Inbox（如隔离单测）时保持原样。
func defaultProject(tx *store.Tx, kind domain.Kind, project string) (string, error) {
	if project != "" || isSystemItemKind(kind) {
		return project, nil
	}
	id, ok, err := projects.InboxID(tx)
	if err != nil || !ok {
		return project, err
	}
	return id, nil
}

// BackfillInbox 是一次性幂等启动迁移（§6.5、§16.5）：把存量未终结（proposed/open/waiting/needs_input）且
// 非系统类型（brief/routine）、非带父事项委派子事项的无项目事项迁入内置 Inbox；已终结（done/dropped）不动。
func BackfillInbox(ctx context.Context, x *command.Executor, st *store.Store, owner string) (int, error) {
	var (
		inboxID string
		todo    []string
	)
	if err := st.View(ctx, func(tx *store.Tx) error {
		id, ok, err := projects.InboxID(tx)
		if err != nil || !ok {
			return err
		}
		inboxID = id
		all, err := List(tx, Filter{})
		if err != nil {
			return err
		}
		for _, it := range all {
			if it.ID == "" || it.Project != "" || isSystemItemKind(it.Kind) {
				continue
			}
			if it.Phase == domain.PhaseDone || it.Phase == domain.PhaseDropped {
				continue
			}
			if it.Kind == domain.KindDelegation {
				if _, has, err := ParentOf(tx, it.ID); err != nil {
					return err
				} else if has {
					continue
				}
			}
			todo = append(todo, it.ID)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if inboxID == "" || len(todo) == 0 {
		return 0, nil
	}
	system := command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock, OnBehalfOf: owner},
		Level: authz.LevelDelegate}
	for _, id := range todo {
		raw, _ := json.Marshal(map[string]any{"id": id, "project": inboxID, "reason": "backfill unassigned item to Inbox"})
		if _, err := x.Do(ctx, command.Request{Identity: system, Command: "item.update", Input: raw,
			IdemKey: "defaults:inbox:item:" + id, Owner: owner}); err != nil {
			return 0, fmt.Errorf("items: backfill inbox for %s: %w", id, err)
		}
	}
	return len(todo), nil
}

func (s *svc) create() command.Spec {
	parse := func(in json.RawMessage) (createIn, error) {
		var v createIn
		return v, decode(in, &v)
	}
	build := func(tx *store.Tx, v createIn, id string) (domain.Item, error) {
		it := v.item(id)
		it.Spec = withoutKernelKeys(it.Kind, it.Spec) // spec.flow (and a turn's spec.turn and spec.result) are the flow engine's (§6.3)
		p, err := defaultProject(tx, it.Kind, it.Project)
		if err != nil {
			return it, err
		}
		it.Project = p
		return it, nil
	}
	return command.Spec{Name: "item.create", Action: authz.ActionCreateProposed, Group: authz.GroupOrganize,
		GroupFor: func(_ *store.Tx, _ command.Caller, _ authz.Object, in json.RawMessage) (authz.Group, error) {
			v, err := parse(in)
			if v.phase() == domain.PhaseProposed {
				return interestGroup(authz.GroupOrganize, domain.Item{}, v.item(""), s.now()), err
			}
			return authz.GroupDecide, err
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			id, err := newID() // 新事项的 id 先定下来，授权与拒绝事件才有对象
			if err != nil {
				return authz.Object{}, err
			}
			it, err := build(tx, v, id)
			if err != nil {
				return authz.Object{}, err
			}
			return object(tx, it, it)
		},
		Actions: func(_ *store.Tx, c command.Caller, o authz.Object, in json.RawMessage) []authz.Action {
			v, _ := parse(in)
			own := o.Assignee != "" && o.Assignee == c.Actor.Principal
			if v.phase() == domain.PhaseProposed {
				return editActions(own, v.Assignee != "", o.Project != "", authz.ActionCreateProposed)
			}
			return editActions(own, v.Assignee != "", o.Project != "")
		},
		Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			it, err := build(tx, v, o.ID)
			if err != nil {
				return err
			}
			if Internal(it.Kind) {
				return engineOwned("a "+string(it.Kind)+" item is created by the flow engine only", "turns and plan units are made by a running flow (apa flow start)")
			}
			if err := checkOrigin(it.Origin); err != nil {
				return err
			}
			reason := v.Reason
			if reason == "" {
				reason = "created"
			}
			if e := domain.CheckEntry(it, it.Phase, reason, !blank(v.Evidence)); e != nil {
				return e
			}
			if err := checkAskWrite(nil, it.Ask); err != nil {
				return err
			}
			return s.check(tx, it)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			// proposal 对外只读，只有入站流水线（内核身份）能写（附录 B.2）。
			if v.Proposal != nil && c.Caller.Actor.Type != domain.ActorSystem {
				return nil, invalid("proposal is written by the inbound pipeline only")
			}
			if err := askCodeBy(c.Caller, nil, v.Ask); err != nil {
				return nil, err
			}
			built, err := build(c.Tx, v, c.Object.ID)
			if err != nil {
				return nil, err
			}
			if err := askNewBy(c.Caller, nil, built.Ask); err != nil {
				return nil, err
			}
			if err := s.checkInterestProposal(c.Tx, c.Caller, built, c.Now()); err != nil {
				return nil, err
			}
			it := stamped(interestNext(domain.Item{}, openCandidate(built, c.Now()), c.Now()), c.Now())
			it.ChainDepth = c.ChainDepth
			if err := save(c.Tx, it); err != nil {
				return nil, err
			}
			if err := syncTimer(c.Tx, domain.Item{}, it); err != nil {
				return nil, err
			}
			reason := v.Reason
			if reason == "" {
				reason = "created"
			}
			return ref{it.ID}, emit(c, domain.EvItemCreated, reason, v.Evidence, payload{Op: "create", Item: it})
		}}
}

func (s *svc) update() command.Spec {
	plan := func(tx *store.Tx, in json.RawMessage) (cur, next domain.Item, reason string, patch map[string]json.RawMessage, err error) {
		var id string
		if id, reason, patch, err = parsePatch(in); err != nil {
			return
		}
		if cur, err = Get(tx, id); err != nil {
			return
		}
		next, err = applyPatch(cur, patch)
		return
	}
	return command.Spec{Name: "item.update", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		GroupFor: func(tx *store.Tx, c command.Caller, _ authz.Object, in json.RawMessage) (authz.Group, error) {
			cur, next, _, patch, err := plan(tx, in)
			if err != nil {
				return authz.GroupOrganize, err
			}
			g := interestGroup(authz.GroupOrganize, cur, next, s.now())
			if _, chosen := patch["preferred_executor"]; chosen {
				// One command is checked against one group: an Agent writing the executor ("Change routines", §14.3)
				// together with an interest change that is "Decide for me" would pass on either group alone, so the two
				// are written by separate commands.
				if g == authz.GroupDecide && c.Actor.Type != domain.ActorSystem && c.Level != authz.LevelWeb {
					return g, invalid("preferred_executor and a \"Decide for me\" change to an interest are written by separate item.update commands")
				}
				return authz.GroupRules, nil // 指定由哪个执行者来做是改日常（§14.3）
			}
			return g, nil
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			cur, next, _, patch, err := plan(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			o, err := object(tx, cur, next)
			if _, p := patch["project"]; p && err == nil {
				err = withFollowers(tx, &o, cur.ID, next.Project)
			}
			return o, err
		},
		Actions: func(tx *store.Tx, c command.Caller, o authz.Object, in json.RawMessage) []authz.Action {
			_, _, _, patch, _ := plan(tx, in)
			_, a := patch["assignee"]
			_, p := patch["project"]
			return editActions(boundOr(tx, c, o), a, p)
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			cur, next, _, _, err := plan(tx, in)
			if err != nil {
				return err
			}
			if next.Project != cur.Project {
				if err := checkFollows(tx, cur); err != nil {
					return err
				}
			}
			// A spec without unit keeps the stored one (keepKernelKeys); writing a different one is refused.
			if nv, wrote := specKey(next.Spec, "unit"); wrote && cur.Kind == domain.KindFlowUnit {
				if cv, _ := specKey(cur.Spec, "unit"); !reflect.DeepEqual(cv, nv) {
					return unitOwned()
				}
			}
			if err := checkAskWrite(cur.Ask, next.Ask); err != nil {
				return err
			}
			return s.check(tx, next)
		},
		Apply: func(c *command.Ctx) (any, error) {
			cur, next, reason, patch, err := plan(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			if next.Ask != nil {
				if err := askCodeBy(c.Caller, cur.Ask, &next.Ask.AskInput); err != nil {
					return nil, err
				}
				if err := askClassBy(c.Caller, cur.Ask, &next.Ask.AskInput); err != nil {
					return nil, err
				}
				if err := askNewBy(c.Caller, cur.Ask, next.Ask); err != nil {
					return nil, err
				}
			}
			// spec.flow (and a turn's spec.turn and spec.result) are written by the flow engine only (§6.3): an edit keeps them as stored.
			if _, wroteSpec := patch["spec"]; wroteSpec {
				if next.Spec, err = keepKernelKeys(cur.Kind, cur.Spec, next.Spec); err != nil {
					return nil, err
				}
				next = keepEvidence(cur, next)
			}
			next = stamped(interestNext(cur, next, c.Now()), c.Now())
			if err := save(c.Tx, next); err != nil {
				return nil, err
			}
			if err := syncTimer(c.Tx, cur, next); err != nil {
				return nil, err
			}
			if err := emit(c, domain.EvItemUpdated, reason, "", payload{Op: "update", Before: &cur, Item: next}); err != nil {
				return nil, err
			}
			if _, p := patch["project"]; !p {
				return ref{next.ID}, nil
			}
			return ref{next.ID}, follow(c, next) // 写了 project 就让后代对齐，同值重存也补齐早先没跟过去的
		}}
}

// unitOwned refuses a write of a plan unit's phase or spec.unit: only the flow engine writes them (§6.3, §7.3).
func unitOwned() error {
	return engineOwned("a plan unit's phase and spec.unit are written by the flow engine only", "change the plan with apa flow amend, or stop the flow with apa flow stop")
}

// specKey returns the decoded value of key in spec, and whether spec has it (an explicit null counts). Decoded values
// compare by meaning: key order and spacing do not make a different unit.
func specKey(spec json.RawMessage, key string) (any, bool) {
	var m map[string]any
	if json.Unmarshal(spec, &m) != nil {
		return nil, false
	}
	v, ok := m[key]
	return v, ok
}

// checkFollows：有父事项的委派子事项跟随所属事项的项目，不能单独移走，否则即可绕过允许的执行者名单（§7.5）。
// 移动所属事项时它跟着搬（follow）。
func checkFollows(tx *store.Tx, it domain.Item) error {
	if it.Kind != domain.KindDelegation {
		return nil
	}
	parent, has, err := ParentOf(tx, it.ID)
	if err != nil || !has {
		return err
	}
	return domain.NewError(domain.CodeInvalidRequest, "a delegated item follows its parent item's project and cannot be moved on its own",
		"move the parent item "+parent+"; its child items follow it")
}

// descendants 是经 parent 关系可达的全部后代事项（广度优先）。
func descendants(tx *store.Tx, id string) ([]domain.Item, error) {
	var out []domain.Item
	seen := map[string]bool{id: true}
	for queue := []string{id}; len(queue) > 0; queue = queue[1:] {
		cs, err := Children(tx, queue[0])
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if !seen[c.ID] {
				seen[c.ID] = true
				out = append(out, c)
				queue = append(queue, c.ID)
			}
		}
	}
	return out, nil
}

// follow 在同一事务里把后代事项改到 next 的项目：每条各记一条 item.updated 并各自加版本（§7.5）。
// 撤销所属事项的移动也走这里，后代随之回到原项目。
func follow(c *command.Ctx, next domain.Item) error {
	ds, err := descendants(c.Tx, next.ID)
	if err != nil {
		return err
	}
	for _, d := range ds {
		if d.Project == next.Project {
			continue
		}
		moved := d
		moved.Project = next.Project
		moved = stamped(moved, c.Now())
		if err := save(c.Tx, moved); err != nil {
			return err
		}
		if _, err := command.Bump(c.Tx, d.ID); err != nil { // 后代不是本命令的授权对象，版本自己加
			return err
		}
		if err := emit(c, domain.EvItemUpdated, "follows parent item "+next.ID, "", payload{Op: "update", Before: &d, Item: moved}); err != nil {
			return err
		}
	}
	return nil
}

func (s *svc) transition() command.Spec {
	plan := func(tx *store.Tx, in json.RawMessage) (cur, next domain.Item, v transitionIn, err error) {
		if err = decode(in, &v); err != nil {
			return
		}
		if cur, err = Get(tx, v.ID); err != nil {
			return
		}
		next, err = transit(cur, v)
		return
	}
	return command.Spec{Name: "item.transition", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		GroupFor: func(tx *store.Tx, _ command.Caller, _ authz.Object, in json.RawMessage) (authz.Group, error) {
			cur, next, v, err := plan(tx, in)
			if leavesPending(cur.Phase, v.To) {
				return authz.GroupDecide, err
			}
			return interestGroup(authz.GroupOrganize, cur, next, s.now()), err
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			cur, next, _, err := plan(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			return object(tx, cur, next)
		},
		Actions: func(tx *store.Tx, c command.Caller, o authz.Object, in json.RawMessage) []authz.Action {
			cur, _, v, _ := plan(tx, in)
			as := editActions(boundOr(tx, c, o), false, false)
			if leavesPending(cur.Phase, v.To) {
				as = append(as, authz.ActionAnswerDecision)
			}
			// 只限本人回答的问题不能绕道转阶段（§14.3）。The kernel itself (not a rule, which an Agent may write) may still
			// drop such an item without answering it: a feed edition that a run left asking is dropped (§7.3).
			kernelDrop := c.Actor.Type == domain.ActorSystem && c.Actor.Via != domain.ViaRule && v.To == domain.PhaseDropped
			if cur.Phase == domain.PhaseNeedsInput && cur.Ask != nil && cur.Ask.PersonOnly() && !kernelDrop {
				as = append([]authz.Action{authz.ActionPersonOnly}, as...)
			}
			return as
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			cur, next, v, err := plan(tx, in)
			if err != nil {
				return err
			}
			if cur.Kind == domain.KindFlowUnit {
				return unitOwned()
			}
			if cur.Phase == v.To {
				return invalid("item is already in phase " + string(v.To))
			}
			if e := domain.CheckEntry(next, v.To, v.Reason, !blank(v.Evidence)); e != nil {
				return e
			}
			return s.check(tx, next)
		},
		Apply: func(c *command.Ctx) (any, error) {
			cur, next, v, err := plan(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			if err := interestByAgent(c.Caller, cur, v.To); err != nil {
				return nil, err
			}
			next = stamped(interestNext(cur, next, c.Now()), c.Now())
			if err := save(c.Tx, next); err != nil {
				return nil, err
			}
			if err := syncTimer(c.Tx, cur, next); err != nil {
				return nil, err
			}
			return ref{next.ID}, emit(c, domain.EvItemPhaseChanged, v.Reason, v.Evidence, payload{Op: "transition", Before: &cur, Item: next})
		}}
}

func (s *svc) relate() command.Spec {
	parse := func(in json.RawMessage) (relateIn, error) {
		var v relateIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "item.relate", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			cur, err := Get(tx, v.From)
			if err != nil {
				return authz.Object{}, err
			}
			return object(tx, cur, cur)
		},
		Actions: func(tx *store.Tx, c command.Caller, o authz.Object, _ json.RawMessage) []authz.Action {
			return editActions(boundOr(tx, c, o), false, false)
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			if v.Key != "" || v.Domain != "" {
				return validateKey(tx, v)
			}
			rel := domain.Relation{Type: v.Type, From: v.From, To: v.To}
			switch {
			case blank(v.Type) || strings.ContainsAny(v.Type, " \t\r\n"):
				return invalid("relation type is required and must not contain whitespace")
			case v.From == v.To:
				return invalid("an item cannot be related to itself")
			}
			if _, err := Get(tx, v.To); err != nil {
				// 事项与材料同样用类型化关系（§6.3）：终点可以是材料，但材料不能当父事项。
				if !isNotFound(err) {
					return err
				}
				if _, merr := materials.Get(tx, v.To); merr != nil {
					return domain.NewError(domain.CodeNotFound, v.To+" is neither an item nor a material", "list items or materials and retry")
				}
				if v.Type == domain.RelParent {
					return invalid("a material cannot be a parent; use basis, output or minutes")
				}
			}
			has, err := hasRelation(tx, rel)
			if err != nil {
				return err
			}
			switch {
			case v.Remove && !has:
				return domain.NewError(domain.CodeNotFound, "relation does not exist", "list the item's relations")
			case !v.Remove && has:
				return conflict("relation already exists", "nothing to do")
			case !v.Remove && v.Type == domain.RelParent:
				return noParentCycle(tx, v.From, v.To)
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			rel := domain.Relation{Type: v.Type, From: v.From, To: v.To}
			cur, err := Get(c.Tx, v.From)
			if err != nil {
				return nil, err
			}
			if v.Key != "" {
				k := Correlation{Domain: v.Domain, Key: v.Key}
				if err := setCorrelation(c.Tx, cur.ID, k, v.Remove); err != nil {
					return nil, err
				}
				cur = stamped(cur, c.Now())
				if err := save(c.Tx, cur); err != nil {
					return nil, err
				}
				return ref{cur.ID}, emit(c, domain.EvItemUpdated, v.Reason, "", payload{Op: "relate", Item: cur, Key: &k, Remove: v.Remove})
			}
			if err := setRelation(c.Tx, rel, v.Remove); err != nil {
				return nil, err
			}
			cur = stamped(cur, c.Now()) // 关系变更也加版本、也是一条事项事件
			if err := save(c.Tx, cur); err != nil {
				return nil, err
			}
			return ref{cur.ID}, emit(c, domain.EvItemUpdated, v.Reason, "", payload{Op: "relate", Item: cur, Relation: &rel, Remove: v.Remove})
		}}
}

// validateKey：登记或移除关联键。键不与关系的 To、Type 混用；重复登记与移除不存在的键都明确报错。
func validateKey(tx *store.Tx, v relateIn) error {
	k := Correlation{Domain: v.Domain, Key: v.Key}
	if err := checkCorrelation(k); err != nil {
		return err
	}
	if v.To != "" || v.Type != "" {
		return invalid("--key cannot be combined with --to or --type")
	}
	has, err := hasCorrelation(tx, v.From, k)
	switch {
	case err != nil:
		return err
	case v.Remove && !has:
		return domain.NewError(domain.CodeNotFound, "correlation key is not registered on this item", "read the item's correlation keys")
	case !v.Remove && has:
		return conflict("correlation key is already registered", "nothing to do")
	}
	return nil
}

// noParentCycle：把 child 挂到 parent 下，不能让 child 成为 parent 的祖先。
func noParentCycle(tx *store.Tx, child, parent string) error {
	for seen, cur := map[string]bool{}, parent; cur != ""; {
		if cur == child {
			return invalid("parent relation would create a cycle")
		}
		if seen[cur] {
			return nil
		}
		seen[cur] = true
		up, err := allRelations(tx, "WHERE type = ? AND from_id = ? ", domain.RelParent, cur)
		if err != nil {
			return err
		}
		cur = ""
		if len(up) > 0 {
			cur = up[0].To
		}
	}
	return nil
}

// revertPlan 是一次撤销要做的事：恢复 next，或把一条关系变更取反。
type revertPlan struct {
	cur, next domain.Item
	rel       *domain.Relation
	remove    bool
}

// revertible 是可撤销的事件类型；decision.resolved 的快照带变更前的事项，恢复它即恢复未回答的 ask（§6.4）。
// 外部副作用（已发出的消息等）不在账本里，撤销不碰。
// decision.routed 里自治约定自动定下的那种（op decision.autonomy，§7.2）也可撤销：快照的 before 是本该交给本人的问题，
// 恢复它就把原待决改为本人定的问题。
var revertible = []string{domain.EvItemUpdated, domain.EvItemPhaseChanged, domain.EvDecisionResolved, domain.EvDecisionRouted}

// opRoutedAutonomy 是 decisions.OpRoutedAutonomy（本包不能 import decisions）。
const opRoutedAutonomy = "decision.autonomy"

// decidedByAutonomy reports whether e is a decision the autonomy policy settled (decision.routed, op decision.autonomy):
// the policy decided it, whoever wrote the question, so every row of *Decided for you* is revertible (§7.2), also when
// the owner on the Web asked it.
func decidedByAutonomy(e domain.Event) bool {
	var p struct {
		Op string `json:"op"`
	}
	return e.Type == domain.EvDecisionRouted && json.Unmarshal(e.Payload, &p) == nil && p.Op == opRoutedAutonomy
}

// leavesPending：离开"建议"（立项或丢弃）与离开"等你决定"（回答）是二档，不论走哪条命令（§14.3）。
// 离开建议、等你决定或待验收是替本人拍板（"替我拍板"组）：Agent 替本人验收也一样。
func leavesPending(from, to domain.Phase) bool {
	return (from == domain.PhaseProposed || from == domain.PhaseNeedsInput || from == domain.PhaseReview) && to != from
}

// planRevert 找出要撤销的事件。只撤销 agent 做的、且是该事项最新的一次事项变更：
// 反向命令恢复的是变更前的快照，后面还有别的改动时直接恢复会把它们一并抹掉。
func planRevert(tx *store.Tx, in revertIn) (revertPlan, error) {
	var rp revertPlan
	cur, err := Get(tx, in.ID)
	if err != nil {
		return rp, err
	}
	es, err := eventlog.ReadObject(tx, in.ID)
	if err != nil {
		return rp, err
	}
	var target, last *eventlog.Entry
	for i := range es {
		if es[i].Event.Seq == in.Seq {
			target = &es[i]
		}
		if slices.Contains(itemEvents, es[i].Event.Type) {
			last = &es[i]
		}
	}
	switch {
	case target == nil:
		return rp, domain.NewError(domain.CodeNotFound, "event does not belong to this item", "read the item's timeline")
	case target.Tombstone || !slices.Contains(revertible, target.Event.Type):
		return rp, invalid("only item updates, phase changes and decisions can be reverted")
	case target.Event.Actor.Type != domain.ActorAgent && target.Event.Actor.Type != domain.ActorSystem && !decidedByAutonomy(target.Event):
		return rp, invalid("only changes made by an agent or the kernel can be reverted")
	case last == nil || last.Event.Seq != target.Event.Seq:
		return rp, conflict("later changes exist on this item", "revert the later changes first")
	}
	var p payload
	if err := json.Unmarshal(target.Event.Payload, &p); err != nil {
		return rp, invalid("event payload cannot be reverted")
	}
	p.restore() // newer events leave an unchanged body and summary out of before; older ones carry them
	rp.cur, rp.next = cur, cur
	switch {
	case p.Op == "relate" && p.Relation != nil:
		rp.rel, rp.remove = p.Relation, !p.Remove
	case (p.Op == "update" || p.Op == "transition" || p.Op == "decision.answer" || p.Op == "proposal.accept" || p.Op == "proposal.dismiss" ||
		p.Op == opRoutedAutonomy) && p.Before != nil:
		rp.next = *p.Before
		rp.next.ItemKernelState = cur.ItemKernelState // 内核字段不回退
	default:
		return rp, invalid("event payload cannot be reverted")
	}
	return rp, nil
}

func (s *svc) revert() command.Spec {
	parse := func(in json.RawMessage) (revertIn, error) {
		var v revertIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "item.revert", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/audit?view=agents",
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			rp, err := planRevert(tx, v)
			if err != nil {
				return authz.Object{}, err
			}
			o, err := object(tx, rp.cur, rp.next)
			if rp.next.Project != rp.cur.Project && err == nil {
				err = withFollowers(tx, &o, rp.cur.ID, rp.next.Project)
			}
			return o, err
		},
		Actions: func(tx *store.Tx, _ command.Caller, _ authz.Object, in json.RawMessage) []authz.Action {
			as := []authz.Action{authz.ActionChangeSettings}
			v, _ := parse(in)
			if rp, err := planRevert(tx, v); err == nil {
				switch {
				case rp.next.Assignee != rp.cur.Assignee:
					as = append(as, authz.ActionReassign)
				case rp.next.Project != rp.cur.Project:
					as = append(as, authz.ActionMoveIntoProject)
				}
			}
			return as
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			rp, err := planRevert(tx, v)
			if err != nil {
				return err
			}
			if rp.next.Project != rp.cur.Project {
				if err := checkFollows(tx, rp.cur); err != nil {
					return err
				}
			}
			return s.check(tx, rp.next)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			rp, err := planRevert(c.Tx, v)
			if err != nil {
				return nil, err
			}
			rp.next = stamped(interestNext(rp.cur, rp.next, c.Now()), c.Now())
			if err = save(c.Tx, rp.next); err == nil {
				if rp.rel != nil {
					err = setRelation(c.Tx, *rp.rel, rp.remove)
				} else {
					err = syncTimer(c.Tx, rp.cur, rp.next)
				}
			}
			if err != nil {
				return nil, err
			}
			typ := domain.EvItemUpdated
			if rp.next.Phase != rp.cur.Phase {
				typ = domain.EvItemPhaseChanged
			}
			reason := v.Reason
			if reason == "" {
				reason = "revert of event " + strconv.FormatInt(v.Seq, 10)
			}
			if err := emit(c, typ, reason, "", payload{Op: "revert", Before: &rp.cur, Item: rp.next, Relation: rp.rel, Remove: rp.remove, Reverts: v.Seq}); err != nil {
				return nil, err
			}
			if rp.next.Project == rp.cur.Project {
				return ref{rp.next.ID}, nil
			}
			return ref{rp.next.ID}, follow(c, rp.next)
		}}
}
