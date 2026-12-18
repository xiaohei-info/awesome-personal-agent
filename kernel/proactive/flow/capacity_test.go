package flow

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func TestOutcomeOfCapacityAndRetryAfter(t *testing.T) {
	resetAt := "2026-12-18T11:30:00Z"
	capWithReset := domain.Event{
		Type:    domain.EvRunFinished,
		Payload: json.RawMessage(`{"state":"failed","fault":{"code":"capacity","params":{"retry_after":"` + resetAt + `"}}}`),
	}
	if got := outcomeOf(capWithReset); got != OutcomeCapacity {
		t.Fatalf("outcomeOf(capacity) = %q, want %q", got, OutcomeCapacity)
	}
	if got := retryAfterOf(capWithReset); got != resetAt {
		t.Fatalf("retryAfterOf = %q, want %q", got, resetAt)
	}

	capNoReset := domain.Event{
		Type:    domain.EvRunFinished,
		Payload: json.RawMessage(`{"state":"failed","fault":{"code":"capacity"}}`),
	}
	if got := outcomeOf(capNoReset); got != OutcomeCapacity {
		t.Fatalf("outcomeOf(capacity no reset) = %q, want %q", got, OutcomeCapacity)
	}
	if got := retryAfterOf(capNoReset); got != "" {
		t.Fatalf("retryAfterOf = %q, want empty", got)
	}

	nonCap := domain.Event{
		Type:    domain.EvRunFinished,
		Payload: json.RawMessage(`{"state":"failed","fault":{"code":"exit_nonzero","params":{"exit":"1"}}}`),
	}
	if got := outcomeOf(nonCap); got != OutcomeTransient {
		t.Fatalf("outcomeOf(exit_nonzero) = %q, want %q", got, OutcomeTransient)
	}
	if got := retryAfterOf(nonCap); got != "" {
		t.Fatalf("retryAfterOf(exit_nonzero) = %q, want empty", got)
	}
}

func TestTriedEntryJSONCompat(t *testing.T) {
	// Legacy string array unmarshals cleanly and marshals back as strings when retry_after is nil.
	var turn Turn
	if err := json.Unmarshal([]byte(`{"id":"t1","no":1,"gen":1,"step":"implement","executor":"impl2","tried":["impl"]}`), &turn); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(triedIDs(turn.Tried), []string{"impl"}) || turn.Tried[0].RetryAfter != nil {
		t.Fatalf("legacy unmarshal: %+v", turn.Tried)
	}
	b, err := json.Marshal(turn.Tried)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `["impl"]` {
		t.Fatalf("marshal without retry_after = %s, want [\"impl\"]", b)
	}

	// Object entry with retry_after round-trips with tried[].retry_after intact.
	ra := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	entries := []TriedEntry{{Executor: "a", RetryAfter: &ra}, {Executor: "b"}}
	b, err = json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	var got []TriedEntry
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Executor != "a" || got[0].RetryAfter == nil || !got[0].RetryAfter.Equal(ra) ||
		got[1].Executor != "b" || got[1].RetryAfter != nil {
		t.Fatalf("round-trip mismatch: %+v (json %s)", got, b)
	}
}

