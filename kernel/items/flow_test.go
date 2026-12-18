package items

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// makeFlow writes spec.flow onto id the way the flow engine does (Revise, one item event, one version).
func (e *env) makeFlow(t *testing.T, id string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, _, snap, err := Revise(tx, id, "flow.start", e.now, func(it *domain.Item) error {
			it.Spec = json.RawMessage(`{"flow":{"v":1,"driver":"coordinator","coordinator":"main"},"keep":1}`)
			return nil
		})
		if err != nil {
			return err
		}
		if _, err := command.Bump(tx, id); err != nil {
			return err
		}
		_, err = eventlog.Append(tx, domain.Event{Type: domain.EvItemUpdated, Object: id, Actor: owner.Actor, Payload: snap, At: e.now})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) parent(t *testing.T, child, parent string) {
	t.Helper()
	e.must(t, owner, "item.relate", map[string]any{"from": child, "to": parent, "type": "parent"})
}

func (e *env) explain(t *testing.T, q string, args ...any) string {
	t.Helper()
	var out []string
	if err := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id, parent, unused int64
			var detail string
			if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			out = append(out, detail)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// A child governed by a flow finds it up its parent chain, itself included; an ended flow governs nothing (§6.14 item 27).
func TestActiveFlowAncestor(t *testing.T) {
	e := setup(t)
	flow := e.create(t, owner, map[string]any{"title": "flow"})
	turn := e.create(t, owner, map[string]any{"title": "turn"})
	child := e.create(t, owner, map[string]any{"title": "child"})
	plain := e.create(t, owner, map[string]any{"title": "plain"})
	e.parent(t, turn, flow)
	e.parent(t, child, turn)
	e.makeFlow(t, flow)
	find := func(id string) (string, bool) {
		var f string
		var ok bool
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { f, ok, err = ActiveFlowAncestor(tx, id); return }); err != nil {
			t.Fatal(err)
		}
		return f, ok
	}
	for _, id := range []string{flow, turn, child} {
		if f, ok := find(id); !ok || f != flow {
			t.Errorf("ActiveFlowAncestor(%s) = %q %v, want %s", id, f, ok, flow)
		}
	}
	if _, ok := find(plain); ok {
		t.Error("an item outside any flow is governed")
	}
	e.must(t, owner, "item.transition", map[string]any{"id": flow, "to": "dropped", "reason": "end"})
	if _, ok := find(child); ok {
		t.Error("an ended flow still governs its children")
	}
	if err := e.st.View(bg, Verify); err != nil {
		t.Fatal(err)
	}
}

// INJ-9: the parent-chain query walks item_relations_from and the items primary key, never a scan of either table;
// the active-flow list reads the partial index (§5.4, §3.10 of the W29 design).
func TestFlowQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	plan := e.explain(t, `WITH RECURSIVE up(id, depth) AS (
		SELECT ?1, 0
		UNION ALL
		SELECT r.to_id, up.depth + 1 FROM up JOIN item_relations r ON r.from_id = up.id AND r.type = 'parent'
		WHERE up.depth < ?2)
	SELECT i.id FROM up JOIN items i ON i.id = up.id
	WHERE json_extract(i.data, '$.spec.flow.driver') IS NOT NULL AND i.phase NOT IN ('done', 'dropped')
	ORDER BY up.depth LIMIT 1`, "x", MaxFlowHops)
	for _, bad := range []string{"SCAN items", "SCAN item_relations", "SCAN r", "SCAN i "} {
		if strings.Contains(plan+" ", bad) {
			t.Errorf("ActiveFlowAncestor plan has %q:\n%s", bad, plan)
		}
	}
	if !strings.Contains(plan, "item_relations_from") {
		t.Errorf("ActiveFlowAncestor does not use item_relations_from:\n%s", plan)
	}
	for name, q := range map[string]string{
		"all":     "SELECT data FROM items " + activeFlowsFrom + " ORDER BY id",
		"project": "SELECT data FROM items " + activeFlowsFrom + " AND project = 'p' ORDER BY id",
	} {
		if p := e.explain(t, q); !strings.Contains(p, "USING INDEX items_flow_active") {
			t.Errorf("active flows (%s) do not read items_flow_active:\n%s", name, p)
		}
	}
	a := e.create(t, owner, map[string]any{"title": "a"})
	b := e.create(t, owner, map[string]any{"title": "b"})
	e.must(t, owner, "item.relate", map[string]any{"from": a, "key": "pr:101"})
	e.must(t, owner, "item.relate", map[string]any{"from": b, "key": "pr:102"})
	var got map[string][]string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		got, err = CorrelationsMany(tx, []string{a, b})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got[a]) != 1 || got[a][0] != "pr:101" || len(got[b]) != 1 || got[b][0] != "pr:102" {
		t.Fatalf("CorrelationsMany = %v, want pr:101 and pr:102", got)
	}
	plan = e.explain(t, correlationsManySQL(2), a, b)
	if strings.Contains(plan, "SCAN") || strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("CorrelationsMany plan should use PK seek without SCAN/TEMP B-TREE:\n%s", plan)
	}
}

