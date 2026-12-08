package proc

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Query selects runs in SQL (state, category, target, before, finished since, limit), newest first on request,
// with Match applied before the limit; the active-runs and per-target reads go through the version-20 indexes.
func TestQueryFiltersInSQLThroughIndexes(t *testing.T) {
	st := openStore(t, t.TempDir())
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(id string, cat domain.RunCategory, target string, state domain.RunState, finished time.Time) {
		t.Helper()
		if err := st.Update(ctx, func(tx *store.Tx) error {
			if _, err := Enqueue(tx, Request{Run: domain.Run{ID: id, Category: cat, Target: target, TimeoutSec: 60}, Spec: Spec{Command: []string{"/bin/true"}}}, t0); err != nil {
				return err
			}
			if state == domain.RunQueued {
				return nil
			}
			if _, err := tx.Exec(`UPDATE outcall_run SET state = 'running' WHERE id = ?`, id); err != nil || state == domain.RunRunning {
				return err
			}
			return Settle(tx, id, state, nil, "", finished)
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("r1", domain.RunTask, "itm_a", domain.RunSucceeded, t0)
	add("r2", domain.RunSource, "src_a", domain.RunSucceeded, t0)
	add("r3", domain.RunBackground, "itm_a", domain.RunFailed, t0.Add(time.Hour))
	add("r4", domain.RunTask, "itm_b", domain.RunRunning, time.Time{})
	add("r5", domain.RunSource, "src_b", domain.RunQueued, time.Time{})
	ids := func(f Filter) (out string, err error) {
		err = st.View(ctx, func(tx *store.Tx) error {
			recs, err := Query(tx, f)
			for _, r := range recs {
				out += r.Run.ID + ","
			}
			return err
		})
		return strings.TrimSuffix(out, ","), err
	}
	cases := []struct {
		f    Filter
		want string
	}{
		{Filter{}, "r1,r2,r3,r4,r5"},
		{Filter{States: []domain.RunState{domain.RunQueued, domain.RunRunning}}, "r4,r5"},
		{Filter{States: []domain.RunState{domain.RunQueued, domain.RunRunning}, Categories: []domain.RunCategory{domain.RunTask, domain.RunBackground}}, "r4"},
		{Filter{Target: "itm_a", Newest: true, Limit: 1}, "r3"},
		{Filter{Categories: []domain.RunCategory{domain.RunTask, domain.RunBackground}, Before: "r4", Newest: true}, "r3,r1"},
		{Filter{FinishedSince: t0.Add(time.Minute)}, "r3,r4,r5"},
		{Filter{Newest: true, Limit: 1, Match: func(r Record) bool { return r.Run.Category == domain.RunSource }}, "r5"},
	}
	for _, c := range cases {
		if got, err := ids(c.f); err != nil || got != c.want {
			t.Errorf("%+v = %q %v, want %q", c.f, got, err, c.want)
		}
	}
	if _, err := ids(Filter{Before: "nope"}); !errors.Is(err, ErrNoSuchRun) {
		t.Errorf("unknown before: %v", err)
	}
	if err := st.View(ctx, func(tx *store.Tx) error {
		if id, err := Latest(tx, "itm_a"); err != nil || id != "r3" {
			t.Errorf("Latest = %q %v", id, err)
		}
		for q, idx := range map[string]string{
			"SELECT id FROM outcall_run WHERE category IN ('task', 'background') AND state IN ('queued', 'running') ORDER BY seq": "outcall_run_active",
			"SELECT id FROM outcall_run WHERE target = 'itm_a' ORDER BY seq DESC LIMIT 1":                                         "outcall_run_target",
		} {
			r, err := tx.Query("EXPLAIN QUERY PLAN " + q)
			if err != nil {
				return err
			}
			var plan []string
			for r.Next() {
				var a, b, c int64
				var d string
				r.Scan(&a, &b, &c, &d)
				plan = append(plan, d)
			}
			r.Close()
			if p := strings.Join(plan, "; "); !strings.Contains(p, idx) {
				t.Errorf("%s: plan %s, want %s", q, p, idx)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// RunSession looks a session up through the partial index outcall_run_session, not by scanning the runs.
func TestRunSessionUsesSessionIndex(t *testing.T) {
	st := openStore(t, t.TempDir())
	if err := st.View(ctx, func(tx *store.Tx) error {
		r, err := tx.Query("EXPLAIN QUERY PLAN "+runSessionSQL, "sid")
		if err != nil {
			return err
		}
		defer r.Close()
		var plan []string
		for r.Next() {
			var a, b, c int64
			var d string
			if err := r.Scan(&a, &b, &c, &d); err != nil {
				return err
			}
			plan = append(plan, d)
		}
		if p := strings.Join(plan, "; "); !strings.Contains(p, "SEARCH outcall_run USING") || !strings.Contains(p, "outcall_run_session") {
			t.Errorf("plan %s, want a search through outcall_run_session", p)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
}
