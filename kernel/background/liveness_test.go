package background

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

type fakeProber struct {
	fn func(ctx context.Context, id string) (proc.LivenessResult, error)
}

func (f fakeProber) ProbeLiveness(ctx context.Context, id string) (proc.LivenessResult, error) {
	return f.fn(ctx, id)
}

func insertRun(t *testing.T, st *store.Store, id string, state domain.RunState, inspect *domain.RunInspect) {
	t.Helper()
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := proc.Enqueue(tx, proc.Request{
			Run:  domain.Run{ID: id, Category: domain.RunBackground, Target: "itm_" + id, TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"true"}, Dir: t.TempDir(), Inspect: inspect},
		}, time.Now()); err != nil {
			return err
		}
		if state != domain.RunQueued {
			_, err := tx.Exec(`UPDATE outcall_run SET state = ? WHERE id = ?`, string(state), id)
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func eventCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var n int
	if err := st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{}, 0, 10000)
		n = len(es)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLivenessCacheFreshSilentThresholdAndNoLedgerWrites(t *testing.T) {
	e := setup(t, 0)
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	activity := now.Add(-20 * time.Minute)
	inspect := &domain.RunInspect{Command: []string{"true"}, LastActivityAt: "$.UpdatedAt", LastAction: "$.LastAction"}

	insertRun(t, e.st, "run_live", domain.RunRunning, inspect)
	insertRun(t, e.st, "run_done", domain.RunSucceeded, inspect)
	insertRun(t, e.st, "run_no_path", domain.RunRunning, &domain.RunInspect{Command: []string{"true"}, Model: "$.Model"})

	var calls atomic.Int32
	cache := NewLiveness(LivenessOptions{
		Store:               e.st,
		FallbackSilentAfter: 15 * time.Minute,
		Now:                 func() time.Time { return now },
		Prober: fakeProber{fn: func(_ context.Context, id string) (proc.LivenessResult, error) {
			calls.Add(1)
			return proc.LivenessResult{ActivityAt: &activity, Action: "bash (running): go test ./..."}, nil
		}},
	})

	beforeEvents := eventCount(t, e.st)
	rep, err := cache.Query(bg, []string{"run_live", "run_done", "run_no_path", "run_unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SilentAfterSec != 900 {
		t.Fatalf("SilentAfterSec = %d, want 900", rep.SilentAfterSec)
	}
	if calls.Load() != 1 {
		t.Fatalf("probe calls = %d, want 1", calls.Load())
	}
	if got := rep.Runs["run_live"]; got.State != LivenessFresh || !got.Silent || got.Action != "bash (running): go test ./..." || got.ActivityAt == nil || !got.ActivityAt.Equal(activity) {
		t.Fatalf("run_live = %+v", got)
	}
	for _, id := range []string{"run_done", "run_no_path", "run_unknown"} {
		if rep.Runs[id].State != LivenessUnsupported {
			t.Errorf("%s = %+v, want unsupported", id, rep.Runs[id])
		}
	}
	// Probing must write zero rows to eventlog.
	if afterEvents := eventCount(t, e.st); afterEvents != beforeEvents {
		t.Fatalf("eventlog grew from %d to %d during liveness probe", beforeEvents, afterEvents)
	}

	// Raising policy run_silent_after_sec to 30m immediately clears Silent even on cached hit.
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error {
			p.RunSilentAfterSec = 1800
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rep, err = cache.Query(bg, []string{"run_live"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SilentAfterSec != 1800 || rep.Runs["run_live"].Silent || calls.Load() != 1 {
		t.Fatalf("cached hit after threshold raise: rep=%+v calls=%d", rep, calls.Load())
	}
}

func TestLivenessCacheDeduplicatesAndExpiresByTTL(t *testing.T) {
	e := setup(t, 0)
	var mu sync.Mutex
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	insertRun(t, e.st, "run_conc", domain.RunRunning, &domain.RunInspect{Command: []string{"true"}, LastActivityAt: "$.UpdatedAt"})

	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	var calls atomic.Int32
	cache := NewLiveness(LivenessOptions{
		Store: e.st,
		Now:   getNow,
		TTL:   45 * time.Second,
		Prober: fakeProber{fn: func(_ context.Context, id string) (proc.LivenessResult, error) {
			n := calls.Add(1)
			if n == 1 {
				started <- struct{}{}
				<-gate
			}
			at := getNow()
			return proc.LivenessResult{ActivityAt: &at, Action: "step"}, nil
		}},
	})

	// 10 parallel requests for the same run share 1 outcall.
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep, err := cache.Query(bg, []string{"run_conc"})
			if err != nil {
				errs <- err
				return
			}
			if rep.Runs["run_conc"].State != LivenessFresh {
				errs <- errors.New("expected fresh, got " + rep.Runs["run_conc"].State)
			}
		}()
	}
	<-started
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("parallel calls = %d, want 1", calls.Load())
	}

	// Within TTL: still 1 call.
	advance(30 * time.Second)
	if _, err := cache.Query(bg, []string{"run_conc"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("within TTL calls = %d, want 1", calls.Load())
	}

	// Past TTL: probes again.
	advance(20 * time.Second)
	if _, err := cache.Query(bg, []string{"run_conc"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("after TTL calls = %d, want 2", calls.Load())
	}
}

func TestLivenessCacheGlobalConcurrencyCap(t *testing.T) {
	e := setup(t, 0)
	inspect := &domain.RunInspect{Command: []string{"true"}, LastActivityAt: "$.UpdatedAt"}
	var ids []string
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		insertRun(t, e.st, id, domain.RunRunning, inspect)
		ids = append(ids, id)
	}

	var active, peak atomic.Int32
	unblock := make(chan struct{})
	fourActive := make(chan struct{})
	var signalled atomic.Bool

	cache := NewLiveness(LivenessOptions{
		Store:         e.st,
		MaxConcurrent: 4,
		Prober: fakeProber{fn: func(_ context.Context, id string) (proc.LivenessResult, error) {
			cur := active.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			if cur == 4 && signalled.CompareAndSwap(false, true) {
				close(fourActive)
			}
			<-unblock
			active.Add(-1)
			return proc.LivenessResult{}, nil
		}},
	})

	done := make(chan LivenessReport, 1)
	go func() {
		rep, _ := cache.Query(bg, ids)
		done <- rep
	}()
	<-fourActive
	close(unblock)
	rep := <-done
	if peak.Load() > 4 {
		t.Fatalf("peak concurrency = %d, want <= 4", peak.Load())
	}
	if len(rep.Runs) != len(ids) {
		t.Fatalf("got %d runs, want %d", len(rep.Runs), len(ids))
	}
}

func TestLivenessCachePendingStaleUnreachableAndSweep(t *testing.T) {
	e := setup(t, 0)
	var mu sync.Mutex
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	inspect := &domain.RunInspect{Command: []string{"true"}, LastActivityAt: "$.UpdatedAt"}
	insertRun(t, e.st, "run_slow", domain.RunRunning, inspect)
	insertRun(t, e.st, "run_err", domain.RunRunning, inspect)

	baseCtx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)

	releaseSlow := make(chan struct{})
	var failNext atomic.Bool
	goodAt := now.Add(-1 * time.Minute)
	cache := NewLiveness(LivenessOptions{
		Store:        e.st,
		Now:          getNow,
		TTL:          45 * time.Second,
		SweepAge:     10 * time.Minute,
		WaitBudget:   20 * time.Millisecond,
		ProbeTimeout: 5 * time.Second,
		BaseCtx:      baseCtx,
		Prober: fakeProber{fn: func(ctx context.Context, id string) (proc.LivenessResult, error) {
			if id == "run_err" {
				return proc.LivenessResult{}, errors.New("daemon unreachable")
			}
			if failNext.Load() {
				return proc.LivenessResult{}, errors.New("temporary error")
			}
			select {
			case <-releaseSlow:
				return proc.LivenessResult{ActivityAt: &goodAt, Action: "edit: foo.go"}, nil
			case <-ctx.Done():
				return proc.LivenessResult{}, ctx.Err()
			}
		}},
	})

	// First call: run_slow exceeds wait budget -> pending; run_err fails -> unreachable.
	rep, err := cache.Query(bg, []string{"run_slow", "run_err"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Runs["run_slow"].State != LivenessPending {
		t.Fatalf("run_slow first = %+v, want pending", rep.Runs["run_slow"])
	}
	if rep.Runs["run_err"].State != LivenessUnreachable {
		t.Fatalf("run_err = %+v, want unreachable", rep.Runs["run_err"])
	}

	// Unblock run_slow so it caches a good value; next query sees fresh.
	close(releaseSlow)
	rep, err = cache.Query(bg, []string{"run_slow"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Runs["run_slow"].State != LivenessFresh || rep.Runs["run_slow"].Action != "edit: foo.go" {
		t.Fatalf("run_slow after release = %+v, want fresh", rep.Runs["run_slow"])
	}

	// After TTL expires and probe fails: falls back to stale with last known action.
	failNext.Store(true)
	advance(50 * time.Second)
	rep, err = cache.Query(bg, []string{"run_slow"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Runs["run_slow"].State != LivenessStale || rep.Runs["run_slow"].Action != "edit: foo.go" {
		t.Fatalf("run_slow on refresh failure = %+v, want stale with prior action", rep.Runs["run_slow"])
	}

	// Lazy sweep removes entries unread for > 10 minutes.
	advance(11 * time.Minute)
	if _, err := cache.Query(bg, nil); err != nil {
		t.Fatal(err)
	}
	cache.mu.Lock()
	remaining := len(cache.entries)
	cache.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("swept cache still has %d entries", remaining)
	}
}
