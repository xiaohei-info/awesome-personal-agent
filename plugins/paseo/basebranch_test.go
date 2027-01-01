package paseo_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The working directory of a flow turn on real git (§7.3): it starts from the base branch APA names, from the flow's base
// branch while the integration branch of the turn does not exist, and a base branch the remote lacks fails the launch
// before paseo is asked to start anything: it never starts from the default branch instead.
func TestLaunchStartsFromTheFlowsBaseBranch(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	wrapper, err := filepath.Abs("paseo-apa")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home, stubs, logs, origin := filepath.Join(root, "home"), filepath.Join(root, "bin"), filepath.Join(root, "log"), filepath.Join(root, "origin")
	for _, d := range []string{home, stubs, logs, origin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stubs, "paseo"), []byte(stubPaseo), 0o700); err != nil {
		t.Fatal(err)
	}
	// The clone URL the project registers, answered by a repository on this machine.
	const url = "https://git.example/o/app.git"
	gitconfig := filepath.Join(root, "gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[url \""+origin+"\"]\n\tinsteadOf = "+url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + stubs + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home, "STUB_LOG=" + logs,
		"GIT_CONFIG_GLOBAL=" + gitconfig, "GIT_CONFIG_NOSYSTEM=1"}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(origin, "init", "-q", "-b", "main")
	git(origin, "commit", "-q", "--allow-empty", "-m", "on main")
	git(origin, "branch", "feature/x")
	git(origin, "checkout", "-q", "feature/x")
	git(origin, "commit", "-q", "--allow-empty", "-m", "on the base branch")
	git(origin, "checkout", "-q", "main")
	base := git(origin, "rev-parse", "feature/x")

	const integration = "apa/itm_root-integration"
	for _, c := range []struct{ item, base, turn, want string }{
		{"itm_flow", "feature/x", `{"integration":"` + integration + `","flow_base":"feature/x"}`, base},
		{"itm_first", integration, `{"integration":"` + integration + `","flow_base":"feature/x"}`, base},
		{"itm_plain", integration, `{"integration":"` + integration + `","flow_base":""}`, git(origin, "rev-parse", "main")},
		{"itm_gone", "feature/gone", `{"integration":"` + integration + `","flow_base":"feature/gone"}`, ""},
		{"itm_firstgone", integration, `{"integration":"` + integration + `","flow_base":"feature/gone"}`, ""},
	} {
		runDir := filepath.Join(root, "runs", c.item)
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "turn-input.json"), []byte(c.turn), 0o600); err != nil {
			t.Fatal(err)
		}
		calls, _ := filepath.Glob(filepath.Join(logs, "paseo-*"))
		cmd := exec.Command(py, "-I", wrapper, "launch", runDir, "run_"+c.item, "run", "--json", "--apa-item="+c.item, "--apa-repo="+url, "--apa-base="+c.base, "prompt")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		wt := filepath.Join(home, ".apa", "workspaces", "worktrees", "o", "app", c.item)
		if c.want == "" {
			after, _ := filepath.Glob(filepath.Join(logs, "paseo-*"))
			if _, statErr := os.Stat(wt); err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "feature/gone does not exist") || statErr == nil || len(after) != len(calls) {
				t.Errorf("%s: want a failed launch without a worktree: %v\n%s", c.item, err, out)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.item, err, out)
		}
		if got := git(wt, "rev-parse", "HEAD"); got != c.want {
			t.Errorf("%s starts from %s, want %s", c.item, got, c.want)
		}
	}
}
