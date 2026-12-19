//go:build e2e

package deliveryflow

import (
	"testing"
	"time"
)

// E2E-1 (blueprint §8.3): design-plan on one intranet repository, 12 units, at most 4 in parallel on this machine. The
// planner designs, writes the acceptance document and splits; the owner confirms the plan once; the units run through
// unit-delivery four at a time (dependencies honoured); final acceptance, the merge and the release train carry the
// flow to the owner's acceptance.
func TestE2E01DesignPlanTwelveUnits(t *testing.T) {
	r := NewRig(t, Options{})
	deps := func(i int) []int { // the last four units each build on one of the first four
		if i > 8 {
			return []int{i - 8}
		}
		return nil
	}
	r.Scenario = Scenario{Units: Units(12, 3, deps), Flows: 3}
	r.Play = func(tn Turn) *Reply {
		if tn.Parent != "" && tn.Step == "implement" { // units stay up a little so parallel ones overlap
			return &Reply{Result: r.Scenario.Default(tn), Delay: 400 * time.Millisecond}
		}
		return nil
	}
	y := r.Start("orders v3", "design-plan", nil)
	r.AtStation(y)

	p := r.Plan(y)
	if p.Rev != 1 || p.Total != 12 || p.Counts["done"] != 12 {
		t.Fatalf("plan: rev %d total %d counts %v", p.Rev, p.Total, p.Counts)
	}
	if peak := r.Peak(y); peak < 2 || peak > 4 {
		t.Fatalf("unit turns in parallel peaked at %d, want 2..4", peak)
	}
	for i := 1; i <= 12; i++ {
		u := r.Unit(y, UnitID(i))
		for _, step := range []string{"implement", "verify", "review", "integrate"} {
			if n := r.Attempts(u, step); n != 1 {
				t.Fatalf("unit %s step %s played %d times", UnitID(i), step, n)
			}
		}
	}
	// A dependent unit starts only after its upstream is done.
	order := map[string]int{}
	for i, tn := range r.Played() {
		if tn.Step == "implement" && tn.Unit != "" {
			order[tn.Unit] = i
		}
		if tn.Step == "integrate" && tn.Unit != "" {
			order[tn.Unit+"/done"] = i
		}
	}
	for i := 9; i <= 12; i++ {
		if order[UnitID(i)] < order[UnitID(i-8)+"/done"] {
			t.Fatalf("unit %s started before its upstream %s integrated", UnitID(i), UnitID(i-8))
		}
	}

	r.TCAdvance(31 * 60) // the quiet window of the release train
	r.Phase(y, "review")
	if n := r.Count("flow.finished", y); n != 1 {
		t.Fatalf("flow.finished on the flow = %d", n)
	}
	if n := r.Count("decision.requested", y); n != 1 {
		t.Fatalf("questions on the flow = %d, want 1 (confirm)", n)
	}
	r.CheckLedger()
}
