package flow

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Regression tests of the cross-model review of the flow engine (S4): each test names the finding it covers.

// handedBack is a flow whose question (a hand-back with code) the owner already answered: the item is open again
// while spec.flow.state.asked waits for Sync to read decision.resolved.
func handedBack(code domain.AskCode, params map[string]string) Spec {
	s := base()
	s.State.Turns = 1
	s.State.Asked = &Pending{Origin: FromHandBack, Code: code, Options: handBackOptions(code, params), FreeText: true, Params: params}
	return s
}

func answer(choice, text string) []Signal {
	return []Signal{{Kind: SigAnswered, Ev: 20, Detail: map[string]string{"choice": choice, "text": text}}}
}

// Blocker #1 (pure): between the owner's answer and Sync reading it, a scan of the answered flow starts no turn of the
// old generation and keeps the wait; the answer then decides (wait_again waits again, nothing starts).
func TestDecideAnsweredButUnreadStartsNoTurn(t *testing.T) {
	w := &WaitState{Kind: WaitFact, Since: now.Add(-FactWait), Until: at(now), Fact: &FactKey{Type: "pr.updated"}}
	sp := handedBack(domain.AskFlowWaitTimeout, map[string]string{"wait": WaitFact})
	sp.State.Wait = w
	o := Decide(Input{Flow: "f", Now: now, Spec: sp, Phase: domain.PhaseOpen, Signals: []Signal{{Kind: SigScan}}})
	if slices.Contains(kinds(o.Actions), ActStartTurn) || o.Spec.State.Wait == nil || o.Spec.State.Asked == nil {
		t.Fatalf("scan of an answered, unread flow: %v, wait %+v", kinds(o.Actions), o.Spec.State.Wait)
	}
	o = Decide(Input{Flow: "f", Now: now, Spec: o.Spec, Phase: domain.PhaseOpen, Signals: answer("wait_again", "")})
	if o.Phase != domain.PhaseWaiting || slices.Contains(kinds(o.Actions), ActStartTurn) || o.Spec.State.Wait == nil || !o.Spec.State.Wait.Until.Equal(now.Add(FactWait)) {
		t.Fatalf("wait_again after the scan: %s %v %+v", o.Phase, kinds(o.Actions), o.Spec.State.Wait)
	}

	perm := base()
	perm.State.Turns = 1
	perm.State.Asked = &Pending{Origin: FromPermit, Code: domain.AskFlowDecision, Class: domain.ClassMergeExternal, Permit: "pmt_1"}
	facts := Facts{AskedPermits: []PermitFact{{ID: "pmt_1", Effect: domain.ClassMergeExternal, Subject: "o/r#1"}}}
	o = Decide(Input{Flow: "f", Now: now, Spec: perm, Phase: domain.PhaseOpen, Signals: []Signal{{Kind: SigScan}}, Facts: facts})
	if slices.Contains(kinds(o.Actions), ActStartTurn) || o.Spec.State.Asked == nil {
		t.Fatalf("scan of an answered permit question: %v", kinds(o.Actions))
	}
}

// Blocker #2 (pure): going on from flow_budget_exhausted lifts the exhausted limit, whatever the owner chose: a passed
// deadline is removed, "change the executor" grants turns and resets the step's rework, so the new executor runs.
func TestDecideBudgetHandBackAnswersLiftTheLimit(t *testing.T) {
	past := now.Add(-time.Hour)
	for _, c := range []struct {
		name, limit, choice, text string
		prep                      func(*Spec)
		executor                  string
		granted, again            int
	}{
		{"deadline, more turns", "deadline", "more_turns", "", func(s *Spec) { s.Budget.Deadline = &past }, "main", MoreTurns, 0},
		{"deadline, change executor", "deadline", "change_executor", "rev2", func(s *Spec) { s.Budget.Deadline = &past }, "rev2", 0, 0},
		{"turns, change executor", "turns", "change_executor", "rev2", func(s *Spec) { s.Budget.MaxTurns = 1 }, "rev2", MoreTurns, 0},
		{"rework, change executor", "again", "change_executor", "rev2", func(s *Spec) { s.State.Again = map[string]int{StepTurn: 4} }, "rev2", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			sp := handedBack(domain.AskFlowBudgetExhausted, map[string]string{"limit": c.limit, "step": StepTurn})
			c.prep(&sp)
			o := Decide(Input{Flow: "f", Now: now, Spec: sp, Phase: domain.PhaseOpen, Signals: answer(c.choice, c.text)})
			st := o.Spec.State
			if !slices.Contains(kinds(o.Actions), ActStartTurn) || slices.Contains(kinds(o.Actions), ActHandBack) || o.Phase != domain.PhaseOpen {
				t.Fatalf("handed back again instead of a turn: %s %v", o.Phase, kinds(o.Actions))
			}
			if st.Turn.Executor != c.executor || o.Spec.Budget.Deadline != nil || st.GrantedTurns != c.granted || st.Again[StepTurn] != c.again {
				t.Errorf("turn %+v, deadline %v, granted %d, again %d", st.Turn, o.Spec.Budget.Deadline, st.GrantedTurns, st.Again[StepTurn])
			}
		})
	}
}

