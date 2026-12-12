package background

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/wake"
)

// TurnStart is one flow turn to launch (§7.3, W29): its item (a flow_turn under the flow), who does it and how.
type TurnStart struct {
	Flow, Turn string
	Executor   string
	Runner     string // executors.RunnerMainSession for a coordinator, RunnerTask for a playbook step
	Prompt     string
	TimeoutSec int    // 0: the policy's background run time limit; otherwise at most that
	CwdMode    string // project_checkout | run_dir (empty: the project's checkout when there is one)
	Resume     string // a session of the same executor to resume (headless only)
	Depth      int
}

// StartedTurn is what StartTurn queued.
type StartedTurn struct {
	Run    string
	Launch string // headless | wake
}

// StartTurn queues the run of a flow turn in the caller's transaction (§7.3): the same launch path as every background
// run — executors.Resolve picks the target, Target.Build assembles the command — then the run is enqueued (headless) or
// recorded as an external run with its wake delivery (wake), with the run link. The outcall invoker starts it after
// commit. A refusal (no executor, not allowed by the project, declaration not confirmed) is returned as a NotStarted
// with its reason; the flow engine hands the flow back with it.
func (s *Service) StartTurn(tx *store.Tx, now time.Time, t TurnStart) (StartedTurn, error) {
	turn, err := items.Get(tx, t.Turn)
	if err != nil {
		return StartedTurn{}, err
	}
	pv, pol, err := policy.Current(tx)
	if err != nil {
		return StartedTurn{}, err
	}
	var project *domain.Project
	if turn.Project != "" {
		p, err := projects.Get(tx, turn.Project)
		if err != nil {
			return StartedTurn{}, err
		}
		project = &p
	}
	target, refused, err := s.turnTarget(tx, pol, t.Executor, t.Runner, project)
	if err != nil {
		return StartedTurn{}, err
	}
	if refused != nil {
		return StartedTurn{}, refused
	}
	var how launchChoice
	if t.Runner == executors.RunnerMainSession {
		var ms executors.MainSession
		if m := target.Record.Declaration.MainSession; m != nil {
			ms = *m
		}
		how = launchOf(pol, "", target.Key, &ms)
	}
	if how.launch == policy.LaunchWake && s.o.Wake == nil {
		how.launch = policy.LaunchHeadless
	}
	runID, err := newRunID()
	if err != nil {
		return StartedTurn{}, err
	}
	timeout := int(pol.BackgroundRunTimeout() / time.Second)
	if t.TimeoutSec > 0 && t.TimeoutSec < timeout {
		timeout = t.TimeoutSec
	}
	run := domain.Run{ID: runID, Category: domain.RunBackground, Runner: t.Runner, Launch: policy.LaunchHeadless, Target: t.Turn,
		Harness: target.Program(), Access: target.Access, Basis: &domain.Basis{PolicyVersion: pv}, ChainDepth: t.Depth, TimeoutSec: timeout}
	runDir := filepath.Join(s.o.RunsDir, runID)
	resume := ""
	if how.launch != policy.LaunchWake && target.Record.Declaration.Headless != nil && len(target.Record.Declaration.Headless.Resume) > 0 {
		resume = t.Resume // reused across turns only when the declaration can resume a session (§7.3)
	}
	built, err := target.Build(pol, executors.Spec{RunID: runID, RunDir: runDir, Prompt: t.Prompt, Resume: resume})
	if err != nil {
		return StartedTurn{}, err
	}
	run.AgentSnapshot = &built.Snapshot
	req := proc.Request{Run: run}
	if how.launch == policy.LaunchWake { // the main session is the process: no run directory or command (§13.6)
		req.Run.Launch, req.External = wake.LaunchWake, true
	} else {
		dir := runDir
		if t.CwdMode != "run_dir" {
			if wd, why := projects.WorkDir("project_checkout", project, s.o.Host); wd != "" {
				dir = wd
			} else if t.CwdMode == "project_checkout" && why != "" {
				return StartedTurn{}, &TurnRefused{Reason: RefusedNoCheckout, Detail: why}
			}
		}
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			return StartedTurn{}, err
		}
		if err := os.WriteFile(filepath.Join(runDir, "prompt.md"), []byte(t.Prompt), 0o600); err != nil {
			return StartedTurn{}, err
		}
		req.Run.SessionID = built.SessionID
		req.Spec = proc.Spec{Command: built.Command, Dir: dir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Steer: built.Steer,
			Inspect: built.Inspect, Exits: built.Exits}
	}
	if err := executors.CheckRun(tx, req.Run); err != nil {
		return StartedTurn{}, err
	}
	if _, err := proc.Enqueue(tx, req, now); err != nil {
		return StartedTurn{}, err
	}
	// The session id known at launch (a declaration that assigns it) is recorded now: the turn may report and the next
	// turn start before this run settles, and resuming reads it here (a session only extracted at settlement is not
	// known yet then, and the next turn starts a fresh session).
	if _, err := tx.Exec(`INSERT INTO background_run (run_id, item, target, session_id) VALUES (?, ?, ?, ?)`, runID, t.Flow, t.Turn, req.Run.SessionID); err != nil {
		return StartedTurn{}, err
	}
	if req.Run.Launch == wake.LaunchWake {
		if _, err := s.o.Wake.Open(tx, runID); err != nil {
			return StartedTurn{}, fmt.Errorf("background: wake delivery for turn %s: %w", t.Turn, err)
		}
	} else {
		s.queued.Store(true)
	}
	return StartedTurn{Run: runID, Launch: req.Run.Launch}, nil
}

