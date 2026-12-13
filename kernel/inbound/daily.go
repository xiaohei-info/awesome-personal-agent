package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Daily conversation review (§9.3): conversation.window events skip the judge and wait in the daily queue. Once a day,
// at the time set in the built-in daily review settings, the kernel claims every due window recorded before that time
// and launches one run of the daily-review template. There is no batch-size cap: the Agent paginates through all pending
// windows via `apa source daily-queue`, reads each with `apa source event <id> --part messages`, records each outcome
// immediately, and produces one consolidated summary pushed to the main session. If a run fails or times out partway
// through, already-disposed windows stay done and undisposed windows return to the daily queue for the next review.
const (
	// DailyTarget is the fixed target of daily review runs: at most one is in flight at a time.
	DailyTarget = "daily_review"
	// DailyTemplate is the task template of the daily review in the built-in inbound-triage pack.
	DailyTemplate = "daily-review"
)

func (s *Service) prompt(name string) (packs.Prompt, bool) {
	if s.o.Packs == nil {
		return packs.Prompt{}, false
	}
	for _, pk := range s.o.Packs.List() {
		if pk.Name == DefaultPack {
			pr, ok := pk.Prompts[name]
			return pr, ok
		}
	}
	return packs.Prompt{}, false
}

// buildDailyPrompt assembles the daily review prompt: the owner's custom text or the built-in template body, plus the
// fixed scope note telling the Agent how many windows are waiting and how to paginate them via CLI, then the same
// interestContextSection (kernel/inbound/discovery.go) the discovery prompt carries: existing interests in any phase,
// blocked topics and the discovery slots left, so a cross-day candidate the review notices does not duplicate one
// (§9.3). It never embeds conversation text or dumps a long event list.
func buildDailyPrompt(base string, count int, cut time.Time, ins []items.Interest, blocked []string, slots int) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	fmt.Fprintf(&b, domain.T(
		"\n\n## 本次回看范围\n共有 %d 个待回看对话窗口（截止 %s）。请调用 `apa source daily-queue`（或 `apa_source_daily_queue`）按页拉取全部窗口（每次翻页带 `--after <next_after>`，直到不再返回 `next_after`）；逐个用 `apa source event <事件 id> --part messages` 读原文并立即落账，全部处理完后合并输出一次结论。\n",
		"\n\n## Scope of this review\n%d conversation windows are queued for this review (cut-off %s). Paginate through all of them with `apa source daily-queue` (or `apa_source_daily_queue`, passing `--after <next_after>` until `next_after` is absent); read each window with `apa source event <id> --part messages`, record its outcome right away, and write one consolidated summary after all pages are done.\n",
	), count, cut.In(time.Local).Format(time.RFC3339))
	b.WriteString(interestContextSection(ins, blocked, slots))
	return b.String()
}

// tickDailyLocked starts today's daily review run when one is due: the review is not paused, none is in flight, none has
// already started for today's cut-off, and at least one daily window was recorded before cut. The caller holds s.batching.
func (s *Service) tickDailyLocked(ctx context.Context) error {
	now := s.o.Now()
	var (
		pol     policy.Policy
		cut     time.Time
		due     int
		busy    bool
		ranOnce bool
		target  executors.Target
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if _, pol, err = policy.Current(tx); err != nil || pol.DailyReview.Paused {
			return err
		}
		if busy, err = proc.InFlight(tx, DailyTarget); err != nil || busy {
			return err
		}
		cut = pol.DailyReview.Cut(now)
		n, err := proc.CountTargetSince(tx, DailyTarget, cut)
		if err != nil {
			return err
		}
		if ranOnce = n > 0; ranOnce {
			return nil
		}
		if due, err = runner.DailyDue(tx, cut); err != nil || due == 0 {
			return err
		}
		id, source := executors.Pick(pol, executors.Selection{Runner: executors.RunnerDailyReview})
		target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerDailyReview, Host: s.o.Batch.Host})
		return err
	}); err != nil {
		return err
	}
	if pol.DailyReview.Paused || busy || ranOnce || due == 0 {
		return nil
	}
	pr, ok := s.prompt(DailyTemplate)
	if !ok {
		return fmt.Errorf("inbound: daily review template %s/%s not loaded", DefaultPack, DailyTemplate)
	}
	if why := target.Reason; why != "" {
		return s.alertBlocked(ctx, DailyTarget, why, now)
	}
	base := pol.DailyReview.Prompt
	if base == "" {
		base = pr.Body
	}
	return s.launch(ctx, DailyTarget, executors.RunnerDailyReview, target, pol, func(tx *store.Tx, runID string) (string, error) {
		n, err := runner.ClaimAllDaily(tx, runID, cut)
		if err != nil || n == 0 {
			return "", err
		}
		who, err := s.ownerSection(tx, pol.SourcePipeline.OwnerIdentity, nil)
		if err != nil {
			return "", err
		}
		ins, blocked, slots, err := interestContext(tx, pol, now)
		if err != nil {
			return "", err
		}
		return buildDailyPrompt(strings.TrimSpace(base)+who, n, cut, ins, blocked, slots), nil
	})
}

// interestContext reads what buildDailyPrompt and buildDiscoveryPrompt need to append to their own prompts: every
// existing interest, the blocked topics and the discovery slots left at now, in the same transaction that claims the
// run's events.
func interestContext(tx *store.Tx, pol policy.Policy, now time.Time) (ins []items.Interest, blocked []string, slots int, err error) {
	if ins, err = items.Interests(tx); err != nil {
		return nil, nil, 0, err
	}
	return ins, pol.InterestSettings().BlockedTopics, items.SlotsLeft(ins, now), nil
}

