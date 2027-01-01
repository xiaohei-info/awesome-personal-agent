//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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

// E2E-6 with base branches (main document §7.3, Decision 164), on real git with apa-verify merge as the integrator: one
// repository has its base branch in the project, the start names the other's. Each unit starts from its own repository's
// base branch, each integration branch is made from it, and the final merge goes into it; neither main moves.
func TestE2E06BaseBranchByRepository(t *testing.T) {
	bin := t.TempDir() // the kernel looks the branches up with the real reader, found on PATH
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "hosted-reader"), "./sources/hostedreader/cmd/hosted-reader")
	build.Dir = filepath.Join("..", "..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build hosted-reader: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := NewRig(t, Options{Args: []string{"--base={base_branch}"}})
	a, b := twoRepos(r)
	bases := map[string]string{a: "feature/a", b: "temp/b"}
	mains, heads := map[string]string{}, map[string]string{}
	for remote, base := range bases {
		mains[remote] = Head(remote, "main")
		h, err := Commit(remote, base, "main", map[string]string{"base.txt": base + "\n"}, false)
		if err != nil {
			t.Fatalf("%v %s", err, h)
		}
		heads[remote] = h
	}
	r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"update_remote","remote":"`+a+`","base":"feature/a"}`, 200)
	r.DeclareVerify(Profile{Harness: "apa-merge", Executor: "merge-git", Label: "Deterministic merge", Args: []string{"merge", "--strategy", "merge", "--flow-via", "git"}})
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["integrator"] = "merge-git"
	r.Automation(roles)
	repo := map[string]string{"u01": a, "u02": b}
	r.Play = func(tn Turn) *Reply {
		res := r.Scenario.Default(tn)
		if remote := repo[tn.Unit]; tn.Step == "verify" {
			res.Verification = "ci:test=pass@" + Head(remote, "apa/"+tn.Flow)
		} else if tn.Step == "implement" {
			if !strings.Contains(tn.Args, "--base="+bases[remote]) {
				r.fail("%s starts with %q, want base %s", tn.Unit, tn.Args, bases[remote])
			}
			if out, err := Commit(remote, "apa/"+tn.Flow, bases[remote], map[string]string{tn.Unit + ".txt": "x\n"}, false); err != nil {
				r.fail("%s: %v %s", tn.Unit, err, out)
			}
		}
		return &Reply{Result: res}
	}
	y := r.Start("orders on two base branches", "plan-units", map[string]any{"bases": map[string]string{b: "temp/b"}})
	r.Phase(y, "review") // not at the release train station: a release deploys the default branches

	for unit, remote := range repo {
		dir := strings.TrimPrefix(remote, "file://")
		for _, commit := range []string{heads[remote], Head(remote, "apa/"+r.Unit(y, unit))} {
			for _, branch := range []string{flow.IntegrationBranch(y), bases[remote]} {
				if out, err := GitTry(dir, "merge-base", "--is-ancestor", commit, branch); err != nil {
					t.Errorf("%s: %s is not in %s: %s", remote, commit, branch, out)
				}
			}
		}
		if got := Head(remote, "main"); got != mains[remote] {
			t.Errorf("%s: main moved to %s", remote, got)
		}
	}
	r.CheckLedger()
}
