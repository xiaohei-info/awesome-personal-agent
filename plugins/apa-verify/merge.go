package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The merge subcommand merges deterministically (blueprint §4.5, L-05). A unit turn merges apa/<item> into the
// integration branch with git; a flow turn merges the integration branch into the flow's base branch, with git
// or, with --flow-via pr, through a pull request on the code hosting platform. Per repository: fetch → already
// merged (ancestry or APA-Merged-* trailers, as merged checks) is a pass, so a repeated turn skips what the last one
// merged → a head other than the one verified, accepted or reviewed is head_moved → merge in a temporary detached worktree of
// the mirror → a conflict is conflict:<sig8> of the conflicting paths and the target head, never resolved here → push; a non-fast-forward
// push is fetched and redone once, then pending → check the target as merged does. The first repository that does not
// pass ends the run; the ones before it stay merged and are skipped next time.

// beforePush runs right before each push; tests use it to race the push.
var beforePush func()

var (
	reVerifiedHead = regexp.MustCompile(`=[a-z]+@([0-9a-f]{7,40})\b`)
	reNonFF        = regexp.MustCompile(`\[rejected\]|non-fast-forward|fetch first`)
	reRateLimit    = regexp.MustCompile(`(?i)rate limit|HTTP 429|too many requests`)
	// transport failures of the CLI's HTTP client and the platform's 5xx answers, beyond git's wording in reNetwork
	reGHNetwork = regexp.MustCompile(`(?i)HTTP 5\d\d\b|no such host|i/o timeout|TLS handshake timeout|context deadline exceeded|broken pipe|unexpected EOF`)
)

func runMerge(in Input, o *opts) (Result, error) {
	switch {
	case o.strategy != "merge" && o.strategy != "ff-only" && o.strategy != "squash":
		return Result{}, usageErr("--strategy must be merge, ff-only or squash")
	case o.via != "git" && o.via != "pr":
		return Result{}, usageErr("--flow-via must be git or pr")
	}
	viaPR := o.via == "pr" && in.Unit == nil
	if viaPR && o.strategy == "ff-only" {
		return Result{}, usageErr("--strategy ff-only is not available with --flow-via pr")
	}
	pairs, err := mergePairs(in)
	if err != nil {
		return Result{}, err
	}
	var checks []Check
	for _, p := range pairs {
		heads := headsOf(in, p.repo, len(pairs) == 1)
		var c Check
		var f *Finding
		if viaPR {
			c, f, err = mergePR(in, o, p, heads)
		} else {
			c, f, err = mergeGit(o.strategy, p, heads)
		}
		if err != nil {
			return Result{}, err
		}
		checks = append(checks, c)
		switch {
		case f != nil:
			return fail("cannot merge "+c.Name+": "+f.ID, checks, []Finding{*f}), nil
		case c.State == "pending":
			return pending(in, "not merged yet: "+c.Name+" ("+c.Note+")", checks), nil
		}
	}
	return pass("merge", "merged in all repositories", checks), nil
}

// checkedHeads are the heads the earlier steps of the flow recorded; an empty list means nothing to compare with.
type checkedHeads struct{ verified, reviewed []string }

// headsOf reads the heads the verify and acceptance steps' verification names ("<label>:<check>=<state>@<head>"): the
// parts naming repo, or every part when the turn has a single repository. A review's reviewed_commit names no
// repository, so it counts for a single one only.
func headsOf(in Input, repo string, single bool) checkedHeads {
	var c checkedHeads
	for _, step := range []string{"verify", "accept", "final_accept"} {
		for _, part := range strings.Split(in.Results[step].Verification, ";") {
			if m := reVerifiedHead.FindStringSubmatch(part); m != nil && (single || strings.Contains(part, repo)) {
				c.verified = append(c.verified, m[1])
			}
		}
	}
	if r := in.Results["review"].ReviewedCommit; r != "" && single {
		c.reviewed = []string{strings.ToLower(r)}
	}
	return c
}

