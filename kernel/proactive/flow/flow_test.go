package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/channel"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

var (
	bg = context.Background()
	t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	ownerID   = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	mainAgent = command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "main", Via: domain.ViaCLI, Session: "s-main"}, Level: authz.LevelDelegate,
		CredentialHarness: "agentx"}
	reviewer = command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "rev", Via: domain.ViaCLI, Session: "s-rev"}, Level: authz.LevelWorker}
	stranger = command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "other", Via: domain.ViaCLI}, Level: authz.LevelDelegate, CredentialHarness: "elsewhere"}
)

// fakeStarter records turn starts and leaves an external run in flight on each turn, like a wake turn. With sessions,
// each run is linked to its turn with session sess-<run>, as a headless declaration that assigns the session at launch.
type fakeStarter struct {
	starts   []background.TurnStart
	runs     []string
	sessions bool
	fail     error           // returned once by the next start, as a transient fault of the step's write
	down     map[string]bool // executors that cannot take a turn now (not launchable)
}

func (f *fakeStarter) TurnRefusal(tx *store.Tx, _ policy.Policy, executor, runner, _ string, p *domain.Project) (*background.TurnRefused, error) {
	if f.down[executor] {
		return &background.TurnRefused{Reason: background.RefusedNotLaunchable, Detail: executor}, nil
	}
	if p != nil && !p.ExecutorAllowed(domain.ExecutorRef{ID: executor}, "owner") {
		return &background.TurnRefused{Reason: background.RefusedNotAllowed, Detail: executor}, nil
	}
	return nil, nil
}

func (f *fakeStarter) StartTurn(tx *store.Tx, now time.Time, t background.TurnStart) (background.StartedTurn, error) {
	if err := f.fail; err != nil {
		f.fail = nil
		return background.StartedTurn{}, err
	}
	// The executor and the project's allowed executors are checked as the real launch path does (§14.7).
	var proj *domain.Project
	if turn, err := items.Get(tx, t.Turn); err == nil && turn.Project != "" {
		if p, err := projects.Get(tx, turn.Project); err == nil {
			proj = &p
		}
	}
	if refused, _ := f.TurnRefusal(tx, policy.Policy{}, t.Executor, t.Runner, t.CwdMode, proj); refused != nil {
		return background.StartedTurn{}, refused
	}
	id := fmt.Sprintf("run_%02d", len(f.runs)+1)
	run := domain.Run{ID: id, Category: domain.RunBackground, Runner: t.Runner, Launch: "wake", Target: t.Turn, TimeoutSec: 3600}
	if _, err := proc.Enqueue(tx, proc.Request{Run: run, External: true}, now); err != nil {
		return background.StartedTurn{}, err
	}
	if f.sessions {
		if _, err := tx.Exec(`INSERT INTO background_run (run_id, item, target, session_id) VALUES (?, ?, ?, ?)`, id, t.Flow, t.Turn, "sess-"+id); err != nil {
			return background.StartedTurn{}, err
		}
	}
	f.starts, f.runs = append(f.starts, t), append(f.runs, id)
	return background.StartedTurn{Run: id, Launch: "wake"}, nil
}

type flowPacks struct{ p *packs.Pack }

func (f flowPacks) Get(name string) (*packs.Pack, bool) { return f.p, name == Pack && f.p != nil }

func (f flowPacks) List() []*packs.Pack { return []*packs.Pack{f.p} }

type env struct {
	t   *testing.T
	st  *store.Store
	x   *command.Executor
	f   *Service
	sp  *fakeStarter
	att *attention.Attention
	q   *delivery.Queue
	clk *clock.Clock
	now time.Time
}

func setup(t *testing.T) *env { t.Helper(); return setupWith(t, nil) }

