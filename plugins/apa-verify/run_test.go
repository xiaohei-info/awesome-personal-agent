package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// scriptCase sets up a checkout whose work branch apa/itm_u has one commit beyond main, pushed.
func scriptCase(t *testing.T) (input, head string) {
	isolate(t)
	_, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	head = commit(t, clone, "work.txt", "unit work\n", "work")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	sh(t, clone, "checkout", "-q", "main")
	return writeInput(t, map[string]any{"item": "itm_u", "step": "verify", "checkout": clone}), head
}

func runHelper(t *testing.T, mode, input string, extra ...string) cli {
	t.Helper()
	t.Setenv("APA_VERIFY_HELPER", mode)
	exe, _ := os.Executable()
	return runCLI(append([]string{"run", "--input", input, "--script", exe}, extra...)...)
}

func TestRunPassesOnTheWorkBranchHead(t *testing.T) {
	input, head := scriptCase(t)
	runDir := t.TempDir()
	r := runHelper(t, "pass", input, "--run-dir", runDir).last(t)
	if r.Conclusion != "advance" || !strings.HasSuffix(r.Verification, "=pass@"+head) {
		t.Fatalf("pass: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(runDir, "apa-verify-run.log")); !strings.Contains(string(b), "ok all good") {
		t.Errorf("the full log goes to the run directory: %q", b)
	}
	if left, _ := os.ReadDir(tmpRoot()); len(left) != 0 {
		t.Errorf("the temporary worktree is removed: %v", left)
	}
}

func TestRunFailureSignatureIsStable(t *testing.T) {
	input, _ := scriptCase(t)
	r := runHelper(t, "fail", input).last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || !strings.HasPrefix(r.Findings[0].ID, "run:") ||
		!strings.Contains(r.Findings[0].Evidence, "--- FAIL: TestA") {
		t.Fatalf("fail: %+v", r)
	}
	// the helper prints other times, durations and numbers on every run
	if again := runHelper(t, "fail", input).last(t); again.Findings[0].ID != r.Findings[0].ID {
		t.Fatalf("same failure, different id: %s vs %s", again.Findings[0].ID, r.Findings[0].ID)
	}
}

func TestRunTimesOutAndKillsTheGroup(t *testing.T) {
	input, _ := scriptCase(t)
	c := runHelper(t, "sleep", input, "--timeout", "200ms")
	r := c.last(t)
	if r.Conclusion != "again" || !strings.Contains(r.Summary, "timed out") {
		t.Fatalf("timeout: %+v", r)
	}
}

func TestRunNeedsACheckoutAndTheBranch(t *testing.T) {
	isolate(t)
	if c := runHelper(t, "pass", writeInput(t, map[string]any{"item": "itm_u"})); c.code != exitUsage {
		t.Fatalf("no checkout: exit %d", c.code)
	}
	_, clone := newRepo(t)
	if c := runHelper(t, "pass", writeInput(t, map[string]any{"item": "itm_none", "checkout": clone})); c.code != exitUsage {
		t.Fatalf("no branch: exit %d", c.code)
	}
}

func TestRunTakesTheNewerOfLocalAndRemote(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	sh(t, "/", "clone", "-q", origin, other)
	sh(t, other, "checkout", "-q", "-b", "apa/itm_u")
	commit(t, other, "a.txt", "a\n", "a")
	sh(t, other, "push", "-q", "origin", "apa/itm_u")
	sh(t, clone, "fetch", "-q", "origin")
	sh(t, clone, "branch", "-q", "apa/itm_u", "origin/apa/itm_u")
	newer := commit(t, other, "b.txt", "b\n", "b") // pushed from another host after the local copy was made
	sh(t, other, "push", "-q", "origin", "apa/itm_u")
	head, _, err := workHead(clone, "apa/itm_u")
	if err != nil || head != newer {
		t.Fatalf("head = %s (%v), want the remote %s", head, err, newer)
	}
}

// Commit dates never decide: a diverged branch takes the remote even when the local commit claims to be later.
func TestRunTakesTheRemoteOfDivergedLocalAndRemote(t *testing.T) {
	for _, localLater := range []bool{true, false} {
		isolate(t)
		origin, clone := newRepo(t)
		other := filepath.Join(t.TempDir(), "other")
		sh(t, "/", "clone", "-q", origin, other)
		sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
		t.Setenv("GIT_COMMITTER_DATE", map[bool]string{true: "2099-01-01T00:00:00Z", false: "2000-01-01T00:00:00Z"}[localLater])
		commit(t, clone, "a.txt", "local\n", "local")
		t.Setenv("GIT_COMMITTER_DATE", "2026-12-01T10:00:00Z")
		sh(t, other, "checkout", "-q", "-b", "apa/itm_u")
		remote := commit(t, other, "a.txt", "rebased\n", "rebased") // a fix rebased and force-pushed from another host
		sh(t, other, "push", "-q", "-f", "origin", "apa/itm_u")
		if head, note, err := workHead(clone, "apa/itm_u"); err != nil || head != remote || !strings.Contains(note, "diverged") {
			t.Fatalf("local later %v: head = %s (%v, %q), want the remote %s", localLater, head, err, note, remote)
		}
	}
}

// Work only in the local checkout is never verified: CI and merge read the remote and would not see it.
func TestRunRefusesUnpushedWork(t *testing.T) {
	isolate(t)
	_, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	local := commit(t, clone, "work.txt", "unit work\n", "work")
	input := writeInput(t, map[string]any{"item": "itm_u", "step": "verify", "checkout": clone})
	r := runHelper(t, "pass", input).last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || r.Findings[0].ID != "unpushed:"+local[:8] {
		t.Fatalf("never pushed: %+v", r)
	}
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	ahead := commit(t, clone, "more.txt", "more\n", "more")
	if r := runHelper(t, "pass", input).last(t); r.Conclusion != "again" || r.Findings[0].ID != "unpushed:"+ahead[:8] {
		t.Fatalf("local ahead of the remote: %+v", r)
	}
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	if r := runHelper(t, "pass", input).last(t); r.Conclusion != "advance" || !strings.HasSuffix(r.Verification, "@"+ahead) {
		t.Fatalf("pushed: %+v", r)
	}

	// a repository without an origin remote has nothing to push to: its local branch is verified
	sh(t, clone, "remote", "remove", "origin")
	if r := runHelper(t, "pass", input).last(t); r.Conclusion != "advance" || !strings.HasSuffix(r.Verification, "@"+ahead) {
		t.Fatalf("local-only repository: %+v", r)
	}
}

func TestRunChecksTheUnitScope(t *testing.T) {
	isolate(t)
	_, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	if err := os.MkdirAll(filepath.Join(clone, "svc", "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit(t, clone, "svc/api/h.go", "package api\n", "in scope")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	// No integration branch yet: the flow's first unit is verified before any merge creates it (engineering norms M4:
	// the fixture does not do production's job), so the scope is checked against the default branch it will start from.
	in := map[string]any{"item": "itm_u", "step": "verify", "checkout": clone, "integration": "apa/itm_root-integration",
		"unit": map[string]any{"id": "u", "scope": []string{"svc/api", "docs/api.md"}}}
	if r := runHelper(t, "pass", writeInput(t, in)).last(t); r.Conclusion != "advance" {
		t.Fatalf("within scope: %+v", r)
	}
	commit(t, clone, "README", "touched\n", "out of scope")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	r := runHelper(t, "pass", writeInput(t, in)).last(t)
	if r.Conclusion != "again" || r.Findings[0].ID != "scope:"+signature("scope", []string{"README"}, "") || !strings.Contains(r.Findings[0].Evidence, "README") {
		t.Fatalf("outside scope: %+v", r)
	}
	delete(in, "unit") // no scope wired: no check
	if r := runHelper(t, "pass", writeInput(t, in)).last(t); r.Conclusion != "advance" {
		t.Fatalf("without scope: %+v", r)
	}
	// Once the integration branch exists, the scope is checked against it: work merged there is not the unit's.
	sh(t, clone, "push", "-q", "origin", "apa/itm_u:apa/itm_root-integration")
	in["unit"] = map[string]any{"id": "u", "scope": []string{"svc/api", "docs/api.md"}}
	if r := runHelper(t, "pass", writeInput(t, in)).last(t); r.Conclusion != "advance" {
		t.Fatalf("against the existing integration branch: %+v", r)
	}
	in["unit"], in["integration"] = map[string]any{"scope": []string{"svc"}}, "release/missing"
	if c := runHelper(t, "pass", writeInput(t, in)); c.code != exitUsage {
		t.Fatalf("scope against a missing base that is not an integration branch cannot be verified: exit %d", c.code)
	}
}

// Parallel units run against one checkout; preparing and removing their worktrees must not trip over each other.
func TestRunWorktreesOfParallelUnits(t *testing.T) {
	input, head := scriptCase(t)
	in, err := readInput(input)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_, got, _, done, err := workdir(in, true)
				if err != nil {
					errs <- err
					return
				}
				if got != head {
					errs <- fmt.Errorf("head %s, want %s", got, head)
				}
				done()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestProbeURL(t *testing.T) {
	isolate(t)
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok": true}`))
	}))
	defer srv.Close()
	in := writeInput(t, map[string]any{"step": "check"})
	if r := runCLI("probe", "--input", in, "--url", srv.URL).last(t); r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "status=200") {
		t.Fatalf("healthy: %+v", r)
	}
	status = http.StatusServiceUnavailable
	r := runCLI("probe", "--input", in, "--url", srv.URL).last(t)
	if r.Conclusion != "again" || !strings.HasPrefix(r.Findings[0].ID, "probe:") {
		t.Fatalf("unhealthy: %+v", r)
	}
	if r := runCLI("probe", "--input", in, "--url", srv.URL, "--expect-status", "503").last(t); r.Conclusion != "advance" {
		t.Fatalf("expected status: %+v", r)
	}
	srv.Close()
	if r := runCLI("probe", "--input", in, "--url", srv.URL).last(t); r.Conclusion != "again" {
		t.Fatalf("no response is unhealthy: %+v", r)
	}
}

func TestProbeScriptWithoutACheckout(t *testing.T) {
	isolate(t)
	t.Setenv("APA_VERIFY_HELPER", "pass")
	exe, _ := os.Executable()
	in := writeInput(t, map[string]any{"step": "reconcile"})
	if r := runCLI("probe", "--input", in, "--script", exe).last(t); r.Conclusion != "advance" {
		t.Fatalf("reconcile script: %+v", r)
	}
}
