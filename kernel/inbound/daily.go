package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Daily review (§9.3): events of daily-review sources skip the judge and wait in the daily queue. Once a day, at the
// time set in the daily review settings, the kernel hands the events recorded before that time to one run of the
// daily-review template; the run checks them against the ledger and records outcomes with the same event-disposition
// commands as a source batch. One review runs at a time; when more events are due than one run takes, the next run
// starts at the next tick after it ends. The run is a source batch in every other respect: the same wrap-up
// (SettleBatch), retries and result delivery.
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

// buildDailyPrompt is the review prompt: the owner's custom text or the built-in template body, then only the metadata
// of the windows in this review (event id, source, time, number of messages); never their text (§9.3).
func buildDailyPrompt(base string, evs []domain.SourceEvent) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	b.WriteString(domain.T("\n\n## 本次回看的对话（仅元信息，请用 `apa source event <id>` 读原文）\n",
		"\n\n## Conversations in this review (metadata only; read each with `apa source event <id>`)\n"))
	for i, ev := range evs {
		fmt.Fprintf(&b, "%d. id=%s | source=%s | type=%s | time=%s\n", i+1, ev.ID, ev.SourceID, ev.Type, ev.OccurredAt.UTC().Format(time.RFC3339))
	}
	return b.String()
}

// tickDailyLocked starts a daily review run when one is due: the review is not paused, none is in flight, and events of
// the daily queue were recorded before today's start time. The caller holds s.batching.
func (s *Service) tickDailyLocked(ctx context.Context) error {
	now := s.o.Now()
	var (
		pol    policy.Policy
		due    int
		busy   bool
		target executors.Target
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if _, pol, err = policy.Current(tx); err != nil || pol.DailyReview.Paused {
			return err
		}
		if busy, err = proc.InFlight(tx, DailyTarget); err != nil || busy {
			return err
		}
		if due, err = runner.DailyDue(tx, pol.DailyReview.Cut(now)); err != nil || due == 0 {
			return err
		}
		id, source := executors.Pick(pol, executors.Selection{Runner: executors.RunnerDailyReview})
		target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerDailyReview, Host: s.o.Batch.Host})
		return err
	}); err != nil {
		return err
	}
	if pol.DailyReview.Paused || busy || due == 0 {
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
		evs, err := runner.ClaimDaily(tx, runID, pol.DailyReview.Cut(now), pol.DailyReview.MaxBatchSize())
		if err != nil || len(evs) == 0 {
			return "", err
		}
		return buildDailyPrompt(base, evs), nil
	})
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
