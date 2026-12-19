//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// defectOn is a blocking finding a unit's review reports in an upstream unit at anchor.
func defectOn(upstream, anchor string) flow.Finding {
	return flow.Finding{ID: "F-" + anchor, Severity: "blocker", Status: "open", Evidence: "the api drops the order id at " + anchor,
		Upstream: upstream, Anchors: []string{anchor}}
}

// again is the turn's result concluding again with findings.
func again(tn Turn, fs ...flow.Finding) *Reply {
	res := adv(tn)
	res.Conclusion, res.Findings = flow.ResAgain, fs
	return &Reply{Result: res}
}

// fanOut is plan-units with u01 and units u02..u0n on it.
func fanOut(n int) Scenario {
	return Scenario{Units: Units(n, 0, func(i int) []int {
		if i > 1 {
			return []int{1}
		}
		return nil
	})}
}

// parked waits until the unit of y parks on an upstream defect.
func (r *Rig) parked(y, unit string) {
	r.T.Helper()
	r.Until(unit+" parked on its flow", func() bool {
		u := r.unitItem(y, unit)
		if u == "" {
			return false
		}
		w := r.flowOrNil(u).Flow.State.Wait
		return w != nil && w.Kind == flow.WaitUpstream
	})
}

// incrementPrompts returns the prompt of each increment turn played.
func (r *Rig) prompts(flowID, step string) []string {
	var out []string
	for _, tn := range r.Played() {
		if tn.Flow == flowID && tn.Step == step {
			out = append(out, tn.Prompt)
		}
	}
	return out
}

// E2E-5 (blueprint §8.3) defect feedback: u02's review finds a defect in u01 and parks; the flow's increment turn
// names the report and adds a fix unit before u02; once the fix unit is delivered u02 wakes at fix with the kernel's
// upstream_added finding and delivers; the plan went up one revision.
func TestE2E05DefectFixUnit(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(2)
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 1:
			return again(tn, defectOn("u01", "api/orders.go:Create"))
		case tn.Step == "increment":
			return &Reply{Result: r.fixDelta(tn)}
		}
		return nil
	}
	y := r.Start("orders", "plan-units", nil)
	r.ToReview(y)

	p := r.Plan(y)
	if p.Rev != 2 || p.Counts["done"] != 3 || p.Fixes.Used != 1 {
		t.Fatalf("plan rev %d counts %v fixes %+v", p.Rev, p.Counts, p.Fixes)
	}
	inc := r.prompts(y, "increment")
	if len(inc) != 1 || !strings.Contains(inc[0], "api/orders.go:Create") {
		t.Fatalf("increment turns %d; the one naming the report lacks its anchor", len(inc))
	}
	u2 := r.Unit(y, "u02")
	fix := r.prompts(u2, "fix")
	if len(fix) != 1 || !strings.Contains(fix[0], flow.FindingUpstreamAdded+"fx-u02") {
		t.Fatalf("u02 did not wake at fix with upstream_added:fx-u02 (%d fix turns)", len(fix))
	}
	r.CheckLedger()
}

// E2E-5 L-03: u02 and u03 report defects in u01 while one increment turn runs; that turn names only u02's report and
// its revision wakes nobody else: u03 stays parked until the next increment turn names its report and its own fix
// unit is delivered.
func TestE2E05ConcurrentReporters(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(3)
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 1:
			return again(tn, defectOn("u01", "api/orders.go:Create"))
		case tn.Unit == "u03" && tn.Step == "review" && tn.Attempt == 1:
			r.Gate("u03-review") // u03 reports once the first increment turn is under way
			return again(tn, defectOn("u01", "api/orders.go:List"))
		case tn.Step == "increment" && tn.Attempt == 1:
			r.Open("u03-review")
			r.Gate("inc1")
			return &Reply{Result: r.fixDelta(tn)}
		case tn.Step == "increment":
			return &Reply{Result: r.fixDelta(tn)}
		}
		return nil
	}
	y := r.Start("orders", "plan-units", nil)
	r.parked(y, "u03")
	r.Open("inc1")
	r.Until("the first revision", func() bool { return r.Plan(y).Rev >= 2 })
	if w := r.Flow(r.Unit(y, "u03")).Flow.State.Wait; w == nil || w.Kind != flow.WaitUpstream {
		t.Fatalf("u03 woke from a revision that did not handle its report: %+v", w)
	}
	r.ToReview(y)
	p := r.Plan(y)
	if p.Rev != 3 || p.Counts["done"] != 5 {
		t.Fatalf("plan rev %d counts %v", p.Rev, p.Counts)
	}
	inc := r.prompts(y, "increment")
	if len(inc) != 2 || !strings.Contains(inc[0], "api/orders.go:Create") || strings.Contains(inc[0], "api/orders.go:List") ||
		!strings.Contains(inc[1], "api/orders.go:List") {
		t.Fatalf("the two increment turns did not each name one report (%d turns)", len(inc))
	}
	for _, u := range []string{"u02", "u03"} {
		if n := len(r.prompts(r.Unit(y, u), "fix")); n != 1 {
			t.Fatalf("%s woke at fix %d times", u, n)
		}
	}
	r.CheckLedger()
}

