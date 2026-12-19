package flow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func base() Spec {
	return Spec{V: 1, Driver: DriverCoordinator, Coordinator: "main", Until: "done when replied",
		Budget: Budget{MaxTurns: 20, MaxAgain: 3, MaxIdle: 2, MaxParallel: 3}, State: State{Step: StepTurn, Gen: 1, Seq: 4}}
}

// inFlight is a coordinator flow with turn t1 (turn 1) in flight.
func inFlight() Spec {
	s := base()
	s.State.Turns = 1
	s.State.Turn = &Turn{ID: "t1", No: 1, Gen: 1, Step: StepTurn, Executor: "main"}
	return s
}

func reported(r Result) (Facts, []Signal) {
	return Facts{Turn: &TurnFact{ID: "t1", Phase: domain.PhaseDone, Result: &r}}, []Signal{{Kind: SigReported, Ref: "t1", Ev: 10}}
}

func kinds(as []Action) []ActionKind {
	out := make([]ActionKind, len(as))
	for i, a := range as {
		out[i] = a.Kind
	}
	return out
}

func askCode(o Output) domain.AskCode {
	if o.Spec.State.Asked == nil {
		return ""
	}
	return o.Spec.State.Asked.Code
}

func until(t time.Time) map[string]string {
	return map[string]string{"until": t.UTC().Format(time.RFC3339Nano)}
}

