package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const integ = "apa/itm_root-integration"

func mergeRun(t *testing.T, in map[string]any, flags ...string) cli {
	return runCLI(append([]string{"merge", "--input", writeInput(t, in), "--block", "0"}, flags...)...)
}

func noTmpLeft(t *testing.T) {
	t.Helper()
	if es, _ := os.ReadDir(filepath.Join(os.Getenv("APA_HOME"), "plugins", "apa-verify", "tmp")); len(es) != 0 {
		t.Fatalf("temporary worktrees left: %v", es)
	}
}

func TestMergeUnitStrategies(t *testing.T) {
	for _, tc := range []struct{ strategy, how string }{{"merge", "ancestor"}, {"ff-only", "ancestor"}, {"squash", "trailer"}} {
		t.Run(tc.strategy, func(t *testing.T) {
			isolate(t)
			origin, clone := newRepo(t)
			unitHead := unitBranches(t, clone)
			r := mergeRun(t, unitTurn(origin), "--strategy", tc.strategy).last(t)
			if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "how="+tc.how) || !strings.Contains(r.Verification, "@"+unitHead) {
				t.Fatalf("merge: %+v", r)
			}
			head := sh(t, origin, "rev-parse", integ)
			msg := sh(t, origin, "log", "-1", "--format=%B", integ)
			switch tc.strategy {
			case "merge":
				if parents := strings.Fields(sh(t, origin, "log", "-1", "--format=%P", integ)); len(parents) != 2 || parents[1] != unitHead {
					t.Fatalf("a merge commit of the unit head: %v", parents)
				}
			case "ff-only":
				if head != unitHead {
					t.Fatalf("fast-forward to the unit head: %s", head)
				}
			case "squash":
				if !strings.Contains(msg, "APA-Merged-Branch: apa/itm_u\nAPA-Merged-Head: "+unitHead) || sh(t, origin, "rev-parse", integ+"^") != sh(t, origin, "rev-parse", "main") {
					t.Fatalf("one squashed commit with the trailers: %q", msg)
				}
			}
			noTmpLeft(t)
			r = mergeRun(t, unitTurn(origin), "--strategy", tc.strategy).last(t)
			if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "push=skipped") || sh(t, origin, "rev-parse", integ) != head {
				t.Fatalf("a repeated turn skips the merged repository: %+v", r)
			}
			if r := mergedRun(t, unitTurn(origin)).last(t); r.Conclusion != "advance" {
				t.Fatalf("merged agrees: %+v", r)
			}
		})
	}
}

func TestMergeFlowTurnSkipsMergedRepositories(t *testing.T) {
	isolate(t)
	originA, cloneA := newRepo(t)
	originB, cloneB := newRepo(t)
	for _, c := range []string{cloneA, cloneB} {
		sh(t, c, "checkout", "-q", "-b", integ)
		commit(t, c, "i.txt", "i\n", "integration")
		sh(t, c, "push", "-q", "origin", integ)
	}
	sh(t, cloneA, "push", "-q", "origin", integ+":main") // A was merged by an earlier turn
	mainA := sh(t, originA, "rev-parse", "main")
	in := map[string]any{"item": "itm_root", "step": "merge", "integration": integ, "repos": []string{originA, originB}}
	r := mergeRun(t, in).last(t)
	if r.Conclusion != "advance" || len(r.Evidence) != 2 || !strings.Contains(r.Evidence[0], "push=skipped") || !strings.Contains(r.Evidence[1], "push=") {
		t.Fatalf("flow turn: %+v", r)
	}
	if sh(t, originA, "rev-parse", "main") != mainA {
		t.Fatal("the merged repository was merged again")
	}
	sh(t, originB, "merge-base", "--is-ancestor", integ, "main")
}

