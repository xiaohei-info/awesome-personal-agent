package flow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The plan ledger migration (§16.5, G9): a flow planned or expanded before the plan ledger keeps its plan as a list in
// spec.flow.state (planned, planned_by, plan_turn, units). flow.migrate_plan moves it into the ledger once: the units
// become flow_unit items with blocks relations and plan.rev 1, a plan not expanded yet becomes the draft blob, and the
// old keys are dropped (the flow's spec is rewritten from Spec, which does not have them).

// oldPlanKeys are the state keys of the list-form plan.
var oldPlanKeys = []string{"planned", "planned_by", "plan_turn", "units"}

// oldPlanState is the list-form plan as a binary before the plan ledger left it in spec.flow.state. It is read only.
type oldPlanState struct {
	Planned   []PlanUnit `json:"planned"`
	PlannedBy string     `json:"planned_by"`
	PlanTurn  string     `json:"plan_turn"`
	Units     []oldUnit  `json:"units"`
}

// oldUnit is one unit of an expand or subflow step in the list form: its item once started.
type oldUnit struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Deps  []string `json:"deps"`
	Item  string   `json:"item"`
	State string   `json:"state"`
}

// oldPlan reads the list-form plan of a flow; ok is false when its state has none of the old keys.
func oldPlan(it domain.Item) (old oldPlanState, ok bool) {
	var raw struct {
		Flow *struct {
			State map[string]json.RawMessage `json:"state"`
		} `json:"flow"`
	}
	if json.Unmarshal(it.Spec, &raw) != nil || raw.Flow == nil {
		return old, false
	}
	for _, k := range oldPlanKeys {
		if _, has := raw.Flow.State[k]; has {
			ok = true
		}
	}
	if !ok {
		return old, false
	}
	var typed struct {
		Flow struct {
			State oldPlanState `json:"state"`
		} `json:"flow"`
	}
	_ = json.Unmarshal(it.Spec, &typed) // a key of an unexpected shape reads as empty: the flow is still rewritten without it
	return typed.Flow.State, true
}

// reportedBriefs are the whole briefs, by unit id, of the planning turn of flow: turn when it is known, else the latest
// flow_turn child whose result lists units (flows planned before plan_turn existed). It also returns that turn.
func reportedBriefs(tx *store.Tx, flow, turn string) (map[string]string, string, error) {
	var cands []domain.Item
	if turn != "" {
		it, err := items.Get(tx, turn)
		if err != nil && !notFound(err) {
			return nil, "", err
		}
		if err == nil {
			cands = append(cands, it)
		}
	} else {
		kids, err := items.Children(tx, flow)
		if err != nil {
			return nil, "", err
		}
		cands = kids
	}
	var best domain.Item
	var units []PlanUnit
	for _, k := range cands {
		var w struct {
			Result struct {
				Units []PlanUnit `json:"units"`
			} `json:"result"`
		}
		if k.Kind != domain.KindFlowTurn || json.Unmarshal(k.Spec, &w) != nil || len(w.Result.Units) == 0 {
			continue
		}
		if units == nil || !k.CreatedAt.Before(best.CreatedAt) {
			best, units = k, w.Result.Units
		}
	}
	briefs := make(map[string]string, len(units))
	for _, u := range units {
		briefs[u.ID] = u.Brief
	}
	return briefs, best.ID, nil
}

// migratePlanSpec is the internal command flow.migrate_plan (§16.5): it moves the list-form plan of one active flow
// into the plan ledger, once. A flow without the old keys is left as it is, so running it again changes nothing; one
// flow is converted in one transaction.
func (s *Service) migratePlanSpec() command.Spec {
	parse := func(in json.RawMessage) (migrateIn, error) {
		var v migrateIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.migrate_plan", Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			it, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			old, ok := oldPlan(it)
			sp, isFlow := specOf(it)
			if !ok || !isFlow || it.Phase.Terminal() {
				return map[string]any{"id": it.ID, "migrated": false}, nil
			}
			briefs, turn, err := reportedBriefs(c.Tx, it.ID, old.PlanTurn)
			if err != nil {
				return nil, err
			}
			payload := map[string]any{"kind": "plan"}
			units := old.Units
			if len(units) == 1 && sp.Graph != nil { // the child of a subflow step: the step's wait records it now
				if step, _, ok := sp.Graph.Step(units[0].ID); ok && step.Kind() == packs.StepKindSubflow {
					if w := sp.State.Wait; w != nil && w.Kind == WaitUnits && w.Ref == step.ID && len(w.Children) == 0 && units[0].Item != "" {
						w.Children = []string{units[0].Item}
					}
					units = nil
				}
			}
			if len(units) > 0 {
				edges, err := s.migrateUnits(c, it, sp, units, briefs)
				if err != nil {
					return nil, err
				}
				sp.State.Plan = &PlanState{Rev: 1}
				payload["units"], payload["edges"] = len(units), edges
			}
			if len(old.Planned) > 0 { // reported, not expanded yet: the draft the expand step materializes
				draft := make([]PlanUnit, len(old.Planned))
				for i, u := range old.Planned {
					u.Brief = briefs[u.ID]
					draft[i] = u
				}
				put, _, err := s.putBlob(Plan{Units: draft})
				if err != nil {
					return nil, err
				}
				payload["draft"] = put.Ref
				if sp.State.Plan == nil { // with units already in the ledger the flow has its plan; the draft stays in the event
					sp.State.Plan = &PlanState{Draft: &PlanDraft{Blob: put.Ref, Digest: put.Hash, Turn: turn, Step: old.PlannedBy, Units: len(draft)}}
				}
			}
			const reason = "plan migrated to the plan ledger"
			_, _, snap, err := items.Revise(c.Tx, it.ID, "flow.migrate_plan", c.Now(), func(x *domain.Item) error {
				var err error
				x.Spec, err = withSpec(x.Spec, "flow", sp)
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := command.Bump(c.Tx, it.ID); err != nil {
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: it.ID, Reason: reason, Payload: snap}); err != nil {
				return nil, err
			}
			return map[string]any{"id": it.ID, "migrated": true}, emitFlow(c, domain.EvFlowMigrated, it.ID, reason, payload)
		}}
}

