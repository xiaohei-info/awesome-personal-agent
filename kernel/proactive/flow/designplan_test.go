package flow

import (
	"encoding/json"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The built-in design-plan playbook (flow 2.0.0) on the ledger: the design and acceptance artifacts pass their schemas
// and checks, the reviews answer the six dimensions and the per-flow obligations, the plan's claims hold the expand
// checks, a unit goes through unit-delivery, final acceptance reports every flow, and the integrator merges.
func TestDesignPlanPlaybook(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev", "acceptor": "ops", "implementer": "impl",
			"verifier": "rev", "reviewer": "rev", "integrator": "ops"}})
	y := e.projectItem(proj, "orders v3")
	e.startPlaybook(y, "design-plan")

	design := "---\nproblem: orders lose their id\nnon_goals: [billing]\nmodules: [orders]\ncontracts: [POST /orders]\n" +
		"registries: [{id: routes, path: api/routes.go}]\ncompat: [old orders keep their ids]\n---\n# Design\n"
	e.play(y, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: design}}})
	e.play(y, "design_review", Result{Conclusion: ResAdvance})
	acceptance := `{"flows":[{"id":"place","actions":[{"id":"submit","kind":"business","requirement_ids":["R1"]}]}],` +
		`"requirements":[{"id":"R1","class":"action","reason":"r"},{"id":"T1","class":"technical","reason":"r"}]}`
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Content: acceptance}}})

	// A plan that leaves the technical requirement unclaimed does not hold the expand checks.
	claims := []Claim{{Kind: "flow", ID: "place"}, {Kind: "action", ID: "submit"}, {Kind: "registry", ID: "routes"}}
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims}})})
	if st := e.spec(y).State; st.Step != "decompose" || st.Plan != nil {
		t.Fatalf("a plan missing a claim was taken: step %s plan %+v", st.Step, st.Plan)
	}
	claims = append(claims, Claim{Kind: "requirement", ID: "T1"})
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims}})})
	pr := e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	e.view(func(tx *store.Tx) error { // the six dimensions, then one obligation per acceptance flow
		v, err := e.f.TurnObligations(tx, pr.ID)
		if n := len(v.Obligations); err == nil && (n != 7 || v.Obligations[6].ID != "flow:place" || v.Verdict == nil || !v.Verdict.Met) {
			t.Fatalf("plan review obligations %+v verdict %+v", v.Obligations, v.Verdict)
		}
		return err
	})
	e.play(y, "confirm", Result{Conclusion: ResAdvance})

	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ci:test=pass@abc1234"})
	e.play(u1, "review", Result{Conclusion: ResAdvance})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})

	report, _ := json.Marshal(map[string]any{"flows": []map[string]string{{"id": "place", "status": "pass", "evidence": "placed an order"}}})
	e.play(y, "final_accept", Result{Conclusion: ResAdvance, Verification: "walked through",
		Artifacts: []Artifact{{Kind: "acceptance_report", Content: string(report)}}})
	e.play(y, "merge", Result{Conclusion: ResAdvance, Verification: "merged"})
	if w := e.spec(y).State.Wait; w == nil || w.Kind != WaitTrain {
		t.Fatalf("not on the train: %+v", w)
	}
	e.guaranteed(y)
	e.verify()
}