func TestMergeHeadMoved(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	verified := unitBranches(t, clone)
	moved := commit(t, clone, "late.txt", "late\n", "late commit")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	in := unitTurn(origin)
	in["results"] = map[string]any{"verify": map[string]any{"conclusion": "advance", "verification": "ci:test=pass@" + verified + "; ci:lint=pass@" + verified}}
	r := mergeRun(t, in).last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || r.Findings[0].ID != "head_moved:"+moved[:8] || r.Findings[0].Severity != "blocker" || r.Findings[0].Status != "open" {
		t.Fatalf("head moved: %+v", r)
	}
	if sh(t, origin, "rev-parse", integ) != sh(t, origin, "rev-parse", "main") {
		t.Fatal("nothing is merged when the head moved")
	}
	in["results"] = map[string]any{"verify": map[string]any{"verification": "run:scripts/check.sh=pass@" + moved}}
	// a verified head does not make up for a review of an older commit
	in["results"].(map[string]any)["review"] = map[string]any{"conclusion": "advance", "reviewed_commit": verified[:7]}
	if r := mergeRun(t, in).last(t); r.Conclusion != "again" || len(r.Findings) != 1 || r.Findings[0].ID != "head_moved:"+moved[:8] || !strings.Contains(r.Findings[0].Evidence, "review looked at "+verified[:7]) {
		t.Fatalf("the reviewed commit is not the head: %+v", r)
	}
	in["results"].(map[string]any)["review"] = map[string]any{"conclusion": "advance", "reviewed_commit": strings.ToUpper(moved[:7])}
	if r := mergeRun(t, in).last(t); r.Conclusion != "advance" {
		t.Fatalf("the verified and reviewed head merges: %+v", r)
	}
}

// A flow turn holds the integration branch to the head its acceptance step names, per repository.
func TestMergeFlowTurnHeadMovedAfterAcceptance(t *testing.T) {
	for _, step := range []string{"accept", "final_accept"} {
		t.Run(step, func(t *testing.T) {
			isolate(t)
			originA, cloneA := newRepo(t)
			originB, cloneB := newRepo(t)
			var heads []string
			for i, c := range []string{cloneA, cloneB} {
				sh(t, c, "checkout", "-q", "-b", integ)
				heads = append(heads, commit(t, c, "i.txt", strings.Repeat("i", i+1)+"\n", "integration"))
				sh(t, c, "push", "-q", "origin", integ)
			}
			moved := commit(t, cloneB, "late.txt", "late\n", "late commit")
			sh(t, cloneB, "push", "-q", "origin", integ)
			accepted := func(b string) map[string]any {
				return map[string]any{"item": "itm_root", "step": "merge", "integration": integ, "repos": []string{originA, originB},
					"results": map[string]any{step: map[string]any{"verification": "e2e " + originA + "=pass@" + heads[0] + "; e2e " + originB + "=pass@" + b},
						// names no repository: not compared when there are several
						"review": map[string]any{"reviewed_commit": "abc1234"}}}
			}
			r := mergeRun(t, accepted(heads[1])).last(t)
			if r.Conclusion != "again" || len(r.Findings) != 1 || r.Findings[0].ID != "head_moved:"+moved[:8] {
				t.Fatalf("head moved after acceptance: %+v", r)
			}
			if r := mergeRun(t, accepted(moved)).last(t); r.Conclusion != "advance" {
				t.Fatalf("the accepted heads merge: %+v", r)
			}
		})
	}
}

func TestMergeConflictIsNotResolved(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	unitBranches(t, clone)
	commit(t, clone, "README", "unit\n", "unit edits README")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	sh(t, clone, "checkout", "-q", integ)
	commit(t, clone, "README", "integration\n", "integration edits README")
	sh(t, clone, "push", "-q", "origin", integ)
	before := sh(t, origin, "rev-parse", integ)
	for _, strategy := range []string{"merge", "squash"} {
		r := mergeRun(t, unitTurn(origin), "--strategy", strategy).last(t)
		if r.Conclusion != "again" || len(r.Findings) != 1 || r.Findings[0].ID != conflictID([]string{"README"}, before) ||
			!strings.Contains(r.Findings[0].Evidence, "README") || !r.Progress.Progressed {
			t.Fatalf("%s conflict: %+v", strategy, r)
		}
	}
	r := mergeRun(t, unitTurn(origin), "--strategy", "ff-only").last(t)
	if r.Conclusion != "again" || !strings.HasPrefix(r.Findings[0].ID, "conflict:") {
		t.Fatalf("ff-only on a diverged branch: %+v", r)
	}
	if sh(t, origin, "rev-parse", integ) != before {
		t.Fatal("a conflict pushed something")
	}
	noTmpLeft(t)

	// the same hot file conflicting again once the integration branch moved is a new conflict, not a recurrence
	commit(t, clone, "other.txt", "another unit\n", "another unit lands")
	sh(t, clone, "push", "-q", "origin", integ)
	moved := sh(t, origin, "rev-parse", integ)
	r = mergeRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "again" || r.Findings[0].ID != conflictID([]string{"README"}, moved) || r.Findings[0].ID == conflictID([]string{"README"}, before) {
		t.Fatalf("conflict on a new integration base: %+v", r)
	}
}

