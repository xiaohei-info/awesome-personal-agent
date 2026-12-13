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

// The daily queue (§9.3): events wait until the daily start time; ONE run per day claims every window recorded before
// that time with no batch-size cap; the Agent paginates via `apa source daily-queue`; late windows wait for tomorrow;
// the source batch never takes daily events; the prompt carries no conversation text.
func TestDailyReviewRunsOncePerDayWithoutBatchCap(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	q, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{BatchSize: 1})
	setDailyReview(t, e, policy.DailyReview{At: "05:00"})
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour) // 06:00: after today's start
	for _, id := range []string{"win_1", "win_2", "win_3", "win_4", "win_5"} {
		enqueueEvent(t, e, id, runner.LevelDaily, "SECRET-CONVERSATION-TEXT", day.Add(-2*time.Hour))
	}
	enqueueEvent(t, e, "win_late", runner.LevelDaily, "SECRET-CONVERSATION-TEXT", day.Add(5*time.Hour+30*time.Minute))

	// All 5 windows before 05:00 are claimed in ONE run; the 05:30 window stays queued for tomorrow.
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
	if strings.Contains(p, "SECRET-CONVERSATION-TEXT") || !strings.Contains(p, "apa source daily-queue") || !strings.Contains(p, "5") {
		t.Fatalf("prompt must carry scope and CLI pagination instruction only:\n%s", p)
	}
	// Verify all 5 due windows are running under this run, while win_late remains queued.
	if err := e.st.View(bg, func(tx *store.Tx) error {
		inRun, err := runner.InRun(tx, runs[0].Run.ID)
		if err != nil || len(inRun) != 5 {
			t.Fatalf("all 5 due windows must be claimed in one run, got %d (%v)", len(inRun), err)
		}
		late, err := runner.Event(tx, "win_late")
		if err != nil || late.Queue != runner.QueueQueued {
			t.Fatalf("late window must stay queued: %+v (%v)", late, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate partial progress then failure/timeout: 2 disposed windows stay done; 3 undisposed return to queued (never dropped).
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		for _, id := range []string{"win_1", "win_2"} {
			if _, err := tx.Exec(`UPDATE sources_runner_event SET disposition = 'ignored', queue_state = 'done' WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settleRun(t, e, runs[0].Run.ID)
	failed := runs[0].Run
	failed.State = domain.RunFailed
	e.svc.SettleBatch(bg, proc.Result{Run: failed, Reason: "timeout"})

	// Same day after today's run finished: TickQueue does NOT start a second run today even though 3 windows remain queued.
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	if n := len(dailyRuns(t, e)); n != 1 {
		t.Fatalf("must not launch a second automatic daily review on the same day, got %d", n)
	}
	// Verify disposed stayed done and undisposed returned to queued (not unjudged).
	if err := e.st.View(bg, func(tx *store.Tx) error {
		for _, id := range []string{"win_1", "win_2"} {
			ev, err := runner.Event(tx, id)
			if err != nil || ev.Disposition != domain.DispositionIgnored || ev.Queue != runner.QueueDone {
				t.Fatalf("disposed %s lost progress: %+v (%v)", id, ev, err)
			}
		}
		for _, id := range []string{"win_3", "win_4", "win_5"} {
			ev, err := runner.Event(tx, id)
			if err != nil || ev.Disposition != domain.DispositionPending || ev.Queue != runner.QueueQueued {
				t.Fatalf("undisposed %s must return to queued: %+v (%v)", id, ev, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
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

	// Next day after 05:00: resumes the 3 undisposed windows PLUS win_late (4 total) in one run.
	e.now = day.Add(29 * time.Hour)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs = dailyRuns(t, e)
	if len(runs) != 2 {
		t.Fatalf("next day must resume remaining windows + late window: %d runs", len(runs))
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		inRun, err := runner.InRun(tx, runs[1].Run.ID)
		if err != nil || len(inRun) != 4 {
			t.Fatalf("next day run must claim 3 resumed + 1 late = 4 windows, got %d (%v)", len(inRun), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The daily review only audits the ledger against the conversations: its prompt carries neither the interest
// context (existing interests, blocked topics, slots) nor the possible-interest category; interest discovery owns
// those (§9.3).
func TestDailyReviewPromptCarriesNoInterestContext(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{})
	setDailyReview(t, e, policy.DailyReview{At: "05:00"})
	e.must("item.create", map[string]any{"kind": "interest", "phase": "open", "title": "Kids football club"})
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "interests", func(p *policy.Policy) error {
			p.Interests = &policy.Interests{Discover: true, BlockedTopics: []string{"Crypto"}}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour)
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "text", day.Add(-time.Hour))
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs := dailyRuns(t, e)
	if len(runs) != 1 {
		t.Fatalf("one daily run expected, got %d", len(runs))
	}
	p, err := os.ReadFile(filepath.Join(runsDir, runs[0].Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(p), "本次回看范围") {
		t.Fatalf("daily review prompt lacks its scope note:\n%s", p)
	}
	for _, not := range []string{"已有的兴趣", "Kids football club", "屏蔽话题", "Crypto", "本次名额", "kind interest", "可能的兴趣"} {
		if strings.Contains(string(p), not) {
			t.Fatalf("daily review prompt carries %q:\n%s", not, p)
		}
	}
}

// Custom prompt overrides the built-in template body while preserving the kernel's scope and pagination note.
func TestDailyReviewCustomPrompt(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{})
	setDailyReview(t, e, policy.DailyReview{At: "05:00", Prompt: "MY CUSTOM DAILY REVIEW PROMPT"})
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour)
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "secret", day.Add(-time.Hour))
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs := dailyRuns(t, e)
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	p, err := os.ReadFile(filepath.Join(runsDir, runs[0].Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(p), "MY CUSTOM DAILY REVIEW PROMPT") || !strings.Contains(string(p), "apa source daily-queue") {
		t.Fatalf("custom prompt must keep scope note:\n%s", p)
	}
}

// RunDailyNow manually launches a daily review for all queued windows up to now, and rejects when busy or empty.
func TestRunDailyNow(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	registerBatchAgent(t, e, policy.SourcePipeline{})
	if _, err := e.svc.RunDailyNow(bg); err == nil {
		t.Fatal("RunDailyNow with no queued windows must fail")
	}
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "text", e.now.Add(-time.Minute))
	enqueueEvent(t, e, "win_2", runner.LevelDaily, "text", e.now)
	n, err := e.svc.RunDailyNow(bg)
	if err != nil || n != 2 {
		t.Fatalf("RunDailyNow: n=%d err=%v", n, err)
	}
	if _, err := e.svc.RunDailyNow(bg); err == nil {
		t.Fatal("RunDailyNow while already running must fail")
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

// Conversation windows automatically route to the daily queue without setting any source handling_mode,
// and never reach the judge. A conversation window of a session APA itself ran is left out (§9.3).
func TestConversationWindowSkipsJudgeAndLeavesOutOwnRuns(t *testing.T) {
	cls := &spyClassifier{}
	e := setupUnifiedJudgeEnv(t, cls, "", "")
	ingestOne(t, e, "src_chats", "conversation", "win_owner", domain.ConversationWindow, "planning")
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
		t.Fatalf("conversation.window must not reach the judge: %d requests", len(cls.batches))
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
	setDailyReview(t, e, policy.DailyReview{At: "05:00"})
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

// 自治约定（§9.3，决定 138）：批处理（自定义说明之后也附）与每日回看的提示词末尾都附自治约定摘要；本人写了补充说明就接在摘要后。
// 批处理只用它在结论里标注，不自己动手。
func TestAutonomyReachesBatchAndDailyPrompts(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{BatchSize: 1, BatchPrompt: "自定义批处理说明"})
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.Local)
	e.now = day.Add(6 * time.Hour)
	read := func(id string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(runsDir, id, "prompt.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	enqueueEvent(t, e, "ev_1", runner.LevelNormal, "body", e.now)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	first := latestBatchRun(t, e)
	if p := read(first.Run.ID); !strings.Contains(p, "自定义批处理说明") || !strings.Contains(p, "\n\nThe user's autonomy policy") ||
		!strings.Contains(p, "\nThe user decides: owner.accept.review") || strings.Contains(p, "supplement") {
		t.Fatalf("a new install asks first, no supplement:\n%s", p)
	}
	settleRun(t, e, first.Run.ID)

	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "autonomy", func(p *policy.Policy) error {
			p.Autonomy = policy.Autonomy{Preset: policy.PresetRoutine, Supplement: "团队 A：评审任务书必读 AGENTS.md"}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	enqueueEvent(t, e, "ev_2", runner.LevelNormal, "body", e.now)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	p := read(latestBatchRun(t, e).Run.ID)
	if !strings.Contains(p, "自定义批处理说明") || !strings.Contains(p, "id=ev_2") ||
		!strings.Contains(p, "\nDecided without asking: owner.accept.review, owner.close") || !strings.HasSuffix(p, "\n团队 A：评审任务书必读 AGENTS.md\n") {
		t.Fatalf("batch prompt carries the autonomy policy at the end:\n%s", p)
	}

	setDailyReview(t, e, policy.DailyReview{At: "05:00"})
	enqueueEvent(t, e, "win_1", runner.LevelDaily, "chat", day.Add(-2*time.Hour))
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	runs := dailyRuns(t, e)
	if len(runs) != 1 || !strings.HasSuffix(read(runs[0].Run.ID), "\n团队 A：评审任务书必读 AGENTS.md\n") {
		t.Fatalf("daily review prompt carries the autonomy policy: %d runs", len(runs))
	}
}
