package background

import (
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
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
