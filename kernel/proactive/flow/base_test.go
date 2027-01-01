package flow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const (
	baseRepoA = "https://git.example/o/server.git"
	baseRepoB = "https://git.example/o/web.git"
	baseRepoC = "https://git.example/o/docs.git"
)

// A flow over several repositories (§7.3): each takes its own base branch, or the one the start names for it. The flow's
// own turns get every repository's base branch, and a unit's turn the one of its repository, until a unit of that same
// repository is done and has created the integration branch there.
func TestFlowBasesByRepository(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoA, "base": "feature/a"})
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoB, "base": "feature/old"})
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoC})
	y := e.projectItem(proj, "orders v2")
	e.must(ownerID, "flow.start", map[string]any{"item": y, "playbook": "plan-units", "bases": map[string]string{"git@git.example:o/web.git": "temp/b"}})
	e.sync()
	e.must(ownerID, "project.repo.update", map[string]any{"id": proj, "remote": baseRepoA, "base": "feature/later"}) // not this flow's

	want := map[string]string{baseRepoA: "feature/a", baseRepoB: "temp/b"}
	if sp := e.spec(y); sp.Base != "" || !maps.Equal(sp.Bases, want) {
		t.Fatalf("spec base %q bases %v", sp.Base, sp.Bases)
	}
	all := map[string]string{baseRepoA: "feature/a", baseRepoB: "temp/b", baseRepoC: ""}
	checkFlowTurn := func() {
		t.Helper()
		start, in := e.turnStartOf(y)
		var bases map[string]string
		_ = json.Unmarshal(in["flow_bases"], &bases)
		if string(in["v"]) != "3" || string(in["flow_base"]) != `""` || !maps.Equal(bases, all) {
			t.Fatalf("flow turn input %s", start.TurnInput)
		}
		if start.Base != "" || start.FlowBase(baseRepoA) != "feature/a" || start.FlowBase(baseRepoB) != "temp/b" || start.FlowBase(baseRepoC) != "" {
			t.Fatalf("flow turn bases: %q, by repository %q %q %q", start.Base, start.FlowBase(baseRepoA), start.FlowBase(baseRepoB), start.FlowBase(baseRepoC))
		}
		brief := e.item(start.Turn).Body
		for _, l := range []string{"- " + baseRepoA + ": feature/a\n", "- " + baseRepoB + ": temp/b\n", "- " + baseRepoC + ": "} {
			if !strings.Contains(brief, l) {
				t.Fatalf("the brief lacks %q:\n%s", l, brief)
			}
		}
	}
	checkFlowTurn()
	// A turn on another host reads the same in its validation context.
	sp, it := e.spec(y), e.item(y)
	e.update(func(tx *store.Tx) error {
		vc, err := e.f.validationContext(tx, it, sp, Facts{Repos: []string{baseRepoA, baseRepoB, baseRepoC}}, sp.State.Turn, nil, nil, nil)
		if err != nil || !maps.Equal(vc.FlowBases, all) || vc.Integration != IntegrationBranch(y) {
			t.Errorf("validation context: bases %v integration %q (%v)", vc.FlowBases, vc.Integration, err)
		}
		return nil
	})

	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{
		{ID: "a1", Title: "schema", Repo: baseRepoA}, {ID: "a2", Title: "api", Repo: baseRepoA, Deps: []string{"a1"}},
		{ID: "b1", Title: "page", Repo: baseRepoB, Deps: []string{"a1"}}, {ID: "b2", Title: "form", Repo: baseRepoB, Deps: []string{"b1"}},
		{ID: "c1", Title: "docs", Repo: baseRepoC, Deps: []string{"a1"}},
	})})
	checkUnit := func(id, base, flowBase, v string) {
		t.Helper()
		start, in := e.turnStartOf(e.unit(y, id).Item)
		if got := cmp.Or(start.Base, start.FlowBase(start.Repo)); got != base || string(in["flow_base"]) != `"`+flowBase+`"` || string(in["v"]) != v || in["flow_bases"] != nil {
			t.Fatalf("unit %s: base %q, want %q; input %s", id, got, base, start.TurnInput)
		}
		if brief := e.item(start.Turn).Body; flowBase != "" && !strings.Contains(brief, flowBase) {
			t.Fatalf("unit %s: the brief does not name %s:\n%s", id, flowBase, brief)
		}
	}
	finish := func(id string) {
		t.Helper()
		for _, step := range []string{"implement", "verify", "review", "integrate"} {
			e.play(e.unit(y, id).Item, step, Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
		}
	}
	integration := IntegrationBranch(y)
	checkUnit("a1", "feature/a", "feature/a", "2")
	finish("a1")
	checkUnit("a2", integration, "feature/a", "2")
	checkUnit("b1", "temp/b", "temp/b", "2") // nothing is merged in this repository yet
	checkUnit("c1", integration, "", "1")
	finish("b1")
	checkUnit("b2", integration, "temp/b", "2")
	for _, id := range []string{"a2", "b2", "c1"} {
		finish(id)
	}
	checkFlowTurn() // the acceptance turn
}

