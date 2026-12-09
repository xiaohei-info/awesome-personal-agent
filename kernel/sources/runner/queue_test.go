package runner

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func queueStore(t *testing.T, n int) *store.Store {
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
	if err := st.Update(bg, func(tx *store.Tx) error {
		for i := range n {
			id := fmt.Sprintf("ev_%02d", i)
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at) VALUES ('d', ?, ?, 'src', 'r', 'mail.received', '', '', '', '', 1, '[]', '', 0, ?)`,
				id, id, int64(i+1)); err != nil {
				return err
			}
			level := LevelNormal
			if i == n-1 {
				level = LevelUrgent
			}
			if err := Enqueue(tx, id, level); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// 并发取批：每条事件只被一批取到，立即的排最前。
func TestClaimTakesEachEventOnce(t *testing.T) {
	st := queueStore(t, 12)
	var mu sync.Mutex
	seen := map[string]string{}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run := fmt.Sprintf("run_%d", w)
			if err := st.Update(bg, func(tx *store.Tx) error {
				evs, err := Claim(tx, run, 5)
				mu.Lock()
				defer mu.Unlock()
				for _, e := range evs {
					if prev, dup := seen[e.ID]; dup {
						t.Errorf("%s claimed by %s and %s", e.ID, prev, run)
					}
					seen[e.ID] = run
				}
				return err
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(seen) != 12 {
		t.Fatalf("claimed %d of 12", len(seen))
	}
	st2 := queueStore(t, 3)
	_ = st2.Update(bg, func(tx *store.Tx) error {
		evs, err := Claim(tx, "run_x", 1)
		if err != nil || len(evs) != 1 || evs[0].ID != "ev_02" {
			t.Fatalf("urgent first: %+v %v", evs, err)
		}
		return nil
	})
}

// 失败放回待处理并计次；超过上限的离开队列转入积压；已有去向的直接算已处理。
func TestFinishRequeuesThenDrops(t *testing.T) {
	st := queueStore(t, 2)
	claimFail := func(run string) (f Finished) {
		if err := st.Update(bg, func(tx *store.Tx) error {
			if _, err := Claim(tx, run, 10); err != nil {
				return err
			}
			var err error
			f, err = Finish(tx, run, false, 1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	// ev_00 在第一批里被 Agent 忽略：不再重排。
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := Claim(tx, "run_1", 10); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE sources_runner_event SET disposition = 'ignored' WHERE id = 'ev_00'`); err != nil {
			return err
		}
		f, err := Finish(tx, "run_1", false, 1)
		if len(f.Done) != 1 || len(f.Requeued) != 1 || f.Requeued[0] != "ev_01" {
			t.Fatalf("first failure: %+v", f)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f := claimFail("run_2"); len(f.Dropped) != 1 || f.Dropped[0] != "ev_01" {
		t.Fatalf("second failure should drop: %+v", f)
	}
	_ = st.View(bg, func(tx *store.Tx) error {
		ev, err := Event(tx, "ev_01")
		if err != nil || ev.Queue != "" || ev.Disposition != domain.DispositionUnjudged || ev.UnjudgedReason != domain.UnjudgedProcessFailed {
			t.Fatalf("dropped event: %+v %v", ev, err)
		}
		q, err := Queued(tx)
		if err != nil || q.Normal+q.Urgent != 0 {
			t.Fatalf("queue not empty: %+v %v", q, err)
		}
		return nil
	})
}

// FIX-2：运行成功（ok=true）但遗漏了部分事件（仍为 pending）时，绝不能标为 done 成为永久孤儿；
// 应按未处理路径重排计次，达重试上限转 unjudged/process_failed，已处置的事件才转 done。
func TestFinishSuccessRequeuesUnhandledEvents(t *testing.T) {
	st := queueStore(t, 2)
	// 第 1 次成功退出：ev_00 已处置（ignored），ev_01 仍为 pending（模型遗漏）。
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := Claim(tx, "run_ok_1", 10); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE sources_runner_event SET disposition = 'ignored' WHERE id = 'ev_00'`); err != nil {
			return err
		}
		f, err := Finish(tx, "run_ok_1", true, 1)
		if err != nil {
			return err
		}
		if len(f.Done) != 1 || f.Done[0] != "ev_00" {
			t.Fatalf("expected only handled ev_00 in Done, got %+v", f)
		}
		if len(f.Requeued) != 1 || f.Requeued[0] != "ev_01" {
			t.Fatalf("expected unhandled pending ev_01 to be Requeued even on ok=true, got %+v", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 验证 ev_00 为 done，ev_01 回到 queued 仍可被下一批取到。
	_ = st.View(bg, func(tx *store.Tx) error {
		e0, err := Event(tx, "ev_00")
		if err != nil || e0.Queue != QueueDone {
			t.Fatalf("ev_00 should be done: %+v %v", e0, err)
		}
		e1, err := Event(tx, "ev_01")
		if err != nil || e1.Queue != QueueQueued || e1.Disposition != domain.DispositionPending {
			t.Fatalf("ev_01 should be requeued pending: %+v %v", e1, err)
		}
		return nil
	})
	// 第 2 次成功退出仍遗漏 ev_01：超过 maxTries=1，转 unjudged/process_failed 进积压。
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := Claim(tx, "run_ok_2", 10); err != nil {
			return err
		}
		f, err := Finish(tx, "run_ok_2", true, 1)
		if err != nil {
			return err
		}
		if len(f.Dropped) != 1 || f.Dropped[0] != "ev_01" {
			t.Fatalf("second unhandled success should drop ev_01 to backlog, got %+v", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.View(bg, func(tx *store.Tx) error {
		e1, err := Event(tx, "ev_01")
		if err != nil || e1.Queue != "" || e1.Disposition != domain.DispositionUnjudged || e1.UnjudgedReason != domain.UnjudgedProcessFailed {
			t.Fatalf("dropped ev_01 state mismatch: %+v %v", e1, err)
		}
		return nil
	})
}

// 运行中途的处置命令已把事件标为 done：收尾仍计入本次处置数。
func TestFinishCountsEventsDisposedDuringTheRun(t *testing.T) {
	st := queueStore(t, 2)
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := Claim(tx, "run_d", 10); err != nil {
			return err
		}
		if err := Resolve(tx, "ev_00", domain.DispositionIgnored, ""); err != nil {
			return err
		}
		f, err := Finish(tx, "run_d", true, 1)
		if err == nil && (len(f.Done) != 1 || f.Done[0] != "ev_00" || len(f.Requeued) != 1) {
			t.Fatalf("finished = %+v", f)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// SessionItems follows the event's current hold on an item (§9.3): a window attached, handed back and then turned into a
// new proposal points at the new proposal even though its attach state still says handed back; a released attach and
// windows of other conversations do not count; the most recently recorded comes first.
func TestSessionItemsFollowCurrentHold(t *testing.T) {
	reg := store.NewRegistry()
	if err := reg.Register(Module); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	insert := func(tx *store.Tx, id, subject string) error {
		_, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at) VALUES ('d', ?, ?, 'src', 'r', 'chat.window', ?, '', '', '', 1, '[]', ?, 0, 1)`,
			id, id, subject, subject)
		return err
	}
	// requeue puts a pending event back into a running batch, where the batch run settles it.
	requeue := func(tx *store.Tx, id string) error {
		if err := Enqueue(tx, id, LevelNormal); err != nil {
			return err
		}
		_, err := ClaimQueued(tx, "run_"+id, id)
		return err
	}
	var got []string
	if err := st.Update(bg, func(tx *store.Tx) error {
		for _, s := range []struct{ id, subject string }{{"ev_rehomed", "Group"}, {"ev_released", "Group"}, {"ev_proposal", "Group"}, {"ev_other", "Other"}, {"ev_new", "Group"}} {
			if err := insert(tx, s.id, s.subject); err != nil {
				return err
			}
		}
		// Attached to itm_old, handed back, then proposed anew as itm_new.
		for _, step := range []func() error{
			func() error { return SetAttachState(tx, "ev_rehomed", AttachPending, "itm_old") },
			func() error { return SetAttachState(tx, "ev_rehomed", AttachHandedBack, "") },
			func() error { return requeue(tx, "ev_rehomed") },
			func() error { return Resolve(tx, "ev_rehomed", domain.DispositionProposed, "itm_new") },
			// Attached to itm_gone, then released: back to pending, still carrying the old item id.
			func() error { return SetAttachState(tx, "ev_released", AttachPending, "itm_gone") },
			func() error { return SetAttachState(tx, "ev_released", AttachReleased, "") },
			func() error { return requeue(tx, "ev_proposal") },
			func() error { return Resolve(tx, "ev_proposal", domain.DispositionProposed, "itm_recent") },
			func() error { return requeue(tx, "ev_other") },
			func() error { return Resolve(tx, "ev_other", domain.DispositionProposed, "itm_other") },
		} {
			if err := step(); err != nil {
				return err
			}
		}
		ev, err := Event(tx, "ev_new")
		if err != nil {
			return err
		}
		got, err = SessionItems(tx, ev, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"itm_recent", "itm_new"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("session items = %v, want %v", got, want)
	}
}

// For a chat source the conversation is the chat named by subject: messages that carry correlation keys and come from
// different senders share their in-flight items; other source types keep the aggregated-conversation rule (no keys,
// same sender), so the same rows give them nothing.
func TestSessionItemsOfChatIgnoreKeysAndSender(t *testing.T) {
	st := queueStore(t, 0)
	var chat, other []string
	if err := st.Update(bg, func(tx *store.Tx) error {
		for _, e := range []struct{ id, subject, sender, keys, disp, item string }{
			{"ev_a", "Ops", "ou_alice", `["k:1"]`, "proposed", "itm_a"},
			{"ev_b", "Ops", "ou_carol", `["k:2","k:1"]`, "attached", "itm_b"},
			{"ev_c", "Fun", "ou_alice", `["k:3"]`, "proposed", "itm_c"},
			{"ev_new", "Ops", "ou_bob", `["k:4"]`, "pending", ""},
		} {
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition, item) VALUES ('d', ?, ?, 'src', 'r', 'chat.message', ?, '', '', '', 1, ?, ?, 1, 1, ?, ?)`,
				e.id, e.id, e.subject, e.keys, e.sender, e.disp, e.item); err != nil {
				return err
			}
		}
		ev, err := Event(tx, "ev_new")
		if err != nil {
			return err
		}
		if chat, err = SessionItems(tx, ev, KindChat); err != nil {
			return err
		}
		other, err = SessionItems(tx, ev, "mail")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"itm_b", "itm_a"}; fmt.Sprint(chat) != fmt.Sprint(want) {
		t.Fatalf("chat session items = %v, want %v", chat, want)
	}
	if len(other) != 0 {
		t.Fatalf("a non-chat source keeps the old conversation rule: %v", other)
	}
}

// RelatedEvent finds where the object an event refers to begins: the first earlier event of the same source sharing one
// of its correlation keys (the quoted message, not a later sibling reply); events without keys, of other sources or
// recorded later do not count.
func TestRelatedEventIsTheFirstEarlierSharingAKey(t *testing.T) {
	st := queueStore(t, 0)
	if err := st.Update(bg, func(tx *store.Tx) error {
		for _, e := range []struct{ id, source, keys string }{
			{"ev_foreign", "src2", `["k:1"]`},
			{"ev_parent", "src", `["k:1"]`},
			{"ev_sibling", "src", `["k:3","k:1"]`},
			{"ev_reply", "src", `["k:2","k:1"]`},
			{"ev_later", "src", `["k:5","k:2"]`},
			{"ev_plain", "src", `[]`},
		} {
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at) VALUES ('d', ?, ?, ?, 'r', 'chat.message', 'Ops', '', '', '', 1, ?, '', 1, 1)`,
				e.id, e.id, e.source, e.keys); err != nil {
				return err
			}
		}
		for id, want := range map[string]string{"ev_reply": "ev_parent", "ev_later": "ev_reply", "ev_parent": "", "ev_plain": ""} {
			ev, err := Event(tx, id)
			if err != nil {
				return err
			}
			got, ok, err := RelatedEvent(tx, ev)
			if err != nil {
				return err
			}
			if ok != (want != "") || got.ID != want {
				t.Errorf("%s: related %q (%v), want %q", id, got.ID, ok, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The queue reads go through the partial index sources_runner_event_queue instead of scanning the event table.
func TestQueueReadsUseQueueIndex(t *testing.T) {
	st := queueStore(t, 3)
	if err := st.View(bg, func(tx *store.Tx) error {
		for name, q := range map[string]struct {
			sql  string
			args []any
		}{
			"Queued":          {queuedSQL, []any{LevelUrgent, LevelUrgent, QueueQueued, LevelDaily}},
			"Claim":           {"SELECT id FROM sources_runner_event " + claimWhere, []any{QueueQueued, LevelDaily, LevelUrgent, 5}},
			"DailyDue":        {dailyDueSQL, []any{QueueQueued, LevelDaily, 100}},
			"ClaimAllDaily":   {claimAllDailySQL, []any{QueueRunning, "run_1", QueueQueued, LevelDaily, 100}},
			"DailyQueueCount": {dailyQueueCountSQL, []any{QueueRunning, LevelDaily, string(domain.DispositionPending)}},
			"DailyQueuePage":  {"SELECT seq, id FROM sources_runner_event " + dailyQueuePageWhere + " ORDER BY seq LIMIT ?", []any{QueueRunning, LevelDaily, string(domain.DispositionPending), 0, 20}},
		} {
			r, err := tx.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
			if err != nil {
				return err
			}
			var plan []string
			for r.Next() {
				var a, b, c int64
				var d string
				if err := r.Scan(&a, &b, &c, &d); err != nil {
					r.Close()
					return err
				}
				plan = append(plan, d)
			}
			r.Close()
			p := strings.Join(plan, "; ")
			if !strings.Contains(p, "USING INDEX sources_runner_event_queue") && !strings.Contains(p, "USING COVERING INDEX sources_runner_event_queue") {
				t.Errorf("%s: plan %s, want the queue index", name, p)
			}
			for _, step := range plan {
				if strings.HasPrefix(step, "SCAN sources_runner_event") && !strings.Contains(step, "INDEX") {
					t.Errorf("%s: full table scan in %s", name, p)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClaimAllDailyPageAndFinishNeverDrops(t *testing.T) {
	st := queueStore(t, 5)
	cut := time.Now().Add(time.Hour)
	var ids []string
	if err := st.Update(bg, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE sources_runner_event SET queue_level = ?`, LevelDaily); err != nil {
			return err
		}
		for i := range 5 {
			ids = append(ids, fmt.Sprintf("ev_%02d", i))
		}
		n, err := ClaimAllDaily(tx, "run_daily_1", cut)
		if err != nil || n != 5 {
			t.Fatalf("ClaimAllDaily: n=%d err=%v", n, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Page 1 (limit 2): returns first 2 events, next cursor > 0, remaining 5.
	var next1 int64
	if err := st.View(bg, func(tx *store.Tx) error {
		p1, next, rem, err := DailyQueuePage(tx, QueueRunning, nil, 0, 2)
		if err != nil || len(p1) != 2 || next == 0 || rem != 5 {
			t.Fatalf("page 1: len=%d next=%d rem=%d err=%v", len(p1), next, rem, err)
		}
		if p1[0].ID != ids[0] || p1[1].ID != ids[1] {
			t.Fatalf("page 1 ids: %v", []string{p1[0].ID, p1[1].ID})
		}
		next1 = next
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Dispose first 2 events while running, then fetch page 2 using cursor next1: no skipped or duplicated items.
	if err := st.Update(bg, func(tx *store.Tx) error {
		for _, id := range ids[:2] {
			if _, err := tx.Exec(`UPDATE sources_runner_event SET disposition = 'ignored', queue_state = 'done' WHERE id = ?`, id); err != nil {
				return err
			}
		}
		p2, next2, rem, err := DailyQueuePage(tx, QueueRunning, nil, next1, 2)
		if err != nil || len(p2) != 2 || next2 == 0 || rem != 3 {
			t.Fatalf("page 2: len=%d next=%d rem=%d err=%v", len(p2), next2, rem, err)
		}
		if p2[0].ID != ids[2] || p2[1].ID != ids[3] {
			t.Fatalf("page 2 ids: %v", []string{p2[0].ID, p2[1].ID})
		}
		p3, next3, rem, err := DailyQueuePage(tx, QueueRunning, nil, next2, 2)
		if err != nil || len(p3) != 1 || next3 != 0 || rem != 3 || p3[0].ID != ids[4] {
			t.Fatalf("page 3: len=%d next=%d rem=%d err=%v", len(p3), next3, rem, err)
		}
		// Finish with maxTries=-1 (daily review): disposed stay done, undisposed always requeue (never drop to unjudged).
		fin, err := Finish(tx, "run_daily_1", false, -1)
		if err != nil {
			return err
		}
		if len(fin.Done) != 2 || len(fin.Requeued) != 3 || len(fin.Dropped) != 0 {
			t.Fatalf("Finish daily: %+v", fin)
		}
		// Even after many retries, daily review Finish(-1) still requeues instead of dropping.
		if n, err := ClaimAllDaily(tx, "run_daily_2", cut); err != nil || n != 3 {
			t.Fatalf("re-claim remaining: n=%d err=%v", n, err)
		}
		fin2, err := Finish(tx, "run_daily_2", false, -1)
		if err != nil || len(fin2.Requeued) != 3 || len(fin2.Dropped) != 0 {
			t.Fatalf("second Finish daily: %+v err=%v", fin2, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
