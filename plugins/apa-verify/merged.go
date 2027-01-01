package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// The merged subcommand checks, read-only, that the source branch head is in the target branch of every repository
// of the turn: by ancestry, or by the squash trailers APA-Merged-Branch and APA-Merged-Head. A unit turn checks
// apa/<item> → the integration branch; a parent flow turn checks the integration branch → the flow's base branch
// there (flow_bases or flow_base, else the repository's default branch). Not merged yet is pending: the step waits for the merge. The one
// write: an integration branch the repository does not have yet is created from the base branch head (createIntegration),
// so the first unit can merge into it.

// mergePair is one merge to check or do; base is the flow's base branch, and an empty dst or base is the default branch.
type mergePair struct{ repo, src, dst, base string }

func mergePairs(in Input) ([]mergePair, error) {
	if in.Unit != nil {
		repo := in.Unit.Repo
		if repo == "" {
			repo = in.Repo
		}
		dst := cmp.Or(in.Integration, in.BaseBranch, in.FlowBase)
		if repo == "" || in.Item == "" {
			return nil, usageErr("a unit turn needs the unit's repo and item in the turn input")
		}
		return []mergePair{{repo, in.branch(), dst, in.FlowBase}}, nil
	}
	if in.Integration == "" {
		return nil, usageErr("a flow turn needs integration in the turn input")
	}
	repos := in.Repos
	if len(repos) == 0 && in.Repo != "" {
		repos = []string{in.Repo}
	}
	if len(repos) == 0 {
		return nil, usageErr("a flow turn needs repos in the turn input")
	}
	var ps []mergePair
	for _, r := range repos {
		base := in.FlowBase
		if in.V == 3 {
			var ok bool
			if base, ok = in.FlowBases[r]; !ok {
				return nil, usageErr("flow_bases in the turn input has no entry for %s", r)
			}
		}
		ps = append(ps, mergePair{r, in.Integration, base, base})
	}
	return ps, nil
}

var reKeyUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// mirror returns an up-to-date bare mirror of repo's branches under the plugin directory, locked while in use.
func mirror(repo string) (dir string, unlock func(), err error) {
	sum := sha256.Sum256([]byte(repo))
	name := reKeyUnsafe.ReplaceAllString(strings.TrimSuffix(filepath.Base(repo), ".git"), "_") + "-" + hex.EncodeToString(sum[:])[:8]
	root := filepath.Join(pluginDir(), "mirrors")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, err
	}
	dir = filepath.Join(root, name+".git")
	if unlock, err = lockFile(dir + ".lock"); err != nil {
		return "", nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		_ = os.RemoveAll(dir)
		err = fetchErr(cloneCmd(repo, dir).CombinedOutput())
	} else {
		err = refresh(dir)
	}
	if err != nil {
		unlock()
		return "", nil, err
	}
	return dir, unlock, nil
}

// refresh fetches the mirror's branches from the repository again.
func refresh(dir string) error {
	_, err := git(dir, "fetch", "--quiet", "--prune", "origin", "+refs/heads/*:refs/heads/*")
	if err != nil {
		return fetchErr([]byte(err.Error()), err)
	}
	return nil
}

var reNetwork = regexp.MustCompile(`(?i)could not resolve|connection (refused|reset|timed out)|timed out|network is unreachable|unable to access|early eof`)

func cloneCmd(repo, dir string) *exec.Cmd {
	cmd := exec.Command("git", "clone", "--quiet", "--bare", "--", repo, dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// lockFile takes an exclusive flock on path, waiting for it.
func lockFile(path string) (unlock func(), err error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); lock.Close() }, nil
}

// fetchErr classifies a failed clone or fetch: network trouble is unreachable, anything else cannot be verified.
func fetchErr(out []byte, err error) error {
	if err == nil {
		return nil
	}
	msg := clip(strings.TrimSpace(string(out)), 500)
	if reNetwork.MatchString(msg) {
		return unreachable("fetch: %s", msg)
	}
	return usageErr("fetch: %s", msg)
}

// mergedBy reports how src is in dst at dstSHA ("ancestor" or "trailer") and the commit that shows it; how is empty
// when not.
func mergedBy(dir, srcSHA, src, dst, dstSHA string) (how, commit string, err error) {
	if srcSHA != "" {
		cmd := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", srcSHA, dstSHA)
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return "ancestor", dstSHA, nil
		case !errors.As(err, &ee) || ee.ExitCode() != 1:
			return "", "", usageErr("merge-base %s %s: %v", src, dst, err)
		}
	}
	grep := "APA-Merged-Head: " + srcSHA
	if srcSHA == "" { // the source branch is gone: any squash of it counts
		grep = "APA-Merged-Branch: " + src
	}
	out, err := git(dir, "log", "-F", "--grep="+grep, "--format=%H%x1f%(trailers:key=APA-Merged-Branch,valueonly)%x1f%(trailers:key=APA-Merged-Head,valueonly)%x1e", dstSHA)
	if err != nil {
		return "", "", usageErr("%v", err)
	}
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimSpace(rec), "\x1f")
		if len(f) == 3 && strings.TrimSpace(f[1]) == src && (srcSHA == "" || strings.TrimSpace(f[2]) == srcSHA) {
			return "trailer", f[0], nil
		}
	}
	return "", "", nil
}

