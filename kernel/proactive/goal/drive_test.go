package goal_test

import (
	"context"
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
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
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

// newDriveEnv wires the full real stack needed for drive-mode state machine tests:
// items, instances, decisions, delegation, rules, clock (with goal.HandleTimer), and goal.Register.
func newDriveEnv(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{
		eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module,
		items.Module, executors.Module, instances.Module, delivery.Module, chain.Module, health.Module,
		attention.Module, rules.Module, delegation.Module,
	} {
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
	ld := packs.New(packs.Options{Builtin: goalPack(t), DataDir: t.TempDir(), Kinds: kinds})
	if rej, err := ld.Load(); err != nil || len(rej) != 0 {
		t.Fatalf("load: %v %v", err, rej)
	}
	onErr := func(_ command.Commit, err error) { e.errs = append(e.errs, err) }
	for _, f := range []func() error{
		func() error { return projects.Register(e.x) },
		func() error { return rules.Register(e.x) },
		func() error { return items.Register(e.x, kinds) },
		func() error { return decisions.Register(e.x) },
		func() error { return delegation.Register(e.x, delegation.Options{Owner: "owner", OnError: onErr}) },
		func() error { return instances.Register(e.x, ld, onErr) },
		func() error { return goal.Register(e.x, onErr) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	if e.clk, err = clock.New(st, func(tx *store.Tx, c clock.Command) error {
		switch {
		case instances.Owns(c):
			return instances.HandleTimer(tx, c)
		case goal.Owns(c):
			return goal.HandleTimer(tx, c)
		case strings.HasPrefix(c.TimerID, "due_"):
			return nil
		}
		return e.eng.HandleTimer(tx, c)
	}, func() time.Time { return e.now }); err != nil {
		t.Fatal(err)
	}
	if e.eng, err = rules.New(rules.Options{
		Store: st, Exec: e.x, Packs: ld, Owner: "owner", Now: func() time.Time { return e.now },
		Handlers: map[string]rules.Handler{"call_agent": func(_ context.Context, c rules.Call) error {
			e.calls = append(e.calls, c)
			if e.onCall != nil {
				return e.onCall(c)
			}
			return nil
		}},
		OnError: func(err error) { t.Errorf("rules: %v", err) },
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) driveGoal(spec map[string]any) (goalID, instID string) {
	e.t.Helper()
	g := e.task("Ship Goal Drive Mode")
	spec["mode"] = goal.ModeDrive
	if _, ok := spec["until"]; !ok {
		spec["until"] = "All unit and e2e tests pass on CI"
	}
	e.must(owner, "item.promote", map[string]any{"id": g, "spec": spec})
	ins := idOf(e.must(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": g}}))
	return g, ins
}

func (e *env) runNow(ins string) domain.Item {
	e.t.Helper()
	n := len(e.calls)
	e.must(owner, "instance.run", map[string]any{"id": ins})
	if err := e.eng.Drain(bg); err != nil {
		e.t.Fatal(err)
	}
	if len(e.calls) != n+1 {
		e.t.Fatalf("expected 1 new round call, got %d → %d", n, len(e.calls))
	}
	return *e.calls[n].Item
}

func (e *env) driveTimer(ins string) (domain.Timer, bool) {
	e.t.Helper()
	var tm domain.Timer
	var ok bool
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		tm, ok, err = clock.Get(tx, goal.DriveTimerID(ins))
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return tm, ok
}

// Drive mode validation: until is required, schedule is optional on bound instance; watch mode still requires watch & schedule.
func TestDriveValidationAndOptionalSchedule(t *testing.T) {
	e := newDriveEnv(t)
	g := e.task("Need criteria")
	if _, err := e.do(owner, "item.promote", map[string]any{"id": g, "spec": map[string]any{"mode": "drive"}}); err == nil {
		t.Fatal("drive mode promoted without spec.until")
	}
	if _, err := e.do(owner, "item.promote", map[string]any{"id": g, "spec": map[string]any{"mode": "drive", "until": "CI green", "drive": map[string]any{"cooldown_sec": 5}}}); err == nil {
		t.Fatal("cooldown_sec below 15 accepted")
	}
	e.must(owner, "item.promote", map[string]any{"id": g, "spec": map[string]any{"mode": "drive", "until": "CI green"}})
	// Bound instance in drive mode needs no schedule.
	ins := idOf(e.must(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": g}}))
	if in := e.instance(ins); !in.Enabled {
		t.Fatalf("drive instance not enabled: %+v", in)
	}
	// Watch mode still requires schedule on bound instance.
	w := e.task("Watch item")
	e.must(owner, "item.promote", map[string]any{"id": w, "spec": map[string]any{"watch": "stars"}})
	if _, err := e.do(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": w}}); err == nil {
		t.Fatal("watch-mode goal instance created without schedule")
	}
}

// Multi-round continuous relay: runs > 8 rounds without tripping ChainDepthThreshold (depth resets to 0 on drive timer),
// verifies unverified until_met does NOT stop, and verified until_met stops and asks owner to accept (never auto-closes).
func TestDriveRelayAndVerifiedUntilMet(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"max_rounds": 0, "cooldown_sec": 60}})

	r := e.runNow(ins)
	// Run 9 rounds (past ChainDepthThreshold=8) to verify drive relay timers emit depth=0 and never trip chain depth.
	for i := 1; i <= 9; i++ {
		if e.calls[len(e.calls)-1].Depth != 0 {
			t.Fatalf("round %d fired with depth %d, want 0", i, e.calls[len(e.calls)-1].Depth)
		}
		res := map[string]any{
			"status":        "Step " + string(rune('0'+i)) + " completed",
			"progressed":    true,
			"actions_taken": []string{"executed step"},
		}
		if i == 5 {
			// Claiming until_met without verification must NOT stop drive mode.
			res["until_met"] = true
		}
		e.finish(r.ID, res)
		if it := e.item(g); it.Phase != domain.PhaseOpen {
			t.Fatalf("round %d: goal left open prematurely: %s", i, it.Phase)
		}
		tm, ok := e.driveTimer(ins)
		if !ok || !tm.At.Equal(e.now.Add(60*time.Second)) {
			t.Fatalf("round %d: drive timer %+v ok=%v, want +60s", i, tm, ok)
		}
		if sp := e.spec(g); sp.State == nil || sp.State.RoundsUsed != i || sp.State.NextAt == nil {
			t.Fatalf("round %d: spec state %+v", i, sp.State)
		}
		n := len(e.calls)
		e.tick(60 * time.Second)
		if len(e.calls) != n+1 {
			t.Fatalf("round %d: timer did not fire next round", i)
		}
		r = *e.calls[n].Item
	}

	// Final round reports until_met WITH concrete verification -> stops relay, hands to owner (needs_input), never auto-closes.
	e.finish(r.ID, map[string]any{
		"status":        "All tests green",
		"progressed":    true,
		"actions_taken": []string{"fixed last test", "ran go test ./..."},
		"verification":  "go test ./... passed (0 failures)",
		"until_met":     true,
	})
	it := e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskGoalWrapUp || it.Ask.Params["why"] != goal.WhyCondition {
		t.Fatalf("verified until_met must move goal to needs_input(condition): phase=%s ask=%+v", it.Phase, it.Ask)
	}
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("drive timer must be cancelled on until_met")
	}
	if sp := e.spec(g); sp.State == nil || sp.State.Verification != "go test ./... passed (0 failures)" || sp.State.NextAt != nil {
		t.Fatalf("state after until_met: %+v", sp.State)
	}
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
}

// Stop-loss: max_rounds pauses drive and asks owner (why=rounds_limit); answering "continue" resets counters and resumes.
// Objective no-progress: claiming progressed: true with empty actions_taken & no ledger activity still increments idle_rounds.
func TestDriveStopLossAndAnswerResume(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"idle_limit": 2, "drive": map[string]any{"max_rounds": 3, "cooldown_sec": 30}})

	// Round 1: claims progressed=true but empty actions_taken & no ledger activity -> objective check forces idle_rounds=1.
	r1 := e.runNow(ins)
	e.finish(r1.ID, map[string]any{"status": "looked around", "progressed": true})
	if sp := e.spec(g); sp.IdleRounds != 1 || sp.State.RoundsUsed != 1 {
		t.Fatalf("objective no-progress not enforced: %+v", sp)
	}
	e.tick(30 * time.Second)

	// Round 2: identical status even with actions_taken -> forced idle_rounds=2 -> hits idle_limit -> needs_input(idle).
	r2 := *e.calls[len(e.calls)-1].Item
	e.finish(r2.ID, map[string]any{"status": "looked around", "progressed": true, "actions_taken": []string{"re-checked"}})
	it := e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["why"] != goal.WhyIdle {
		t.Fatalf("idle_limit did not pause goal: phase=%s ask=%+v", it.Phase, it.Ask)
	}
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("drive timer left armed when paused for idle_limit")
	}

	// Owner answers "continue" -> resets idle_rounds & rounds_used to 0 and schedules resume wake.
	e.must(owner, "decision.answer", map[string]any{"id": g, "choice": "continue"})
	if sp := e.spec(g); sp.IdleRounds != 0 || sp.State.RoundsUsed != 0 || sp.State.NextAt == nil {
		t.Fatalf("continue answer did not reset counters/schedule wake: %+v", sp)
	}
	n := len(e.calls)
	e.tick(goal.ResumeAfterAnswerCooldown)
	if len(e.calls) != n+1 {
		t.Fatal("goal did not resume after owner answered continue")
	}

	// Now run 3 real-progress rounds to hit max_rounds=3 -> needs_input(why=rounds_limit).
	for i := 1; i <= 3; i++ {
		r := *e.calls[len(e.calls)-1].Item
		e.finish(r.ID, map[string]any{"status": "real progress #" + string(rune('0'+i)), "progressed": true, "actions_taken": []string{"commit"}})
		if i < 3 {
			e.tick(30 * time.Second)
		}
	}
	it = e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["why"] != goal.WhyRoundsLimit || it.Ask.Params["rounds"] != "3" {
		t.Fatalf("max_rounds did not pause goal: phase=%s ask=%+v", it.Phase, it.Ask)
	}
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("drive timer left armed at max_rounds")
	}
}

// Delegations: while goal is waiting on delegated child, drive skips (SkipGoalWaitingDelegation) and cancels timer;
// when delegation finishes, ReasonGoalContinues automatically arms a ~30s drive wake timer.
func TestDriveDelegationWakeAndSingleFlight(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"cooldown_sec": 120}})

	r1 := e.runNow(ins)
	// Single-flight: while r1 is still open, firing instance.run again must skip with SkipGoalRoundActive.
	n := len(e.calls)
	e.must(owner, "instance.run", map[string]any{"id": ins})
	if err := e.eng.Drain(bg); err != nil {
		t.Fatal(err)
	}
	if len(e.calls) != n {
		t.Fatal("concurrent round launched while previous round is still open")
	}
	if !hasSkippedReason(t, e, ins, rules.SkipGoalRoundActive) {
		t.Fatal("missing SkipGoalRoundActive event")
	}

	// Round 1 delegates a child task under the goal -> goal moves to waiting.
	childID := idOf(e.must(owner, "delegate.create", map[string]any{"parent": g, "assignee": "owner", "title": "Fix flaky test"}))
	e.finish(r1.ID, map[string]any{"status": "delegated flaky test fix", "progressed": true, "actions_taken": []string{"delegated " + childID}})
	if it := e.item(g); it.Phase != domain.PhaseWaiting {
		t.Fatalf("goal phase %s, want waiting", it.Phase)
	}
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("drive timer must not be armed while waiting on delegation")
	}

	// Firing while waiting on delegation skips with SkipGoalWaitingDelegation.
	n = len(e.calls)
	e.must(owner, "instance.run", map[string]any{"id": ins})
	if err := e.eng.Drain(bg); err != nil {
		t.Fatal(err)
	}
	if len(e.calls) != n || !hasSkippedReason(t, e, ins, rules.SkipGoalWaitingDelegation) {
		t.Fatal("missing SkipGoalWaitingDelegation skip")
	}

	// Delegation reports done -> ReasonGoalContinues moves goal back to open & arms 30s wake timer.
	e.must(owner, "delegate.report", map[string]any{"id": childID, "outcome": "done", "summary": "flaky test fixed"})
	if it := e.item(g); it.Phase != domain.PhaseOpen {
		t.Fatalf("goal phase after delegation done: %s", it.Phase)
	}
	tm, armed := e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(goal.DelegationWakeCooldown)) {
		t.Fatalf("delegation wake timer: armed=%v at=%v want=%v", armed, tm.At, e.now.Add(goal.DelegationWakeCooldown))
	}
	n = len(e.calls)
	e.tick(goal.DelegationWakeCooldown)
	if len(e.calls) != n+1 {
		t.Fatal("drive goal did not wake after delegation completion")
	}
}

