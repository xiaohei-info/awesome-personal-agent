package main

import (
	"strings"
	"testing"
)

func mergedRun(t *testing.T, in map[string]any) cli {
	return runCLI("merged", "--input", writeInput(t, in), "--block", "0")
}

func unitTurn(origin string) map[string]any {
	return map[string]any{"item": "itm_u", "step": "integrate", "repo": origin, "integration": "apa/itm_root-integration",
		"unit": map[string]any{"id": "u", "repo": origin}}
}

// unitBranches pushes the integration branch and a unit branch with one commit on it.
func unitBranches(t *testing.T, clone string) (unitHead string) {
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_root-integration", "main")
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_u")
	unitHead = commit(t, clone, "u.txt", "u\n", "unit")
	sh(t, clone, "push", "-q", "origin", "apa/itm_u")
	return unitHead
}

func TestMergedByAncestry(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	unitHead := unitBranches(t, clone)
	if r := mergedRun(t, unitTurn(origin)).last(t); r.Conclusion != "wait" {
		t.Fatalf("not merged yet is pending: %+v", r)
	}
	sh(t, clone, "checkout", "-q", "apa/itm_root-integration")
	sh(t, clone, "merge", "-q", "--no-ff", "-m", "merge", "apa/itm_u")
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	r := mergedRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "how=ancestor") || !strings.Contains(r.Verification, "@"+unitHead) {
		t.Fatalf("merged: %+v", r)
	}
}

func TestMergedBySquashTrailer(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	unitHead := unitBranches(t, clone)
	sh(t, clone, "checkout", "-q", "apa/itm_root-integration")
	sh(t, clone, "merge", "-q", "--squash", "apa/itm_u")
	sh(t, clone, "commit", "-q", "-m", "unit u\n\nAPA-Merged-Branch: apa/itm_u\nAPA-Merged-Head: 1111111111111111111111111111111111111111")
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	if r := mergedRun(t, unitTurn(origin)).last(t); r.Conclusion != "wait" {
		t.Fatalf("a squash of another head does not count: %+v", r)
	}
	sh(t, clone, "commit", "-q", "--allow-empty", "-m", "unit u again\n\nAPA-Merged-Branch: apa/itm_u\nAPA-Merged-Head: "+unitHead)
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	r := mergedRun(t, unitTurn(origin)).last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Evidence[0], "how=trailer") {
		t.Fatalf("squash with trailers: %+v", r)
	}
	sh(t, clone, "push", "-q", "origin", "--delete", "apa/itm_u")
	if r := mergedRun(t, unitTurn(origin)).last(t); r.Conclusion != "advance" {
		t.Fatalf("source branch deleted after its squash: %+v", r)
	}
}

func TestMergedFlowTurnChecksEveryRepository(t *testing.T) {
	isolate(t)
	originA, cloneA := newRepo(t)
	originB, cloneB := newRepo(t)
	for _, c := range []string{cloneA, cloneB} {
		sh(t, c, "checkout", "-q", "-b", "apa/itm_root-integration")
		commit(t, c, "i.txt", "i\n", "integration")
		sh(t, c, "push", "-q", "origin", "apa/itm_root-integration")
	}
	sh(t, cloneA, "push", "-q", "origin", "apa/itm_root-integration:main") // only A is merged into its default branch
	in := map[string]any{"item": "itm_root", "step": "merge", "integration": "apa/itm_root-integration", "repos": []string{originA, originB}}
	r := mergedRun(t, in).last(t)
	if r.Conclusion != "wait" || !strings.Contains(r.Summary, originB) {
		t.Fatalf("one repository not merged: %+v", r)
	}
	sh(t, cloneB, "push", "-q", "origin", "apa/itm_root-integration:main")
	if r := mergedRun(t, in).last(t); r.Conclusion != "advance" || len(r.Evidence) != 2 {
		t.Fatalf("both merged (the mirror is fetched again): %+v", r)
	}
}

func TestIsIntegrationBranch(t *testing.T) {
	for b, want := range map[string]bool{"apa/itm_root-integration": true, "apa/-integration": false, "main": false,
		"apa/itm_u": false, "feature/x-integration": false} {
		if isIntegrationBranch(b) != want {
			t.Errorf("%s: want %v", b, want)
		}
	}
}

// Another worker creating the integration branch between our fetch and push loses us the push, not the merge.
func TestCreateIntegrationLosesTheRace(t *testing.T) {
	isolate(t)
	origin, clone := newRepo(t)
	dir, unlock, err := mirror(origin)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	sh(t, clone, "checkout", "-q", "-b", "apa/itm_root-integration")
	theirs := commit(t, clone, "i.txt", "first unit\n", "the other worker's integration")
	sh(t, clone, "push", "-q", "origin", "apa/itm_root-integration")
	got, err := createIntegration(dir, origin, "apa/itm_root-integration", "")
	if err != nil || got != theirs || sh(t, origin, "rev-parse", "apa/itm_root-integration") != theirs {
		t.Fatalf("got %s (%v), want the concurrently created %s", got, err, theirs)
	}
	sh(t, clone, "push", "-q", "origin", "--delete", "apa/itm_root-integration")
	if err := refresh(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := createIntegration(dir, origin, "apa/itm_root-integration", ""); err != nil || got != sh(t, origin, "rev-parse", "main") {
		t.Fatalf("created from the default branch: %s %v", got, err)
	}
}

func TestMergedEmptyRepository(t *testing.T) {
	isolate(t)
	origin := t.TempDir() + "/empty.git"
	sh(t, "/", "init", "-q", "--bare", "-b", "main", origin)
	for _, in := range []map[string]any{unitTurn(origin), {"item": "itm_root", "integration": integ, "repos": []string{origin}}} {
		if c := mergedRun(t, in); c.code != exitUsage || !strings.Contains(c.err, "is empty") {
			t.Fatalf("empty repository: exit %d %q", c.code, c.err)
		}
	}
}

func TestMergedCannotVerifyMissingObjects(t *testing.T) {
	isolate(t)
	origin, _ := newRepo(t)
	if c := mergedRun(t, unitTurn(origin)); c.code != exitUsage {
		t.Fatalf("missing branches: exit %d", c.code)
	}
	if c := mergedRun(t, map[string]any{"item": "itm_root", "repos": []string{origin}}); c.code != exitUsage {
		t.Fatalf("flow turn without integration: exit %d", c.code)
	}
}
