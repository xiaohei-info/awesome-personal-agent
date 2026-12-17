package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// prReviewEnv is the Case 2A project with the roles of pr-review mapped too.
func prReviewEnv(t *testing.T) (*env, string) {
	e, proj := deliveryEnv(t)
	e.mapPRReview(proj)
	return e, proj
}

// mapPRReview maps the roles of pr-review in the Case 2A project.
func (e *env) mapPRReview(proj string) {
	e.must(ownerID, "project.automation", map[string]any{"id": proj,
		"autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]string{"implementer": "impl", "reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev",
			"deployer": "ops", "responder": "impl", "reviewer_light": "rev"},
		"small_change": map[string]any{"core_paths": []string{"kernel/orders/**", "kernel/risk/**"}}})
}

// B1: a gate followed by a step with a declared effect. The question holds the flow at the effect's step (merge_ask),
// so the owner's yes, which starts a new generation, runs that step instead of deciding findings_clear again (it would
// fail in the new generation and send an approved PR to await_update for 7 days).
func TestPRReviewApprovedMergeRunsMergeStep(t *testing.T) {
	e, proj := prReviewEnv(t)
	x := e.projectItem(proj, "review o/r#9")
	e.startPlaybook(x, "pr-review")
	e.play(x, "ack", Result{Conclusion: ResAdvance})
	e.play(x, "review", Result{Conclusion: ResAdvance})
	e.play(x, "reply", Result{Conclusion: ResAdvance})
	it := e.item(x)
	if st := e.spec(x).State; it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != string(domain.ClassMergeExternal) || st.Step != "merge_ask" {
		t.Fatalf("merge question: %s step %s ask %+v", it.Phase, st.Step, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	if w := e.spec(x).State.Wait; w != nil {
		t.Fatalf("an approved merge waits instead of merging: %+v", w)
	}
	e.play(x, "merge_ask", Result{Conclusion: ResAdvance, Evidence: []string{"pr:o/r#9 merged"}})
	if p := e.item(x).Phase; p != domain.PhaseReview && p != domain.PhaseDone {
		t.Fatalf("after the merge: %s %+v", p, e.spec(x).State)
	}
	if n := e.questions(x); n != 1 {
		t.Fatalf("questions = %d, want only the merge", n)
	}
	e.verify()
}

// B1: on the small path of change-delivery the merge question holds the flow at merge, not at the classify gate.
func TestCase2ASmallChangeHeldAtMerge(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "typo")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
	if st := e.spec(x).State; e.item(x).Ask == nil || st.Step != "merge" || st.Turn != nil {
		t.Fatalf("not held at merge: %s step %s turn %+v", e.item(x).Phase, st.Step, st.Turn)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	if tn := e.current(x); tn.Step != "merge" || tn.Executor != "impl" {
		t.Fatalf("after the answer: %+v", tn)
	}
}

// B4: the owner declines the merge of change-delivery: the flow goes to the owner's review at once, it does not loop
// through the review step until max_turns (the 30-day denial would decline every later merge without asking).
func TestCase2AMergeDeclinedGoesToReview(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.implemented(x)
	turns := e.spec(x).State.Turns
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "no"})
	e.sync()
	st := e.spec(x).State
	if p := e.item(x).Phase; p != domain.PhaseReview || st.Turn != nil || st.Turns != turns {
		t.Fatalf("declined merge: %s turns %d→%d turn %+v", p, turns, st.Turns, st.Turn)
	}
	e.verify()
}

