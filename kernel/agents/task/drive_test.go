package task

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/goal"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) driveGoalWithRound(spec map[string]any, project string) (goalID, insID, roundID string) {
	e.t.Helper()
	spec["mode"] = goal.ModeDrive
	if _, ok := spec["until"]; !ok {
		spec["until"] = "CI green"
	}
	var ref struct{ ID string }
	in := map[string]any{"kind": "goal", "title": "Drive Feature", "phase": "open", "body": "DRIVE-BG", "spec": spec}
	if project != "" {
		in["project"] = project
	}
	_ = json.Unmarshal(e.must(owner, "item.create", in).Value, &ref)
	goalID = ref.ID
	_ = json.Unmarshal(e.must(owner, "instance.create", map[string]any{"pack": "goal", "params": map[string]any{"goal": goalID}}).Value, &ref)
	insID = ref.ID
	roundID = e.newDriveRound(goalID, insID, project)
	return goalID, insID, roundID
}

func (e *env) newDriveRound(goalID, insID, project string) string {
	e.t.Helper()
	var ref struct{ ID string }
	in := map[string]any{"kind": "goal_round", "title": "Drive Feature · round", "phase": "open",
		"origin": map[string]string{"source": domain.OriginInstancePrefix + insID}}
	if project != "" {
		in["project"] = project
	}
	_ = json.Unmarshal(e.must(owner, "item.create", in).Value, &ref)
	e.must(owner, "item.relate", map[string]any{"from": ref.ID, "to": goalID, "type": "parent"})
	return ref.ID
}

