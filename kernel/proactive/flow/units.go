package flow

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// unitSpecOf reads spec.unit of a plan unit; ok is false when the item is not one.
func unitSpecOf(it domain.Item) (UnitSpec, bool) {
	var w struct {
		Unit *UnitSpec `json:"unit"`
	}
	if it.Kind != domain.KindFlowUnit || len(bytes.TrimSpace(it.Spec)) == 0 || json.Unmarshal(it.Spec, &w) != nil || w.Unit == nil {
		return UnitSpec{}, false
	}
	return *w.Unit, true
}

// unitState is the state of a unit item: pending until started (no spec.flow), running until it ends, then done, or
// dropped (skipped when dropped because a unit it depends on did not get done); parked when it waits on an upstream
// defect.
func unitState(it domain.Item, us UnitSpec) (state string, parked bool) {
	switch {
	case it.Phase == domain.PhaseDone:
		return UnitDone, false
	case it.Phase == domain.PhaseDropped && us.Dropped == DroppedUpstream:
		return UnitSkipped, false
	case it.Phase == domain.PhaseDropped:
		return UnitDropped, false
	}
	sp, ok := specOf(it)
	if !ok {
		return UnitPending, false
	}
	return UnitRunning, sp.State.Wait != nil && sp.State.Wait.Kind == WaitUpstream
}

// parkedOn is the wait of a unit parked on an upstream defect (G2), nil when it is not parked.
func parkedOn(it domain.Item) *WaitState {
	if sp, ok := specOf(it); ok && !it.Phase.Terminal() && sp.State.Wait != nil && sp.State.Wait.Kind == WaitUpstream {
		return sp.State.Wait
	}
	return nil
}

// unitFacts reads the plan units of a flow and their dependencies in two statements (items.UnitsOf, items.UnitEdges),
// in submission order.
func unitFacts(tx *store.Tx, flow string) ([]UnitFact, error) {
	us, err := items.UnitsOf(tx, flow)
	if err != nil {
		return nil, err
	}
	edges, err := items.UnitEdges(tx, flow)
	if err != nil {
		return nil, err
	}
	out := make([]UnitFact, 0, len(us))
	at := make(map[string]int, len(us)) // item id -> index in out
	for _, it := range us {
		if it.Kind != domain.KindFlowUnit || len(bytes.TrimSpace(it.Spec)) == 0 {
			continue
		}
		var w struct {
			Unit *UnitSpec `json:"unit"`
			Flow *struct {
				Driver string `json:"driver"`
				State  struct {
					Wait  *WaitState          `json:"wait"`
					Stubs map[string]StubDebt `json:"stubs"`
				} `json:"state"`
			} `json:"flow"`
		}
		if json.Unmarshal(it.Spec, &w) != nil || w.Unit == nil {
			continue
		}
		spec := *w.Unit
		var state string
		var parked bool
		var wait *WaitState
		switch {
		case it.Phase == domain.PhaseDone:
			state = UnitDone
		case it.Phase == domain.PhaseDropped && spec.Dropped == DroppedUpstream:
			state = UnitSkipped
		case it.Phase == domain.PhaseDropped:
			state = UnitDropped
		case w.Flow == nil || w.Flow.Driver == "":
			state = UnitPending
		default:
			state = UnitRunning
			if w.Flow.State.Wait != nil && w.Flow.State.Wait.Kind == WaitUpstream {
				parked, wait = true, w.Flow.State.Wait
			}
		}
		at[it.ID] = len(out)
		u := UnitFact{ID: spec.ID, Item: it.ID, Title: it.Title, State: state, Phase: it.Phase, Parked: parked, Held: spec.Held, Seq: spec.Seq,
			Weight: spec.Weight, Repo: spec.Repo, Inputs: spec.Inputs, Outputs: spec.Outputs, Scope: spec.Scope, Claims: spec.Claims, FixOf: spec.FixOf,
			Satisfies: spec.Satisfies, FixFor: spec.FixFor, Complexity: spec.Complexity}
		if w.Flow != nil {
			u.Stubs = w.Flow.State.Stubs
		}
		if wait != nil {
			u.Report, u.Defects = wait.Report, wait.Defects
		}
		out = append(out, u)
	}
	for _, e := range edges {
		down, ok1 := at[e.To]
		up, ok2 := at[e.From]
		if ok1 && ok2 {
			out[down].Deps = append(out[down].Deps, out[up].ID)
		}
	}
	slices.SortFunc(out, func(a, b UnitFact) int { return a.Seq - b.Seq })
	return out, nil
}

