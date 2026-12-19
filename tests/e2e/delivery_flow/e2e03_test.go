//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// ciStub is the code hosting API apa-verify ci reads (--api-url): the head of a unit's branch is its version, and the
// checks of each (unit, version) are scripted: "A" and "B" are two different test failures, "pending" stays running
// until released.
type ciStub struct {
	mu       sync.Mutex
	unitOf   map[string]string // branch item → unit
	version  map[string]int    // unit → head version (bumped by its fix turns)
	script   map[string][]string
	released bool
}

func (c *ciStub) sha(unit string) string {
	return fmt.Sprintf("%040x", 0xc1000+len(unit)*0x100+int(unit[len(unit)-1])*0x10+c.version[unit])
}

func (c *ciStub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := req.URL.Path
	unit := ""
	for item, u := range c.unitOf {
		if strings.Contains(p, item) {
			unit = u
		}
	}
	if unit == "" { // commits are named by sha
		for _, u := range c.unitOf {
			if strings.Contains(p, c.sha(u)) {
				unit = u
			}
		}
	}
	switch {
	case p == "/repos/acc/ci-repo":
		fmt.Fprint(w, `{"default_branch":"main"}`)
	case strings.HasPrefix(p, "/repos/acc/ci-repo/branches/"):
		sha := strings.Repeat("0", 40)
		if unit != "" {
			sha = c.sha(unit)
		}
		fmt.Fprintf(w, `{"commit":{"sha":%q,"commit":{"committer":{"date":%q}}}}`, sha, time.Now().UTC().Format(time.RFC3339))
	case strings.HasSuffix(p, "/check-runs"):
		state := "pass"
		if s := c.script[unit]; c.version[unit] < len(s) {
			state = s[c.version[unit]]
		}
		run := map[string]any{"name": "test", "status": "completed", "conclusion": "success"}
		switch state {
		case "A", "B":
			run["conclusion"], run["output"] = "failure", map[string]string{"title": "--- FAIL: TestOrders" + state}
		case "pending":
			if !c.released {
				run["status"], run["conclusion"] = "in_progress", nil
			}
		}
		b, _ := json.Marshal(map[string]any{"check_runs": []any{run}})
		w.Write(b)
	case strings.HasSuffix(p, "/status"):
		fmt.Fprint(w, `{"statuses":[]}`)
	case strings.HasSuffix(p, "/pulls"):
		fmt.Fprint(w, `[]`)
	default:
		http.NotFound(w, req)
	}
}

// E2E-3 (blueprint §8.3) CI as the verifier, with apa-verify ci against a stub of the hosting API: a CI failure goes to
// fix and passes (u01); the same failure coming back after its fix hands the unit back as not converging (u02: the
// owner keeps fixing, the check runs again, fails once more, goes to fix and passes); a new failure of the same check is ordinary rework (u03); a long pending run reports wait,
// the step runs again after the wait and passes (u04).
func TestE2E03CIVerify(t *testing.T) {
	r := NewRig(t, Options{})
	const repo = "https://example.invalid/acc/ci-repo.git"
	r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"add_remote","remote":"`+repo+`"}`, 200)
	ci := &ciStub{unitOf: map[string]string{}, version: map[string]int{},
		script: map[string][]string{"u01": {"A"}, "u02": {"A", "B", "A"}, "u03": {"A", "B"}, "u04": {"pending"}}}
	api := httptest.NewServer(ci)
	t.Cleanup(api.Close)
	r.DeclareVerify(Profile{Harness: "apa-verify-ci", Executor: "verify-ci", Label: "CI check", Args: []string{"ci", "--api-url", api.URL, "--block", "0s", "--poll", "10ms"}})
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["verifier"] = "verify-ci"
	r.Automation(roles)
	units := Units(4, 0, nil)
	for i := range units {
		units[i].Repo = repo
	}
	r.Scenario = Scenario{Units: units}
	r.Play = func(tn Turn) *Reply {
		ci.mu.Lock()
		defer ci.mu.Unlock()
		switch tn.Step {
		case "implement":
			ci.unitOf[tn.Flow] = tn.Unit
		case "fix":
			ci.version[tn.Unit]++
		}
		return nil
	}
	var asked []string
	r.Owner = func(q Question) (string, bool) {
		if q.View.Ask.Code == "flow_not_converging" {
			asked = append(asked, q.View.Flow.Unit+" "+q.View.Ask.Params["fingerprints"])
			return "continue", true
		}
		return DefaultOwner(q)
	}
	y := r.Start("orders", "plan-units", nil)
	r.Until("u04 waiting for its pending CI", func() bool {
		u := r.unitItem(y, "u04")
		w := r.flowOrNil(u).Flow.State.Wait
		return u != "" && w != nil && w.Kind == flow.WaitTime
	})
	ci.mu.Lock()
	ci.released = true
	ci.mu.Unlock()
	r.TCAdvance(10 * 60)
	r.AtStation(y) // the release's own verify step is not a CI check: the flow stops at the train here

	conclusions := func(unit string) (string, []string) {
		var cs, ids []string
		for _, res := range r.stepResults(r.Unit(y, unit), "verify") {
			cs = append(cs, string(res.Conclusion))
			for _, f := range res.Findings {
				ids = append(ids, f.ID)
			}
		}
		return strings.Join(cs, " "), ids
	}
	c1, f1 := conclusions("u01")
	c2, f2 := conclusions("u02")
	c3, f3 := conclusions("u03")
	c4, _ := conclusions("u04")
	switch {
	case c1 != "again advance" || len(f1) != 1 || !strings.HasPrefix(f1[0], "ci:"):
		t.Fatalf("u01 verify %s %v", c1, f1)
	case c2 != "again again again again advance" || len(f2) != 4 || f2[0] != f1[0] || f2[1] == f2[0] || f2[2] != f2[0] || f2[3] != f2[0]:
		t.Fatalf("u02 verify %s %v (the same failure keeps its id)", c2, f2)
	case c3 != "again again advance" || len(f3) != 2 || f3[0] == f3[1]:
		t.Fatalf("u03 verify %s %v (a new failure gets a new id)", c3, f3)
	case c4 != "wait advance":
		t.Fatalf("u04 verify %s", c4)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "u02 ") || !strings.Contains(asked[0], f2[0]) {
		t.Fatalf("not-converging questions %v", asked)
	}
	if n := len(r.stepResults(r.Unit(y, "u03"), "fix")); n != 2 {
		t.Fatalf("u03 reworked %d times, want 2", n)
	}
	r.CheckLedger()
}