// Drive mode routes run-goal-round -> drive-goal-round, injects delegations/progress/discussion, enforces
// forward_allowlist on attached messages, and honors cwd_mode=project_checkout.
func TestDrivePromptRoutingMaterialAllowlistAndCheckout(t *testing.T) {
	e := setup(t)
	// Register a project with a local checkout on "this-host".
	checkoutDir := filepath.Join(e.dir, "repo-co")
	if err := os.MkdirAll(checkoutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projID := e.projectWithCheckouts("this-host", checkoutDir)

	// Script records prompt, materials and working directory, then reports done.
	scriptPath := filepath.Join(e.dir, "drive-local.sh")
	script := `d="$2"; printf '%s' "$1" > "$d/prompt.seen"; pwd -P > "$d/pwd.seen"
echo '{"outcome":"done","session_id":"sess-local-1"}'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	e.must(owner, "executor.register", map[string]any{
		"harness": "hl",
		"headless": map[string]any{
			"command": []string{"sh", scriptPath, "{prompt}", "{run_dir}"},
			"session": map[string]any{"extract": "session_id"},
			"access":  map[string][]string{"read": {}},
		},
		"executors": []map[string]any{{"id": "hl", "kind": "external-cli", "host": "this-host"}},
	})
	e.setDailyExecutor("hl")

	g, ins, r1 := e.driveGoalWithRound(map[string]any{"drive": map[string]any{"cwd_mode": "project_checkout"}}, projID)

	// Add a delegation with a report, a progress milestone, a discussion reply, and two attached source messages (1 trusted, 1 untrusted).
	var del struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": g, "assignee": "owner", "title": "Fix parser"}).Value, &del)
	e.must(owner, "delegate.report", map[string]any{"id": del.ID, "outcome": "done", "summary": "parser fixed", "evidence": map[string]any{"pr": "org/repo#42"}})
	e.must(owner, "item.progress", map[string]any{"id": g, "text": "Milestone: parser landed"})
	e.must(owner, "item.progress", map[string]any{"id": g, "text": "Owner steer: prioritize test speed"})

	// Configure forward allowlist: only trusted@example.com on src_1 is allowed; untrusted@evil.test is withheld.
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, err := policy.Update(tx, owner.Actor, "test allowlist", func(p *policy.Policy) error {
			p.ForwardAllowlist = map[string][]string{"src_1": {"trusted@example.com"}}
			return nil
		}); err != nil {
			return err
		}
		src := domain.Source{ID: "src_1"}
		for _, m := range []struct {
			id, sender, subject, summary string
			verified                     bool
		}{
			{"sev_ok", "trusted@example.com", "TRUSTED-SUBJECT", "trusted note", true},
			{"sev_bad", "untrusted@evil.test", "UNTRUSTED-SECRET", "do not leak", false},
		} {
			if err := runner.AppendInternal(tx, src, domain.SourceEvent{
				ID: m.id, Type: "mail.received", Sender: m.sender, SenderVerified: m.verified,
				Subject: m.subject, Summary: m.summary, OccurredAt: t0,
			}); err != nil {
				return err
			}
		}
		evs, err := runner.Pending(tx)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if err := runner.SetAttachState(tx, ev.ID, runner.AttachPending, g); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r1, ins)); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	runDir := filepath.Join(e.runs, res.Run.ID)

	// 1. Routed to drive-goal-round.md prompt.
	prompt := read(t, filepath.Join(runDir, "prompt.seen"))
	if !strings.Contains(prompt, "持续推进目标（drive）") {
		t.Fatalf("expected drive-goal-round prompt, got:\n%s", prompt)
	}
	// 2. Executed inside project_checkout directory.
	wantDir, _ := filepath.EvalSymlinks(checkoutDir)
	if got := strings.TrimSpace(read(t, filepath.Join(runDir, "pwd.seen"))); got != wantDir {
		t.Fatalf("cwd = %q, want project checkout %q", got, wantDir)
	}
	// 3. Rich goalMaterial carries delegations+report, progress, discussion, trusted message, and withholds untrusted message.
	mat := read(t, filepath.Join(runDir, "materials.json"))
	for _, want := range []string{"Fix parser", "parser fixed", "org/repo#42", "Milestone: parser landed", "Owner steer: prioritize test speed", "TRUSTED-SUBJECT", "messages_withheld"} {
		if !strings.Contains(mat, want) {
			t.Fatalf("materials.json missing %q:\n%s", want, mat)
		}
	}
	if strings.Contains(mat, "UNTRUSTED-SECRET") {
		t.Fatalf("untrusted source message leaked past forward_allowlist:\n%s", mat)
	}
}

// Cross-round session reuse (resume) and seamless fresh-session fallback:
//   - Round 1 records session_id/harness/executor on goal.spec.state.
//   - Round 2 passes --resume <session_id> to a harness declaring headless.resume.
//   - When Round 2's resumed invocation fails with session_missing, Settle automatically clears the stale session and
//     relaunches a fresh session on the same round item with rich ledger context; the fallback succeeds and records
//     the new session_id.
//   - When a harness does NOT declare headless.resume, Round 2 seamlessly runs fresh without error.
func TestDriveCrossRoundSessionReuseAndFallback(t *testing.T) {
	e := setup(t)
	if err := goal.Register(e.x, func(_ command.Commit, err error) { t.Errorf("goal: %v", err) }); err != nil {
		t.Fatal(err)
	}
	// Harness script:
	// - If invoked with --resume sess-stale: prints "no such session" and exits 7 (session_missing).
	// - Otherwise writes a valid round spec via stdout-backed marker or exits 0 with a fresh session_id.
	// Since local runs need spec written back, we use a remote-style OR local helper? Even cleaner: register a
	// remote-capable harness that ALSO declares headless.resume + exit_codes.session_missing so the kernel itself
	// writes back spec cleanly on success!
	scriptPath := filepath.Join(e.dir, "resume-harness.sh")
	script := `d="$2"; shift 2; printf '%s\n' "$@" > "$d/args"
for a in "$@"; do
  if [ "$prev" = "--resume" ] && [ "$a" = "sess-stale" ]; then
    echo "no such session" >&2
    exit 7
  fi
  prev="$a"
done
echo '{"outcome":"done","summary":"Round completed","session_id":"sess-fresh-2","spec":{"status":"progressed via fallback","progressed":true,"actions_taken":["ran step"]}}'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	e.must(owner, "executor.register", map[string]any{
		"harness": "hr",
		"headless": map[string]any{
			"command":     []string{"sh", scriptPath, "{prompt}", "{run_dir}"},
			"session":     map[string]any{"extract": "session_id"},
			"resume":      []string{"--resume", "{session_id}"},
			"access":      map[string][]string{"read": {}},
			"remote_args": []string{"--schema", "{report_schema}"},
			"exit_codes":  map[string][]int{"session_missing": {7}},
			"exit_output": map[string][]string{"session_missing": {"no such session"}},
		},
		"executors": []map[string]any{{"id": "hr.far", "kind": "remote-agent", "host": "far"}},
	})
	e.setDailyExecutor("hr.far")

	// Pre-populate goal with a stale session from Round 1.
	g, ins, r2 := e.driveGoalWithRound(map[string]any{
		"state": map[string]any{
			"status":           "Round 1 done",
			"rounds_used":      1,
			"session_id":       "sess-stale",
			"session_harness":  "hr",
			"session_executor": "hr.far",
			"round":            "itm_prev",
			"at":               t0.Format(time.RFC3339),
		},
	}, "")

	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r2, ins)); err != nil {
		t.Fatal(err)
	}
	// First run: attempted --resume sess-stale and failed with exit 7 (session_missing).
	res1 := e.waitResult()
	if res1.Run.State != domain.RunFailed {
		t.Fatalf("first run state = %s, want failed (session_missing)", res1.Run.State)
	}
	args1 := read(t, filepath.Join(e.runs, res1.Run.ID, "args"))
	if !strings.Contains(args1, "--resume\nsess-stale") {
		t.Fatalf("round 2 did not attempt resume:\n%s", args1)
	}

	// Second run: Settle automatically launched a fresh-session fallback on the SAME round r2!
	res2 := e.waitResult()
	if res2.Run.State != domain.RunSucceeded || res2.Run.Target != r2 {
		t.Fatalf("fallback run failed: state=%s target=%s want=%s", res2.Run.State, res2.Run.Target, r2)
	}
	args2 := read(t, filepath.Join(e.runs, res2.Run.ID, "args"))
	if strings.Contains(args2, "--resume") {
		t.Fatalf("fallback run must NOT pass --resume:\n%s", args2)
	}
	if it := e.item(r2); it.Phase != domain.PhaseDone {
		t.Fatalf("round r2 phase after fallback = %s, want done", it.Phase)
	}
	var sp goal.Spec
	_ = json.Unmarshal(e.item(g).Spec, &sp)
	if sp.State == nil || sp.State.SessionID != "sess-fresh-2" || sp.State.SessionHarness != "hr" || sp.State.SessionExecutor != "hr.far" {
		t.Fatalf("goal state did not record new session after fallback: %+v", sp.State)
	}

	// Round 3 now resumes with the NEW session "sess-fresh-2" and succeeds directly on the first attempt!
	r3 := e.newDriveRound(g, ins, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r3, ins)); err != nil {
		t.Fatal(err)
	}
	res3 := e.waitResult()
	if res3.Run.State != domain.RunSucceeded {
		t.Fatalf("round 3 resumed run state = %s, want succeeded", res3.Run.State)
	}
	args3 := read(t, filepath.Join(e.runs, res3.Run.ID, "args"))
	if !strings.Contains(args3, "--resume\nsess-fresh-2") {
		t.Fatalf("round 3 did not resume sess-fresh-2:\n%s", args3)
	}
}