// TurnRefusal reports why executor could not run a turn of runner in project now (nil when it can): the same check
// StartTurn makes before it queues anything. The flow engine reads it to pass over the executors of a role's pool that
// cannot take the turn (§7.3).
func (s *Service) TurnRefusal(tx *store.Tx, executor, runner string, project *domain.Project) (*TurnRefused, error) {
	_, pol, err := policy.Current(tx)
	if err != nil {
		return nil, err
	}
	_, refused, err := s.turnTarget(tx, pol, executor, runner, project)
	return refused, err
}

// turnTarget resolves the executor of a turn (executors.Resolve) and checks it against the project's allowed executors.
func (s *Service) turnTarget(tx *store.Tx, pol policy.Policy, executor, runner string, project *domain.Project) (executors.Target, *TurnRefused, error) {
	target, err := executors.Resolve(tx, pol, executors.Want{Executor: executor, Source: executors.SourceExplicit, Runner: runner, Host: s.o.Host})
	if err != nil {
		return target, nil, err
	}
	if target.Reason == "" && project != nil {
		ref, err := executors.Ref(tx, target.Entry.ID)
		if err != nil {
			return target, nil, err
		}
		if !project.ExecutorAllowed(ref, s.o.Owner) {
			return target, &TurnRefused{Reason: RefusedNotAllowed,
				Detail: domain.T("执行者 "+target.Entry.ID+" 不在项目允许的执行者名单内", "executor "+target.Entry.ID+" is not in the project's allowed executors")}, nil
		}
	}
	if target.Reason != "" {
		return target, &TurnRefused{Reason: RefusedNotLaunchable, Detail: target.Reason}, nil
	}
	return target, nil, nil
}

// Reasons a turn was not started (TurnRefused.Reason); the flow engine hands the flow back with flow_step_failed.
const (
	RefusedNotAllowed    = "executor_not_allowed" // the executor is not among the project's allowed executors (exit code 21 elsewhere)
	RefusedNotLaunchable = "executor_unavailable" // no executor chosen, not in the list, declaration not confirmed or disabled
	RefusedNoCheckout    = "no_checkout"          // cwd_mode project_checkout without a checkout on this host
)

// TurnRefused is a turn that could not be started; Detail is the reason in words.
type TurnRefused struct{ Reason, Detail string }

func (e *TurnRefused) Error() string { return "turn not started: " + e.Reason + ": " + e.Detail }