// B4: the same for plan-units: a declined merge goes to the owner's review, not back to the acceptance step.
func TestCase2BMergeDeclinedGoesToReview(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "y")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Units: []Unit{{ID: "u1", Title: "schema"}}})
	u := e.spec(y).State.Units[0].Item
	e.play(u, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u, "review", Result{Conclusion: ResAdvance})
	e.play(u, "integrate", Result{Conclusion: ResAdvance})
	e.play(y, "accept", Result{Conclusion: ResAdvance, Verification: "integration ok"})
	if it := e.item(y); it.Ask == nil || e.spec(y).State.Step != "merge" {
		t.Fatalf("merge question: %s %+v", it.Phase, e.spec(y).State)
	}
	turns := e.spec(y).State.Turns
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": "no"})
	e.sync()
	st := e.spec(y).State
	if p := e.item(y).Phase; p != domain.PhaseReview || st.Turn != nil || st.Turns != turns {
		t.Fatalf("declined merge: %s turns %d→%d turn %+v", p, turns, st.Turns, st.Turn)
	}
}

// B2: the maintenance scan recomputes the release train without ending the quiet window; the train departs when its
// timer fires.
func TestTrainScanKeepsQuietWindow(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.boarded(x)
	due := e.now.Add(30 * time.Minute)
	for range 3 {
		e.now = e.now.Add(5 * time.Minute)
		if err := e.f.Scan(bg); err != nil {
			t.Fatal(err)
		}
		e.sync()
		if rs := e.releases(proj); len(rs) != 0 {
			t.Fatalf("the scan departed the train inside the quiet window at %v", e.now)
		}
		if at, ok := e.timerAt(TrainTimerID(proj)); !ok || !at.Equal(due) {
			t.Fatalf("the scan moved the train timer: %v %v, want %v", at, ok, due)
		}
	}
	e.tick(15 * time.Minute)
	if rs := e.releases(proj); len(rs) != 1 || e.spec(rs[0]).Train.Reason != DepartQuiet {
		t.Fatalf("no departure when the timer fired: %v", rs)
	}
}

