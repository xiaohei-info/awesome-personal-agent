package serve

import (
	"context"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The one-time backfill copies the sessions of earlier resume runs (a fresh resume has a session of its own) into
// the run record, so the daily review leaves their conversations out; a second start changes nothing (§16.5).
func TestBackfillRunSessionsCoversResumeRuns(t *testing.T) {
	reg, err := registry()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Update(ctx, func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: "itm_a", TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"true"}}}, time.Now())
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO resume_run (run_id, item, base_run, answer_at, mode, session_id) VALUES (?, 'itm_a', 'run_base', 1, 'fresh', 'sess-fresh')`, r.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := backfillRunSessions(ctx, st); err != nil || n != 1 {
		t.Fatalf("backfill = %d %v, want 1", n, err)
	}
	if n, err := backfillRunSessions(ctx, st); err != nil || n != 0 {
		t.Fatalf("second backfill = %d %v, want 0", n, err)
	}
	if err := st.View(ctx, func(tx *store.Tx) error {
		own, err := proc.RunSession(tx, "sess-fresh")
		if err == nil && !own {
			t.Error("the resume run's session is not recorded on the run")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