// setupWith is setup with the Starter live makes (nil: the fake starter), made once the stores and commands are there.
func setupWith(t *testing.T, live func(*env) Starter) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, items.Module,
		delivery.Module, kcontext.Module, materials.Module, proc.Module, registry.Module, direct.Module, background.Module, channel.Module,
		attention.Module, executors.Module, delegation.Module, instances.Module, runner.Module, decisions.Module, rules.Module, agentsmd.Module, Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, now: t0, sp: &fakeStarter{}}
	now := func() time.Time { return e.now }
	e.x = command.New(st, now)
	for _, reg := range []error{projects.Register(e.x), items.Register(e.x, items.NewKinds()), decisions.Register(e.x),
		executors.Register(e.x, executors.Options{Owner: "owner"}), delegation.Register(e.x, delegation.Options{Owner: "owner", OnError: func(_ command.Commit, err error) { t.Errorf("delegation: %v", err) }})} {
		if reg != nil {
			t.Fatal(reg)
		}
	}
	pk, ok := packFS(t)
	if !ok {
		t.Fatal("flow pack not loaded")
	}
	var starter Starter = e.sp
	if live != nil {
		starter = live(e)
	}
	if e.f, err = New(Options{Store: st, Exec: e.x, Starter: starter, Packs: flowPacks{pk}, Owner: "owner", Now: now, Blobs: t.TempDir(),
		OnError: func(err error) { t.Errorf("flow: %v", err) }}); err != nil {
		t.Fatal(err)
	}
	if err := e.f.Register(); err != nil {
		t.Fatal(err)
	}
	e.q = delivery.New(delivery.Options{Now: now, UnclaimedAfter: 5 * time.Minute, Lease: 24 * time.Hour})
	e.att = attention.New(attention.Options{Queue: e.q, Now: now})
	e.att.Attach(e.x, st, func(err error) { t.Errorf("attention: %v", err) })
	if e.clk, err = clock.New(st, func(tx *store.Tx, c clock.Command) error {
		switch {
		case Owns(c):
			return HandleTimer(tx, c)
		case e.att.Owns(c):
			return e.att.HandleTimer(tx, c)
		}
		return items.HandleTimer(tx, c)
	}, now); err != nil {
		t.Fatal(err)
	}
	e.update(e.att.Start)
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
			p.MainExecutor = "main"
			p.Autonomy.Preset = policy.PresetRoutine
			return nil
		})
		return err
	})
	for _, id := range []string{"main", "rev", "rev2", "rev3"} {
		e.must(ownerID, "executor.put", map[string]any{"id": id, "kind": "external-cli"})
	}
	// The main executor belongs to the Agent agentx, whose card opens "Decide for me" (the autonomy policy decides there).
	e.update(func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE executors_entry SET harness = 'agentx' WHERE id = 'main'`); err != nil {
			return err
		}
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
			p.AgentCards["agentx"] = policy.DefaultCard().With(policy.GroupDecide)
			return nil
		})
		return err
	})
	return e
}

func packFS(t *testing.T) (*packs.Pack, bool) {
	t.Helper()
	ld := packs.New(packs.Options{Builtin: rootpacks.FS, Kinds: items.NewKinds()})
	if _, err := ld.Load(); err != nil {
		t.Fatal(err)
	}
	return ld.Get(Pack)
}

func (e *env) update(fn func(*store.Tx) error) {
	e.t.Helper()
	if err := e.st.Update(bg, fn); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) do(id command.Identity, cmd string, in any) (command.Result, error) {
	b, _ := json.Marshal(in)
	return e.x.Do(bg, command.Request{Identity: id, Command: cmd, Input: b, Owner: "owner"})
}

func (e *env) must(id command.Identity, cmd string, in any) json.RawMessage {
	e.t.Helper()
	r, err := e.do(id, cmd, in)
	if err != nil {
		e.t.Fatalf("%s: %v", cmd, err)
	}
	return r.Value
}

// sync runs the flow engine and Delivery over what happened so far.
func (e *env) sync() {
	e.t.Helper()
	if err := e.f.Sync(bg); err != nil {
		e.t.Fatal(err)
	}
	e.update(e.att.Sync)
}

func (e *env) item(id string) domain.Item {
	e.t.Helper()
	var it domain.Item
	e.update(func(tx *store.Tx) (err error) { it, err = items.Get(tx, id); return })
	return it
}

func (e *env) spec(id string) Spec {
	sp, ok := specOf(e.item(id))
	if !ok {
		e.t.Fatalf("%s is not a flow", id)
	}
	return sp
}

// units reads the plan units of a flow from the ledger, in submission order.
func (e *env) units(flow string) []UnitFact {
	e.t.Helper()
	var us []UnitFact
	e.update(func(tx *store.Tx) (err error) { us, err = unitFacts(tx, flow); return })
	return us
}

// unit is the unit id of a flow's plan (fails when there is none).
func (e *env) unit(flow, id string) UnitFact {
	e.t.Helper()
	for _, u := range e.units(flow) {
		if u.ID == id {
			return u
		}
	}
	e.t.Fatalf("flow %s has no unit %s: %+v", flow, id, e.units(flow))
	return UnitFact{}
}

func (e *env) count(typ, object string) int {
	e.t.Helper()
	var n int
	e.update(func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: typ, Object: object}, 0, 1000)
		n = len(es)
		return err
	})
	return n
}

// deliveries counts the deliveries (queued or held for later) whose id starts with prefix.
func (e *env) deliveries(prefix string) int {
	e.t.Helper()
	n := 0
	e.update(func(tx *store.Tx) error {
		for _, q := range []string{`SELECT COUNT(*) FROM delivery_delivery WHERE substr(id, 1, ?) = ?`, `SELECT COUNT(*) FROM attention_held WHERE substr(id, 1, ?) = ?`} {
			r, err := tx.Query(q, len(prefix), prefix)
			if err != nil {
				return err
			}
			var c int64
			if r.Next() {
				if err := r.Scan(&c); err != nil {
					r.Close()
					return err
				}
			}
			r.Close()
			n += int(c)
		}
		return nil
	})
	return n
}

func (e *env) newItem(title string) string {
	var out struct{ ID string }
	_ = json.Unmarshal(e.must(ownerID, "item.create", map[string]any{"kind": "task", "title": title, "phase": "open"}), &out)
	return out.ID
}

func (e *env) startFlow(item string, extra map[string]any) {
	in := map[string]any{"item": item, "coordinator": "main", "until": "the thread got a reply"}
	for k, v := range extra {
		in[k] = v
	}
	e.must(ownerID, "flow.start", in)
}

func (e *env) turn(flow string) string {
	t := e.spec(flow).State.Turn
	if t == nil || t.ID == "" {
		e.t.Fatalf("flow %s has no turn in flight", flow)
	}
	return t.ID
}

func (e *env) report(by command.Identity, turn string, r Result) {
	e.t.Helper()
	b, _ := json.Marshal(r)
	e.must(by, "flow.report", map[string]any{"id": turn, "result": json.RawMessage(b)})
}

// delegateStarted creates a delegated child under parent as if APA started it (a dispatch record with a run).
func (e *env) delegateStarted(by command.Identity, parent, assignee string) string {
	e.t.Helper()
	var out struct{ ID string }
	_ = json.Unmarshal(e.must(by, "delegate.create", map[string]any{"parent": parent, "assignee": assignee, "title": "review"}), &out)
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO delegation_dispatch (id, item, executor, harness, session, resumable, cwd, repo, handle, continues, state,
			unattended, started_at, ended_at, run) VALUES (?, ?, ?, '', '', 0, '', '', '', '', 'running', 0, ?, 0, ?)`,
			"dsp_"+out.ID, out.ID, assignee, e.now.UnixNano(), "run_"+out.ID)
		return err
	})
	return out.ID
}