// migrateUnits puts the list-form units of flow into the ledger, upstream first: a started unit's item becomes a
// flow_unit with spec.unit and blocks relations from its dependencies; a unit not started is created as plan
// materialization creates it, with the whole brief of the planning turn; a skipped one, or a started one whose item is
// gone, is created and dropped. It returns the number of dependencies.
func (s *Service) migrateUnits(c *command.Ctx, flow domain.Item, sp Spec, old []oldUnit, briefs map[string]string) (int, error) {
	proj, err := projectOf(c.Tx, flow)
	if err != nil {
		return 0, err
	}
	var repos []string
	if proj != nil {
		for _, r := range proj.Repos {
			repos = append(repos, r.Remote)
		}
	}
	plan := make([]PlanUnit, len(old))
	for i, u := range old { // ids and dependencies were checked when the list was kept (no unknown or repeated ones)
		plan[i] = PlanUnit{ID: u.ID, Title: cmp.Or(u.Title, u.ID), Brief: briefs[u.ID], Deps: u.Deps}
	}
	order, cyc := topoOrder(plan)
	if cyc != "" {
		return 0, fmt.Errorf("flow %s: the list-form plan has a cycle at %s", flow.ID, cyc)
	}
	laid := layout(plan, repos) // repo: the project's first, where the old units ran
	x := &unitIndex{flow: flow.ID}
	if err := x.load(c.Tx); err != nil {
		return 0, err
	}
	edges := 0
	for _, i := range order {
		u, o := laid[i], old[i]
		edges += len(u.Deps)
		if x.ids[u.ID] != "" {
			continue
		}
		if o.Item != "" {
			adopted, err := s.adoptUnit(c, flow, u, o.Item, x)
			if err != nil {
				return 0, err
			}
			if adopted {
				continue
			}
		}
		if err := s.createUnit(c, flow, sp.Depth, UnitSpec{Rev: 1}, u, x); err != nil {
			return 0, err
		}
		why := ""
		switch {
		case o.State == UnitSkipped:
			why = DroppedUpstream
		case o.State == UnitPending:
			continue
		}
		if err := s.dropUnit(c, x.ids[u.ID], why, false, "unit "+u.ID+" of flow "+flow.ID+" ended before the plan ledger"); err != nil {
			return 0, err
		}
	}
	return edges, nil
}

// adoptUnit turns the started unit item id into the flow_unit u (kind and spec.unit; its phase, body and spec.flow
// stay) with blocks relations from the units it depends on. adopted is false when the item no longer exists.
func (s *Service) adoptUnit(c *command.Ctx, flow domain.Item, u LaidUnit, id string, x *unitIndex) (adopted bool, err error) {
	if _, err := items.Get(c.Tx, id); notFound(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	us := UnitSpec{Flow: flow.ID, ID: u.ID, Repo: u.Repo, Seq: u.Seq, Rev: 1, Weight: u.Weight, Depth: u.Depth}
	_, _, snap, err := items.Revise(c.Tx, id, "flow.migrate_plan", c.Now(), func(it *domain.Item) error {
		it.Kind = domain.KindFlowUnit
		var err error
		it.Spec, err = withSpec(it.Spec, "unit", us)
		return err
	})
	if err != nil {
		return false, err
	}
	if _, err := command.Bump(c.Tx, id); err != nil {
		return false, err
	}
	reason := "unit " + u.ID + " of flow " + flow.ID + " moved to the plan ledger"
	if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: id, Reason: reason, Payload: snap}); err != nil {
		return false, err
	}
	for _, dep := range u.Deps {
		up := x.ids[dep]
		payload, added, err := items.Relate(c.Tx, up, id, domain.RelBlocks, c.Now())
		if err != nil {
			return false, err
		}
		if !added {
			continue
		}
		if _, err := command.Bump(c.Tx, up); err != nil {
			return false, err
		}
		if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: up, Reason: reason, Payload: payload}); err != nil {
			return false, err
		}
	}
	x.ids[u.ID] = id
	return true, nil
}

// MigratePlans runs flow.migrate_plan on every active flow whose state still holds the list-form plan, once and
// idempotently (§16.5); run at every start, after the goal migration. It returns how many flows it converted.
func (s *Service) MigratePlans(ctx context.Context) (int, error) {
	var flows []string
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		all, err := items.ActiveFlows(tx)
		for _, it := range all {
			if _, ok := oldPlan(it); ok {
				flows = append(flows, it.ID)
			}
		}
		return err
	}); err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, id := range flows {
		b, _ := json.Marshal(migrateIn{ID: id})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "flow.migrate_plan", Input: b, Owner: s.o.Owner,
			IdemKey: "flow:migrate_plan:" + id, Chain: command.Chain{Mode: command.ChainKeep, From: id}}); err != nil {
			errs = append(errs, fmt.Errorf("flow %s: %w", id, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
