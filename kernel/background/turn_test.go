package background

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// startTurn creates a flow turn under flow and queues its run through StartTurn, as the flow engine does.
func (e *env) startTurn(flow, executor, resume string) (StartedTurn, string) {
	e.t.Helper()
	var started StartedTurn
	var turn string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		it, _, err := items.Create(tx, domain.Item{Phase: domain.PhaseOpen, Kind: domain.KindFlowTurn, Title: "turn", Assignee: executor}, flow, e.clock())
		if err != nil {
			return err
		}
		turn = it.ID
		started, err = e.svc.StartTurn(tx, e.clock(), TurnStart{Flow: flow, Turn: it.ID, Executor: executor, Runner: executors.RunnerMainSession,
			Prompt: "do the turn", Resume: resume, Depth: 1})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return started, turn
}

// Major #5: a headless turn whose declaration assigns the session id records it when the run is queued, so the next
// turn can resume it even when the previous turn reported (and the flow engine moved on) before its run settled; the
// resumed session is passed to the command. A wake turn records no session and ignores a resume.
func TestStartTurnRecordsTheAssignedSessionAtLaunch(t *testing.T) {
	e := setup(t, 0)
	e.gate.paused.Store(true) // nothing runs: only what StartTurn wrote is read
	e.declareStartable(map[string]any{"session": map[string]any{"assign": []string{"--session-id", "{session_id}"}}})
	flow := e.newItem("flow", nil, nil)

	first, turn1 := e.startTurn(flow, "px.quick", "")
	if first.Launch != "headless" {
		t.Fatalf("launch %q", first.Launch)
	}
	var sid string
	var ok bool
	var rec proc.Record
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if sid, ok, err = SessionOf(tx, turn1); err != nil {
			return err
		}
		rec, err = proc.Get(tx, first.Run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !ok || sid == "" || sid != rec.Run.SessionID {
		t.Fatalf("session of the unsettled turn: %q %v (run assigned %q)", sid, ok, rec.Run.SessionID)
	}

	second, _ := e.startTurn(flow, "px.quick", sid)
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, second.Run); return }); err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(rec.Spec.Command, "--resume"); i < 0 || i+1 >= len(rec.Spec.Command) || rec.Spec.Command[i+1] != sid {
		t.Fatalf("the next turn does not resume %s: %v", sid, rec.Spec.Command)
	}

	e.wakeHarness("hwake")
	w, turnW := e.startTurn(flow, "hwake", "sess-x")
	if w.Launch != "wake" {
		t.Fatalf("wake executor launched %q", w.Launch)
	}
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { sid, ok, err = SessionOf(tx, turnW); return }); err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("a wake turn recorded a session: %q", sid)
	}
}

// turnIn creates a turn under flow in project and starts it with ts filled in, as the flow engine does; the refusal of
// the pool check TurnRefusal and StartTurn are returned side by side.
func (e *env) turnIn(project string, ts TurnStart) (StartedTurn, *TurnRefused, error) {
	e.t.Helper()
	flow := e.newItem("flow", nil, map[string]any{"project": project})
	var started StartedTurn
	var startErr error
	var refused *TurnRefused
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		it, _, err := items.Create(tx, domain.Item{Phase: domain.PhaseOpen, Kind: domain.KindFlowTurn, Title: "turn", Assignee: ts.Executor, Project: project}, flow, e.clock())
		if err != nil {
			return err
		}
		ts.Flow, ts.Turn = flow, it.ID
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		p, err := projects.Get(tx, project)
		if err != nil {
			return err
		}
		if refused, err = e.svc.TurnRefusal(tx, pol, ts.Executor, ts.Runner, ts.CwdMode, &p); err != nil {
			return err
		}
		started, startErr = e.svc.StartTurn(tx, e.clock(), ts)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return started, refused, startErr
}

