package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
)

type echoOut struct {
	Cwd   string   `json:"cwd"`
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
}

func testExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func evalPath(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p
	}
	return real
}

func runWT(stdin io.Reader, args ...string) cli {
	var out, errb bytes.Buffer
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	code := runIO(append([]string{"worktree"}, args...), stdin, &out, &errb)
	return cli{code, out.String(), errb.String()}
}

func TestWorktreePassthroughEmptyItem(t *testing.T) {
	isolate(t)
	exe := testExe(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("APA_VERIFY_HELPER", "wt-echo")
	t.Setenv("APA_VERIFY_STDERR", "child-stderr-line")
	t.Setenv("APA_VERIFY_EXIT", "42")

	c := runWT(strings.NewReader("hello-stdin"),
		"--item", "", "--repo", "https://example.invalid/o/r.git", "--checkout", "/nonexistent", "--base", "main",
		"--", exe, "-a", "--flag=val")
	if c.code != 42 {
		t.Fatalf("exit %d, want 42 (stderr=%q)", c.code, c.err)
	}
	if strings.TrimSpace(c.err) != "child-stderr-line" {
		t.Fatalf("stderr %q, want child stderr verbatim without wrapper prefix", c.err)
	}
	var got echoOut
	if err := json.Unmarshal([]byte(strings.TrimSpace(c.out)), &got); err != nil {
		t.Fatalf("stdout %q: %v", c.out, err)
	}
	if evalPath(t, got.Cwd) != evalPath(t, cwd) {
		t.Errorf("cwd %q, want %q", got.Cwd, cwd)
	}
	if got.Stdin != "hello-stdin" || !slices.Equal(got.Args, []string{"-a", "--flag=val"}) {
		t.Errorf("got %+v", got)
	}

	// Flow turn under cwd_mode: run_dir has item set while repo and checkout are both empty.
	t.Setenv("APA_VERIFY_EXIT", "0")
	t.Setenv("APA_VERIFY_STDERR", "")
	c = runWT(strings.NewReader("run-dir"), "--item", "itm_rundir", "--repo", "", "--checkout", "", "--", exe, "ok")
	if c.code != 0 {
		t.Fatalf("run_dir passthrough exit %d: %s", c.code, c.err)
	}
}

func TestWorktreeCreateReuseAndBaseBranch(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")

	// Create an integration branch on origin that is ahead of main.
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_root-integration")
	integHead := commit(t, clone, "integ.txt", "from-integration\n", "integration commit")
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	sh(t, clone, "checkout", "-q", "main")
	mainHead := sh(t, clone, "rev-parse", "HEAD")

	// 1. Create from explicit --base (origin/apa/itm_root-integration).
	c := runWT(nil, "--item", "itm_u1", "--repo", origin, "--checkout", clone,
		"--base", "apa/itm_root-integration", "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("create exit %d: %s", c.code, c.err)
	}
	wtDir := strings.TrimSpace(c.out)
	if !strings.HasPrefix(evalPath(t, wtDir), evalPath(t, wtRoot)+string(filepath.Separator)) || filepath.Base(wtDir) != "itm_u1" {
		t.Fatalf("unexpected worktree dir %q under %q", wtDir, wtRoot)
	}
	if b := sh(t, wtDir, "rev-parse", "--abbrev-ref", "HEAD"); b != "apa/itm_u1" {
		t.Fatalf("branch %q, want apa/itm_u1", b)
	}
	if h := sh(t, wtDir, "rev-parse", "HEAD"); h != integHead {
		t.Fatalf("head %s, want integration head %s", h, integHead)
	}

	// Write a commit and an uncommitted file inside the worktree; reusing must keep both and leave clone untouched.
	u1Commit := commit(t, wtDir, "u1.txt", "committed\n", "unit 1 work")
	if err := os.WriteFile(filepath.Join(wtDir, "wip.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Reuse existing worktree.
	c = runWT(nil, "--item", "itm_u1", "--repo", origin, "--checkout", clone,
		"--base", "apa/itm_root-integration", "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("reuse exit %d: %s", c.code, c.err)
	}
	if evalPath(t, strings.TrimSpace(c.out)) != evalPath(t, wtDir) {
		t.Fatalf("reused cwd %q != %q", strings.TrimSpace(c.out), wtDir)
	}
	if h := sh(t, wtDir, "rev-parse", "HEAD"); h != u1Commit {
		t.Fatalf("reused head %s != %s", h, u1Commit)
	}
	if b, err := os.ReadFile(filepath.Join(wtDir, "wip.txt")); err != nil || string(b) != "uncommitted\n" {
		t.Fatalf("uncommitted work lost: %q %v", b, err)
	}
	if h := sh(t, clone, "rev-parse", "HEAD"); h != mainHead {
		t.Fatalf("checkout modified: head %s != %s", h, mainHead)
	}

	// 3. Empty --base starts from default branch (origin/main).
	c = runWT(nil, "--item", "itm_u2", "--repo", origin, "--checkout", clone,
		"--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("default base exit %d: %s", c.code, c.err)
	}
	if h := sh(t, strings.TrimSpace(c.out), "rev-parse", "HEAD"); h != mainHead {
		t.Fatalf("default base head %s != main %s", h, mainHead)
	}

	// A base branch that does not exist is an error, not the default branch; an integration branch may not exist yet.
	c = runWT(nil, "--item", "itm_u3", "--repo", origin, "--checkout", clone, "--base", "feature/gone", "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != exitUsage || !strings.Contains(c.err, "feature/gone") {
		t.Fatalf("missing base: exit %d: %s", c.code, c.err)
	}
	c = runWT(nil, "--item", "itm_u3", "--repo", origin, "--checkout", clone, "--base", "apa/itm_new-integration", "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 || sh(t, strings.TrimSpace(c.out), "rev-parse", "HEAD") != mainHead {
		t.Fatalf("integration branch not created yet: exit %d: %s", c.code, c.err)
	}

	// 4. Local-only repository (no origin remote) works without fetch error.
	localRepo := filepath.Join(t.TempDir(), "local")
	if err := os.MkdirAll(localRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, localRepo, "init", "-q", "-b", "main")
	localHead := commit(t, localRepo, "README", "local\n", "init")
	c = runWT(nil, "--item", "itm_local", "--checkout", localRepo, "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("local-only repo exit %d: %s", c.code, c.err)
	}
	if h := sh(t, strings.TrimSpace(c.out), "rev-parse", "HEAD"); h != localHead {
		t.Fatalf("local-only head %s != %s", h, localHead)
	}

	// 5. Pushed branch on origin is continued when the local worktree and branch were removed.
	sh(t, wtDir, "push", "-q", "origin", "apa/itm_u1")
	sh(t, clone, "worktree", "remove", "--force", wtDir)
	sh(t, clone, "branch", "-D", "apa/itm_u1")
	c = runWT(nil, "--item", "itm_u1", "--repo", origin, "--checkout", clone,
		"--base", "main", "--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("continue pushed branch exit %d: %s", c.code, c.err)
	}
	if h := sh(t, wtDir, "rev-parse", "HEAD"); h != u1Commit {
		t.Fatalf("recreated head %s != pushed commit %s", h, u1Commit)
	}

	// 6. Unpushed local branch surviving worktree removal is reattached without losing commits.
	unpushed := commit(t, wtDir, "u1-local.txt", "only-local\n", "unpushed")
	sh(t, clone, "worktree", "remove", "--force", wtDir)
	c = runWT(nil, "--item", "itm_u1", "--repo", origin, "--checkout", clone,
		"--worktrees-dir", wtRoot, "--", "pwd")
	if c.code != 0 {
		t.Fatalf("reattach local branch exit %d: %s", c.code, c.err)
	}
	if h := sh(t, wtDir, "rev-parse", "HEAD"); h != unpushed {
		t.Fatalf("reattached head %s != unpushed %s", h, unpushed)
	}
}

func TestWorktreePathTraversalAndValidation(t *testing.T) {
	isolate(t)
	exe := testExe(t)
	_, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")
	t.Setenv("APA_VERIFY_HELPER", "wt-echo")

	badItems := []string{"..", ".", "../escape", "a/b", `a\b`, "a..b", "a\x00b", "-evil", ".hidden", "foo.lock", "foo."}
	for _, bad := range badItems {
		c := runWT(nil, "--item", bad, "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe)
		if c.code != exitUsage {
			t.Errorf("item %q: exit %d, want %d (out=%q err=%q)", bad, c.code, exitUsage, c.out, c.err)
		}
	}

	for _, badBase := range []string{"-flag", "../main", "a/../b", "a//b", "a/.hidden", "a/b.lock", "a b", "a\x00b"} {
		c := runWT(nil, "--item", "itm_ok", "--checkout", clone, "--base", badBase, "--worktrees-dir", wtRoot, "--", exe)
		if c.code != exitUsage {
			t.Errorf("base %q: exit %d, want %d", badBase, c.code, exitUsage)
		}
	}

	// NUL byte in repo, missing command, repo without checkout.
	for name, args := range map[string][]string{
		"nul in repo":           {"--item", "itm_ok", "--repo", "a\x00b", "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe},
		"missing command":       {"--item", "itm_ok", "--checkout", clone, "--worktrees-dir", wtRoot},
		"repo without checkout": {"--item", "itm_ok", "--repo", "https://example.invalid/o/r.git", "--worktrees-dir", wtRoot, "--", exe},
	} {
		if c := runWT(nil, args...); c.code != exitUsage {
			t.Errorf("%s: exit %d, want %d", name, c.code, exitUsage)
		}
	}

	// A repo string containing traversal sequences is normalized safely inside wtRoot.
	c := runWT(nil, "--item", "itm_norm", "--repo", "../../../etc/passwd", "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe)
	if c.code != 0 {
		t.Fatalf("normalized repo exit %d: %s", c.code, c.err)
	}
	var got echoOut
	if err := json.Unmarshal([]byte(strings.TrimSpace(c.out)), &got); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(evalPath(t, wtRoot), evalPath(t, got.Cwd))
	if err != nil || strings.HasPrefix(rel, "..") || len(strings.Split(rel, string(filepath.Separator))) != 2 {
		t.Fatalf("normalized path %q escaped %q (rel=%q)", got.Cwd, wtRoot, rel)
	}
}

func TestWorktreeConcurrentRepoAndItemLocks(t *testing.T) {
	isolate(t)
	exe := testExe(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")

	// 1. Six distinct items created concurrently on one repository serialize safely on the repo lock.
	t.Setenv("APA_VERIFY_HELPER", "wt-echo")
	const n = 6
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			item := fmt.Sprintf("itm_par_%d", i)
			c := runWT(nil, "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe, item)
			if c.code != 0 {
				errs <- fmt.Errorf("%s exit %d: %s", item, c.code, c.err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// 2. Per-worktree mutex: a second run for the SAME item blocks until the first releases the worktree lock,
	//    while a run for a DIFFERENT item proceeds immediately (proving the repo lock is not held during execution).
	t.Setenv("APA_VERIFY_HELPER", "wt-hold")
	type holder struct {
		inW   *io.PipeWriter
		ready chan string
		done  chan int
	}
	startHold := func(item string) holder {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		h := holder{inW: inW, ready: make(chan string, 1), done: make(chan int, 1)}
		go func() {
			sc := bufio.NewScanner(outR)
			if sc.Scan() {
				h.ready <- sc.Text()
			}
			for sc.Scan() {
			}
		}()
		go func() {
			var errb bytes.Buffer
			code := runIO([]string{"worktree", "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe},
				inR, outW, &errb)
			outW.Close()
			if code != 0 {
				t.Errorf("hold %s exit %d: %s", item, code, errb.String())
			}
			h.done <- code
		}()
		return h
	}

	first := startHold("itm_same")
	select {
	case line := <-first.ready:
		if !strings.HasPrefix(line, "READY ") {
			t.Fatalf("first unexpected line %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first holder timed out")
	}

	// Start a second run on the SAME item (must block) AND a run on a DIFFERENT item (must start immediately).
	second := startHold("itm_same")
	other := startHold("itm_other")

	select {
	case line := <-other.ready:
		if !strings.HasPrefix(line, "READY ") {
			t.Fatalf("other unexpected line %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("different item was blocked while first item ran")
	}
	other.inW.Close()
	<-other.done

	// After the other item ran to completion, the second run on itm_same must STILL be waiting on the worktree lock.
	select {
	case line := <-second.ready:
		t.Fatalf("second run on same item entered worktree while first still held lock: %q", line)
	default:
	}

	// Release first -> second now acquires the worktree lock and starts.
	first.inW.Close()
	<-first.done
	select {
	case line := <-second.ready:
		if !strings.HasPrefix(line, "READY ") {
			t.Fatalf("second unexpected line %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second run on same item never woke after first exited")
	}
	second.inW.Close()
	<-second.done
}

func TestWorktreeSignalForwarding(t *testing.T) {
	isolate(t)
	exe := testExe(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")

	cmd := exec.Command(exe, "worktree", "--item", "itm_sig", "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", exe)
	cmd.Env = append(os.Environ(), "APA_VERIFY_HELPER=wt-wrap", "APA_VERIFY_CHILD_HELPER=wt-sig")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	sc := bufio.NewScanner(stdout)
	if !sc.Scan() || sc.Text() != "READY" {
		t.Fatalf("expected READY, got %q (stderr=%q)", sc.Text(), stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var rest []string
	for sc.Scan() {
		rest = append(rest, sc.Text())
	}
	err = cmd.Wait()
	var ee *exec.ExitError
	if err == nil || !strings.Contains(strings.Join(rest, "\n"), "CAUGHT terminated") {
		t.Fatalf("wait err=%v, stdout=%v, stderr=%q", err, rest, stderr.String())
	}
	if !asExitError(err, &ee) || ee.ExitCode() != 99 {
		t.Fatalf("exit code %v, want 99", err)
	}
}

func asExitError(err error, target **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

func TestWorktreeGCIdle24Hours(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")

	baseNow := time.Now().UTC().Truncate(time.Second)
	curNow := baseNow
	now = func() time.Time { return curNow }
	defer func() { now = time.Now }()

	makeWT := func(item string) string {
		c := runWT(nil, "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "pwd")
		if c.code != 0 {
			t.Fatalf("create %s exit %d: %s", item, c.code, c.err)
		}
		return strings.TrimSpace(c.out)
	}

	pushedDir := makeWT("itm_pushed")
	commit(t, pushedDir, "p.txt", "pushed\n", "pushed commit")
	sh(t, pushedDir, "push", "-q", "origin", "apa/itm_pushed")

	unpushedDir := makeWT("itm_unpushed")
	commit(t, unpushedDir, "u.txt", "unpushed\n", "unpushed commit")

	lockedDir := makeWT("itm_locked")

	// Set the three old worktrees' mtime to 25h ago (simulating 25h idle); create a fresh one 1h ago.
	old := baseNow.Add(-25 * time.Hour)
	for _, d := range []string{pushedDir, unpushedDir, lockedDir} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	curNow = baseNow.Add(-1 * time.Hour)
	freshDir := makeWT("itm_fresh")
	curNow = baseNow

	// Hold itm_locked's worktree lock directly to simulate an active run on it.
	repoDir := filepath.Dir(lockedDir)
	unlockLocked, err := lockWorktree(repoDir, "itm_locked")
	if err != nil {
		t.Fatal(err)
	}
	defer unlockLocked()

	// Trigger startup GC via a new item.
	_ = makeWT("itm_trigger")

	if _, err := os.Stat(pushedDir); !os.IsNotExist(err) {
		t.Errorf("idle pushed worktree should be removed, stat err=%v", err)
	}
	if hasCommitRef(clone, "refs/heads/apa/itm_pushed") {
		t.Errorf("pushed local branch apa/itm_pushed should be deleted")
	}

	if _, err := os.Stat(unpushedDir); err != nil {
		t.Errorf("idle worktree with unpushed commits must be kept: %v", err)
	}
	if !hasCommitRef(clone, "refs/heads/apa/itm_unpushed") {
		t.Errorf("unpushed local branch apa/itm_unpushed must be preserved")
	}

	if _, err := os.Stat(lockedDir); err != nil {
		t.Errorf("locked worktree must not be evicted: %v", err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Errorf("fresh worktree (<24h) must not be evicted: %v", err)
	}
}

func TestWorktreeGCMaxCountLRU(t *testing.T) {
	if worktreeMaxCount < 128 {
		t.Fatalf("worktreeMaxCount %d: a flow runs up to 128 units at once", worktreeMaxCount)
	}
	defer func(n int) { worktreeMaxCount = n }(worktreeMaxCount)
	worktreeMaxCount = 32 // the same LRU rule at a size the test can build quickly
	isolate(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")

	baseNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	curNow := baseNow
	now = func() time.Time { return curNow }
	defer func() { now = time.Now }()

	var repoDir string
	// Create 32 worktrees spaced 1 minute apart (all well within 24h).
	for i := 1; i <= 32; i++ {
		curNow = baseNow.Add(time.Duration(i) * time.Minute)
		item := fmt.Sprintf("itm_%02d", i)
		c := runWT(nil, "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "pwd")
		if c.code != 0 {
			t.Fatalf("create %s exit %d: %s", item, c.code, c.err)
		}
		if repoDir == "" {
			repoDir = filepath.Dir(strings.TrimSpace(c.out))
		}
	}

	// Lock the oldest worktree (itm_01) so LRU must skip it and evict itm_02, itm_03, itm_04 instead.
	unlockOldest, err := lockWorktree(repoDir, "itm_01")
	if err != nil {
		t.Fatal(err)
	}
	defer unlockOldest()

	for i := 33; i <= 35; i++ {
		curNow = baseNow.Add(time.Duration(i) * time.Minute)
		item := fmt.Sprintf("itm_%02d", i)
		c := runWT(nil, "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "pwd")
		if c.code != 0 {
			t.Fatalf("create %s exit %d: %s", item, c.code, c.err)
		}
	}

	entries, err := os.ReadDir(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			kept = append(kept, e.Name())
		}
	}
	if len(kept) != worktreeMaxCount {
		t.Fatalf("kept %d worktrees, want %d (%v)", len(kept), worktreeMaxCount, kept)
	}
	if !slices.Contains(kept, "itm_01") {
		t.Errorf("oldest locked worktree itm_01 was evicted")
	}
	for _, evicted := range []string{"itm_02", "itm_03", "itm_04"} {
		if slices.Contains(kept, evicted) {
			t.Errorf("expected LRU worktree %s to be evicted", evicted)
		}
		if hasCommitRef(clone, "refs/heads/apa/"+evicted) {
			t.Errorf("expected merged/untouched branch apa/%s to be deleted", evicted)
		}
	}
	for i := 5; i <= 35; i++ {
		want := fmt.Sprintf("itm_%02d", i)
		if !slices.Contains(kept, want) {
			t.Errorf("expected %s to remain", want)
		}
	}
}

// GC never removes uncommitted changes or untracked files, however idle or over the cap the worktree is.
func TestWorktreeGCSkipsWorktreesHoldingWork(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")
	makeWT := func(item string) string {
		c := runWT(nil, "--item", item, "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "pwd")
		if c.code != 0 {
			t.Fatalf("create %s exit %d: %s", item, c.code, c.err)
		}
		return strings.TrimSpace(c.out)
	}
	dirty, untracked, clean := makeWT("itm_dirty"), makeWT("itm_untracked"), makeWT("itm_clean")
	if err := os.WriteFile(filepath.Join(dirty, "README"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untracked, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, d := range []string{dirty, untracked, clean} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	makeWT("itm_trigger")
	for _, d := range []string{dirty, untracked} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s holds work and must be kept: %v", filepath.Base(d), err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dirty, "README")); string(b) != "edited\n" {
		t.Errorf("uncommitted change lost: %q", b)
	}
	if _, err := os.Stat(clean); !os.IsNotExist(err) {
		t.Errorf("idle clean worktree should be removed: %v", err)
	}
}

// A reused worktree is fast-forwarded to work pushed from another host, unless that could lose local work.
func TestWorktreeReuseSyncsWithRemote(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "wt")
	wt := func() string {
		c := runWT(nil, "--item", "itm_s", "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "git", "rev-parse", "HEAD")
		if c.code != 0 {
			t.Fatalf("exit %d: %s", c.code, c.err)
		}
		return strings.TrimSpace(c.out)
	}
	wt()
	other := filepath.Join(t.TempDir(), "other")
	sh(t, "/", "clone", "-q", origin, other)
	sh(t, other, "checkout", "-q", "-b", "apa/itm_s")
	pushed := commit(t, other, "s.txt", "from another host\n", "remote work")
	sh(t, other, "push", "-q", "origin", "apa/itm_s")
	if h := wt(); h != pushed {
		t.Fatalf("reused head %s, want the pushed %s", h, pushed)
	}

	wtDir := strings.TrimSpace(runWT(nil, "--item", "itm_s", "--repo", origin, "--checkout", clone, "--worktrees-dir", wtRoot, "--", "pwd").out)
	if err := os.WriteFile(filepath.Join(wtDir, "s.txt"), []byte("local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit(t, other, "t.txt", "more\n", "more remote work")
	sh(t, other, "push", "-q", "origin", "apa/itm_s")
	if h := wt(); h != pushed {
		t.Fatalf("a dirty worktree must not move: head %s, want %s", h, pushed)
	}
	if b, _ := os.ReadFile(filepath.Join(wtDir, "s.txt")); string(b) != "local edit\n" {
		t.Fatalf("local edit lost: %q", b)
	}
}

func TestWorktreeEmptyRepository(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	origin, clone := filepath.Join(root, "origin.git"), filepath.Join(root, "clone")
	sh(t, root, "init", "-q", "--bare", "-b", "main", origin)
	sh(t, root, "clone", "-q", origin, clone)
	c := runWT(nil, "--item", "itm_e", "--repo", origin, "--checkout", clone, "--worktrees-dir", filepath.Join(root, "wt"), "--", "pwd")
	if c.code != exitUsage || !strings.Contains(c.err, "is empty") {
		t.Fatalf("empty repository: exit %d %q", c.code, c.err)
	}
}

// A harness declaration wrapped with `apa-verify worktree ... --` must pass the kernel's declaration parser
// and expand all placeholders cleanly for both flow turns and non-flow runs.
func TestWorktreeDeclarationPrefixAcceptedByKernel(t *testing.T) {
	raw := []byte(`{
	  "harness": "wrapped-llm",
	  "name": {"zh": "Wrapped", "en": "Wrapped"},
	  "headless": {
	    "command": [
	      "/opt/bin/apa-verify", "worktree",
	      "--item", "{item_id}",
	      "--repo", "{repo}",
	      "--checkout", "{checkout}",
	      "--base", "{base_branch}",
	      "--",
	      "agent-cli", "run", "-q", "{prompt}"
	    ],
	    "session": {"extract": "$.session_id"},
	    "resume": ["--resume", "{session_id}"],
	    "access": {"read": ["--mode", "read"], "edit": ["--mode", "edit"]}
	  }
	}`)
	d, err := executors.ParseDeclaration(raw)
	if err != nil {
		t.Fatalf("kernel refused wrapped declaration: %v", err)
	}
	target := executors.Target{
		Record: executors.Record{Harness: d.Harness, Declaration: d},
		Entry:  executors.Entry{Executor: executors.Executor{ID: d.Harness, Kind: "harness"}},
		Access: "edit",
	}
	pol := policy.Default()

	flowBuilt, err := target.Build(pol, executors.Spec{
		Prompt: "do work", RunID: "run_1", RunDir: "/tmp/run_1",
		Item: "itm_u1", Repo: "https://git.example/o/r.git", Checkout: "/work/r", Base: "apa/itm_root-integration",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantFlow := []string{
		"/opt/bin/apa-verify", "worktree",
		"--item", "itm_u1", "--repo", "https://git.example/o/r.git",
		"--checkout", "/work/r", "--base", "apa/itm_root-integration",
		"--", "agent-cli", "run", "-q", "do work", "--mode", "edit",
	}
	if !slices.Equal(flowBuilt.Command, wantFlow) {
		t.Fatalf("flow command = %q, want %q", flowBuilt.Command, wantFlow)
	}

	nonFlowBuilt, err := target.Build(pol, executors.Spec{Prompt: "bg task", RunID: "run_2", RunDir: "/tmp/run_2"})
	if err != nil {
		t.Fatal(err)
	}
	wantNonFlow := []string{
		"/opt/bin/apa-verify", "worktree",
		"--item", "", "--repo", "", "--checkout", "", "--base", "",
		"--", "agent-cli", "run", "-q", "bg task", "--mode", "edit",
	}
	if !slices.Equal(nonFlowBuilt.Command, wantNonFlow) {
		t.Fatalf("non-flow command = %q, want %q", nonFlowBuilt.Command, wantNonFlow)
	}
}
