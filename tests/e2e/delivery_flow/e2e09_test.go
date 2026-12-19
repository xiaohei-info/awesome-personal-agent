//go:build e2e

package deliveryflow

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// opsPack is a data pack outside software delivery: an operator adjusts a service, a checker reconciles it.
var opsPack = map[string]string{
	"df-ops/pack.yaml": `name: df-ops
version: 1.0.0
description: E2E-9 reconciliation playbook, no code involved
playbooks:
  - id: reconcile
    roles:
      operator: {default_runner: task}
      checker: {default_runner: task, distinct_from: [operator]}
    budget: {max_turns: 10, max_again: 3, max_idle: 3}
    steps:
      - {id: adjust, role: operator, brief: ops-adjust, on: {advance: check}}
      - {id: check, role: checker, brief: ops-check, pass: [has_verification], on: {advance: done, again: adjust}}
`,
	"df-ops/prompts/ops-adjust.md": "---\nagent: task\n---\nAdjust the service so that its health check passes.\n",
	"df-ops/prompts/ops-check.md":  "---\nagent: task\n---\nReconcile: check the service's health.\n",
}

// E2E-9 (blueprint §8.3) a non-development playbook from a data pack with the deterministic probe as the checker: the
// first reconciliation finds the service unhealthy and sends the step back to the operator; after the adjustment the
// probe passes and the flow ends.
func TestE2E09ProbeReconcile(t *testing.T) {
	var healthy atomic.Bool
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			http.Error(w, "degraded", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	}))
	t.Cleanup(svc.Close)
	r := NewRig(t, Options{Packs: opsPack})
	r.DeclareVerify(Profile{Harness: "apa-verify-probe", Executor: "verify-probe", Label: "Health check", Args: []string{"probe", "--url", svc.URL + "/health"}})
	r.Play = func(tn Turn) *Reply {
		if tn.Step == "adjust" && tn.Attempt == 2 {
			healthy.Store(true)
		}
		return &Reply{Result: adv(tn)}
	}
	y := r.Start("restore the order service", "df-ops/reconcile", map[string]any{"role_executor": map[string]string{"operator": "df-impl", "checker": "verify-probe"}})
	r.Phase(y, "review")

	got := r.stepResults(y, "check")
	if len(got) != 2 || got[0].Conclusion != "again" || len(got[0].Findings) != 1 || got[1].Conclusion != "advance" ||
		!strings.Contains(got[1].Verification, "pass") {
		t.Fatalf("probe results: %+v", got)
	}
	if n := r.Attempts(y, "adjust"); n != 2 {
		t.Fatalf("adjusted %d times", n)
	}
	r.CheckLedger()
}