// Explicit wait_until: schedules exact RFC 3339 wake time (clamped to deadline), clears timer cleanly on pause/end,
// and falls back to normal cooldown when wait_until is invalid or in the past.
func TestDriveWaitUntilAndCleanup(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"cooldown_sec": 60}})
	deadline := e.now.Add(4 * time.Hour)
	e.must(owner, "item.update", map[string]any{"id": g, "deadline": deadline})

	// Round 1 sets valid wait_until 2 hours out.
	r1 := e.runNow(ins)
	wakeAt := e.now.Add(2 * time.Hour).UTC()
	e.finish(r1.ID, map[string]any{
		"status":        "Waiting for scheduled deploy window",
		"progressed":    true,
		"actions_taken": []string{"queued release"},
		"wait_until":    wakeAt.Format(time.RFC3339),
	})
	tm, armed := e.driveTimer(ins)
	if !armed || !tm.At.Equal(wakeAt) {
		t.Fatalf("wait_until timer: armed=%v at=%v want=%v", armed, tm.At, wakeAt)
	}
	if sp := e.spec(g); sp.State == nil || sp.State.NextAt == nil || !sp.State.NextAt.Equal(wakeAt) {
		t.Fatalf("state.next_at %+v, want %v", sp.State, wakeAt)
	}

	// Advancing 1 hour must NOT fire early; advancing another hour fires at wait_until.
	n := len(e.calls)
	e.tick(time.Hour)
	if len(e.calls) != n {
		t.Fatal("wait_until fired early")
	}
	e.tick(time.Hour)
	if len(e.calls) != n+1 {
		t.Fatal("wait_until did not fire at scheduled time")
	}

	// Round 2 sets wait_until past deadline -> clamped to deadline.
	r2 := *e.calls[n].Item
	e.finish(r2.ID, map[string]any{
		"status":        "Waiting past deadline",
		"progressed":    true,
		"actions_taken": []string{"checked window"},
		"wait_until":    deadline.Add(3 * time.Hour).UTC().Format(time.RFC3339),
	})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(deadline) {
		t.Fatalf("wait_until past deadline not clamped: armed=%v at=%v want=%v", armed, tm.At, deadline)
	}

	// Disabling instance cancels wait_until timer and clears state.next_at.
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": false})
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("disabling instance did not cancel drive timer")
	}
	if sp := e.spec(g); sp.State != nil && sp.State.NextAt != nil {
		t.Fatalf("state.next_at not cleared on pause: %v", sp.State.NextAt)
	}

	// Re-enabling instance resumes drive; invalid or past wait_until falls back to cooldown_sec.
	e.must(owner, "instance.toggle", map[string]any{"id": ins, "enabled": true})
	if _, armed := e.driveTimer(ins); !armed {
		t.Fatal("re-enabling drive instance did not arm wake timer")
	}
	n = len(e.calls)
	e.tick(goal.ResumeAfterAnswerCooldown)
	if len(e.calls) != n+1 {
		t.Fatal("re-enabled drive did not start round")
	}
	r3 := *e.calls[n].Item
	e.finish(r3.ID, map[string]any{
		"status":        "Bad timestamp test",
		"progressed":    true,
		"actions_taken": []string{"step"},
		"wait_until":    "not-a-timestamp",
	})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(60*time.Second)) {
		t.Fatalf("invalid wait_until did not fall back to cooldown: armed=%v at=%v want=%v", armed, tm.At, e.now.Add(60*time.Second))
	}
	n = len(e.calls)
	e.tick(60 * time.Second)
	r4 := *e.calls[n].Item
	e.finish(r4.ID, map[string]any{
		"status":        "Past timestamp test",
		"progressed":    true,
		"actions_taken": []string{"step 2"},
		"wait_until":    e.now.Add(-10 * time.Minute).UTC().Format(time.RFC3339),
	})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(60*time.Second)) {
		t.Fatalf("past wait_until did not fall back to cooldown: armed=%v at=%v want=%v", armed, tm.At, e.now.Add(60*time.Second))
	}

	// Marking goal done cancels timer.
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "done", "reason": "finished"})
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("finishing goal left drive timer armed")
	}
}

