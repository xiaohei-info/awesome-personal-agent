package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

type stepIn struct {
	ID      string   `json:"id"`
	Signals []Signal `json:"signals,omitempty"`
}

// stepSpec is the internal command flow.step (§7.3): one step of one flow in one write transaction. It re-reads the flow,
// takes the facts and the effective autonomy rows, runs Decide, applies the actions and writes the new state. A step
// that changes nothing writes nothing. KeepVersion: the step bumps every item it writes an item event on itself.
func (s *Service) stepSpec() command.Spec {
	parse := func(in json.RawMessage) (stepIn, error) {
		var v stepIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.step", Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, KeepVersion: true, Unbounded: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			out, err := s.step(c, v.ID, v.Signals)
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": v.ID, "changed": out.Changed, "actions": kindsOf(out.Actions), "phase": out.Phase}, nil
		}}
}

func kindsOf(as []Action) []ActionKind {
	out := make([]ActionKind, len(as))
	for i, a := range as {
		out[i] = a.Kind
	}
	return out
}

// Step runs one step of a flow as the flow engine (used by Sync and Scan, and by tests).
func (s *Service) Step(ctx context.Context, flow string, sigs []Signal) error {
	b, err := json.Marshal(stepIn{ID: flow, Signals: sigs})
	if err != nil {
		return err
	}
	_, err = s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "flow.step", Input: b, Owner: s.o.Owner,
		Chain: command.Chain{Mode: command.ChainKeep, From: flow}})
	return err
}

func (s *Service) step(c *command.Ctx, id string, sigs []Signal) (Output, error) {
	it, err := items.Get(c.Tx, id)
	if err != nil {
		if notFound(err) {
			return Output{}, nil
		}
		return Output{}, err
	}
	sp, ok := specOf(it)
	if !ok {
		return Output{}, nil
	}
	pv, pol, err := policy.Current(c.Tx)
	if err != nil {
		return Output{}, err
	}
	facts, err := s.facts(c.Tx, it, sp, pol, s.o.Exec.ChainLimit(pol))
	if err != nil {
		return Output{}, err
	}
	auto, err := s.autonomy(c.Tx, it, sp, facts, pol, pv, c.Now())
	if err != nil {
		return Output{}, err
	}
	in := Input{Flow: id, Now: c.Now(), Spec: sp, Phase: it.Phase, Signals: sigs, Facts: facts, Autonomy: auto}
	out := Decide(in)
	// A playbook step's declared effect without a decision: Decisions decides it in this transaction and Decide runs again
	// with the outcome (granted, asked, or declined by an earlier answer), so the state machine stays pure. Each round
	// decides one more effect, so the loop ends.
	for round := 0; ; round++ {
		i := slices.IndexFunc(out.Actions, func(a Action) bool { return a.Kind == ActPermitReq })
		if i < 0 {
			break
		}
		if round > len(domain.EffectRows) {
			return Output{}, fmt.Errorf("flow %s: effects of step %s are not settling", id, out.Spec.State.Step)
		}
		req := out.Actions[i]
		// Grants revoked before the request are revoked first, so the request is decided anew under its executor's card.
		for _, a := range out.Actions[:i] {
			if a.Kind == ActPermitRevoke {
				if err := decisions.RevokeGrant(c, a.Permit); err != nil {
					return Output{}, err
				}
			}
		}
		res, err := s.stepPermit(c, it, sp, out.Spec.State, in.Facts, req, pol, pv)
		if err != nil {
			return Output{}, err
		}
		if res.State == decisions.PermitDenied && res.Permit == "" {
			in.Facts.Declined = append(in.Facts.Declined, req.Effect)
		}
		if err := s.permitFacts(c.Tx, it.ID, c.Now(), &in.Facts); err != nil {
			return Output{}, err
		}
		out = Decide(in)
	}
	if !out.Changed {
		return out, nil
	}
	return out, s.apply(c, it, sp, in.Facts, pol, out)
}