// The start check of a turn is the pool's check (§7.3): under cwd_mode project_checkout a headless turn on the APA host
// needs the project's checkout there and one on another host a repository of the project, while a wake turn runs in the
// main session and needs neither; a coordinator turn does not cross hosts. A playbook step turn on another host runs in
// cross-host mode: RemotePrompt, the turn result structure in the run directory, the flow in {item_id}, no local checkout.
func TestTurnStartCheckMatchesThePoolAndCrossesHosts(t *testing.T) {
	e := setup(t, 0)
	e.gate.paused.Store(true)
	e.declareStartable(map[string]any{"remote_args": []string{"--schema", "{report_schema}", "--item={item_id}", "--repo={repo}", "--base={base_branch}"}})
	e.wakeHarness("hwake")
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "P"}).Value, &p)
	task := TurnStart{Runner: executors.RunnerTask, Prompt: "LOCAL-PROMPT", RemotePrompt: "REMOTE-PROMPT", ReportSchema: json.RawMessage(`{"type":"object"}`), CwdMode: "project_checkout", Depth: 1}
	with := func(ts TurnStart, executor, runner string) TurnStart {
		ts.Executor, ts.Runner = executor, runner
		return ts
	}
	for _, c := range []struct {
		name string
		ts   TurnStart
		want string
	}{
		{"headless here without a checkout", with(task, "px.quick", executors.RunnerTask), RefusedNoCheckout},
		{"another host without a repository", with(task, "px.far", executors.RunnerTask), RefusedNoCheckout},
		{"a wake turn needs no checkout", with(task, "hwake", executors.RunnerMainSession), ""},
		{"a coordinator does not cross hosts", with(task, "px.far", executors.RunnerMainSession), RefusedNotLaunchable},
	} {
		_, refused, err := e.turnIn(p.ID, c.ts)
		var got *TurnRefused
		_ = errors.As(err, &got)
		if c.want == "" && (err != nil || refused != nil) || c.want != "" && (got == nil || got.Reason != c.want || refused == nil || refused.Reason != c.want) {
			t.Errorf("%s: StartTurn %v, TurnRefusal %+v, want %q from both", c.name, err, refused, c.want)
		}
	}

	const repo = "https://git.example/o/r.git"
	e.must(owner, "project.repo.add", map[string]any{"id": p.ID, "remote": repo})
	started, refused, err := e.turnIn(p.ID, with(task, "px.far", executors.RunnerTask))
	if err != nil || refused != nil || !started.Remote {
		t.Fatalf("cross-host step turn: %+v %v %+v", started, err, refused)
	}
	var rec proc.Record
	var flow string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if rec, err = proc.Get(tx, started.Run); err != nil {
			return err
		}
		flow, _, err = items.ParentOf(tx, rec.Run.Target)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(rec.Spec.Command, "\n")
	runDir := filepath.Join(e.runs, started.Run)
	if !strings.Contains(argv, "REMOTE-PROMPT") || strings.Contains(argv, "LOCAL-PROMPT") || !slices.Contains(rec.Spec.Command, "--item="+flow) ||
		!slices.Contains(rec.Spec.Command, "--repo="+repo) || !slices.Contains(rec.Spec.Command, "--base=") || !slices.Contains(rec.Spec.Command, filepath.Join(runDir, executors.ReportSchemaFile)) {
		t.Fatalf("cross-host argv: %q", rec.Spec.Command)
	}
	if b, err := os.ReadFile(filepath.Join(runDir, executors.ReportSchemaFile)); err != nil || string(b) != `{"type":"object"}` {
		t.Fatalf("report schema file: %s %v", b, err)
	}
	if rec.Spec.Dir != runDir || rec.Run.AgentSnapshot == nil || !rec.Run.AgentSnapshot.Remote {
		t.Fatalf("a cross-host turn runs in its run directory and is marked remote: %s %+v", rec.Spec.Dir, rec.Run.AgentSnapshot)
	}

	// A unit's turn names the branch its working directory starts from; run_dir mode has no repository, so none.
	base := with(task, "px.far", executors.RunnerTask)
	base.Base = "apa/itm_flow-integration"
	started, _, err = e.turnIn(p.ID, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, started.Run); return }); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rec.Spec.Command, "--base=apa/itm_flow-integration") {
		t.Fatalf("base branch not passed on: %q", rec.Spec.Command)
	}
	base.CwdMode = "run_dir"
	started, _, err = e.turnIn(p.ID, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, started.Run); return }); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rec.Spec.Command, "--base=") {
		t.Fatalf("base branch passed under run_dir: %q", rec.Spec.Command)
	}
}

