package background

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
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
	Prompt     string // the start prompt for an executor on the APA host
	// RemotePrompt is the start prompt when the executor is not on the APA host (a playbook step turn, §7.3): it says
	// there is no APA there and carries the flow's material; ReportSchema is the turn result structure, written to the
	// run directory for {report_schema}. The turn result comes back on stdout and the kernel reports it (turnResult).
	RemotePrompt string
	// RemoteFor, when set, builds the cross-host start prompt and the extra files written into runDir (relative paths
	// under runDir, e.g. materials/<id>.md) once StartTurn knows runDir and that the executor is on another host
	// (replacing RemotePrompt): the prompt names the exact paths of the files, and large materials stay out of command
	// arguments. It runs in the caller's transaction, and only for a cross-host turn.
	RemoteFor    func(runDir string) (prompt string, files map[string][]byte, err error)
	ReportSchema json.RawMessage
	TimeoutSec   int    // 0: the policy's background run time limit; otherwise at most that
	CwdMode      string // project_checkout | run_dir (empty: the project's checkout when there is one)
	Resume       string // a session of the same executor to resume (headless only)
	Repo         string // repository remote for multi-repo projects (empty: project's first repository)
	Base         string // the branch a working directory starts from ({base_branch}) when it is not the flow's base branch (FlowBase)
	// FlowBase is the flow's base branch in a repository, empty for its default branch; nil: the default branch. It is a
	// function because the repository of a turn that names none depends on the executor's host.
	FlowBase func(repo string) string
	// TurnInput is the structured turn input (a JSON object) written to turn-input.json ({turn_input}) when non-empty;
	// StartTurn sets its deadline, repo, checkout and base_branch to what the run resolves, the same as the placeholders.
	TurnInput json.RawMessage
	// Model and Thinking are what the flow sets for the turn's role; empty, or not offered by the executor's declaration
	// (checked when set, it may have changed since), is the executor's own default.
	Model, Thinking string
	Depth           int
}

// StartedTurn is what StartTurn queued. Remote is true when the turn runs on an executor that is not on the APA host.
type StartedTurn struct {
	Run    string
	Launch string // headless | wake
	Remote bool
}