// spec.flow is the flow engine's on any item, and spec.turn and spec.result on a turn: item.create drops them and
// item.update keeps the stored values whatever the caller writes; the rest of the spec, and spec.result of other kinds
// (a routine's result), is the caller's.
func TestKernelSpecKeysAreKept(t *testing.T) {
	e := setup(t)
	id := e.create(t, owner, map[string]any{"spec": map[string]any{"flow": map[string]any{"driver": "coordinator"}, "result": 1, "mine": 2}})
	if got := string(e.get(t, id).Spec); got != `{"mine":2,"result":1}` {
		t.Fatalf("create kept spec.flow or dropped a task's own result: %s", got)
	}
	e.makeFlow(t, id)
	e.must(t, owner, "item.update", map[string]any{"id": id, "spec": map[string]any{"flow": map[string]any{"driver": "playbook"}, "turn": 1, "keep": 3}})
	var s map[string]json.RawMessage
	_ = json.Unmarshal(e.get(t, id).Spec, &s)
	if string(s["flow"]) != `{"v":1,"driver":"coordinator","coordinator":"main"}` || string(s["turn"]) != "1" || string(s["keep"]) != "3" {
		t.Fatalf("update changed spec.flow: %s", e.get(t, id).Spec)
	}
	if err := e.st.View(bg, Verify); err != nil {
		t.Fatal(err)
	}
}

// internal creates a kernel-internal item under parent the way the flow engine does (Create, one event, one version).
func (e *env) internal(t *testing.T, kind domain.Kind, parent string, phase domain.Phase, spec string) string {
	t.Helper()
	var id string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		it := domain.Item{Kind: kind, Phase: phase, Title: string(kind), Spec: json.RawMessage(spec)}
		if phase == domain.PhaseWaiting {
			it.WaitingOn = &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: parent}
		}
		it, snap, err := Create(tx, it, parent, e.now)
		if err != nil {
			return err
		}
		id = it.ID
		if _, err := command.Bump(tx, id); err != nil {
			return err
		}
		_, err = eventlog.Append(tx, domain.Event{Type: domain.EvItemCreated, Object: id, Actor: owner.Actor, Payload: snap, At: e.now})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func reason(err error) string {
	var de *domain.Error
	if errors.As(err, &de) {
		return de.Reason
	}
	return ""
}

// T-KIND: turns and plan units are made by the flow engine only; item.create refuses both (exit 6, engine_owned).
func TestCreateRefusesInternalKinds(t *testing.T) {
	e := setup(t)
	for _, k := range InternalKinds {
		_, err := e.do(owner, "item.create", map[string]any{"title": "t", "kind": k})
		if exit(err) != domain.ExitConflict || reason(err) != domain.ReasonEngineOwned {
			t.Errorf("item.create %s: %v, want 6 engine_owned", k, err)
		}
	}
}

