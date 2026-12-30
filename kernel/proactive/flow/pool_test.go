package flow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// poolProject is the Case 2A project with the implementer role played by pool, one priority tier (default [impl,
// impl2]), every executor of the Agent whose card opens "Decide for me".
func (e *env) poolProject(pool ...string) string {
	if len(pool) == 0 {
		pool = []string{"impl", "impl2"}
	}
	return e.tierProject(pool)
}

// tierProject is the Case 2A project with the implementer role played by the priority tiers of executors.
func (e *env) tierProject(tiers ...[]string) string {
	for _, id := range slices.Concat(tiers...) {
		if id != "impl" {
			e.must(ownerID, "executor.put", map[string]any{"id": id, "kind": "external-cli"})
		}
	}
	proj := e.deliveryProject()
	e.must(ownerID, "project.automation", map[string]any{"id": proj,
		"autonomy":      map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"implementer": tiers, "reviewer": "rev", "planner": "planner", "acceptor": "ops", "verifier": "rev", "deployer": "ops", "integrator": "impl"}})
	return proj
}

// busy leaves n runs of executor in flight (queued Agent runs carrying the executor on their snapshot).
func (e *env) busy(executor string, n int) {
	e.update(func(tx *store.Tx) error {
		for i := range n {
			run := domain.Run{ID: fmt.Sprintf("run_busy_%s_%d", executor, i), Category: domain.RunTask, Runner: "task", Launch: "headless", Target: fmt.Sprintf("itm_other_%s_%d", executor, i),
				TimeoutSec: 3600, AgentSnapshot: &domain.AgentSnapshot{Executor: executor}}
			if _, err := proc.Enqueue(tx, proc.Request{Run: run, External: true}, e.now); err != nil {
				return err
			}
		}
		return nil
	})
}

// A role's pool (§7.3): the turn goes to the available executor with the fewest runs in flight, the earlier one in the
// pool on a tie; an executor that cannot take a turn is passed over before any turn item is made; when none can, the
// pool's first executor is refused as a single executor would be (flow_step_failed, with the runner of the step's turn
// so "change the executor" offers who can take it).
func TestRolePoolPicksTheLeastLoadedAvailableExecutor(t *testing.T) {
	for name, c := range map[string]struct {
		load map[string]int
		down []string
		want string
	}{
		"idle pool takes the first":         {want: "impl"},
		"fewest runs in flight":             {load: map[string]int{"impl": 1}, want: "impl2"},
		"a tie keeps the pool order":        {load: map[string]int{"impl": 2, "impl2": 2}, want: "impl"},
		"an unavailable executor is passed": {load: map[string]int{"impl2": 3}, down: []string{"impl"}, want: "impl2"},
		"none available is refused":         {down: []string{"impl", "impl2"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			proj := e.poolProject()
			for ex, n := range c.load {
				e.busy(ex, n)
			}
			x := e.projectItem(proj, "x")
			e.must(ownerID, "flow.start", map[string]any{"item": x, "playbook": "change-delivery"})
			e.sp.down = map[string]bool{} // after the start, which refuses a role none of whose executors can run
			for _, ex := range c.down {
				e.sp.down[ex] = true
			}
			e.sync()
			turns := 0
			e.update(func(tx *store.Tx) error {
				kids, err := items.Children(tx, x)
				for _, k := range kids {
					if k.Kind == domain.KindFlowTurn {
						turns++
					}
				}
				return err
			})
			if c.want == "" {
				it := e.item(x)
				if it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed || it.Ask.Params["reason"] != "executor_unavailable" || it.Ask.Params["runner"] != "task" || len(e.sp.starts) != 0 {
					t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
				}
				return
			}
			if got := e.current(x); got.Executor != c.want || got.Role != "implementer" || turns != 1 || len(e.sp.starts) != 1 || e.sp.starts[0].Executor != c.want {
				t.Fatalf("turn %+v (%d turn items, starts %+v), want executor %s", got, turns, e.sp.starts, c.want)
			}
		})
	}
}

