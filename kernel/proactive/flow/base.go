package flow

import (
	"context"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ResolveBase checks the base branch asked for a flow on item and returns the value spec.flow.base keeps (§7.3): the
// branch must exist in the project's repository, and the default branch is the empty value. One value serves one
// repository, so the project must have exactly one. The lookup runs a program: call it before flow.start, not inside.
func (s *Service) ResolveBase(ctx context.Context, item, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", nil
	}
	var repos []domain.Repo
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if err != nil || it.Project == "" {
			return err
		}
		p, err := projects.Get(tx, it.Project)
		repos = p.Repos
		return err
	}); err != nil {
		return "", err
	}
	if len(repos) != 1 || s.o.Branch == nil {
		return "", conflict("a base branch needs an item whose project has exactly one repository", "start the flow without a base branch, or register the project's repository first")
	}
	exists, isDefault, err := s.o.Branch(ctx, repos[0].Remote, branch)
	switch {
	case err != nil:
		return "", conflict("cannot look up base branch "+branch+" in "+repos[0].Remote+": "+err.Error(), "check that the APA host can read the repository, then retry")
	case !exists:
		return "", conflict("base branch "+branch+" does not exist in "+repos[0].Remote, "push the branch first, or name an existing one")
	case isDefault:
		return "", nil
	}
	return branch, nil
}

// turnBase is the branch a turn's working directory starts from ({base_branch}): the integration branch for a unit of a
// flow that has one, else the flow's base branch. The first merged unit creates the integration branch, and an executor
// that does not find the branch it is given falls back to the default branch; so with a base branch, units start from
// that until a unit of the flow is done.
func turnBase(tx *store.Tx, sp Spec) (string, error) {
	if sp.Origin != OriginUnit || sp.Integration == "" {
		return sp.Base, nil
	}
	if sp.Base == "" {
		return sp.Integration, nil
	}
	us, err := items.UnitsOf(tx, sp.ParentFlow)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(us, func(u domain.Item) bool { return u.Phase == domain.PhaseDone }) {
		return sp.Integration, nil
	}
	return sp.Base, nil
}
