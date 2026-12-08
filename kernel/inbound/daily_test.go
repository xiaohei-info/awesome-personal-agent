package inbound

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func setDailyReview(t *testing.T, e *env, d policy.DailyReview) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "daily review", func(p *policy.Policy) error { p.DailyReview = d; return nil })
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func dailyRuns(t *testing.T, e *env) []proc.Record {
	t.Helper()
	var out []proc.Record
	if err := e.st.View(bg, func(tx *store.Tx) error {
		recs, err := proc.List(tx)
		for _, r := range recs {
			if r.Run.Target == DailyTarget {
				out = append(out, r)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func settleRun(t *testing.T, e *env, id string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE outcall_run SET state = 'running' WHERE id = ?`, id); err != nil {
			return err
		}
		return proc.Settle(tx, id, domain.RunSucceeded, nil, "", e.now)
	}); err != nil {
		t.Fatal(err)
	}
}

// The daily queue (§9.3): events wait until the daily start time; a run takes only those recorded before it, at most
// max_batch, one run at a time; the source batch never takes them; the prompt carries metadata only.
func TestDailyReviewRunsAfterStartTimeInBoundedRuns(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	q, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{BatchSize: 1})
	setDailyReview(t, e, policy.DailyReview{At: "05:00", MaxBatch: 2})
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour) // 06:00: after today's start
	for _, id := range []string{"win_1", "win_2", "win_3"} {
		enqueueEvent(t, e, id, runner.LevelDaily, "SECRET-CONVERSATION-TEXT", day.Add(-2*time.Hour))
	}
	enqueueEvent(t, e, "win_late", runner.LevelDaily, "SECRET-CONVERSATION-TEXT", day.Add(5*time.Hour+30*time.Minute))

	// The windows recorded before today's 05:00 are due; the one recorded at 05:30 waits for tomorrow.
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs := dailyRuns(t, e)
	if len(runs) != 1 || q.dispatched != 1 {
		t.Fatalf("one daily run expected, got %d (dispatched %d)", len(runs), q.dispatched)
	}
	if runs[0].Run.Category != domain.RunSourceBatch || runs[0].Run.Runner != DailyTarget {
		t.Fatalf("run %+v", runs[0].Run)
	}
	prompt, err := os.ReadFile(filepath.Join(runsDir, runs[0].Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if strings.Contains(p, "SECRET-CONVERSATION-TEXT") || !strings.Contains(p, "漏建事项") ||
		!strings.Contains(p, "id=win_1") || !strings.Contains(p, "id=win_2") || strings.Contains(p, "id=win_3") || strings.Contains(p, "win_late") {
		t.Fatalf("prompt must list the first two due windows, metadata only:\n%s", p)
	}

	// One at a time: nothing more while it is in flight.
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	if n := len(dailyRuns(t, e)); n != 1 {
		t.Fatalf("a second run started while one is in flight: %d", n)
	}
	// After it ends, the next run takes the rest that was due; the late window waits for tomorrow.
	settleRun(t, e, runs[0].Run.ID)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs = dailyRuns(t, e)
	if len(runs) != 2 {
		t.Fatalf("the rest must start once the first ends: %d runs", len(runs))
	}
	prompt, _ = os.ReadFile(filepath.Join(runsDir, runs[1].Run.ID, "prompt.txt"))
	if !strings.Contains(string(prompt), "id=win_3") || strings.Contains(string(prompt), "win_late") {
		t.Fatalf("second run:\n%s", prompt)
	}
	settleRun(t, e, runs[1].Run.ID)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	if n := len(dailyRuns(t, e)); n != 2 {
		t.Fatalf("the window recorded after today's start must wait: %d runs", n)
	}
	// No source batch ever took a daily event, though batch_size is 1.
	var batches int
	_ = e.st.View(bg, func(tx *store.Tx) error {
		recs, err := proc.List(tx)
		for _, r := range recs {
			if r.Run.Target == BatchTarget {
				batches++
			}
		}
		return err
	})
	if batches != 0 {
		t.Fatalf("the source batch took daily events: %d runs", batches)
	}
	// Tomorrow after 05:00 the late window is due.
	e.now = day.Add(29 * time.Hour)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	if n := len(dailyRuns(t, e)); n != 3 {
		t.Fatalf("the late window is due the next day: %d runs", n)
	}
}

// The owner can pause the review: nothing starts and the events keep waiting.
func TestDailyReviewPaused(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	registerBatchAgent(t, e, policy.SourcePipeline{})
	setDailyReview(t, e, policy.DailyReview{Paused: true})
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "x", e.now.Add(-48*time.Hour))
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	if n := len(dailyRuns(t, e)); n != 0 {
		t.Fatalf("paused review started %d runs", n)
	}
}

func setHandling(t *testing.T, e *env, src, mode string) {
	t.Helper()
	e.must(registry.CmdSetHandling, map[string]any{"id": src, "mode": mode})
}

func headers(t *testing.T, e *env, id, body string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_runner_event_part (event_id, part, media_type, bytes, sha256, content) VALUES (?, ?, 'application/json', ?, '', ?)`,
			id, runner.PartHeaders, len(body), body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A daily-review source never reaches the judge: its events wait in the daily queue. A conversation window of a
// session APA itself ran is left out (§9.3).
func TestDailyReviewSkipsJudgeAndLeavesOutOwnRuns(t *testing.T) {
	cls := &spyClassifier{}
	e := setupUnifiedJudgeEnv(t, cls, "", "")
	ingestOne(t, e, "src_chats", "conversation", "win_owner", domain.ConversationWindow, "planning")
	setHandling(t, e, "src_chats", domain.HandlingDailyReview)
	headers(t, e, "win_owner", `{"Session-Id":"sess-owner"}`)
	ingestOne(t, e, "src_chats", "conversation", "win_run", domain.ConversationWindow, "batch")
	headers(t, e, "win_run", `{"Session-Id":"sess-apa"}`)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: "itm_x", TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"true"}}}, e.now)
		if err != nil {
			return err
		}
		return proc.SetSession(tx, r.ID, "sess-apa")
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	if len(cls.batches) != 0 {
		t.Fatalf("a daily-review source must not reach the judge: %d requests", len(cls.batches))
	}
	var owned, run domain.SourceEvent
	_ = e.st.View(bg, func(tx *store.Tx) (err error) {
		if owned, err = runner.Event(tx, "win_owner"); err != nil {
			return err
		}
		run, err = runner.Event(tx, "win_run")
		return err
	})
	if owned.Disposition != domain.DispositionPending || owned.Queue != runner.QueueQueued || owned.QueueLevel != runner.LevelDaily {
		t.Fatalf("owner conversation must wait in the daily queue: %+v", owned)
	}
	if run.Disposition != domain.DispositionIgnored {
		t.Fatalf("APA's own session must be left out: %+v", run)
	}
}

// A chat-capture increment left pending by the retired capture is settled as ignored, not stuck (§9.3).
func TestRetiredCapturePendingIsSettled(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, &spyClassifier{}, "", "")
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at) VALUES ('capture:prj_1', 'cap_1', 'cap_1', 'capture:prj_1', 'r', 'conversation.delta', 'conversation delta', '', 'x', '', ?, '[]', '', 0, ?)`,
			e.now.UnixNano(), e.now.UnixNano())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	var ev domain.SourceEvent
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { ev, err = runner.Event(tx, "cap_1"); return })
	if ev.Disposition != domain.DispositionIgnored {
		t.Fatalf("retired capture event: %+v", ev)
	}
}

// A finished daily review run is logged under the daily target, like its queued and blocked events.
func TestDailyReviewFinishLoggedUnderDailyTarget(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	registerBatchAgent(t, e, policy.SourcePipeline{BatchSize: 1})
	setDailyReview(t, e, policy.DailyReview{At: "05:00", MaxBatch: 2})
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour)
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "text", day.Add(-2*time.Hour))
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs := dailyRuns(t, e)
	if len(runs) != 1 {
		t.Fatalf("one daily run expected, got %d", len(runs))
	}
	run := runs[0].Run
	run.State = domain.RunFailed
	e.svc.SettleBatch(bg, proc.Result{Run: run, Reason: "exit 1"})
	if err := e.st.View(bg, func(tx *store.Tx) error {
		for obj, want := range map[string]int{DailyTarget: 1, BatchTarget: 0} {
			es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvRunFinished, Object: obj}, 0, 10)
			if err != nil {
				return err
			}
			if len(es) != want {
				t.Errorf("run.finished under %s: %d, want %d", obj, len(es), want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