// Blocker #1: the owner answers a hand-back and a maintenance step runs before Sync reads the answer (the race of
// Scan and Sync): the flow keeps its wake guarantee, no turn of the old generation starts, and wait_again is not lost.
func TestAnswerBeforeSyncWaitAgainNotLost(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	e.report(mainAgent, e.turn(f), Result{Conclusion: ResWait, Summary: "w", Progress: Progress{Progressed: true}, Wait: &ResultWait{Fact: &FactKey{Type: "pr.updated"}}})
	e.sync()
	e.now = e.now.Add(FactWait + time.Minute)
	if _, err := e.clk.Tick(bg); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if it := e.item(f); it.Phase != domain.PhaseNeedsInput || it.Ask.Code != domain.AskFlowWaitTimeout {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "wait_again"})
	e.guaranteed(f) // the answer is pending: Sync will read it
	if err := e.f.Step(bg, f, []Signal{{Kind: SigScan}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(domain.EvFlowTurnStarted, f); n != 1 {
		t.Fatalf("a scan before Sync started a turn: %d turns", n)
	}
	if err := e.f.Scan(bg); err != nil { // the scan reads the event log first
		t.Fatal(err)
	}
	it, sp := e.item(f), e.spec(f)
	if it.Phase != domain.PhaseWaiting || sp.State.Wait == nil || sp.State.Wait.Kind != WaitFact || e.count(domain.EvFlowTurnStarted, f) != 1 {
		t.Fatalf("wait_again was lost: %s %+v, %d turns", it.Phase, sp.State.Wait, e.count(domain.EvFlowTurnStarted, f))
	}
	e.guaranteed(f)
	e.verify()
}

// Blocker #1: the owner declines a permit and a maintenance step runs before Sync reads it: no turn of the old
// generation starts; Sync then records the denial and starts the one turn of the new generation.
func TestAnswerBeforeSyncPermitDeniedStartsOneNewTurn(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	var a decisions.PermitResult
	_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_own", "subject": "o/r#1"}), &a)
	e.report(mainAgent, t1, adv)
	e.sync()
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "no"})
	if err := e.f.Step(bg, f, []Signal{{Kind: SigScan}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(domain.EvFlowTurnStarted, f); n != 1 {
		t.Fatalf("a scan before Sync started a turn: %d turns", n)
	}
	e.sync()
	var row decisions.PermitRow
	e.update(func(tx *store.Tx) (err error) { row, err = decisions.GetPermit(tx, a.Permit); return })
	sp := e.spec(f)
	if row.State != decisions.PermitDenied || e.count(domain.EvFlowTurnStarted, f) != 2 || sp.State.Turn == nil || sp.State.Turn.Gen != 2 {
		t.Fatalf("after no: permit %s, %d turns, turn %+v", row.State, e.count(domain.EvFlowTurnStarted, f), sp.State.Turn)
	}
	e.verify()
}

// Blocker #2: "change the executor" on a hand-back is answered with the option and the executor id as its note
// (decision.answer takes both where the question allows free text); after flow_budget_exhausted the new executor runs.
func TestChangeExecutorAnswerRunsTheNewExecutor(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, map[string]any{"budget": map[string]any{"max_turns": 1}})
	e.sync()
	e.report(mainAgent, e.turn(f), adv)
	e.sync()
	if it := e.item(f); it.Phase != domain.PhaseNeedsInput || it.Ask.Code != domain.AskFlowBudgetExhausted {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "change_executor", "text": "rev2"})
	e.sync()
	sp := e.spec(f)
	if last := e.sp.starts[len(e.sp.starts)-1]; last.Executor != "rev2" || sp.Coordinator != "rev2" || sp.State.GrantedTurns != MoreTurns || e.item(f).Phase != domain.PhaseOpen {
		t.Fatalf("after change_executor: started %s, coordinator %s, granted %d, phase %s", last.Executor, sp.Coordinator, sp.State.GrantedTurns, e.item(f).Phase)
	}
	e.guaranteed(f)
	e.verify()
}