// StartTurn queues the run of a flow turn in the caller's transaction (§7.3): the same launch path as every background
// run — executors.Resolve picks the target, Target.Build assembles the command — then the run is enqueued (headless) or
// recorded as an external run with its wake delivery (wake), with the run link. The outcall invoker starts it after
// commit. A refusal (no executor, not allowed by the project, declaration not confirmed, no checkout) is returned as a
// TurnRefused with its reason; the flow engine hands the flow back with it. An executor not on the APA host takes a
// playbook step turn in cross-host mode (§7.3, §13.6): RemotePrompt with the project guideline, the turn result structure
// in the run directory, remote_args with the flow item, the project's repository and the checkout for its host; it gets
// no key, and its working directory is its own.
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
	target, how, refused, err := s.turnTarget(tx, pol, t.Executor, t.Runner, t.CwdMode, t.Repo, project)
	if err != nil {
		return StartedTurn{}, err
	}
	if refused != nil {
		return StartedTurn{}, refused
	}
	if target.Remote && t.RemotePrompt == "" && t.RemoteFor == nil { // the flow pack has no cross-host wrapper
		return StartedTurn{}, &TurnRefused{Reason: RefusedNotLaunchable, Detail: domain.T("执行者 "+target.Entry.ID+" 不在 APA 主机上，回合没有跨机说明模板",
			"executor "+target.Entry.ID+" is not on the APA host and the turn has no cross-host template")}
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
	prompt, files := t.Prompt, map[string][]byte{}
	execHost := s.o.Host
	if target.Remote {
		execHost = target.Entry.Host
	}
	var repo, checkout, flowBase, base string
	if t.CwdMode != "run_dir" {
		repo, checkout = projects.RemoteRepo(project, t.Repo, execHost)
		if t.FlowBase != nil {
			flowBase = t.FlowBase(repo)
		}
		base = cmp.Or(t.Base, flowBase)
	}
	// {item_id} is the flow, not the turn: the turns of one flow on one machine share the working directory prepared for it.
	bs := executors.Spec{RunID: runID, RunDir: runDir, Resume: resume, Item: t.Flow, Repo: repo, Checkout: checkout, Base: base}
	if how.launch != policy.LaunchWake { // a wake turn runs in a session that is already there
		bs.Once, _ = executors.ByRole(target.Record.Declaration.Overrides, t.Model, t.Thinking)
	}
	if len(t.TurnInput) > 0 {
		in, err := runTurnInput(t.TurnInput, now.Add(time.Duration(timeout)*time.Second), repo, checkout, base)
		if err != nil {
			return StartedTurn{}, err
		}
		files[executors.TurnInputFile] = in
		bs.TurnInput = true
	}
	if target.Remote { // the executor works on its own machine: the run directory is only where APA prepares and collects
		clone := target.CloneRepo(repo, checkout)
		if flowBase != "" { // what is known of AGENTS.md is the default branch's (§12.5): carry the body instead of a pointer
			clone = ""
		}
		note, guide := agentsmd.RemoteNote(tx, turn.Project, clone, runDir)
		prompt = t.RemotePrompt
		var extra map[string][]byte
		if t.RemoteFor != nil {
			if prompt, extra, err = t.RemoteFor(runDir); err != nil {
				return StartedTurn{}, err
			}
		}
		if note != "" {
			shell := inject.Wrap(inject.TagChildItem, domain.T("项目规范", "project guideline"))
			prompt += "\n" + shell.Open + "\n" + shell.Truth + note + shell.Close + "\n"
		}
		if guide != nil {
			files[agentsmd.GuideFile] = guide
		}
		for rel, body := range extra {
			clean := filepath.Clean(rel)
			if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return StartedTurn{}, fmt.Errorf("background: invalid remote file path %q", rel)
			}
			files[clean] = body
		}
		if len(t.ReportSchema) > 0 { // {report_schema} names the file only when it is written
			files[executors.ReportSchemaFile] = t.ReportSchema
			bs.ReportSchema = true
		}
	}
	files[executors.PromptFileName] = []byte(prompt)
	bs.Prompt, bs.PromptFile = prompt, true
	built, err := target.Build(pol, bs)
	if err != nil {
		return StartedTurn{}, err
	}
	run.AgentSnapshot = &built.Snapshot
	req := proc.Request{Run: run}
	if how.launch == policy.LaunchWake { // the main session is the process: no run directory or command (§13.6)
		req.Run.Launch, req.External = wake.LaunchWake, true
	} else {
		dir := runDir
		if t.CwdMode != "run_dir" && !target.Remote {
			if wd, _ := projects.WorkDir("project_checkout", project, t.Repo, s.o.Host); wd != "" {
				dir = wd // a missing checkout under project_checkout was refused by turnTarget
			}
		}
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			return StartedTurn{}, err
		}
		for name, body := range files {
			dst := filepath.Join(runDir, name)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return StartedTurn{}, err
			}
			if err := os.WriteFile(dst, body, 0o600); err != nil {
				return StartedTurn{}, err
			}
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
	return StartedTurn{Run: runID, Launch: req.Run.Launch, Remote: target.Remote}, nil
}

// TurnRefusal reports why executor could not run a turn of runner with cwdMode in project now under pol (nil when it
// can): the same check StartTurn makes before it queues anything. The flow engine reads it, with the policy its step
// already read, to pass over the executors of a role's pool that cannot take the turn (§7.3).
func (s *Service) TurnRefusal(tx *store.Tx, pol policy.Policy, executor, runner, cwdMode string, project *domain.Project) (*TurnRefused, error) {
	_, _, refused, err := s.turnTarget(tx, pol, executor, runner, cwdMode, "", project)
	return refused, err
}