func (e *env) childDone(by command.Identity, child string) {
	e.must(by, "delegate.report", map[string]any{"id": child, "outcome": "done", "summary": "looks good"})
}

func (e *env) guaranteed(flow string) {
	e.t.Helper()
	var missing []string
	e.update(func(tx *store.Tx) (err error) { missing, err = Missing(tx); return })
	if len(missing) > 0 {
		e.t.Errorf("flows without a wake guarantee: %v (flow %s is %s, %+v)", missing, flow, e.item(flow).Phase, e.spec(flow).State)
	}
}

func (e *env) verify() {
	e.t.Helper()
	e.update(func(tx *store.Tx) error {
		err := items.Verify(tx)
		if err != nil {
			all, _ := items.List(tx, items.Filter{})
			for _, it := range all {
				es, _ := eventlog.ReadObject(tx, it.ID)
				var types []string
				for _, x := range es {
					types = append(types, x.Event.Type)
				}
				e.t.Logf("%s %s v%d %v", it.ID, it.Kind, it.Version, types)
			}
		}
		return err
	})
}

var adv = Result{Conclusion: ResAdvance, Summary: "did a step", Progress: Progress{Progressed: true, Actions: []string{"a"}}}

// Case 1A core (§10.2 of the W29 design) and INJ-1: a coordinator turn dispatches three started children and waits for
// all; they report done in two batches. No delegation: delivery is made, exactly one new turn starts and its brief
// carries the three outcomes; the turn then replies and finishes the flow.
func TestCoordinatorWaitsForChildrenOneTurnNoPush(t *testing.T) {
	e := setup(t)
	f := e.newItem("reply in the thread")
	e.startFlow(f, map[string]any{"subjects": []string{"chat:thread:t1"}})
	e.sync()
	t1 := e.turn(f)
	if e.count(domain.EvFlowTurnStarted, f) != 1 || e.item(t1).Kind != domain.KindFlowTurn || e.item(f).Phase != domain.PhaseOpen {
		t.Fatalf("first turn not started: %+v", e.item(f))
	}
	e.guaranteed(f)
	var kids []string
	for _, a := range []string{"rev", "rev2", "rev3"} {
		kids = append(kids, e.delegateStarted(mainAgent, f, a))
	}
	if p := e.item(f).Phase; p != domain.PhaseOpen { // INJ-7: delegating under the flow does not move the flow
		t.Fatalf("delegating moved the flow to %s", p)
	}
	e.report(mainAgent, t1, Result{Conclusion: ResWait, Summary: "waiting for reviews", Progress: Progress{Progressed: true}, Wait: &ResultWait{Children: "all"}})
	e.sync()
	if sp, it := e.spec(f), e.item(f); it.Phase != domain.PhaseWaiting || sp.State.Wait == nil || len(sp.State.Wait.Children) != 3 {
		t.Fatalf("not waiting on the three children: %s %+v", it.Phase, sp.State.Wait)
	}
	e.guaranteed(f)
	e.childDone(reviewer, kids[0])
	e.sync()
	if n := e.count(domain.EvFlowTurnStarted, f); n != 1 {
		t.Fatalf("a turn started after one of three children: %d", n)
	}
	e.childDone(command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "rev2", Via: domain.ViaCLI}, Level: authz.LevelWorker}, kids[1])
	e.childDone(command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "rev3", Via: domain.ViaCLI}, Level: authz.LevelWorker}, kids[2])
	e.sync()
	if n := e.count(domain.EvFlowTurnStarted, f); n != 2 {
		t.Fatalf("turns started = %d, want exactly 2", n)
	}
	if n := e.deliveries(delivery.ResultPrefix); n != 0 {
		t.Fatalf("delegation result deliveries = %d, want 0", n)
	}
	t2 := e.turn(f)
	brief := e.item(t2).Body
	for _, k := range kids {
		if !strings.Contains(brief, k) {
			t.Errorf("turn 2 brief misses child %s:\n%s", k, brief)
		}
	}
	if d := e.spec(f).State.Delivered; len(d) != 3 {
		t.Errorf("delivered = %v", d)
	}
	e.report(mainAgent, t2, Result{Conclusion: ResDone, Summary: "replied", Verification: "link to the reply", Progress: Progress{Progressed: true}})
	e.sync()
	if p := e.item(f).Phase; p != domain.PhaseReview {
		t.Fatalf("flow phase after done = %s, want review", p)
	}
	if e.count(domain.EvFlowFinished, f) != 1 {
		t.Error("no flow.finished")
	}
	e.guaranteed(f)
	e.verify()
}