// readBlob decodes the JSON blob ref into v; false when it cannot be read.
func (s *Service) readBlob(ref string, v any) bool {
	h, err := blobs.ParseRef(ref)
	if err != nil || s.o.Blobs == "" {
		return false
	}
	got, err := blobs.Get(s.o.Blobs, h)
	return err == nil && json.Unmarshal(got.Content, v) == nil
}

// planUnits reads the units of a plan from its blob; nil when it cannot be read.
func (s *Service) planUnits(ref string) []PlanUnit {
	var p Plan
	if !s.readBlob(ref, &p) {
		return nil
	}
	return p.Units
}

// deltaOps reads the ops of a plan revision from its blob; nil when it cannot be read.
func (s *Service) deltaOps(ref string) []PlanOp {
	var p PlanDelta
	if !s.readBlob(ref, &p) {
		return nil
	}
	return p.Ops
}

// putBlob keeps v as a JSON blob (§7.3). A blob written for a transaction that does not commit stays as an orphan file
// of at most MaxAttachBytes: it is not in the ledger, and the same content stored again reuses it (content-addressed).
func (s *Service) putBlob(v any) (blobs.PutResult, int, error) {
	if s.o.Blobs == "" {
		return blobs.PutResult{}, 0, conflict("plans cannot be stored: the blob directory is not set", "report the result without a plan or plan_delta")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return blobs.PutResult{}, 0, err
	}
	put, err := blobs.Put(s.o.Blobs, b)
	return put, len(b), err
}

// storePlan keeps the plan of a turn result in a blob and leaves its reference, digest and size in the result.
func (s *Service) storePlan(p *Plan) error {
	if p == nil {
		return nil
	}
	put, n, err := s.putBlob(Plan{Units: p.Units})
	if err != nil {
		return err
	}
	*p = Plan{Blob: put.Ref, Digest: put.Hash, Bytes: n}
	return nil
}

// storeDelta keeps the ops of a plan revision in a blob and leaves its reference, digest and size in their place.
func (s *Service) storeDelta(p *PlanDelta) error {
	if p == nil || len(p.Ops) == 0 {
		return nil
	}
	put, n, err := s.putBlob(PlanDelta{Ops: p.Ops})
	if err != nil {
		return err
	}
	p.Ops, p.Blob, p.Digest, p.Bytes = nil, put.Ref, put.Hash, n
	return nil
}

// unitIndex maps the unit ids of a flow's plan to their items, seeded from facts.Units when already loaded in the same
// transaction so starting or skipping a unit does not scan all plan units a second time.
type unitIndex struct {
	flow string
	ids  map[string]string
}

func newUnitIndex(flow string, facts []UnitFact) *unitIndex {
	x := &unitIndex{flow: flow}
	if len(facts) > 0 {
		x.ids = make(map[string]string, len(facts))
		for _, u := range facts {
			x.ids[u.ID] = u.Item
		}
	}
	return x
}

func (x *unitIndex) load(tx *store.Tx) error {
	if x.ids != nil {
		return nil
	}
	us, err := items.UnitsOf(tx, x.flow)
	if err != nil {
		return err
	}
	x.ids = map[string]string{}
	for _, it := range us {
		if spec, ok := unitSpecOf(it); ok {
			x.ids[spec.ID] = it.ID
		}
	}
	return nil
}