// B3: a delivery left for the owner's acceptance after its release, or held by the owner, is not in flight: a later
// member departs after the quiet window, not after max_wait_hours.
func TestTrainQuietWithDeliveryInReviewOrHeld(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.boarded(x)
	e.tick(30 * time.Minute)
	r := e.releases(proj)[0]
	e.must(ownerID, "decision.answer", map[string]any{"id": r, "choice": "yes"})
	e.sync()
	e.play(r, "deploy", Result{Conclusion: ResAdvance})
	e.play(r, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(r, "publish", Result{Conclusion: ResAdvance})
	if p := e.item(x).Phase; p != domain.PhaseReview {
		t.Fatalf("member after the release: %s", p)
	}
	held := e.projectItem(proj, "held")
	e.startPlaybook(held, "change-delivery")
	e.must(ownerID, "flow.pause", map[string]any{"id": held})
	e.sync()
	x2 := e.projectItem(proj, "x2")
	e.startPlaybook(x2, "change-delivery")
	e.boarded(x2)
	if at, ok := e.timerAt(TrainTimerID(proj)); !ok || !at.Equal(e.now.Add(30*time.Minute)) {
		t.Fatalf("train timer %v %v, want the quiet window %v", at, ok, e.now.Add(30*time.Minute))
	}
}

// M1: a turn started again after a transient run failure, or as a supplementary turn, keeps its step's role and runner.
func TestPlaybookRetryKeepsRoleAndRunner(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	for _, outcome := range []string{OutcomeTransient, OutcomeExited} {
		t1 := e.current(x)
		if err := e.f.Step(bg, x, []Signal{{Kind: SigRunEnded, Ref: t1.ID, Detail: map[string]string{"outcome": outcome}}}); err != nil {
			t.Fatal(err)
		}
		t2 := e.current(x)
		last := e.sp.starts[len(e.sp.starts)-1]
		if t2.ID == t1.ID || t2.Role != "implementer" || t2.Runner != "task" || last.Runner != "task" || last.Turn != t2.ID {
			t.Fatalf("%s: turn %+v started %+v", outcome, t2, last)
		}
		if !strings.Contains(e.item(t2.ID).Body, "implementer") {
			t.Errorf("%s: the brief lost the role:\n%s", outcome, e.item(t2.ID).Body)
		}
	}
}

// M2: 20 planned units with long titles and long briefs in Chinese: spec.flow stays within its limit and does not grow
// with the briefs, and each unit item's body is its whole brief, whatever the other units planned.
func TestPlanUnitsLongBriefsWhole(t *testing.T) {
	plan := func(brief string) (Spec, []string, []string) {
		e, proj := deliveryEnv(t)
		y := e.projectItem(proj, "orders v3")
		e.startPlaybook(y, "plan-units")
		us := make([]Unit, MaxUnits)
		briefs := make([]string, MaxUnits)
		for i := range us {
			briefs[i] = fmt.Sprintf("%02d：", i) + brief
			us[i] = Unit{ID: fmt.Sprintf("u%02d", i), Title: strings.Repeat("订单结算模块重构", 12), Brief: briefs[i]}
		}
		e.play(y, "plan", Result{Conclusion: ResAdvance, Units: us})
		it, sp := e.item(y), e.spec(y)
		if st := sp.State; it.Phase != domain.PhaseWaiting || st.Wait == nil || st.Wait.Kind != WaitUnits || len(st.Units) != MaxUnits {
			t.Fatalf("units did not start: %s %+v", it.Phase, st.Wait)
		}
		var raw struct {
			Flow json.RawMessage `json:"flow"`
		}
		if err := json.Unmarshal(it.Spec, &raw); err != nil || len(raw.Flow) > MaxSpecBytes {
			t.Fatalf("spec.flow is %d bytes (%v)", len(raw.Flow), err)
		}
		var bodies []string
		for _, u := range sp.State.Units {
			if u.Item != "" {
				bodies = append(bodies, e.item(u.Item).Body)
			}
		}
		return sp, briefs, bodies
	}
	long := strings.Repeat("把结算拆成独立步骤并补齐对账与回滚的测试。", 40) // ~2.5 KB each, ~50 KB in all
	sp, briefs, bodies := plan(long)
	if len(bodies) == 0 {
		t.Fatal("no unit started")
	}
	for i, b := range bodies {
		if b != briefs[i] {
			t.Errorf("unit %d body is not its whole brief (%d of %d bytes)", i, len(b), len(briefs[i]))
		}
	}
	short, _, _ := plan("短")
	units := func(s Spec) string {
		for i := range s.State.Units {
			s.State.Units[i].Item = "" // item ids differ between the two flows
		}
		b, _ := json.Marshal(s.State.Units)
		return string(b)
	}
	if a, b := units(sp), units(short); a != b {
		t.Errorf("the units in spec.flow change with the briefs:\n%s\n%s", a, b)
	}
}

// subflows are the unit subflows started under the flow parent.
func (e *env) subflows(parent string) []string {
	var out []string
	e.update(func(tx *store.Tx) error {
		all, err := items.List(tx, items.Filter{})
		for _, it := range all {
			if sp, ok := specOf(it); ok && sp.ParentFlow == parent {
				out = append(out, it.ID)
			}
		}
		return err
	})
	return out
}

// askPermit asks for effect from inside the flow's turn in flight, as the turn's executor; the owner decides it.
func (e *env) askPermit(flow, effect, subject string) {
	e.t.Helper()
	var r struct{ State string }
	_ = json.Unmarshal(e.must(as(e.current(flow).Executor), "flow.permit", map[string]any{"id": flow, "effect": effect, "subject": subject}), &r)
	if r.State != "asked" {
		e.t.Fatalf("permit %s: %+v, want asked", effect, r)
	}
}

// A permit asked inside the planning turn holds the flow before its expand step: no unit starts before the owner
// answers; after the answer the planned units start once and the plan is not sent back (no units_invalid, no orphan
// unit subflows).
func TestPendingPermitHoldsExpand(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	e.askPermit(y, "deploy", "env:staging")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Units: []Unit{{ID: "u1", Title: "schema"}, {ID: "u2", Title: "api", Deps: []string{"u1"}}}})
	it, st := e.item(y), e.spec(y).State
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != "deploy" || st.Step != "units" || st.Wait != nil || len(st.Units) != 0 {
		t.Fatalf("not held before the expand step: %s %+v state %+v", it.Phase, it.Ask, st)
	}
	if kids := e.subflows(y); len(kids) != 0 {
		t.Fatalf("units started before the answer: %v", kids)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": "yes"})
	e.sync()
	st = e.spec(y).State
	if e.item(y).Phase != domain.PhaseWaiting || st.Step != "units" || st.Wait == nil || st.Wait.Kind != WaitUnits || st.Again["plan"] != 0 || slices.ContainsFunc(st.Gates, func(g string) bool { return strings.HasPrefix(g, FindingUnitsInvalid) }) {
		t.Fatalf("after the answer: %s %+v", e.item(y).Phase, st)
	}
	kids := e.subflows(y)
	if len(kids) != 1 || len(st.Units) != 2 || st.Units[0].Item != kids[0] || st.Units[0].State != UnitRunning || st.Units[1].State != UnitPending {
		t.Fatalf("units after the answer: %v %+v", kids, st.Units)
	}
	e.sync() // replaying starts nothing more
	if kids := e.subflows(y); len(kids) != 1 {
		t.Fatalf("units started twice: %v", kids)
	}
	e.guaranteed(y)
	e.verify()
}