// INJ-2: an any-wait coalesces two outcomes ten seconds apart into one turn.
func TestAnyWaitCoalesces(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	a, b := e.delegateStarted(mainAgent, f, "rev"), e.delegateStarted(mainAgent, f, "rev2")
	e.report(mainAgent, t1, Result{Conclusion: ResWait, Summary: "w", Progress: Progress{Progressed: true}, Wait: &ResultWait{Children: "any"}})
	e.sync()
	e.childDone(reviewer, a)
	e.sync()
	if w := e.spec(f).State.Wait; w == nil || w.Kind != WaitCoalesce {
		t.Fatalf("no coalescing window: %+v", w)
	}
	e.guaranteed(f)
	e.now = e.now.Add(10 * time.Second)
	e.childDone(command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "rev2", Via: domain.ViaCLI}, Level: authz.LevelWorker}, b)
	e.sync()
	e.now = e.now.Add(CoalesceWait)
	if _, err := e.clk.Tick(bg); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if n := e.count(domain.EvFlowTurnStarted, f); n != 2 {
		t.Fatalf("turns = %d, want 2", n)
	}
	brief := e.item(e.turn(f)).Body
	if !strings.Contains(brief, a) || !strings.Contains(brief, b) {
		t.Fatalf("the coalesced turn misses an outcome:\n%s", brief)
	}
	if e.deliveries(delivery.ResultPrefix) != 0 {
		t.Fatal("a delegation result was pushed")
	}
}

