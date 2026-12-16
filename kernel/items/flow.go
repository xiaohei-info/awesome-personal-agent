package items

import (
	"bytes"
	"encoding/json"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// KernelSpecKeys are the keys inside an item's spec that only the flow engine writes (§6.3, W29): spec.flow on any
// item, spec.turn and spec.result on a turn (kind flow_turn; other kinds, such as routines, keep their own spec.result).
// item.create drops them, item.update keeps the stored values whatever the caller sends, and a pack's kind schema is
// checked without spec.flow (a schema may forbid unknown keys).
func KernelSpecKeys(kind domain.Kind) []string {
	if kind == domain.KindFlowTurn {
		return []string{"flow", "turn", "result"}
	}
	return []string{"flow"}
}

// activeFlow is the condition of the partial index items_flow_active; a query repeats it verbatim so the planner uses
// the index.
const activeFlow = `json_extract(data, '$.spec.flow.driver') IS NOT NULL AND phase NOT IN ('done', 'dropped')`

// MaxFlowHops bounds walks up the flow/parent chain (ActiveFlowAncestor, originSessionOf). It is larger than the
// chain depth limit plus the subflow nesting (3); parent relations cannot form cycles, this only guards bad data.
const MaxFlowHops = 16

// ActiveFlowAncestor returns id itself or the nearest item up its parent chain that is an active flow (it has
// spec.flow and is not done or dropped) (§6.14 item 27, W29). It reads only structure, no identity: Delivery,
// follow-up messages and the flow engine share it. One recursive query through item_relations_from and the items
// primary key.
func ActiveFlowAncestor(tx *store.Tx, id string) (flow string, ok bool, err error) {
	err = scanOne(tx, &flow, `WITH RECURSIVE up(id, depth) AS (
		SELECT ?1, 0
		UNION ALL
		SELECT r.to_id, up.depth + 1 FROM up JOIN item_relations r ON r.from_id = up.id AND r.type = 'parent'
		WHERE up.depth < ?2)
	SELECT i.id FROM up JOIN items i ON i.id = up.id
	WHERE json_extract(i.data, '$.spec.flow.driver') IS NOT NULL AND i.phase NOT IN ('done', 'dropped')
	ORDER BY up.depth LIMIT 1`, id, MaxFlowHops)
	return flow, flow != "", err
}

// activeFlowsFrom reads through the partial index explicitly: without statistics the planner would rather walk the
// primary key for ORDER BY id, a scan of the whole table (§3.10 of the W29 design).
const activeFlowsFrom = "INDEXED BY items_flow_active WHERE " + activeFlow

// ActiveFlows returns the active flows, ordered by id, read through the partial index items_flow_active.
func ActiveFlows(tx *store.Tx) ([]domain.Item, error) {
	return query(tx, activeFlowsFrom+" ORDER BY id")
}

// ActiveFlowsOf returns the active flows of a project (empty for items without one), read through the same index.
func ActiveFlowsOf(tx *store.Tx, project string) ([]domain.Item, error) {
	return query(tx, activeFlowsFrom+" AND project = ? ORDER BY id", project)
}

// IsFlow reports whether it carries spec.flow (a flow item, active or not).
func IsFlow(it domain.Item) bool {
	var s struct {
		Flow *struct {
			Driver string `json:"driver"`
		} `json:"flow"`
	}
	return len(bytes.TrimSpace(it.Spec)) > 0 && json.Unmarshal(it.Spec, &s) == nil && s.Flow != nil && s.Flow.Driver != ""
}

// ActiveFlow reports whether it is a flow that is not done or dropped.
func ActiveFlow(it domain.Item) bool { return !it.Phase.Terminal() && IsFlow(it) }

func scanOne(tx *store.Tx, dst *string, sql string, args ...any) error {
	r, err := tx.Query(sql, args...)
	if err != nil {
		return err
	}
	defer r.Close()
	if r.Next() {
		if err := r.Scan(dst); err != nil {
			return err
		}
	}
	return r.Err()
}

// withoutKernelKeys returns spec without the flow engine's keys for kind; a spec that is not a JSON object is returned as is.
func withoutKernelKeys(kind domain.Kind, spec json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if len(bytes.TrimSpace(spec)) == 0 || json.Unmarshal(spec, &m) != nil || m == nil {
		return spec
	}
	found := false
	for _, k := range KernelSpecKeys(kind) {
		if _, ok := m[k]; ok {
			delete(m, k)
			found = true
		}
	}
	if !found {
		return spec
	}
	b, _ := json.Marshal(m)
	return b
}

// keepKernelKeys carries cur's kernel keys into next and drops any the caller wrote that cur does not have, so an
// edit with a stale or forged spec cannot roll back or forge the flow engine's state (§6.3).
func keepKernelKeys(kind domain.Kind, cur, next json.RawMessage) (json.RawMessage, error) {
	var curMap, nextMap map[string]json.RawMessage
	if len(bytes.TrimSpace(cur)) > 0 {
		_ = json.Unmarshal(cur, &curMap)
	}
	if len(bytes.TrimSpace(next)) > 0 && !bytes.Equal(bytes.TrimSpace(next), []byte("null")) {
		if err := json.Unmarshal(next, &nextMap); err != nil {
			return next, invalid("spec must be a JSON object")
		}
	}
	changed := false
	for _, k := range KernelSpecKeys(kind) {
		cv, inCur := curMap[k]
		nv, inNext := nextMap[k]
		switch {
		case inCur && (!inNext || !bytes.Equal(cv, nv)):
			if nextMap == nil {
				nextMap = map[string]json.RawMessage{}
			}
			nextMap[k], changed = cv, true
		case !inCur && inNext:
			delete(nextMap, k)
			changed = true
		}
	}
	if !changed {
		return next, nil
	}
	return json.Marshal(nextMap)
}