// stepPermit decides one effect a playbook step declares (§7.2): the subject is the flow's first subject key (the flow
// item when it has none), the version the subject's current one, and the permission card the step executor's.
func (s *Service) stepPermit(c *command.Ctx, it domain.Item, sp Spec, st State, f Facts, req Action, pol policy.Policy, pv int) (decisions.PermitResult, error) {
	scope, err := s.scope(c.Tx, it, sp, pol, pv, c.Now(), req.Executor)
	if err != nil {
		return decisions.PermitResult{}, err
	}
	subject := f.Subject
	if subject == "" {
		subject = it.ID
	}
	return decisions.Permit(c, decisions.PermitRequest{Flow: it.ID, Gen: st.Gen, Effect: req.Effect, Subject: subject, Version: st.Subject,
		AuthorIsOwner: s.authoredByOwner(c.Tx, it.ID, sp, subject), Policy: pol, Scope: scope})
}

// apply records one step's actions and the new state (§4.6 of the W29 design). The flow item gets exactly one item
// event for the step (its new spec.flow, phase, waiting_on and question); each turn it creates or closes gets its own.
func (s *Service) apply(c *command.Ctx, it domain.Item, before Spec, facts Facts, pol policy.Policy, out Output) error {
	st := &out.Spec.State
	phase := out.Phase
	newAsk := false
	units := newUnitIndex(it.ID, facts.Units)
	for _, a := range out.Actions {
		switch a.Kind {
		case ActStartTurn:
			if err := s.startTurn(c, it, &out.Spec, facts, pol, a); err != nil {
				var ref *background.TurnRefused
				if !errors.As(err, &ref) {
					return err
				}
				// The turn could not be started: it is closed and the flow handed back (flow_step_failed) in the same step.
				if err := s.closeTurn(c, st.Turn.ID, "not_started"); err != nil {
					return err
				}
				st.Turn = nil
				params := map[string]string{"reason": ref.Reason, "detail": ref.Detail}
				if a.Turn.Runner != "" { // a playbook step turn: "change the executor" offers who can take a turn of this runner
					params["runner"] = a.Turn.Runner
				}
				st.Asked = &Pending{Origin: FromHandBack, Code: domain.AskFlowStepFailed, Question: handBackQuestion(domain.AskFlowStepFailed, params),
					Options: handBackOptions(domain.AskFlowStepFailed, params), FreeText: true, Params: params}
				phase, newAsk = domain.PhaseNeedsInput, true
				if err := emitFlow(c, domain.EvFlowHandedBack, it.ID, "turn not started: "+ref.Reason, map[string]any{"code": domain.AskFlowStepFailed, "params": st.Asked.Params}); err != nil {
					return err
				}
				continue
			}
			st.addActor(a.Turn.Role, a.Turn.Executor)
		case ActCloseTurn:
			if err := s.closeTurn(c, a.Close, a.Reason); err != nil {
				return err
			}
		case ActWait:
			w := st.Wait
			// A wait the same step put a question in front of (a permit asked during the turn) is not armed: the flow
			// ends the step in needs_input, and the answer starts the next turn.
			if w == nil || phase != domain.PhaseWaiting {
				continue
			}
			if err := armTimer(c.Tx, it.ID, w.Until); err != nil {
				return err
			}
			if err := emitFlow(c, domain.EvFlowWaiting, it.ID, "flow waits: "+w.Kind, map[string]any{"wait": w}); err != nil {
				return err
			}
		case ActRoute:
			if err := s.route(c, a); err != nil {
				return err
			}
		case ActAsk, ActHandBack:
			newAsk = true
			if a.Kind == ActHandBack {
				if err := emitFlow(c, domain.EvFlowHandedBack, it.ID, "handed back: "+string(a.Ask.Code), map[string]any{"code": a.Ask.Code, "params": a.Ask.Params}); err != nil {
					return err
				}
			}
		case ActPause:
			if err := cancelTimer(c.Tx, it.ID); err != nil {
				return err
			}
			if a.Reason != ByOwner {
				if err := emitFlow(c, domain.EvFlowPaused, it.ID, "flow paused: "+a.Reason, map[string]any{"by": a.Reason}); err != nil {
					return err
				}
			}
		case ActFinish:
			if err := cancelTimer(c.Tx, it.ID); err != nil {
				return err
			}
			if err := emitFlow(c, domain.EvFlowFinished, it.ID, "flow achieved", map[string]any{"to": a.Reason}); err != nil {
				return err
			}
		case ActDrop:
			if err := cancelTimer(c.Tx, it.ID); err != nil {
				return err
			}
			if a.Reason != ByOwner {
				if err := emitFlow(c, domain.EvFlowFinished, it.ID, "flow ended: "+a.Reason, map[string]any{"to": domain.PhaseDropped, "by": a.Reason}); err != nil {
					return err
				}
			}
		case ActPermitUse:
			if err := decisions.UsePermit(c, a.Permit, a.Event); err != nil {
				return err
			}
		case ActPermitSet:
			if err := decisions.SettlePermit(c, a.Permit, a.Granted); err != nil {
				return err
			}
		case ActPermitRevoke:
			if err := decisions.RevokeGrant(c, a.Permit); err != nil {
				return err
			}
		case ActViolation:
			if err := emitFlow(c, domain.EvFlowViolation, it.ID, "an effect happened without a permit", map[string]any{"subject": a.Params["subject"], "event": a.Event}); err != nil {
				return err
			}
		case ActMaterialize:
			if err := s.materialize(c, it, out.Spec, a, units); err != nil {
				return err
			}
		case ActAmend:
			if err := s.applyDelta(c, it, out.Spec, a, facts.Repos, units); err != nil {
				return err
			}
		case ActExpand:
			if err := s.startUnit(c, it, &out.Spec, a, units); err != nil {
				return err
			}
		case ActSkip:
			if err := s.skipUnit(c, a, units); err != nil {
				return err
			}
		}
	}
	if phase.Terminal() { // units not ended end with their flow
		if err := s.dropUnits(c, it.ID, before, out.Spec); err != nil {
			return err
		}
	}
	if b, _ := json.Marshal(out.Spec); len(b) > MaxSpecBytes {
		return fmt.Errorf("flow %s: spec.flow is %d bytes, over the 16 KB limit", it.ID, len(b))
	}
	if !phase.Terminal() && phase != domain.PhaseWaiting {
		if err := cancelTimer(c.Tx, it.ID); err != nil {
			return err
		}
	}
	_, after, snap, err := items.Revise(c.Tx, it.ID, "flow.step", c.Now(), func(x *domain.Item) error {
		var err error
		if x.Spec, err = withSpec(x.Spec, "flow", out.Spec); err != nil {
			return err
		}
		if phase.Terminal() && x.Phase.Terminal() {
			return nil // ended by someone else: the phase stays theirs
		}
		x.Phase = phase
		x.WaitingOn = nil
		if phase == domain.PhaseWaiting {
			x.WaitingOn = waitingOn(out.Spec)
		}
		if newAsk && st.Asked != nil {
			a := st.Asked
			x.Ask = &domain.Ask{AskInput: domain.AskInput{Question: a.Question, Code: a.Code, Params: a.Params, Options: a.Options, Recommend: a.Recommend,
				FreeText: a.FreeText, Class: a.Class}}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, it.ID); err != nil {
		return err
	}
	typ := domain.EvItemUpdated
	switch {
	case newAsk && after.Phase == domain.PhaseNeedsInput:
		typ = domain.EvDecisionRequested
	case after.Phase != it.Phase:
		typ = domain.EvItemPhaseChanged
	}
	if _, err = c.Emit(domain.Event{Type: typ, Object: it.ID, Reason: "flow step " + strconv.Itoa(out.Spec.State.Seq), Payload: snap}); err != nil {
		return err
	}
	// The release train of the project is recomputed after every step of a playbook flow (a member boarding or leaving,
	// a delivery flow starting or ending changes it), once the flow's own state is written.
	if out.Spec.Driver == DriverPlaybook && it.Project != "" {
		return s.recompute(c, it.Project, false)
	}
	return nil
}

// waitingOn is what a waiting flow waits on (§6.3): its executor for child tasks, the owner for a pause, otherwise an
// external event. Never waiting_on time: the flow's own timer governs its waits, not the item's.
func waitingOn(sp Spec) *domain.WaitingOn {
	w := sp.State.Wait
	switch {
	case w == nil:
		return &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: "flow"}
	case w.Kind == WaitHold:
		return &domain.WaitingOn{Kind: domain.WaitingHuman, Ref: "owner"}
	case (w.Kind == WaitChildren || w.Kind == WaitCoalesce) && sp.Coordinator != "":
		return &domain.WaitingOn{Kind: domain.WaitingExecutor, Ref: sp.Coordinator}
	}
	return &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: "flow:" + w.Kind}
}