// INJ-3: a started child of a flow that is stopped produces no stop notice; the flow gets the outcome.
func TestStoppedChildNotPushed(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	c := e.delegateStarted(mainAgent, f, "rev")
	e.update(func(tx *store.Tx) error {
		_, err := eventlog.Append(tx, domain.Event{Type: domain.EvRunStopped, Object: c, Actor: ownerID.Actor, Payload: json.RawMessage(`{"run_id":"run_x"}`), At: e.now})
		return err
	})
	e.sync()
	if n := e.deliveries("push:run:") + e.deliveries(delivery.ResultPrefix); n != 0 {
		t.Fatalf("stop notices = %d, want 0", n)
	}
}

// INJ-4 and INJ-5: outside a flow a started child's result is pushed once (to whoever started it). When the flow ends,
// its unfinished children end with it (the existing parent-ended rule), so a report afterwards is only progress and no
// result is pushed; nothing waits on the flow any more.
func TestPushedOutsideAndAfterFlow(t *testing.T) {
	e := setup(t)
	p := e.newItem("plain parent")
	c := e.delegateStarted(ownerID, p, "rev")
	e.childDone(reviewer, c)
	e.sync()
	if n := e.deliveries(delivery.ResultPrefix); n != 1 {
		t.Fatalf("outside a flow: %d deliveries, want 1", n)
	}
	f := e.newItem("flow")
	e.startFlow(f, nil)
	e.sync()
	c2 := e.delegateStarted(ownerID, f, "rev")
	e.must(ownerID, "flow.stop", map[string]any{"id": f, "reason": "enough"})
	e.sync()
	if p := e.item(f).Phase; p != domain.PhaseDropped {
		t.Fatalf("stopped flow is %s", p)
	}
	if p := e.item(c2).Phase; p != domain.PhaseDropped {
		t.Fatalf("the child of the stopped flow is %s", p)
	}
	e.childDone(reviewer, c2)
	e.sync()
	if n := e.deliveries(delivery.ResultPrefix); n != 1 {
		t.Fatalf("after the flow ended: %d deliveries, want 1", n)
	}
	e.guaranteed(f)
	e.verify()
}

