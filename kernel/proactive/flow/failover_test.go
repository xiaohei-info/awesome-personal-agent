package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) show(flow string) View {
	e.t.Helper()
	var v View
	e.update(func(tx *store.Tx) (err error) { v, err = e.f.Show(tx, flow); return })
	return v
}

// A switch by hand (flow.failover, §7.3) closes the turn in flight and runs the same turn on the next executor of its
// role's pool, in one step: the flow stays open, the turn keeps its number, no turn budget is used, and the late stop of
// the old run does not hold the flow. The owner and a coordinator Agent may switch (a control like pause and stop).
func TestManualFailoverRunsTheTurnOnTheNextExecutor(t *testing.T) {
	for name, id := range map[string]command.Trusted{"owner": ownerID, "coordinator agent": mainAgent} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			x := e.projectItem(e.poolProject(), "x")
			e.startPlaybook(x, "change-delivery")
			t1 := e.current(x)
			if v := e.show(x); v.Failover == nil || v.Failover.To != "impl2" || v.Failover.Role != "implementer" {
				t.Fatalf("flow view offers %+v, want impl2", v.Failover)
			}
			var out struct{ Turn, To string }
			_ = json.Unmarshal(e.must(id, "flow.failover", map[string]any{"id": x, "turn": t1.ID}), &out)
			if out.Turn != t1.ID || out.To != "impl2" {
				t.Fatalf("failover answered %+v", out)
			}
			e.sync()
			t2 := e.current(x)
			sp := e.spec(x)
			if t2.ID == t1.ID || t2.Executor != "impl2" || t2.No != t1.No || fmt.Sprint(triedIDs(t2.Tried)) != "[impl]" || t2.Cause != CauseSwitched ||
				sp.State.Turns != 1 || e.item(t1.ID).Phase != domain.PhaseDropped || e.item(x).Phase != domain.PhaseOpen || fmt.Sprint(e.startedOn()) != "[impl impl2]" {
				t.Fatalf("after the switch: turn %+v, turns %d, old turn %s, flow %s, starts %v", t2, sp.State.Turns, e.item(t1.ID).Phase, e.item(x).Phase, e.startedOn())
			}
			var cause string
			e.update(func(tx *store.Tx) error {
				es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvFlowTurnStarted, Object: x}, 0, 10)
				var p struct{ Cause string }
				if len(es) > 0 {
					_ = json.Unmarshal(es[len(es)-1].Event.Payload, &p)
				}
				cause = p.Cause
				return err
			})
			if cause != CauseSwitched {
				t.Fatalf("flow.turn_started cause %q", cause)
			}
			// The stopped run of the old turn settles later: it is not the turn in flight, so the flow does not hold.
			if err := e.f.Step(bg, x, []Signal{{Kind: SigRunEnded, Ref: t1.ID, Detail: map[string]string{"outcome": OutcomeStopped}}}); err != nil {
				t.Fatal(err)
			}
			if w := e.spec(x).State.Wait; w != nil || e.current(x).ID != t2.ID {
				t.Fatalf("the old run's stop held the flow: %+v", w)
			}
			if v := e.show(x); v.Failover != nil {
				t.Fatalf("flow view offers %+v with every executor tried", v.Failover)
			}
		})
	}
}

// A switch that cannot happen is refused (exit 6) before anything is recorded: no executor left in the pool (with
// reason no_alternate_executor), a role with one executor, a paused flow, or a turn that is not the one in flight.
func TestManualFailoverRefusals(t *testing.T) {
	refused := func(t *testing.T, e *env, x string, in map[string]any, reason string) {
		t.Helper()
		before, updates := e.item(x).Spec, e.count(domain.EvFlowUpdated, x)
		_, err := e.do(ownerID, "flow.failover", in)
		var de *domain.Error
		if exitOf(err) != domain.ExitConflict || !errors.As(err, &de) || de.Reason != reason {
			t.Fatalf("failover %v: %v, want exit 6 reason %q", in, err, reason)
		}
		if e.count(domain.EvFlowUpdated, x) != updates || string(e.item(x).Spec) != string(before) {
			t.Fatal("a refused switch changed the flow")
		}
	}
	t.Run("pool used up", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		e.must(ownerID, "flow.failover", map[string]any{"id": x})
		e.sync()
		refused(t, e, x, map[string]any{"id": x}, ReasonNoAlternate)
	})
	t.Run("one executor", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.deliveryProject(), "x")
		e.startPlaybook(x, "change-delivery")
		refused(t, e, x, map[string]any{"id": x}, ReasonNoAlternate)
		if v := e.show(x); v.Failover != nil {
			t.Fatalf("flow view offers %+v", v.Failover)
		}
	})
	t.Run("paused", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		e.must(ownerID, "flow.pause", map[string]any{"id": x})
		e.sync()
		refused(t, e, x, map[string]any{"id": x}, "")
	})
	t.Run("not the turn in flight", func(t *testing.T) {
		e := setup(t)
		x := e.projectItem(e.poolProject(), "x")
		e.startPlaybook(x, "change-delivery")
		refused(t, e, x, map[string]any{"id": x, "turn": "itm_elsewhere"}, "")
	})
}

// A switch recorded for a turn that moved on before the engine applied it is left alone.
func TestManualFailoverForAnOldTurnIsIgnored(t *testing.T) {
	e := setup(t)
	x := e.projectItem(e.poolProject(), "x")
	e.startPlaybook(x, "change-delivery")
	t1 := e.current(x)
	if err := e.f.Step(bg, x, []Signal{{Kind: SigOwnerEdit, Ref: "itm_gone", Detail: map[string]string{"field": "executor"}}}); err != nil {
		t.Fatal(err)
	}
	if t2 := e.current(x); t2.ID != t1.ID || len(e.sp.starts) != 1 {
		t.Fatalf("a stale switch moved the turn: %+v", t2)
	}
}

// A switch to an executor of another Agent carries no automatic grant across cards (§7.2, §14.5): the grant is revoked
// and the effect asks the owner before any turn of the new executor starts, as with an automatic failover.
func TestManualFailoverAcrossAgentsDecidesEffectsAgain(t *testing.T) {
	e := setup(t)
	proj := e.poolProject("impl", "other")
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE executors_entry SET harness = 'agenty' WHERE id = 'other'`)
		return err
	})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.must(ownerID, "flow.failover", map[string]any{"id": x})
	e.sync()
	if it := e.item(x); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != string(domain.ClassPushBranch) ||
		e.spec(x).State.Turn != nil || len(e.sp.starts) != 1 {
		t.Fatalf("the effect was not asked before the turn on other: %s %+v (starts %v)", it.Phase, it.Ask, e.startedOn())
	}
}