func (x *unitIndex) item(tx *store.Tx, unit string) (string, error) {
	if err := x.load(tx); err != nil {
		return "", err
	}
	id, ok := x.ids[unit]
	if !ok {
		return "", fmt.Errorf("flow %s: unit %s is not in the plan", x.flow, unit)
	}
	return id, nil
}

// materialize creates the plan's units (kind flow_unit, waiting on their flow) with blocks relations from the units
// each depends on, in one transaction, and records flow.plan_set. Units are created upstream first; a unit the flow
// already has (same id) is kept, so replaying the step creates nothing twice.
func (s *Service) materialize(c *command.Ctx, flow domain.Item, sp Spec, a Action, x *unitIndex) error {
	if err := x.load(c.Tx); err != nil {
		return err
	}
	plain := make([]PlanUnit, len(a.Units))
	for i, u := range a.Units {
		plain[i] = u.PlanUnit
	}
	order, cyc := topoOrder(plain)
	if cyc != "" {
		return fmt.Errorf("flow %s: plan has a cycle at %s", flow.ID, cyc)
	}
	edges := 0
	for _, i := range order {
		u := a.Units[i]
		edges += len(u.Deps)
		if x.ids[u.ID] != "" {
			continue
		}
		if err := s.createUnit(c, flow, sp.Depth, UnitSpec{Rev: 1}, u, x); err != nil {
			return err
		}
	}
	return emitFlow(c, domain.EvFlowPlanSet, flow.ID, fmt.Sprintf("plan set: %d units", len(a.Units)),
		map[string]any{"rev": 1, "units": len(a.Units), "edges": edges, "blob": a.Params["blob"], "digest": a.Params["digest"]})
}

// createUnit creates one laid-out unit (kind flow_unit, waiting on its flow) with blocks relations from the units it
// depends on (already in x), spec.unit from base (rev, fix_of) and the unit, and records it in x.
func (s *Service) createUnit(c *command.Ctx, flow domain.Item, depth int, base UnitSpec, u LaidUnit, x *unitIndex) error {
	ups := make([]string, len(u.Deps))
	for k, dep := range u.Deps {
		if ups[k] = x.ids[dep]; ups[k] == "" {
			return fmt.Errorf("flow %s: unit %s depends on %s, which is not created yet", flow.ID, u.ID, dep)
		}
	}
	base.Flow, base.ID, base.Repo, base.Inputs, base.Outputs, base.Scope = flow.ID, u.ID, u.Repo, u.Inputs, u.Outputs, u.Scope
	base.Claims, base.Contract, base.Held, base.Seq, base.Weight, base.Depth = u.Claims, u.Contract, u.Held, u.Seq, u.Weight, u.Depth
	base.Complexity = u.Complexity
	spec, err := withSpec(nil, "unit", base)
	if err != nil {
		return err
	}
	it, snap, err := items.CreateBlocked(c.Tx, domain.Item{Phase: domain.PhaseWaiting, Kind: domain.KindFlowUnit, Title: u.Title,
		Body: strings.TrimSpace(u.Brief), Priority: flow.Priority, Project: flow.Project, Spec: spec,
		WaitingOn:       &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: flow.ID},
		ItemKernelState: domain.ItemKernelState{ChainDepth: depth}}, flow.ID, ups, c.Now())
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, it.ID); err != nil {
		return err
	}
	if _, err := c.Emit(domain.Event{Type: domain.EvItemCreated, Object: it.ID, Reason: "unit " + u.ID + " of flow " + flow.ID, Payload: snap}); err != nil {
		return err
	}
	x.ids[u.ID] = it.ID
	return nil
}

