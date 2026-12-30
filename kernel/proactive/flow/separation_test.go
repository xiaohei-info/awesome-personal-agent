package flow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// distinct declares distinct_from on a role of a built-in playbook for this env's flows (the pack is loaded per env).
func (e *env) distinct(playbook, role string, from ...string) {
	e.t.Helper()
	pk, _ := e.f.o.Packs.Get(Pack)
	pb, ok := pk.Playbook(playbook)
	if !ok {
		e.t.Fatalf("no playbook %s", playbook)
	}
	r := pb.Roles[role]
	r.DistinctFrom = from
	pb.Roles[role] = r
}

// reviewProject is the Case 2A project with the reviewer role played by pool (an executor id or a list of them).
func (e *env) reviewProject(pool any) string {
	proj := e.deliveryProject()
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"implementer": "impl", "reviewer": pool, "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops", "integrator": "impl"},
		"small_change":  map[string]any{"core_paths": []string{"kernel/orders/**"}}})
	return proj
}

func separationAsk(t *testing.T, it domain.Item, role, excluded string) {
	t.Helper()
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed || it.Ask.Params["reason"] != ReasonSeparationUnavailable ||
		it.Ask.Params["role"] != role || it.Ask.Params["excluded"] != excluded {
		t.Fatalf("not handed back with separation_unavailable{%s, %s}: %s %+v", role, excluded, it.Phase, it.Ask)
	}
}

// G4 (§7.3): a role's pool leaves out the executors that played a role it is distinct_from in the flow, whatever their
// order or load, and each started turn records its executor under its role.
func TestSeparationPassesOverExcludedExecutors(t *testing.T) {
	e := setup(t)
	e.distinct("change-delivery", "reviewer", "implementer")
	x := e.projectItem(e.reviewProject([]string{"impl", "rev"}), "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	if got := e.current(x); got.Step != "review" || got.Executor != "rev" {
		t.Fatalf("review turn %+v, want it on rev (impl implemented)", got)
	}
	if a := e.spec(x).State.Actors; fmt.Sprint(a["implementer"], a["reviewer"]) != "[impl] [rev]" {
		t.Fatalf("actors %v", a)
	}
}

// Every way a turn of the role starts is filtered the same way: with no executor left the flow is handed back with
// flow_step_failed{separation_unavailable, role, excluded}, no turn starts, and the owner's "change the executor" to an
// excluded executor is handed back again while one outside the excluded set runs the step.
func TestSeparationUnavailableHandsBack(t *testing.T) {
	for name, pool := range map[string]any{"pool of excluded executors": []string{"impl"}, "single excluded executor": "impl"} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.distinct("change-delivery", "reviewer", "implementer")
			x := e.projectItem(e.reviewProject(pool), "x")
			e.startPlaybook(x, "change-delivery")
			e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
			separationAsk(t, e.item(x), "reviewer", "impl")
			if got := e.startedOn(); len(got) != 1 {
				t.Fatalf("turns started on %v, want only the implement turn", got)
			}
			e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "change_executor", "text": "impl"})
			e.sync()
			separationAsk(t, e.item(x), "reviewer", "impl")
			e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "change_executor", "text": "rev"})
			e.sync()
			if got := e.current(x); got.Step != "review" || got.Executor != "rev" {
				t.Fatalf("review turn %+v, want it on rev", got)
			}
		})
	}
}