// INJ-6: replaying a batch (cursor not moved) starts no second turn.
func TestReplayStartsNoSecondTurn(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	e.update(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE flow_cursor SET seq = 0`); return err })
	e.sync()
	if n := e.count(domain.EvFlowTurnStarted, f); n != 1 {
		t.Fatalf("turns after replay = %d, want 1", n)
	}
	if len(e.sp.starts) != 1 {
		t.Fatalf("runs started = %d", len(e.sp.starts))
	}
}

// INJ-7: delegating with --parent <turn> keeps the turn open (a wake run is not settled early) and the flow's phase.
func TestDelegateUnderTurnKeepsPhases(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	e.delegateStarted(mainAgent, t1, "rev")
	if e.item(t1).Phase != domain.PhaseOpen || e.item(f).Phase != domain.PhaseOpen {
		t.Fatalf("turn %s flow %s", e.item(t1).Phase, e.item(f).Phase)
	}
	e.verify()
}

// A turn result is only the turn executor's (exit 4); an invalid result is exit 6 and the turn stays open.
func TestReportChecks(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	b, _ := json.Marshal(adv)
	if _, err := e.do(stranger, "flow.report", map[string]any{"id": t1, "result": json.RawMessage(b)}); exitOf(err) != domain.ExitPermissionDenied {
		t.Fatalf("someone else's report: %v", err)
	}
	if _, err := e.do(mainAgent, "flow.report", map[string]any{"id": t1, "result": map[string]any{"conclusion": "done", "summary": "s", "progress": map[string]any{}}}); exitOf(err) != domain.ExitConflict {
		t.Fatalf("done without verification: %v", err)
	}
	if e.item(t1).Phase != domain.PhaseOpen {
		t.Fatal("an invalid result closed the turn")
	}
}

// flow.resume and flow.budget are "Decide for me" (Decision 159): an Agent without it gets 23; one with it resumes a
// held flow and grants turns on the owner's behalf.
func TestResumeAndBudgetFollowDecideCard(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	e.must(mainAgent, "flow.pause", map[string]any{"id": f})
	e.sync()
	for _, c := range []struct {
		cmd string
		in  map[string]any
	}{{"flow.resume", map[string]any{"id": f}}, {"flow.budget", map[string]any{"id": f, "add_turns": 2}}} {
		if _, err := e.do(stranger, c.cmd, c.in); exitOf(err) != domain.ExitTierClosed {
			t.Fatalf("%s by an Agent without decide: %v", c.cmd, err)
		}
		e.must(mainAgent, c.cmd, c.in)
	}
	e.sync()
	if sp := e.spec(f); sp.State.GrantedTurns != 2 || sp.State.Wait != nil && sp.State.Wait.Kind == WaitHold {
		t.Fatalf("resumed with 2 more turns: %+v", sp.State)
	}
}

// A wake turn that ends without a result gets one supplementary turn, then the flow is handed back.
func TestTurnEndedSupplementThenHandBack(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	e.must(mainAgent, "flow.turn_ended", map[string]any{"id": t1})
	e.sync()
	t2 := e.turn(f)
	if t2 == t1 || !e.spec(f).State.Turn.Supplement || e.item(t1).Phase != domain.PhaseDropped {
		t.Fatalf("no supplementary turn: %s %+v", t2, e.spec(f).State.Turn)
	}
	if v := e.must(mainAgent, "flow.turn_ended", map[string]any{"id": t1}); !strings.Contains(string(v), `"noop":true`) {
		t.Fatalf("turn_ended on a closed turn: %s", v)
	}
	e.must(mainAgent, "flow.turn_ended", map[string]any{"id": t2})
	e.sync()
	it := e.item(f)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowNoReport {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
	// Not a red line (Decision 159): an Agent without "Decide for me" gets 23; one with it answers on the owner's behalf.
	if _, err := e.do(stranger, "decision.answer", map[string]any{"id": f, "choice": "retry"}); exitOf(err) != domain.ExitTierClosed {
		t.Fatalf("an agent without decide answered a hand-back: %v", err)
	}
	e.must(mainAgent, "decision.answer", map[string]any{"id": f, "choice": "retry"})
	if r := e.item(f).Ask.Resolution; r == nil || r.ResolvedVia != "agent" {
		t.Fatalf("answered by the Agent: %+v", r)
	}
	e.sync()
	if e.item(f).Phase != domain.PhaseOpen || e.spec(f).State.Gen != 2 {
		t.Fatalf("answer did not resume: %s gen %d", e.item(f).Phase, e.spec(f).State.Gen)
	}
	e.guaranteed(f)
	e.verify()
}

// Permits: an automatic effect is granted at once; an owner effect is asked and becomes the flow's question after the
// turn; the owner's yes grants it and a new generation turn carries it.
func TestPermits(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	var g decisions.PermitResult
	_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "notify_external", "subject": "chat:thread:t1"}), &g)
	if g.State != decisions.PermitGranted || g.Via != decisions.ViaAutonomy {
		t.Fatalf("notify_external under routine: %+v", g)
	}
	var a decisions.PermitResult
	_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_own", "subject": "o/r#1"}), &a)
	if a.State != decisions.PermitAsked || a.Effect != domain.ClassMergeExternal {
		t.Fatalf("merge_own of an unknown author: %+v", a)
	}
	if _, err := e.do(stranger, "flow.permit", map[string]any{"id": f, "effect": "deploy", "subject": "x"}); exitOf(err) != domain.ExitPermissionDenied {
		t.Fatalf("permit by someone else: %v", err)
	}
	if it := e.item(f); it.Phase != domain.PhaseOpen {
		t.Fatalf("asking a permit moved the flow during the turn: %s", it.Phase)
	}
	e.report(mainAgent, t1, adv)
	e.sync()
	it := e.item(f)
	if it.Phase != domain.PhaseNeedsInput || it.Ask.Code != domain.AskFlowDecision || it.Ask.Params["class"] != string(domain.ClassMergeExternal) {
		t.Fatalf("permit question: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "yes"})
	e.sync()
	var row decisions.PermitRow
	e.update(func(tx *store.Tx) (err error) { row, err = decisions.GetPermit(tx, a.Permit); return })
	if row.State != decisions.PermitGranted || e.spec(f).State.Gen != 2 || e.item(f).Phase != domain.PhaseOpen {
		t.Fatalf("after yes: permit %s gen %d phase %s", row.State, e.spec(f).State.Gen, e.item(f).Phase)
	}
	if !strings.Contains(e.item(e.turn(f)).Body, a.Permit) {
		t.Error("the new turn's brief does not carry the permit")
	}
	e.must(ownerID, "permit.revoke", map[string]any{"id": a.Permit})
	e.verify()
}

// A rule-free cadence flow: advance waits for the next period, the timer starts the next turn with counters reset.
func TestCadence(t *testing.T) {
	e := setup(t)
	f := e.newItem("watch")
	e.startFlow(f, map[string]any{"cadence": "24h", "budget": map[string]any{"max_idle": 0}})
	e.sync()
	e.report(mainAgent, e.turn(f), Result{Conclusion: ResAdvance, Summary: "quiet", Progress: Progress{}})
	e.sync()
	if w := e.spec(f).State.Wait; e.item(f).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitCadence {
		t.Fatalf("not waiting for the next period: %+v", w)
	}
	e.guaranteed(f)
	e.now = e.now.Add(24 * time.Hour)
	if _, err := e.clk.Tick(bg); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if e.count(domain.EvFlowTurnStarted, f) != 2 || e.spec(f).State.Turns != 1 {
		t.Fatalf("next period: turns started %d, period turns %d", e.count(domain.EvFlowTurnStarted, f), e.spec(f).State.Turns)
	}
}

// Every active flow keeps its wake guarantee; the scan restores a lost timer and a turn whose run vanished.
func TestScanRestoresGuarantee(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	e.report(mainAgent, e.turn(f), Result{Conclusion: ResWait, Summary: "w", Progress: Progress{Progressed: true}, Wait: &ResultWait{Fact: &FactKey{Type: "pr.updated"}}})
	e.sync()
	e.update(func(tx *store.Tx) error { return cancelTimer(tx, f) })
	var missing []string
	e.update(func(tx *store.Tx) (err error) { missing, err = Missing(tx); return })
	if len(missing) != 1 {
		t.Fatalf("missing = %v", missing)
	}
	if err := e.f.Scan(bg); err != nil {
		t.Fatal(err)
	}
	e.guaranteed(f)
}

func exitOf(err error) int {
	if err == nil {
		return 0
	}
	if de, ok := err.(*domain.Error); ok {
		return de.ExitCode()
	}
	return -1
}

// plan is a turn result's plan of units; a unit without a contract gets testContract (the built-in expand steps check
// every unit's contract against unit_contract).
func plan(us []PlanUnit) *Plan {
	for i := range us {
		if us[i].Contract == nil {
			us[i].Contract = testContract
		}
	}
	return &Plan{Units: us}
}

// testContract fits the built-in unit_contract schema.
var testContract = json.RawMessage(`{"objective":"o","source_of_truth":[],"non_goals":[],"verification_notes":"v"}`)