// Blocker #3: a turn result that leaves a work-internal decision to free text is refused like decision.request
// (exit code 2): work.* is always decided at once, so it never becomes the owner's question.
func TestReportWorkDecisionNeedsOptions(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	_, err := e.do(mainAgent, "flow.report", map[string]any{"id": t1, "result": map[string]any{"conclusion": "decide", "summary": "s", "progress": map[string]any{},
		"decision": map[string]any{"class": "work.fix", "question": "which fix?", "free_text": true, "options": []any{}}}})
	if exitOf(err) != domain.ExitUsage {
		t.Fatalf("work.fix without options: %v", err)
	}
	e.sync()
	if it := e.item(f); it.Phase != domain.PhaseOpen || e.item(t1).Phase != domain.PhaseOpen || it.Ask != nil {
		t.Fatalf("flow %s, turn %s, ask %+v", it.Phase, e.item(t1).Phase, it.Ask)
	}
}

// Major #6: asking the same permit again in the same generation returns the permit already asked or granted: one row,
// one event, and one question to the owner after the turn.
func TestPermitAskedTwiceIsOneQuestion(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	ask := func(effect, subject string) decisions.PermitResult {
		var r decisions.PermitResult
		_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": effect, "subject": subject}), &r)
		return r
	}
	a1, a2 := ask("merge_own", "o/r#1"), ask("merge_own", "o/r#1")
	g1, g2 := ask("notify_external", "chat:thread:t1"), ask("notify_external", "chat:thread:t1")
	if a1.Permit == "" || a1.Permit != a2.Permit || a2.State != decisions.PermitAsked || g1.Permit != g2.Permit || g2.State != decisions.PermitGranted {
		t.Fatalf("asked %+v %+v, granted %+v %+v", a1, a2, g1, g2)
	}
	if n, m := e.count(domain.EvPermitAsked, f), e.count(domain.EvPermitGranted, f); n != 1 || m != 1 {
		t.Fatalf("permit events: asked %d, granted %d", n, m)
	}
	e.report(mainAgent, t1, adv)
	e.sync()
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "yes"})
	e.sync()
	if it := e.item(f); it.Phase != domain.PhaseOpen || e.count(domain.EvDecisionRequested, f) != 1 {
		t.Fatalf("asked the owner again: %s, %d questions", it.Phase, e.count(domain.EvDecisionRequested, f))
	}
}

// Major #7: an item waiting for an answer cannot become a flow (its question would stay behind unanswered); a waiting
// item that becomes a flow records the phase change and loses its own wait timer.
func TestFlowStartPhases(t *testing.T) {
	e := setup(t)
	q := e.newItem("asked")
	e.must(ownerID, "decision.request", map[string]any{"id": q, "ask": map[string]any{"question": "which?", "options": []map[string]any{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}}}})
	if _, err := e.do(ownerID, "flow.start", map[string]any{"item": q, "coordinator": "main", "until": "u"}); exitOf(err) != domain.ExitConflict {
		t.Fatalf("flow.start on needs_input: %v", err)
	}
	if it := e.item(q); it.Phase != domain.PhaseNeedsInput || items.IsFlow(it) {
		t.Fatalf("the refused start changed the item: %s", it.Phase)
	}

	w := e.newItem("waiting")
	e.must(ownerID, "item.transition", map[string]any{"id": w, "to": "waiting", "reason": "later",
		"waiting_on": map[string]any{"kind": "time", "ref": e.now.Add(time.Hour).Format(time.RFC3339)}})
	before := e.count(domain.EvItemPhaseChanged, w)
	e.startFlow(w, nil)
	var timer bool
	e.update(func(tx *store.Tx) (err error) { _, timer, err = clock.Get(tx, "wait_"+w); return })
	if e.count(domain.EvItemPhaseChanged, w) != before+1 || timer || e.item(w).Phase != domain.PhaseOpen {
		t.Fatalf("waiting → flow: phase events %d → %d, item timer %v, phase %s", before, e.count(domain.EvItemPhaseChanged, w), timer, e.item(w).Phase)
	}
	e.verify()
}

