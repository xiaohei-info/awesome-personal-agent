// Package instances 是能力包实例（设计 §6.12、附录 C.10）：用户建的具体定时或提醒，一条账本记录。
// instance.create/update/toggle 按包声明的 instance_params（JSON Schema）校验参数，
// 并在同一事务里把 `schedule` 落为 Timer（§6.8）；到期的系统命令经 HandleTimer 记成 instance.fired 事件，
// 由主动服务的规则执行消费（kernel/rules：按包里实例驱动的时钟规则执行动作）。同一周期只触发一次、错过只补最近一次由时钟保证。
package instances

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Module 是本模块在存储层登记的迁移。
var Module = store.Module{Name: "instances", Migrations: []store.Migration{{
	Version: 1, Name: "create-instance",
	SQL: `CREATE TABLE instances_instance (
	id TEXT PRIMARY KEY,
	pack TEXT NOT NULL,
	project TEXT NOT NULL,
	params TEXT NOT NULL,
	enabled INTEGER NOT NULL
) WITHOUT ROWID;`,
}}}

// Instance 是账本里的一条实例。
type Instance struct {
	ID      string          `json:"id"`
	Pack    string          `json:"pack"`
	Project string          `json:"project,omitempty"`
	Params  json.RawMessage `json:"params"`
	Enabled bool            `json:"enabled"`
}

// 实例事件类型。它们写进账本（不变量 1），但不在 B.4 的对外稳定集合里，订阅方看不到；
// 要对外开放须先改附录 B.4 与 domain.RegisteredEventTypes。
const (
	EvCreated = "instance.created"
	EvUpdated = "instance.updated"
	EvToggled = "instance.toggled"
	EvFired   = "instance.fired" // 到期或"立即跑一次"（instance.run）
)

// Packs 是实例读取包声明的来源（packs.Loader 满足）。
type Packs interface {
	Get(name string) (*packs.Pack, bool)
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

func isCode(err error, c domain.Code) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == c
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ins_" + hex.EncodeToString(b), nil
}

// timerID 是实例 Timer 的 id；一个实例至多一个 Timer。
func timerID(instance string) string { return "instance_" + instance }

// ---- 读 ----

// Get 读一条实例，不存在返回 not_found。
func Get(tx *store.Tx, id string) (Instance, error) {
	l, err := query(tx, `SELECT id, pack, project, params, enabled FROM instances_instance WHERE id = ?`, id)
	if err != nil {
		return Instance{}, err
	}
	if len(l) == 0 {
		return Instance{}, domain.NewError(domain.CodeNotFound, "instance "+id+" does not exist", "list instances and retry")
	}
	return l[0], nil
}

// List 按 id 排序返回全部实例。
func List(tx *store.Tx) ([]Instance, error) {
	return query(tx, `SELECT id, pack, project, params, enabled FROM instances_instance ORDER BY id`)
}

func query(tx *store.Tx, sql string, args ...any) ([]Instance, error) {
	r, err := tx.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Instance
	for r.Next() {
		var (
			in     Instance
			params string
			en     int64
		)
		if err := r.Scan(&in.ID, &in.Pack, &in.Project, &params, &en); err != nil {
			return nil, err
		}
		in.Params, in.Enabled = json.RawMessage(params), en != 0
		out = append(out, in)
	}
	return out, r.Err()
}

func save(tx *store.Tx, in Instance) error {
	en := 0
	if in.Enabled {
		en = 1
	}
	_, err := tx.Exec(`INSERT INTO instances_instance (id, pack, project, params, enabled) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET project = excluded.project, params = excluded.params, enabled = excluded.enabled`,
		in.ID, in.Pack, in.Project, string(in.Params), en)
	return err
}

// ---- 校验与落 Timer ----

type svc struct{ packs Packs }