func TestMergeCreatesTheMissingIntegrationBranch(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	unitHead := commit(t, clone, "u.txt", "u\n", "unit")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u") // the first unit of the flow: no integration branch yet
	r := mergeRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Verification, "@"+unitHead) {
		t.Fatalf("merge into a created integration branch: %+v", r)
	}
	sh(t, origin, "merge-base", "--is-ancestor", "main", integ)
	sh(t, origin, "merge-base", "--is-ancestor", unitHead, integ)
}

func TestMergeNonFastForwardRetry(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	unitBranches(t, clone)
	sh(t, clone, "checkout", "-q", integ)
	races := 0
	race := func() { // someone else pushes to the integration branch between our fetch and push
		races++
		commit(t, clone, "other.txt", strings.Repeat("x", races)+"\n", "another unit")
		sh(t, clone, "push", "-q", "origin", integ)
	}
	t.Cleanup(func() { beforePush = nil })
	beforePush = func() {
		if races == 0 {
			race()
		}
	}
	r := mergeRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "after a non-fast-forward retry") {
		t.Fatalf("one retry: %+v", r)
	}
	sh(t, origin, "merge-base", "--is-ancestor", sh(t, clone, "rev-parse", "HEAD"), integ) // the other push is kept

	origin, clone = newRepo(t)
	unitBranches(t, clone)
	sh(t, clone, "checkout", "-q", integ)
	beforePush = race
	r = mergeRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "wait" || r.Wait == nil || r.Progress.Progressed || races != 3 {
		t.Fatalf("rejected twice is pending (%d pushes raced): %+v", races, r)
	}
}

func TestMergeUsage(t *testing.T) {
	isolate(t)
	origin, _ := newRepo(t)
	flow := map[string]any{"item": "itm_root", "integration": integ, "repos": []string{origin}}
	for _, flags := range [][]string{{"--strategy", "rebase"}, {"--flow-via", "email"}, {"--flow-via", "pr", "--strategy", "ff-only"}} {
		if c := mergeRun(t, flow, flags...); c.code != exitUsage {
			t.Fatalf("%v: exit %d", flags, c.code)
		}
	}
	if c := mergeRun(t, unitTurn(origin)); c.code != exitUsage {
		t.Fatalf("missing branches: exit %d", c.code)
	}
}

// fakeHost is the code hosting platform behind --flow-via pr: pull requests in memory, merges done on the origin.
type fakeHost struct {
	t                *testing.T
	origin           string
	prs              []pullRequest
	state, mergeable string
	calls            []string
	err              error
}

func (h *fakeHost) run(args ...string) (string, error) {
	h.calls = append(h.calls, strings.Join(args[:2], " "))
	if h.err != nil {
		return "", h.err
	}
	val := func(flag string) string { return args[slices.Index(args, flag)+1] }
	for i := range h.prs {
		h.prs[i].MergeStateStatus, h.prs[i].Mergeable = h.state, h.mergeable
	}
	switch args[0] + " " + args[1] {
	case "pr list":
		b, _ := json.Marshal(h.prs)
		return string(b), nil
	case "pr create":
		h.prs = append(h.prs, pullRequest{Number: len(h.prs) + 1, URL: "https://example.invalid/o/r/pull/1",
			HeadRefOid: sh(h.t, h.origin, "rev-parse", val("--head")), MergeStateStatus: h.state, Mergeable: h.mergeable})
		return "https://example.invalid/o/r/pull/1\n", nil
	case "pr view":
		b, _ := json.Marshal(h.prs[0])
		return string(b), nil
	case "pr merge":
		work := filepath.Join(h.t.TempDir(), "w")
		sh(h.t, filepath.Dir(work), "clone", "-q", h.origin, work)
		msg := val("--subject") + "\n\n" + val("--body")
		if slices.Contains(args, "--squash") {
			sh(h.t, work, "merge", "-q", "--squash", "origin/"+integ)
			sh(h.t, work, "commit", "-q", "-m", msg)
		} else {
			sh(h.t, work, "merge", "-q", "--no-ff", "-m", msg, "origin/"+integ)
		}
		sh(h.t, work, "push", "-q", "origin", "main")
		h.prs = nil
		return "", nil
	}
	h.t.Fatalf("unexpected gh %v", args)
	return "", nil
}

