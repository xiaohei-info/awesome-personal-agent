package flow

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// mapRoles replaces the project's role mapping; the everyday executor is set, so a fallback would show.
func (e *env) mapRoles(proj string, roles map[string]string) {
	e.t.Helper()
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error { p.DefaultExecutor = "main"; return nil })
		return err
	})
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "role_executor": roles})
}

// legacy makes a flow one started before roles had to be mapped.
func (e *env) legacy(id string) {
	e.update(func(tx *store.Tx) error {
		e.writeItem(tx, id, func(it *domain.Item) {
			sp, _ := specOf(*it)
			sp.StrictRoles = false
			it.Spec, _ = withSpec(it.Spec, "flow", sp)
		})
		return nil
	})
}

var planUnitsRoles = map[string]string{"planner": "planner", "acceptor": "ops", "integrator": "impl", "implementer": "impl", "verifier": "rev", "reviewer": "rev2"}

func mapsWithout(m map[string]string, role string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if k != role {
			out[k] = v
		}
	}
	return out
}

// flow.start needs an executor that can run for every role of the playbook and of its unit playbook (Decision 163): the
// refusal names every role at fault and the item stays as it was, although an everyday executor is set.
func TestStartRequiresEveryRole(t *testing.T) {
	e, proj := deliveryEnv(t)
	for _, c := range []struct {
		name          string
		project, flow map[string]string
		down          string
		want          string // in the refusal; empty: the flow starts
	}{
		{name: "none mapped", want: "no executor is configured for: acceptor, implementer, integrator, planner, reviewer, verifier"},
		{name: "one unit role missing", project: mapsWithout(planUnitsRoles, "verifier"), want: "no executor is configured for: verifier"},
		{name: "an executor that cannot run", project: planUnitsRoles, down: "rev2", want: "no executor of role reviewer can run (rev2)"},
		{name: "project and start together", project: mapsWithout(planUnitsRoles, "verifier"), flow: map[string]string{"verifier": "rev"}},
		{name: "all at start", flow: planUnitsRoles},
	} {
		t.Run(c.name, func(t *testing.T) {
			e.mapRoles(proj, c.project)
			e.sp.down = map[string]bool{c.down: true}
			x := e.projectItem(proj, c.name)
			_, err := e.do(ownerID, "flow.start", map[string]any{"item": x, "playbook": "plan-units", "role_executor": c.flow})
			_, started := specOf(e.item(x))
			if c.want == "" {
				if err != nil || !started {
					t.Fatalf("not started: %v", err)
				}
				return
			}
			var de *domain.Error
			if !errors.As(err, &de) || (de.Reason == ReasonRoleUnbound) != (c.down == "") { // role_unbound only for a missing mapping
				t.Fatalf("reason of %v", err)
			}
			if exitOf(err) != domain.ExitConflict || started || !strings.HasSuffix(strings.SplitN(err.Error(), "its roles; ", 2)[1], c.want) {
				t.Fatalf("started %v, err %v, want %q", started, err, c.want)
			}
		})
	}
}

// A mapping removed after the start: the unit's turn hands the unit back with role_unbound instead of going to the
// everyday executor, and "change the executor" runs it. A flow started before Decision 163 goes on as it did.
func TestUnitRoleUnmappedAfterTheStart(t *testing.T) {
	for _, old := range []bool{false, true} {
		e, proj := deliveryEnv(t)
		e.mapRoles(proj, planUnitsRoles)
		y := e.projectItem(proj, "y")
		e.startPlaybook(y, "plan-units")
		if old {
			e.legacy(y)
		}
		e.mapRoles(proj, mapsWithout(planUnitsRoles, "implementer"))
		e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema"}})})
		u := e.unitItem(y, "u1")
		if old {
			if got := e.current(u); got.Executor != "main" {
				t.Fatalf("a flow started before: unit turn %+v, want it on the everyday executor", got)
			}
			continue
		}
		it := e.item(u)
		if it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed || it.Ask.Params["reason"] != ReasonRoleUnbound || it.Ask.Params["role"] != "implementer" ||
			slices.Contains(e.startedOn(), "main") {
			t.Fatalf("not handed back: %s %+v, started on %v", it.Phase, it.Ask, e.startedOn())
		}
		e.must(ownerID, "decision.answer", map[string]any{"id": u, "choice": "change_executor", "text": "impl"})
		e.sync()
		if got := e.current(u); got.Step != "implement" || got.Executor != "impl" {
			t.Fatalf("after change_executor: %+v", got)
		}
	}
}

// The release the train starts has roles of its own (deployer): unmapped, it is handed back, unless a member was started
// before Decision 163.
func TestReleaseRoleUnmapped(t *testing.T) {
	for _, old := range []bool{false, true} {
		e, proj := deliveryEnv(t)
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		e.boarded(x)
		if old {
			e.legacy(x)
		}
		e.mapRoles(proj, map[string]string{"implementer": "impl", "reviewer": "rev"})
		e.tick(30 * time.Minute)
		rs := e.releases(proj)
		if len(rs) != 1 {
			t.Fatalf("releases %v", rs)
		}
		ask := e.item(rs[0]).Ask
		if unbound := ask != nil && ask.Params["reason"] == ReasonRoleUnbound && ask.Params["role"] == "deployer"; unbound == old || e.spec(rs[0]).StrictRoles == old {
			t.Fatalf("member started before %v: strict %v, ask %+v", old, e.spec(rs[0]).StrictRoles, ask)
		}
		if old && !slices.Contains(e.startedOn(), "main") { // the old fallback still runs the release
			t.Fatalf("release of an old flow did not run: %+v, started on %v", ask, e.startedOn())
		}
	}
}