// Round-level needs_input pauses drive via SkipGoalRoundActive; answering the round closes it and wakes the next round.
func TestDriveRoundNeedsInputPauseAndResume(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"cooldown_sec": 60}})

	r1 := e.runNow(ins)
	e.must(agent, "item.update", map[string]any{"id": r1.ID, "ask": map[string]any{
		"question": "Pick deployment strategy",
		"options":  []map[string]string{{"id": "blue", "label": "Blue/green"}, {"id": "canary", "label": "Canary"}},
	}})
	e.must(agent, "item.transition", map[string]any{"id": r1.ID, "to": "needs_input", "reason": "need choice"})

	// While round is in needs_input, manual/timer run skips with SkipGoalRoundActive.
	n := len(e.calls)
	e.must(owner, "instance.run", map[string]any{"id": ins})
	if err := e.eng.Drain(bg); err != nil {
		t.Fatal(err)
	}
	if len(e.calls) != n || !hasSkippedReason(t, e, ins, rules.SkipGoalRoundActive) {
		t.Fatal("round in needs_input did not block concurrent round")
	}

	// Owner answers the round's question -> round closes to done and goal arms resume wake timer.
	e.must(owner, "decision.answer", map[string]any{"id": r1.ID, "choice": "canary"})
	if ph := e.item(r1.ID).Phase; ph != domain.PhaseDone {
		t.Fatalf("answered drive round phase = %s, want done", ph)
	}
	e.tick(goal.ResumeAfterAnswerCooldown)
	if len(e.calls) != n+1 {
		t.Fatalf("goal did not launch next round after round question was answered (calls %d -> %d)", n, len(e.calls))
	}
	_ = g
}