func TestStartTurnFillsPlaceholdersRepoAndTurnInput(t *testing.T) {
	e := setup(t, 0)
	e.gate.paused.Store(true)
	// Local deterministic executor (report: stdout, no session, placeholders in headless.command).
	e.must(owner, "executor.register", map[string]any{
		"harness": "det",
		"headless": map[string]any{
			"command": []string{"apa-verify", "ci", "--item={item_id}", "--repo={repo}", "--checkout={checkout}", "--base={base_branch}", "--input={turn_input}"},
			"report":  executors.ReportStdout,
			"access":  map[string]any{"read": []string{}},
		},
		"executors": []map[string]any{{"id": "det.ci", "kind": "external-cli"}},
	})
	// Cross-host executor with {turn_input} in remote_args.
	e.declareStartable(map[string]any{
		"remote_args": []string{"--schema", "{report_schema}", "--input={turn_input}", "--item={item_id}", "--repo={repo}", "--checkout={checkout}", "--base={base_branch}"},
	})

	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "Multi"}).Value, &p)
	const repoA = "https://git.example/o/alpha.git"
	const repoB = "https://git.example/o/beta.git"
	const repoC = "https://git.example/o/gamma.git"
	e.must(owner, "project.repo.add", map[string]any{"id": p.ID, "remote": repoA})
	e.must(owner, "project.repo.add", map[string]any{"id": p.ID, "remote": repoB})
	e.must(owner, "project.repo.add", map[string]any{"id": p.ID, "remote": repoC})
	e.must(owner, "project.checkout.set", map[string]any{"id": p.ID, "remote": repoA, "host": "h", "path": "/work/alpha"})
	e.must(owner, "project.checkout.set", map[string]any{"id": p.ID, "remote": repoB, "host": "h", "path": "/work/beta"})
	e.must(owner, "project.checkout.set", map[string]any{"id": p.ID, "remote": repoB, "host": "far", "path": "/srv/beta"})

	turnInput := json.RawMessage(`{"v":1,"step":"verify","repo":"https://git.example/o/beta.git"}`)

	// Local turn targeting repoB (matched via SSH URL / SameRepo).
	started, _, err := e.turnIn(p.ID, TurnStart{
		Executor: "det.ci", Runner: executors.RunnerTask, Prompt: "unused",
		CwdMode: "project_checkout", Repo: "git@git.example:o/beta.git", Base: "apa/itm_root-integration",
		TurnInput: turnInput, TimeoutSec: 600, Depth: 1,
	})
	if err != nil || started.Remote {
		t.Fatalf("local deterministic turn: %+v %v", started, err)
	}
	var rec proc.Record
	var flow string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if rec, err = proc.Get(tx, started.Run); err != nil {
			return err
		}
		flow, _, err = items.ParentOf(tx, rec.Run.Target)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(e.runs, started.Run)
	wantInput := filepath.Join(runDir, executors.TurnInputFile)
	if rec.Spec.Dir != "/work/beta" {
		t.Fatalf("local Dir = %q, want /work/beta", rec.Spec.Dir)
	}
	for _, arg := range []string{"--item=" + flow, "--repo=" + repoB, "--checkout=/work/beta", "--base=apa/itm_root-integration", "--input=" + wantInput} {
		if !slices.Contains(rec.Spec.Command, arg) {
			t.Fatalf("local command missing %q: %q", arg, rec.Spec.Command)
		}
	}
	// turn-input.json keeps the caller's fields and carries what the run resolved, the same as the placeholders.
	readInput := func(path string) map[string]any {
		t.Helper()
		var m map[string]any
		if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &m) != nil {
			t.Fatalf("turn-input.json %s = %q (%v)", path, b, err)
		}
		return m
	}
	deadline := e.clock().Add(600 * time.Second).UTC().Format(time.RFC3339)
	if m := readInput(wantInput); m["v"] != 1.0 || m["step"] != "verify" || m["repo"] != repoB || m["checkout"] != "/work/beta" ||
		m["base_branch"] != "apa/itm_root-integration" || m["deadline"] != deadline {
		t.Fatalf("local turn-input.json = %v, deadline want %s", m, deadline)
	}
	if rec.Run.AgentSnapshot == nil || rec.Run.AgentSnapshot.Report != executors.ReportStdout || rec.Run.AgentSnapshot.Remote {
		t.Fatalf("local snapshot = %+v", rec.Run.AgentSnapshot)
	}
	if rec.Run.SessionID != "" {
		t.Fatalf("sessionless stdout executor recorded session %q", rec.Run.SessionID)
	}

	// Local turn targeting repoC (no checkout on host h) under project_checkout must refuse.
	if _, _, err := e.turnIn(p.ID, TurnStart{
		Executor: "det.ci", Runner: executors.RunnerTask, Prompt: "unused",
		CwdMode: "project_checkout", Repo: repoC, Depth: 1,
	}); err == nil {
		t.Fatal("expected refusal when target repo has no local checkout")
	} else {
		var tr *TurnRefused
		if !errors.As(err, &tr) || tr.Reason != RefusedNoCheckout {
			t.Fatalf("got %v, want %s", err, RefusedNoCheckout)
		}
	}

	// Cross-host turn targeting repoB gets remote checkout and turn-input.json.
	started, _, err = e.turnIn(p.ID, TurnStart{
		Executor: "px.far", Runner: executors.RunnerTask, Prompt: "LOCAL", RemotePrompt: "REMOTE",
		ReportSchema: json.RawMessage(`{"type":"object"}`), CwdMode: "project_checkout",
		Repo: "o/beta", Base: "apa/itm_root-integration", TurnInput: turnInput, Depth: 1,
	})
	if err != nil || !started.Remote {
		t.Fatalf("remote turn: %+v %v", started, err)
	}
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if rec, err = proc.Get(tx, started.Run); err != nil {
			return err
		}
		flow, _, err = items.ParentOf(tx, rec.Run.Target)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runDir = filepath.Join(e.runs, started.Run)
	wantInput = filepath.Join(runDir, executors.TurnInputFile)
	for _, arg := range []string{"--item=" + flow, "--repo=" + repoB, "--checkout=/srv/beta", "--base=apa/itm_root-integration", "--input=" + wantInput} {
		if !slices.Contains(rec.Spec.Command, arg) {
			t.Fatalf("remote command missing %q: %q", arg, rec.Spec.Command)
		}
	}
	if m := readInput(wantInput); m["step"] != "verify" || m["repo"] != repoB || m["checkout"] != "/srv/beta" || m["base_branch"] != "apa/itm_root-integration" {
		t.Fatalf("remote turn-input.json = %v", m)
	}

	// Without a branch of its own the turn starts from the flow's base branch in the repository it resolved to: for a turn
	// that names none, the first one with a checkout on the executor's host.
	flowBases := func(repo string) string { return map[string]string{repoA: "feature/a", repoB: "feature/b"}[repo] }
	for executor, want := range map[string]string{"det.ci": "feature/a", "px.far": "feature/b"} {
		started, _, err = e.turnIn(p.ID, TurnStart{Executor: executor, Runner: executors.RunnerTask, Prompt: "LOCAL", RemotePrompt: "REMOTE",
			CwdMode: "project_checkout", FlowBase: flowBases, TurnInput: turnInput, Depth: 1})
		if err != nil {
			t.Fatalf("%s: %v", executor, err)
		}
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, started.Run); return }); err != nil {
			t.Fatal(err)
		}
		if m := readInput(filepath.Join(e.runs, started.Run, executors.TurnInputFile)); m["base_branch"] != want || !slices.Contains(rec.Spec.Command, "--base="+want) {
			t.Fatalf("%s: base_branch %v, want %s; %q", executor, m["base_branch"], want, rec.Spec.Command)
		}
	}

	// Under run_dir, repo/checkout/base expand to empty while turn-input.json is still written.
	started, _, err = e.turnIn(p.ID, TurnStart{
		Executor: "det.ci", Runner: executors.RunnerTask, Prompt: "unused",
		CwdMode: "run_dir", Repo: repoB, Base: "apa/itm_root-integration", TurnInput: turnInput, Depth: 1,
	})
	if err != nil {
		t.Fatalf("run_dir turn: %v", err)
	}
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, started.Run); return }); err != nil {
		t.Fatal(err)
	}
	runDir = filepath.Join(e.runs, started.Run)
	for _, arg := range []string{"--repo=", "--checkout=", "--base=", "--input=" + filepath.Join(runDir, executors.TurnInputFile)} {
		if !slices.Contains(rec.Spec.Command, arg) {
			t.Fatalf("run_dir command missing %q: %q", arg, rec.Spec.Command)
		}
	}
	if m := readInput(filepath.Join(runDir, executors.TurnInputFile)); m["repo"] != "" || m["checkout"] != "" || m["base_branch"] != "" {
		t.Fatalf("run_dir turn-input.json = %v", m)
	}
}
