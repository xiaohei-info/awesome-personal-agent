package flow

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// flow.start role_executor (§6.17): a role the start names is played by that executor from the first turn, ahead of the
// project's pool; the roles it does not name keep the project's mapping, and without it the start is unchanged.
func TestStartRoleExecutorOverridesThePool(t *testing.T) {
	e := setup(t)
	proj := e.poolProject("impl", "impl2", "impl3") // an idle pool would take impl
	x := e.projectItem(proj, "x")
	e.must(ownerID, "flow.start", map[string]any{"item": x, "playbook": "change-delivery", "role_executor": map[string]string{"implementer": " impl3 "}})
	e.sync()
	if sp := e.spec(x); len(sp.RoleExecutor) != 1 || len(sp.RoleExecutor["implementer"].Executors()) != 1 || sp.RoleExecutor["implementer"].Executors()[0] != "impl3" {
		t.Fatalf("role_executor %v", sp.RoleExecutor)
	}
	if got := e.current(x); got.Role != "implementer" || got.Executor != "impl3" || len(e.sp.starts) != 1 || e.sp.starts[0].Executor != "impl3" {
		t.Fatalf("first turn %+v, starts %v", got, e.startedOn())
	}
	// Unchanged without the override: the pool decides and nothing is written on the spec.
	y := e.projectItem(proj, "y")
	e.startPlaybook(y, "change-delivery")
	if got := e.current(y); got.Executor != "impl" || e.spec(y).RoleExecutor != nil {
		t.Fatalf("no override: turn %+v, role_executor %v", got, e.spec(y).RoleExecutor)
	}
}

// A start whose role_executor names a role the playbook does not have, an executor that is not listed or not allowed in
// the project, or no playbook at all is refused and the item does not become a flow.
func TestStartRoleExecutorRefusals(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "executor.put", map[string]any{"id": "impl2", "kind": "external-cli"})
	for _, c := range []struct {
		name string
		in   map[string]any
		exit int
	}{
		{"unknown role", map[string]any{"playbook": "change-delivery", "role_executor": map[string]string{"gardener": "impl"}}, domain.ExitUsage},
		{"blank executor", map[string]any{"playbook": "change-delivery", "role_executor": map[string]string{"implementer": " "}}, domain.ExitUsage},
		{"not a playbook flow", map[string]any{"coordinator": "main", "until": "done", "role_executor": map[string]string{"implementer": "impl"}}, domain.ExitUsage},
		{"executor not listed", map[string]any{"playbook": "change-delivery", "role_executor": map[string]string{"implementer": "ghost"}}, domain.ExitConflict},
		{"executor not allowed", map[string]any{"playbook": "change-delivery", "role_executor": map[string]string{"implementer": "impl2"}}, domain.ExitExecutorNotAllowed},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "executor not allowed" { // last: it restricts the project
				e.must(ownerID, "project.allowed_executors.set", map[string]any{"id": proj, "executors": []string{"impl", "rev", "planner", "ops", "main"}})
			}
			x := e.projectItem(proj, c.name)
			c.in["item"] = x
			if _, err := e.do(ownerID, "flow.start", c.in); exitOf(err) != c.exit {
				t.Fatalf("exit %d, want %d (%v)", exitOf(err), c.exit, err)
			}
			if _, ok := specOf(e.item(x)); ok {
				t.Fatal("the item became a flow")
			}
		})
	}
}

// flow.start role_executor accepts multi-executor pools and balances/fails over across them just like project pools.
func TestStartRoleExecutorPoolAndFailover(t *testing.T) {
	e := setup(t)
	proj := e.poolProject("impl", "impl2", "impl3")
	x := e.projectItem(proj, "pool-flow")
	e.must(ownerID, "flow.start", map[string]any{
		"item":          x,
		"playbook":      "change-delivery",
		"role_executor": map[string]any{"implementer": []string{"impl2", "impl3"}},
	})
	e.sync()
	if got := e.spec(x).RoleExecutor["implementer"].Executors(); len(got) != 2 || got[0] != "impl2" || got[1] != "impl3" {
		t.Fatalf("role_executor pool = %v", got)
	}
	t1 := e.current(x)
	if t1.Executor != "impl2" {
		t.Fatalf("first turn on %q, want impl2", t1.Executor)
	}
	// A transient run failure fails over to the next executor in the flow's pool.
	if err := e.f.Step(bg, x, []Signal{{Kind: SigRunEnded, Ref: t1.ID, Detail: map[string]string{"outcome": OutcomeTransient}}}); err != nil {
		t.Fatal(err)
	}
	if t2 := e.current(x); t2.Executor != "impl3" {
		t.Fatalf("failover turn on %q, want impl3", t2.Executor)
	}
}

// flow.start role_executor accepts roles declared by child playbooks reachable via expand/subflow (e.g. unit-delivery
// under doc-plan) so callers can bind parent and unit roles in one start command.
func TestStartRoleExecutorAcceptsChildPlaybookRoles(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "doc-plan-child-roles")
	e.must(ownerID, "flow.start", map[string]any{
		"item":     x,
		"playbook": "doc-plan",
		"role_executor": map[string]any{
			"planner":       "planner",
			"plan_reviewer": "rev",
			"implementer":   []string{"impl"},
			"reviewer":      "rev",
		},
	})
	sp := e.spec(x)
	if ex := sp.RoleExecutor["implementer"].Executors(); len(ex) != 1 || ex[0] != "impl" {
		t.Fatalf("child role implementer not persisted: %v", sp.RoleExecutor)
	}
	if ex := sp.RoleExecutor["reviewer"].Executors(); len(ex) != 1 || ex[0] != "rev" {
		t.Fatalf("child role reviewer not persisted: %v", sp.RoleExecutor)
	}
}

// Out-of-range budget values report the valid [lo, hi] bounds.
func TestStartBudgetOutOfRangeShowsBounds(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "bad-budget")
	_, err := e.do(ownerID, "flow.start", map[string]any{
		"item":     x,
		"playbook": "change-delivery",
		"budget":   map[string]any{"max_turns": MaxTurnsCap + 20},
	})
	if exitOf(err) != domain.ExitUsage {
		t.Fatalf("exit %d, want %d (%v)", exitOf(err), domain.ExitUsage, err)
	}
	if err == nil || !containsAll(err.Error(), "budget.max_turns", "120", "[1, 100]") {
		t.Fatalf("error %q should include valid range [1, 100]", err)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
