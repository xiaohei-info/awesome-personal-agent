package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scriptCase sets up a checkout whose work branch apa/itm_u has one commit beyond main, not pushed.
func scriptCase(t *testing.T) (input, head string) {
	isolate(t)
	_, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	head = commit(t, clone, "work.txt", "unit work\n", "work")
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
