package background

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
