package items

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// V2 (blueprint §8.2): the plan's structural queries read through indexes only. UnitsOf and the unit edges go through
// item_relations_to and the items primary key, a unit's direct downstream through an index on its from_id (the
// covering item_relations_from), the internal subtree through item_relations_to; none scans items or item_relations
// or sorts in a temporary B-tree.
func TestPlanQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	for name, q := range map[string]struct {
		sql   string
		args  []any
		index string
	}{
		"UnitsOf":         {"SELECT data, created_at, updated_at FROM items " + unitsOfWhere, []any{"itm_f", domain.RelParent, domain.KindFlowUnit}, "item_relations_to"},
		"UnitEdges":       {unitEdgesSQL, []any{domain.RelBlocks, "itm_f", domain.RelParent}, "item_relations_to"},
		"RelatedTo":       {relatedToSQL, []any{domain.RelBlocks, "itm_u"}, "item_relations_from"},
		"InternalSubtree": {internalSubtreeSQL, []any{"itm_f", InternalKinds[0], InternalKinds[1], MaxFlowHops}, "item_relations_to"},
	} {
		var steps []string
		if err := e.st.View(bg, func(tx *store.Tx) error {
			r, err := tx.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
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
				steps = append(steps, detail)
			}
			return r.Err()
		}); err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(steps, "\n")
		for _, s := range steps {
			// A CTE's seed and own rows (sub) are scanned by design; any other SCAN reads a whole table.
			if strings.HasPrefix(s, "SCAN ") && s != "SCAN CONSTANT ROW" && !strings.HasPrefix(s, "SCAN sub") || strings.Contains(s, "USE TEMP B-TREE") {
				t.Errorf("%s: %q\n%s", name, s, plan)
			}
		}
		if !strings.Contains(plan, q.index) {
			t.Errorf("%s does not use %s:\n%s", name, q.index, plan)
		}
	}
}