// RunDailyNow starts one daily conversation review immediately for all queued conversation windows up to now (§9.3).
// Returns how many windows were claimed, or CodeConflict when one is already running, nothing is waiting, or the chosen
// executor is unavailable.
func (s *Service) RunDailyNow(ctx context.Context) (int, error) {
	if s.o.Batch.Queue == nil || s.o.Batch.RunsDir == "" {
		return 0, domain.NewError(domain.CodeConflict, "daily review runner is not attached", "check service configuration")
	}
	s.batching.Lock()
	defer s.batching.Unlock()

	now := s.o.Now()
	// Include events recorded at or before now.
	cut := now.Add(time.Nanosecond)
	var (
		pol    policy.Policy
		busy   bool
		due    int
		target executors.Target
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if _, pol, err = policy.Current(tx); err != nil {
			return err
		}
		if busy, err = proc.InFlight(tx, DailyTarget); err != nil || busy {
			return err
		}
		if due, err = runner.DailyDue(tx, cut); err != nil || due == 0 {
			return err
		}
		id, source := executors.Pick(pol, executors.Selection{Runner: executors.RunnerDailyReview})
		target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerDailyReview, Host: s.o.Batch.Host})
		return err
	}); err != nil {
		return 0, err
	}
	if busy {
		return 0, domain.NewError(domain.CodeConflict, "a daily conversation review is already running", "wait for the current run to finish")
	}
	if due == 0 {
		return 0, domain.NewError(domain.CodeConflict, "there are no conversation windows waiting for daily review", "new conversation windows are queued automatically as Agents chat")
	}
	if target.Reason != "" {
		return 0, domain.NewError(domain.CodeConflict, "daily review executor is not ready: "+target.Reason, "choose an available executor on the Schedules page")
	}
	pr, ok := s.prompt(DailyTemplate)
	if !ok {
		return 0, fmt.Errorf("inbound: daily review template %s/%s not loaded", DefaultPack, DailyTemplate)
	}
	base := pol.DailyReview.Prompt
	if base == "" {
		base = pr.Body
	}
	claimed := 0
	if err := s.launch(ctx, DailyTarget, executors.RunnerDailyReview, target, pol, func(tx *store.Tx, runID string) (string, error) {
		n, err := runner.ClaimAllDaily(tx, runID, cut)
		if err != nil || n == 0 {
			return "", err
		}
		claimed = n
		who, err := s.ownerSection(tx, pol.SourcePipeline.OwnerIdentity, nil)
		if err != nil {
			return "", err
		}
		ins, blocked, slots, err := interestContext(tx, pol, now)
		if err != nil {
			return "", err
		}
		return buildDailyPrompt(strings.TrimSpace(base)+who, n, now, ins, blocked, slots), nil
	}); err != nil {
		return 0, err
	}
	if claimed == 0 {
		return 0, domain.NewError(domain.CodeConflict, "there are no conversation windows waiting for daily review", "try again after new conversations are exported")
	}
	return claimed, nil
}

// autonomySection is the owner's autonomy policy appended to every source batch and daily review prompt (§9.3,
// Decision 138), also after a custom batch or daily review prompt: the batch only marks entries; it never decides for
// the owner because of a row (the main session asks with a class and the kernel answers).
func autonomySection(pol policy.Policy, now time.Time) string {
	return "\n\n" + strings.TrimSpace(decisions.Summary(pol, nil, now)) + "\n"
}

// launch enqueues one batch-style run for target: in one transaction it claims the events (claim returns the prompt,
// or "" when nothing is left), builds the command for the chosen executor and enqueues the run. Daily reviews and source
// batches share it, so they start the same way (§13.6).
func (s *Service) launch(ctx context.Context, tgt, runnerName string, target executors.Target, pol policy.Policy,
	claim func(tx *store.Tx, runID string) (string, error)) error {
	now := s.o.Now()
	runID, err := newBatchRunID()
	if err != nil {
		return err
	}
	runDir := filepath.Join(s.o.Batch.RunsDir, runID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	var launched bool
	err = s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if inFlight, err := proc.InFlight(tx, tgt); err != nil || inFlight {
			return err
		}
		prompt, err := claim(tx, runID)
		if err != nil || prompt == "" {
			return err
		}
		prompt += autonomySection(pol, now)
		if err := os.WriteFile(filepath.Join(runDir, "prompt.txt"), []byte(prompt), 0o600); err != nil {
			return err
		}
		built, err := target.Build(pol, executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt})
		if err != nil {
			return err
		}
		run := domain.Run{
			ID:            runID,
			Category:      domain.RunSourceBatch,
			Runner:        runnerName,
			Launch:        "headless",
			Target:        tgt,
			Harness:       target.Program(),
			SessionID:     built.SessionID,
			Access:        target.Access, // 工具档位取执行者所属声明权限卡上的值（§14.5）
			TimeoutSec:    int(pol.BackgroundRunTimeout() / time.Second),
			AgentSnapshot: &built.Snapshot,
		}
		if err := executors.CheckRun(tx, run); err != nil {
			return err
		}
		if _, err := proc.Enqueue(tx, proc.Request{
			Run:  run,
			Spec: proc.Spec{Command: built.Command, Dir: runDir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Exits: built.Exits},
		}, now); err != nil {
			return err
		}
		body, _ := json.Marshal(run)
		if _, err := eventlog.Append(tx, domain.Event{Type: domain.EvAgentQueued, Object: tgt, Actor: system.Actor, Payload: body, At: now}); err != nil {
			return err
		}
		launched = true
		return nil
	})
	if err != nil || !launched {
		_ = os.RemoveAll(runDir)
		return err
	}
	delete(s.blocked, tgt)
	return s.o.Batch.Queue.Dispatch(ctx)
}
