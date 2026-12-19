package flow

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// A partial fix (engineering norms M4: rework tests cover "partially fixed, the remaining blocker reported again"). The
// review reports F1 and F2; the fix resolves F1 only; the next review reports F2 alone. F1 is closed (the review stopped
// reporting it) and F2 stayed open, so nothing came back after being closed: the flow is not handed back as not
// converging, and the fix turn's brief lists F2 as open and F1 as fixed. F2 reported again and again is bounded by the
// rework budget, not by the convergence check: after the third report the next review is warned of the last round, and
// the fourth hands the flow back as flow_budget_exhausted. Only a closed blocker reported open again (F1 regressing) is
// flow_not_converging, and it names that blocker only.
func TestPartialFixReworkConverges(t *testing.T) {
	start := func(t *testing.T) (*env, string) {
		e, proj := deliveryEnv(t)
		x := e.projectItem(proj, "partial fix")
		e.startPlaybook(x, "change-delivery")
		e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "go test ./kernel/orders/... ok"})
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1"), blocker("F2")}})
		e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange, Summary: "fixed F1; F2 needs a schema change"})
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F2")}})
		return e, x
	}
	notHandedBack := func(t *testing.T, e *env, x, when string) {
		t.Helper()
		if it := e.item(x); it.Ask != nil || it.Phase != domain.PhaseOpen {
			t.Fatalf("%s: handed back (%s): %+v", when, it.Phase, it.Ask)
		}
	}

	t.Run("the remaining blocker is bounded by the rework budget", func(t *testing.T) {
		e, x := start(t)
		notHandedBack(t, e, x, "F2 reported again after F1 was fixed")
		fix := e.current(x)
		body := e.item(fix.ID).Body
		if fix.Step != "fix" || !strings.Contains(body, "review/F2") || !strings.Contains(body, "修过的阻塞问题") || !strings.Contains(body, "review/F1") {
			t.Fatalf("the fix brief does not carry F2 open and F1 fixed (step %s):\n%s", fix.Step, body)
		}
		if open := strings.SplitN(body, "修过的阻塞问题", 2)[0]; strings.Contains(open[strings.LastIndex(open, "未关的阻塞问题"):], "review/F1") {
			t.Fatalf("F1 is still listed as open:\n%s", body)
		}

		e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange, Summary: "F2 still needs the schema change"})
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F2")}})
		notHandedBack(t, e, x, "F2 reported a third time")

		e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange})
		if rv := e.current(x); rv.Step != "review" || !strings.Contains(e.item(rv.ID).Body, "末轮返工预警") {
			t.Fatalf("the last rework round is not announced to the review (step %s):\n%s", rv.Step, e.item(rv.ID).Body)
		}
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F2")}})
		it := e.item(x)
		if it.Ask == nil || it.Ask.Code != domain.AskFlowBudgetExhausted || it.Ask.Params["step"] != "review" || it.Ask.Params["limit"] != "again" {
			t.Fatalf("a blocker reported a fourth time is not handed back on the rework budget: %s %+v", it.Phase, it.Ask)
		}
		if e.questions(x) != 1 {
			t.Fatalf("questions put: %d, want 1", e.questions(x))
		}
	})

	t.Run("a fixed blocker that comes back is not converging", func(t *testing.T) {
		e, x := start(t)
		e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange})
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1"), blocker("F2")}})
		it := e.item(x)
		if it.Ask == nil || it.Ask.Code != domain.AskFlowNotConverging || it.Ask.Params["fingerprints"] != "review/F1" {
			t.Fatalf("F1 reported open after it was fixed: %s %+v", it.Phase, it.Ask)
		}
	})
}