// check 按包的 instance_params 校验参数；包不存在、包没声明实例参数、参数不符都拒绝。
func (s *svc) check(tx *store.Tx, in Instance) error {
	p, ok := s.packs.Get(in.Pack)
	if !ok {
		return invalid("pack " + in.Pack + " is not loaded")
	}
	if p.InstanceParams == nil {
		return invalid("pack " + in.Pack + " declares no instance_params")
	}
	var v any
	if err := json.Unmarshal(in.Params, &v); err != nil {
		return invalid("params is not valid JSON")
	}
	if err := items.ValidateAgainst(p.InstanceParams, v); err != nil {
		return invalid("params do not match instance_params of pack " + in.Pack + ": " + err.Error())
	}
	if _, _, err := plan(in, time.Time{}); err != nil {
		return err
	}
	var ins struct {
		Instruction string `json:"instruction"`
	}
	if json.Unmarshal(in.Params, &ins) == nil && utf8.RuneCountInString(ins.Instruction) > packs.MaxInstructionRunes {
		return invalid(fmt.Sprintf("instruction is longer than %d characters", packs.MaxInstructionRunes))
	}
	if err := checkGoal(tx, in); err != nil {
		return err
	}
	if in.Project != "" {
		if _, err := projects.Get(tx, in.Project); err != nil {
			if isCode(err, domain.CodeNotFound) {
				return invalid("project " + in.Project + " does not exist")
			}
			return err
		}
	}
	return nil
}

// GoalOf returns the goal item a schedule is bound to (instance parameter goal, §7.3, Appendix C.10); empty when
// the parameter is absent. Any pack may declare it; the kernel only reads this one key.
func GoalOf(params json.RawMessage) string {
	var p struct {
		Goal string `json:"goal"`
	}
	_ = json.Unmarshal(params, &p)
	return p.Goal
}

// ForGoal returns the schedules bound to goal, enabled or not.
func ForGoal(tx *store.Tx, goal string) ([]Instance, error) {
	all, err := List(tx)
	if err != nil {
		return nil, err
	}
	var out []Instance
	for _, in := range all {
		if GoalOf(in.Params) == goal {
			out = append(out, in)
		}
	}
	return out, nil
}

// checkGoal: a schedule bound to a goal points to an existing, unfinished goal item, belongs to the goal's project,
// and is the only schedule of that goal, so each period creates at most one round under it.
func checkGoal(tx *store.Tx, in Instance) error {
	goal := GoalOf(in.Params)
	if goal == "" {
		return nil
	}
	it, err := items.Get(tx, goal)
	if isCode(err, domain.CodeNotFound) {
		return invalid("goal " + goal + " does not exist")
	}
	if err != nil {
		return err
	}
	switch {
	case it.Kind != domain.KindGoal:
		return invalid("item " + goal + " is not a goal; promote it first (item.promote)")
	case it.Phase.Terminal():
		return domain.NewError(domain.CodeConflict, "goal "+goal+" has ended", "reopen the goal before scheduling its follow-ups")
	case in.Project != it.Project:
		return invalid("a goal's schedule belongs to the goal's project " + it.Project)
	}
	if in.Pack == "goal" {
		var gs struct {
			Mode string `json:"mode"`
		}
		_ = json.Unmarshal(it.Spec, &gs)
		if gs.Mode != "drive" {
			if s, ok, _ := schedule(in.Params); !ok || len(bytes.TrimSpace([]byte(s))) == 0 {
				return invalid("schedule is required for a watch-mode goal")
			}
		}
	}
	others, err := ForGoal(tx, goal)
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID != in.ID {
			return domain.NewError(domain.CodeConflict, "goal "+goal+" already has schedule "+o.ID, "change that schedule instead of adding another")
		}
	}
	return nil
}

// withGoalProject fills the project of a goal-bound schedule from its goal when the caller did not give one.
func withGoalProject(tx *store.Tx, in *Instance) {
	if goal := GoalOf(in.Params); goal != "" && in.Project == "" {
		if it, err := items.Get(tx, goal); err == nil {
			in.Project = it.Project
		}
	}
}

