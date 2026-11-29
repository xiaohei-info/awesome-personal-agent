package why

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 一条完整链路：本人建事项 → 主会话派给执行者（委派即开工，拉起一次运行）→ 运行写进展、改事项 → 运行结束；
// 旁边还有一条 Agent 的规矩改动与一条被挡下的命令。操作记录、运行轨迹、正在跑读的是同一份账本。
func TestActivityRunTrailAndActive(t *testing.T) {
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, command.Module, clock.Module, proc.Module, items.Module, delegation.Module, executors.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e := tenv{t, s}
	session := domain.Actor{Type: domain.ActorAgent, Principal: "cred_main", Via: domain.ViaCLI, Session: "s1"}
	parent := e.item("改诊断页", domain.PhaseOpen, "", 0, owner, "new")
	child := e.item("诊断页整合", domain.PhaseOpen, parent, time.Minute, session, "delegate")

	var run domain.Run
	e.do(func(tx *store.Tx) (err error) {
		run, err = proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Runner: "task", Target: child, TimeoutSec: 600,
			AgentSnapshot: &domain.AgentSnapshot{AgentID: "paseo", AgentName: "team", Executor: "team", ConfiguredModel: "m1", ModelFrom: "executor",
				ConfiguredThinking: "high", ThinkingFrom: "settings"}}, Spec: proc.Spec{Command: []string{"true"}}}, t0)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE outcall_run SET state = 'running', started_at = ? WHERE id = ?", t0.Add(2*time.Minute).UnixNano(), run.ID)
		return err
	})
	evAt := func(at time.Duration, typ, object string, actor domain.Actor, basis *domain.Basis, payload string) {
		e.do(func(tx *store.Tx) error {
			_, err := eventlog.Append(tx, domain.Event{Type: typ, Object: object, Actor: actor, Basis: basis, Payload: []byte(payload), At: t0.Add(at)})
			return err
		})
	}
	// 委派即开工的拉起只记一条：子事项上带运行的 delegation.dispatched。旧版本另在父事项上记的 background.launched 不再单列。
	evAt(2*time.Minute, evDispatched, child, session, &domain.Basis{Command: "delegate.create", Agent: "hermes"}, `{"dispatch":{"executor":"team","run":"`+run.ID+`"}}`)
	evAt(2*time.Minute, evBgLaunched, parent, session, &domain.Basis{Command: "delegate.create", Agent: "hermes"}, `{"run_id":"`+run.ID+`","runner":"task"}`)
	runner := domain.Actor{Type: domain.ActorAgent, Principal: "run:" + run.ID, Via: domain.ViaCLI, Run: run.ID}
	evAt(3*time.Minute, domain.EvItemProgressAdded, child, runner, &domain.Basis{Agent: "paseo"}, `{"op":"progress","progress":{"id":"p1","text":"开工"}}`)
	e.revise(child, "update", domain.EvItemUpdated, 4*time.Minute, runner, "summary", func(it *domain.Item) { it.Summary = "做完一半" })
	evAt(5*time.Minute, domain.EvRuleModeChanged, "rule:x", session, &domain.Basis{Command: "rule.set_mode", Tier: string(authz.GroupRules), Agent: "hermes"}, `{"rule":"x","from":"off","to":"auto"}`)
	evAt(6*time.Minute, domain.EvCommandRejected, child, session, nil, `{}`)
	evAt(7*time.Minute, domain.EvRunFinished, child, domain.Actor{Type: domain.ActorAgent, Principal: "agent:background", Via: domain.ViaClock, Run: run.ID}, nil, `{"run_id":"`+run.ID+`","category":"background","state":"succeeded"}`)

	activity := func(r ActivityRequest) []Row {
		t.Helper()
		r.Actor, r.Level = owner, authz.LevelWeb
		var out Activity
		if err := s.View(ctx, func(tx *store.Tx) (err error) { out, err = ActivityOf(tx, policy.Policy{}, r); return }); err != nil {
			t.Fatal(err)
		}
		return out.Entries
	}
	kinds := func(rows []Row) (out []string) {
		for _, r := range rows {
			out = append(out, r.Kind)
		}
		return
	}

	all := activity(ActivityRequest{Rules: true})
	for _, r := range all {
		if r.Kind == KRun {
			t.Fatalf("run start and finish belong to the run log, not the activity feed: %v", kinds(all))
		}
	}
	var progress, edit *Row
	for i := range all {
		switch all[i].Kind {
		case KProgress:
			progress = &all[i]
		case KEdited:
			edit = &all[i]
		}
	}
	if progress == nil || progress.Run == nil || progress.Run.Model != "m1" || progress.Run.ModelFrom != "executor" || progress.Run.Thinking != "high" ||
		progress.Run.ThinkingFrom != "settings" || progress.Agent != "paseo" || progress.On == nil || progress.On.Title != "诊断页整合" {
		t.Fatalf("progress row: %+v", progress)
	}
	if edit == nil || edit.Revert == nil || !edit.Revert.OK {
		t.Fatalf("an Agent's edit of an item can be reverted: %+v", edit)
	}

	if ks := kinds(activity(ActivityRequest{View: ViewAgents})); len(ks) != 5 { // 派活、开工、进展、改动、规矩改动；被挡下的不算
		t.Fatalf("agents view: %v", ks)
	}
	if rows := activity(ActivityRequest{View: ViewRules, Rules: true}); len(rows) != 1 || rows[0].Change == nil || rows[0].Change.Command != "rule.set_mode" {
		t.Fatalf("rules view: %+v", rows)
	}
	if rows := activity(ActivityRequest{View: ViewRules}); len(rows) != 1 || rows[0].Change != nil {
		t.Fatal("rule change values only go to callers who may review rule changes")
	}
	if rows := activity(ActivityRequest{View: ViewRejected}); len(rows) != 1 || rows[0].Kind != KRejected {
		t.Fatalf("rejected view: %+v", rows)
	}
	if ks := kinds(activity(ActivityRequest{Agent: "paseo"})); len(ks) != 2 {
		t.Fatalf("by agent (run writes resolve to the run's Agent): %v", ks)
	}
	if rows := activity(ActivityRequest{Limit: 2}); len(rows) != 2 {
		t.Fatalf("limit: %d", len(rows))
	}

	// 只给信封的级别（observer、外部钥匙）：没有句子参数，也没有事项标题。
	var env Activity
	if err := s.View(ctx, func(tx *store.Tx) (err error) {
		env, err = ActivityOf(tx, policy.Policy{}, ActivityRequest{Actor: owner, Level: authz.LevelObserver})
		return
	}); err != nil {
		t.Fatal(err)
	}
	for _, r := range env.Entries {
		if r.Kind != KEvent || len(r.Args) != 1 || r.On != nil && r.On.Title != "" || r.Change != nil {
			t.Fatalf("observer sees content: %+v", r)
		}
	}

	var trail RunTrail
	var active []Active
	if err := s.View(ctx, func(tx *store.Tx) (err error) {
		if trail, err = RunTrailOf(tx, policy.Policy{}, Request{Actor: owner, Level: authz.LevelWeb, ID: run.ID}, true); err != nil {
			return err
		}
		active, err = ActiveOf(tx, Request{Actor: owner, Level: authz.LevelWeb})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ks := kinds(trail.Entries); len(ks) != 4 || ks[0] != KDispatch || ks[1] != KProgress || ks[2] != KEdited || ks[3] != KRun {
		t.Fatalf("run trail (one row for the launch): %v", ks)
	}
	if on := trail.Entries[0].On; on == nil || on.ID != child {
		t.Fatalf("the launch row is on the child item: %+v", on)
	}
	for _, r := range activity(ActivityRequest{Run: run.ID}) {
		if r.Object == parent {
			t.Fatalf("the old launch record on the parent is not listed again: %+v", r)
		}
	}
	if trail.Origin == nil || trail.Origin.Kind != "session" || trail.Origin.Agent != "hermes" || trail.Item == nil || trail.Item.ID != child {
		t.Fatalf("trail head: %+v %+v", trail.Origin, trail.Item)
	}
	if len(active) != 1 || active[0].Run == nil || active[0].Run.ID != run.ID || active[0].Item.ID != child || active[0].Origin.Kind != "session" || active[0].Executor != "team" {
		t.Fatalf("active: %+v", active)
	}
}
