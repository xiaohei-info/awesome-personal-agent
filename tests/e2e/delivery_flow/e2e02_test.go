//go:build e2e

package deliveryflow

import (
	"testing"
	"time"
)

// bulkPack is a data pack whose plan expands into one-step units, eight at a time (the kernel cap): the built-in
// design-plan pins its expand step at four.
var bulkPack = map[string]string{
	"df-bulk/pack.yaml": `name: df-bulk
version: 1.0.0
description: E2E-2 bulk plan, eight units in parallel
playbooks:
  - id: bulk-plan
    roles:
      planner: {default_runner: task}
    budget: {max_turns: 20, max_again: 3, max_idle: 3, max_parallel: 8}
    steps:
      - {id: plan, role: planner, brief: bulk-plan, pass: [plan_ready]}
      - {id: units, expand: {unit: bulk-unit, max_parallel: 8}, on: {advance: done}}
  - id: bulk-unit
    roles:
      implementer: {default_runner: task}
    budget: {max_turns: 5, max_again: 1, max_idle: 2}
    steps:
      - {id: implement, role: implementer, brief: bulk-implement, on: {advance: done}}
`,
	"df-bulk/prompts/bulk-plan.md":      "---\nagent: task\n---\nSplit the work into units and report the plan.\n",
	"df-bulk/prompts/bulk-implement.md": "---\nagent: task\n---\nImplement the unit.\n",
}

// E2E-2 (blueprint §8.3): a plan of 200 units with max_parallel 8. Every unit runs once, never more than eight at a
// time, dependencies first, and the flow ends in the owner's review.
func TestE2E02TwoHundredUnits(t *testing.T) {
	r := NewRig(t, Options{Packs: bulkPack})
	deps := func(i int) []int { // every unit past the first 40 builds on one of them: 160 edges
		if i > 40 {
			return []int{(i-1)%40 + 1}
		}
		return nil
	}
	r.Scenario = Scenario{Units: Units(200, 0, deps)}
	r.Play = func(tn Turn) *Reply {
		if tn.Parent != "" {
			return &Reply{Result: adv(tn), Delay: 50 * time.Millisecond}
		}
		return nil
	}
	saved := WaitMax
	WaitMax = 5 * time.Minute
	t.Cleanup(func() { WaitMax = saved })
	y := r.Start("bulk", "df-bulk/bulk-plan", nil)
	r.Phase(y, "review") // the playbook is done: the result waits for the owner's review

	p := r.Plan(y)
	if p.Rev != 1 || p.Total != 200 || p.Counts["done"] != 200 {
		t.Fatalf("plan: rev %d total %d counts %v", p.Rev, p.Total, p.Counts)
	}
	if peak := r.Peak(y); peak < 6 || peak > 8 {
		t.Fatalf("unit turns in parallel peaked at %d, want 6..8", peak)
	}
	started := map[string]int{}
	for i, tn := range r.Played() {
		if tn.Unit != "" {
			if _, dup := started[tn.Unit]; dup {
				t.Fatalf("unit %s played twice", tn.Unit)
			}
			started[tn.Unit] = i
		}
	}
	if len(started) != 200 {
		t.Fatalf("%d units played, want 200", len(started))
	}
	for i := 41; i <= 200; i++ {
		if started[UnitID(i)] < started[UnitID((i-1)%40+1)] {
			t.Fatalf("unit %s started before its upstream", UnitID(i))
		}
	}
	r.CheckLedger()
}