// headMoved is the head_moved finding when the source head is none of the verified heads, or not the reviewed one.
func headMoved(p mergePair, srcSHA string, c checkedHeads) *Finding {
	if srcSHA == "" {
		return nil
	}
	for _, by := range []struct {
		did   string
		heads []string
	}{{"verification checked", c.verified}, {"review looked at", c.reviewed}} {
		if len(by.heads) > 0 && !slices.ContainsFunc(by.heads, func(h string) bool { return strings.HasPrefix(srcSHA, h) }) {
			f := finding("head_moved:"+srcSHA[:8], fmt.Sprintf("%s is at %s but %s %s: verify and review it again",
				p.src, short(srcSHA), by.did, strings.Join(by.heads, ", ")))
			return &f
		}
	}
	return nil
}

func mergeGit(strategy string, p mergePair, heads checkedHeads) (Check, *Finding, error) {
	dir, unlock, err := mirror(p.repo)
	if err != nil {
		return Check{}, nil, err
	}
	defer unlock()
	for retry := false; ; retry = true {
		v, err := viewPair(dir, p)
		if err != nil {
			return Check{}, nil, err
		}
		c := v.check(p)
		if v.how != "" {
			c.Note += " push=skipped (already merged)"
			return c, nil, nil
		}
		if f := headMoved(p, v.srcSHA, heads); f != nil {
			c.State = "fail"
			return c, f, nil
		}
		commit, f, rejected, err := mergeOnce(dir, strategy, p, v, true)
		switch {
		case err != nil:
			return Check{}, nil, err
		case f != nil:
			c.State = "fail"
			return c, f, nil
		case rejected && retry:
			c.Note = "push rejected twice (non-fast-forward)"
			return c, nil, nil
		case rejected:
			if err := refresh(dir); err != nil {
				return Check{}, nil, err
			}
			continue
		}
		// check the pushed target as merged does, from a fresh fetch
		if err := refresh(dir); err != nil {
			return Check{}, nil, err
		}
		dstSHA, _ := git(dir, "rev-parse", "--verify", "-q", "refs/heads/"+v.dst+"^{commit}")
		how, at, err := mergedBy(dir, v.srcSHA, p.src, v.dst, dstSHA)
		if err != nil {
			return Check{}, nil, err
		}
		push := "push=" + commit
		if retry {
			push += " (after a non-fast-forward retry)"
		}
		if how == "" {
			c.Note = push + ", but " + v.dst + " no longer contains it"
			return c, nil, nil
		}
		c.State, c.Note = "pass", "how="+how+" commit="+at+" strategy="+strategy+" "+push
		return c, nil, nil
	}
}

// mergeOnce merges the source head into the target head in a temporary detached worktree of the mirror and, with
// push, pushes the result to the target branch. It returns the pushed commit, a conflict finding when the merge
// stops (the worktree is dropped, nothing is resolved), or rejected when the push was not a fast-forward.
func mergeOnce(dir, strategy string, p mergePair, v pairView, push bool) (commit string, f *Finding, rejected bool, err error) {
	root := tmpRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, false, err
	}
	cleanTmp(root)
	_, _ = git(dir, "worktree", "prune")
	wt, err := os.MkdirTemp(root, fmt.Sprintf("merge-%d-", os.Getpid()))
	if err != nil {
		return "", nil, false, err
	}
	defer func() {
		_, _ = git(dir, "worktree", "remove", "--force", wt)
		_ = os.RemoveAll(wt)
	}()
	if _, err := git(dir, "worktree", "add", "--quiet", "--detach", wt, v.dstSHA); err != nil {
		return "", nil, false, usageErr("%v", err)
	}
	trailers := "APA-Merged-Branch: " + p.src + "\nAPA-Merged-Head: " + v.srcSHA
	switch {
	case strategy == "ff-only":
		if _, err := git(wt, "merge-base", "--is-ancestor", v.dstSHA, v.srcSHA); err != nil {
			f := finding("conflict:"+signature("conflict", []string{"ff-only " + v.dst, v.dstSHA}, ""),
				fmt.Sprintf("%s is not a fast-forward of %s at %s: rebase it onto %s", p.src, v.dst, short(v.dstSHA), v.dst))
			return "", &f, false, nil
		}
		_, err = git(wt, "merge", "--quiet", "--ff-only", v.srcSHA)
	case !push: // a trial merge only locates conflicts: no commit, so no author identity is needed
		_, err = git(wt, "merge", "--quiet", "--no-commit", "--no-ff", v.srcSHA)
	case strategy == "squash": // merge.ff=true: a host's merge.ff=only would refuse a diverged squash
		if _, err = git(wt, "-c", "merge.ff=true", "merge", "--quiet", "--squash", v.srcSHA); err == nil {
			_, err = git(wt, "commit", "--quiet", "--allow-empty", "-m", "Squash "+p.src+" into "+v.dst+"\n\n"+trailers)
		}
	default:
		_, err = git(wt, "merge", "--quiet", "--no-ff", "-m", "Merge "+p.src+" into "+v.dst+"\n\n"+trailers, v.srcSHA)
	}
	if err != nil {
		out, _ := git(wt, "diff", "--name-only", "--diff-filter=U")
		if out == "" {
			return "", nil, false, usageErr("%v", err)
		}
		paths := strings.Split(out, "\n")
		f := finding(conflictID(paths, v.dstSHA),
			fmt.Sprintf("merging %s into %s at %s conflicts in:\n%s\nrebase %s onto %s and resolve them",
				p.src, v.dst, short(v.dstSHA), strings.Join(paths, "\n"), p.src, v.dst))
		return "", &f, false, nil
	}
	if !push {
		return "", nil, false, nil
	}
	if commit, err = git(wt, "rev-parse", "HEAD"); err != nil {
		return "", nil, false, usageErr("%v", err)
	}
	if beforePush != nil {
		beforePush()
	}
	if _, err := git(wt, "push", "--quiet", "origin", "HEAD:refs/heads/"+v.dst); err != nil {
		msg := err.Error()
		switch {
		case reNonFF.MatchString(msg):
			return "", nil, true, nil
		case reNetwork.MatchString(msg):
			return "", nil, false, unreachable("push %s: %s", p.repo, clip(msg, 500))
		}
		return "", nil, false, usageErr("push %s: %s", p.repo, clip(msg, 500))
	}
	return commit, nil, false, nil
}