// M1: drive relay must never silently stall when a stuck round is manually dropped or closed without Fold result,
// or when the owner manually transitions a waiting goal back to open (both with and without an active delegation).
func TestDriveResumesOnManualRoundDropDoneAndWaitingToOpen(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"cooldown_sec": 60}})

	// 1. Round stays open (e.g. run faulted) and owner manually drops it -> drive schedules cooldown wake.
	r1 := e.runNow(ins)
	e.must(owner, "item.transition", map[string]any{"id": r1.ID, "to": "dropped", "reason": "discard stuck round"})
	tm, armed := e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(60*time.Second)) {
		t.Fatalf("manual round drop did not arm cooldown timer: armed=%v at=%v", armed, tm.At)
	}
	if sp := e.spec(g); sp.State == nil || sp.State.NextAt == nil || !sp.State.NextAt.Equal(tm.At) {
		t.Fatalf("state.next_at not set after manual round drop: %+v", sp.State)
	}
	n := len(e.calls)
	e.tick(60 * time.Second)
	if len(e.calls) != n+1 {
		t.Fatal("drive did not wake after manual round drop")
	}

	// 2. Round closed manually as done with no spec.status (Fold returns early) -> drive still resumes after cooldown.
	r2 := *e.calls[n].Item
	e.must(owner, "item.transition", map[string]any{"id": r2.ID, "to": "done", "reason": "closed manually"})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(60*time.Second)) {
		t.Fatalf("manual round done (no status) did not arm cooldown timer: armed=%v at=%v", armed, tm.At)
	}
	n = len(e.calls)
	e.tick(60 * time.Second)
	if len(e.calls) != n+1 {
		t.Fatal("drive did not wake after manual round done")
	}

	// 3. Goal waiting on external/time with no delegations -> owner manually moves waiting -> open -> resumes.
	r3 := *e.calls[n].Item
	e.finish(r3.ID, map[string]any{"status": "step 3", "progressed": true, "actions_taken": []string{"work"}})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "waiting", "waiting_on": map[string]string{"kind": "external", "ref": "vendor"}, "reason": "wait"})
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("timer still armed while waiting")
	}
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "vendor replied"})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(60*time.Second)) {
		t.Fatalf("waiting->open did not arm cooldown timer: armed=%v at=%v", armed, tm.At)
	}
	n = len(e.calls)
	e.tick(60 * time.Second)
	if len(e.calls) != n+1 {
		t.Fatal("drive did not wake after waiting->open")
	}

	// 4. Goal waiting on active delegation -> owner moves waiting -> open while delegation still runs (must not wake yet),
	//    then delegation finishes -> drive wakes even though ReasonGoalContinues does not fire on an already-open goal.
	r4 := *e.calls[n].Item
	childID := idOf(e.must(owner, "delegate.create", map[string]any{"parent": g, "assignee": "owner", "title": "Run checks"}))
	e.finish(r4.ID, map[string]any{"status": "delegated checks", "progressed": true, "actions_taken": []string{"delegated"}})
	e.must(owner, "item.transition", map[string]any{"id": g, "to": "open", "reason": "reopen manually"})
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("timer armed while active delegation still unfinished")
	}
	e.must(owner, "delegate.report", map[string]any{"id": childID, "outcome": "done", "summary": "checks passed"})
	tm, armed = e.driveTimer(ins)
	if !armed || !tm.At.Equal(e.now.Add(goal.DelegationWakeCooldown)) {
		t.Fatalf("delegation completion under already-open drive goal did not arm 30s wake: armed=%v at=%v", armed, tm.At)
	}
	n = len(e.calls)
	e.tick(goal.DelegationWakeCooldown)
	if len(e.calls) != n+1 {
		t.Fatal("drive did not wake after delegation ended under open goal")
	}
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
}

