//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"strings"
	"testing"
)

// E2E-13 (blueprint §8.3) doc-plan: two final design sources are related to the flow item as basis; the intake turn
// lists both and turns them into the design document; the acceptance document, the split, the plan review and the
// owner's confirmation follow, the units are delivered and the flow reaches the owner's review.
func TestE2E13DocPlan(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = Scenario{Units: Units(3, 2, nil), Flows: 2}
	y := r.NewItem("orders v3 from the design")
	var sources []string
	for _, title := range []string{"api design", "storage design"} {
		var m struct {
			Material string `json:"material"`
		}
		b, _ := json.Marshal(map[string]string{"project": r.Project, "kind": "design_source", "title": title, "content": "# " + title + "\n\nfinal\n", "reason": "final"})
		r.WebJSON("POST", "/materials", string(b), 201, &m)
		if m.Material == "" {
			t.Fatalf("material.commit returned no material")
		}
		b, _ = json.Marshal(map[string]string{"to": m.Material, "type": "basis", "reason": "design source"})
		r.WebOK("POST", "/items/"+y+"/relations", string(b), 200)
		sources = append(sources, m.Material)
	}
	r.WebOK("POST", "/flows", `{"item":"`+y+`","playbook":"doc-plan"}`, 201)
	r.ToReview(y)

	var intake []string
	for _, tn := range r.Played() {
		if tn.Flow == y && tn.Step == "intake" {
			intake = append(intake, tn.Prompt)
		}
	}
	if len(intake) != 1 || !strings.Contains(intake[0], sources[0]) || !strings.Contains(intake[0], sources[1]) {
		t.Fatalf("the intake turn does not list both design sources %v (%d intake turns)", sources, len(intake))
	}
	var steps []string
	for _, tv := range r.Flow(y).Turns {
		steps = append(steps, tv.Step)
	}
	if got := strings.Join(steps, " "); !strings.HasPrefix(got, "intake acceptance decompose plan_review confirm confirm final_accept merge") {
		t.Fatalf("doc-plan turns: %s", got)
	}
	if p := r.Plan(y); p.Counts["done"] != 3 {
		t.Fatalf("units %v", p.Counts)
	}
	r.CheckLedger()
}