// conflictID is the finding id of a merge conflicting in paths on the target head base: the base's short SHA is part of
// the signature, so the same hot files conflicting again on a newer integration head are a new conflict, not a
// recurrence that trips the flow's fingerprint breaker.
func conflictID(paths []string, base string) string {
	return "conflict:" + signature("conflict", append(slices.Clone(paths), "base@"+base[:min(len(base), 8)]), "")
}

// ghRun runs the code hosting platform's official CLI (Appendix D) and returns its stdout; tests replace it.
var ghRun = func(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil { // timed out: "context deadline exceeded" classifies it as unreachable
			err = ctx.Err()
		}
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// gh runs the CLI and classifies its failure: a rate limit is capacity, network trouble or a platform 5xx is
// unreachable, anything else cannot merge.
func gh(args ...string) (string, error) {
	out, err := ghRun(args...)
	if err == nil {
		return out, nil
	}
	msg := clip(err.Error(), 500)
	what := "gh " + strings.Join(args[:min(len(args), 2)], " ")
	switch {
	case reRateLimit.MatchString(msg):
		return "", &exitError{code: exitCapacity, msg: what + ": " + msg, retryAfter: 60}
	case reNetwork.MatchString(msg) || reGHNetwork.MatchString(msg):
		return "", unreachable("%s: %s", what, msg)
	}
	return "", usageErr("%s: %s", what, msg)
}

type pullRequest struct {
	Number           int    `json:"number"`
	URL              string `json:"url"`
	HeadRefOid       string `json:"headRefOid"`
	Mergeable        string `json:"mergeable"`        // MERGEABLE | CONFLICTING | UNKNOWN
	MergeStateStatus string `json:"mergeStateStatus"` // CLEAN | UNSTABLE | HAS_HOOKS | BLOCKED | BEHIND | DIRTY | DRAFT | UNKNOWN
}

const prFields = "number,url,headRefOid,mergeable,mergeStateStatus"

// openPR returns the open pull request src → dst, opening one when there is none.
func openPR(slug, src, dst string) (pullRequest, error) {
	var prs []pullRequest
	out, err := gh("pr", "list", "--repo", slug, "--head", src, "--base", dst, "--state", "open", "--json", prFields)
	if err != nil {
		return pullRequest{}, err
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return pullRequest{}, usageErr("gh pr list: %v", err)
	}
	if len(prs) > 0 {
		return prs[0], nil
	}
	out, err = gh("pr", "create", "--repo", slug, "--head", src, "--base", dst,
		"--title", "Merge "+src+" into "+dst, "--body", "Opened by apa-verify merge for the flow's integration.")
	if err != nil {
		return pullRequest{}, err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return pullRequest{}, usageErr("gh pr create printed no pull request")
	}
	if out, err = gh("pr", "view", fields[len(fields)-1], "--repo", slug, "--json", prFields); err != nil {
		return pullRequest{}, err
	}
	var pr pullRequest
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return pullRequest{}, usageErr("gh pr view: %v", err)
	}
	return pr, nil
}

