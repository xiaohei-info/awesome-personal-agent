//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// DesignDoc is a valid design_doc (front matter) with the given registries.
func DesignDoc(registries ...string) string {
	var regs []string
	for _, r := range registries {
		regs = append(regs, fmt.Sprintf("{id: %s, path: api/%s.go}", r, r))
	}
	return "---\nproblem: orders lose their id\nnon_goals: [billing]\nmodules: [orders, api]\ncontracts: [POST /orders]\n" +
		"registries: [" + strings.Join(regs, ", ") + "]\ncompat: [old orders keep their ids]\n---\n# Design\n"
}

// AcceptanceDoc is a valid acceptance_doc with flows f1..fn, each with one business action a<i> for requirement R<i>.
func AcceptanceDoc(n int) string {
	type action struct {
		ID   string   `json:"id"`
		Kind string   `json:"kind"`
		Reqs []string `json:"requirement_ids"`
	}
	type fl struct {
		ID      string   `json:"id"`
		Actions []action `json:"actions"`
	}
	type req struct {
		ID     string `json:"id"`
		Class  string `json:"class"`
		Reason string `json:"reason"`
	}
	var doc struct {
		Flows []fl  `json:"flows"`
		Reqs  []req `json:"requirements"`
	}
	for i := 1; i <= n; i++ {
		doc.Flows = append(doc.Flows, fl{ID: fmt.Sprintf("f%d", i), Actions: []action{{ID: fmt.Sprintf("a%d", i), Kind: "business", Reqs: []string{fmt.Sprintf("R%d", i)}}}})
		doc.Reqs = append(doc.Reqs, req{ID: fmt.Sprintf("R%d", i), Class: "action", Reason: "the order flow"})
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

// AcceptanceReport passes flows f1..fn.
func AcceptanceReport(n int) string {
	var fs []map[string]string
	for i := 1; i <= n; i++ {
		fs = append(fs, map[string]string{"id": fmt.Sprintf("f%d", i), "status": "pass", "evidence": "walked through"})
	}
	b, _ := json.Marshal(map[string]any{"flows": fs})
	return string(b)
}

// Contract is a valid unit_contract.
func Contract(objective string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"objective": objective, "source_of_truth": []string{}, "non_goals": []string{}, "verification_notes": "go test ./..."})
	return b
}

// Units is a plan of n units u01..un; unit i ≤ flows claims flow f<i> and action a<i>; deps(i) lists the indexes
// (1-based) unit i depends on (nil: none). Each unit has its own scope dir<i>.
func Units(n, flows int, deps func(i int) []int) []flow.PlanUnit {
	var us []flow.PlanUnit
	for i := 1; i <= n; i++ {
		u := flow.PlanUnit{ID: UnitID(i), Title: fmt.Sprintf("unit %d", i), Scope: []string{fmt.Sprintf("dir%02d", i)}, Contract: Contract(fmt.Sprintf("deliver part %d", i))}
		if i <= flows {
			u.Claims = []flow.Claim{{Kind: "flow", ID: fmt.Sprintf("f%d", i)}, {Kind: "action", ID: fmt.Sprintf("a%d", i)}}
		}
		if deps != nil {
			for _, d := range deps(i) {
				u.Deps = append(u.Deps, UnitID(d))
			}
		}
		us = append(us, u)
	}
	return us
}

// UnitID is the plan id of the i-th unit.
func UnitID(i int) string { return fmt.Sprintf("u%02d", i) }

// Scenario is what Default plays: the plan the planner reports and how many acceptance flows it has.
type Scenario struct {
	Units []flow.PlanUnit
	Flows int
}

// answers passes every derived obligation of the turn.
func answers(t Turn) []flow.ObligationAnswer {
	var out []flow.ObligationAnswer
	for _, o := range t.Obligations {
		out = append(out, flow.ObligationAnswer{ID: o.ID, Status: flow.ObligationPass, Locator: "e2e:" + t.Step})
	}
	return out
}

func adv(t Turn) *flow.Result {
	return &flow.Result{Conclusion: flow.ResAdvance, Summary: t.Step + " done", Progress: flow.Progress{Progressed: true, Actions: []string{t.Step}},
		Obligations: answers(t)}
}

// Default is a passing result of every step of the delivery playbooks for scenario s.
func (s Scenario) Default(t Turn) *flow.Result {
	r := adv(t)
	flows := max(s.Flows, 1)
	switch t.Step {
	case "design", "intake":
		r.Artifacts = []flow.Artifact{{Kind: "design_doc", Content: DesignDoc()}}
	case "acceptance":
		r.Artifacts = []flow.Artifact{{Kind: "acceptance_doc", Content: AcceptanceDoc(flows)}}
	case "decompose", "plan":
		r.Plan = &flow.Plan{Units: s.Units}
	case "confirm":
		if t.Attempt%2 == 1 { // put the plan to the owner; the answered confirm runs again and advances
			r.Conclusion = flow.ResDecide
			r.Decision = &flow.Decision{Class: domain.ClassAcceptProposal, Question: "start on the plan?",
				Options: []domain.AskOption{{ID: "go", Label: "start"}, {ID: "redo", Label: "split again"}}}
		}
	case "implement", "fix":
		r.Change = &flow.Change{Files: 1, Additions: 3, Deletions: 1, Paths: []string{t.Unit + "/a.go"}}
		r.Verification = "go test ./... ok"
		r.Assumptions, r.Rollback = []string{"the base branch is green"}, "revert the merge commit"
	case "verify":
		r.Verification = "ci:test=pass@abc1234"
	case "integrate", "merge":
		r.Verification = "merged"
		r.Evidence = []string{"commit:abc1234"}
	case "final_accept":
		r.Artifacts = []flow.Artifact{{Kind: "acceptance_report", Content: AcceptanceReport(flows)}}
		r.Verification = "walked through every flow"
	case "accept":
		r.Verification = "walked through every flow"
	case "deploy", "publish":
		r.Evidence = []string{"commit:abc1234"}
	}
	if t.Playbook == "release" && t.Step == "verify" {
		r.Verification = "version = main HEAD; health ok"
	}
	return r
}