func runMerged(in Input, o *opts) (Result, error) {
	pairs, err := mergePairs(in)
	if err != nil {
		return Result{}, err
	}
	var checks []Check
	err = poll(in.budget(o.block), o.poll, func() (bool, error) {
		checks = checks[:0]
		waiting := false
		for _, p := range pairs {
			c, err := mergedCheck(p)
			if err != nil {
				return false, err
			}
			waiting = waiting || c.State == "pending"
			checks = append(checks, c)
		}
		return waiting, nil
	})
	if err != nil {
		return Result{}, err
	}
	for _, c := range checks {
		if c.State == "pending" {
			return pending(in, "not merged yet: "+c.Name, checks), nil
		}
	}
	return pass("merged", "merged in all repositories", checks), nil
}

// pairView is a pair as the mirror shows it: the resolved target branch, both heads and how the source is merged.
type pairView struct{ dst, srcSHA, dstSHA, how, commit string }

func viewPair(dir string, p mergePair) (pairView, error) {
	v := pairView{dst: p.dst}
	if v.dst == "" {
		ref, err := git(dir, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return v, usageErr("default branch of %s: %v", p.repo, err)
		}
		v.dst = ref
	}
	v.srcSHA, _ = git(dir, "rev-parse", "--verify", "-q", "refs/heads/"+p.src+"^{commit}")
	v.dstSHA, _ = git(dir, "rev-parse", "--verify", "-q", "refs/heads/"+v.dst+"^{commit}")
	var err error
	if v.dstSHA == "" && isIntegrationBranch(v.dst) {
		if v.dstSHA, err = createIntegration(dir, p.repo, v.dst, p.base); err != nil {
			return v, err
		}
	}
	switch {
	case v.dstSHA == "" && p.dst == "":
		return v, usageErr("repository %s is empty (its default branch %s has no commits)", p.repo, v.dst)
	case v.dstSHA == "":
		return v, usageErr("target branch %s not found in %s", v.dst, p.repo)
	}
	if v.how, v.commit, err = mergedBy(dir, v.srcSHA, p.src, v.dst, v.dstSHA); err != nil {
		return v, err
	}
	if v.how == "" && v.srcSHA == "" {
		return v, usageErr("branch %s not found in %s and no squash of it in %s", p.src, p.repo, v.dst)
	}
	return v, nil
}

// isIntegrationBranch reports whether branch is a flow's integration branch, apa/<flow>-integration (the kernel's
// IntegrationBranch).
func isIntegrationBranch(branch string) bool {
	flow, ok := strings.CutPrefix(branch, "apa/")
	return ok && strings.HasSuffix(flow, "-integration") && len(flow) > len("-integration")
}

// createIntegration creates the integration branch on the repository from the head of the flow's base branch (empty: the
// default branch), the first time a unit of the flow reaches it, and returns its head. A push lost to another worker
// creating it concurrently is fine: the branch is fetched and must exist now.
func createIntegration(dir, repo, branch, base string) (string, error) {
	from := base
	if from == "" {
		var err error
		if from, err = git(dir, "symbolic-ref", "--short", "HEAD"); err != nil {
			return "", usageErr("default branch of %s: %v", repo, err)
		}
	}
	sha, _ := git(dir, "rev-parse", "--verify", "-q", "refs/heads/"+from+"^{commit}")
	switch {
	case sha == "" && base != "":
		return "", usageErr("base branch %s not found in %s: cannot create %s", base, repo, branch)
	case sha == "":
		return "", usageErr("repository %s is empty (its default branch %s has no commits): push an initial commit before creating %s", repo, from, branch)
	}
	_, pushErr := git(dir, "push", "--quiet", "origin", sha+":refs/heads/"+branch)
	if pushErr != nil && reNetwork.MatchString(pushErr.Error()) {
		return "", unreachable("create %s in %s: %s", branch, repo, clip(pushErr.Error(), 500))
	}
	// pushed or lost the race to another worker: either way the branch is fetched and must exist now (the mirror maps
	// the repository's refs/heads/* onto its own refs/heads/*)
	_, fetchErr := git(dir, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/heads/"+branch)
	if got, _ := git(dir, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}"); fetchErr == nil && got != "" {
		return got, nil
	}
	cause := pushErr
	if cause == nil {
		cause = fetchErr
	}
	return "", usageErr("create %s in %s: %s", branch, repo, clip(fmt.Sprint(cause), 500))
}

func (v pairView) check(p mergePair) Check {
	c := Check{Name: p.repo + " " + p.src + "→" + v.dst, Head: v.srcSHA, State: "pending"}
	if v.how != "" {
		c.State, c.Note = "pass", "how="+v.how+" commit="+v.commit
	}
	return c
}

func mergedCheck(p mergePair) (Check, error) {
	dir, unlock, err := mirror(p.repo)
	if err != nil {
		return Check{}, err
	}
	defer unlock()
	v, err := viewPair(dir, p)
	if err != nil {
		return Check{}, err
	}
	return v.check(p), nil
}
