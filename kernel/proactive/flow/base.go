package flow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ErrRemoteUnreadable is what Options.Branch wraps when this host cannot read the remote at all (no network path, no
// access): whether the branch exists is then unknown, which is not the same as a branch that is not there.
var ErrRemoteUnreadable = errors.New("the remote cannot be read from the APA host")

// BaseOf is the flow's base branch in repository repo, empty for the repository's default branch.
func (sp Spec) BaseOf(repo string) string {
	for r, b := range sp.Bases {
		if projects.SameRepo(r, repo) {
			return b
		}
	}
	return sp.Base
}

// hasBase reports whether the flow works on a branch other than the default one in any of its repositories.
func (sp Spec) hasBase() bool { return sp.Base != "" || len(sp.Bases) > 0 }

// basesOf is the flow's base branch in each of repos, empty for the default branch; nil when it has the default branch
// everywhere.
func (sp Spec) basesOf(repos []string) map[string]string {
	if !sp.hasBase() {
		return nil
	}
	out := make(map[string]string, len(repos))
	for _, r := range repos {
		out[r] = sp.BaseOf(r)
	}
	return out
}

// setBases fixes the base branches chosen (chooseBases) in the spec: Base for a project with one repository, Bases for
// one with several.
func (sp *Spec) setBases(repos []domain.Repo, chosen map[string]string) {
	if len(repos) == 1 {
		sp.Base = chosen[repos[0].Remote]
		return
	}
	for r, b := range chosen {
		if b != "" {
			if sp.Bases == nil {
				sp.Bases = map[string]string{}
			}
			sp.Bases[r] = b
		}
	}
}

// chooseBases is the base branch of a flow in each repository of its project, by registered remote: what the start
// names (base for the only repository, bases by repository; an empty branch is the default one), else the repository's own
// base branch. A repository with neither is left out.
func chooseBases(repos []domain.Repo, base string, bases map[string]string) (map[string]string, error) {
	registered := make([]string, len(repos))
	out := map[string]string{}
	for i, r := range repos {
		registered[i] = r.Remote
		if r.Base != "" {
			out[r.Remote] = r.Base
		}
	}
	if base = strings.TrimSpace(base); base != "" {
		if len(bases) > 0 {
			return nil, invalid("give base or bases, not both")
		}
		if len(repos) != 1 {
			return nil, conflict("a base branch without a repository needs an item whose project has exactly one repository (registered: "+strings.Join(registered, ", ")+")",
				"name the repository of each base branch: --base <repo>=<branch>")
		}
		bases = map[string]string{repos[0].Remote: base}
	}
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(bases)) {
		_, r, ok := projects.Find([]domain.Project{{Repos: repos}}, repo)
		if !ok {
			return nil, conflict("base branch for "+strconv.Quote(repo)+": not a repository of the item's project (registered: "+strings.Join(registered, ", ")+")",
				"name a registered repository, or register it first")
		}
		if named[r.Remote] {
			return nil, invalid("bases names " + r.Remote + " twice")
		}
		named[r.Remote] = true
		b := strings.TrimSpace(bases[repo])
		if b != "" && !domain.ValidBranch(b) {
			return nil, invalid("base branch " + strconv.Quote(b) + " is not a branch name")
		}
		out[r.Remote] = b
	}
	return out, nil
}

// ResolveBases settles the base branches of a flow about to start on item (§7.3), as flow.start takes them in bases:
// those chooseBases picks, each looked up in its repository. A branch the remote does not have refuses the start, and the
// default branch becomes the empty value. A remote this host cannot read does not refuse: the branch is kept as named
// and the executor, which can read it, checks it when it prepares the working directory. The lookup runs a program: call
// this before flow.start, not inside.
func (s *Service) ResolveBases(ctx context.Context, item, base string, bases map[string]string) (map[string]string, error) {
	var repos []domain.Repo
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if err != nil {
			return err
		}
		p, err := projectOf(tx, it)
		if p != nil {
			repos = p.Repos
		}
		return err
	}); err != nil {
		return nil, err
	}
	out, err := chooseBases(repos, base, bases)
	if err != nil {
		return nil, err
	}
	for _, remote := range slices.Sorted(maps.Keys(out)) {
		branch := out[remote]
		if branch == "" {
			continue
		}
		exists, isDefault, err := s.o.Branch(ctx, remote, branch)
		switch {
		case errors.Is(err, ErrRemoteUnreadable):
			s.fail(fmt.Errorf("base branch %s of %s is left for the executor to check: %w", branch, remote, err))
		case err != nil:
			return nil, conflict("cannot look up base branch "+branch+" in "+remote+": "+err.Error(), "fix what the message names, then retry")
		case !exists:
			return nil, conflict("base branch "+branch+" does not exist in "+remote,
				"push the branch first, name an existing one with --base, or change the repository's base branch in the project (apa project repos update)")
		case isDefault:
			out[remote] = ""
		}
	}
	return out, nil
}

// turnBase is the branch a turn of a flow starts from in repo when it is not the flow's base branch there: the
// integration branch, for a unit of a flow that has one. The first unit merged in a repository creates the integration
// branch there, so with a base branch the units of a repository start from that until one of them is done. Without one the
// integration branch is named from the start: an executor that does not find it starts from the default branch, which is
// then the right one.
func turnBase(tx *store.Tx, sp Spec, repo string) (string, error) {
	if sp.Origin != OriginUnit || sp.Integration == "" {
		return "", nil
	}
	if sp.BaseOf(repo) == "" {
		return sp.Integration, nil
	}
	us, err := items.UnitsOf(tx, sp.ParentFlow)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(us, func(u domain.Item) bool {
		spec, _ := unitSpecOf(u)
		return u.Phase == domain.PhaseDone && (spec.Repo == repo || projects.SameRepo(spec.Repo, repo))
	}) {
		return sp.Integration, nil
	}
	return "", nil
}