func armTimer(tx *store.Tx, flow string, at *time.Time) error {
	if err := cancelTimer(tx, flow); err != nil {
		return err
	}
	if at == nil {
		return nil
	}
	_, err := clock.Add(tx, domain.Timer{ID: TimerID(flow), Target: flow, Kind: domain.TimerWaitUntil, At: at.UTC()})
	return err
}

func cancelTimer(tx *store.Tx, flow string) error {
	if err := clock.Cancel(tx, TimerID(flow)); err != nil && !notFound(err) {
		return err
	}
	return nil
}

// closeTurn moves a turn item to dropped with a reason code; a run still in flight on it is stopped because its item
// ended (the background runs' rule). An ended turn is left as it is.
func (s *Service) closeTurn(c *command.Ctx, turn, reason string) error {
	cur, err := items.Get(c.Tx, turn)
	if err != nil || cur.Phase.Terminal() {
		return err
	}
	_, _, snap, err := items.Revise(c.Tx, turn, "flow.close_turn", c.Now(), func(x *domain.Item) error {
		x.Phase, x.WaitingOn = domain.PhaseDropped, nil
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, turn); err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: turn, Reason: "turn closed: " + reason, Payload: snap})
	return err
}

// route records a decision a turn's class settled (§7.2): on the turn item, as decision.routed (work-internal, or an
// automatic row listed in Decided for you and revertible there).
func (s *Service) route(c *command.Ctx, a Action) error {
	if a.Decision == nil || a.Route == nil || a.RouteOn == "" {
		return nil
	}
	via := decisions.ViaWork
	if a.Route.Via == "autonomy" {
		via = decisions.ViaAutonomy
	}
	return decisions.RecordRouted(c, a.RouteOn, domain.AskInput{Question: a.Decision.Question, Options: a.Decision.Options, Recommend: a.Decision.Recommend,
		FreeText: a.Decision.FreeText, Class: a.Decision.Class}, decisions.Routed{Routed: decisions.RoutedAuto, Class: a.Decision.Class, Choice: a.Route.Choice, Via: via})
}

