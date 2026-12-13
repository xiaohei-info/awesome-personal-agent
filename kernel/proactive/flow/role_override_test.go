package flow

import (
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
	if sp := e.spec(x); len(sp.RoleExecutor) != 1 || sp.RoleExecutor["implementer"] != "impl3" {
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