// Priority tiers (§7.3): within a tier the turn goes to the available executor with the fewest runs in flight; a lower
// tier takes it only when no executor of a higher tier can, however busy the higher tier is.
func TestRolePoolTiers(t *testing.T) {
	for name, c := range map[string]struct {
		load map[string]int
		down []string
		want string
	}{
		"idle pool takes the first":              {want: "impl"},
		"balanced within the tier":               {load: map[string]int{"impl": 1}, want: "impl2"},
		"a busy tier does not spill to the next": {load: map[string]int{"impl": 1, "impl2": 1}, want: "impl"},
		"the next tier when none above can":      {load: map[string]int{"fb": 5}, down: []string{"impl", "impl2"}, want: "fb"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			proj := e.tierProject([]string{"impl", "impl2"}, []string{"fb"})
			for ex, n := range c.load {
				e.busy(ex, n)
			}
			e.sp.down = map[string]bool{}
			for _, ex := range c.down {
				e.sp.down[ex] = true
			}
			x := e.projectItem(proj, "x")
			e.startPlaybook(x, "change-delivery")
			if got := e.current(x); got.Executor != c.want {
				t.Fatalf("turn %+v, want executor %s", got, c.want)
			}
		})
	}
}

// Failover goes down the tiers in order, a busy primary still taking the first turn: impl, then fb1, then fb2, then
// the flow is handed back.
func TestRolePoolTierFailover(t *testing.T) {
	e := setup(t)
	x := e.projectItem(e.tierProject([]string{"impl"}, []string{"fb1"}, []string{"fb2"}), "x")
	e.busy("impl", 2)
	e.startPlaybook(x, "change-delivery")
	e.endRun(x, OutcomeFailed)
	e.endRun(x, OutcomeFailed)
	e.endRun(x, OutcomeFailed)
	if got := fmt.Sprint(e.startedOn()); got != "[impl fb1 fb2]" {
		t.Fatalf("turns started on %s, want [impl fb1 fb2]", got)
	}
	if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
		t.Fatalf("every executor failed but the flow was not handed back: %s %+v", it.Phase, it.Ask)
	}
}

// A role mapped nowhere in the project takes the global pool, still within the project's allowed executors.
func TestRolePoolGlobalFallbackKeepsAllowedExecutors(t *testing.T) {
	e := setup(t)
	e.must(ownerID, "executor.put", map[string]any{"id": "impl2", "kind": "external-cli"})
	proj := e.deliveryProject()
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
	e.must(ownerID, "project.allowed_executors.set", map[string]any{"id": proj, "executors": []string{"impl2", "rev", "planner", "ops", "main"}})
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
			p.RoleExecutor = map[string]domain.ExecutorPool{"implementer": {{"impl", "impl2"}}}
			return nil
		})
		return err
	})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	if got := e.current(x); got.Executor != "impl2" {
		t.Fatalf("turn %+v, want impl2 (impl is not allowed in the project)", got)
	}
}

// endRun settles the run of flow's turn in flight with outcome and checks the turn is closed.
func (e *env) endRun(x, outcome string) Turn {
	e.t.Helper()
	t1 := e.current(x)
	if err := e.f.Step(bg, x, []Signal{{Kind: SigRunEnded, Ref: t1.ID, Detail: map[string]string{"outcome": outcome}}}); err != nil {
		e.t.Fatal(err)
	}
	if e.item(t1.ID).Phase != domain.PhaseDropped {
		e.t.Fatalf("the failed turn %s is left %s", t1.ID, e.item(t1.ID).Phase)
	}
	return t1
}

// startedOn are the executors the flow's turns were started on, in order.
func (e *env) startedOn() []string {
	var out []string
	for _, s := range e.sp.starts {
		out = append(out, s.Executor)
	}
	return out
}

// A turn whose run failed is started again on the next executor of its role's pool, and the failed turn is closed, so
// one turn is in flight. A fault of the environment is tried once on each other executor, then handed back; a transient
// fault goes round the pool within its retries.
func TestRolePoolFailover(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		e.endRun(x, OutcomeFailed)
		if got := e.current(x); got.Executor != "impl2" || got.Retries != 1 || got.Role != "implementer" {
			t.Fatalf("failover turn %+v", got)
		}
		e.endRun(x, OutcomeFailed)
		if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed || e.spec(x).State.Turn != nil {
			t.Fatalf("every executor failed but the flow was not handed back: %s %+v", it.Phase, it.Ask)
		}
	})
	t.Run("transient", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		var got []string
		for range MaxTransientRetries {
			e.endRun(x, OutcomeTransient)
			got = append(got, e.current(x).Executor)
		}
		if fmt.Sprint(got) != "[impl2 impl]" {
			t.Fatalf("transient retries ran on %v, want [impl2 impl]", got)
		}
		e.endRun(x, OutcomeTransient)
		if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
			t.Fatalf("retries used up but not handed back: %s %+v", it.Phase, it.Ask)
		}
	})
}

