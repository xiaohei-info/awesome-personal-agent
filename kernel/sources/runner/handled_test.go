package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// handledStore holds n events, one every step back from now, cycling through the dispositions (digest, ignored,
// proposed, pending, attached, unjudged, alerted, expired) and types (every seventh a conversation window); every tenth
// carries a List-Id header.
func handledStore(t *testing.T, n int, now time.Time, step time.Duration) *store.Store {
	t.Helper()
	reg := store.NewRegistry()
	if err := reg.Register(Module); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	disp := []domain.Disposition{domain.DispositionDigest, domain.DispositionIgnored, domain.DispositionProposed, domain.DispositionPending, domain.DispositionAttached,
		domain.DispositionUnjudged, domain.DispositionAlerted, domain.DispositionExpired}
	if err := st.Update(bg, func(tx *store.Tx) error {
		for i := range n { // oldest first, as events are recorded
			id := fmt.Sprintf("ev_%06d", i)
			at := now.Add(-time.Duration(n-1-i) * step).UnixNano()
			typ := "mail.received"
			if i%7 == 6 {
				typ = domain.ConversationWindow
			}
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition) VALUES ('d', ?, ?, 'src', 'r', ?, 'subject', '', 'BODY', '', ?, '["k"]', 'a@b.example', 1, ?, ?)`,
				id, id, typ, at, at, string(disp[i%len(disp)])); err != nil {
				return err
			}
			if i%10 == 0 {
				if _, err := tx.Exec(`INSERT INTO sources_runner_event_part (event_id, part, media_type, bytes, sha256, content) VALUES (?, 'headers', 'application/json', 0, '', ?)`,
					id, []byte(`{"List-Id":"<club.lists.example>","To":"me"}`)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// HandledSince returns exactly the handled events of the window, with their List-Id, and reads them as one primary key
// range: no table scan and no temporary sort, also with many events outside the window.
func TestHandledSinceReadsTheWindowByKeyRange(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	const n, step = 20000, 7 * time.Minute // about 97 days of events
	st := handledStore(t, n, now, step)
	from := now.Add(-14 * 24 * time.Hour)
	want, lists := 0, 0
	for i := range n {
		at := now.Add(-time.Duration(n-1-i) * step)
		d := []string{"digest", "ignored", "proposed", "pending", "attached", "unjudged", "alerted", "expired"}[i%8]
		if at.Before(from) || d == "ignored" || d == "pending" || d == "unjudged" || d == "expired" {
			continue
		}
		want++
		if i%10 == 0 {
			lists++
		}
	}
	var got []HandledEvent
	start := time.Now()
	if err := st.View(bg, func(tx *store.Tx) (err error) { got, err = HandledSince(tx, from); return }); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	gotLists := 0
	for _, e := range got {
		if e.OccurredAt.Before(from) || len(e.CorrelationKeys) != 1 {
			t.Fatalf("event outside the reading: %+v", e)
		}
		if e.ListID != "" {
			gotLists++
			if e.ListID != "<club.lists.example>" {
				t.Fatalf("list id %q", e.ListID)
			}
		}
	}
	if len(got) != want || gotLists != lists {
		t.Fatalf("got %d events (%d with a list), want %d (%d)", len(got), gotLists, want, lists)
	}
	t.Logf("HandledSince: %d of %d events in %v", len(got), n, took)

	if err := st.View(bg, func(tx *store.Tx) error {
		for name, q := range map[string]struct {
			sql  string
			args []any
		}{
			"HandledSince": {`SELECT ` + handledCols + ` FROM sources_runner_event e WHERE e.seq >= ? AND e.occurred_at >= ? AND ` + handledWhere + ` ORDER BY e.seq`, []any{int64(1), from.UnixNano()}},
			"HandledByID":  {`SELECT ` + handledCols + ` FROM sources_runner_event e WHERE e.id IN (?, ?) AND ` + handledWhere, []any{"ev_000001", "ev_000002"}},
			"seqSince":     {`SELECT seq, COALESCE(NULLIF(ingested_at, 0), occurred_at) FROM sources_runner_event WHERE seq >= ? ORDER BY seq LIMIT 1`, []any{int64(5)}},
		} {
			plan := explain(t, tx, q.sql, q.args...)
			t.Logf("EXPLAIN QUERY PLAN %s: %s", name, plan)
			if strings.Contains(plan, "SCAN e") || strings.Contains(plan, "SCAN sources_runner_event") || strings.Contains(plan, "TEMP B-TREE") ||
				strings.Contains(plan, "SCAN p") {
				t.Errorf("%s: %s, want key lookups only", name, plan)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Events left unjudged (no judge, paused, no outbound scope, a failed batch) or expired from the backlog were never
// handled: neither the window nor the evidence lookup returns them. A disposed conversation.window (ev_000006,
// alerted) is excluded from the counting window (HandledSince) but is a valid evidence citation (HandledByID).
func TestHandledLeavesOutUnjudgedAndExpired(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	st := handledStore(t, 8, now, time.Hour) // one event per disposition; ev_000006 (alerted) is a conversation window
	ids := make([]string, 8)
	for i := range ids {
		ids[i] = fmt.Sprintf("ev_%06d", i)
	}
	want := map[string]bool{"ev_000000": true, "ev_000002": true, "ev_000004": true, "ev_000006": true} // digest, proposed, attached, alerted conversation.window
	check := func(name string, got []HandledEvent, want map[string]bool) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: %+v, want %v", name, got, want)
		}
		for _, e := range got {
			if !want[e.ID] {
				t.Fatalf("%s returned %s", name, e.ID)
			}
		}
	}
	if err := st.View(bg, func(tx *store.Tx) error {
		since, err := HandledSince(tx, now.Add(-14*24*time.Hour))
		if err != nil {
			return err
		}
		check("HandledSince", since, want)
		byID, err := HandledByID(tx, ids)
		check("HandledByID", byID, want)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Interest discovery counts and cites the conversation windows the daily review holds (§9.3): one claimed by a daily
// run counts while pending or once the review ignored it, and a disposed one counts; an unclaimed one in the queue and
// one the pipeline ignored before queueing (an APA run's own session) never count. Both reads agree.
func TestHandledCountsClaimedConversationWindows(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	st := handledStore(t, 1, now, time.Hour)
	if err := st.Update(bg, func(tx *store.Tx) error {
		for _, w := range []struct{ id, disp, level, run string }{
			{"w_claimed_pending", "pending", LevelDaily, "run_1"},
			{"w_claimed_ignored", "ignored", LevelDaily, "run_1"},
			{"w_disposed", "attached", LevelDaily, "run_1"},
			{"w_unclaimed", "pending", LevelDaily, ""},
			{"w_own_run", "ignored", "", ""},
			{"w_unjudged", "unjudged", "", ""},
		} {
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition, queue_level, queue_run) VALUES ('d', ?, ?, 'src', 'r', ?, 'topic', '', 'BODY', '', ?, '[]', '', 1, ?, ?, ?, ?)`,
				w.id, w.id, domain.ConversationWindow, now.UnixNano(), now.UnixNano(), w.disp, w.level, w.run); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"w_claimed_pending": true, "w_claimed_ignored": true, "w_disposed": true}
	ids := []string{"w_claimed_pending", "w_claimed_ignored", "w_disposed", "w_unclaimed", "w_own_run", "w_unjudged"}
	if err := st.View(bg, func(tx *store.Tx) error {
		since, err := HandledSince(tx, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		byID, err := HandledByID(tx, ids)
		if err != nil {
			return err
		}
		for name, got := range map[string][]HandledEvent{"HandledSince": since, "HandledByID": byID} {
			n := 0
			for _, e := range got {
				if strings.HasPrefix(e.ID, "w_") {
					n++
					if !want[e.ID] {
						t.Errorf("%s returned %s", name, e.ID)
					}
				}
			}
			if n != len(want) {
				t.Errorf("%s returned %d windows, want %d", name, n, len(want))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A row of the retired event type conversation.delta (Decision 133: no longer written, but old ledgers may still
// carry it) never qualifies, for counting or as evidence, unlike an ordinary disposed conversation.window.
func TestHandledExcludesLegacyConversationDelta(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	st := handledStore(t, 1, now, time.Hour)
	if err := st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition) VALUES ('d', 'ev_delta', 'ev_delta', 'src', 'r', 'conversation.delta', 'subject', '', 'BODY', '', ?, '[]', 'a@b.example', 1, ?, 'digest')`,
			now.UnixNano(), now.UnixNano())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.View(bg, func(tx *store.Tx) error {
		since, err := HandledSince(tx, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		for _, e := range since {
			if e.ID == "ev_delta" {
				t.Fatalf("HandledSince counted a retired conversation.delta row: %+v", e)
			}
		}
		byID, err := HandledByID(tx, []string{"ev_delta"})
		if err != nil {
			return err
		}
		if len(byID) != 0 {
			t.Fatalf("HandledByID accepted a retired conversation.delta row as evidence: %+v", byID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func explain(t *testing.T, tx *store.Tx, q string, args ...any) string {
	t.Helper()
	r, err := tx.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var plan []string
	for r.Next() {
		var a, b, c int64
		var d string
		if err := r.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, d)
	}
	return strings.Join(plan, "; ")
}

// seqSince splits the events at a time: those before it were recorded earlier, those from it on at or after it, also
// past both ends and across a gap left by deletion.
func TestSeqSinceSplitsAtTheTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	st := handledStore(t, 100, now, time.Hour) // seq s is recorded at now - (100-s) hours
	if err := st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM sources_runner_event WHERE seq BETWEEN 40 AND 60`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, back := range []int{200, 99, 70, 50, 39, 0, -1} {
		at := now.Add(-time.Duration(back) * time.Hour)
		var got int64
		if err := st.View(bg, func(tx *store.Tx) (err error) { got, err = seqSince(tx, at.UnixNano()); return }); err != nil {
			t.Fatal(err)
		}
		for s := int64(1); s <= 100; s++ {
			if s >= 40 && s <= 60 {
				continue
			}
			if rec := now.Add(-time.Duration(100-s) * time.Hour); (s < got) != rec.Before(at) {
				t.Fatalf("%dh back: seqSince = %d, but seq %d is recorded at %v", back, got, s, rec)
			}
		}
	}
}