// startUnit starts one unit of the flow's expand step: the unit item gets spec.flow (a subflow of the unit playbook from
// the same pack, its flow's integration branch, autonomy overrides and role mapping) and opens; flow.started follows.
// The child of a subflow step is a new child item instead (startSubflow).
func (s *Service) startUnit(c *command.Ctx, flow domain.Item, sp *Spec, a Action, x *unitIndex) error {
	sid := cmp.Or(a.Step, sp.State.Step)
	step, _, ok := sp.Graph.Step(sid)
	if !ok {
		return fmt.Errorf("flow %s: unit %s of step %s is not planned", flow.ID, a.Unit, sid)
	}
	if step.Kind() == packs.StepKindSubflow {
		return s.startSubflow(c, flow, sp, step)
	}
	if step.Expand == nil {
		return fmt.Errorf("flow %s: unit %s: step %s is not an expand step", flow.ID, a.Unit, sid)
	}
	id, err := x.item(c.Tx, a.Unit)
	if err != nil {
		return err
	}
	ui, err := items.Get(c.Tx, id)
	if err != nil {
		return err
	}
	if items.IsFlow(ui) || ui.Phase.Terminal() { // started already (a replayed step) or ended
		return nil
	}
	child, err := s.unitFlow(flow, *sp, step.Expand.Unit, a.Unit)
	if err != nil {
		return err
	}
	child.Integration = sp.Integration
	if us, ok := unitSpecOf(ui); ok {
		child.Complexity = us.Complexity
	}
	child.Until = strings.TrimSpace(ui.Title)
	_, it, snap, err := items.Revise(c.Tx, id, "flow.unit_started", c.Now(), func(x *domain.Item) error {
		var err error
		x.Spec, err = withSpec(x.Spec, "flow", child)
		x.Phase, x.WaitingOn = domain.PhaseOpen, nil
		return err
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, id); err != nil {
		return err
	}
	if _, err := c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: id, Reason: "unit " + a.Unit + " of flow " + flow.ID + " started", Payload: snap}); err != nil {
		return err
	}
	return emitFlow(c, domain.EvFlowStarted, it.ID, "unit "+a.Unit+" of flow "+flow.ID, map[string]any{"driver": child.Driver, "playbook": child.Playbook,
		"pack": child.Pack, "budget": child.Budget, "parent_flow": child.ParentFlow, "unit": child.Unit})
}

// unitFlow is spec.flow of a unit or subflow child of flow: the playbook ref of the same pack (a new flow pins the
// pack version it starts with), the flow's autonomy overrides, role settings and StrictRoles, base branches and chain depth.
func (s *Service) unitFlow(flow domain.Item, sp Spec, ref, unit string) (Spec, error) {
	pbPack, _, _ := strings.Cut(sp.Pack, "@")
	pk, pb, err := s.playbook(pbPack + "/" + ref)
	if err != nil {
		return Spec{}, err
	}
	child := playbookSpec(pk, pb)
	child.Origin, child.ParentFlow, child.Unit = OriginUnit, flow.ID, unit
	child.Autonomy, child.StrictRoles, child.Base, child.Bases = sp.Autonomy, sp.StrictRoles, sp.Base, sp.Bases
	child.RoleExecutor, child.RoleOverride, child.Complexity = sp.RoleExecutor, sp.RoleOverride, sp.Complexity
	child.Depth = sp.Depth // a unit runs in its flow's chain
	return child, nil
}

// startSubflow starts the child flow of a subflow step: a child item of the flow with the flow's title and body; the
// step's wait records it.
func (s *Service) startSubflow(c *command.Ctx, flow domain.Item, sp *Spec, step packs.Step) error {
	child, err := s.unitFlow(flow, *sp, step.Subflow, step.ID)
	if err != nil {
		return err
	}
	child.Until = strings.TrimSpace(flow.Title)
	it, err := createFlow(c, domain.Item{Phase: domain.PhaseOpen, Kind: domain.KindTask, Title: flow.Title, Body: flow.Body, Priority: flow.Priority,
		Project: flow.Project, ItemKernelState: domain.ItemKernelState{ChainDepth: sp.Depth}}, flow.ID, child, "subflow "+step.ID+" of flow "+flow.ID)
	if err != nil {
		return err
	}
	if w := sp.State.Wait; w != nil && w.Kind == WaitUnits && w.Ref == step.ID {
		w.Children = []string{it.ID}
	}
	return nil
}