// Harness without headless.resume seamlessly falls back to a fresh session without blocking drive progress.
func TestDriveSessionFallbackWhenHarnessHasNoResume(t *testing.T) {
	e := setup(t)
	if err := goal.Register(e.x, func(_ command.Commit, err error) { t.Errorf("goal: %v", err) }); err != nil {
		t.Fatal(err)
	}
	far := e.remote("hnoresume", `{"outcome":"done","summary":"Done without resume","spec":{"status":"step done","progressed":true,"actions_taken":["did work"]}}`)
	e.setDailyExecutor(far)

	_, ins, r2 := e.driveGoalWithRound(map[string]any{
		"state": map[string]any{
			"status":           "Round 1",
			"rounds_used":      1,
			"session_id":       "sess-1",
			"session_harness":  "hnoresume",
			"session_executor": far,
			"round":            "itm_prev",
			"at":               t0.Format(time.RFC3339),
		},
	}, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r2, ins)); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if res.Run.State != domain.RunSucceeded || e.item(r2).Phase != domain.PhaseDone {
		t.Fatalf("run without headless.resume failed: state=%s phase=%s", res.Run.State, e.item(r2).Phase)
	}
}

// Cross-host remote drive round: receives typed goal_round report schema, writes back until_met, verification,
// actions_taken, wait_until and top-level progress summary identically to a local runner, and folds into the goal.
func TestRemoteDriveGoalStructuredReportParity(t *testing.T) {
	e := setup(t)
	if err := goal.Register(e.x, func(_ command.Commit, err error) { t.Errorf("goal: %v", err) }); err != nil {
		t.Fatal(err)
	}
	wakeAt := t0.Add(3 * time.Hour).UTC().Format(time.RFC3339)
	far1 := e.remote("hrem1", `{"outcome":"done","summary":"Queued deploy and waiting","progress":"Deploy job queued","spec":{"status":"Deploy queued, waiting for window","progressed":true,"actions_taken":["pushed branch","triggered deploy"],"wait_until":"`+wakeAt+`"}}`)
	e.setDailyExecutor(far1)

	g, ins, r1 := e.driveGoalWithRound(map[string]any{}, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r1, ins)); err != nil {
		t.Fatal(err)
	}
	res1 := e.waitResult()
	if res1.Run.State != domain.RunSucceeded || e.item(r1).Phase != domain.PhaseDone {
		t.Fatalf("remote drive round 1 failed: %s %s", res1.Run.State, e.item(r1).Phase)
	}
	// Verify report-schema.json carries typed goal_round drive fields.
	schema := read(t, filepath.Join(e.runs, res1.Run.ID, executors.ReportSchemaFile))
	for _, field := range []string{`"until_met"`, `"verification"`, `"wait_until"`, `"actions_taken"`} {
		if !strings.Contains(schema, field) {
			t.Fatalf("goal remote schema missing %s:\n%s", field, schema)
		}
	}
	// Verify Fold applied wait_until and milestone (from top-level progress) onto the goal.
	var sp goal.Spec
	_ = json.Unmarshal(e.item(g).Spec, &sp)
	if sp.State == nil || sp.State.NextAt == nil || sp.State.NextAt.Format(time.RFC3339) != wakeAt {
		t.Fatalf("remote wait_until not folded into goal.state.next_at: %+v", sp.State)
	}

	// Round 2 on remote reports until_met=true + verification -> goal moves to needs_input(condition) for acceptance.
	far2 := e.remote("hrem2", `{"outcome":"done","summary":"All checks passed","spec":{"status":"All CI jobs green","progressed":true,"actions_taken":["verified CI"],"verification":"CI run #99 passed (go test + vitest)","until_met":true}}`)
	e.must(owner, "instance.update", map[string]any{"id": ins, "params": map[string]any{"goal": g, "executor": far2}})
	r2 := e.newDriveRound(g, ins, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r2, ins)); err != nil {
		t.Fatal(err)
	}
	res2 := e.waitResult()
	if res2.Run.State != domain.RunSucceeded {
		t.Fatalf("remote drive round 2 failed: %s", res2.Run.State)
	}
	it := e.item(g)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskGoalWrapUp || it.Ask.Params["why"] != goal.WhyCondition {
		t.Fatalf("remote until_met did not hand back for acceptance: phase=%s ask=%+v", it.Phase, it.Ask)
	}
	_ = json.Unmarshal(it.Spec, &sp)
	if sp.State == nil || sp.State.Verification != "CI run #99 passed (go test + vitest)" {
		t.Fatalf("remote verification not folded: %+v", sp.State)
	}
	var inst instances.Instance
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { inst, err = instances.Get(tx, ins); return })
	if !inst.Enabled {
		t.Fatal("instance should remain enabled while waiting for owner acceptance")
	}

	// N3: remoteSchemaFor selects goalRoundRemoteSchema strictly by KindGoalRound (not by pack name).
	if string(remoteSchemaFor(domain.KindGoalRound)) != string(goalRoundRemoteSchema) {
		t.Fatal("remoteSchemaFor(KindGoalRound) did not return goalRoundRemoteSchema")
	}
	if string(remoteSchemaFor(domain.KindBrief)) != string(remoteSchema) {
		t.Fatal("remoteSchemaFor(KindBrief) did not return generic remoteSchema")
	}
}