// M2: non-kernel item.update with a stale goal.spec snapshot (such as Web editing drive settings while rounds advance)
// must preserve stored state (rounds_used, status, session_id, next_at, round), idle_rounds and wrap_asked.
func TestGoalUpdatePreservesKernelStateFromStaleSnapshot(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"max_rounds": 3, "cooldown_sec": 60}})

	// Round 1 completes -> take stale snapshot.
	r1 := e.runNow(ins)
	e.finish(r1.ID, map[string]any{"status": "step 1", "progressed": true, "actions_taken": []string{"a1"}})
	if err := goal.RecordSession(bg, e.x, g, r1.ID, "sess-1", "h1", "exe-1"); err != nil {
		t.Fatal(err)
	}
	staleSpec := e.spec(g)

	// Round 2 advances status, rounds_used, session_id, next_at, idle_rounds.
	e.tick(60 * time.Second)
	r2 := *e.calls[len(e.calls)-1].Item
	e.finish(r2.ID, map[string]any{"status": "step 2", "progressed": false})
	if err := goal.RecordSession(bg, e.x, g, r2.ID, "sess-2", "h1", "exe-1"); err != nil {
		t.Fatal(err)
	}
	before := e.spec(g)
	if before.State.RoundsUsed != 2 || before.IdleRounds != 1 || before.State.SessionID != "sess-2" || before.State.NextAt == nil {
		t.Fatalf("unexpected state before stale patch: %+v %+v", before, before.State)
	}

	// Owner sends stale snapshot (rounds_used=1, status="step 1", session_id="sess-1", idle_rounds=0) with new until & max_rounds.
	e.must(owner, "item.update", map[string]any{
		"id": g,
		"spec": map[string]any{
			"mode":        "drive",
			"until":       "Updated acceptance criteria",
			"drive":       map[string]any{"max_rounds": 5, "cooldown_sec": 90},
			"idle_rounds": 0,
			"wrap_asked":  "2099-01-01T00:00:00Z",
			"state":       staleSpec.State,
		},
		"reason": "edited drive settings",
	})

	after := e.spec(g)
	if after.Until != "Updated acceptance criteria" || after.EffectiveMaxRounds() != 5 || after.EffectiveCooldown() != 90*time.Second {
		t.Fatalf("editable drive fields not applied: %+v", after)
	}
	if after.State == nil || after.State.RoundsUsed != 2 || after.State.Status != "step 2" ||
		after.State.SessionID != "sess-2" || after.State.Round != r2.ID ||
		after.State.NextAt == nil || !after.State.NextAt.Equal(*before.State.NextAt) {
		t.Fatalf("kernel state rolled back by stale patch: got %+v, want %+v", after.State, before.State)
	}
	if after.IdleRounds != 1 || after.WrapAsked != "" {
		t.Fatalf("idle_rounds/wrap_asked rolled back or forged: idle=%d wrap_asked=%q", after.IdleRounds, after.WrapAsked)
	}
}