// E2E-5: a fix unit that reports an upstream defect is handed back (fix_chain: the fix chain is one deep); after the
// owner retries it, the defect it fixed comes back in u02's next review with the same fingerprint, which hands u02
// back as not converging; the owner keeps fixing and the flow ends.
func TestE2E05FixChainAndNotConverging(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(2)
	d := defectOn("u01", "api/orders.go:Create")
	other := flow.Finding{ID: "F-local", Severity: "blocker", Status: "open", Evidence: "u02 misses a nil check"}
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 1:
			return again(tn, d)
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 2: // closes d in the same step
			return again(tn, other)
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 3: // d returns after being closed -> not converging
			return again(tn, d)
		case tn.Unit == "fx-u02" && tn.Step == "review" && tn.Attempt == 1:
			return again(tn, defectOn("u01", "api/orders.go:Update"))
		case tn.Step == "increment":
			return &Reply{Result: r.fixDelta(tn)}
		}
		return nil
	}
	var asked []string
	r.Owner = func(q Question) (string, bool) {
		a := q.View.Ask
		asked = append(asked, string(a.Code)+"/"+a.Params["reason"])
		switch {
		case a.Params["reason"] == flow.ReasonFixChain:
			return "retry", true
		case a.Code == "flow_not_converging":
			return "continue", true
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", nil)
	r.ToReview(y)
	if got := strings.Join(asked, " "); got != "flow_step_failed/fix_chain flow_not_converging/" {
		t.Fatalf("owner questions: %s", got)
	}
	if p := r.Plan(y); p.Rev != 2 || p.Counts["done"] != 3 {
		t.Fatalf("plan rev %d counts %v", p.Rev, p.Counts)
	}
	r.CheckLedger()
}

// E2E-5: with one fix per suspected unit, the second report against u01 exhausts the budget and hands the flow back;
// the owner adds one (flow.budget) and retries, and the flow goes on.
func TestE2E05FixBudget(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(3)
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Unit == "u02" && tn.Step == "review" && tn.Attempt == 1:
			return again(tn, defectOn("u01", "api/orders.go:Create"))
		case tn.Unit == "u03" && tn.Step == "review" && tn.Attempt == 1:
			r.Gate("u03-review") // after u02's fix unit is in
			return again(tn, defectOn("u01", "api/orders.go:List"))
		case tn.Step == "increment":
			return &Reply{Result: r.fixDelta(tn)}
		}
		return nil
	}
	var exhausted map[string]string
	r.Owner = func(q Question) (string, bool) {
		if a := q.View.Ask; a.Code == "flow_budget_exhausted" {
			exhausted = a.Params
			b, _ := json.Marshal(map[string]int{"add_fixes_per_unit": 1})
			if res, err := r.Retry("POST", "/v1/flows/"+q.Flow+"/budget", string(b), "", ""); err != nil || res.Code != 200 {
				r.fail("owner budget: %v %d %s", err, res.Code, res.Body)
			}
			return "retry", true
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", map[string]any{"budget": map[string]int{"max_fixes_per_unit": 1}})
	r.Until("u02's fix unit added", func() bool { return r.Plan(y).Rev >= 2 })
	r.Open("u03-review")
	r.ToReview(y)
	if exhausted["limit"] != flow.LimitFixesPerUnit || exhausted["unit"] != "u01" {
		t.Fatalf("the fix budget was not exhausted per unit: %v", exhausted)
	}
	if b := r.Flow(y).Flow.Budget; b.MaxFixesPerUnit != 2 {
		t.Fatalf("budget after the owner's addition %+v", b)
	}
	if p := r.Plan(y); p.Rev != 3 || p.Fixes.Used != 2 || p.Counts["done"] != 5 {
		t.Fatalf("plan rev %d counts %v fixes %+v", p.Rev, p.Counts, p.Fixes)
	}
	r.CheckLedger()
}