// alignGoalProject sets the project of a goal-bound schedule to the goal's current project.
func alignGoalProject(tx *store.Tx, in *Instance) {
	if goal := GoalOf(in.Params); goal != "" {
		if it, err := items.Get(tx, goal); err == nil {
			in.Project = it.Project
		}
	}
}

// plan 把 params.schedule 译成 Timer 的形状：Go 时长（如 "24h"）或 5 段 cron 是周期定时，从 now 起算；
// RFC3339 时刻是一次性提醒。没有 schedule 则不落 Timer。
func plan(in Instance, now time.Time) (t domain.Timer, ok bool, err error) {
	s, ok, err := schedule(in.Params)
	if err != nil || !ok {
		return t, false, err
	}
	if at, perr := time.Parse(time.RFC3339, s); perr == nil {
		return domain.Timer{Kind: domain.TimerRemind, At: at}, true, nil
	}
	at, perr := clock.Start(s, now)
	if perr != nil {
		return t, false, invalid("schedule " + s + " must be a positive duration like 24h, a 5-field cron expression like 0 8 * * 1-5, or an RFC3339 time")
	}
	return domain.Timer{Kind: domain.TimerRecur, At: at, Recurrence: s}, true, nil
}

// schedule 取 params.schedule；没有返回 ok=false，存在但不是字符串是错误（否则实例会静默没有 Timer）。
func schedule(params json.RawMessage) (s string, ok bool, err error) {
	var p struct {
		Schedule json.RawMessage `json:"schedule"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.Schedule) == 0 {
		return "", false, nil // params 不是对象或没有 schedule：校验另有人管
	}
	if json.Unmarshal(p.Schedule, &s) != nil {
		return "", false, invalid("schedule must be a string")
	}
	return s, true, nil
}

// rearm 在 tx 内按实例当前状态重排 Timer：先撤旧的，启用且有 schedule 才建新的。
// fresh=false 用于重新启用：已过去的一次性时刻不再重建，否则已经触发过的提醒会再触发一次。
func rearm(tx *store.Tx, in Instance, now time.Time, fresh bool) error {
	if err := clock.Cancel(tx, timerID(in.ID)); err != nil && !isCode(err, domain.CodeNotFound) {
		return err
	}
	if !in.Enabled {
		return nil
	}
	t, ok, err := plan(in, now)
	if err != nil || !ok || (!fresh && t.Kind == domain.TimerRemind && !t.At.After(now)) {
		return err
	}
	t.ID, t.Target = timerID(in.ID), in.ID
	_, err = clock.Add(tx, t)
	return err
}

func emit(c *command.Ctx, typ, reason string, in Instance) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: typ, Object: in.ID, Reason: reason, Payload: b})
	return err
}

func decode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad input: " + err.Error())
	}
	return nil
}

// ---- 命令 ----

type createIn struct {
	Pack    string          `json:"pack"`
	Params  json.RawMessage `json:"params"`
	Project string          `json:"project"`
	Enabled *bool           `json:"enabled"` // 缺省启用
}

type updateIn struct {
	ID      string          `json:"id"`
	Params  json.RawMessage `json:"params"`
	Project *string         `json:"project"` // 空串清除
}

type toggleIn struct {
	ID      string `json:"id"`
	Enabled *bool  `json:"enabled"`
	Reason  string `json:"reason"` // optional; recorded as the event reason
}

type ref struct {
	ID string `json:"id"`
}

// Register 在命令执行器上登记实例命令。四条都按 manage_source 授权（§14.3）：本人与 delegate 可，
// worker、observer、运行身份不可；ext 与 webhook 凭据默认不能调用。
// It also subscribes to item commits: when a goal ends (done or dropped), its enabled schedules are turned off
// through instance.toggle, which cancels their timers (§7.3). onError receives failures of that step; nil drops them.
func Register(x *command.Executor, p Packs, onError ...func(command.Commit, error)) error {
	s := &svc{packs: p}
	for _, sp := range []command.Spec{s.create(), s.update(), s.toggle(), s.run()} {
		if err := x.Register(sp); err != nil {
			return err
		}
	}
	x.OnCommit(func(c command.Commit) {
		if !goalEnders[c.Command] && !goalMovers[c.Command] || c.Object == "" {
			return
		}
		var err error
		if goalEnders[c.Command] {
			err = StopEndedGoal(context.Background(), x, c.Object)
		}
		if goalMovers[c.Command] {
			err = errors.Join(err, SyncGoalProject(context.Background(), x, c.Object))
		}
		if err != nil {
			for _, f := range onError {
				f(c, err)
			}
		}
	})
	return nil
}

// goalEnders are the commands whose commit can leave a goal done or dropped.
// item.revert can take the goal kind away (undoing the promotion) and purge.object removes the goal; both leave
// its schedules without a goal, so they are turned off too.
var goalEnders = map[string]bool{"item.transition": true, "decision.answer": true, "item.revert": true, "purge.object": true}

// goalMovers are the commands whose commit can move a goal to another project.
var goalMovers = map[string]bool{"item.update": true, "item.revert": true}

// SyncGoalProject moves the schedules of item to the item's project when it is an unfinished goal that has moved,
// so the schedule's rounds, tuning and resume keep working. A finished goal's schedules are aligned when resumed.
func SyncGoalProject(ctx context.Context, x *command.Executor, item string) error {
	var stale []string
	var project string
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if isCode(err, domain.CodeNotFound) || (err == nil && (it.Kind != domain.KindGoal || it.Phase.Terminal())) {
			return nil
		}
		if err != nil {
			return err
		}
		project = it.Project
		ins, err := ForGoal(tx, item)
		for _, in := range ins {
			if in.Project != project {
				stale = append(stale, in.ID)
			}
		}
		return err
	}); err != nil {
		return err
	}
	var errs []error
	for _, id := range stale {
		raw, _ := json.Marshal(map[string]any{"id": id, "project": project})
		_, err := x.Do(ctx, command.Request{Identity: goalStopper, Command: "instance.update", Input: raw,
			Chain: command.Chain{Mode: command.ChainKeep, From: item}})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// goalStopper is the kernel identity that turns off a finished goal's schedules.
var goalStopper = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:instances", Via: domain.ViaClock}, Level: authz.LevelDelegate}

// ReasonGoalEnded is the reason recorded on instance.toggled when a schedule stops because its goal ended.
const ReasonGoalEnded = "goal ended"

// StopEndedGoal turns off the enabled schedules of item when it is a goal that has ended; otherwise it does nothing.
// Turning a schedule off cancels its timer; reopening the goal does not turn it back on (the owner resumes it).
func StopEndedGoal(ctx context.Context, x *command.Executor, item string) error {
	var stop []string
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if err != nil && !isCode(err, domain.CodeNotFound) {
			return err
		}
		// A goal that is still active keeps its schedules; one that ended, is no longer a goal or is gone does not.
		if err == nil && it.Kind == domain.KindGoal && !it.Phase.Terminal() {
			return nil
		}
		ins, err := ForGoal(tx, item)
		for _, in := range ins {
			if in.Enabled {
				stop = append(stop, in.ID)
			}
		}
		return err
	}); err != nil {
		return err
	}
	var errs []error
	for _, id := range stop {
		raw, _ := json.Marshal(map[string]any{"id": id, "enabled": false, "reason": ReasonGoalEnded})
		_, err := x.Do(ctx, command.Request{Identity: goalStopper, Command: "instance.toggle", Input: raw,
			Chain: command.Chain{Mode: command.ChainKeep, From: item}})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func existing(tx *store.Tx, id string) (authz.Object, error) {
	if id == "" {
		return authz.Object{}, invalid("instance id is required")
	}
	if _, err := Get(tx, id); err != nil {
		return authz.Object{}, err
	}
	return authz.Object{ID: id}, nil
}

// agentTier：安排的新建与修改是 3a（改日常）；改了参数里的 executor（后台由谁干）是 3b（§14.3）。
func agentTier(tx *store.Tx, _ command.Caller, obj authz.Object, raw json.RawMessage) (authz.Group, error) {
	var change struct {
		ID     string
		Params json.RawMessage
	}
	_ = json.Unmarshal(raw, &change)
	if len(change.Params) == 0 {
		return authz.GroupRules, nil
	}
	agent := func(params json.RawMessage) string {
		var v struct {
			Executor string `json:"executor"`
		}
		_ = json.Unmarshal(params, &v)
		return v.Executor
	}
	old := ""
	if change.ID != "" {
		in, err := Get(tx, obj.ID)
		if err != nil {
			return authz.GroupAgents, err
		}
		old = agent(in.Params)
	}
	if agent(change.Params) != old {
		return authz.GroupAgents, nil
	}
	return authz.GroupRules, nil
}

func (s *svc) create() command.Spec {
	parse := func(raw json.RawMessage) (createIn, error) {
		var v createIn
		return v, decode(raw, &v)
	}
	instance := func(id string, v createIn) Instance {
		return Instance{ID: id, Pack: v.Pack, Project: v.Project, Params: v.Params, Enabled: v.Enabled == nil || *v.Enabled}
	}
	return command.Spec{Name: "instance.create", Action: authz.ActionManageSource, Group: authz.GroupRules, GroupFor: agentTier, Page: "/briefs/schedule",
		Object: func(_ *store.Tx, raw json.RawMessage) (authz.Object, error) {
			if _, err := parse(raw); err != nil {
				return authz.Object{}, err
			}
			id, err := newID() // 先定 id，授权与拒绝事件才有对象
			return authz.Object{ID: id}, err
		},
		Validate: func(tx *store.Tx, o authz.Object, raw json.RawMessage) error {
			v, _ := parse(raw)
			if len(bytes.TrimSpace(v.Params)) == 0 {
				return invalid("params is required")
			}
			in := instance(o.ID, v)
			withGoalProject(tx, &in)
			return s.check(tx, in)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			in := instance(c.Object.ID, v)
			withGoalProject(c.Tx, &in)
			if err := save(c.Tx, in); err != nil {
				return nil, err
			}
			if err := rearm(c.Tx, in, c.Now(), true); err != nil {
				return nil, err
			}
			return ref{in.ID}, emit(c, EvCreated, "created", in)
		}}
}

func (s *svc) update() command.Spec {
	parse := func(raw json.RawMessage) (updateIn, error) {
		var v updateIn
		if err := decode(raw, &v); err != nil {
			return v, err
		}
		if len(bytes.TrimSpace(v.Params)) == 0 && v.Project == nil {
			return v, invalid("nothing to update")
		}
		return v, nil
	}
	next := func(tx *store.Tx, v updateIn) (Instance, error) {
		in, err := Get(tx, v.ID)
		if err != nil {
			return in, err
		}
		if len(bytes.TrimSpace(v.Params)) != 0 {
			in.Params = v.Params
		}
		if v.Project != nil {
			in.Project = *v.Project
		} else {
			alignGoalProject(tx, &in) // the goal may have moved since the schedule was saved
		}
		withGoalProject(tx, &in)
		return in, nil
	}
	return command.Spec{Name: "instance.update", Action: authz.ActionManageSource, Group: authz.GroupRules, GroupFor: agentTier, Page: "/briefs/schedule",
		Object: func(tx *store.Tx, raw json.RawMessage) (authz.Object, error) {
			v, err := parse(raw)
			if err != nil {
				return authz.Object{}, err
			}
			return existing(tx, v.ID)
		},
		Validate: func(tx *store.Tx, _ authz.Object, raw json.RawMessage) error {
			v, _ := parse(raw)
			in, err := next(tx, v)
			if err != nil {
				return err
			}
			return s.check(tx, in)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			old, err := Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			in, err := next(c.Tx, v)
			if err != nil {
				return nil, err
			}
			if err := save(c.Tx, in); err != nil {
				return nil, err
			}
			// 只有 schedule 变了才重排；改别的参数不能重置周期，也不能让已触发的一次性提醒再触发。
			oldS, _, _ := schedule(old.Params)
			newS, _, _ := schedule(in.Params)
			if oldS != newS {
				if err := rearm(c.Tx, in, c.Now(), true); err != nil {
					return nil, err
				}
			}
			return ref{in.ID}, emit(c, EvUpdated, "updated", in)
		}}
}

func (s *svc) toggle() command.Spec {
	parse := func(raw json.RawMessage) (toggleIn, error) {
		var v toggleIn
		if err := decode(raw, &v); err != nil {
			return v, err
		}
		if v.Enabled == nil {
			return v, invalid("enabled is required")
		}
		return v, nil
	}
	return command.Spec{Name: "instance.toggle", Action: authz.ActionManageSource, Group: authz.GroupRules, Page: "/briefs/schedule",
		Object: func(tx *store.Tx, raw json.RawMessage) (authz.Object, error) {
			v, err := parse(raw)
			if err != nil {
				return authz.Object{}, err
			}
			return existing(tx, v.ID)
		},
		Validate: func(tx *store.Tx, o authz.Object, raw json.RawMessage) error {
			v, _ := parse(raw)
			in, err := Get(tx, o.ID)
			if err != nil || !*v.Enabled || in.Enabled {
				return err
			}
			alignGoalProject(tx, &in) // Apply aligns it, so a goal that moved while finished does not block the resume
			return checkGoal(tx, in) // resuming a goal's schedule needs the goal to be unfinished
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			in, err := Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			if in.Enabled == *v.Enabled {
				return ref{in.ID}, nil // 状态没变：不重排 Timer，周期不被重置
			}
			in.Enabled = *v.Enabled
			if in.Enabled {
				alignGoalProject(c.Tx, &in) // the goal may have moved while it was finished
			}
			if err := save(c.Tx, in); err != nil {
				return nil, err
			}
			if err := rearm(c.Tx, in, c.Now(), false); err != nil {
				return nil, err
			}
			return ref{in.ID}, emit(c, EvToggled, cmp.Or(v.Reason, "toggled"), in)
		}}
}

// run 是"立即跑一次"：以当前时刻为到期时刻记一条 instance.fired，由规则执行照常消费（同一套动作、同一个跳过检查）；
// 不动 Timer，下一个周期照旧。停用的实例也可以手动跑。
func (s *svc) run() command.Spec {
	parse := func(raw json.RawMessage) (ref, error) {
		var v ref
		return v, decode(raw, &v)
	}
	return command.Spec{Name: "instance.run", Action: authz.ActionManageSource, Group: authz.GroupRules, Page: "/briefs/schedule",
		Object: func(tx *store.Tx, raw json.RawMessage) (authz.Object, error) {
			v, err := parse(raw)
			if err != nil {
				return authz.Object{}, err
			}
			return existing(tx, v.ID)
		},
		Apply: func(c *command.Ctx) (any, error) {
			in, err := Get(c.Tx, c.Object.ID)
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(struct {
				Instance
				Due time.Time `json:"due"`
			}{in, c.Now()})
			if err != nil {
				return nil, err
			}
			_, err = c.Emit(domain.Event{Type: EvFired, Object: in.ID, Reason: "run now", Payload: b})
			return ref{in.ID}, err
		}}
}

// ---- 开箱默认安排 ----

// Default 是一条开箱默认安排：包与实例参数（§7.3）。
type Default struct {
	Pack   string
	Params json.RawMessage
}

// Seed 在启动时补建默认安排：某个包从没有过 instance.created 记录（本人自己建过、或已经补建过都算）时才建，
// 所以只建一次，本人停用或删除后不再补回。建实例走 instance.create，操作者是 system（§16.5）。包没加载时跳过。
func Seed(ctx context.Context, x *command.Executor, st *store.Store, p Packs, owner string, ds []Default) error {
	seen := map[string]bool{}
	if err := st.View(ctx, func(tx *store.Tx) error {
		for after := int64(0); ; {
			es, err := eventlog.Query(tx, eventlog.Filter{Type: EvCreated}, after, 500)
			if err != nil || len(es) == 0 {
				return err
			}
			for _, e := range es {
				var in Instance
				if json.Unmarshal(e.Event.Payload, &in) == nil {
					seen[in.Pack] = true
				}
				after = e.Event.Seq
			}
		}
	}); err != nil {
		return err
	}
	system := command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock, OnBehalfOf: owner},
		Level: authz.LevelDelegate}
	for _, d := range ds {
		if _, ok := p.Get(d.Pack); !ok || seen[d.Pack] {
			continue
		}
		raw, err := json.Marshal(map[string]any{"pack": d.Pack, "params": d.Params})
		if err != nil {
			return err
		}
		if _, err := x.Do(ctx, command.Request{Identity: system, Command: "instance.create", Input: raw,
			IdemKey: "defaults:instance:" + d.Pack, Owner: owner}); err != nil {
			return fmt.Errorf("instances: default %s: %w", d.Pack, err)
		}
	}
	return nil
}

// ---- 时钟 ----

// Owns 判断时钟交来的命令是否归本模块；组装处据它在处理器间分派。
func Owns(c clock.Command) bool { return c.TimerID == timerID(c.Target) }

// HandleTimer 是时钟处理器里归实例的部分：到期记一条 instance.fired（事件时间取计划到期时刻），
// 实例已删除或已停用时 Timer 已过期，返回 nil 让时钟清掉它。不是本模块的 Timer 返回错误，由组装处分派。
// 它在时钟交来的事务里直接写事件，不经 command.Do（Do 自己开写事务，嵌套会死锁）；实例本身不变，所以不加版本。
func HandleTimer(tx *store.Tx, c clock.Command) error {
	if c.TimerID != timerID(c.Target) {
		return invalid("timer " + c.TimerID + " is not handled by the instances module")
	}
	in, err := Get(tx, c.Target)
	if isCode(err, domain.CodeNotFound) || (err == nil && !in.Enabled) {
		return nil
	}
	if err != nil {
		return err
	}
	es, err := eventlog.ReadObject(tx, in.ID)
	if err != nil {
		return err
	}
	depth := 0 // 定时不清零，沿用实例最近一条事件的深度（§14.9）
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Event.Type != domain.EvCommandRejected {
			depth = es[i].Event.ChainDepth
			break
		}
	}
	b, err := json.Marshal(struct {
		Instance
		Due time.Time `json:"due"`
	}{in, c.Due})
	if err != nil {
		return err
	}
	_, err = eventlog.Append(tx, domain.Event{Type: EvFired, Object: in.ID, Actor: c.Actor,
		Reason: "timer elapsed", Payload: b, ChainDepth: depth, At: c.Due})
	return err
}

// RemapExecutor 是执行者统一切换的一步（§16.5）：把安排参数里旧的 agent_id（Agent 卡 id）换成 executor
// （m 里没有对应执行者的去掉），每条记一次 instance.updated。只由切换调用；返回改过的安排 id。
func RemapExecutor(tx *store.Tx, m map[string]string, actor domain.Actor, at time.Time) ([]string, error) {
	all, err := List(tx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, in := range all {
		var params map[string]json.RawMessage
		if json.Unmarshal(in.Params, &params) != nil || params["agent_id"] == nil {
			continue
		}
		var old string
		_ = json.Unmarshal(params["agent_id"], &old)
		delete(params, "agent_id")
		if id := m[old]; id != "" {
			params["executor"], _ = json.Marshal(id)
		}
		if in.Params, err = json.Marshal(params); err != nil {
			return nil, err
		}
		if err := save(tx, in); err != nil {
			return nil, err
		}
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		if _, err := eventlog.Append(tx, domain.Event{Type: EvUpdated, Object: in.ID, Actor: actor,
			Reason: "executor switch: agent card → executor", Payload: b, At: at}); err != nil {
			return nil, err
		}
		ids = append(ids, in.ID)
	}
	return ids, nil
}