// M3 (Q1=A): a round's self-reported milestone is recorded as a progress note only and does NOT count as objective
// ledger activity; claiming progressed: true with only a milestone and empty actions_taken or unchanged status must
// still increment idle_rounds.
func TestDriveMilestoneAloneDoesNotBypassObjectiveProgress(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"idle_limit": 2, "drive": map[string]any{"max_rounds": 0, "cooldown_sec": 30}})

	// Round 1: reports progressed: true + milestone, but empty actions_taken -> idle_rounds must increment to 1.
	r1 := e.runNow(ins)
	e.finish(r1.ID, map[string]any{
		"status":     "checking status",
		"progressed": true,
		"milestone":  "self-reported milestone 1",
	})
	if sp := e.spec(g); sp.IdleRounds != 1 {
		t.Fatalf("milestone with empty actions_taken bypassed objective check: idle_rounds=%d, want 1", sp.IdleRounds)
	}

	// Round 2: reports progressed: true + milestone + actions_taken, but unchanged status -> idle_rounds hits 2 -> needs_input.
	e.tick(30 * time.Second)
	r2 := *e.calls[len(e.calls)-1].Item
	e.finish(r2.ID, map[string]any{
		"status":        "checking status",
		"progressed":    true,
		"actions_taken": []string{"re-checked"},
		"milestone":     "self-reported milestone 2",
	})
	it := e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["why"] != goal.WhyIdle {
		t.Fatalf("milestone with unchanged status bypassed idle_limit: phase=%s spec=%+v ask=%+v", it.Phase, e.spec(g), it.Ask)
	}
}

