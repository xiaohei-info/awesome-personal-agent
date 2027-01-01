//go:build e2e

package deliveryflow

import (
	"path/filepath"
	"strings"
	"testing"
)

// Role settings (main document §7.3, Decision 165) on the real binary through the CLI: a flow starts with a thinking
// level for its implementer and another one for light units; changed while the first unit is being implemented, the
// turn in flight keeps what it was launched with, and the turns started afterwards, in the units already running and in
// those started later, are launched with the new level.
func TestRoleSettingsChangeWhileTheFlowRuns(t *testing.T) {
	r := NewRig(t, Options{})
	r.Declare(map[string]any{"harness": "df-level",
		"headless": map[string]any{"command": []string{filepath.Join(r.Dir, "play.sh"), "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
			"access": map[string]any{"read": []string{}, "edit": []string{}, "full": []string{}}},
		"overrides": map[string]any{"depth": map[string]any{"label": map[string]string{"zh": "思考档", "en": "Thinking"}, "args": []string{"--depth", "{depth}"},
			"choices": []string{"low", "medium", "high"}, "role": "thinking"}},
		"executors": []map[string]any{{"id": "lv-impl", "kind": "external-cli"}, {"id": "lv-rev", "kind": "external-cli"}}})
	key := r.AgentKey("df-level")
	r.Keys["lv-impl"], r.Keys["lv-rev"] = key, key
	r.SetTier("df-level", "decide")

	units := Units(3, 0, func(i int) []int { return map[int][]int{3: {2}}[i] }) // u03 starts after u02
	units[0].Complexity = "light"
	r.Scenario = Scenario{Units: units}
	r.Play = func(tn Turn) *Reply {
		if tn.Step == "implement" && tn.Unit != "u03" {
			r.Gate("changed")
		}
		return nil
	}
	apa := func(want int, args ...string) string {
		t.Helper()
		res := r.Apa(r.Key, "", args...)
		if res.Code != want {
			t.Fatalf("apa %v: exit %d, want %d: %s%s", args, res.Code, want, res.Stdout, res.Stderr)
		}
		return res.Stdout + res.Stderr
	}
	y := r.NewItem("orders")
	apa(0, "flow", "start", y, "--playbook", "plan-units", "--role", "implementer=lv-impl", "--thinking", "implementer=medium", "--thinking", "implementer@light=low")
	args := func(unit, step string) string {
		for _, tn := range r.Played() {
			if tn.Unit == unit && tn.Step == step {
				return tn.Executor + " " + tn.Args
			}
		}
		return ""
	}
	r.Until("u01 and u02 being implemented", func() bool { return args("u01", "implement") != "" && args("u02", "implement") != "" })

	if out := apa(2, "flow", "roles", y, "--thinking", "implementer=max"); !strings.Contains(out, "lv-impl does not offer thinking max") {
		t.Fatalf("a level the executor does not offer: %s", out)
	}
	apa(0, "flow", "roles", y, "--thinking", "implementer=high", "--role", "reviewer=lv-rev", "--thinking", "reviewer=medium", "--thinking", "reviewer@light=low", "--reason", "first results")
	if out := apa(0, "flow", "show", y); !strings.Contains(out, `"roles"`) || !strings.Contains(out, "lv-rev") {
		t.Fatalf("flow show does not list the roles: %s", out)
	}
	r.Open("changed")
	r.ToReview(y)
	for _, c := range []struct{ unit, step, want string }{
		{"u01", "implement", "lv-impl --depth low"}, {"u02", "implement", "lv-impl --depth medium"}, {"u03", "implement", "lv-impl --depth high"},
		{"u01", "review", "lv-rev --depth low"}, {"u02", "review", "lv-rev --depth medium"}, {"u03", "review", "lv-rev --depth medium"},
	} {
		if got := args(c.unit, c.step); got != c.want {
			t.Errorf("%s of %s ran as %q, want %q", c.step, c.unit, got, c.want)
		}
	}
	r.CheckLedger()
}
