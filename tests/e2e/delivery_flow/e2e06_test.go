//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// twoRepos adds two repositories to the project and returns a plan with u01 in the first and u02 in the second.
func twoRepos(r *Rig) (a, b string) {
	r.T.Helper()
	a, _ = r.BareRepo("api")
	b, _ = r.BareRepo("web")
	for _, remote := range []string{a, b} {
		r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"add_remote","remote":"`+remote+`"}`, 200)
	}
	us := Units(2, 0, nil)
	us[0].Repo, us[1].Repo = a, b
	r.Scenario = Scenario{Units: us}
	return a, b
}

// repoArgs records the --repo argument of every implement run by unit.
func repoArgs(r *Rig, far bool) map[string]string {
	var mu sync.Mutex
	seen := map[string]string{}
	r.Play = func(tn Turn) *Reply {
		res := r.Scenario.Default(tn)
		if tn.Step != "implement" {
			return &Reply{Result: res}
		}
		mu.Lock()
		for _, a := range strings.Fields(tn.Args) {
			if v, ok := strings.CutPrefix(a, "--repo="); ok {
				seen[tn.Unit] = v
			}
		}
		mu.Unlock()
		if far { // an executor on another machine hands its result back on stdout
			b, _ := json.Marshal(res)
			return &Reply{Stdout: string(b)}
		}
		return &Reply{Result: res}
	}
	return seen
}

// E2E-6 (blueprint §8.3) two repositories, on this machine: each unit's run gets its own repository.
func TestE2E06TwoReposLocal(t *testing.T) {
	r := NewRig(t, Options{Args: []string{"--repo={repo}"}})
	a, b := twoRepos(r)
	seen := repoArgs(r, false)
	y := r.Start("orders across two repos", "plan-units", nil)
	r.ToReview(y)
	if seen["u01"] != a || seen["u02"] != b {
		t.Fatalf("units ran on %v, want u01 on %s and u02 on %s", seen, a, b)
	}
	r.CheckLedger()
}

// E2E-6, across machines: the implementer is an executor on another host; its runs get the unit's repository in the
// cross-host arguments and hand the result back on stdout.
func TestE2E06TwoReposCrossHost(t *testing.T) {
	r := NewRig(t, Options{})
	a, b := twoRepos(r)
	r.Declare(map[string]any{"harness": "df-far", "headless": map[string]any{"command": []string{r.Dir + "/play.sh", "{prompt}"},
		"session": map[string]any{"extract": "$.session_id"}, "access": map[string]any{"read": []string{}},
		"remote_args": []string{"--repo={repo}", "--item={item_id}"}},
		"executors": []map[string]any{{"id": "df-far", "kind": "remote-agent", "host": "far-host"}}})
	r.SetTier("df-far", "decide")
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["implementer"] = "df-far"
	r.Automation(roles)
	seen := repoArgs(r, true)
	y := r.Start("orders across two repos", "plan-units", nil)
	r.ToReview(y)
	if seen["u01"] != a || seen["u02"] != b {
		t.Fatalf("units ran on %v, want u01 on %s and u02 on %s", seen, a, b)
	}
	for _, u := range []string{"u01", "u02"} {
		if got := r.stepResults(r.Unit(y, u), "implement"); len(got) != 1 || got[0].Conclusion != flow.ResAdvance {
			t.Fatalf("%s's cross-host implement: %+v", u, got)
		}
	}
	r.CheckLedger()
}
