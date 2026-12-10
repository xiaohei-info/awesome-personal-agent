package goal_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/health"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/goal"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var (
	bg    = context.Background()
	t0    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	owner = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	agent = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:agents-task", Via: domain.ViaClock}, Level: authz.LevelDelegate}
)

// env wires the real store, command pipeline, items, instances, clock, rule engine and the built-in goal pack;
// call_agent is a recorder, so a test plays the round's runner by writing the round's spec and closing it.
type env struct {
	t      *testing.T
	st     *store.Store
	x      *command.Executor
	clk    *clock.Clock
	eng    *rules.Engine
	now    time.Time
	calls  []rules.Call
	onCall func(rules.Call) error
	errs   []error
}

func goalPack(t *testing.T) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{}
	root := filepath.Join("..", "..", "..", "packs", "goal")
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(filepath.Join(root, ".."), p)
		fsys[filepath.ToSlash(rel)] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fsys
}

func newEnv(t *testing.T, withPack bool) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, items.Module,
		executors.Module, instances.Module, delivery.Module, chain.Module, health.Module, attention.Module, rules.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, now: t0}
	e.x = command.New(st, func() time.Time { return e.now })
	kinds := items.NewKinds()
	builtin := fstest.MapFS{}
	if withPack {
		builtin = goalPack(t)
	}
	ld := packs.New(packs.Options{Builtin: builtin, DataDir: t.TempDir(), Kinds: kinds})
	if rej, err := ld.Load(); err != nil || len(rej) != 0 {
		t.Fatalf("load: %v %v", err, rej)
	}
	onErr := func(_ command.Commit, err error) { e.errs = append(e.errs, err) }
	for _, f := range []func() error{
		func() error { return projects.Register(e.x) },
		func() error { return rules.Register(e.x) },
		func() error { return items.Register(e.x, kinds) },
		func() error { return instances.Register(e.x, ld, onErr) },
		func() error { return goal.Register(e.x, onErr) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	if e.clk, err = clock.New(st, func(tx *store.Tx, c clock.Command) error {
		if instances.Owns(c) {
			return instances.HandleTimer(tx, c)
		}
		if strings.HasPrefix(c.TimerID, "due_") {
			return nil // deadline reminders belong to Delivery, not wired here
		}
		return e.eng.HandleTimer(tx, c)
	}, func() time.Time { return e.now }); err != nil {
		t.Fatal(err)
	}
	if e.eng, err = rules.New(rules.Options{Store: st, Exec: e.x, Packs: ld, Owner: "owner", Now: func() time.Time { return e.now },
		Handlers: map[string]rules.Handler{"call_agent": func(_ context.Context, c rules.Call) error { e.calls = append(e.calls, c); return nil }},
		OnError:  func(err error) { t.Errorf("rules: %v", err) }}); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) do(id command.Identity, cmd string, in any) (command.Result, error) {
	b, _ := json.Marshal(in)
	return e.x.Do(bg, command.Request{Identity: id, Command: cmd, Input: b, Owner: "owner"})
}

func (e *env) must(id command.Identity, cmd string, in any) command.Result {
	e.t.Helper()
	r, err := e.do(id, cmd, in)
	if err != nil {
		e.t.Fatalf("%s: %v", cmd, err)
	}
	return r
}

func idOf(r command.Result) string {
	var v struct{ ID string }
	_ = json.Unmarshal(r.Value, &v)
	return v.ID
}

func (e *env) item(id string) domain.Item {
	e.t.Helper()
	var it domain.Item
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { it, err = items.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return it
}

func (e *env) instance(id string) instances.Instance {
	e.t.Helper()
	var in instances.Instance
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { in, err = instances.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return in
}

func (e *env) spec(id string) goal.Spec {
	e.t.Helper()
	var s goal.Spec
	if err := json.Unmarshal(e.item(id).Spec, &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// tick advances the clock and lets rule execution consume what fired.
func (e *env) tick(d time.Duration) {
	e.t.Helper()
	e.now = e.now.Add(d)
	if _, err := e.clk.Tick(bg); err != nil {
		e.t.Fatal(err)
	}
	if err := e.eng.Drain(bg); err != nil {
		e.t.Fatal(err)
	}
}

// task creates an open task and returns its id.
func (e *env) task(title string) string {
	return idOf(e.must(owner, "item.create", map[string]any{"kind": "task", "title": title, "phase": "open", "body": "original background"}))
}

// promoted creates a task, promotes it with spec and binds a daily schedule; it returns the goal and schedule ids.
func (e *env) promoted(spec map[string]any) (string, string) {
	e.t.Helper()
	g := e.task("Promote APA")
	e.must(owner, "item.promote", map[string]any{"id": g, "spec": spec})
	ins := idOf(e.must(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": g, "schedule": "24h"}}))
	return g, ins
}

// round fires one period and returns the round created by it.
func (e *env) round() domain.Item {
	e.t.Helper()
	n := len(e.calls)
	e.tick(24*time.Hour + time.Second)
	if len(e.calls) != n+1 || !e.calls[n].Bound {
		e.t.Fatalf("no round created: calls %d → %d", n, len(e.calls))
	}
	return *e.calls[n].Item
}

// finish plays the round's runner: writes the result and lets the kernel close the round, as the task settlement does.
func (e *env) finish(round string, result map[string]any) {
	e.t.Helper()
	e.must(owner, "item.update", map[string]any{"id": round, "spec": result, "reason": "round result"})
	e.must(agent, "item.transition", map[string]any{"id": round, "to": "done", "reason": "task run wrote its result back"})
}

func TestPromoteKeepsBackgroundAndValidatesSpec(t *testing.T) {
	e := newEnv(t, true)
	id := e.task("Promote APA")
	before := e.item(id)
	if _, err := e.do(owner, "item.promote", map[string]any{"id": id, "spec": map[string]any{"until": "1k stars"}}); err == nil {
		t.Fatal("goal spec without watch accepted")
	}
	deadline := t0.Add(30 * 24 * time.Hour)
	e.must(owner, "item.promote", map[string]any{"id": id, "spec": map[string]any{"watch": "stars and feedback"}, "deadline": deadline, "reason": "follow it"})
	it := e.item(id)
	if it.Kind != domain.KindGoal || it.Body != before.Body || it.Title != before.Title || it.Phase != domain.PhaseOpen ||
		it.Deadline == nil || !it.Deadline.Equal(deadline) {
		t.Fatalf("promoted item %+v", it)
	}
	var ev domain.Event
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, id)
		ev = es[len(es)-1].Event
		return err
	})
	var p struct{ Before domain.Item }
	_ = json.Unmarshal(ev.Payload, &p)
	if ev.Type != domain.EvItemUpdated || !strings.HasPrefix(ev.Reason, items.ReasonPromoted) || p.Before.Kind != domain.KindTask {
		t.Fatalf("promotion event %s %q before kind %s", ev.Type, ev.Reason, p.Before.Kind)
	}
	if _, err := e.do(owner, "item.promote", map[string]any{"id": id, "spec": map[string]any{"watch": "x"}}); err == nil {
		t.Fatal("a goal promoted again")
	}
	done := e.task("Finished")
	e.must(owner, "item.transition", map[string]any{"id": done, "to": "done", "reason": "ok"})
	if _, err := e.do(owner, "item.promote", map[string]any{"id": done, "spec": map[string]any{"watch": "x"}}); err == nil {
		t.Fatal("a finished item promoted")
	}
}

func TestPromoteNeedsTheGoalPack(t *testing.T) {
	e := newEnv(t, false)
	id := e.task("No pack")
	if _, err := e.do(owner, "item.promote", map[string]any{"id": id, "spec": map[string]any{"watch": "x"}}); err == nil {
		t.Fatal("promoted without a goal kind")
	}
}

// A schedule bound to a goal: only one per goal, only for a goal, and each period's round hangs under the goal.
func TestScheduleCreatesRoundsUnderTheGoal(t *testing.T) {
	e := newEnv(t, true)
	plain := e.task("Plain")
	if _, err := e.do(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": plain, "schedule": "24h"}}); err == nil {
		t.Fatal("schedule bound to a task that is not a goal")
	}
	g, ins := e.promoted(map[string]any{"watch": "stars"})
	if in := e.instance(ins); in.Project != e.item(g).Project {
		t.Fatalf("schedule project %q, goal project %q", in.Project, e.item(g).Project)
	}
	if _, err := e.do(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": g, "schedule": "12h"}}); err == nil {
		t.Fatal("second schedule for the same goal accepted")
	}
	r := e.round()
	if r.Kind != "goal_round" || r.Phase != domain.PhaseOpen || !strings.HasPrefix(r.Title, "Promote APA · ") {
		t.Fatalf("round %+v", r)
	}
	var parent string
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { parent, _, err = items.ParentOf(tx, r.ID); return })
	if parent != g {
		t.Fatalf("round parent %q, want %q", parent, g)
	}
	// While the goal waits for the owner no round is created; the period is recorded as skipped.
	e.must(owner, "item.update", map[string]any{"id": g, "ask": map[string]any{"question": "which way?", "options": []map[string]string{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}}}})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "needs_input", "reason": "ask"})
	n := len(e.calls)
	e.tick(24*time.Hour + time.Second)
	if len(e.calls) != n {
		t.Fatal("round created while the goal waits for the owner")
	}
	var skipped int
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, ins)
		for _, x := range es {
			if x.Event.Type == rules.EvSkipped && strings.Contains(x.Event.Reason, rules.SkipGoalWaiting) {
				skipped++
			}
		}
		return err
	})
	if skipped != 1 {
		t.Fatalf("skipped events %d", skipped)
	}
}