// Failover never moves a turn to an excluded executor: with the only other executor of the pool excluded, a failed
// review is handed back (flow_run_failed) instead of running on the implementer.
func TestSeparationFailoverSkipsExcluded(t *testing.T) {
	e := setup(t)
	e.distinct("change-delivery", "reviewer", "implementer")
	x := e.projectItem(e.reviewProject([]string{"rev", "impl"}), "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	e.endRun(x, OutcomeFailed)
	if got := fmt.Sprint(e.startedOn()); got != "[impl rev]" {
		t.Fatalf("turns started on %s, want [impl rev]", got)
	}
	if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
}

// The flow tree counts (§7.3): a unit's reviewer distinct_from planner leaves out the executor that planned the parent
// flow, read from the parent's state.
func TestSeparationAcrossTheFlowTree(t *testing.T) {
	e := setup(t)
	e.distinct("unit-delivery", "reviewer", "implementer", "planner")
	y := e.projectItem(e.reviewProject([]string{"planner", "impl", "rev"}), "y")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema"}})})
	u1 := e.unitItem(y, "u1")
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	if got := e.current(u1); got.Step != "review" || got.Executor != "rev" {
		t.Fatalf("unit review %+v, want it on rev (planner planned the parent, impl implemented the unit)", got)
	}
	if a := e.spec(y).State.Actors; !slices.Equal(a["planner"], []string{"planner"}) {
		t.Fatalf("parent actors %v", a)
	}
}

// State.actors keeps each executor once per role, at most MaxActors.
func TestAddActorDedupesAndCaps(t *testing.T) {
	var st State
	for i := range MaxActors + 5 {
		st.addActor("r", fmt.Sprint("e", i))
		st.addActor("r", "e0")
	}
	st.addActor("", "x")
	st.addActor("r2", "")
	if len(st.Actors) != 1 || len(st.Actors["r"]) != MaxActors || st.Actors["r"][0] != "e0" {
		t.Fatalf("actors %v", st.Actors)
	}
}

// A pool of several executors that distinct_from narrows to one is still balanced (Facts.Closed): the fix turn goes to
// the implementer left, an executor of another Agent whose card does not open "Decide for me", and the automatic
// push_branch grant made under the first implementer's card is revoked before it starts (§7.2).
func TestSeparationNarrowedPoolRevokesAutomaticGrants(t *testing.T) {
	e := setup(t)
	e.distinct("change-delivery", "implementer", "reviewer")
	e.must(ownerID, "executor.put", map[string]any{"id": "other", "kind": "external-cli"})
	proj := e.deliveryProject()
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE executors_entry SET harness = 'agenty' WHERE id = 'other'`)
		return err
	})
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"implementer": []string{"impl", "other"}, "reviewer": "impl", "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	if got := e.current(x); got.Step != "fix" || got.Executor != "other" {
		t.Fatalf("fix turn %+v, want it on other (impl reviewed)", got)
	}
	if p, ok := permitOf(e.permits(x), domain.ClassPushBranch); !ok || p.State != decisions.PermitRevoked {
		t.Fatalf("push_branch granted under impl's card still holds for other: %+v", p)
	}
}

// In parallel units the reviewer pool [rev, x] narrows to [rev] while x reviews u1, because x took over u2's
// implementation: a fault of x's review, a capacity limit, a transient fault and a switch by hand each move the turn to
// rev. The same holds when the reviewer plays the review through role_if_small.
func TestSeparationNarrowedPoolStillFailsOver(t *testing.T) {
	for _, small := range []bool{false, true} {
		for _, how := range []string{OutcomeFailed, OutcomeCapacity, OutcomeTransient, "flow.failover"} {
			t.Run(fmt.Sprintf("%s role_if_small=%v", how, small), func(t *testing.T) {
				e := setup(t)
				e.distinct("unit-delivery", "reviewer", "implementer")
				if small {
					pk, _ := e.f.o.Packs.Get(Pack)
					pb, _ := pk.Playbook("unit-delivery")
					pb.Roles["lead"] = pb.Roles["verifier"]
					for i := range pb.Steps {
						if pb.Steps[i].ID == "review" {
							pb.Steps[i].Role, pb.Steps[i].RoleIfSmall = "lead", "reviewer"
						}
					}
				}
				e.must(ownerID, "executor.put", map[string]any{"id": "x", "kind": "external-cli"})
				proj := e.deliveryProject()
				e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
					"role_executor": map[string]any{"implementer": []string{"impl", "x"}, "reviewer": []string{"rev", "x"}, "lead": "ops",
						"planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops", "integrator": "impl"}})
				e.busy("rev", 1) // x reviews u1
				y := e.projectItem(proj, "y")
				e.startPlaybook(y, "plan-units")
				e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema"}, {ID: "u2", Title: "api"}})})
				u1, u2 := e.unitItem(y, "u1"), e.unitItem(y, "u2")
				e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
				e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
				if got := e.current(u1); got.Step != "review" || got.Role != "reviewer" || got.Executor != "x" {
					t.Fatalf("u1 review %+v, want the reviewer x", got)
				}
				e.endRun(u2, OutcomeFailed)
				if got := e.current(u2); got.Executor != "x" {
					t.Fatalf("u2 implement %+v, want it moved to x", got)
				}
				if how == "flow.failover" {
					e.must(ownerID, "flow.failover", map[string]any{"id": u1})
					e.sync()
				} else {
					e.endRun(u1, how)
				}
				if got := e.current(u1); got.Step != "review" || got.Executor != "rev" {
					t.Fatalf("u1 review after %s: %+v (item %+v), want it moved to rev", how, got, e.item(u1).Ask)
				}
			})
		}
	}
}