// Failover never runs a turn on an executor it failed on, whatever the pool looks like now (§7.3): an executor that
// failed and went down at once leaves the turn to the healthy one; when loads reorder the pool between failures the turn
// goes on to an executor it has not tried, and the flow is handed back once every one failed.
func TestRolePoolFailoverSkipsTriedExecutors(t *testing.T) {
	t.Run("failed and down", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		e.sp.down = map[string]bool{"impl": true}
		e.endRun(x, OutcomeFailed)
		if got := e.current(x); got.Executor != "impl2" || fmt.Sprint(triedIDs(got.Tried)) != "[impl]" {
			t.Fatalf("failover turn %+v, want impl2", got)
		}
		e.endRun(x, OutcomeFailed)
		if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
			t.Fatalf("every executor failed but the flow was not handed back: %s %+v", it.Phase, it.Ask)
		}
	})
	t.Run("reordered by load", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject("impl", "impl2", "impl3"), "x")
		e.startPlaybook(x, "change-delivery")
		e.endRun(x, OutcomeFailed) // impl
		e.busy("impl2", 2)         // the pool now reads [impl impl3 impl2]
		e.endRun(x, OutcomeFailed) // impl2
		e.endRun(x, OutcomeFailed) // impl3
		if got := fmt.Sprint(e.startedOn()); got != "[impl impl2 impl3]" {
			t.Fatalf("turns started on %s, want each executor once", got)
		}
		if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed || e.spec(x).State.Turn != nil {
			t.Fatalf("every executor failed but the flow was not handed back: %s %+v", it.Phase, it.Ask)
		}
	})
}

// A transient fault is retried at most MaxTransientRetries times however long the pool is.
func TestRolePoolTransientRetriesAreBounded(t *testing.T) {
	e := setup(t)
	x := e.projectItem(e.poolProject("impl", "impl2", "impl3", "impl4", "impl5"), "x")
	e.startPlaybook(x, "change-delivery")
	for range MaxTransientRetries + 1 {
		e.endRun(x, OutcomeTransient)
	}
	if len(e.sp.starts) != MaxTransientRetries+1 {
		t.Fatalf("turns started on %v, want %d retries", e.startedOn(), MaxTransientRetries)
	}
	if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed || e.spec(x).State.Turn != nil {
		t.Fatalf("retries used up but not handed back: %s %+v", it.Phase, it.Ask)
	}
}

// Failover to an executor of another Agent never carries an automatic grant across cards (§7.2, §14.5): push_branch,
// granted by the autonomy policy under the first executor's card, is revoked when the turn goes to an executor whose
// card does not open "Decide for me", and the effect asks the owner before any turn of the new executor starts. An
// executor of the same Agent keeps the grant (TestRolePoolFailover).
func TestRolePoolFailoverAcrossAgentsDecidesEffectsAgain(t *testing.T) {
	e := setup(t)
	proj := e.poolProject("impl", "other")
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE executors_entry SET harness = 'agenty' WHERE id = 'other'`)
		return err
	})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	permits := func() []decisions.PermitRow {
		var ps []decisions.PermitRow
		e.update(func(tx *store.Tx) (err error) { ps, err = decisions.FlowPermits(tx, x); return })
		return ps
	}
	if ps := permits(); len(ps) != 1 || ps[0].Effect != domain.ClassPushBranch || ps[0].State != decisions.PermitGranted || ps[0].Via != decisions.ViaAutonomy {
		t.Fatalf("permits before the failure: %+v", ps)
	}
	e.endRun(x, OutcomeFailed)
	it, ps := e.item(x), permits()
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != string(domain.ClassPushBranch) || e.spec(x).State.Turn != nil || len(e.sp.starts) != 1 {
		t.Fatalf("the effect was not asked before the turn on other: %s %+v (starts %v)", it.Phase, it.Ask, e.startedOn())
	}
	states := map[string]int{}
	for _, p := range ps {
		states[p.State]++
	}
	if len(ps) != 2 || states[decisions.PermitRevoked] != 1 || states[decisions.PermitAsked] != 1 {
		t.Fatalf("permits after the failover: %+v", ps)
	}
}