// Blocker regression: when a timer-triggered drive round is refused before launch (e.g. no daily executor configured)
// and the rule engine drops it via handBack (ActorType=ActorSystem, Principal=rule:<key>), drive must NOT treat it as
// a manual drop or re-arm the relay timer; only 1 round is attempted and no infinite rebuild loop occurs (§7.3).
func TestDriveRefusedRoundDoesNotLoop(t *testing.T) {
	e := newDriveEnv(t)
	g, ins := e.driveGoal(map[string]any{"drive": map[string]any{"max_rounds": 2, "cooldown_sec": 30}})

	// Round 1 succeeds and arms the 30s relay timer for Round 2.
	r1 := e.runNow(ins)
	e.finish(r1.ID, map[string]any{"status": "round 1 ok", "progressed": true, "actions_taken": []string{"step 1"}})
	if _, armed := e.driveTimer(ins); !armed {
		t.Fatal("expected relay timer armed after round 1")
	}

	// Next launch is refused before start (same NotStarted error task.Service.Launch returns when no executor is usable).
	e.onCall = func(c rules.Call) error {
		id := ""
		if c.Item != nil {
			id = c.Item.ID
		}
		return &domain.NotStarted{Code: domain.NoticeTaskRefused, Detail: "no daily executor configured", Item: id}
	}

	// Timer fires -> rule creates round 2 -> call_agent refuses -> rule handBack drops round 2 as ActorSystem.
	callsBefore := len(e.calls)
	e.tick(30 * time.Second)
	if len(e.calls) != callsBefore+1 {
		t.Fatalf("expected exactly 1 call_agent attempt on refused firing, got %d -> %d", callsBefore, len(e.calls))
	}
	r2 := *e.calls[len(e.calls)-1].Item
	if ph := e.item(r2.ID).Phase; ph != domain.PhaseDropped {
		t.Fatalf("refused round phase = %s, want dropped", ph)
	}
	if _, armed := e.driveTimer(ins); armed {
		t.Fatal("drive timer must NOT be re-armed after rule handBack drops a refused round")
	}
	if sp := e.spec(g); sp.State != nil && sp.State.NextAt != nil {
		t.Fatalf("stale state.next_at was not cleared after refused round drop: %v", sp.State.NextAt)
	}

	// Advancing the clock repeatedly must never create another round.
	for range 5 {
		e.tick(60 * time.Second)
	}
	if len(e.calls) != callsBefore+1 {
		t.Fatalf("refused drive round looped: calls grew from %d to %d", callsBefore+1, len(e.calls))
	}
	if len(e.errs) != 0 {
		t.Fatalf("subscriber errors: %v", e.errs)
	}
}