// T-KIND: a plan unit is moved by its flow; flow.start on one is refused like on a turn.
func TestFlowStartRefusesPlanUnit(t *testing.T) {
	e := setup(t)
	parent := e.newItem("parent")
	var unit string
	e.update(func(tx *store.Tx) error {
		it, _, err := items.Create(tx, domain.Item{Kind: domain.KindFlowUnit, Phase: domain.PhaseOpen, Title: "u"}, parent, e.now)
		unit = it.ID
		return err
	})
	if _, err := e.do(ownerID, "flow.start", map[string]any{"item": unit, "coordinator": "main", "until": "u"}); exitOf(err) != domain.ExitUsage {
		t.Fatalf("flow.start on a plan unit: %v", err)
	}
}

// Nit #10: a turn that asked a permit and concluded wait ends the step on the permit question: the wait is not armed
// (no flow.waiting, no timer set and dropped in the same step).
func TestAskedPermitWithWaitArmsNoTimer(t *testing.T) {
	e := setup(t)
	f := e.newItem("x")
	e.startFlow(f, nil)
	e.sync()
	t1 := e.turn(f)
	e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_own", "subject": "o/r#1"})
	e.report(mainAgent, t1, Result{Conclusion: ResWait, Summary: "w", Progress: Progress{Progressed: true}, Wait: &ResultWait{Fact: &FactKey{Type: "pr.updated"}}})
	e.sync()
	var timer bool
	e.update(func(tx *store.Tx) (err error) { _, timer, err = clock.Get(tx, TimerID(f)); return })
	if it := e.item(f); it.Phase != domain.PhaseNeedsInput || e.count(domain.EvFlowWaiting, f) != 0 || timer {
		t.Fatalf("phase %s, flow.waiting %d, timer %v", it.Phase, e.count(domain.EvFlowWaiting, f), timer)
	}
	e.guaranteed(f)
}

// Nit #8: a pull request the owner opened, proposed into an item that the owner then accepted and made a flow by hand,
// is the owner's: merge_own is not tightened to merge_external.
func TestMergeOwnFromAProposedSourceEvent(t *testing.T) {
	e := setup(t)
	e.f.o.OwnerOf = func(_ *store.Tx, ev domain.SourceEvent) bool { return ev.Type == "pr.opened" }
	f := e.newItem("ship my PR")
	src := domain.Source{ID: "src_code"}
	e.update(func(tx *store.Tx) error {
		if err := runner.AppendInternal(tx, src, domain.SourceEvent{ID: "pr-1-opened", Type: "pr.opened", Subject: "my PR", OccurredAt: e.now,
			CorrelationKeys: []string{"o/r#1"}}); err != nil {
			return err
		}
		evs, err := runner.Events(tx, src.ID)
		if err != nil || len(evs) != 1 {
			t.Fatalf("source event: %v %d", err, len(evs))
		}
		return runner.SetDisposition(tx, evs[0].ID, domain.DispositionProposed, f, "")
	})
	e.startFlow(f, nil)
	e.sync()
	var r decisions.PermitResult
	_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_own", "subject": "o/r#1"}), &r)
	if r.Effect != domain.ClassMergeOwn || r.State != decisions.PermitGranted {
		t.Fatalf("the owner's own PR: %+v", r)
	}
}