// resumeOf is the session a turn resumes when the flow reuses sessions (launch.reuse_session): the previous turn's
// session when the same executor ran it, else the session a migrated goal left. A retry starts fresh (the session may be
// what failed).
func (s *Service) resumeOf(tx *store.Tx, sp Spec, t *Turn) (string, error) {
	if !sp.Launch.ReuseSession || t.Retries > 0 {
		return "", nil
	}
	if l := sp.State.Last; l != nil && l.Turn != "" {
		prev, err := items.Get(tx, l.Turn)
		if err != nil && !notFound(err) {
			return "", err
		}
		if err == nil && prev.Assignee == t.Executor {
			sid, _, err := background.SessionOf(tx, prev.ID)
			return sid, err
		}
		return "", nil
	}
	return sp.Launch.Session, nil
}

// startTurn creates the turn item under the flow and queues its run (§4.7 of the W29 design).
func (s *Service) startTurn(c *command.Ctx, flow domain.Item, sp *Spec, facts Facts, pol policy.Policy, a Action) error {
	st := &sp.State
	t := st.Turn
	runner := t.Runner
	if runner == "" { // a coordinator runs as the owner's own Agent
		runner = executors.RunnerMainSession
	}
	var (
		derived derivedObligations
		oblRef  *ObligationsRef
	)
	if sp.Driver == DriverPlaybook && sp.Graph != nil {
		if step, _, ok := sp.Graph.Step(t.Step); ok {
			var hasObl bool
			var err error
			derived, hasObl, err = s.deriveObligations(c.Tx, flow, *sp, step)
			if err != nil {
				return err
			}
			if hasObl {
				oblRef, err = s.storeObligations(derived)
				if err != nil {
					return err
				}
			}
		}
	}
	ts := TurnSpec{Flow: flow.ID, No: t.No, Gen: t.Gen, Step: t.Step, Role: t.Role, Executor: t.Executor, Runner: runner, Supplement: t.Supplement, Retries: t.Retries, Key: a.Key, Obligations: oblRef,
		Handles: a.Turn.Handles}
	t.Handles = a.Turn.Handles
	briefDoc, delivered, err := s.buildBrief(c.Tx, flow, *sp, facts, pol, t, derived.Items, oblRef)
	if err != nil {
		return err
	}
	brief := briefDoc.local()
	title := fmt.Sprintf(domain.T("%s · 第 %d 回合", "%s · turn %d"), flow.Title, t.No)
	if sp.Driver == DriverPlaybook {
		title += " · " + t.Step
	}
	if t.Supplement {
		title += domain.T("（补交）", " (supplementary)")
	}
	spec, err := withSpec(nil, "turn", ts)
	if err != nil {
		return err
	}
	depth := sp.Depth
	turn := domain.Item{Phase: domain.PhaseOpen, Kind: domain.KindFlowTurn, Title: title, Body: brief, Priority: flow.Priority, Project: flow.Project,
		Assignee: t.Executor, Spec: spec, ItemKernelState: domain.ItemKernelState{ChainDepth: depth}}
	turn, snap, err := items.Create(c.Tx, turn, flow.ID, c.Now())
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, turn.ID); err != nil {
		return err
	}
	if _, err := c.Emit(domain.Event{Type: domain.EvItemCreated, Object: turn.ID, Reason: "flow turn", Payload: snap}); err != nil {
		return err
	}
	t.ID = turn.ID
	local, remote, err := s.prompt(flow, turn, *sp, t)
	if err != nil {
		return err
	}
	resume, err := s.resumeOf(c.Tx, *sp, t)
	if err != nil {
		return err
	}
	start := background.TurnStart{Flow: flow.ID, Turn: turn.ID, Executor: t.Executor, Runner: runner, Prompt: local + "\n\n" + wrapBrief(brief),
		TimeoutSec: sp.Budget.TurnTimeoutSec, CwdMode: sp.Launch.CwdMode, Resume: resume, Depth: depth + 1, FlowBase: sp.BaseOf}
	o := sp.override(t.Role)
	start.Model, start.Thinking = o.Model, o.Thinking
	if start.TurnInput, start.Repo, err = turnInput(c.Tx, flow, *sp, facts.Repos, turn.ID, t); err != nil {
		return err
	}
	if start.Base, err = turnBase(c.Tx, *sp, start.Repo); err != nil {
		return err
	}
	if remote != "" { // the same turn for an executor on another host: its result comes back on stdout in the report schema
		start.ReportSchema = s.reportSchema(*sp)
		spec := *sp
		start.RemoteFor = func(runDir string) (string, map[string][]byte, error) {
			doc := briefDoc
			var err error
			if doc.companions, err = s.companions(c.Tx, flow, spec, facts, t, derived.Items, oblRef); err != nil {
				return "", nil, err
			}
			return remote + "\n" + wrapBrief(doc.remote(runDir)), doc.remoteFiles(), nil
		}
	}
	started, err := s.o.Starter.StartTurn(c.Tx, c.Now(), start)
	if err != nil {
		return err
	}
	t.Run = started.Run
	st.Delivered = append(st.Delivered, delivered...)
	st.Decided, st.Gates = nil, nil
	payload := map[string]any{"turn": turn.ID, "no": t.No, "gen": t.Gen, "step": t.Step, "role": t.Role, "executor": t.Executor, "key": a.Key,
		"run": started.Run, "launch": started.Launch, "supplement": t.Supplement, "retries": t.Retries}
	if t.Cause != "" {
		payload["cause"] = t.Cause
	}
	return emitFlow(c, domain.EvFlowTurnStarted, flow.ID, fmt.Sprintf("turn %d started", t.No), payload)
}