// Nit 2 regression: a drive round transitioned to done without writing spec.status (so Fold returns early) must still
// count toward rounds_used and idle_rounds so max_rounds and idle_limit cannot be bypassed.
func TestDriveUnfoldedDoneCountsTowardStopLoss(t *testing.T) {
	runner := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "cred_runner", Via: domain.ViaCLI}, Level: authz.LevelDelegate}

	t.Run("max_rounds enforced", func(t *testing.T) {
		e := newDriveEnv(t)
		g, ins := e.driveGoal(map[string]any{"idle_limit": 0, "drive": map[string]any{"max_rounds": 2, "cooldown_sec": 30}})

		r1 := e.runNow(ins)
		e.must(runner, "item.transition", map[string]any{"id": r1.ID, "to": "done", "reason": "done without status"})
		if sp := e.spec(g); sp.State == nil || sp.State.RoundsUsed != 1 {
			t.Fatalf("round 1 without status did not increment rounds_used: %+v", sp.State)
		}
		if _, armed := e.driveTimer(ins); !armed {
			t.Fatal("expected cooldown timer after round 1 (< max_rounds)")
		}

		e.tick(30 * time.Second)
		r2 := *e.calls[len(e.calls)-1].Item
		e.must(owner, "item.transition", map[string]any{"id": r2.ID, "to": "done", "reason": "closed manually without status"})
		it := e.item(g)
		if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["why"] != goal.WhyRoundsLimit || it.Ask.Params["rounds"] != "2" {
			t.Fatalf("unfolded done rounds bypassed max_rounds=2: phase=%s ask=%+v spec=%+v", it.Phase, it.Ask, e.spec(g))
		}
		if _, armed := e.driveTimer(ins); armed {
			t.Fatal("drive timer must be cancelled when unfolded done hits max_rounds")
		}
		calls := len(e.calls)
		e.tick(60 * time.Second)
		if len(e.calls) != calls {
			t.Fatal("unexpected round launched after hitting max_rounds")
		}
	})

	t.Run("idle_limit enforced", func(t *testing.T) {
		e := newDriveEnv(t)
		g, ins := e.driveGoal(map[string]any{"idle_limit": 2, "drive": map[string]any{"max_rounds": 0, "cooldown_sec": 30}})

		r1 := e.runNow(ins)
		e.must(runner, "item.transition", map[string]any{"id": r1.ID, "to": "done", "reason": "done without status"})
		if sp := e.spec(g); sp.IdleRounds != 1 || sp.State == nil || sp.State.RoundsUsed != 1 {
			t.Fatalf("round 1 without status did not count as idle: idle=%d state=%+v", sp.IdleRounds, sp.State)
		}
		e.tick(30 * time.Second)
		r2 := *e.calls[len(e.calls)-1].Item
		e.must(runner, "item.transition", map[string]any{"id": r2.ID, "to": "done", "reason": "done without status"})
		it := e.item(g)
		if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["why"] != goal.WhyIdle || it.Ask.Params["rounds"] != "2" {
			t.Fatalf("unfolded done rounds bypassed idle_limit=2: phase=%s ask=%+v spec=%+v", it.Phase, it.Ask, e.spec(g))
		}
		if _, armed := e.driveTimer(ins); armed {
			t.Fatal("drive timer must be cancelled when unfolded done hits idle_limit")
		}
	})
}

func hasSkippedReason(t *testing.T, e *env, ins, want string) bool {
	t.Helper()
	found := false
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, ins)
		for _, x := range es {
			if x.Event.Type == rules.EvSkipped && strings.Contains(x.Event.Reason, want) {
				found = true
			}
		}
		return err
	})
	return found
}

// Keep fstest imported check clean (unused in drive_test.go directly because goalPack comes from goal_test.go).
var _ fstest.MapFS