// G5: capacity failover switches to untried executors in the pool without consuming transient retries or extra turns,
// records tried[].retry_after, and once exhausted waits until earliest retry_after + 60s.
func TestCapacityPoolFailoverAndEarliestRetryAfterWait(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ra1 := now.Add(20 * time.Minute)
	ra2 := now.Add(10 * time.Minute) // earlier than ra1

	sp := Spec{
		V: 1, Driver: DriverPlaybook, Playbook: "p",
		Graph:  testSimplePlaybook(),
		Budget: Budget{MaxTurns: 5, MaxAgain: 3, MaxIdle: 3},
		State: State{
			Step:  "implement",
			Gen:   1,
			Turns: 1,
			Turn:  &Turn{ID: "t1", No: 1, Gen: 1, Step: "implement", Role: "implementer", Runner: "task", Executor: "e1"},
		},
	}
	facts := Facts{
		Roles: map[RoleRun]string{{"implementer", "task"}: "e1"},
		Pools: map[RoleRun][]string{{"implementer", "task"}: {"e1", "e2"}},
	}

	// 1. e1 hits capacity with ra1 (+20m): switches to e2, Retries stays 0, Turns stays 1, tried[0].retry_after == ra1.
	o1 := Decide(Input{
		Flow: "f1", Now: now, Spec: sp, Phase: domain.PhaseOpen, Facts: facts,
		Signals: []Signal{{Kind: SigRunEnded, Ref: "t1", Detail: map[string]string{
			"outcome": OutcomeCapacity, "retry_after": ra1.Format(time.RFC3339),
		}}},
	})
	if o1.Phase != domain.PhaseOpen || o1.Spec.State.Turn == nil {
		t.Fatalf("after e1 capacity: phase=%s turn=%+v", o1.Phase, o1.Spec.State.Turn)
	}
	t2 := o1.Spec.State.Turn
	if t2.Executor != "e2" || t2.Retries != 0 || t2.No != 1 || o1.Spec.State.Turns != 1 {
		t.Fatalf("failover turn = %+v, turns=%d", t2, o1.Spec.State.Turns)
	}
	if len(t2.Tried) != 1 || t2.Tried[0].Executor != "e1" || t2.Tried[0].RetryAfter == nil || !t2.Tried[0].RetryAfter.Equal(ra1) {
		t.Fatalf("tried = %+v, want e1 with %v", t2.Tried, ra1)
	}
	if o1.Spec.State.CapacitySince == nil || !o1.Spec.State.CapacitySince.Equal(now) {
		t.Fatalf("capacity_since = %v, want %v", o1.Spec.State.CapacitySince, now)
	}

	// 2. e2 also hits capacity with ra2 (+10m): pool exhausted -> WaitTime until min(ra1, ra2) + 60s == ra2 + 60s.
	t2.ID = "t2"
	o2 := Decide(Input{
		Flow: "f1", Now: now.Add(10 * time.Second), Spec: o1.Spec, Phase: o1.Phase, Facts: facts,
		Signals: []Signal{{Kind: SigRunEnded, Ref: "t2", Detail: map[string]string{
			"outcome": OutcomeCapacity, "retry_after": ra2.Format(time.RFC3339),
		}}},
	})
	if o2.Phase != domain.PhaseWaiting || o2.Spec.State.Turn != nil || o2.Spec.State.Wait == nil {
		t.Fatalf("after pool exhausted: phase=%s turn=%+v wait=%+v", o2.Phase, o2.Spec.State.Turn, o2.Spec.State.Wait)
	}
	wantUntil := ra2.Add(CapacityWaitMargin)
	if o2.Spec.State.Wait.Kind != WaitTime || o2.Spec.State.Wait.Until == nil || !o2.Spec.State.Wait.Until.Equal(wantUntil) {
		t.Fatalf("wait = %+v, want WaitTime until %v", o2.Spec.State.Wait, wantUntil)
	}
	if o2.Spec.State.CapacityWaits != 0 {
		t.Fatalf("retry_after wait must not increment backoff counter, got %d", o2.Spec.State.CapacityWaits)
	}

	// 3. Timer fires at wantUntil: wakes via on.wait back to the same step ("implement") without burning an extra turn.
	o3 := Decide(Input{
		Flow: "f1", Now: wantUntil, Spec: o2.Spec, Phase: o2.Phase, Facts: facts,
		Signals: []Signal{{Kind: SigTimer, Detail: map[string]string{"until": wantUntil.UTC().Format(time.RFC3339Nano)}}},
	})
	if o3.Phase != domain.PhaseOpen || o3.Spec.State.Step != "implement" || o3.Spec.State.Turn == nil {
		t.Fatalf("after timer wake: phase=%s step=%s turn=%+v", o3.Phase, o3.Spec.State.Step, o3.Spec.State.Turn)
	}
	if o3.Spec.State.Turn.Executor != "e1" || o3.Spec.State.Turns != 1 || o3.Spec.State.Turn.No != 1 {
		t.Fatalf("resumed turn = %+v turns=%d", o3.Spec.State.Turn, o3.Spec.State.Turns)
	}
	// Reporting clears capacity_since.
	o3.Spec.State.Turn.ID = "t3"
	factsReported := facts
	factsReported.Turn = &TurnFact{ID: "t3", Phase: domain.PhaseOpen, Result: &Result{Conclusion: ResAdvance, Summary: "ok", Progress: Progress{Progressed: true}}}
	o4 := Decide(Input{
		Flow: "f1", Now: wantUntil.Add(time.Minute), Spec: o3.Spec, Phase: o3.Phase, Facts: factsReported,
		Signals: []Signal{{Kind: SigReported, Ref: "t3"}},
	})
	if o4.Spec.State.CapacitySince != nil || o4.Spec.State.CapacityWaits != 0 {
		t.Fatalf("reported turn must clear capacity state: since=%v waits=%d", o4.Spec.State.CapacitySince, o4.Spec.State.CapacityWaits)
	}
}