// dropUnit ends a unit item that has not ended, with why in spec.unit.dropped (and satisfies, for an abandoned unit); a
// turn it has in flight is closed (its run stops because its item ended). A skipped unit (dropped already) that a
// revision abandons only gets spec.unit.dropped abandoned and satisfies.
func (s *Service) dropUnit(c *command.Ctx, id, why string, satisfies bool, reason string) error {
	ui, err := items.Get(c.Tx, id)
	if notFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if ui.Phase.Terminal() {
		if us, ok := unitSpecOf(ui); ok && why == DroppedAbandoned && ui.Phase == domain.PhaseDropped && us.Dropped == DroppedUpstream {
			return s.abandonSkipped(c, id, satisfies, reason)
		}
		return nil
	}
	if usp, ok := specOf(ui); ok && usp.State.Turn != nil && usp.State.Turn.ID != "" {
		if err := s.closeTurn(c, usp.State.Turn.ID, "flow_ended"); err != nil {
			return err
		}
	}
	_, _, snap, err := items.Revise(c.Tx, id, "flow.unit_dropped", c.Now(), func(x *domain.Item) error {
		if us, ok := unitSpecOf(*x); ok {
			us.Dropped, us.Satisfies = why, satisfies
			var err error
			if x.Spec, err = withSpec(x.Spec, "unit", us); err != nil {
				return err
			}
		}
		x.Phase, x.WaitingOn, x.Ask = domain.PhaseDropped, nil, nil
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, id); err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: id, Reason: reason, Payload: snap})
	return err
}

// abandonSkipped marks a skipped unit abandoned (spec.unit.dropped abandoned, satisfies): with satisfies its dependents
// start as if it were done.
func (s *Service) abandonSkipped(c *command.Ctx, id string, satisfies bool, reason string) error {
	_, _, snap, err := items.Revise(c.Tx, id, "flow.unit_dropped", c.Now(), func(x *domain.Item) error {
		us, _ := unitSpecOf(*x)
		us.Dropped, us.Satisfies = DroppedAbandoned, satisfies
		var err error
		x.Spec, err = withSpec(x.Spec, "unit", us)
		return err
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, id); err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: id, Reason: reason, Payload: snap})
	return err
}

// skipUnit drops a pending unit a unit it depends on did not get done for.
func (s *Service) skipUnit(c *command.Ctx, a Action, x *unitIndex) error {
	id, err := x.item(c.Tx, a.Unit)
	if err != nil {
		return err
	}
	return s.dropUnit(c, id, DroppedUpstream, false, "unit skipped: a unit it depends on did not get done")
}

// dropUnits ends what a flow started when it ends: every plan unit not ended yet, and the child of the subflow step it
// waited on (before is the flow's state before the step that ended it).
func (s *Service) dropUnits(c *command.Ctx, flow string, before, after Spec) error {
	if w := before.State.Wait; w != nil && w.Kind == WaitUnits && len(w.Children) > 0 {
		if err := s.dropUnit(c, w.Children[0], "", false, "subflow dropped: its flow ended"); err != nil {
			return err
		}
	}
	if p := after.State.Plan; p == nil || p.Rev == 0 {
		return nil
	}
	us, err := items.UnitsOf(c.Tx, flow)
	if err != nil {
		return err
	}
	for _, u := range us {
		if !u.Phase.Terminal() {
			if err := s.dropUnit(c, u.ID, DroppedFlowEnded, false, "unit dropped: its flow ended"); err != nil {
				return err
			}
		}
	}
	return nil
}
