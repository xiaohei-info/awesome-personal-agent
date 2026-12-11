package flow

import (
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// prEnv is the Case 2A project with the roles of pr-review mapped too.
func prEnv(t *testing.T) (*env, string) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj,
		"autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]string{"implementer": "impl", "reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev",
			"deployer": "ops", "responder": "impl", "reviewer_light": "rev"},
		"small_change": map[string]any{"core_paths": []string{"kernel/orders/**", "kernel/risk/**"}}})
	return e, proj
}

// fail in the new generation and send an approved PR to await_update for 7 days).
func TestPRReviewApprovedMergeRunsMergeStep(t *testing.T) {
	e, proj := prEnv(t)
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
