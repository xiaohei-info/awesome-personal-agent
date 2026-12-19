package serve

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// A wake run settled by its receipt (the target leaves open, a command commits) is handed back through the dispatcher,
// so it counts as handed back (acked) and the next restart does not replay it.
func TestWakeReceiptAcksRun(t *testing.T) {
	k := assembled(t)
	ctx := context.Background()
	var it struct{ ID string }
	_ = json.Unmarshal(k.do(t, command.Chain{}, "item.create", map[string]any{"kind": "task", "title": "wake target", "phase": "open"}), &it)
	var runID string
	if err := k.st.Update(ctx, func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Runner: "main_session",
			Launch: policy.LaunchWake, Harness: "gw", Target: it.ID, TimeoutSec: 600}, External: true}, time.Now())
		runID = r.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	k.do(t, command.Chain{}, "item.transition", map[string]any{"id": it.ID, "to": "waiting", "reason": "delegated",
		"waiting_on": map[string]any{"kind": "external", "ref": "someone"}})
	var state string
	var acked int64
	if err := k.st.View(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query("SELECT state, acked FROM outcall_run WHERE id = ?", runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&state, &acked)
	}); err != nil {
		t.Fatal(err)
	}
	if state != string(domain.RunSucceeded) || acked != 1 {
		t.Fatalf("wake run after its receipt: state %s acked %d, want succeeded 1", state, acked)
	}
}
