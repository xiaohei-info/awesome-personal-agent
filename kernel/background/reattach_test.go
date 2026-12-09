package background

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Reattaching a misjudged-failed delegated run whose external session already finished:
// run.reattach reopens the run and its dispatch, emits run.reattached, and after Dispatcher.Reattach
// collects stdout, Settle records the real done fallback report (not blocked by the earlier synthetic
// unreported blocked report) and closes both the child item and dispatch.
func TestReattachDelegatedRunCollectsFinalReport(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	awaitSh := filepath.Join(e.dir, "await.sh")
	if err := os.WriteFile(awaitSh, []byte("#!/bin/sh\necho '{\"agentId\":\"ag_1\"}'\necho '{\"outcome\":\"done\",\"summary\":\"fixed and pushed\",\"pr\":\"https://example.invalid/pr/9\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Declare headless.await without exit_codes.not_started so the initial launch settles as failed
	// (simulating an older run that was misjudged failed before reattach).
	e.declareStartable(map[string]any{"await": map[string]any{"command": []string{awaitSh, "{run_id}"}}})
	if err := os.WriteFile(filepath.Join(e.dir, "px.sh"), []byte("echo '{\"error\":{\"code\":\"WAIT_FAILED\",\"message\":\"stream interrupted\"}}' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	parent := e.newItem("ship feature", nil, nil)
	e.open(parent)
	var child struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.quick", "title": "subtask", "start": true}).Value, &child)
	first := e.waitResult()
	if first.Run.State != domain.RunFailed {
		t.Fatalf("first settlement must be failed: %+v", first.Run)
	}
	if c := e.item(child.ID); c.Phase != domain.PhaseOpen || !strings.HasPrefix(c.StatusLabel, "blocked: ") {
		t.Fatalf("failed run writes synthetic blocked report on child: %s %q", c.Phase, c.StatusLabel)
	}

	// Delegate without GroupRules permission is denied (exit 23 / tier_closed).
	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "agent:px", Via: domain.ViaCLI, Harness: "px"}, Level: authz.LevelDelegate}
	if _, err := e.do(agent, "run.reattach", map[string]any{"run": first.Run.ID}, command.Chain{}); err == nil {
		t.Fatal("delegate without GroupRules must be denied run.reattach")
	}

	// Owner reattaches the run: run & dispatch reopen, run.reattached is emitted.
	raw := e.must(owner, "run.reattach", map[string]any{"run": first.Run.ID}).Value
	var rr ReattachResult
	if err := json.Unmarshal(raw, &rr); err != nil || rr.Run != first.Run.ID || rr.Item != child.ID || rr.From != domain.RunFailed || rr.Already {
		t.Fatalf("reattach result: %s %v", raw, err)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		d, ok, err := delegation.ByRun(tx, first.Run.ID)
		if err != nil || !ok || d.State != delegation.DispatchRunning {
			t.Fatalf("dispatch must reopen to running: ok=%v %+v %v", ok, d, err)
		}
		es, err := eventlog.Query(tx, eventlog.Filter{Object: child.ID, Type: domain.EvRunReattached, Run: first.Run.ID}, 0, 10)
		if err != nil || len(es) != 1 {
			t.Fatalf("want 1 run.reattached event, got %d %v", len(es), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Dispatcher attaches the await watcher and collects the finished external session's report.
	if _, already, err := e.disp.Reattach(bg, first.Run.ID); err != nil || already {
		t.Fatalf("disp.Reattach: %v already=%v", err, already)
	}
	second := e.waitResult()
	if second.Run.State != domain.RunSucceeded {
		t.Fatalf("reattached run must succeed: %+v %q", second.Run, second.Reason)
	}
	if c := e.item(child.ID); c.Phase != domain.PhaseDone {
		t.Fatalf("child item must move to done after fallback report: %+v", c)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		d, ok, err := delegation.ByRun(tx, first.Run.ID)
		if err != nil || !ok || d.State != delegation.DispatchEnded || d.Session != "ag_1" {
			t.Fatalf("dispatch must close with extracted session: ok=%v %+v %v", ok, d, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Reattaching a succeeded run is rejected with conflict.
	if _, err := e.do(owner, "run.reattach", map[string]any{"run": first.Run.ID}, command.Chain{}); err == nil {
		t.Fatal("succeeded run must not be reattachable")
	}
}

// Reattaching a failed delegated run that then fails again must not hit an idempotency conflict
// on background:unreported:<run>: it must emit a second run.finished, close the dispatch, and not
// trigger OnError.
func TestReattachDelegatedRunFailsAgainWithoutConflict(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	awaitSh := filepath.Join(e.dir, "await.sh")
	if err := os.WriteFile(awaitSh, []byte("#!/bin/sh\necho '{\"error\":{\"code\":\"AGENT_FAILED\",\"message\":\"still failing\"}}' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.declareStartable(map[string]any{"await": map[string]any{"command": []string{awaitSh, "{run_id}"}}})
	if err := os.WriteFile(filepath.Join(e.dir, "px.sh"), []byte("echo '{\"error\":{\"code\":\"WAIT_FAILED\",\"message\":\"stream interrupted\"}}' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	parent := e.newItem("ship feature", nil, nil)
	e.open(parent)
	var child struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.quick", "title": "subtask", "start": true}).Value, &child)
	first := e.waitResult()
	if first.Run.State != domain.RunFailed {
		t.Fatalf("first settlement must be failed: %+v", first.Run)
	}

	e.must(owner, "run.reattach", map[string]any{"run": first.Run.ID})
	if _, already, err := e.disp.Reattach(bg, first.Run.ID); err != nil || already {
		t.Fatalf("disp.Reattach: %v already=%v", err, already)
	}
	second := e.waitResult()
	if second.Run.State != domain.RunFailed {
		t.Fatalf("second settlement must be failed: %+v %q", second.Run, second.Reason)
	}
	select {
	case err := <-e.errs:
		t.Fatalf("unexpected OnError during second settlement: %v", err)
	default:
	}
	if fin := e.ofType(domain.EvRunFinished); len(fin) != 2 {
		t.Fatalf("want 2 run.finished events, got %d", len(fin))
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		d, ok, err := delegation.ByRun(tx, first.Run.ID)
		if err != nil || !ok || d.State != delegation.DispatchEnded {
			t.Fatalf("dispatch must close to ended: ok=%v %+v %v", ok, d, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Guards: no headless.await, another active run on the same target, and terminal target item are all rejected.
func TestReattachPreconditionGuards(t *testing.T) {
	e := setup(t, 0)
	item := e.newItem("target", nil, nil)
	e.open(item)
	now := time.Now()
	seed := func(target string, await []string, state domain.RunState) string {
		var r domain.Run
		if err := e.st.Update(bg, func(tx *store.Tx) (err error) {
			r, err = proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: target, TimeoutSec: 60},
				Spec: proc.Spec{Command: []string{"/bin/true"}, Await: await}}, now)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE outcall_run SET state = 'running', started_at = ? WHERE id = ?", now.UnixNano(), r.ID); err != nil {
				return err
			}
			if state != domain.RunRunning {
				return proc.Settle(tx, r.ID, state, nil, "interrupted", now)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}

	noAwait := seed(item, nil, domain.RunInterrupted)
	if _, err := e.do(owner, "run.reattach", map[string]any{"run": noAwait}, command.Chain{}); err == nil || !strings.Contains(err.Error(), "headless.await") {
		t.Fatalf("expected invalid_request for missing await: %v", err)
	}

	interrupted := seed(item, []string{"/bin/true"}, domain.RunInterrupted)
	_ = seed(item, []string{"/bin/true"}, domain.RunRunning) // another active run on the same target
	if _, err := e.do(owner, "run.reattach", map[string]any{"run": interrupted}, command.Chain{}); err == nil || !strings.Contains(err.Error(), "active run") {
		t.Fatalf("expected conflict when target has another active run: %v", err)
	}

	closed := e.newItem("done item", nil, nil)
	e.open(closed)
	runOnClosed := seed(closed, []string{"/bin/true"}, domain.RunInterrupted)
	e.must(owner, "item.transition", map[string]any{"id": closed, "to": "dropped", "reason": "no longer needed"})
	if _, err := e.do(owner, "run.reattach", map[string]any{"run": runOnClosed}, command.Chain{}); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("expected conflict for terminal target item: %v", err)
	}
}
