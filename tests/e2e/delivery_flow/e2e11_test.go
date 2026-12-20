//go:build e2e

package deliveryflow

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// E2E-11 (blueprint §8.3) authorization on the plan, with the real CLI and its exit codes: adding to a flow's budget
// and answering flow_plan_change are "Decide for me" (Decision 159), so an Agent whose card has it closed is refused
// (23, tier_closed), as it is for revising a plan with "organize items" closed; a plan unit is moved only by the
// engine, so item transition on it is refused (6, engine_owned); the owner's answer still applies.
func TestE2E11Authorization(t *testing.T) {
	r := NewRig(t, Options{})
	r.Scenario = fanOut(2)
	r.Play = func(tn Turn) *Reply {
		if tn.Unit == "u01" && tn.Step == "implement" {
			r.Gate("checked")
		}
		return nil
	}
	hold := true
	r.Owner = func(q Question) (string, bool) {
		if q.View.Ask.Code == "flow_plan_change" {
			return flow.ChoiceApply, !hold
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", nil)
	r.Until("u01 running", func() bool { return r.Attempts(r.unitItem(y, "u01"), "implement") == 1 })
	exit := func(want int, reason, token string, args ...string) {
		t.Helper()
		res := r.Apa(token, "", args...)
		if res.Code != want || !strings.Contains(res.Stdout+res.Stderr, reason) {
			t.Fatalf("apa %s: exit %d (want %d, %s)\n%s%s", strings.Join(args, " "), res.Code, want, reason, res.Stdout, res.Stderr)
		}
	}

	r.Declare(map[string]any{"harness": "df-closed", "headless": map[string]any{"command": []string{"/bin/true", "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
		"access": map[string]any{"read": []string{}}}, "executors": []map[string]any{{"id": "df-closed", "kind": "external-cli"}}})
	closed := r.AgentKey("df-closed")
	r.WebOK("PUT", "/settings/agents/df-closed/card", `{"groups":{"view":{}},"tool":"read"}`, 200)
	exit(23, "tier_closed", closed, "flow", "amend", y, "--base-rev", "1", "--hold", "u02")
	exit(23, "tier_closed", closed, "flow", "budget", y, "--add-fixes", "1")

	exit(6, "engine_owned", r.DEL, "item", "transition", r.Unit(y, "u02"), "--to", "dropped", "--reason", "skip it")

	res := r.AgentDo("POST", "/flows/"+y+"/amend", amendBody(1, "the docs were missed", scopeUnit("u3", "u01")))
	if res.Code != 200 {
		t.Fatalf("an Agent's scope revision: HTTP %d %s", res.Code, res.Body)
	}
	r.Phase(y, "needs_input")
	exit(23, "tier_closed", closed, "decide", y, "--option", flow.ChoiceApply)
	if r.planRev(y) != 1 {
		t.Fatal("an Agent's answer applied the revision")
	}
	hold = false
	r.Until("the owner applied it", func() bool { return r.planRev(y) == 2 })
	r.Open("checked")
	r.ToReview(y)
	r.CheckLedger()
}