// Every rule of the state machine (W29 design §4.4, A1–A15, B, C) has one case. Each case names the rule it checks.
func TestDecide(t *testing.T) {
	adv := Result{Conclusion: ResAdvance, Summary: "s", Progress: Progress{Progressed: true}}
	waitAll := Result{Conclusion: ResWait, Summary: "s", Progress: Progress{Progressed: true}, Wait: &ResultWait{Children: "all"}}
	children := []Child{{ID: "c1"}, {ID: "c2"}}
	type check func(t *testing.T, o Output)
	cases := []struct {
		name  string
		spec  Spec
		phase domain.Phase
		facts Facts
		sigs  []Signal
		auto  map[domain.AskClass]bool
		want  []ActionKind
		phOut domain.Phase
		check check
	}{
		{name: "start: C1 starts the first turn", spec: base(), phase: domain.PhaseOpen, sigs: []Signal{{Kind: SigStart}},
			want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Turns != 1 || o.Spec.State.Turn.No != 1 || o.Spec.State.Turn.Executor != "main" {
					t.Errorf("turn = %+v, turns %d", o.Spec.State.Turn, o.Spec.State.Turns)
				}
			}},
		{name: "A1: paused, a child outcome is only recorded", phase: domain.PhaseWaiting,
			spec: func() Spec { s := base(); s.State.Wait = &WaitState{Kind: WaitHold, Since: now}; return s }(),
			sigs: []Signal{{Kind: SigChild, Ref: "c1"}}, want: nil, phOut: domain.PhaseWaiting},
		{name: "A1: a turn reporting while paused is recorded, nothing starts", phase: domain.PhaseWaiting,
			spec:  func() Spec { s := inFlight(); s.State.Wait = &WaitState{Kind: WaitHold, Since: now}; return s }(),
			facts: func() Facts { f, _ := reported(adv); return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: nil, phOut: domain.PhaseWaiting,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Turn != nil || o.Spec.State.Last == nil {
					t.Error("the paused turn's result was not recorded")
				}
			}},
		{name: "A2: stop closes the turn in flight and drops the flow", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigControl, Detail: map[string]string{"op": "stop"}}}, want: []ActionKind{ActCloseTurn, ActDrop}, phOut: domain.PhaseDropped},
		{name: "A3: a report of an older generation is archived, a new turn starts", phase: domain.PhaseOpen,
			spec:  func() Spec { s := inFlight(); s.State.Gen = 2; return s }(),
			facts: func() Facts { f, _ := reported(adv); return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Last != nil {
					t.Error("an older generation's conclusion was acted on")
				}
			}},
		{name: "A3: a report of a turn no longer current is ignored", spec: base(), phase: domain.PhaseOpen,
			facts: Facts{}, sigs: []Signal{{Kind: SigReported, Ref: "old"}}, want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen},
		{name: "A4: a new subject version advances the generation and stops the turn", phase: domain.PhaseOpen,
			spec: func() Spec { s := inFlight(); s.State.Subject = "sha1"; return s }(),
			sigs: []Signal{{Kind: SigFact, Ev: 5, Detail: map[string]string{"type": "pr.updated", "key": "o/r#1", "subject_version": "sha2"}}},
			want: []ActionKind{ActNewGen, ActCloseTurn, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Gen != 2 || o.Spec.State.Subject != "sha2" || o.Spec.State.Turn.Gen != 2 {
					t.Errorf("gen %d subject %s turn %+v", o.Spec.State.Gen, o.Spec.State.Subject, o.Spec.State.Turn)
				}
			}},
		{name: "A5: an owner merge without a permit pauses the flow and hands it back", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "key": "o/r#1", "owner_merge": "1"}}},
			want: []ActionKind{ActCloseTurn, ActViolation, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowViolation {
					t.Errorf("ask %s", askCode(o))
				}
			}},
		{name: "A5: a violation preempts the flow's open question", phase: domain.PhaseNeedsInput,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromPermit, Code: domain.AskFlowDecision, Class: domain.ClassMergeExternal, Permit: "pmt_1"}
				return s
			}(),
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "key": "o/r#1", "owner_merge": "1"}}},
			want: []ActionKind{ActViolation, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowViolation || o.Spec.State.Asked.Params["subject"] != "o/r#1" || len(o.Spec.State.Pending) != 0 {
					t.Errorf("asked %+v pending %+v", o.Spec.State.Asked, o.Spec.State.Pending)
				}
			}},
		{name: "A5: an answer read with a violation was given to the replaced question and is not applied", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromPermit, Code: domain.AskFlowDecision, Class: domain.ClassMergeExternal, Permit: "pmt_1"}
				return s
			}(),
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "key": "o/r#1", "owner_merge": "1"}},
				{Kind: SigAnswered, Detail: map[string]string{"choice": "yes"}}},
			want: []ActionKind{ActViolation, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowViolation || o.Spec.State.Gen != 1 {
					t.Errorf("asked %+v gen %d", o.Spec.State.Asked, o.Spec.State.Gen)
				}
			}},
		{name: "A5: an open violation question stands; a further violation is only recorded", phase: domain.PhaseNeedsInput,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromHandBack, Code: domain.AskFlowViolation, Params: map[string]string{"subject": "o/r#1", "event": "7"}}
				return s
			}(),
			sigs: []Signal{{Kind: SigFact, Ev: 8, Detail: map[string]string{"type": "pr.merged", "key": "o/r#2", "owner_merge": "1"}}},
			want: []ActionKind{ActViolation}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Asked.Params["event"] != "7" {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "A1/A5: paused, an owner merge without a permit is still a violation; the hold stays", phase: domain.PhaseWaiting,
			spec: func() Spec { s := inFlight(); s.State.Wait = &WaitState{Kind: WaitHold, Since: now}; return s }(),
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "key": "o/r#1", "owner_merge": "1"}}},
			want: []ActionKind{ActCloseTurn, ActViolation, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowViolation || o.Spec.State.Wait == nil || o.Spec.State.Wait.Kind != WaitHold {
					t.Errorf("asked %+v wait %+v", o.Spec.State.Asked, o.Spec.State.Wait)
				}
			}},
		{name: "A1/A5: paused, an owner merge with a permit uses it", phase: domain.PhaseWaiting,
			spec: func() Spec { s := base(); s.State.Wait = &WaitState{Kind: WaitHold, Since: now}; return s }(),
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "owner_merge": "1", "permit": "pmt_1"}}},
			want: []ActionKind{ActPermitUse}, phOut: domain.PhaseWaiting},
		{name: "A1/A11: paused, an answer to the flow's question applies and the hold stays", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitHold, Since: now}
				s.State.Asked = &Pending{Origin: FromHandBack, Code: domain.AskFlowViolation}
				return s
			}(),
			sigs: []Signal{{Kind: SigAnswered, Detail: map[string]string{"choice": "accept"}}},
			want: []ActionKind{ActNewGen}, phOut: domain.PhaseWaiting,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Asked != nil || o.Spec.State.Wait == nil || o.Spec.State.Wait.Kind != WaitHold || o.Spec.State.Gen != 2 {
					t.Errorf("asked %+v wait %+v gen %d", o.Spec.State.Asked, o.Spec.State.Wait, o.Spec.State.Gen)
				}
			}},
		{name: "A5: an owner merge with a permit uses it", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigFact, Ev: 7, Detail: map[string]string{"type": "pr.merged", "owner_merge": "1", "permit": "pmt_1"}}},
			want: []ActionKind{ActPermitUse}, phOut: domain.PhaseOpen},
		{name: "A6/B advance: the next turn starts", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts { f, _ := reported(adv); return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Turns != 2 || o.Spec.State.Last.Conclusion != ResAdvance {
					t.Errorf("turns %d last %+v", o.Spec.State.Turns, o.Spec.State.Last)
				}
			}},
		{name: "A7: a transient failure starts the same turn again", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigRunEnded, Ref: "t1", Detail: map[string]string{"outcome": OutcomeTransient}}},
			want: []ActionKind{ActCloseTurn, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if tt := o.Spec.State.Turn; tt.No != 1 || tt.Retries != 1 || o.Spec.State.Turns != 1 {
					t.Errorf("retry turn %+v, turns %d", tt, o.Spec.State.Turns)
				}
			}},
		{name: "A7: transient retries used up hand back flow_run_failed", phase: domain.PhaseOpen,
			spec: func() Spec { s := inFlight(); s.State.Turn.Retries = MaxTransientRetries; return s }(),
			sigs: []Signal{{Kind: SigRunEnded, Ref: "t1", Detail: map[string]string{"outcome": OutcomeTransient}}},
			want: []ActionKind{ActCloseTurn, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowRunFailed {
					t.Errorf("ask %s", askCode(o))
				}
			}},
		{name: "A7: a wake turn that ended without a result gets one supplementary turn", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigTurnEnded, Ref: "t1"}}, want: []ActionKind{ActCloseTurn, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if !o.Spec.State.Turn.Supplement || o.Spec.State.Turns != 1 {
					t.Errorf("supplement %+v turns %d", o.Spec.State.Turn, o.Spec.State.Turns)
				}
			}},
		{name: "A7: the supplementary turn without a result hands back flow_no_report", phase: domain.PhaseOpen,
			spec: func() Spec { s := inFlight(); s.State.Turn.Supplement = true; return s }(),
			sigs: []Signal{{Kind: SigRunEnded, Ref: "t1", Detail: map[string]string{"outcome": OutcomeExited}}},
			want: []ActionKind{ActCloseTurn, ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowNoReport {
					t.Errorf("ask %s", askCode(o))
				}
			}},
		{name: "A7: a run that ended after its result is left to the report", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts { f, _ := reported(adv); return f }(),
			sigs:  []Signal{{Kind: SigRunEnded, Ref: "t1", Detail: map[string]string{"outcome": OutcomeExited}}}, want: nil, phOut: domain.PhaseOpen},
		{name: "A8: the last child of an all-wait ends, one turn starts", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Turns = 1
				s.State.Wait = &WaitState{Kind: WaitChildren, Mode: "all", Children: []string{"c1", "c2"}, Since: now, Until: at(now.Add(ChildrenWait))}
				return s
			}(),
			facts: Facts{Children: []Child{{ID: "c1", Ended: true, Key: "c1:1"}, {ID: "c2", Ended: true, Key: "c2:1"}}, TimerAt: at(now.Add(ChildrenWait))},
			sigs:  []Signal{{Kind: SigChild, Ref: "c1"}, {Kind: SigChild, Ref: "c2"}}, want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen},
		{name: "A8: one of two children ended, still waiting", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitChildren, Mode: "all", Children: []string{"c1", "c2"}, Since: now, Until: at(now.Add(ChildrenWait))}
				return s
			}(),
			facts: Facts{Children: []Child{{ID: "c1", Ended: true}, {ID: "c2"}}, TimerAt: at(now.Add(ChildrenWait))},
			sigs:  []Signal{{Kind: SigChild, Ref: "c1"}}, want: nil, phOut: domain.PhaseWaiting},
		{name: "A9: an any-wait opens a 30-second coalescing window", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitChildren, Mode: "any", Children: []string{"c1", "c2"}, Since: now, Until: at(now.Add(ChildrenWait))}
				return s
			}(),
			facts: Facts{Children: []Child{{ID: "c1", Ended: true}, {ID: "c2"}}},
			sigs:  []Signal{{Kind: SigChild, Ref: "c1"}}, want: []ActionKind{ActWait}, phOut: domain.PhaseWaiting,
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; w.Kind != WaitCoalesce || !w.Until.Equal(now.Add(CoalesceWait)) {
					t.Errorf("wait %+v", w)
				}
			}},
		{name: "A10: a wait deadline hands back flow_wait_timeout", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitFact, Fact: &FactKey{Type: "pr.updated"}, Since: now.Add(-FactWait), Until: at(now)}
				return s
			}(),
			sigs: []Signal{{Kind: SigTimer, Detail: until(now)}}, want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowWaitTimeout || o.Spec.State.Asked.Params["wait"] != WaitFact {
					t.Errorf("ask %+v", o.Spec.State.Asked)
				}
			}},
		{name: "A10: a stale timer of another wait is ignored", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitFact, Fact: &FactKey{Type: "pr.updated"}, Since: now, Until: at(now.Add(FactWait))}
				return s
			}(),
			facts: Facts{TimerAt: at(now.Add(FactWait))}, sigs: []Signal{{Kind: SigTimer, Detail: until(now)}}, want: nil, phOut: domain.PhaseWaiting},
		{name: "A11: an answered decision advances the generation and a turn carries it", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromDecision, Code: domain.AskFlowDecision, Class: domain.ClassTradeoff, Question: "q"}
				return s
			}(),
			sigs: []Signal{{Kind: SigAnswered, Detail: map[string]string{"choice": "B"}}}, want: []ActionKind{ActNewGen, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Gen != 2 || len(o.Spec.State.Decided) != 1 || o.Spec.State.Decided[0].Choice != "B" {
					t.Errorf("gen %d decided %+v", o.Spec.State.Gen, o.Spec.State.Decided)
				}
			}},
		{name: "A11: more turns on a budget hand-back", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := base()
				s.State.Turns = 20
				s.State.Asked = &Pending{Origin: FromHandBack, Code: domain.AskFlowBudgetExhausted, Params: map[string]string{"limit": "turns"}}
				return s
			}(),
			sigs: []Signal{{Kind: SigAnswered, Detail: map[string]string{"choice": "more_turns"}}}, want: []ActionKind{ActNewGen, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.GrantedTurns != MoreTurns || o.Spec.State.Turns != 21 {
					t.Errorf("granted %d turns %d", o.Spec.State.GrantedTurns, o.Spec.State.Turns)
				}
			}},
		{name: "A11: a granted permit is recorded and a turn starts", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromPermit, Code: domain.AskFlowDecision, Class: domain.ClassMergeOwn, Permit: "pmt_1"}
				return s
			}(),
			sigs: []Signal{{Kind: SigAnswered, Detail: map[string]string{"choice": "yes"}}}, want: []ActionKind{ActNewGen, ActPermitSet, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if !slices.Contains(o.Spec.State.Permits, "pmt_1") {
					t.Errorf("permits %v", o.Spec.State.Permits)
				}
			}},
		{name: "A12: a new criterion advances the generation, the turn in flight finishes", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigOwnerEdit, Detail: map[string]string{"field": "until"}}}, want: []ActionKind{ActNewGen}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Turn == nil || o.Spec.State.Gen != 2 {
					t.Error("the turn in flight was stopped")
				}
			}},
		{name: "A13/A14: unit and train signals do not apply to a coordinator flow", spec: inFlight(), phase: domain.PhaseOpen,
			sigs: []Signal{{Kind: SigSubflow, Ref: "u1"}, {Kind: SigTrain, Ref: "r1"}}, want: nil, phOut: domain.PhaseOpen},
		{name: "A15: the next period resets the period's counters and starts a turn", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.Cadence = "24h"
				s.State.Turns, s.State.Idle, s.State.Again = 7, 1, map[string]int{StepTurn: 2}
				s.State.Wait = &WaitState{Kind: WaitCadence, Since: now.Add(-24 * time.Hour), Until: at(now)}
				return s
			}(),
			sigs: []Signal{{Kind: SigTimer, Detail: until(now)}}, want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Turns != 1 || o.Spec.State.Again[StepTurn] != 0 || o.Spec.State.Idle != 1 {
					t.Errorf("turns %d again %v idle %d", o.Spec.State.Turns, o.Spec.State.Again, o.Spec.State.Idle)
				}
			}},
		{name: "B advance with a cadence waits for the next period", phase: domain.PhaseOpen,
			spec:  func() Spec { s := inFlight(); s.Cadence = "24h"; return s }(),
			facts: func() Facts { f, _ := reported(adv); return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActWait}, phOut: domain.PhaseWaiting,
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; w.Kind != WaitCadence || !w.Until.Equal(now.Add(24*time.Hour)) {
					t.Errorf("wait %+v", w)
				}
			}},
		{name: "B again counts rework and starts the next turn", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResAgain, Summary: "s", Progress: Progress{Progressed: true}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Again[StepTurn] != 1 {
					t.Errorf("again %v", o.Spec.State.Again)
				}
			}},
		{name: "B done goes to review", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResDone, Summary: "s", Verification: "link", Progress: Progress{Progressed: true}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActFinish}, phOut: domain.PhaseReview},
		{name: "B done of a rule-started flow is done", phase: domain.PhaseOpen,
			spec: func() Spec { s := inFlight(); s.Origin = "rule"; return s }(),
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResDone, Summary: "s", Verification: "link", Progress: Progress{Progressed: true}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActFinish}, phOut: domain.PhaseDone},
		{name: "B wait on children snapshots the unfinished ones", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts { f, _ := reported(waitAll); f.Children = children; return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActWait}, phOut: domain.PhaseWaiting,
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; w.Kind != WaitChildren || !slices.Equal(w.Children, []string{"c1", "c2"}) || !w.Until.Equal(now.Add(ChildrenWait)) {
					t.Errorf("wait %+v", w)
				}
			}},
		{name: "B wait on children that already ended wakes at once", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(waitAll)
				f.Children = []Child{{ID: "c1", Ended: true, Key: "c1:1"}}
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActWait, ActStartTurn}, phOut: domain.PhaseOpen},
		{name: "B decide with a work class is decided and the flow goes on", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResDecide, Summary: "s", Progress: Progress{Progressed: true},
					Decision: &Decision{Class: domain.ClassWorkFix, Question: "q", Options: []domain.AskOption{{ID: "A"}, {ID: "B"}}, Recommend: "B"}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActRoute, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if d := o.Spec.State.Decided; len(d) != 1 || d[0].Choice != "B" || d[0].Via != "work" {
					t.Errorf("decided %+v", d)
				}
			}},
		{name: "B decide with an owner row asks the owner", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResDecide, Summary: "s", Progress: Progress{Progressed: true},
					Decision: &Decision{Class: domain.ClassTradeoff, Question: "q", Options: []domain.AskOption{{ID: "A"}, {ID: "B"}}}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActAsk}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowDecision || o.Spec.State.Asked.Class != domain.ClassTradeoff {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "B decide with an automatic row is decided by the autonomy policy", spec: inFlight(), phase: domain.PhaseOpen,
			auto: map[domain.AskClass]bool{domain.ClassClose: true},
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResDecide, Summary: "s", Progress: Progress{Progressed: true},
					Decision: &Decision{Class: domain.ClassClose, Question: "q", Options: []domain.AskOption{{ID: "A"}, {ID: "B"}}}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActRoute, ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if d := o.Spec.State.Decided; len(d) != 1 || d[0].Via != "autonomy" || d[0].Choice != "A" {
					t.Errorf("decided %+v", d)
				}
			}},
		{name: "B fail hands back flow_step_failed", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResFail, Summary: "s"})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput},
		{name: "B fingerprint reported open after being closed hands back flow_not_converging", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := inFlight()
				s.State.Fingerprints = map[string]Fingerprint{StepTurn + "/F1": {Closed: true}}
				return s
			}(),
			facts: func() Facts {
				f, _ := reported(Result{Conclusion: ResAgain, Summary: "s", Progress: Progress{Progressed: true},
					Findings: []Finding{{ID: "F1", Severity: "blocker", Evidence: "x.go:1", Status: "open"}}})
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowNotConverging || o.Spec.State.Asked.Params["fingerprints"] != StepTurn+"/F1" {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "B a fixed blocker is recorded as closed once", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := inFlight()
				s.State.Fingerprints = map[string]Fingerprint{StepTurn + "/F1": {Open: true}}
				return s
			}(),
			facts: func() Facts { f, _ := reported(adv); return f }(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActStartTurn}, phOut: domain.PhaseOpen,
			check: func(t *testing.T, o Output) {
				if fp := o.Spec.State.Fingerprints[StepTurn+"/F1"]; fp.Open || !fp.Closed {
					t.Errorf("fingerprint %+v", fp)
				}
			}},
		{name: "C2: the turn budget is used up", phase: domain.PhaseOpen,
			spec: func() Spec { s := base(); s.State.Turns = 20; return s }(), sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowBudgetExhausted || o.Spec.State.Asked.Params["limit"] != "turns" {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "C2: rework of the step is over its limit", phase: domain.PhaseOpen,
			spec: func() Spec { s := base(); s.State.Again = map[string]int{StepTurn: 4}; return s }(), sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput},
		{name: "C2: idle turns in a row hand back flow_idle", phase: domain.PhaseOpen,
			spec: func() Spec { s := base(); s.State.Idle = 2; return s }(), sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if askCode(o) != domain.AskFlowIdle {
					t.Errorf("ask %s", askCode(o))
				}
			}},
		{name: "C2: a deadline that passed", phase: domain.PhaseOpen,
			spec: func() Spec { s := base(); d := now.Add(-time.Minute); s.Budget.Deadline = &d; return s }(), sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput},
		{name: "C2: the chain depth limit", spec: base(), phase: domain.PhaseOpen, facts: Facts{ChainOver: true}, sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActHandBack}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Asked.Params["reason"] != domain.ReasonChainDepthExceeded {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "C4: a wait whose timer is missing gets it again", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := base()
				s.State.Wait = &WaitState{Kind: WaitFact, Fact: &FactKey{Type: "x"}, Since: now, Until: at(now.Add(time.Hour))}
				return s
			}(), sigs: []Signal{{Kind: SigScan}}, want: []ActionKind{ActWait}, phOut: domain.PhaseWaiting},
		{name: "C5: a permit asked during the turn becomes the question after it, not a second turn", spec: inFlight(), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := reported(adv)
				f.AskedPermits = []PermitFact{{ID: "pmt_1", Effect: domain.ClassMergeOwn, Subject: "o/r#1"}}
				return f
			}(), sigs: func() []Signal { _, s := reported(adv); return s }(),
			want: []ActionKind{ActAsk}, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Asked.Permit != "pmt_1" || o.Spec.State.Asked.Origin != FromPermit {
					t.Errorf("asked %+v", o.Spec.State.Asked)
				}
			}},
		{name: "C5: a second question waits for the first", phase: domain.PhaseNeedsInput,
			spec: func() Spec {
				s := base()
				s.State.Asked = &Pending{Origin: FromDecision, Code: domain.AskFlowDecision}
				return s
			}(),
			facts: Facts{AskedPermits: []PermitFact{{ID: "pmt_1", Effect: domain.ClassMergeOwn}}}, sigs: []Signal{{Kind: SigScan}},
			want: nil, phOut: domain.PhaseNeedsInput,
			check: func(t *testing.T, o Output) {
				if len(o.Spec.State.Pending) != 1 || o.Spec.State.Asked.Permit != "" {
					t.Errorf("asked %+v pending %+v", o.Spec.State.Asked, o.Spec.State.Pending)
				}
			}},
		{name: "A0: a flow ended by the owner closes its turn", spec: inFlight(), phase: domain.PhaseDone, sigs: []Signal{{Kind: SigScan}},
			want: []ActionKind{ActCloseTurn, ActDrop}, phOut: domain.PhaseDone},
		{name: "pause and resume", phase: domain.PhaseOpen, spec: base(),
			sigs: []Signal{{Kind: SigControl, Detail: map[string]string{"op": "pause"}}, {Kind: SigControl, Detail: map[string]string{"op": "resume"}}},
			want: []ActionKind{ActPause, ActResume, ActStartTurn}, phOut: domain.PhaseOpen},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			auto := c.auto
			if auto == nil {
				auto = map[domain.AskClass]bool{}
			}
			o := Decide(Input{Flow: "itm_f", Now: now, Spec: c.spec, Phase: c.phase, Signals: c.sigs, Facts: c.facts, Autonomy: auto})
			if !slices.Equal(kinds(o.Actions), c.want) {
				t.Errorf("actions = %v, want %v", kinds(o.Actions), c.want)
			}
			if o.Phase != c.phOut {
				t.Errorf("phase = %s, want %s", o.Phase, c.phOut)
			}
			if c.check != nil {
				c.check(t, o)
			}
			if len(o.Actions) > 0 && (!o.Changed || o.Spec.State.Seq != c.spec.State.Seq+1) {
				t.Errorf("acted without advancing seq: changed %v seq %d", o.Changed, o.Spec.State.Seq)
			}
			for _, a := range o.Actions {
				if !strings.HasPrefix(a.Key, "itm_f:") {
					t.Errorf("action key %q", a.Key)
				}
			}
			// Level-triggered: deciding again on the new state with no signal changes nothing (no second turn, no second ask).
			again := Decide(Input{Flow: "itm_f", Now: now, Spec: o.Spec, Phase: o.Phase, Facts: settled(o, c.facts), Autonomy: auto})
			if slices.Contains(kinds(again.Actions), ActStartTurn) || slices.Contains(kinds(again.Actions), ActAsk) || slices.Contains(kinds(again.Actions), ActHandBack) {
				t.Errorf("replay acted again: %v", kinds(again.Actions))
			}
		})
	}
}

