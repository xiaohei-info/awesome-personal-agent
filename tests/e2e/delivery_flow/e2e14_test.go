//go:build e2e

package deliveryflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// E2E-14 (blueprint §8.3) parallel units on one repository, each in its own worktree: the implementer's declaration
// runs the player through apa-verify worktree; four units of design-plan change four directories of the same
// repository at the same time, each in <APA_HOME>/worktrees/<repo>/<unit> on branch apa/<unit>, and push their branch;
// the project's checkout is left exactly as it was.
func TestE2E14WorktreeIsolation(t *testing.T) {
	r := NewRig(t, Options{})
	remote, _ := r.BareRepo("orders")
	checkout := t.TempDir()
	Git(t, checkout, "clone", "-q", remote, ".")
	before := Git(t, checkout, "rev-parse", "HEAD")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"add_remote","remote":"`+remote+`"}`, 200)
	r.WebOK("POST", "/projects/"+r.Project+"/repos", `{"op":"set_checkout","remote":"`+remote+`","host":"`+host+`","path":"`+checkout+`"}`, 200)
	bin := VerifyBin(t)
	r.Declare(map[string]any{"harness": "df-wt", "headless": map[string]any{
		"command": []string{bin, "worktree", "--item", "{item_id}", "--repo", "{repo}", "--checkout", "{checkout}", "--base", "{base_branch}", "--",
			filepath.Join(r.Dir, "play.sh"), "{prompt}"},
		"session": map[string]any{"extract": "$.session_id"},
		"access":  map[string]any{"read": []string{}, "edit": []string{}, "full": []string{}}},
		"executors": []map[string]any{{"id": "df-wt-impl", "kind": "external-cli"}}})
	r.Keys["df-wt-impl"] = r.AgentKey("df-wt")
	r.SetTier("df-wt", "decide")
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["implementer"] = "df-wt-impl"
	r.Automation(roles)
	units := Units(4, 1, nil)
	for i := range units {
		units[i].Repo = remote
	}
	r.Scenario = Scenario{Units: units, Flows: 1}
	var mu sync.Mutex
	cwds := map[string]string{}
	r.Play = func(tn Turn) *Reply {
		res := r.Scenario.Default(tn)
		if tn.Step != "implement" {
			return &Reply{Result: res}
		}
		branch, _ := GitTry(tn.Cwd, "rev-parse", "--abbrev-ref", "HEAD")
		mu.Lock()
		cwds[tn.Unit] = tn.Cwd + " " + branch
		mu.Unlock()
		dir := filepath.Join(tn.Cwd, "dir"+strings.TrimPrefix(tn.Unit, "u"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.fail("%v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte(tn.Unit+"\n"), 0o644); err != nil {
			r.fail("%v", err)
		}
		for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "change " + tn.Unit}, {"push", "-q", "origin", "HEAD:refs/heads/apa/" + tn.Flow}} {
			if out, err := GitTry(tn.Cwd, args...); err != nil {
				r.fail("%s git %v: %v %s", tn.Unit, args, err, out)
			}
		}
		return &Reply{Result: res, Delay: 500 * time.Millisecond}
	}
	y := r.Start("orders in four parts", "design-plan", nil)
	r.AtStation(y)

	if peak := r.Peak(y); peak < 2 {
		t.Fatalf("unit turns in parallel peaked at %d", peak)
	}
	seen := map[string]bool{}
	for i := 1; i <= 4; i++ {
		u := UnitID(i)
		item := r.Unit(y, u)
		got := cwds[u]
		want := fmt.Sprintf("%s apa/%s", item, item)
		if !strings.HasPrefix(got, filepath.Join(r.Home, "worktrees")) || !strings.HasSuffix(got, want) || seen[got] {
			t.Fatalf("unit %s ran in %q, want its own worktree .../%s", u, got, want)
		}
		seen[got] = true
		files := Git(t, checkout, "ls-remote", "origin", "refs/heads/apa/"+item)
		if files == "" {
			t.Fatalf("branch apa/%s not pushed", item)
		}
		Git(t, checkout, "fetch", "-q", "origin", "apa/"+item)
		changed := Git(t, checkout, "diff", "--name-only", before, "FETCH_HEAD")
		if changed != fmt.Sprintf("dir%02d/change.txt", i) {
			t.Fatalf("unit %s changed %q", u, changed)
		}
	}
	if st := Git(t, checkout, "status", "--porcelain"); st != "" || Git(t, checkout, "rev-parse", "HEAD") != before || Git(t, checkout, "rev-parse", "--abbrev-ref", "HEAD") != "main" {
		t.Fatalf("the checkout changed: status %q", st)
	}
	r.CheckLedger()
}