// A coordinator's turns over several repositories are told each one's base branch too.
func TestCoordinatorTurnListsTheBases(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoA, "base": "feature/a"})
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoB})
	y := e.projectItem(proj, "tidy up")
	e.must(ownerID, "flow.start", map[string]any{"item": y, "coordinator": "planner", "until": "tidy"})
	e.sync()
	start, in := e.turnStartOf(y)
	var bases map[string]string
	_ = json.Unmarshal(in["flow_bases"], &bases)
	if brief := e.item(start.Turn).Body; !maps.Equal(bases, map[string]string{baseRepoA: "feature/a", baseRepoB: ""}) || !strings.Contains(brief, "- "+baseRepoA+": feature/a\n") {
		t.Fatalf("input %s\nbrief %s", start.TurnInput, brief)
	}
}

// A start that names no base branch takes the repository's own, also when no caller looked it up (a rule's start_flow).
func TestFlowTakesTheBaseOfTheOnlyRepository(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoA, "base": "feature/a"})
	for _, c := range []struct {
		in   map[string]any
		want string
	}{{nil, "feature/a"}, {map[string]any{"base": "feature/x"}, "feature/x"}, {map[string]any{"bases": map[string]string{"o/server": ""}}, ""}} {
		y := e.projectItem(proj, "change")
		in := map[string]any{"item": y, "playbook": "change-delivery"}
		maps.Copy(in, c.in)
		e.must(ownerID, "flow.start", in)
		if sp := e.spec(y); sp.Base != c.want || sp.Bases != nil {
			t.Errorf("%v: base %q bases %v, want %q", c.in, sp.Base, sp.Bases, c.want)
		}
	}
}

func TestResolveBases(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": baseRepoA, "base": "feature/a"})
	one := e.projectItem(proj, "one repository")
	var two struct{ ID string }
	_ = json.Unmarshal(e.must(ownerID, "project.create", map[string]any{"name": "two"}), &two)
	e.must(ownerID, "project.repo.add", map[string]any{"id": two.ID, "remote": baseRepoB, "base": "temp/b"})
	e.must(ownerID, "project.repo.add", map[string]any{"id": two.ID, "remote": baseRepoC})
	several := e.projectItem(two.ID, "several repositories")

	var left []string
	e.f.o.OnError = func(err error) { left = append(left, err.Error()) }
	e.f.o.Branch = func(_ context.Context, repo, branch string) (bool, bool, error) {
		switch branch {
		case "unreadable":
			return false, false, fmt.Errorf("%w: could not resolve host", ErrRemoteUnreadable)
		case "broken":
			return false, false, errors.New("reader: config.repo")
		}
		return branch != "gone", branch == "main", nil
	}
	type m = map[string]string
	for _, c := range []struct {
		name, item, base string
		bases            m
		want             m
		refused          string
	}{
		{"the repository's own", one, "", nil, m{baseRepoA: "feature/a"}, ""},
		{"named for the only repository", one, "feature/x", nil, m{baseRepoA: "feature/x"}, ""},
		{"the default branch is the empty value", one, "main", nil, m{baseRepoA: ""}, ""},
		{"a branch the remote lacks", one, "gone", nil, nil, "does not exist"},
		{"a remote this host cannot read", one, "unreadable", nil, m{baseRepoA: "unreadable"}, ""},
		{"a lookup that failed otherwise", one, "broken", nil, nil, "cannot look up"},
		{"not a branch name", one, "a b", nil, nil, "not a branch name"},
		{"by repository, over its own", several, "", m{"o/web": "feature/y", baseRepoC: "feature/z"}, m{baseRepoB: "feature/y", baseRepoC: "feature/z"}, ""},
		{"the rest keep theirs", several, "", m{baseRepoC: "unreadable"}, m{baseRepoB: "temp/b", baseRepoC: "unreadable"}, ""},
		{"no repository named for several", several, "feature/x", nil, nil, baseRepoC},
		{"a repository of another project", several, "", m{baseRepoA: "feature/x"}, nil, "not a repository"},
		{"one repository twice", several, "", m{"o/web": "x", baseRepoB: "y"}, nil, "twice"},
		{"both forms", one, "x", m{baseRepoA: "y"}, nil, "not both"},
	} {
		left = nil
		got, err := e.f.ResolveBases(context.Background(), c.item, c.base, c.bases)
		if c.refused != "" {
			var de *domain.Error
			if !errors.As(err, &de) || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: %v, want a refusal with %q", c.name, err, c.refused)
			}
			continue
		}
		if err != nil || !maps.Equal(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.want)
		}
		if unread := strings.Contains(fmt.Sprint(c.want), "unreadable"); unread != (len(left) == 1) {
			t.Errorf("%s: left for the executor: %v", c.name, left)
		}
	}
}
