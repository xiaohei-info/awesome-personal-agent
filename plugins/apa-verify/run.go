package main

import (
	"bufio"
	"bytes"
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

// workHead resolves the head of the work branch in checkout: the remote copy is fetched first (failures only noted),
// and of the local and remote branches the one that contains the other wins, so unpushed local commits and commits
// pushed from another host are both seen; when they diverged (a fix rebased and force-pushed from another host) the
// later committed one wins, the remote on a tie.
func workHead(checkout, branch string) (sha, note string, err error) {
	remoteRef := "refs/remotes/origin/" + branch
	if _, err := git(checkout, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":"+remoteRef); err != nil {
		note = "fetch skipped: " + clip(firstLine(err.Error()), 200)
	}
	local, _ := git(checkout, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
	remote, _ := git(checkout, "rev-parse", "--verify", "-q", remoteRef+"^{commit}")
	switch {
	case local == "" && remote == "":
		return "", note, usageErr("branch %s not found in %s", branch, checkout)
	case remote == "" || local == remote:
		return local, note, nil
	case local == "":
		return remote, note, nil
	}
	if _, err := git(checkout, "merge-base", "--is-ancestor", local, remote); err == nil {
		return remote, note, nil
	}
	if _, err := git(checkout, "merge-base", "--is-ancestor", remote, local); err == nil {
		return local, note, nil
	}
	lt, err := git(checkout, "show", "-s", "--format=%ct", local)
	if err != nil {
		return "", note, err
	}
	rt, err := git(checkout, "show", "-s", "--format=%ct", remote)
	if err != nil {
		return "", note, err
	}
	l, _ := strconv.ParseInt(lt, 10, 64)
	r, _ := strconv.ParseInt(rt, 10, 64)
	note = strings.TrimPrefix(note+"; ", "; ") + "local and remote " + branch + " diverged"
	if r >= l {
		return remote, note + ", took the remote", nil
	}
	return local, note + ", took the local", nil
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
		if !errors.As(err, &ee) {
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
	if err != nil {
		return Result{}, err
	}
	defer done()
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
