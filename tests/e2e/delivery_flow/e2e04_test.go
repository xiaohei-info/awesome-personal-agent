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

// turnResult reads the result a turn reported.
func (r *Rig) turnResult(turn string) flow.Result {
	r.T.Helper()
	var it struct {
		Item struct {
			Spec struct {
				Result flow.Result `json:"result"`
			} `json:"spec"`
		} `json:"item"`
	}
	r.WebJSON("GET", "/items/"+turn, "", 200, &it)
	return it.Item.Spec.Result
}

// stepResults are the results of a flow's turns at step, in order.
func (r *Rig) stepResults(flowID, step string) []flow.Result {
	r.T.Helper()
	var out []flow.Result
	for _, tv := range r.Flow(flowID).Turns {
		if tv.Step == step {
			out = append(out, r.turnResult(tv.ID))
		}
	}
	return out
}

// E2E-4 (blueprint §8.3) deterministic integration with apa-verify merge on real git: the integrator role is the
// plugin. u01 merges into the flow's integration branch; u02 changed the same file, so its merge stops on a conflict
// (conflict:<sig8>, nothing pushed) and goes back to fix, which rebases onto the integration branch; verify checks the
// new head and the merge goes through; u03's branch is already contained in the integration branch, so its merge
// passes without pushing; the flow's own merge step merges the integration branch into main.
func TestE2E04DeterministicIntegrate(t *testing.T) {
	r := NewRig(t, Options{})
	remote, bare := r.BareRepo("orders")
	r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"add_remote","remote":"`+remote+`"}`, 200)
	r.DeclareVerify(Profile{Harness: "apa-merge", Executor: "merge-git", Label: "Deterministic merge", Args: []string{"merge", "--strategy", "merge", "--flow-via", "git"}})
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["integrator"] = "merge-git"
	r.Automation(roles)
	units := Units(3, 0, nil)
	for i := range units {
		units[i].Repo = remote
	}
	r.Scenario = Scenario{Units: units}
	var y string
	content := map[string]string{"u01": "A\n", "u02": "B\n"}
	r.Play = func(tn Turn) *Reply {
		res := r.Scenario.Default(tn)
		integ, branch := flow.IntegrationBranch(tn.Parent), "apa/"+tn.Flow
		var err error
		var out string
		switch {
		case tn.Step == "plan":
			out, err = Commit(remote, flow.IntegrationBranch(tn.Flow), "main", nil, false)
		case tn.Step == "implement" && tn.Unit == "u03":
			err = Branch(remote, branch, integ)
		case tn.Step == "implement":
			out, err = Commit(remote, branch, integ, map[string]string{"shared.txt": content[tn.Unit]}, false)
		case tn.Step == "fix":
			out, err = Commit(remote, branch, integ, map[string]string{"shared.txt": "A\nB\n"}, true)
		case tn.Step == "verify":
			if tn.Unit == "u02" && tn.Attempt == 1 {
				r.Gate("u01-merged")
			}
			res.Verification = "ci:test=pass@" + Head(remote, branch)
		}
		if err != nil {
			r.fail("%s/%s: %v %s", tn.Unit, tn.Step, err, out)
		}
		return &Reply{Result: res}
	}
	y = r.Start("orders", "plan-units", nil)
	r.Until("u01 merged into the integration branch", func() bool {
		p := r.Plan(y)
		return len(p.Units) == 3 && r.planRow(p, "u01").State == "done"
	})
	r.Open("u01-merged")
	r.ToReview(y)

	u2 := r.Unit(y, "u02")
	got := r.stepResults(u2, "integrate")
	if len(got) != 2 || got[0].Conclusion != flow.ResAgain || len(got[0].Findings) != 1 || !strings.HasPrefix(got[0].Findings[0].ID, "conflict:") ||
		got[1].Conclusion != flow.ResAdvance {
		t.Fatalf("u02's merges: %+v", got)
	}
	if n := len(r.stepResults(u2, "fix")); n != 1 {
		t.Fatalf("u02 fixed %d times", n)
	}
	if got := r.stepResults(r.Unit(y, "u03"), "integrate"); len(got) != 1 || !strings.Contains(got[0].Verification+strings.Join(got[0].Evidence, " ")+got[0].Summary, "already merged") {
		t.Fatalf("u03's merge of a contained branch: %+v", got)
	}
	if body := Git(t, bare, "show", "main:shared.txt"); body != "A\nB" {
		t.Fatalf("main has shared.txt %q", body)
	}
	if _, err := os.Stat(filepath.Join(r.Home, "plugins", "apa-verify", "mirrors")); err != nil {
		t.Fatalf("the plugin kept its mirrors outside the APA home of the run: %v", err)
	}
	b, _ := json.Marshal(r.stepResults(y, "merge"))
	if !strings.Contains(string(b), "advance") {
		t.Fatalf("the flow's merge: %s", b)
	}
	r.CheckLedger()
}
