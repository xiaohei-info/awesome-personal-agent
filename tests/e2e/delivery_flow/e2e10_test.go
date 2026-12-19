//go:build e2e

package deliveryflow

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// releaseBin builds the apa binary of a release tag with tests/fixtures/ledger/fetch-v01.sh (cached in the temporary
// directory); the test is skipped when the tag is not in this clone.
func releaseBin(t *testing.T, tag string) string {
	t.Helper()
	_, f, _, _ := runtime.Caller(0)
	out := filepath.Join(os.TempDir(), "apa-fixture-v01")
	cmd := exec.Command("bash", filepath.Join(filepath.Dir(f), "..", "..", "fixtures", "ledger", "fetch-v01.sh"), out, tag)
	b, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 3 {
		t.Skipf("%s is not in this clone (git fetch --tags)", tag)
	}
	if err != nil {
		t.Fatalf("fetch-v01.sh %s: %v", tag, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if bin, ok := strings.CutPrefix(line, "export APA_V01_BIN="); ok {
			return bin
		}
	}
	t.Fatalf("fetch-v01.sh %s printed no binary:\n%s", tag, b)
	return ""
}

// E2E-10 (blueprint §8.3) upgrade from v0.3.13: a plan-units flow planned by v0.3.13 (the units a list in the flow's
// state) with its first unit at work is upgraded in place to this build; flow.migrate_plan moves the plan into the plan
// ledger once (plan.rev 1, the units flow_unit items, the old keys gone), the interrupted unit turn runs again and the
// flow is delivered to the owner's review.
func TestE2E10UpgradeFrom0313(t *testing.T) {
	r := NewRig(t, Options{Bin: releaseBin(t, "v0.3.13")})
	r.Tolerant = true // the unit turn the upgrade interrupts reports into nothing
	r.Scenario = Scenario{Units: Units(2, 0, func(i int) []int {
		if i == 2 {
			return []int{1}
		}
		return nil
	})}
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Step == "plan": // the list form of v0.3.13
			return &Reply{Raw: `{"conclusion":"advance","summary":"split in two","progress":{"progressed":true},` +
				`"units":[{"id":"u01","title":"api","brief":"the api"},{"id":"u02","title":"ui","brief":"the ui","deps":["u01"]}]}`}
		case tn.Step == "implement" && tn.Attempt == 1:
			r.Gate("upgraded")
		}
		return nil
	}
	r.Owner = func(q Question) (string, bool) {
		switch q.View.Ask.Code {
		case "flow_run_failed", "flow_no_report", "flow_step_failed":
			return "retry", true
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", nil)
	r.Until("v0.3.13 started the first unit", func() bool {
		for _, tn := range r.Played() {
			if tn.Step == "implement" {
				return true
			}
		}
		return false
	})
	if old := r.SQL(`SELECT json_extract(data, '$.spec.flow.state.units[0].id') FROM items WHERE id = '` + y + `'`); old != "u01" {
		t.Fatalf("v0.3.13 did not keep the plan as a list: %q", old)
	}

	r.Upgrade()
	r.Open("upgraded")
	r.Until("the plan migrated", func() bool { return r.planRev(y) == 1 })
	if n := r.Count("flow.migrated", y); n != 1 {
		t.Fatalf("flow.migrated %d times", n)
	}
	if left := r.SQL(`SELECT COUNT(*) FROM items WHERE id = '` + y + `' AND (json_extract(data, '$.spec.flow.state.planned') IS NOT NULL OR json_extract(data, '$.spec.flow.state.units') IS NOT NULL)`); left != "0" {
		t.Fatal("the old plan keys are still in the flow's state")
	}
	p := r.Plan(y)
	if p.Rev != 1 || p.Total != 2 {
		t.Fatalf("plan after the migration: rev %d total %d", p.Rev, p.Total)
	}
	for _, u := range p.Units {
		if kind := r.SQL(`SELECT kind FROM items WHERE id = '` + u.Item + `'`); kind != "flow_unit" {
			t.Fatalf("unit %s is a %s item", u.ID, kind)
		}
	}
	r.ToReview(y)
	if p := r.Plan(y); p.Counts["done"] != 2 {
		t.Fatalf("units after the upgrade %v", p.Counts)
	}
	if v := r.Flow(y); v.Flow.State.Plan == nil || v.Flow.State.Plan.Rev != 1 || r.Count("flow.migrated", y) != 1 {
		t.Fatalf("plan state at the end %+v", v.Flow.State.Plan)
	}
	_ = flow.WaitTrain
	r.CheckLedger()
}
