package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const tailLines = 200

// git runs git in dir and returns trimmed stdout.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var reNoRemoteRef = regexp.MustCompile(`(?i)couldn't find remote ref`)

// unpushedError is a work branch with commits only in the local checkout: verifying them would pass a head that CI and
// merge, which read the remote, never see.
type unpushedError struct{ branch, local, remote string }

func (e *unpushedError) Error() string {
	if e.remote == "" {
		return e.branch + " is at " + short(e.local) + " locally and not on origin: push it before verifying"
	}
	return e.branch + " is at " + short(e.local) + " locally, ahead of origin at " + short(e.remote) + ": push it before verifying"
}

// workHead resolves the head of the work branch in checkout as the remote has it, freshly fetched, since that is what
// CI checks and merge merges. Commit order decides, never commit dates: a local branch behind the remote takes the
// remote; a local branch with commits the remote lacks is an unpushedError; diverged branches (a fix rebased and
// force-pushed from another host) take the remote. A repository without an origin remote verifies its local branch.
func workHead(checkout, branch string) (sha, note string, err error) {
	local, _ := git(checkout, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
	if _, err := git(checkout, "remote", "get-url", "origin"); err != nil {
		if local == "" {
			return "", "", usageErr("branch %s not found in %s", branch, checkout)
		}
		return local, "no origin remote: verified the local branch", nil
	}
	remoteRef := "refs/remotes/origin/" + branch
	if _, err := git(checkout, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":"+remoteRef); err != nil {
		msg := clip(err.Error(), 500)
		switch {
		case reNetwork.MatchString(msg):
			return "", "", unreachable("fetch %s: %s", branch, msg)
		case !reNoRemoteRef.MatchString(msg):
			return "", "", usageErr("fetch %s: %s", branch, msg)
		}
		_, _ = git(checkout, "update-ref", "-d", remoteRef) // gone from the remote: a stale copy must not count
	}
	remote, _ := git(checkout, "rev-parse", "--verify", "-q", remoteRef+"^{commit}")
	switch {
	case local == "" && remote == "":
		return "", "", usageErr("branch %s not found in %s", branch, checkout)
	case remote == "":
		return "", "", &unpushedError{branch, local, ""}
	case local == "" || local == remote:
		return remote, "", nil
	}
	if _, err := git(checkout, "merge-base", "--is-ancestor", local, remote); err == nil {
		return remote, "", nil
	}
	if _, err := git(checkout, "merge-base", "--is-ancestor", remote, local); err == nil {
		return "", "", &unpushedError{branch, local, remote}
	}
	return remote, "local and remote " + branch + " diverged, took the remote (local-only commits are not verified)", nil
}

// outOfScope lists the files the work head changes since it left base that lie outside every scope key (a key covers
// itself and everything below it). base is fetched first; a base that cannot be resolved cannot be verified.
func outOfScope(checkout, base, flowBase, head string, scope []string) ([]string, error) {
	if base == "" {
		return nil, usageErr("the unit has a scope but the turn input names no base_branch or integration to diff against")
	}
	unlock, err := lockCheckout(checkout)
	if err != nil {
		return nil, err
	}
	_, _ = git(checkout, "fetch", "--quiet", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base)
	unlock()
	ref := ""
	for _, r := range []string{"refs/remotes/origin/" + base, "refs/heads/" + base} {
		if hasCommitRef(checkout, r) {
			ref = r
			break
		}
	}
	if ref == "" && isIntegrationBranch(base) {
		// Before the flow's first merge there is no integration branch: merge creates it from the flow's base
		// branch (createIntegration), so that is what the unit's work left from.
		if r, _, err := worktreeStartPoint(checkout, "", flowBase); err == nil && r != "HEAD" {
			ref = r
		}
	}
	if ref == "" {
		return nil, usageErr("base branch %s not found in %s for the scope check", base, checkout)
	}
	out, err := git(checkout, "diff", "--name-only", "--no-renames", ref+"..."+head)
	if err != nil {
		return nil, usageErr("%v", err)
	}
	var outside []string
	for _, f := range strings.Split(out, "\n") {
		if f != "" && !slices.ContainsFunc(scope, func(k string) bool {
			k = strings.Trim(k, "/")
			return f == k || strings.HasPrefix(f, k+"/")
		}) {
			outside = append(outside, f)
		}
	}
	return outside, nil
}

// tmpRoot holds the detached worktrees of run; a residue is a directory whose process is gone.
func tmpRoot() string { return filepath.Join(pluginDir(), "tmp") }

func cleanTmp(root string) {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		f := strings.Split(e.Name(), "-")
		if len(f) < 2 {
			continue
		}
		if pid, err := strconv.Atoi(f[1]); err == nil && syscall.Kill(pid, 0) == syscall.ESRCH {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

// workdir prepares where the script runs: a detached worktree of the work branch head when the turn has a checkout,
// otherwise (probe only) an empty temporary directory. done removes it.
func workdir(in Input, needCheckout bool) (dir, head, note string, done func(), err error) {
	root := tmpRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", "", nil, err
	}
	cleanTmp(root)
	dir, err = os.MkdirTemp(root, fmt.Sprintf("run-%d-", os.Getpid()))
	if err != nil {
		return "", "", "", nil, err
	}
	if in.Checkout == "" || in.Item == "" {
		if needCheckout {
			_ = os.RemoveAll(dir)
			return "", "", "", nil, usageErr("run needs checkout and item in the turn input (the project has no checkout on this host?)")
		}
		return dir, "", "", func() { _ = os.RemoveAll(dir) }, nil
	}
	// parallel units share the checkout: its worktree bookkeeping and fetches are serialized, the scripts are not
	unlock, err := lockCheckout(in.Checkout)
	if err == nil {
		_, _ = git(in.Checkout, "worktree", "prune")
		head, note, err = workHead(in.Checkout, in.branch())
		if err == nil {
			_, err = git(in.Checkout, "worktree", "add", "--quiet", "--detach", dir, head)
		}
		unlock()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		var ee *exitError
		var up *unpushedError
		if !errors.As(err, &ee) && !errors.As(err, &up) {
			err = usageErr("%v", err)
		}
		return "", "", "", nil, err
	}
	return dir, head, note, func() {
		if unlock, err := lockCheckout(in.Checkout); err == nil {
			_, _ = git(in.Checkout, "worktree", "remove", "--force", dir)
			unlock()
		}
		_ = os.RemoveAll(dir)
	}, nil
}

// lockCheckout takes the exclusive lock of checkout's repository, shared by all its worktrees.
func lockCheckout(checkout string) (unlock func(), err error) {
	common, err := git(checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(common))
	root := filepath.Join(pluginDir(), "locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(root, "checkout-"+hex.EncodeToString(sum[:])[:16]+".lock"))
}

// logFile is where the full output goes: the run directory when given (kept as long as the run), else the
// plugin's rotated logs directory.
func logFile(runDir, label string) (*os.File, error) {
	if runDir != "" {
		return os.Create(filepath.Join(runDir, "apa-verify-"+label+".log"))
	}
	if err := os.MkdirAll(logsDir(), 0o700); err != nil {
		return nil, err
	}
	return os.Create(filepath.Join(logsDir(), fmt.Sprintf("%s-%s-%d.log", now().UTC().Format("20060102T150405"), label, os.Getpid())))
}

func runScript(in Input, o *opts, label string) (Result, error) {
	if o.script == "" {
		return Result{}, usageErr("--script is required")
	}
	if o.sandbox != "host" && (o.sandbox != "container" || o.image == "") {
		return Result{}, usageErr("--sandbox must be host, or container with --image")
	}
	dir, head, note, done, err := workdir(in, label == "run")
	if up := (*unpushedError)(nil); errors.As(err, &up) {
		c := Check{Name: o.script, State: "fail", Head: up.local, Note: "not on origin"}
		return fail(label+" "+o.script+" not run: "+up.Error(), []Check{c},
			[]Finding{finding("unpushed:"+up.local[:min(len(up.local), 8)], up.Error())}), nil
	}
	if err != nil {
		return Result{}, err
	}
	defer done()
	if in.Unit != nil && len(in.Unit.Scope) > 0 && head != "" {
		outside, err := outOfScope(in.Checkout, cmp.Or(in.BaseBranch, in.Integration), in.FlowBase, head, in.Unit.Scope)
		if err != nil {
			return Result{}, err
		}
		if len(outside) > 0 {
			c := Check{Name: "scope", State: "fail", Head: head, Note: strconv.Itoa(len(outside)) + " files outside " + strings.Join(in.Unit.Scope, ", ")}
			return fail(label+" "+o.script+" not run: the work changes files outside the unit's scope", []Check{c},
				[]Finding{finding("scope:"+signature("scope", outside, ""), "outside the scope "+strings.Join(in.Unit.Scope, ", ")+":\n"+strings.Join(outside, "\n"))}), nil
		}
	}
	argv := append([]string{o.script}, o.extra...)
	container := ""
	if o.sandbox == "container" {
		container = filepath.Base(dir) // killing the runtime CLI on timeout leaves the container; it is removed by name
		argv = append([]string{o.runtime, "run", "--rm", "--name", container, "-v", dir + ":/work", "-w", "/work", o.image}, argv...)
	} else if !filepath.IsAbs(o.script) {
		argv[0] = filepath.Join(dir, o.script)
	}
	log, err := logFile(o.runDir, label)
	if err != nil {
		return Result{}, err
	}
	defer log.Close()
	limit := in.budget(o.timeout)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // the whole process group
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	if container != "" && ctx.Err() != nil {
		_ = exec.Command(o.runtime, "rm", "-f", container).Run()
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) && ctx.Err() == nil {
		return Result{}, usageErr("start %s: %v", argv[0], runErr)
	}
	name := o.script
	c := Check{Name: name, State: "pass", Head: head, Note: "log " + log.Name()}
	extra := []string{}
	if note != "" {
		extra = append(extra, note)
	}
	if runErr == nil {
		return pass(label, label+" "+name+" passed", []Check{c}, extra...), nil
	}
	c.State = "fail"
	lines, _ := readLines(log.Name())
	cases, first := failureOf(lines)
	why := "exit " + strconv.Itoa(cmd.ProcessState.ExitCode())
	if ctx.Err() != nil {
		why, first = "timed out after "+limit.String(), "timed out"
	}
	tail := lines[max(len(lines)-tailLines, 0):]
	f := finding(label+":"+signature(label+" "+name, cases, first), why+"\n"+strings.Join(tail, "\n"))
	return fail(label+" "+name+" failed ("+why+")", []Check{c}, []Finding{f}, extra...), nil
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines, sc.Err()
}

func runProbe(in Input, o *opts) (Result, error) {
	if (o.url == "") == (o.script == "") {
		return Result{}, usageErr("probe needs exactly one of --url and --script")
	}
	if o.script != "" {
		return runScript(in, o, "probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), in.budget(o.timeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.url, nil)
	if err != nil {
		return Result{}, usageErr("--url: %v", err)
	}
	start := now()
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	took := now().Sub(start).Round(time.Millisecond)
	c := Check{Name: o.url, State: "fail"}
	var first, status string
	if err != nil {
		first, status = err.Error(), "no response"
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		status = strconv.Itoa(resp.StatusCode)
		ok := resp.StatusCode/100 == 2
		if o.expectStatus != 0 {
			ok = resp.StatusCode == o.expectStatus
		}
		if ok {
			c.State = "pass"
		}
		first = "HTTP " + status + " " + clip(strings.Join(strings.Fields(string(body)), " "), 200)
	}
	c.Note = fmt.Sprintf("status=%s latency=%s", status, took)
	if c.State == "pass" {
		return pass("probe", "probe "+o.url+" healthy", []Check{c}, first), nil
	}
	f := finding("probe:"+signature("probe "+o.url, []string{status}, first), first)
	return fail("probe "+o.url+" unhealthy ("+status+")", []Check{c}, []Finding{f}), nil
}
