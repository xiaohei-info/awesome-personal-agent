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
