package flow

import (
	"context"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The plan read model: rows by depth then submission order with the current depth after a revision, state and repo
// filters with a cursor, a unit's detail with its dependents, and the revision history from the events.
func TestPlanViews(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema"}, {ID: "u2", Title: "api", Deps: []string{"u1"}}})})
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "reason": "the ui was missed", "ops": []any{
		map[string]any{"op": OpAddUnit, "id": "u3", "title": "ui", "brief": "the ui", "purpose": PurposeScope, "held": true, "contract": map[string]any{"objective": "ui", "source_of_truth": []string{}, "non_goals": []string{}, "verification_notes": "v"}},
		map[string]any{"op": OpAddDep, "from": "u2", "to": "u3"}}})
	e.sync()

	read := func(f func(tx *store.Tx) error) {
		t.Helper()
		if err := e.st.View(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
	var all, page1, page2, pending PlanView
	read(func(tx *store.Tx) (err error) {
		if all, err = e.f.PlanView(tx, y, PlanFilter{}); err != nil {
			return err
		}
		if page1, err = e.f.PlanView(tx, y, PlanFilter{Limit: 2}); err != nil {
			return err
		}
		if page2, err = e.f.PlanView(tx, y, PlanFilter{Limit: 2, Cursor: page1.NextCursor}); err != nil {
			return err
		}
		pending, err = e.f.PlanView(tx, y, PlanFilter{State: UnitPending})
		return err
	})
	ids := func(rs []PlanRow) (out []string) {
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	if all.Rev != 2 || all.Total != 3 || !slices.Equal(ids(all.Units), []string{"u1", "u2", "u3"}) || all.Units[2].Depth != 2 || !all.Units[2].Held ||
		all.Units[0].Weight != 2 || all.Counts[UnitPending] != 2 || all.NextCursor != "" {
		t.Fatalf("whole plan: %+v", all)
	}
	if !slices.Equal(ids(page1.Units), []string{"u1", "u2"}) || page1.NextCursor == "" || !slices.Equal(ids(page2.Units), []string{"u3"}) || page2.NextCursor != "" {
		t.Fatalf("pages: %+v / %+v", page1, page2)
	}
	if !slices.Equal(ids(pending.Units), []string{"u2", "u3"}) || pending.Total != 2 || pending.Counts[UnitRunning] != 1 {
		t.Fatalf("pending only: %+v", pending)
	}

	var u2, u3 PlanUnitView
	var revs []PlanRevision
	read(func(tx *store.Tx) (err error) {
		if u2, err = e.f.PlanUnit(tx, y, "u2"); err != nil {
			return err
		}
		if u3, err = e.f.PlanUnit(tx, y, all.Units[2].Item); err != nil { // by item id too
			return err
		}
		revs, _, err = e.f.PlanRevisions(tx, y, "", 0)
		return err
	})
	if !slices.Equal(u2.Dependents, []string{"u3"}) || u2.Progress != nil || u3.ID != "u3" || u3.Body != "the ui" || string(u3.Contract) != `{"non_goals":[],"objective":"ui","source_of_truth":[],"verification_notes":"v"}` || u3.Rev != 2 {
		t.Fatalf("units: u2 %+v u3 %+v", u2, u3)
	}
	if len(revs) != 2 || revs[0].Type != domain.EvFlowPlanSet || revs[1].Type != domain.EvFlowPlanAmended || revs[1].By == "" {
		t.Fatalf("revisions: %+v", revs)
	}

	for name, f := range map[string]func(tx *store.Tx) error{
		"bad state":  func(tx *store.Tx) error { _, err := e.f.PlanView(tx, y, PlanFilter{State: "parked"}); return err },
		"bad cursor": func(tx *store.Tx) error { _, err := e.f.PlanView(tx, y, PlanFilter{Cursor: "x"}); return err },
		"neg cursor": func(tx *store.Tx) error { _, err := e.f.PlanView(tx, y, PlanFilter{Cursor: "-1.0"}); return err },
		"over limit": func(tx *store.Tx) error {
			_, err := e.f.PlanView(tx, y, PlanFilter{Limit: MaxPlanPage + 1})
			return err
		},
		"no unit":     func(tx *store.Tx) error { _, err := e.f.PlanUnit(tx, y, "u9"); return err },
		"not a flow":  func(tx *store.Tx) error { _, err := e.f.PlanView(tx, u2.Item, PlanFilter{State: ""}); return err },
		"bad rev cur": func(tx *store.Tx) error { _, _, err := e.f.PlanRevisions(tx, y, "-1", 0); return err },
	} {
		want := domain.CodeInvalidRequest
		if name == "no unit" || name == "not a flow" {
			want = domain.CodeNotFound
		}
		read(func(tx *store.Tx) error {
			if de, ok := f(tx).(*domain.Error); !ok || de.Code != want {
				t.Errorf("%s: %v", name, f(tx))
			}
			return nil
		})
	}

	// A unit abandoned before it started has no flow of its own: its detail carries no progress.
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 2, "reason": "the ui moves out", "ops": []any{
		map[string]any{"op": OpAbandon, "unit": "u3"}}})
	e.sync()
	read(func(tx *store.Tx) (err error) { u3, err = e.f.PlanUnit(tx, y, "u3"); return })
	if u3.State != UnitDropped || u3.Progress != nil {
		t.Fatalf("u3 abandoned before start: state %s progress %+v", u3.State, u3.Progress)
	}
}
