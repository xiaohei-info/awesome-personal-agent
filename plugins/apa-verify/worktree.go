package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// The worktree subcommand wraps an executor command in a per-flow-item git worktree (blueprint §2.4, §4.5, §4.6):
//
//	apa-verify worktree --item {item_id} --repo {repo} --checkout {checkout} --base {base_branch} -- <program> <args...>
//
// When --item is empty (non-flow runs) or both --checkout and --repo are empty (cwd_mode: run_dir), it runs the
// program in the current working directory unchanged. Otherwise it prepares or reuses
// <worktrees-dir>/<repo-key>/<item> on branch apa/<item>, holds a per-worktree flock while the program runs, forwards
// stdio and signals, and returns the child's exact exit code. On every non-empty start it reclaims unlocked worktrees
// of the same repository that have been idle for over 24 hours or exceed the worktree cap (oldest first), never one
// holding uncommitted changes, untracked files or commits no other branch has.

const worktreeMaxIdle = 24 * time.Hour

// worktreeMaxCount is the worktrees kept per repository: room for a flow of many units running at once; tests lower it.
var worktreeMaxCount = 128

var (
	reWorktreeItem       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	reWorktreeSlugUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

func runWorktree(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("worktree", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var item, repo, checkout, base, worktreesDir string
	fs.StringVar(&item, "item", "", "flow item id ({item_id}); empty runs the command in the current directory")
	fs.StringVar(&repo, "repo", "", "repository remote ({repo})")
	fs.StringVar(&checkout, "checkout", "", "local repository checkout ({checkout})")
	fs.StringVar(&base, "base", "", "base branch for a new worktree ({base_branch}), which must exist unless it is a flow's integration branch; empty uses the default branch")
	fs.StringVar(&worktreesDir, "worktrees-dir", "", "worktrees root directory (default <APA_HOME>/worktrees)")

	failErr := func(err error) int {
		var ee *exitError
		if errors.As(err, &ee) {
			fmt.Fprintln(stderr, "apa-verify:", ee.msg)
			return ee.code
		}
		fmt.Fprintln(stderr, "apa-verify:", err)
		return exitUsage
	}

	if err := fs.Parse(args); err != nil {
		return failErr(usageErr("%v", err))
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return failErr(usageErr("worktree requires a command after --"))
	}
	for name, val := range map[string]string{
		"item": item, "repo": repo, "checkout": checkout, "base": base, "worktrees-dir": worktreesDir,
	} {
		if strings.ContainsRune(val, 0) {
			return failErr(usageErr("--%s must not contain NUL bytes", name))
		}
	}

	// Non-flow runs have an empty {item_id}: pass through in the current directory.
	if item == "" {
		return execChild("", cmdArgs, stdin, stdout, stderr)
	}
	if !validItemID(item) {
		return failErr(usageErr("invalid --item %q: must be a safe single path segment", item))
	}
	if base != "" && !validBranchRef(base) {
		return failErr(usageErr("invalid --base %q", base))
	}

	// Flow turns under cwd_mode: run_dir (or projects without a repository) expand both to empty: pass through.
	if checkout == "" {
		if repo == "" {
			return execChild("", cmdArgs, stdin, stdout, stderr)
		}
		return failErr(usageErr("--checkout is required when --repo is set"))
	}

	checkoutAbs, err := filepath.Abs(checkout)
	if err != nil {
		return failErr(usageErr("--checkout %q: %v", checkout, err))
	}
	commonDir, err := git(checkoutAbs, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return failErr(usageErr("--checkout %q is not a git repository: %v", checkout, err))
	}

	if worktreesDir == "" {
		worktreesDir = filepath.Join(apaHome(), "worktrees")
	}
	worktreesRoot, err := filepath.Abs(worktreesDir)
	if err != nil {
		return failErr(usageErr("--worktrees-dir %q: %v", worktreesDir, err))
	}

	repoKey := worktreeRepoKey(repo, commonDir)
	repoDir := filepath.Join(worktreesRoot, repoKey)
	wtDir := filepath.Join(repoDir, item)
	if filepath.Dir(repoDir) != worktreesRoot || filepath.Dir(wtDir) != repoDir || filepath.Base(wtDir) != item {
		return failErr(usageErr("worktree path %q escapes %q", wtDir, worktreesRoot))
	}
	if err := os.MkdirAll(filepath.Join(repoDir, ".locks"), 0o700); err != nil {
		return failErr(err)
	}

	// Lock order: per-worktree lock first, then per-repo lock for prepare+GC.
	// Holding wtLock before repoLock prevents a waiting run on item X from blocking item Y's repo lock,
	// and GC only uses non-blocking tryLock on other items so deadlocks cannot occur.
	wtUnlock, err := lockWorktree(repoDir, item)
	if err != nil {
		return failErr(err)
	}
	defer wtUnlock()

	repoUnlock, err := lockCheckout(checkoutAbs)
	if err != nil {
		return failErr(err)
	}
	prepErr := ensureWorktree(checkoutAbs, commonDir, wtDir, item, base)
	if prepErr == nil {
		touchWorktree(wtDir)
		gcWorktrees(checkoutAbs, repoDir, item)
	}
	repoUnlock()
	if prepErr != nil {
		return failErr(prepErr)
	}

	code := execChild(wtDir, cmdArgs, stdin, stdout, stderr)
	touchWorktree(wtDir)
	return code
}

func validItemID(s string) bool {
	if !reWorktreeItem.MatchString(s) {
		return false
	}
	return !strings.Contains(s, "..") && !strings.HasSuffix(s, ".lock") && !strings.HasSuffix(s, ".")
}

func validBranchRef(s string) bool {
	if s == "" || len(s) > 256 || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") {
		return false
	}
	if strings.Contains(s, "..") || strings.Contains(s, "//") || strings.Contains(s, "@{") {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// worktreeRepoKey normalizes repo (or commonDir when repo is empty) into a single safe directory name
// "<slug>-<12hex>" that cannot traverse paths or collide across distinct repositories.
func worktreeRepoKey(repo, commonDir string) string {
	src := strings.TrimRight(repo, "/")
	if src == "" {
		src = commonDir
	}
	base := src
	if i := strings.LastIndexAny(base, "/:"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, ".git")
	slug := strings.Trim(reWorktreeSlugUnsafe.ReplaceAllString(base, "_"), "_-")
	if slug == "" {
		slug = "repo"
	}
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "_-")
		if slug == "" {
			slug = "repo"
		}
	}
	sum := sha256.Sum256([]byte(src))
	return slug + "-" + hex.EncodeToString(sum[:])[:12]
}

func worktreeLockPath(repoDir, item string) string {
	return filepath.Join(repoDir, ".locks", item+".lock")
}

// lockWorktree takes an exclusive flock on item's lock file, retrying if GC unlinked the file while waiting.
func lockWorktree(repoDir, item string) (unlock func(), err error) {
	path := worktreeLockPath(repoDir, item)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, err
		}
		fInfo, err1 := f.Stat()
		pInfo, err2 := os.Stat(path)
		if err1 == nil && err2 == nil && os.SameFile(fInfo, pInfo) {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}

// tryLockWorktree attempts a non-blocking exclusive flock on item's lock file.
func tryLockWorktree(repoDir, item string) (unlock func(), locked bool, err error) {
	path := worktreeLockPath(repoDir, item)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, err
	}
	fInfo, err1 := f.Stat()
	pInfo, err2 := os.Stat(path)
	if err1 != nil || err2 != nil || !os.SameFile(fInfo, pInfo) {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, false, nil
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true, nil
}

// ensureWorktree reuses wtDir when it is already a valid worktree of commonDir, or creates it on branch apa/<item>.
// Caller must hold both the worktree lock and the repository checkout lock.
func ensureWorktree(checkout, commonDir, wtDir, item, base string) error {
	branch := "apa/" + item
	if _, err := os.Stat(wtDir); err == nil {
		if wtCommon, err := git(wtDir, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
			if wtCommon != commonDir {
				return usageErr("existing worktree %q belongs to another repository (%s)", wtDir, wtCommon)
			}
			// Tolerate fetch failures (e.g. local-only repositories without an origin remote).
			_, _ = git(checkout, "fetch", "--quiet", "origin")
			syncWorktree(wtDir, branch)
			return nil
		}
		// Broken leftover directory from an interrupted creation: clear and recreate.
		_ = os.RemoveAll(wtDir)
	}

	_, _ = git(checkout, "worktree", "prune")
	_, _ = git(checkout, "fetch", "--quiet", "origin")

	if hasCommitRef(checkout, "refs/heads/"+branch) {
		_, err := git(checkout, "worktree", "add", "--quiet", wtDir, branch)
		return err
	}

	start, track, err := worktreeStartPoint(checkout, branch, base)
	if err != nil {
		return err
	}
	addArgs := []string{"worktree", "add", "--quiet"}
	if !track {
		addArgs = append(addArgs, "--no-track")
	}
	addArgs = append(addArgs, "-b", branch, wtDir, start)
	_, err = git(checkout, addArgs...)
	return err
}

// syncWorktree fast-forwards a reused worktree to the fetched origin/<branch> when the remote moved ahead (work pushed
// from another host), so it does not run on a stale head. Anything that could lose work — another branch checked out,
// uncommitted or untracked files, local commits the remote lacks — leaves the worktree as it is.
func syncWorktree(wtDir, branch string) {
	remote := "refs/remotes/origin/" + branch
	if cur, _ := git(wtDir, "symbolic-ref", "-q", "HEAD"); cur != "refs/heads/"+branch || !hasCommitRef(wtDir, remote) {
		return
	}
	if dirty, err := git(wtDir, "status", "--porcelain"); err != nil || dirty != "" {
		return
	}
	if _, err := git(wtDir, "merge-base", "--is-ancestor", "HEAD", remote); err == nil {
		_, _ = git(wtDir, "merge", "--quiet", "--ff-only", remote)
	}
}

// worktreeHoldsWork reports whether removing the worktree at wtPath could lose work: uncommitted changes, untracked
// files, or a head no other local or origin branch contains. An unreadable worktree counts as holding work.
func worktreeHoldsWork(checkout, wtPath, branch string) bool {
	if dirty, err := git(wtPath, "status", "--porcelain"); err != nil || dirty != "" {
		return true
	}
	head, err := git(wtPath, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	return err != nil || !branchPushedOrMerged(checkout, branch, head)
}

func hasCommitRef(dir, ref string) bool {
	sha, err := git(dir, "rev-parse", "--verify", "-q", ref+"^{commit}")
	return err == nil && sha != ""
}

// worktreeStartPoint picks the start commit for a new apa/<item> branch:
// remote apa/<item> (continuing pushed work) → origin/<base> / local <base> → origin/HEAD → main/master → HEAD. A base
// that does not exist is an error, never another branch instead, unless it is an integration branch: the kernel names
// that one before the first unit merged creates it, and only when the flow's base is the default branch.
func worktreeStartPoint(checkout, branch, base string) (ref string, track bool, err error) {
	if r := "refs/remotes/origin/" + branch; hasCommitRef(checkout, r) {
		return r, true, nil
	}
	if base != "" {
		for _, r := range []string{"refs/remotes/origin/" + base, "refs/heads/" + base} {
			if hasCommitRef(checkout, r) {
				return r, false, nil
			}
		}
		if !isIntegrationBranch(base) {
			return "", false, usageErr("base branch %s not found in %s", base, checkout)
		}
	}
	if r, err := git(checkout, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil && hasCommitRef(checkout, r) {
		return r, false, nil
	}
	for _, r := range []string{
		"refs/remotes/origin/main", "refs/remotes/origin/master",
		"refs/heads/main", "refs/heads/master", "HEAD",
	} {
		if hasCommitRef(checkout, r) {
			return r, false, nil
		}
	}
	if c, _ := git(checkout, "rev-list", "-n", "1", "--all"); c == "" {
		return "", false, usageErr("repository %s is empty (no commits, so no default branch to start from): push an initial commit to its default branch first", checkout)
	}
	return "", false, usageErr("cannot resolve a start commit in %s: no %s, origin/HEAD, main or master, and HEAD is unborn", checkout, cmp.Or(base, "base branch"))
}

func touchWorktree(wtDir string) {
	t := now()
	_ = os.Chtimes(wtDir, t, t)
}

// gcWorktrees reclaims unlocked worktrees in repoDir: first those idle over 24 hours, then the least-recently-used
// ones until at most worktreeMaxCount remain (skipping currentItem, any locked worktree and any holding work).
// Caller must hold the repository checkout lock.
func gcWorktrees(checkout, repoDir, currentItem string) {
	entries, err := os.ReadDir(repoDir)
	if err != nil {
		return
	}
	type candidate struct {
		name    string
		path    string
		modTime time.Time
	}
	var all []candidate
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		all = append(all, candidate{name: e.Name(), path: filepath.Join(repoDir, e.Name()), modTime: info.ModTime()})
	}

	cutoff := now().Add(-worktreeMaxIdle)
	kept := make([]candidate, 0, len(all))
	removedAny := false

	evict := func(c candidate) bool {
		if c.name == currentItem {
			return false
		}
		unlock, locked, err := tryLockWorktree(repoDir, c.name)
		if err != nil || !locked {
			return false
		}
		if worktreeHoldsWork(checkout, c.path, "apa/"+c.name) {
			unlock()
			return false
		}
		removeWorktree(checkout, c.path, "apa/"+c.name)
		_ = os.Remove(worktreeLockPath(repoDir, c.name))
		unlock()
		removedAny = true
		return true
	}

	for _, c := range all {
		if c.name != currentItem && c.modTime.Before(cutoff) && evict(c) {
			continue
		}
		kept = append(kept, c)
	}

	if len(kept) > worktreeMaxCount {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].name < kept[j].name
		})
		excess := len(kept) - worktreeMaxCount
		for _, c := range kept {
			if excess <= 0 {
				break
			}
			if evict(c) {
				excess--
			}
		}
	}

	if removedAny {
		_, _ = git(checkout, "worktree", "prune")
	}
}