// turnTarget resolves the executor of a turn (executors.Resolve), how it launches, and checks it against the project's
// allowed executors and, for a headless turn under cwd_mode project_checkout, that the code is reachable where the turn
// runs: the project's checkout on the APA host, or for an executor on another host a repository or a checkout registered
// for that host. Only playbook step turns (runner task) cross hosts: a coordinator works through apa (delegating,
// permits, the ledger) as the owner's own Agent, which an executor elsewhere cannot.
func (s *Service) turnTarget(tx *store.Tx, pol policy.Policy, executor, runner, cwdMode, repo string, project *domain.Project) (target executors.Target, how launchChoice, refused *TurnRefused, err error) {
	target, err = executors.Resolve(tx, pol, executors.Want{Executor: executor, Source: executors.SourceExplicit, Runner: runner, Host: s.o.Host,
		CrossHost: runner == executors.RunnerTask})
	if err != nil {
		return target, how, nil, err
	}
	if runner == executors.RunnerMainSession {
		var ms executors.MainSession
		if m := target.Record.Declaration.MainSession; m != nil {
			ms = *m
		}
		how = launchOf(pol, "", target.Key, &ms)
	}
	if how.launch == policy.LaunchWake && s.o.Wake == nil {
		how.launch = policy.LaunchHeadless
	}
	if target.Reason == "" && project != nil {
		ref, err := executors.Ref(tx, target.Entry.ID)
		if err != nil {
			return target, how, nil, err
		}
		if !project.ExecutorAllowed(ref, s.o.Owner) {
			return target, how, &TurnRefused{Reason: RefusedNotAllowed,
				Detail: domain.T("执行者 "+target.Entry.ID+" 不在项目允许的执行者名单内", "executor "+target.Entry.ID+" is not in the project's allowed executors")}, nil
		}
	}
	if target.Reason != "" {
		return target, how, &TurnRefused{Reason: RefusedNotLaunchable, Detail: target.Reason}, nil
	}
	if cwdMode == "project_checkout" && how.launch != policy.LaunchWake {
		if target.Remote {
			if r, checkout := projects.RemoteRepo(project, repo, target.Entry.Host); r == "" && checkout == "" {
				return target, how, &TurnRefused{Reason: RefusedNoCheckout, Detail: domain.T("项目没有登记仓库，执行者 "+target.Entry.ID+" 在 "+target.Entry.Host+" 上准备不了工作目录",
					"the project registers no repository, so executor "+target.Entry.ID+" cannot prepare a working directory on "+target.Entry.Host)}, nil
			}
		} else if _, why := projects.WorkDir(cwdMode, project, repo, s.o.Host); why != "" {
			return target, how, &TurnRefused{Reason: RefusedNoCheckout, Detail: why}, nil
		}
	}
	return target, how, nil, nil
}

// Reasons a turn was not started (TurnRefused.Reason); the flow engine hands the flow back with flow_step_failed.
const (
	RefusedNotAllowed    = "executor_not_allowed" // the executor is not among the project's allowed executors (exit code 21 elsewhere)
	RefusedNotLaunchable = "executor_unavailable" // no executor chosen, not in the list, declaration not confirmed or disabled
	RefusedNoCheckout    = "no_checkout"          // cwd_mode project_checkout without a checkout on this host (another host: no repository)
)

// TurnRefused is a turn that could not be started; Detail is the reason in words.
type TurnRefused struct{ Reason, Detail string }

func (e *TurnRefused) Error() string { return "turn not started: " + e.Reason + ": " + e.Detail }

// runTurnInput is in with the values the run resolved: the deadline (launch time plus the run's time limit) and the
// repository, checkout and base branch the placeholders expand to.
func runTurnInput(in json.RawMessage, deadline time.Time, repo, checkout, base string) ([]byte, error) {
	var m map[string]json.RawMessage // the rest is kept verbatim
	if err := json.Unmarshal(in, &m); err != nil {
		return nil, fmt.Errorf("background: turn input: %w", err)
	}
	for k, v := range map[string]string{"deadline": deadline.UTC().Format(time.RFC3339), "repo": repo, "checkout": checkout, "base_branch": base} {
		m[k], _ = json.Marshal(v)
	}
	return json.Marshal(m)
}
