package serve

import (
	"context"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 设置里的同时运行数改完即生效（§14.9）：策略版本一变，时钟循环的 policyChanged 就让调度器按新额度选取一次，不需要重启。
func TestLongRunsLimitChangeLaunchesQueuedWithoutRestart(t *testing.T) {
	k := assembled(t)
	ctx := context.Background()
	setLong := func(n int) {
		t.Helper()
		if err := k.st.Update(ctx, func(tx *store.Tx) error {
			_, err := policy.Update(tx, hostOwner.Actor, "t", func(p *policy.Policy) error { p.Limits.LongRuns = n; return nil })
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setLong(1)
	var ids []string
	if err := k.st.Update(ctx, func(tx *store.Tx) error {
		for _, tgt := range []string{"it_hot_a", "it_hot_b"} {
			r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunTask, Target: tgt, TimeoutSec: 60},
				Spec: proc.Spec{Command: []string{"sleep", "30"}}}, time.Now())
			if err != nil {
				return err
			}
			ids = append(ids, r.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := func(id string) domain.RunState {
		var rec proc.Record
		if err := k.st.View(ctx, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, id); return }); err != nil {
			t.Fatal(err)
		}
		return rec.Run.State
	}
	if err := k.policyChanged(ctx); err != nil {
		t.Fatal(err)
	}
	if a, b := state(ids[0]), state(ids[1]); a != domain.RunRunning || b != domain.RunQueued {
		t.Fatalf("limit 1: %s %s", a, b)
	}
	if err := k.policyChanged(ctx); err != nil { // 版本没变：不额外选取，也不出错
		t.Fatal(err)
	}
	setLong(2)
	if err := k.policyChanged(ctx); err != nil {
		t.Fatal(err)
	}
	if b := state(ids[1]); b != domain.RunRunning {
		t.Fatalf("raised to 2 but the queued run is %s", b)
	}
}