// Ending the goal turns its schedule off and cancels the timer; resuming it needs the goal reopened.
func TestEndedGoalStopsItsSchedule(t *testing.T) {
	e := newEnv(t, true)
	g, ins := e.promoted(map[string]any{"watch": "stars"})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "done", "reason": "reached"})
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
	if e.instance(ins).Enabled {
		t.Fatal("schedule still on after the goal ended")
	}
	var armed bool
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { _, armed, err = clock.Get(tx, "instance_"+ins); return })
	if armed {
		t.Fatal("timer left after the goal ended")
	}
	n := len(e.calls)
	e.tick(48 * time.Hour)
	if len(e.calls) != n {
		t.Fatal("round created after the goal ended")
	}
	if _, err := e.do(owner, "instance.toggle", map[string]any{"id": ins, "enabled": true}); err == nil {
		t.Fatal("schedule of an ended goal resumed")
	}
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "again"})
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": true})
}

// Each finished round converges into the goal; the body stays; quiet rounds ask nothing until the idle limit.
func TestRoundFoldsIntoGoalAndAsksAtIdleLimit(t *testing.T) {
	e := newEnv(t, true)
	g, _ := e.promoted(map[string]any{"watch": "stars", "idle_limit": 2})
	r := e.round()
	e.finish(r.ID, map[string]any{"status": "120 stars (+20)\nlisted on two indexes", "strategy": "post weekly", "next_focus": "plugin index",
		"progressed": true, "milestone": "Listed on the plugin index"})
	it, s := e.item(g), e.spec(g)
	if it.Summary != "120 stars (+20)" || it.Body != "original background" || it.Phase != domain.PhaseOpen {
		t.Fatalf("goal after round: %+v", it)
	}
	if s.State == nil || s.State.Round != r.ID || s.State.Strategy != "post weekly" || s.State.NextFocus != "plugin index" || s.IdleRounds != 0 || s.Watch != "stars" {
		t.Fatalf("goal spec %+v", s)
	}
	var progress []domain.Progress
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { progress, err = items.Progress(tx, g); return })
	if len(progress) != 1 || progress[0].Text != "Listed on the plugin index" {
		t.Fatalf("milestone progress %+v", progress)
	}
	// Folding again (a later commit on the same round) changes nothing.
	v := e.item(g).Version
	if err := goal.Fold(bg, e.x, r.ID); err != nil || e.item(g).Version != v {
		t.Fatalf("refold: %v, version %d → %d", err, v, e.item(g).Version)
	}

	r = e.round()
	e.finish(r.ID, map[string]any{"status": "120 stars", "progressed": false})
	if it, s := e.item(g), e.spec(g); it.Phase != domain.PhaseOpen || s.IdleRounds != 1 || s.State.Strategy != "post weekly" {
		t.Fatalf("after first idle round: phase %s spec %+v", it.Phase, s)
	}
	r = e.round()
	e.finish(r.ID, map[string]any{"status": "120 stars", "progressed": false})
	it = e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskGoalWrapUp || it.Ask.Params["why"] != goal.WhyIdle || len(it.Ask.Options) != 3 {
		t.Fatalf("idle limit did not ask: phase %s ask %+v", it.Phase, it.Ask)
	}
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
}