// A permit asked inside the merge turn holds the flow before the release train's station: the train does not depart
// with it before the owner answers; after the answer it boards once and one release carries it.
func TestPendingPermitHoldsReleaseTrain(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.implemented(x)
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	e.askPermit(x, "deploy", "env:prod")
	e.play(x, "merge", Result{Conclusion: ResAdvance})
	it, st := e.item(x), e.spec(x).State
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != "deploy" || st.Step != "train" || st.Wait != nil {
		t.Fatalf("not held before the station: %s %+v state %+v", it.Phase, it.Ask, st)
	}
	e.tick(24 * time.Hour)
	if rs := e.releases(proj); len(rs) != 0 {
		t.Fatalf("the train departed before the answer: %v", rs)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	if w := e.spec(x).State.Wait; e.item(x).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitTrain || w.Ref != "" {
		t.Fatalf("not at the station after the answer: %s %+v", e.item(x).Phase, w)
	}
	e.tick(30 * time.Minute)
	rs := e.releases(proj)
	if len(rs) != 1 || !slices.Equal(e.spec(rs[0]).Train.Members, []string{x}) {
		t.Fatalf("one release carrying x, got %v", rs)
	}
	e.tick(24 * time.Hour)
	if rs := e.releases(proj); len(rs) != 1 {
		t.Fatalf("departed twice: %v", rs)
	}
	e.guaranteed(x)
	e.verify()
}

// A permit asked inside the review turn is the flow's question before the merge step requests its own effect: the
// merge permit is requested only after the owner answered, then asked as the next question, and the merge turn runs.
func TestPendingPermitBeforeNextStepEffect(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	e.askPermit(x, "deploy", "env:staging")
	e.play(x, "review", Result{Conclusion: ResAdvance})
	it, st := e.item(x), e.spec(x).State
	if it.Ask == nil || it.Ask.Params["class"] != "deploy" || st.Step != "merge" || len(st.Pending) != 0 || e.questions(x) != 1 {
		t.Fatalf("first question: %s %+v state %+v", it.Phase, it.Ask, st)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	if it := e.item(x); it.Ask == nil || !strings.HasPrefix(it.Ask.Params["class"], "merge_") || e.questions(x) != 2 || e.spec(x).State.Turn != nil {
		t.Fatalf("merge question after the answer: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	e.play(x, "merge", Result{Conclusion: ResAdvance})
	if w := e.spec(x).State.Wait; w == nil || w.Kind != WaitTrain || e.questions(x) != 2 {
		t.Fatalf("not on the train: %+v, questions %d", w, e.questions(x))
	}
	e.guaranteed(x)
	e.verify()
}
