package eventlog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// plan returns SQLite's query plan for q (one line per step).
func plan(t *testing.T, s *store.Store, q string, args ...any) string {
	t.Helper()
	var out []string
	if err := s.View(ctx, func(tx *store.Tx) error {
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

func payloadEv(typ, obj, payload string, actor domain.Actor) domain.Event {
	return domain.Event{Type: typ, Object: obj, Actor: actor, Payload: json.RawMessage(payload)}
}

// LaunchOf finds a run's launch event by the run it launched or, earlier, by the run that wrote it; ReadDisposedFor
// finds the dispositions naming an item alone or in a list. Both read through the version-20 partial indexes, as do
// queries by type.
func TestLaunchAndDisposedLookupsUseIndexes(t *testing.T) {
	s := open(t)
	runActor := domain.Actor{Type: domain.ActorAgent, Principal: "a", Via: domain.ViaCLI, Run: "run_by"}
	appendAll(t, s,
		payloadEv("item.updated", "itm_1", `{"run_id":"run_1"}`, human), // not a launch type
		payloadEv("background.launched", "itm_1", `{"run_id":"run_1"}`, human),
		payloadEv("delegation.dispatched", "itm_2", `{"dispatch":{"run":"run_2"}}`, human),
		payloadEv("resume.launched", "itm_3", `{"run_id":"run_x"}`, runActor),
		payloadEv("inbound.disposed", "sev_1", `{"item":"itm_9"}`, human),
		payloadEv("inbound.disposed", "sev_2", `{"items":["itm_8","itm_9"]}`, human),
		payloadEv("inbound.disposed", "sev_3", `{"item":"itm_7"}`, human),
	)
	err := s.View(ctx, func(tx *store.Tx) error {
		for run, want := range map[string]string{"run_1": "background.launched", "run_2": "delegation.dispatched", "run_by": "resume.launched"} {
			en, ok, err := LaunchOf(tx, run)
			if err != nil || !ok || en.Event.Type != want {
				t.Errorf("LaunchOf(%s) = %v %v %v", run, en.Event.Type, ok, err)
			}
		}
		if _, ok, _ := LaunchOf(tx, "run_none"); ok {
			t.Error("unknown run found")
		}
		es, err := ReadDisposedFor(tx, "itm_9")
		if err != nil || len(es) != 2 || es[0].Event.Object != "sev_1" || es[1].Event.Object != "sev_2" {
			t.Errorf("ReadDisposedFor = %+v %v", es, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for q, idx := range map[string]string{
		"SELECT seq FROM eventlog_event WHERE type = 'health.alert' AND seq > 0 ORDER BY seq":                       "eventlog_event_type",
		"SELECT seq FROM eventlog_event WHERE " + launchTypes + " AND " + launchRunExpr + " = 'run_1' ORDER BY seq": "eventlog_event_launch",
		"SELECT seq FROM eventlog_event WHERE " + disposedLive + " AND " + disposedItemExpr + " = 'itm_9'":          "eventlog_event_disposed_item",
		// Either partial index serves the list branch; which one the planner picks depends on table statistics.
		"SELECT seq FROM eventlog_event WHERE " + disposedLive + " AND " + disposedMulti: "USING INDEX eventlog_event_",
	} {
		if p := plan(t, s, q); !strings.Contains(p, idx) || strings.Contains(p, "SCAN eventlog_event") {
			t.Errorf("%s\nplan: %s\nwant index %s", q, p, idx)
		}
	}
}

// Reverted reads the revert events of a page of objects through eventlog_event_object, not by scanning every item
// update through eventlog_event_type (the planner's choice without table statistics when type is indexable).
func TestRevertedUsesObjectIndex(t *testing.T) {
	s := open(t)
	appendAll(t, s,
		payloadEv("item.updated", "itm_1", `{"op":"update"}`, human),
		payloadEv("item.updated", "itm_1", `{"op":"revert","reverts":1}`, human),
	)
	if err := s.View(ctx, func(tx *store.Tx) error {
		rev, err := Reverted(tx, []string{"itm_1", "itm_2"})
		if err != nil || !rev[1] || len(rev) != 1 {
			t.Errorf("Reverted = %v %v", rev, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := plan(t, s, revertedSQL(2), "itm_1", "itm_2")
	if !strings.Contains(p, "eventlog_event_object") || strings.Contains(p, "eventlog_event_type") || strings.Contains(p, "SCAN eventlog_event") {
		t.Errorf("plan: %s\nwant index eventlog_event_object", p)
	}
}

// MaterialRevisionOutcome resolves revised, rejected and rebased outcomes through eventlog_event_object in reverse
// seq order without temp sorting or scanning eventlog_event_type.
func TestMaterialRevisionOutcomeUsesObjectIndex(t *testing.T) {
	s := open(t)
	appendAll(t, s,
		payloadEv(domain.EvMaterialRevisionProposed, "mat_1", `{"revision":{"id":"rev_1"}}`, human),
		payloadEv(domain.EvMaterialRevised, "mat_1", `{"revision":{"id":"rev_1"}}`, human),
		payloadEv(domain.EvMaterialRevisionProposed, "mat_1", `{"revision":{"id":"rev_2"}}`, human),
		payloadEv("material.revision_rejected", "mat_1", `{"revision":{"id":"rev_2"}}`, human),
		payloadEv(domain.EvMaterialRevisionProposed, "mat_1", `{"revision":{"id":"rev_3"}}`, human),
		payloadEv(domain.EvMaterialRevisionProposed, "mat_1", `{"revision":{"id":"rev_4"},"rebased_from":"rev_3"}`, human),
	)
	if err := s.View(ctx, func(tx *store.Tx) error {
		if typ, rev, ok, err := MaterialRevisionOutcome(tx, "mat_1", "rev_1"); err != nil || !ok || typ != domain.EvMaterialRevised || rev != "rev_1" {
			t.Errorf("rev_1 = %q %q %v %v", typ, rev, ok, err)
		}
		if typ, rev, ok, err := MaterialRevisionOutcome(tx, "mat_1", "rev_2"); err != nil || !ok || typ != "material.revision_rejected" || rev != "rev_2" {
			t.Errorf("rev_2 = %q %q %v %v", typ, rev, ok, err)
		}
		if typ, rev, ok, err := MaterialRevisionOutcome(tx, "mat_1", "rev_3"); err != nil || !ok || typ != domain.EvMaterialRevisionProposed || rev != "rev_4" {
			t.Errorf("rev_3 = %q %q %v %v", typ, rev, ok, err)
		}
		// Plain proposed event (no rebased_from) is not an outcome for rev_4.
		if typ, rev, ok, err := MaterialRevisionOutcome(tx, "mat_1", "rev_4"); err != nil || ok {
			t.Errorf("rev_4 = %q %q %v %v, want not found", typ, rev, ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := plan(t, s, materialRevisionOutcomeSQL, "mat_1", "rev_1", "rev_1")
	if !strings.Contains(p, "eventlog_event_object") || strings.Contains(p, "eventlog_event_type") || strings.Contains(p, "SCAN eventlog_event") || strings.Contains(p, "TEMP B-TREE") {
		t.Errorf("plan: %s\nwant reverse scan on eventlog_event_object without temp B-tree", p)
	}
}

// V2 (blueprint §8.2): a flow's plan revisions (QueryBefore by object and type, newest first) are an index search,
// without scanning the log or sorting in a temporary B-tree. Without table statistics SQLite picks eventlog_event_type
// (type, seq) here rather than the object index the blueprint names; the type is rare (one event per revision).
func TestPlanRevisionsUseAnIndex(t *testing.T) {
	s := open(t)
	appendAll(t, s, payloadEv(domain.EvFlowPlanAmended, "itm_f", `{"rev":2}`, human), payloadEv(domain.EvFlowPlanAmended, "itm_g", `{"rev":2}`, human))
	if err := s.View(ctx, func(tx *store.Tx) error {
		es, err := QueryBefore(tx, Filter{Object: "itm_f", Type: domain.EvFlowPlanAmended}, 0, 10)
		if err != nil || len(es) != 1 {
			t.Errorf("QueryBefore = %d %v", len(es), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := plan(t, s, "SELECT "+cols+" FROM eventlog_event WHERE seq < ? AND object = ? AND type = ? ORDER BY seq DESC LIMIT ?", int64(1<<62), "itm_f", domain.EvFlowPlanAmended, 10)
	if !strings.HasPrefix(p, "SEARCH eventlog_event USING") || strings.Contains(p, "SCAN eventlog_event") || strings.Contains(p, "TEMP B-TREE") {
		t.Errorf("plan: %s\nwant an index search only", p)
	}
}

// RunRecorded finds a run's end on its object, by the run that wrote it or the run_id it names, unless a later
// run.reattached of that run supersedes it; it reads through eventlog_event_object.
func TestRunRecorded(t *testing.T) {
	s := open(t)
	byRun := domain.Actor{Type: domain.ActorAgent, Principal: "a", Via: domain.ViaCLI, Run: "run_a"}
	appendAll(t, s,
		payloadEv("run.finished", "itm_1", `{}`, byRun),
		payloadEv("run.finished", "itm_2", `{"run_id":"run_b"}`, human),
		payloadEv("run.finished", "itm_3", `{"run_id":"run_c"}`, human),
		payloadEv("run.reattached", "itm_3", `{"run_id":"run_c"}`, human),
	)
	if err := s.View(ctx, func(tx *store.Tx) error {
		for _, c := range []struct {
			object, run string
			want        bool
		}{{"itm_1", "run_a", true}, {"itm_2", "run_b", true}, {"itm_3", "run_c", false}, {"itm_2", "run_a", false}} {
			if got, err := RunRecorded(tx, c.object, "run.finished", c.run); err != nil || got != c.want {
				t.Errorf("RunRecorded(%s, %s) = %v %v, want %v", c.object, c.run, got, err, c.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p := plan(t, s, runRecordedSQL, "itm_1", "run.finished", "run.reattached", "run_a", "run_a"); !strings.Contains(p, "eventlog_event_object") {
		t.Fatalf("plan: %s", p)
	}
}