func TestDeadlineAsksOnceAndStandingNeverAsks(t *testing.T) {
	e := newEnv(t, true)
	g, _ := e.promoted(map[string]any{"watch": "renewal"})
	e.must(owner, "item.update", map[string]any{"id": g, "deadline": t0.Add(36 * time.Hour)})
	e.round() // day 1: before the deadline
	r := e.round()
	e.finish(r.ID, map[string]any{"status": "quote received", "progressed": true})
	it := e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask.Params["why"] != goal.WhyDeadline {
		t.Fatalf("deadline did not ask: %s %+v", it.Phase, it.Ask)
	}
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "keep going"})

	s, _ := e.promoted(map[string]any{"watch": "uptime", "standing": true, "idle_limit": 1})
	for range 2 {
		var round domain.Item
		for _, c := range e.calls[len(e.calls)-2:] { // both goals fire each period; pick this goal's round
			var p string
			_ = e.st.View(bg, func(tx *store.Tx) (err error) { p, _, err = items.ParentOf(tx, c.Item.ID); return })
			if p == s {
				round = *c.Item
			}
		}
		if round.ID != "" {
			e.finish(round.ID, map[string]any{"status": "up", "progressed": false, "until_met": true})
		}
		e.tick(24*time.Hour + time.Second)
	}
	if it := e.item(s); it.Phase != domain.PhaseOpen || e.spec(s).IdleRounds == 0 {
		t.Fatalf("standing goal: phase %s spec %+v", it.Phase, e.spec(s))
	}
}