// Major #5: with launch.reuse_session, a turn resumes the session of the previous turn when the same executor ran it,
// even before that run settled (the session is recorded at launch); a turn by another executor, a retry and a flow
// that does not reuse sessions start fresh; the first turn of a migrated goal resumes the goal's session.
func TestTurnResumesTheSession(t *testing.T) {
	e := setup(t)
	e.sp.sessions = true
	f := e.newItem("x")
	e.startFlow(f, map[string]any{"launch": map[string]any{"reuse_session": true}})
	e.sync()
	e.report(mainAgent, e.turn(f), adv)
	e.sync()
	if got := e.sp.starts[1].Resume; got != "sess-run_01" {
		t.Fatalf("turn 2 by the same executor resumes %q", got)
	}

	sp := e.spec(f)
	prev := sp.State.Turn.ID
	var got []string
	e.update(func(tx *store.Tx) error {
		sp.State.Last = &Last{Turn: prev}
		for _, c := range []struct {
			sp Spec
			t  Turn
		}{
			{sp, Turn{Executor: "main"}},             // same executor: its session
			{sp, Turn{Executor: "rev2"}},             // another executor: fresh
			{sp, Turn{Executor: "main", Retries: 1}}, // a retry: fresh
			{func() Spec { s := sp; s.Launch.ReuseSession = false; return s }(), Turn{Executor: "main"}},                      // not reusing: fresh
			{func() Spec { s := sp; s.State.Last = nil; s.Launch.Session = "goal-sess"; return s }(), Turn{Executor: "main"}}, // migrated goal
		} {
			r, err := e.f.resumeOf(tx, c.sp, &c.t)
			if err != nil {
				return err
			}
			got = append(got, r)
		}
		return nil
	})
	if want := []string{"sess-run_02", "", "", "", "goal-sess"}; !slices.Equal(got, want) {
		t.Fatalf("resume = %q, want %q", got, want)
	}
}

// Major (review 2) #2: Sync reads the owner's answer but the step applying it fails (a transient fault) and the cursor
// moves on. The flow is open with its question answered and the state still asked: it has no wake guarantee (Missing
// reports it), the scan applies the answer once (the granted turns and a new turn), and later Syncs and scans change
// nothing.
func TestAnswerStepFailedScanApplies(t *testing.T) {
	e := setup(t)
	var faults []error
	e.f.o.OnError = func(err error) { faults = append(faults, err) }
	f := e.newItem("x")
	e.startFlow(f, map[string]any{"budget": map[string]any{"max_turns": 1}})
	e.sync()
	e.report(mainAgent, e.turn(f), adv)
	e.sync()
	if it := e.item(f); it.Phase != domain.PhaseNeedsInput || it.Ask.Code != domain.AskFlowBudgetExhausted {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "more_turns"})
	e.guaranteed(f) // the answer is past the cursor: Sync will read it
	e.sp.fail = errors.New("database is locked")
	e.sync()
	if len(faults) != 1 {
		t.Fatalf("the step did not fail once: %v", faults)
	}
	it, sp := e.item(f), e.spec(f)
	if it.Phase != domain.PhaseOpen || sp.State.Asked == nil || it.Ask.Resolution == nil || sp.State.Turn != nil {
		t.Fatalf("not the state of a failed answer step: %s, asked %+v, turn %+v", it.Phase, sp.State.Asked, sp.State.Turn)
	}
	var missing []string
	e.update(func(tx *store.Tx) (err error) { missing, err = Missing(tx); return })
	if len(missing) != 1 || missing[0] != f {
		t.Fatalf("Missing after the cursor passed the answer = %v", missing)
	}
	e.sync() // the cursor moved: Sync does not read the answer again
	if e.spec(f).State.Asked == nil {
		t.Fatal("a later Sync applied the answer")
	}

	if err := e.f.Scan(bg); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		sp := e.spec(f)
		if n := e.count(domain.EvFlowTurnStarted, f); n != 2 || sp.State.Asked != nil || sp.State.GrantedTurns != MoreTurns || sp.State.Turn == nil ||
			sp.State.Turn.Gen != 2 || e.item(f).Phase != domain.PhaseOpen {
			t.Fatalf("%s: %d turns, asked %+v, granted %d, turn %+v, phase %s", when, n, sp.State.Asked, sp.State.GrantedTurns, sp.State.Turn, e.item(f).Phase)
		}
		e.guaranteed(f)
	}
	check("after the scan")
	e.sync()
	if err := e.f.Scan(bg); err != nil {
		t.Fatal(err)
	}
	check("after another Sync and scan")
	if len(faults) != 1 {
		t.Errorf("faults: %v", faults)
	}
	e.verify()
}

