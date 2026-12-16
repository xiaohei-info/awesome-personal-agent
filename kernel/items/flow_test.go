package items

import (
	"encoding/json"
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
	turn := e.create(t, owner, map[string]any{"kind": "flow_turn", "spec": map[string]any{"turn": map[string]any{"no": 1}, "result": 1}})
	if got := string(e.get(t, turn).Spec); got != `{}` {
		t.Fatalf("create kept a turn's kernel keys: %s", got)
	}
	if err := e.st.View(bg, Verify); err != nil {
		t.Fatal(err)
	}
}