// G5: when no executor reports retry_after (or retry_after is stale), backoff doubles 300s -> 600s -> 1200s -> 1800s -> 1800s;
// after 12 hours from state.capacity_since, hands back flow_run_failed{fault: capacity}, and owner retry clears capacity_since.
func TestCapacityBackoffAnd12HourBreaker(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	sp := Spec{
		V: 1, Driver: DriverCoordinator, Coordinator: "c1",
		Budget: Budget{MaxTurns: 1, MaxAgain: 3, MaxIdle: 3}, // MaxTurns=1 verifies capacity waits do not burn turn budget
		State: State{
			Step:  StepTurn,
			Gen:   1,
			Turns: 1,
			Turn:  &Turn{ID: "t1", No: 1, Gen: 1, Step: StepTurn, Executor: "c1"},
		},
	}

	now := t0
	phase := domain.PhaseOpen
	wantBackoffs := []time.Duration{
		300 * time.Second,
		600 * time.Second,
		1200 * time.Second,
		1800 * time.Second,
		1800 * time.Second,
	}
	for i, want := range wantBackoffs {
		turnID := sp.State.Turn.ID
		detail := map[string]string{"outcome": OutcomeCapacity}
		if i == 0 {
			// Stale retry_after in the past must fall back to backoff instead of setting a past timer.
			detail["retry_after"] = now.Add(-5 * time.Minute).Format(time.RFC3339)
		}
		o := Decide(Input{
			Flow: "f1", Now: now, Spec: sp, Phase: phase,
			Signals: []Signal{{Kind: SigRunEnded, Ref: turnID, Detail: detail}},
		})
		if o.Phase != domain.PhaseWaiting || o.Spec.State.Wait == nil || o.Spec.State.Wait.Kind != WaitTime || o.Spec.State.Wait.Until == nil {
			t.Fatalf("cycle %d: phase=%s wait=%+v", i, o.Phase, o.Spec.State.Wait)
		}
		if got := o.Spec.State.Wait.Until.Sub(now); got != want {
			t.Fatalf("cycle %d: backoff=%v, want %v", i, got, want)
		}
		// Advance to timer fire and wake.
		now = *o.Spec.State.Wait.Until
		ow := Decide(Input{
			Flow: "f1", Now: now, Spec: o.Spec, Phase: o.Phase,
			Signals: []Signal{{Kind: SigTimer, Detail: map[string]string{"until": now.UTC().Format(time.RFC3339Nano)}}},
		})
		if ow.Phase != domain.PhaseOpen || ow.Spec.State.Turn == nil || ow.Spec.State.Turns != 1 {
			t.Fatalf("cycle %d wake: phase=%s turn=%+v turns=%d", i, ow.Phase, ow.Spec.State.Turn, ow.Spec.State.Turns)
		}
		sp, phase = ow.Spec, ow.Phase
		sp.State.Turn.ID = "t_retry"
	}

	// Near the 12-hour limit (11h50m): a 30m backoff is clamped to exactly t0 + 12h.
	near := t0.Add(11*time.Hour + 50*time.Minute)
	oClamp := Decide(Input{
		Flow: "f1", Now: near, Spec: sp, Phase: phase,
		Signals: []Signal{{Kind: SigRunEnded, Ref: sp.State.Turn.ID, Detail: map[string]string{"outcome": OutcomeCapacity}}},
	})
	if oClamp.Phase != domain.PhaseWaiting || !oClamp.Spec.State.Wait.Until.Equal(t0.Add(CapacityMaxWait)) {
		t.Fatalf("near 12h clamp: phase=%s wait=%+v, want until %v", oClamp.Phase, oClamp.Spec.State.Wait, t0.Add(CapacityMaxWait))
	}

	// Wake at t0 + 12h and hit capacity again -> 12-hour breaker trips, hands back flow_run_failed{fault: capacity}.
	at12h := t0.Add(CapacityMaxWait)
	oWake := Decide(Input{
		Flow: "f1", Now: at12h, Spec: oClamp.Spec, Phase: oClamp.Phase,
		Signals: []Signal{{Kind: SigTimer, Detail: map[string]string{"until": at12h.UTC().Format(time.RFC3339Nano)}}},
	})
	oWake.Spec.State.Turn.ID = "t_final"
	oTrip := Decide(Input{
		Flow: "f1", Now: at12h, Spec: oWake.Spec, Phase: oWake.Phase,
		Signals: []Signal{{Kind: SigRunEnded, Ref: "t_final", Detail: map[string]string{"outcome": OutcomeCapacity}}},
	})
	if oTrip.Phase != domain.PhaseNeedsInput || askCode(oTrip) != domain.AskFlowRunFailed {
		t.Fatalf("12h breaker: phase=%s asked=%+v", oTrip.Phase, oTrip.Spec.State.Asked)
	}
	if got := oTrip.Spec.State.Asked.Params["fault"]; got != OutcomeCapacity {
		t.Fatalf("hand-back fault = %q, want %q", got, OutcomeCapacity)
	}

	// Owner answers "retry" (with turn budget available): clears capacity_since & capacity_waits and starts a new turn.
	oTrip.Spec.Budget.MaxTurns = 5
	oAns := Decide(Input{
		Flow: "f1", Now: at12h.Add(time.Minute), Spec: oTrip.Spec, Phase: oTrip.Phase,
		Signals: []Signal{{Kind: SigAnswered, Detail: map[string]string{"choice": "retry"}}},
	})
	if oAns.Spec.State.CapacitySince != nil || oAns.Spec.State.CapacityWaits != 0 || oAns.Phase != domain.PhaseOpen || oAns.Spec.State.Turn == nil {
		t.Fatalf("owner retry should clear capacity state and start turn: phase=%s since=%v waits=%d turn=%+v",
			oAns.Phase, oAns.Spec.State.CapacitySince, oAns.Spec.State.CapacityWaits, oAns.Spec.State.Turn)
	}
}