// prRepo makes a repository reachable as a hosted address (rewritten to the local origin) with an integration branch
// one commit ahead of main, and installs the fake platform.
func prRepo(t *testing.T) (*fakeHost, map[string]any, string) {
	isolate(t)
	origin, clone := newRepo(t)
	const addr = "https://example.invalid/o/r.git"
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+origin+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", addr)
	sh(t, clone, "checkout", "-q", "-b", integ)
	commit(t, clone, "i.txt", "i\n", "integration")
	sh(t, clone, "push", "-q", "origin", integ)
	h := &fakeHost{t: t, origin: origin, state: "CLEAN", mergeable: "MERGEABLE"}
	orig := ghRun
	ghRun = h.run
	t.Cleanup(func() { ghRun = orig })
	return h, map[string]any{"item": "itm_root", "step": "merge", "integration": integ, "repos": []string{addr}}, clone
}

func TestMergeViaPullRequest(t *testing.T) {
	h, in, _ := prRepo(t)
	r := mergeRun(t, in, "--flow-via", "pr", "--strategy", "squash").last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "how=trailer") || !strings.Contains(r.Evidence[0], "pull/1 merged") {
		t.Fatalf("opened and squashed: %+v", r)
	}
	if !slices.Equal(h.calls, []string{"pr list", "pr create", "pr view", "pr merge"}) {
		t.Fatalf("calls: %v", h.calls)
	}
	h.calls = nil
	if r := mergeRun(t, in, "--flow-via", "pr").last(t); r.Conclusion != "advance" || len(h.calls) != 0 {
		t.Fatalf("a repeated turn skips without the platform: %+v %v", r, h.calls)
	}
}

func TestMergeViaPullRequestReusesPendsAndConflicts(t *testing.T) {
	h, in, clone := prRepo(t)
	h.prs = []pullRequest{{Number: 7, URL: "https://example.invalid/o/r/pull/7", HeadRefOid: sh(t, h.origin, "rev-parse", integ)}}
	// BLOCKED: required checks or reviews missing; UNSTABLE: checks running or failing, which the platform would merge
	for _, state := range []string{"BLOCKED", "UNSTABLE"} {
		h.state = state
		r := mergeRun(t, in, "--flow-via", "pr").last(t)
		if r.Conclusion != "wait" || r.Progress.Progressed || !strings.Contains(r.Summary, "pull/7") ||
			slices.Contains(h.calls, "pr create") || slices.Contains(h.calls, "pr merge") {
			t.Fatalf("%s is not merged: %+v %v", state, r, h.calls)
		}
	}
	// the platform still shows an older head, with its stale DIRTY: wait for it to catch up, no conflict
	head := h.prs[0].HeadRefOid
	h.prs[0].HeadRefOid = sh(t, h.origin, "rev-parse", "main")
	h.state, h.mergeable = "DIRTY", "CONFLICTING"
	if r := mergeRun(t, in, "--flow-via", "pr").last(t); r.Conclusion != "wait" || len(r.Findings) != 0 || slices.Contains(h.calls, "pr merge") {
		t.Fatalf("stale head: %+v %v", r, h.calls)
	}
	h.prs[0].HeadRefOid, h.mergeable = head, "MERGEABLE"
	h.state = "CLEAN"
	if r := mergeRun(t, in, "--flow-via", "pr").last(t); r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "how=ancestor") || slices.Contains(h.calls, "pr create") {
		t.Fatalf("the open pull request is merged: %+v %v", r, h.calls)
	}

	commit(t, clone, "README", "integration\n", "integration edits README")
	sh(t, clone, "push", "-q", "origin", integ)
	sh(t, clone, "fetch", "-q", "origin")
	sh(t, clone, "checkout", "-q", "-b", "other", "origin/main")
	commit(t, clone, "README", "main\n", "main edits README")
	sh(t, clone, "push", "-q", "origin", "other:main")
	h.state, h.mergeable, h.calls = "DIRTY", "CONFLICTING", nil
	r := mergeRun(t, in, "--flow-via", "pr").last(t)
	if r.Conclusion != "again" || r.Findings[0].ID != conflictID([]string{"README"}, sh(t, h.origin, "rev-parse", "main")) || slices.Contains(h.calls, "pr merge") {
		t.Fatalf("conflict: %+v", r)
	}
	noTmpLeft(t)
}