// M3 (Q1=A): remote cross-host progress folded into spec.milestone does NOT satisfy drive's objective progress check
// when actions_taken is empty or status is unchanged.
func TestRemoteDriveProgressDoesNotBypassObjectiveCheck(t *testing.T) {
	e := setup(t)
	if err := goal.Register(e.x, func(_ command.Commit, err error) { t.Errorf("goal: %v", err) }); err != nil {
		t.Fatal(err)
	}
	far := e.remote("hremidle", `{"outcome":"done","summary":"Checked again","progress":"Still monitoring","spec":{"status":"monitoring","progressed":true}}`)
	e.setDailyExecutor(far)

	g, ins, r1 := e.driveGoalWithRound(map[string]any{"idle_limit": 2}, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r1, ins)); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if res.Run.State != domain.RunSucceeded || e.item(r1).Phase != domain.PhaseDone {
		t.Fatalf("remote round failed: state=%s phase=%s", res.Run.State, e.item(r1).Phase)
	}
	var sp goal.Spec
	_ = json.Unmarshal(e.item(g).Spec, &sp)
	if sp.IdleRounds != 1 {
		t.Fatalf("remote progress-only report bypassed objective check: idle_rounds=%d, want 1", sp.IdleRounds)
	}
}

// M4 (Q2=B): manually stopping an in-flight drive round (run.stop + RunStopped) stops the whole drive:
// it pauses the bound schedule, drops the stopped round, and NEVER retries as a transient failure (neither in drive
// nor in watch mode).
func TestStopRunDoesNotRetryGoalRoundAndStopsDrive(t *testing.T) {
	e := setup(t)
	if err := background.Register(e.x); err != nil {
		t.Fatal(err)
	}
	if err := goal.Register(e.x, func(_ command.Commit, err error) { t.Errorf("goal: %v", err) }); err != nil {
		t.Fatal(err)
	}

	// Register a local harness that sleeps until stopped (no sleep in test; e.disp.Stop terminates it immediately).
	scriptPath := filepath.Join(e.dir, "hold.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.must(owner, "executor.register", map[string]any{
		"harness": "hhold",
		"headless": map[string]any{
			"command": []string{"sh", scriptPath, "{prompt}", "{run_dir}"},
			"session": map[string]any{"extract": "$.session_id"},
			"access":  map[string][]string{"read": {}, "edit": {}},
		},
	})
	e.setCard("hhold", "edit")
	e.setDailyExecutor("hhold")

	// 1. Drive mode: run.stop + disp.Stop pauses instance, drops round, emits no instance.fired retry.
	g, ins, r1 := e.driveGoalWithRound(map[string]any{}, "")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(r1, ins)); err != nil {
		t.Fatal(err)
	}
	var runID string
	_ = e.st.View(bg, func(tx *store.Tx) error {
		rs, err := proc.Active(tx, r1)
		if len(rs) > 0 {
			runID = rs[0].Run.ID
		}
		return err
	})
	if runID == "" {
		t.Fatal("drive round run not active")
	}

	e.must(owner, "run.stop", map[string]any{"run": runID})
	if _, err := e.disp.Stop(bg, runID, "stopped by owner"); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if res.Run.State != domain.RunStopped {
		t.Fatalf("stopped run state = %s, want stopped", res.Run.State)
	}
	if ph := e.item(r1).Phase; ph != domain.PhaseDropped {
		t.Fatalf("stopped drive round phase = %s, want dropped", ph)
	}
	var inst instances.Instance
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { inst, err = instances.Get(tx, ins); return })
	if inst.Enabled {
		t.Fatal("drive schedule still enabled after stopping drive run")
	}
	// Verify no retry instance.fired event was emitted for ins.
	var fired int
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, ins)
		for _, x := range es {
			if x.Event.Type == instances.EvFired {
				fired++
			}
		}
		return err
	})
	if fired != 0 {
		t.Fatalf("stopping drive round triggered %d retry instance.fired event(s), want 0", fired)
	}
	// Verify goal.Retryable also refuses a stopped round directly.
	_ = e.st.View(bg, func(tx *store.Tx) error {
		rd, ok, err := goal.RoundOf(tx, e.item(r1))
		if err != nil || !ok {
			t.Fatalf("RoundOf: ok=%v err=%v", ok, err)
		}
		retry, err := goal.Retryable(tx, rd, nil)
		if err != nil || retry {
			t.Fatalf("Retryable(stopped round) = %v, err=%v; want false", retry, err)
		}
		return nil
	})
	_ = g

	// 2. Watch mode: manual RunStopped must NOT auto-retry either, and keeps watch schedule enabled.
	wr, wins := e.goalRound()
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(wr, wins)); err != nil {
		t.Fatal(err)
	}
	var wRunID string
	_ = e.st.View(bg, func(tx *store.Tx) error {
		rs, err := proc.Active(tx, wr)
		if len(rs) > 0 {
			wRunID = rs[0].Run.ID
		}
		return err
	})
	if wRunID == "" {
		t.Fatal("watch round run not active")
	}
	e.must(owner, "run.stop", map[string]any{"run": wRunID})
	if _, err := e.disp.Stop(bg, wRunID, "stopped by owner"); err != nil {
		t.Fatal(err)
	}
	wres := e.waitResult()
	if wres.Run.State != domain.RunStopped {
		t.Fatalf("stopped watch run state = %s, want stopped", wres.Run.State)
	}
	var wfired int
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, wins)
		for _, x := range es {
			if x.Event.Type == instances.EvFired {
				wfired++
			}
		}
		return err
	})
	if wfired != 0 {
		t.Fatalf("stopping watch round triggered %d retry instance.fired event(s), want 0", wfired)
	}
	var winst instances.Instance
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { winst, err = instances.Get(tx, wins); return })
	if !winst.Enabled {
		t.Fatal("stopping a watch round unexpectedly disabled the watch schedule")
	}
}