// End-to-end Sync integration: EvRunFinished with FaultCapacity switches across the pool, then waits via timer and
// resumes the step on the same playbook flow.
func TestSyncCapacityFailoverAndTimerWake(t *testing.T) {
	e := setup(t)
	proj := e.poolProject("impl", "impl2")
	x := e.projectItem(proj, "cap-sync")
	e.startPlaybook(x, "change-delivery")

	t1 := e.current(x)
	if t1.Executor != "impl" {
		t.Fatalf("first turn = %+v, want impl", t1)
	}

	emitCap := func(turnID string, resetAt *time.Time) {
		f := &domain.Fault{Code: domain.FaultCapacity}
		if resetAt != nil {
			f.Params = map[string]string{"retry_after": resetAt.UTC().Format(time.RFC3339)}
		}
		payload, _ := json.Marshal(map[string]any{"run_id": "run_" + turnID, "category": "background", "state": "failed", "fault": f})
		e.update(func(tx *store.Tx) error {
			_, err := eventlog.Append(tx, domain.Event{
				Type: domain.EvRunFinished, Object: turnID,
				Actor:  domain.Actor{Type: domain.ActorAgent, Principal: "agent:background", Via: domain.ViaClock},
				Reason: "background failed", Payload: payload, At: e.now,
			})
			return err
		})
		e.sync()
	}

	ra1 := e.now.Add(8 * time.Minute)
	ra2 := e.now.Add(4 * time.Minute)
	emitCap(t1.ID, &ra1)

	t2 := e.current(x)
	if t2.Executor != "impl2" || t2.Retries != 0 || len(t2.Tried) != 1 || t2.Tried[0].RetryAfter == nil || !t2.Tried[0].RetryAfter.Equal(ra1) {
		t.Fatalf("after first capacity: turn=%+v", t2)
	}

	emitCap(t2.ID, &ra2)
	sp := e.spec(x)
	wantUntil := ra2.Add(CapacityWaitMargin)
	if e.item(x).Phase != domain.PhaseWaiting || sp.State.Wait == nil || sp.State.Wait.Kind != WaitTime || !sp.State.Wait.Until.Equal(wantUntil) {
		t.Fatalf("after pool exhausted: phase=%s wait=%+v", e.item(x).Phase, sp.State.Wait)
	}
	e.guaranteed(x)

	// Fire the timer at wantUntil: resumes the step and starts a fresh turn on impl.
	e.now = wantUntil
	if _, err := e.clk.Tick(bg); err != nil {
		t.Fatal(err)
	}
	e.sync()
	t3 := e.current(x)
	if t3.Step != "implement" || t3.Executor != "impl" {
		t.Fatalf("after timer fire: turn=%+v", t3)
	}
}

func testSimplePlaybook() *packs.Playbook {
	return &packs.Playbook{
		ID: "p",
		Roles: map[string]packs.Role{
			"implementer": {DefaultRunner: "task"},
		},
		Steps: []packs.Step{
			{ID: "implement", Role: "implementer", Brief: "implement"},
		},
	}
}