// A round whose run failed transiently is retried a limited number of times; faults of the environment are not.
func TestRetryableRounds(t *testing.T) {
	e := newEnv(t, true)
	g, ins := e.promoted(map[string]any{"watch": "stars"})
	r := e.round()
	view := func(it domain.Item, f *domain.Fault) (goal.Round, bool) {
		t.Helper()
		var rd goal.Round
		var ok, retry bool
		if err := e.st.View(bg, func(tx *store.Tx) (err error) {
			if rd, ok, err = goal.RoundOf(tx, it); err != nil || !ok {
				return err
			}
			retry, err = goal.Retryable(tx, rd, f)
			return err
		}); err != nil || !ok {
			t.Fatalf("round of %s: %v %v", it.ID, ok, err)
		}
		return rd, retry
	}
	if _, retry := view(r, &domain.Fault{Code: domain.FaultExecNotFound}); retry {
		t.Fatal("environment fault retried")
	}
	for i := range goal.MaxRetries {
		rd, retry := view(r, &domain.Fault{Code: domain.FaultTimeout})
		if !retry {
			t.Fatalf("attempt %d not retried", i)
		}
		n := len(e.calls)
		e.now = e.now.Add(time.Hour) // the run took a while
		if err := goal.Retry(bg, e.x, rd, "timeout"); err != nil {
			t.Fatal(err)
		}
		if err := e.eng.Drain(bg); err != nil {
			t.Fatal(err)
		}
		if e.item(r.ID).Phase != domain.PhaseDropped || len(e.calls) != n+1 {
			t.Fatalf("retry %d: old round %s, calls %d → %d", i, e.item(r.ID).Phase, n, len(e.calls))
		}
		r = *e.calls[n].Item
	}
	if _, retry := view(r, nil); retry {
		t.Fatalf("retried beyond %d in a row", goal.MaxRetries)
	}
	if !e.instance(ins).Enabled || e.item(g).Phase != domain.PhaseOpen {
		t.Fatal("retries must not touch the goal or its schedule")
	}
}

// A round still in flight past the deadline while the goal waits for the owner folds without asking, and does not
// use up the deadline question: once the goal is open again the next round asks it.
func TestDeadlineQuestionSurvivesAGoalThatWasWaiting(t *testing.T) {
	e := newEnv(t, true)
	g, _ := e.promoted(map[string]any{"watch": "renewal"})
	e.must(owner, "item.update", map[string]any{"id": g, "deadline": t0.Add(36 * time.Hour)})
	slow := e.round() // fired before the deadline, still running
	e.must(owner, "item.update", map[string]any{"id": g, "ask": map[string]any{"question": "which way?", "options": []map[string]string{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}}}})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "needs_input", "reason": "ask"})
	e.tick(24 * time.Hour) // past the deadline
	e.finish(slow.ID, map[string]any{"status": "quote received", "progressed": true})
	if it := e.item(g); it.Phase != domain.PhaseNeedsInput || it.Ask.Params["why"] == goal.WhyDeadline {
		t.Fatalf("goal asked about the deadline while it waited: %s %+v", it.Phase, it.Ask)
	}
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "answered"})
	next := e.round()
	e.finish(next.ID, map[string]any{"status": "quote accepted", "progressed": true})
	if it := e.item(g); it.Phase != domain.PhaseNeedsInput || it.Ask.Params["why"] != goal.WhyDeadline {
		t.Fatalf("deadline question lost: %s %+v", it.Phase, it.Ask)
	}
}

