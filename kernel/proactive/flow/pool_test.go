package flow

import (
	"fmt"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// poolProject is the Case 2A project with the implementer role played by the pool [impl, impl2] (both of the Agent
// whose card opens "Decide for me").
func (e *env) poolProject() string {
	e.must(ownerID, "executor.put", map[string]any{"id": "impl2", "kind": "external-cli"})
	proj := e.deliveryProject()
	e.must(ownerID, "project.automation", map[string]any{"id": proj,
		"autonomy":      map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"implementer": []string{"impl", "impl2"}, "reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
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
// pool's first executor is refused as a single executor would be (flow_step_failed).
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
			e.sp.down = map[string]bool{}
			for _, ex := range c.down {
				e.sp.down[ex] = true
			}
			x := e.projectItem(proj, "x")
			e.startPlaybook(x, "change-delivery")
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
				if it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed || it.Ask.Params["reason"] != "executor_unavailable" || len(e.sp.starts) != 0 {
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
			p.RoleExecutor = map[string]domain.ExecutorPool{"implementer": {"impl", "impl2"}}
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

// A turn whose run failed is started again on the next executor of its role's pool, and the failed turn is closed, so
// one turn is in flight. A fault of the environment is tried once on each other executor, then handed back; a transient
// fault goes round the pool within its retries.
func TestRolePoolFailover(t *testing.T) {
	end := func(e *env, x, outcome string) Turn {
		t1 := e.current(x)
		if err := e.f.Step(bg, x, []Signal{{Kind: SigRunEnded, Ref: t1.ID, Detail: map[string]string{"outcome": outcome}}}); err != nil {
			t.Fatal(err)
		}
		if e.item(t1.ID).Phase != domain.PhaseDropped {
			t.Fatalf("the failed turn %s is left %s", t1.ID, e.item(t1.ID).Phase)
		}
		return t1
	}
	t.Run("failed", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		end(e, x, OutcomeFailed)
		if got := e.current(x); got.Executor != "impl2" || got.Retries != 1 || got.Role != "implementer" {
			t.Fatalf("failover turn %+v", got)
		}
		end(e, x, OutcomeFailed)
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
			end(e, x, OutcomeTransient)
			got = append(got, e.current(x).Executor)
		}
		if fmt.Sprint(got) != "[impl2 impl]" {
			t.Fatalf("transient retries ran on %v, want [impl2 impl]", got)
		}
		end(e, x, OutcomeTransient)
		if it := e.item(x); it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
			t.Fatalf("retries used up but not handed back: %s %+v", it.Phase, it.Ask)
		}
	})
}