// T-KIND: a plan unit's phase and spec.unit are the flow engine's: transition and an update that rewrites spec.unit are
// refused (engine_owned); other fields, and a spec edit that leaves unit out, are written as before.
func TestPlanUnitPhaseAndSpecAreEngineOwned(t *testing.T) {
	e := setup(t)
	flow := e.create(t, owner, map[string]any{"title": "flow"})
	unit := e.internal(t, domain.KindFlowUnit, flow, domain.PhaseWaiting, `{"unit":{"id":"u1","step":"a"},"mine":1}`)
	for name, try := range map[string]func() error{
		"transition": func() error {
			_, err := e.do(owner, "item.transition", map[string]any{"id": unit, "to": "dropped", "reason": "r"})
			return err
		},
		"update spec.unit": func() error {
			_, err := e.do(owner, "item.update", map[string]any{"id": unit, "spec": map[string]any{"unit": map[string]any{"id": "u2"}}})
			return err
		},
		"update spec.unit to null": func() error {
			_, err := e.do(owner, "item.update", map[string]any{"id": unit, "spec": json.RawMessage(`{"unit":null}`)})
			return err
		},
		"promote": func() error {
			_, err := e.do(owner, "item.promote", map[string]any{"id": unit})
			return err
		},
	} {
		if err := try(); exit(err) != domain.ExitConflict && exit(err) != domain.ExitUsage {
			t.Errorf("%s of a unit: %v, want refused", name, err)
		} else if name != "promote" && reason(err) != domain.ReasonEngineOwned {
			t.Errorf("%s of a unit: reason %q, want engine_owned", name, reason(err))
		}
	}
	e.must(t, owner, "item.update", map[string]any{"id": unit, "title": "renamed", "spec": map[string]any{"mine": 2}})
	// Writing the same unit back with its keys in another order and other spacing is not a change.
	e.must(t, owner, "item.update", map[string]any{"id": unit, "spec": json.RawMessage(`{"mine":2, "unit":{"step":"a", "id":"u1"}}`)})
	if got := e.get(t, unit); got.Title != "renamed" || got.Phase != domain.PhaseWaiting {
		t.Fatalf("unit after update: %q %s %s", got.Title, got.Spec, got.Phase)
	}
	e.verify(t)
}

// EngineOwned is the active-flow predicate the deciders used before, extended to plan units.
func TestEngineOwned(t *testing.T) {
	flow := json.RawMessage(`{"flow":{"driver":"playbook"}}`)
	for _, c := range []struct {
		it   domain.Item
		want bool
	}{
		{domain.Item{Kind: domain.KindTask, Phase: domain.PhaseOpen}, false},
		{domain.Item{Kind: domain.KindTask, Phase: domain.PhaseOpen, Spec: flow}, true},
		{domain.Item{Kind: domain.KindTask, Phase: domain.PhaseDone, Spec: flow}, false},
		{domain.Item{Kind: domain.KindFlowTurn, Phase: domain.PhaseOpen}, true},
		{domain.Item{Kind: domain.KindFlowTurn, Phase: domain.PhaseDone}, false},
		{domain.Item{Kind: domain.KindFlowUnit, Phase: domain.PhaseWaiting}, true},
		{domain.Item{Kind: domain.KindFlowUnit, Phase: domain.PhaseDropped}, false},
	} {
		if got := EngineOwned(c.it); got != c.want {
			t.Errorf("EngineOwned(%s %s spec=%s) = %v", c.it.Kind, c.it.Phase, c.it.Spec, got)
		}
	}
}

