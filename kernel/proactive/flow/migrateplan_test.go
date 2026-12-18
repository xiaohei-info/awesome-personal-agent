package flow

import (
	"encoding/json"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// writeItem revises id through f and records the item event, as the old binary's writes would have left it.
func (e *env) writeItem(tx *store.Tx, id string, f func(*domain.Item)) {
	e.t.Helper()
	_, _, snap, err := items.Revise(tx, id, "update", e.now, func(it *domain.Item) error { f(it); return nil })
	if err == nil {
		_, err = bumpFor(tx, id)
	}
	if err == nil {
		err = appendItemEvent(tx, id, snap, e.now)
	}
	if err != nil {
		e.t.Fatal(err)
	}
}

// oldFlow turns a plan-units flow just started into the list form a binary before the plan ledger left: its planning
// turn done with units[] in its result, state carrying the old keys (merged into what Spec writes), and for each
// started unit a task child with the unit subflow's spec.flow in the given phase. It returns the unit items by id.
func (e *env) oldFlow(y string, reported []PlanUnit, state map[string]any, started map[string]domain.Phase) map[string]string {
	e.t.Helper()
	sp := e.spec(y)
	turn := sp.State.Turn.ID
	ids := map[string]string{}
	e.update(func(tx *store.Tx) error {
		res, _ := json.Marshal(map[string]any{"conclusion": "advance", "summary": "planned", "progress": map[string]any{"progressed": true}, "units": reported})
		e.writeItem(tx, turn, func(it *domain.Item) {
			it.Spec, _ = withSpec(it.Spec, "result", json.RawMessage(res))
			it.Phase = domain.PhaseDone
		})
		flow, _ := items.Get(tx, y)
		for _, u := range reported {
			ph, ok := started[u.ID]
			if !ok {
				continue
			}
			child, err := e.f.unitFlow(flow, sp, "unit-delivery", u.ID)
			if err != nil {
				return err
			}
			spec, _ := withSpec(nil, "flow", child)
			it, snap, err := items.Create(tx, domain.Item{Phase: domain.PhaseOpen, Kind: domain.KindTask, Title: u.Title, Body: "cut " + u.ID,
				Project: flow.Project, Spec: spec}, y, e.now)
			if err != nil {
				return err
			}
			if _, err := bumpFor(tx, it.ID); err != nil {
				return err
			}
			if _, err := eventlog.Append(tx, domain.Event{Type: domain.EvItemCreated, Object: it.ID, Actor: ownerID.Actor, Payload: snap, At: e.now}); err != nil {
				return err
			}
			if ph != domain.PhaseOpen {
				e.writeItem(tx, it.ID, func(x *domain.Item) { x.Phase = ph })
			} else if _, err := eventlog.Append(tx, domain.Event{Type: domain.EvFlowStarted, Object: it.ID, Actor: system.Actor, Payload: json.RawMessage(`{}`), At: e.now}); err != nil {
				return err // the old engine started it: its first turn follows
			}
			ids[u.ID] = it.ID
		}
		sp.State.Turn, sp.State.Plan = nil, nil
		raw, _ := json.Marshal(sp)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		st := m["state"].(map[string]any)
		for k, v := range state {
			st[k] = v
		}
		if units, ok := state["units"].([]map[string]any); ok {
			for _, u := range units {
				if id := ids[u["id"].(string)]; id != "" {
					u["item"] = id
				}
			}
		}
		e.writeItem(tx, y, func(it *domain.Item) {
			it.Spec, _ = withSpec(it.Spec, "flow", m)
			it.Phase, it.WaitingOn = domain.PhaseOpen, nil
			if st["wait"] != nil {
				it.Phase, it.WaitingOn = domain.PhaseWaiting, &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: "units"}
			}
		})
		return nil
	})
	return ids
}

