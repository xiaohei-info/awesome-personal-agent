//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// scopeUnit is an add_unit op that changes the flow's scope.
func scopeUnit(id string, deps ...string) map[string]any {
	return map[string]any{"op": flow.OpAddUnit, "id": id, "title": id, "brief": "the " + id, "purpose": flow.PurposeScope,
		"deps": deps, "contract": Contract(id), "scope": []string{"dir-" + id}}
}

// amendBody is the body of POST /flows/{id}/amend.
func amendBody(base int, reason string, ops ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"base_rev": base, "ops": ops, "reason": reason})
	return string(b)
}

type amended struct {
	Routed, Question, Via string
	Rev                   int
}

// E2E-7 (blueprint §8.3) plan revisions on a running plan: the owner's revision applies at once; an Agent's scope
// revision becomes flow_plan_change, which only the owner answers, once applied (the unit starts) and once not applied
// (nothing changes, the decline is on record); a revision against an old plan revision is refused with
// plan_rev_changed, over HTTP and from the CLI.
func TestE2E07PlanRevisions(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(2)
	r.Play = func(tn Turn) *Reply {
		if tn.Unit == "u01" && tn.Step == "implement" {
			r.Gate("revised") // the plan stays at its expand step while it is revised
		}
		return nil
	}
	answer := map[string]string{}
	r.Owner = func(q Question) (string, bool) {
		if q.View.Ask.Code == "flow_plan_change" {
			c, ok := answer["next"]
			return c, ok
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", nil)
	r.Until("the plan materialized", func() bool { return r.planRev(y) == 1 })

	var out amended
	r.unmarshal(r.WebOK("POST", "/flows/"+y+"/amend", amendBody(1, "the owner adds the export", scopeUnit("u3", "u01")), 200), &out)
	if out.Rev != 2 || out.Via != flow.ViaOwner || r.unitItem(y, "u3") == "" {
		t.Fatalf("the owner's revision: %+v", out)
	}

	res := r.AgentDo("POST", "/flows/"+y+"/amend", amendBody(2, "the docs were missed", scopeUnit("u4", "u01")))
	r.unmarshal(res.Body, &out)
	if res.Code != 200 || out.Routed != "asked" || out.Question != y {
		t.Fatalf("an Agent's scope revision: HTTP %d %s", res.Code, res.Body)
	}
	v := r.Phase(y, "needs_input")
	if v.Ask == nil || v.Ask.Code != "flow_plan_change" || r.unitItem(y, "u4") != "" {
		t.Fatalf("not asked as flow_plan_change: %+v", v.Ask)
	}
	if res := r.AgentDo("POST", "/flows/"+y+"/amend", amendBody(2, "more", scopeUnit("u9", "u01"))); res.Code < 400 || !strings.Contains(res.Body, flow.ReasonPlanRevChanged) {
		t.Fatalf("a revision while one waits for the owner: HTTP %d %s", res.Code, res.Body)
	}
	answer["next"] = flow.ChoiceApply
	r.Until("the owner applied it", func() bool { return r.planRev(y) == 3 && r.unitItem(y, "u4") != "" })
	delete(answer, "next")

	if res := r.AgentDo("POST", "/flows/"+y+"/amend", amendBody(3, "hold the ui", map[string]any{"op": flow.OpHold, "unit": "u02", "held": true})); res.Code != 200 {
		t.Fatalf("an Agent's hold: HTTP %d %s", res.Code, res.Body)
	}
	r.Phase(y, "needs_input")
	answer["next"] = flow.ChoiceDecline
	r.Until("the owner declined it", func() bool { return r.Flow(y).Flow.State.Plan.Change == nil })
	delete(answer, "next")
	if p := r.Plan(y); p.Rev != 3 || r.planRow(p, "u02").Held {
		t.Fatalf("a declined revision changed the plan: rev %d", p.Rev)
	}
	if n := r.Count("flow.plan_amended", y); n != 2 {
		t.Fatalf("flow.plan_amended %d times, want 2", n)
	}

	stale := r.WebRaw("POST", "/v1/flows/"+y+"/amend", amendBody(1, "late", scopeUnit("u5", "u01")), true)
	if stale.Code < 400 || !strings.Contains(stale.Body, flow.ReasonPlanRevChanged) {
		t.Fatalf("a revision on revision 1: HTTP %d %s", stale.Code, stale.Body)
	}
	if res := r.Apa(r.Key, "", "flow", "amend", y, "--base-rev", "1", "--abandon", "u02"); res.Code != 6 {
		t.Fatalf("apa flow amend --base-rev 1: exit %d %s%s", res.Code, res.Stdout, res.Stderr)
	}
	ops := filepath.Join(r.Dir, "ops.json")
	b, _ := json.Marshal([]any{scopeUnit("u6", "u01")})
	if err := os.WriteFile(ops, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if res := r.Apa(r.Key, "", "flow", "amend", y, "--base-rev", "3", "--ops", ops, "--reason", "the cli adds u6"); res.Code != 0 {
		t.Fatalf("apa flow amend --ops: exit %d %s%s", res.Code, res.Stdout, res.Stderr)
	}
	answer["next"] = flow.ChoiceApply
	r.Until("the CLI revision applied", func() bool { return r.planRev(y) == 4 })
	r.Open("revised")
	r.ToReview(y)
	if p := r.Plan(y); p.Counts["done"] != 5 {
		t.Fatalf("units done %v", p.Counts)
	}
	r.CheckLedger()
}

func (r *Rig) planRow(p flow.PlanView, id string) flow.PlanRow {
	for _, u := range p.Units {
		if u.ID == id {
			return u
		}
	}
	r.T.Fatalf("no unit %s in the plan", id)
	return flow.PlanRow{}
}