// T-KIND (Q1 = A): a browsing read leaves plan units out unless it asks for the kind; the zero Filter and InPhases
// without browse read every item.
func TestBrowseLeavesUnitsOut(t *testing.T) {
	e := setup(t)
	flow := e.create(t, owner, map[string]any{"title": "flow", "phase": "open"})
	unit := e.internal(t, domain.KindFlowUnit, flow, domain.PhaseOpen, `{}`)
	turn := e.internal(t, domain.KindFlowTurn, unit, domain.PhaseOpen, `{}`)
	ids := func(f func(tx *store.Tx) ([]domain.Item, error)) (out []string) {
		if err := e.st.View(bg, func(tx *store.Tx) error {
			its, err := f(tx)
			for _, it := range its {
				out = append(out, it.ID)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	all := []string{flow, unit, turn}
	slices.Sort(all)
	noUnit := slices.DeleteFunc(slices.Clone(all), func(s string) bool { return s == unit })
	for name, c := range map[string]struct {
		f    func(tx *store.Tx) ([]domain.Item, error)
		want []string
	}{
		"Filter{}": {func(tx *store.Tx) ([]domain.Item, error) { return List(tx, Filter{}) }, all},
		"Browse":   {func(tx *store.Tx) ([]domain.Item, error) { return List(tx, Filter{Browse: true}) }, noUnit},
		"Browse kind=unit": {func(tx *store.Tx) ([]domain.Item, error) {
			return List(tx, Filter{Browse: true, Kind: domain.KindFlowUnit})
		}, []string{unit}},
		"InPhases":          {func(tx *store.Tx) ([]domain.Item, error) { return InPhases(tx, false, domain.PhaseOpen) }, all},
		"InPhases browse":   {func(tx *store.Tx) ([]domain.Item, error) { return InPhases(tx, true, domain.PhaseOpen) }, noUnit},
		"UnitsOf":           {func(tx *store.Tx) ([]domain.Item, error) { return UnitsOf(tx, flow) }, []string{unit}},
		"UnitsOf of a unit": {func(tx *store.Tx) ([]domain.Item, error) { return UnitsOf(tx, unit) }, nil},
	} {
		if got := ids(c.f); !slices.Equal(got, c.want) {
			t.Errorf("%s = %v, want %v", name, got, c.want)
		}
	}
}

// The subtree purge goes down kernel-internal items only: a flow's units, its turns and a unit's turns, never an
// ordinary child or what is below it.
func TestInternalSubtree(t *testing.T) {
	e := setup(t)
	flow := e.create(t, owner, map[string]any{"title": "flow"})
	unit := e.internal(t, domain.KindFlowUnit, flow, domain.PhaseWaiting, `{}`)
	turn := e.internal(t, domain.KindFlowTurn, flow, domain.PhaseDone, `{}`)
	unitTurn := e.internal(t, domain.KindFlowTurn, unit, domain.PhaseOpen, `{}`)
	child := e.create(t, owner, map[string]any{"title": "child"})
	e.parent(t, child, flow)
	e.internal(t, domain.KindFlowTurn, child, domain.PhaseOpen, `{}`) // below an ordinary child: not the flow's
	var got []string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { got, err = InternalSubtree(tx, flow); return }); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{unit, turn, unitTurn}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("InternalSubtree = %v, want %v", got, want)
	}
}

// V2: the unit, dependency and subtree reads go through item_relations_to and the items primary key, without a scan or a temp b-tree.
func TestUnitQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	for name, plan := range map[string]string{
		"UnitsOf":         e.explain(t, "SELECT data FROM items "+unitsOfWhere, "f", domain.RelParent, domain.KindFlowUnit),
		"InternalSubtree": e.explain(t, internalSubtreeSQL, "f", InternalKinds[0], InternalKinds[1], MaxFlowHops),
		"UnitEdges":       e.explain(t, unitEdgesSQL, domain.RelBlocks, "f", domain.RelParent),
	} {
		for _, bad := range []string{"SCAN items", "SCAN item_relations", "SCAN r", "SCAN i ", "TEMP B-TREE"} {
			if strings.Contains(plan+" ", bad) {
				t.Errorf("%s plan has %q:\n%s", name, bad, plan)
			}
		}
		if !strings.Contains(plan, "item_relations_to") {
			t.Errorf("%s does not use item_relations_to:\n%s", name, plan)
		}
	}
}