// The plan ledger migration (§16.5, G9): a flow expanded in the list form gets its started units turned into
// flow_unit items, its pending and skipped units created with the planning turn's whole briefs and their dependencies
// as blocks relations, plan.rev 1 and no old keys; a flow whose plan was reported but not expanded gets the draft blob.
// Running it again changes nothing, and the engine goes on from the ledger.
func TestMigratePlans(t *testing.T) {
	e, proj := deliveryEnv(t)
	y, y2 := e.projectItem(proj, "orders v1"), e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	e.startPlaybook(y2, "plan-units") // both started before either is rewritten: a step would drop the old keys
	turn2 := e.spec(y2).State.Turn.ID
	// u1 → u2 → u3; u6 → u5; u4 alone. u1 runs, u4 is done, u6 was dropped so u5 was skipped.
	reported := []PlanUnit{{ID: "u1", Title: "schema", Brief: "brief u1"}, {ID: "u2", Title: "api", Brief: "brief u2", Deps: []string{"u1"}},
		{ID: "u3", Title: "ui", Brief: "brief u3", Deps: []string{"u2"}}, {ID: "u4", Title: "docs", Brief: "brief u4"},
		{ID: "u6", Title: "probe", Brief: "brief u6"}, {ID: "u5", Title: "rollout", Brief: "brief u5", Deps: []string{"u6"}}}
	old := make([]map[string]any, len(reported))
	states := map[string]string{"u1": UnitRunning, "u2": UnitPending, "u3": UnitPending, "u4": UnitDone, "u6": UnitDropped, "u5": UnitSkipped}
	for i, u := range reported {
		old[i] = map[string]any{"id": u.ID, "title": u.Title, "deps": u.Deps, "state": states[u.ID]}
	}
	items1 := e.oldFlow(y, reported, map[string]any{"step": "units", "plan_turn": e.spec(y).State.Turn.ID, "units": old,
		"wait": map[string]any{"kind": WaitUnits, "since": e.now, "ref": "units"}},
		map[string]domain.Phase{"u1": domain.PhaseOpen, "u4": domain.PhaseDone, "u6": domain.PhaseDropped})

	e.oldFlow(y2, []PlanUnit{{ID: "a", Title: "first", Brief: "brief a"}, {ID: "b", Title: "second", Brief: "brief b", Deps: []string{"a"}}},
		map[string]any{"step": "plan", "planned": []map[string]any{{"id": "a", "title": "first"}, {"id": "b", "title": "second", "deps": []string{"a"}}},
			"planned_by": "plan"}, nil) // no plan_turn: a flow planned before it existed

	for run, want := range []int{2, 0} {
		n, err := e.f.MigratePlans(bg)
		if err != nil || n != want {
			t.Fatalf("run %d: migrated %d (%v), want %d", run, n, err, want)
		}
	}
	for _, f := range []string{y, y2} {
		if _, has := oldPlan(e.item(f)); has {
			t.Errorf("%s still has the old keys: %s", f, e.item(f).Spec)
		}
		if n := e.count(domain.EvFlowMigrated, f); n != 1 {
			t.Errorf("%s: flow.migrated %d, want 1", f, n)
		}
	}
	r, err := e.x.Do(bg, command.Request{Identity: system, Command: "flow.migrate_plan", Input: json.RawMessage(`{"id":"` + y + `"}`), Owner: "owner"})
	var again struct{ Migrated bool }
	if err != nil || json.Unmarshal(r.Value, &again) != nil || again.Migrated {
		t.Fatalf("a migrated flow, again: %s %v", r.Value, err)
	}

	// The expanded flow.
	if p := e.spec(y).State.Plan; p == nil || p.Rev != 1 || p.Draft != nil {
		t.Fatalf("plan %+v", p)
	}
	got := map[string]UnitFact{}
	for _, u := range e.units(y) {
		got[u.ID] = u
	}
	for id, want := range states {
		if got[id].State != want {
			t.Errorf("%s: state %q, want %q", id, got[id].State, want)
		}
	}
	if got["u1"].Item != items1["u1"] || got["u4"].Item != items1["u4"] || got["u1"].Weight != 2 || got["u3"].Seq != 3 {
		t.Errorf("adopted units %+v %+v %+v", got["u1"], got["u4"], got["u3"])
	}
	if it := e.item(items1["u1"]); it.Kind != domain.KindFlowUnit || it.Body != "cut u1" || !items.IsFlow(it) {
		t.Errorf("started unit %+v", it)
	}
	if it := e.item(got["u2"].Item); it.Kind != domain.KindFlowUnit || it.Body != "brief u2" || it.Phase != domain.PhaseWaiting {
		t.Errorf("pending unit %+v", it)
	}
	var edges []domain.Relation
	e.update(func(tx *store.Tx) (err error) { edges, err = items.UnitEdges(tx, y); return })
	if len(edges) != 3 || len(got["u2"].Deps) != 1 || got["u5"].Deps[0] != "u6" {
		t.Errorf("edges %+v", edges)
	}

	// The flow whose plan was reported only: the draft, with the whole briefs, from the latest planning turn.
	d := e.spec(y2).State.Plan
	if d == nil || d.Rev != 0 || d.Draft == nil || d.Draft.Turn != turn2 || d.Draft.Step != "plan" || d.Draft.Units != 2 {
		t.Fatalf("draft %+v", d)
	}
	if us := e.f.planUnits(d.Draft.Blob); len(us) != 2 || us[1].Brief != "brief b" || us[1].Deps[0] != "a" {
		t.Fatalf("draft units %+v", us)
	}

	e.sync() // flow.migrated wakes the flows: the expand step goes on from the ledger
	if u := e.unit(y, "u1"); u.State != UnitRunning || e.spec(u.Item).State.Turn == nil {
		t.Errorf("u1 does not run on: %+v", u)
	}
	e.guaranteed(y)
	e.guaranteed(y2)
	e.verify()
}