// settled are the facts after the step's actions were applied: the new turn exists, timers are armed, the
// permits that became questions are on the flow.
func settled(o Output, f Facts) Facts {
	f.Turn = nil
	if t := o.Spec.State.Turn; t != nil {
		f.Turn = &TurnFact{ID: t.ID, Phase: domain.PhaseOpen, Live: true}
	}
	if w := o.Spec.State.Wait; w != nil && w.Until != nil {
		f.TimerAt = w.Until
	}
	return f
}

// A turn is never started while one is in flight, whatever the signals.
func TestDecideNeverTwoTurns(t *testing.T) {
	sigs := []Signal{{Kind: SigStart}, {Kind: SigScan}, {Kind: SigChild, Ref: "c1"}, {Kind: SigTimer}, {Kind: SigFact, Detail: map[string]string{"type": "x"}}}
	o := Decide(Input{Flow: "f", Now: now, Spec: inFlight(), Phase: domain.PhaseOpen, Signals: sigs, Facts: Facts{Turn: &TurnFact{ID: "t1", Phase: domain.PhaseOpen, Live: true}}})
	if slices.Contains(kinds(o.Actions), ActStartTurn) {
		t.Fatalf("a second turn started: %v", kinds(o.Actions))
	}
}

// The scan settles a turn in flight whose settling signal was lost: a reported one on its result, one whose run is
// gone as a run that ended without a result (a supplementary turn), never a live one.
func TestScanSettlesOrphanedTurn(t *testing.T) {
	scan := []Signal{{Kind: SigScan}}
	res := &Result{Conclusion: ResDone, Summary: "s", Verification: "ok", Progress: Progress{Progressed: true}}
	o := Decide(Input{Flow: "f", Now: now, Spec: inFlight(), Phase: domain.PhaseOpen, Signals: scan,
		Facts: Facts{Turn: &TurnFact{ID: "t1", Phase: domain.PhaseDone, Result: res}}})
	if o.Spec.State.Turn != nil || (o.Phase != domain.PhaseReview && o.Phase != domain.PhaseDone) {
		t.Fatalf("a reported orphan was not decided: phase %s turn %+v", o.Phase, o.Spec.State.Turn)
	}
	o = Decide(Input{Flow: "f", Now: now, Spec: inFlight(), Phase: domain.PhaseOpen, Signals: scan,
		Facts: Facts{Turn: &TurnFact{ID: "t1", Phase: domain.PhaseOpen}}})
	if tn := o.Spec.State.Turn; !slices.Contains(kinds(o.Actions), ActCloseTurn) || tn == nil || !tn.Supplement {
		t.Fatalf("a turn whose run is gone did not get a supplementary turn: %v %+v", kinds(o.Actions), tn)
	}
}