// Nit (review 2) #3: an owner's note (free text) on flow_idle or flow_budget_exhausted goes on as a choice to go on
// would: the idle count starts over, the exhausted limit is lifted (turns granted at the turn limit), so the note's
// turn starts and the same question does not come back at once; the note is carried into that turn.
func TestDecideHandBackNoteGoesOn(t *testing.T) {
	past := now.Add(-time.Hour)
	for _, c := range []struct {
		name    string
		code    domain.AskCode
		params  map[string]string
		prep    func(*Spec)
		granted int
	}{
		{"idle", domain.AskFlowIdle, map[string]string{"idle": "2"}, func(s *Spec) { s.State.Idle = 2 }, 0},
		{"turns", domain.AskFlowBudgetExhausted, map[string]string{"limit": "turns"}, func(s *Spec) { s.Budget.MaxTurns = 1 }, MoreTurns},
		{"rework", domain.AskFlowBudgetExhausted, map[string]string{"limit": "again", "step": StepTurn}, func(s *Spec) { s.State.Again = map[string]int{StepTurn: 4} }, 0},
		{"deadline", domain.AskFlowBudgetExhausted, map[string]string{"limit": "deadline"}, func(s *Spec) { s.Budget.Deadline = &past }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			sp := handedBack(c.code, c.params)
			c.prep(&sp)
			o := Decide(Input{Flow: "f", Now: now, Spec: sp, Phase: domain.PhaseOpen, Signals: answer("", "try the other API")})
			st := o.Spec.State
			if !slices.Contains(kinds(o.Actions), ActStartTurn) || slices.Contains(kinds(o.Actions), ActHandBack) || o.Phase != domain.PhaseOpen {
				t.Fatalf("handed back again instead of a turn: %s %v", o.Phase, kinds(o.Actions))
			}
			if st.Idle != 0 || st.GrantedTurns != c.granted || st.Again[StepTurn] != 0 || o.Spec.Budget.Deadline != nil {
				t.Errorf("idle %d, granted %d, again %d, deadline %v", st.Idle, st.GrantedTurns, st.Again[StepTurn], o.Spec.Budget.Deadline)
			}
			if len(st.Decided) != 1 || st.Decided[0].Text != "try the other API" {
				t.Errorf("the note is not carried: %+v", st.Decided)
			}
		})
	}
}

// Nit (review 2) #3: the rework limit was handed back while the turn limit is reached too; "change the executor" grants
// the turns as well, so the new executor runs at once instead of a second hand-back for the turn limit.
func TestDecideChangeExecutorAtBothLimits(t *testing.T) {
	sp := handedBack(domain.AskFlowBudgetExhausted, map[string]string{"limit": "again", "step": StepTurn})
	sp.Budget.MaxTurns = 1
	sp.State.Again = map[string]int{StepTurn: 4}
	o := Decide(Input{Flow: "f", Now: now, Spec: sp, Phase: domain.PhaseOpen, Signals: answer("change_executor", "rev2")})
	st := o.Spec.State
	if !slices.Contains(kinds(o.Actions), ActStartTurn) || slices.Contains(kinds(o.Actions), ActHandBack) || st.Turn == nil || st.Turn.Executor != "rev2" {
		t.Fatalf("not one answer to go on: %s %v, turn %+v", o.Phase, kinds(o.Actions), st.Turn)
	}
	if st.GrantedTurns != MoreTurns || st.Again[StepTurn] != 0 {
		t.Errorf("granted %d, again %d", st.GrantedTurns, st.Again[StepTurn])
	}
}

// Nit (review of PR #670): the turn limit was handed back while the step's rework count and the deadline were exceeded
// too; going on with more turns lifts every limit exceeded now, so the flow runs a turn instead of a second hand-back.
func TestDecideMoreTurnsLiftsEveryExceededLimit(t *testing.T) {
	past := now.Add(-time.Hour)
	sp := handedBack(domain.AskFlowBudgetExhausted, map[string]string{"limit": "turns", "turns": "1"})
	sp.Budget.MaxTurns, sp.Budget.Deadline = 1, &past
	sp.State.Turns, sp.State.Again = 1, map[string]int{StepTurn: 4}
	o := Decide(Input{Flow: "f", Now: now, Spec: sp, Phase: domain.PhaseOpen, Signals: answer("more_turns", "")})
	st := o.Spec.State
	if !slices.Contains(kinds(o.Actions), ActStartTurn) || slices.Contains(kinds(o.Actions), ActHandBack) || o.Spec.Budget.Deadline != nil || st.Again[StepTurn] != 0 || st.GrantedTurns != MoreTurns {
		t.Fatalf("not one answer to go on: %s %v, deadline %v, again %v, granted %d", o.Phase, kinds(o.Actions), o.Spec.Budget.Deadline, st.Again, st.GrantedTurns)
	}
}