// A goal moved to another project takes its schedule along, so tuning, pausing and resuming keep working.
func TestGoalMoveCarriesItsSchedule(t *testing.T) {
	e := newEnv(t, true)
	g, ins := e.promoted(map[string]any{"watch": "stars"})
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "Other"}).Value, &p)
	e.must(owner, "item.update", map[string]any{"id": g, "project": p.ID})
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
	if in := e.instance(ins); in.Project != p.ID {
		t.Fatalf("schedule project %q after the goal moved to %q", in.Project, p.ID)
	}
	e.must(owner, "instance.update", map[string]any{"id": ins, "params": map[string]any{"goal": g, "schedule": "12h"}})
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": false})
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": true})

	// A goal moved while finished is aligned when its schedule resumes.
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "done", "reason": "reached"})
	e.must(owner, "item.update", map[string]any{"id": g, "project": e.item(g).Project, "reason": "no-op"})
	var q struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "Third"}).Value, &q)
	e.must(owner, "item.update", map[string]any{"id": g, "project": q.ID})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "again"})
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": true})
	if in := e.instance(ins); in.Project != q.ID || !in.Enabled {
		t.Fatalf("resumed schedule %+v, want project %q", in, q.ID)
	}
}

// Undoing the promotion leaves the schedule without a goal: it is turned off.
func TestRevertedPromotionStopsItsSchedule(t *testing.T) {
	e := newEnv(t, true)
	g := e.task("Promote APA")
	e.must(agent, "item.promote", map[string]any{"id": g, "spec": map[string]any{"watch": "stars"}})
	ins := idOf(e.must(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": g, "schedule": "24h"}}))
	var seq int64
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, g)
		for _, x := range es {
			if x.Event.Type == domain.EvItemUpdated && strings.Contains(x.Event.Reason, "promoted") {
				seq = x.Event.Seq
			}
		}
		return err
	})
	e.must(owner, "item.revert", map[string]any{"id": g, "event": seq})
	if e.item(g).Kind == domain.KindGoal || len(e.errs) != 0 {
		t.Fatalf("kind %s, errors %v", e.item(g).Kind, e.errs)
	}
	if e.instance(ins).Enabled {
		t.Fatal("schedule still on after the promotion was undone")
	}
}

// A round cannot be promoted (its goal creates and closes it), and a goal must say what to watch.
func TestPromoteRefusesRoundsAndBlankWatch(t *testing.T) {
	e := newEnv(t, true)
	e.promoted(map[string]any{"watch": "stars"})
	if _, err := e.do(owner, "item.promote", map[string]any{"id": e.round().ID, "spec": map[string]any{"watch": "x"}}); err == nil {
		t.Fatal("a goal round was promoted")
	}
	task := e.task("Plain")
	if _, err := e.do(owner, "item.promote", map[string]any{"id": task, "spec": map[string]any{"watch": "  \t"}}); err == nil {
		t.Fatal("a blank watch was accepted")
	}
	if e.item(task).Kind == domain.KindGoal {
		t.Fatal("task promoted with a blank watch")
	}
}

// Watch-mode backward compatibility (B1): leaving an earlier round open (e.g. after a run fault) or in needs_input
// must NOT block the next scheduled period from creating a fresh round.
func TestWatchModeCreatesNextRoundWhilePreviousOpenOrNeedsInput(t *testing.T) {
	e := newEnv(t, true)
	e.promoted(map[string]any{"watch": "stars"})

	// Day 1 round stays open (never finished) -> Day 2 still creates a new round.
	r1 := e.round()
	if e.item(r1.ID).Phase != domain.PhaseOpen {
		t.Fatalf("r1 phase = %s, want open", e.item(r1.ID).Phase)
	}
	r2 := e.round()
	if r2.ID == r1.ID {
		t.Fatal("day 2 did not create a new round while day 1 stayed open")
	}

	// Put day 2 round into needs_input -> Day 3 still creates a new round.
	e.must(agent, "item.update", map[string]any{"id": r2.ID, "ask": map[string]any{
		"question": "Check channel?",
		"options":  []map[string]string{{"id": "a", "label": "Yes"}, {"id": "b", "label": "No"}},
	}})
	e.must(agent, "item.transition", map[string]any{"id": r2.ID, "to": "needs_input", "reason": "ask owner"})
	r3 := e.round()
	if r3.ID == r2.ID || r3.ID == r1.ID {
		t.Fatal("day 3 did not create a new round while day 2 was in needs_input")
	}
}
