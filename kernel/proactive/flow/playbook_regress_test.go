package flow

import (
	"testing"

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