func removeWorktree(checkout, wtPath, branch string) {
	_, _ = git(checkout, "worktree", "remove", "--force", wtPath)
	_ = os.RemoveAll(wtPath)
	_, _ = git(checkout, "worktree", "prune")
	if branch == "" {
		return
	}
	localSHA, err := git(checkout, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
	if err != nil || localSHA == "" {
		return
	}
	if branchPushedOrMerged(checkout, branch, localSHA) {
		_, _ = git(checkout, "branch", "-D", branch)
	}
}

// branchPushedOrMerged reports whether every commit on branch is reachable from another local or origin ref.
func branchPushedOrMerged(checkout, branch, localSHA string) bool {
	out, err := git(checkout, "for-each-ref", "--contains="+localSHA, "--format=%(refname)", "refs/heads/", "refs/remotes/origin/")
	if err != nil || out == "" {
		return false
	}
	self := "refs/heads/" + branch
	for _, ref := range strings.Split(out, "\n") {
		ref = strings.TrimSpace(ref)
		if ref != "" && ref != self {
			return true
		}
	}
	return false
}

// execChild runs argv in dir (current directory when empty), passing stdio through, forwarding termination signals,
// and returning the child's exit code unchanged.
func execChild(dir string, argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(stderr, "apa-verify:", err)
		return exitUsage
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		for {
			select {
			case s := <-sigCh:
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	signal.Stop(sigCh)
	close(done)
	<-sigDone

	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	fmt.Fprintln(stderr, "apa-verify:", err)
	return exitUsage
}