// mergePR merges a flow turn's pair through a pull request: reused or opened, merged with the strategy once the
// platform reports it mergeable with the required checks passed, then waited for until the target contains it.
// Pending polls within --block; a conflict on the platform is located by a local trial merge for its paths.
func mergePR(in Input, o *opts, p mergePair, heads checkedHeads) (Check, *Finding, error) {
	r, err := parseRemote(p.repo)
	if err != nil {
		return Check{}, nil, err
	}
	slug := r.host + "/" + r.owner + "/" + r.name
	var c Check
	var f *Finding
	prNote := ""
	err = poll(in.budget(o.block), o.poll, func() (bool, error) {
		dir, unlock, err := mirror(p.repo)
		if err != nil {
			return false, err
		}
		defer unlock()
		v, err := viewPair(dir, p)
		if err != nil {
			return false, err
		}
		c = v.check(p)
		if v.how != "" {
			if prNote == "" {
				prNote = "pr=skipped (already merged)"
			}
			c.Note += " " + prNote
			return false, nil
		}
		if f = headMoved(p, v.srcSHA, heads); f != nil {
			c.State = "fail"
			return false, nil
		}
		if prNote != "" { // merged on the platform, not fetched yet
			c.Note = prNote + ", waiting for " + v.dst + " to contain it"
			return true, nil
		}
		pr, err := openPR(slug, p.src, v.dst)
		if err != nil {
			return false, err
		}
		c.Note = fmt.Sprintf("pr=%s state=%s", pr.URL, pr.MergeStateStatus)
		switch {
		case pr.HeadRefOid != v.srcSHA: // first: the platform's mergeability of an older head is stale
			c.Note += " (the pull request is not at " + short(v.srcSHA) + " yet)"
			return true, nil
		case pr.Mergeable == "CONFLICTING" || pr.MergeStateStatus == "DIRTY":
			_, f, _, err = mergeOnce(dir, o.strategy, p, v, false)
			if err == nil && f == nil {
				ff := finding("conflict:"+signature("conflict", []string{v.dst, v.dstSHA}, ""),
					fmt.Sprintf("%s reports %s conflicting with %s at %s: bring %s into %s", pr.URL, p.src, v.dst, short(v.dstSHA), v.dst, p.src))
				f = &ff
			}
			c.State = "fail"
			return false, err
		case pr.MergeStateStatus != "CLEAN" && pr.MergeStateStatus != "HAS_HOOKS":
			// UNSTABLE is checks running or failing (without required checks the platform still allows the merge);
			// BLOCKED, BEHIND, UNKNOWN are reviews or required checks missing or mergeability not computed yet
			return true, nil
		}
		method := "--merge"
		if o.strategy == "squash" {
			method = "--squash"
		}
		_, err = gh("pr", "merge", fmt.Sprint(pr.Number), "--repo", slug, method, "--match-head-commit", v.srcSHA,
			"--subject", "Merge "+p.src+" into "+v.dst+" (#"+fmt.Sprint(pr.Number)+")",
			"--body", "APA-Merged-Branch: "+p.src+"\nAPA-Merged-Head: "+v.srcSHA)
		if err != nil {
			return false, err
		}
		prNote = "pr=" + pr.URL + " merged"
		if err := refresh(dir); err != nil {
			return false, err
		}
		if v, err = viewPair(dir, p); err != nil {
			return false, err
		}
		c = v.check(p)
		if v.how == "" {
			c.Note = prNote + ", waiting for " + v.dst + " to contain it"
			return true, nil
		}
		c.Note += " " + prNote
		return false, nil
	})
	if err != nil {
		return Check{}, nil, err
	}
	return c, f, nil
}