func TestMergeViaPullRequestPlatformErrors(t *testing.T) {
	h, in, _ := prRepo(t)
	for msg, code := range map[string]int{
		"API rate limit exceeded": exitCapacity,
		"HTTP 429: Too Many Requests (https://api.example.invalid/graphql)": exitCapacity,
		"could not resolve host": exitUnreachable,
		"HTTP 502: Bad Gateway (https://api.example.invalid/graphql)":                                    exitUnreachable,
		"HTTP 503: Service Unavailable":                                                                  exitUnreachable,
		`Post "https://api.example.invalid/graphql": dial tcp: lookup api.example.invalid: no such host`: exitUnreachable,
		`Get "https://api.example.invalid/": net/http: TLS handshake timeout`:                            exitUnreachable,
		"read tcp 127.0.0.1:1->127.0.0.1:2: i/o timeout":                                                 exitUnreachable,
		"context deadline exceeded":                                                                      exitUnreachable,
		"write: broken pipe":                                                                             exitUnreachable,
		"unexpected EOF":                                                                                 exitUnreachable,
		"HTTP 403: forbidden":                                                                            exitUsage,
		"HTTP 422: Validation Failed":                                                                    exitUsage,
	} {
		h.err = errors.New(msg)
		if c := mergeRun(t, in, "--flow-via", "pr"); c.code != code {
			t.Fatalf("%s: exit %d, want %d", msg, c.code, code)
		}
	}
}

// A flow with a base branch: its first unit creates the integration branch from the base, its last merge goes into the
// base, and the default branch is never touched.
func TestMergeWithAFlowBaseBranch(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	sh(t, clone, "checkout", "-q", "-b", "feature/x")
	base := commit(t, clone, "x.txt", "x\n", "work on the base branch")
	sh(t, clone, "push", "-q", "origin", "feature/x")
	sh(t, clone, "checkout", "-q", "main")
	main := commit(t, clone, "m.txt", "m\n", "only on the default branch")
	sh(t, clone, "push", "-q", "origin", "main")
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u", "feature/x")
	unitHead := commit(t, clone, "u.txt", "u\n", "unit")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")

	unit := unitTurn(origin)
	unit["flow_base"], unit["base_branch"] = "feature/x", "feature/x"
	if r := mergeRun(t, unit).last(t); r.Conclusion != "advance" {
		t.Fatalf("unit: %+v", r)
	}
	sh(t, origin, "merge-base", "--is-ancestor", base, integ)
	if in := sh(t, origin, "branch", "--contains", main, "--format=%(refname:short)"); in != "main" {
		t.Fatalf("the default branch's own commit is in %q", in)
	}

	flow := map[string]any{"item": "itm_root", "step": "merge", "integration": integ, "flow_base": "feature/x", "repos": []string{origin}}
	if r := mergedRun(t, flow).last(t); r.Conclusion != "wait" {
		t.Fatalf("not in the base yet: %+v", r)
	}
	if r := mergeRun(t, flow).last(t); r.Conclusion != "advance" {
		t.Fatalf("flow: %+v", r)
	}
	sh(t, origin, "merge-base", "--is-ancestor", unitHead, "feature/x")
	if got := sh(t, origin, "rev-parse", "main"); got != main {
		t.Fatalf("the default branch moved to %s", got)
	}
}

// A flow over several repositories merges into each one's own base branch (turn-input.json v3); a repository without an
// entry is refused before anything is merged, never taken to the default branch.
func TestMergeWithBasesByRepository(t *testing.T) {
	isolate(t)
	heads, bases, repos := map[string]string{}, map[string]string{}, []string{}
	for i, base := range []string{"feature/x", ""} {
		origin, clone := newRepo(t)
		if base != "" {
			sh(t, clone, "push", "-q", "origin", "main:refs/heads/"+base)
		}
		sh(t, clone, "checkout", "-q", "-b", integ)
		heads[origin] = commit(t, clone, "u.txt", "u\n", "unit "+string(rune('a'+i)))
		sh(t, clone, "push", "-q", "origin", integ)
		bases[origin], repos = base, append(repos, origin)
	}
	flow := map[string]any{"item": "itm_root", "step": "merge", "integration": integ, "flow_base": "", "repos": repos, "flow_bases": map[string]string{repos[0]: "feature/x"}}
	if r := mergeRun(t, flow); r.code != exitUsage {
		t.Fatalf("a repository without an entry: exit %d", r.code)
	}
	before := sh(t, repos[0], "rev-parse", "main")
	flow["flow_bases"] = bases
	if r := mergeRun(t, flow).last(t); r.Conclusion != "advance" {
		t.Fatalf("flow: %+v", r)
	}
	sh(t, repos[0], "merge-base", "--is-ancestor", heads[repos[0]], "feature/x")
	sh(t, repos[1], "merge-base", "--is-ancestor", heads[repos[1]], "main")
	if got := sh(t, repos[0], "rev-parse", "main"); got != before {
		t.Fatalf("the default branch of a repository with a base branch moved to %s", got)
	}
}
