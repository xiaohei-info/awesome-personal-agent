package flow

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// Decide is the flow engine's state machine (§7.3): from the flow's state, the signals of one batch and the facts it
// read, it gives the new state and the actions of one step. It is pure: it reads no ledger and no clock (Now is given)
// and judges no autonomy row itself (Autonomy is given). Rules are applied in the order of the W29 design §4.4:
// signals first (A), turn conclusions (B), then the wake guarantee (C). Decisions are level-triggered: replaying the
// same input gives the same output.
func Decide(in Input) Output {
	d := &decider{in: in, s: clone(in.Spec), phase: in.Phase}
	if d.s.State.Again == nil {
		d.s.State.Again = map[string]int{}
	}
	if d.s.State.Step == "" && d.s.Driver != DriverPlaybook {
		d.s.State.Step = StepTurn
	}
	if d.phase.Terminal() { // A0: the flow ended (by the owner, an answer or the engine): nothing stays in flight
		d.ended()
	} else {
		d.pruneHandled()
		for _, sig := range in.Signals {
			if d.phase.Terminal() {
				break
			}
			d.signal(sig)
		}
		if !d.phase.Terminal() {
			d.guarantee()
		}
	}
	out := Output{Spec: d.s, Phase: d.phase, Actions: d.acts}
	if len(d.acts) > 0 || d.phase != in.Phase || !reflect.DeepEqual(normal(d.s), normal(in.Spec)) {
		out.Changed = true
		out.Spec.State.Seq = in.Spec.State.Seq + 1
		for i := range out.Actions {
			out.Actions[i].Key = fmt.Sprintf("%s:%d:%d:%s:%d", in.Flow, out.Spec.State.Gen, out.Spec.State.Seq, out.Actions[i].Kind, i)
		}
	}
	return out
}

// normal makes nil and empty collections compare equal.
func normal(s Spec) Spec {
	s = clone(s)
	if len(s.State.Again) == 0 {
		s.State.Again = nil
	}
	if len(s.State.Artifacts) == 0 {
		s.State.Artifacts = nil
	}
	s.State.Seq = 0
	return s
}

type decider struct {
	in    Input
	s     Spec
	phase domain.Phase
	acts  []Action
	// settled are permits answered in this step: the facts still show them asked.
	settled map[string]bool
	// preempted is set when a violation replaced the flow's question in this step: an answer read in the same batch
	// was given to the replaced question and is not applied to the violation.
	preempted bool
	// needPermit stops the step at a declared effect not decided yet (ActPermitReq): the step decides it and runs again.
	needPermit bool
	// revoked are the automatic grants revoked in this step (ActPermitRevoke): the facts still show them granted.
	revoked map[string]bool
	// draft is the plan a turn reported in this step: the facts do not hold it as the draft yet.
	draft []PlanUnit
	// amended are the plan's units after a revision applied in this step: the facts still show them before it.
	amended []UnitFact
}

func (d *decider) st() *State { return &d.s.State }

func (d *decider) act(a Action) { d.acts = append(d.acts, a) }

func (d *decider) paused() bool { w := d.st().Wait; return w != nil && w.Kind == WaitHold }

// inFlight reports whether the flow has a turn in flight.
func (d *decider) inFlight() bool { return d.st().Turn != nil }

func (d *decider) closeTurn(reason string) {
	if t := d.st().Turn; t != nil && t.ID != "" {
		d.act(Action{Kind: ActCloseTurn, Close: t.ID, Reason: reason})
	}
	d.st().Turn = nil
}

func (d *decider) newGen(why string) {
	st := d.st()
	st.Gen++
	st.Delivered, st.Permits, st.Seen = nil, nil, nil
	// What was already verified stays: a confirmed artifact and a met obligation verdict carry into the new generation;
	// an artifact still waiting for the owner, or an unmet verdict, does not.
	maps.DeleteFunc(st.Artifacts, func(_ string, a ArtifactState) bool { return a.State != materials.StateCurrent })
	if len(st.Artifacts) == 0 {
		st.Artifacts = nil
	}
	if o := st.Obligations; o != nil && o.Met {
		o.Gen = st.Gen
	} else {
		st.Obligations = nil
	}
	st.CapacitySince, st.CapacityWaits = nil, 0
	if why != "answered" { // other work or another criterion than the step that holds it judged
		st.Held = nil
		// A question asked about that work waives nothing any more.
		if st.Asked != nil {
			st.Asked.Waives = nil
		}
		for i := range st.Pending {
			st.Pending[i].Waives = nil
		}
	} else if h := st.Held; h != nil && h.Gen > 0 && h.Gen == st.Gen-1 && st.Step == d.s.Graph.Next(h.Step, "advance") {
		h.Gen = st.Gen // still on the step the waiver led to: its turn input keeps the result carried there
	}
	for k, f := range st.Fingerprints { // closed fingerprints are trimmed; open ones keep counting
		if !f.Open {
			delete(st.Fingerprints, k)
		}
	}
	d.act(Action{Kind: ActNewGen, Reason: why})
}

func (d *decider) ended() {
	st := d.st()
	if !d.inFlight() && st.Wait == nil && st.Asked == nil && st.Pending == nil {
		return
	}
	if d.inFlight() {
		d.closeTurn("flow_ended")
	}
	st.Wait, st.Asked, st.Pending = nil, nil, nil
	st.CapacitySince, st.CapacityWaits = nil, 0
	d.act(Action{Kind: ActDrop, Reason: "item_" + string(d.phase)})
}

// ---- A: signals ----

func (d *decider) signal(sig Signal) {
	switch sig.Kind {
	case SigControl: // A2 and the owner's pause and resume
		d.control(sig.Detail["op"], ByOwner)
		return
	case SigReported:
		d.reported(sig)
		return
	case SigRunEnded, SigTurnEnded:
		d.runEnded(sig)
		return
	case SigScan:
		d.orphaned()
	}
	if d.paused() { // A1: while paused, child outcomes and facts are only recorded (they are read again on resume)
		switch sig.Kind {
		case SigFact: // the fact check still runs: the merge happened, and the cursor does not replay it on resume
			d.fact(sig, true)
		case SigAnswered: // the owner's answer to the flow's question applies; the hold stays
			d.answeredHeld(sig)
		}
		return
	}
	switch sig.Kind {
	case SigFact:
		d.fact(sig, false)
	case SigChild:
		d.checkWait()
	case SigTimer:
		d.timer(sig)
	case SigAnswered:
		d.answered(sig)
	case SigOwnerEdit:
		switch sig.Detail["field"] {
		case "until": // A12: a new criterion starts a generation; a turn in flight finishes and its conclusion is kept
			d.newGen("until")
		case "executor":
			d.switchExecutor(sig)
		}
	case SigSubflow, SigTrain, SigMaterial, SigUpstream:
		// A13, A14, G3, G2: units, the release train, material and upstream waits are evaluated level-triggered in guarantee().
	case SigStart, SigScan:
		// the wake guarantee below does the work
	}
}

// Who held or ended a flow (Action.Reason of pause and drop): the owner's control commands record their own event.
const (
	ByOwner      = "owner"
	ByRunStopped = "run_stopped"
)

func (d *decider) control(op, by string) {
	st := d.st()
	switch op {
	case "stop": // A2
		if d.inFlight() {
			d.closeTurn("stopped")
		}
		st.Wait, st.Asked, st.Pending = nil, nil, nil
		st.CapacitySince, st.CapacityWaits = nil, 0
		d.phase = domain.PhaseDropped
		d.act(Action{Kind: ActDrop, Reason: by})
	case "pause":
		if !d.paused() {
			st.Wait = &WaitState{Kind: WaitHold, Since: d.in.Now}
			if d.phase != domain.PhaseNeedsInput {
				d.phase = domain.PhaseWaiting
			}
			d.act(Action{Kind: ActPause, Reason: by})
		}
	case "resume":
		if d.paused() {
			st.Wait = nil
			if d.phase == domain.PhaseWaiting {
				d.phase = domain.PhaseOpen
			}
			d.act(Action{Kind: ActResume, Reason: by})
		}
	}
}

// reported handles a turn result (A3, A6 and table B).
func (d *decider) reported(sig Signal) {
	st := d.st()
	t := st.Turn
	f := d.in.Facts.Turn
	if t == nil || t.ID != sig.Ref || f == nil || f.ID != sig.Ref || f.Result == nil {
		return // A3: a report of a turn that is no longer current stays on its turn; the next brief carries it for reference
	}
	if t.Gen < st.Gen { // A3, A12: the turn of an older generation finished; its conclusion is archived, not acted on
		st.Turn = nil
		return
	}
	res := f.Result
	st.Turn = nil
	st.CapacitySince, st.CapacityWaits = nil, 0
	st.Last = &Last{Conclusion: res.Conclusion, Turn: t.ID, At: d.in.Now, Gen: st.Gen, Verified: strings.TrimSpace(res.Verification) != "",
		HasAssumptions: usableAssumptions(res.Assumptions), HasRollback: usableRollback(res.Rollback)}
	if d.paused() { // A1
		return
	}
	switch {
	case res.Progress.Progressed:
		st.Idle = 0
	case res.Conclusion != ResWait: // waiting on an outside condition (pending checks, a fact, a time) is not idling
		st.Idle++
	}
	var open map[string]bool
	if res.PlanDelta != nil { // a fix unit fixes a finding open before this turn's findings count (§7.3)
		open = d.openFindings()
	}
	if fps := d.fingerprints(t.Step, res.Findings); len(fps) > 0 {
		d.handBack(domain.AskFlowNotConverging, map[string]string{"fingerprints": strings.Join(fps, ",")})
		return
	}
	if d.playbook() {
		d.pbReported(t, res, open)
		return
	}
	switch res.Conclusion {
	case ResAdvance:
		if d.s.Cadence != "" {
			d.waitCadence()
		}
	case ResAgain:
		st.Again[t.Step]++
	case ResDone:
		d.finish()
	case ResWait:
		d.wait(res.Wait)
	case ResDecide:
		d.route(t.ID, res.Decision)
	case ResFail:
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "turn_failed", "turn": t.ID})
	}
}

// fingerprints updates the blocker fingerprints and returns the ones reported open again after being closed. Only a
// completed turn of the same step closes a fingerprint, by not listing it open: a fix turn never lists the review's
// findings, and closing them there would make the next review that still sees one a false "not converging".
func (d *decider) fingerprints(step string, findings []Finding) []string {
	st := d.st()
	if st.Fingerprints == nil {
		st.Fingerprints = map[string]Fingerprint{}
	}
	open := map[string]bool{}
	for _, f := range st.blockers(step, findings) {
		open[findingKey(step, f)] = true
	}
	var again []string
	for k := range open {
		fp := st.Fingerprints[k]
		if fp.Closed {
			again = append(again, k)
		}
		fp.Open = true
		st.Fingerprints[k] = fp
	}
	for k, fp := range st.Fingerprints {
		if fp.Open && !open[k] && strings.HasPrefix(k, step+"/") {
			fp.Open, fp.Closed = false, true
			st.Fingerprints[k] = fp
		}
	}
	if len(st.Fingerprints) == 0 {
		st.Fingerprints = nil
	}
	slices.Sort(again)
	return again
}

// finish ends an achieved flow: done when the kernel started it (a rule, a unit subflow, a release of the train) or
// accepting results is automatic, else review.
func (d *decider) finish() {
	to := domain.PhaseReview
	if d.s.Origin != "" || d.in.Autonomy[domain.ClassAcceptResult] {
		to = domain.PhaseDone
	}
	d.st().Wait = nil
	d.phase = to
	d.act(Action{Kind: ActFinish, Reason: string(to)})
}

// route sends a turn's pending decision by its class (§7.2): work-internal and automatic rows are decided at once and
// the flow goes on; the others become the flow's question. One that waives blockers always asks: no autonomy row accepts
// what a gate holds back.
func (d *decider) route(turn string, dec *Decision) {
	if dec == nil {
		return
	}
	choice := dec.Recommend
	if choice == "" && len(dec.Options) > 0 {
		choice = dec.Options[0].ID
	}
	if choice != "" && len(dec.Waives) == 0 && (dec.Class.Work() || d.in.Autonomy[dec.Class]) {
		via := "work"
		if !dec.Class.Work() {
			via = "autonomy"
		}
		r := Decided{Class: dec.Class, Question: dec.Question, Choice: choice, Via: via}
		d.st().Decided = append(d.st().Decided, r)
		d.act(Action{Kind: ActRoute, Route: &r, RouteOn: turn, Decision: dec})
		return
	}
	params := map[string]string{"class": string(dec.Class)}
	if len(dec.Waives) > 0 {
		params["waives"] = waivesText(dec)
	}
	d.ask(Pending{Origin: FromDecision, Code: domain.AskFlowDecision, Class: dec.Class, Question: dec.Question, Options: dec.Options,
		Recommend: dec.Recommend, FreeText: dec.FreeText || len(dec.Options) < 2, Params: params, Waives: dec.Waives})
}

// wait starts a wait a turn asked for (B wait); a wait that is already satisfied wakes at once (A8, A9).
func (d *decider) wait(rw *ResultWait) {
	if rw == nil {
		return
	}
	now := d.in.Now
	w := &WaitState{Since: now}
	switch {
	case rw.Children != "":
		w.Kind, w.Mode = WaitChildren, rw.Children
		for _, c := range d.in.Facts.Children {
			if !c.Ended {
				w.Children = append(w.Children, c.ID)
			}
		}
		w.Until = at(now.Add(ChildrenWait))
	case rw.Fact != nil:
		w.Kind, w.Fact, w.Until = WaitFact, rw.Fact, at(now.Add(FactWait))
	case rw.Until != nil:
		u := *rw.Until
		if u.After(now.Add(TimeWaitMax)) {
			u = now.Add(TimeWaitMax)
		}
		w.Kind, w.Until = WaitTime, at(u)
	default:
		return
	}
	d.setWait(w)
	d.checkWait()
}

func at(t time.Time) *time.Time { u := t.UTC(); return &u }

func (d *decider) setWait(w *WaitState) {
	d.st().Wait = w
	d.phase = domain.PhaseWaiting
	d.act(Action{Kind: ActWait, Reason: w.Kind})
}

// waitCadence waits for the next period of a coordinator flow with a cadence (D6=A).
func (d *decider) waitCadence() {
	sc, err := clock.ParseSchedule(d.s.Cadence)
	if err != nil { // the cadence was checked at start; a bad one hands back rather than spinning
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "cadence_invalid"})
		return
	}
	d.setWait(&WaitState{Kind: WaitCadence, Since: d.in.Now, Until: at(sc.Next(d.in.Now))})
}

// undelivered reports whether an ended child task's outcome has not been brought into a turn yet.
func (d *decider) undelivered() bool {
	for _, c := range d.in.Facts.Children {
		if c.Ended && !slices.Contains(d.st().Delivered, c.Key) {
			return true
		}
	}
	return false
}

// checkWait wakes a flow whose wait on child tasks is satisfied (A8), or opens the coalescing window (A9).
func (d *decider) checkWait() {
	w := d.st().Wait
	if w == nil || w.Kind != WaitChildren || d.inFlight() {
		return
	}
	ended := map[string]bool{}
	for _, c := range d.in.Facts.Children {
		if c.Ended {
			ended[c.ID] = true
		}
	}
	all, anyEnded := true, false
	for _, id := range w.Children {
		if ended[id] {
			anyEnded = true
		} else {
			all = false
		}
	}
	switch {
	case w.Mode == "any" && (anyEnded || len(w.Children) == 0 && d.undelivered()):
		d.setWait(&WaitState{Kind: WaitCoalesce, Since: d.in.Now, Until: at(d.in.Now.Add(CoalesceWait)), Children: w.Children, Mode: w.Mode})
	case w.Mode != "any" && all:
		d.wake()
	}
}

// wake ends a satisfied wait: a coordinator flow opens for its next turn; a playbook flow goes on in its graph.
func (d *decider) wake() {
	d.resume()
	if d.playbook() {
		d.pbWake()
	}
}

// resume ends the wait and opens the flow.
func (d *decider) resume() {
	d.st().Wait = nil
	d.phase = domain.PhaseOpen
}

// timer handles the flow's timer (A8 time and coalesce, A10 wait deadline, A15 cadence). A timer for another wait is stale.
func (d *decider) timer(sig Signal) {
	w := d.st().Wait
	if w == nil || w.Until == nil || sig.Detail["until"] != w.Until.UTC().Format(time.RFC3339Nano) {
		return
	}
	switch w.Kind {
	case WaitTime, WaitCoalesce:
		d.wake()
	case WaitCadence: // A15: each period counts its own turns and rework; idle turns keep counting
		d.st().Turns, d.st().Again = 0, map[string]int{}
		d.wake()
	case WaitChildren, WaitFact: // A10
		d.handBack(domain.AskFlowWaitTimeout, map[string]string{"wait": w.Kind})
	}
}

// fact handles a source event attached to the flow (A4, A5, A8).
func (d *decider) fact(sig Signal, onlyRecord bool) {
	st := d.st()
	if v := sig.Detail["subject_version"]; v != "" && v != st.Subject {
		if st.Subject != "" { // A4: a new version of the subject
			d.newGen("subject_version")
			if d.inFlight() && !onlyRecord {
				d.closeTurn("superseded")
			}
		}
		st.Subject = v
		st.Source = nil // the source's measure of an earlier version does not hold for this one
	}
	if typ := sig.Detail["type"]; d.playbook() && typ != "" && !slices.Contains(st.Seen, typ) { // gate fact_seen
		st.Seen = append(st.Seen, typ)
	}
	if c := sourceChange(sig.Detail); d.playbook() && c != nil { // gate small_change
		st.Source = c
	}
	if sig.Detail["owner_merge"] == "1" { // A5: an effect by the owner's account is checked against permits, paused or not
		if p := sig.Detail["permit"]; p != "" {
			d.act(Action{Kind: ActPermitUse, Permit: p, Event: sig.Ev})
		} else {
			d.violation(sig)
			return
		}
	}
	if onlyRecord {
		return
	}
	if w := st.Wait; w != nil && w.Kind == WaitFact && w.Fact != nil && w.Fact.Type == sig.Detail["type"] &&
		(w.Fact.Key == "" || w.Fact.Key == sig.Detail["key"]) && !d.inFlight() {
		d.wake()
	}
}

// violation records an effect by the owner's account without a permit (A5): the turn in flight is closed and the flow
// is handed back with flow_violation at once. The violation preempts the question the flow had open (a decision, a
// permit or another hand-back): that question is dropped, not queued, because an answer starts a new generation and
// what still needs the owner comes back by itself (a permit still asked through C5, a kernel hand-back is level
// triggered, a turn raises its decision again). An open flow_violation question stands; a further violation is only
// recorded.
func (d *decider) violation(sig Signal) {
	params := map[string]string{"subject": sig.Detail["key"], "event": strconv.FormatInt(sig.Ev, 10)}
	if d.inFlight() {
		d.closeTurn("violation")
	}
	d.act(Action{Kind: ActViolation, Event: sig.Ev, Params: params})
	st := d.st()
	if a := st.Asked; a != nil && a.Code == domain.AskFlowViolation {
		return
	}
	st.Asked = nil
	d.preempted = true
	d.putAsk(handBackPending(domain.AskFlowViolation, params))
}

// runEnded handles a turn run that settled, or a wake turn that ended, without a result (A7).
func (d *decider) runEnded(sig Signal) {
	st := d.st()
	t := st.Turn
	if t == nil || t.ID != sig.Ref {
		return
	}
	if f := d.in.Facts.Turn; f != nil && f.ID == t.ID && f.Result != nil {
		return // the result is in; its report signal decides
	}
	outcome := sig.Detail["outcome"]
	if sig.Kind == SigTurnEnded {
		outcome = string(SigTurnEnded)
	}
	reason := "no_report"
	if outcome == OutcomeFailed || outcome == OutcomeTransient || outcome == OutcomeCapacity {
		reason = "run_failed"
	}
	d.closeTurn(reason)
	if outcome != OutcomeCapacity {
		st.CapacitySince, st.CapacityWaits = nil, 0
	}
	if d.paused() {
		return
	}
	// G5: capacity faults are handled before other outcomes — failover across the G4-filtered pool without consuming
	// transient retries, then WaitTime until earliest retry_after + 60s (or 300s..1800s backoff), bounded by 12h.
	if outcome == OutcomeCapacity {
		d.capacityEnded(t, sig.Detail["retry_after"])
		return
	}
	switch outcome {
	case OutcomeStopped:
		if t.Gen < st.Gen {
			return // stopped because a new generation began; the guarantee starts the next turn
		}
		d.control("pause", ByRunStopped) // someone stopped the turn: the flow holds until the owner resumes it
	case OutcomeTransient, OutcomeFailed:
		// A role with a pool goes on to the first executor the turn has not failed on; a fault of the environment is tried
		// once on each executor of the pool, a transient one at most MaxTransientRetries times in all.
		tried := append(slices.Clone(t.Tried), TriedEntry{Executor: t.Executor})
		next, fresh := d.failover(t, tried)
		if !(outcome == OutcomeTransient && t.Retries < MaxTransientRetries) && !(outcome == OutcomeFailed && fresh) {
			d.handBack(domain.AskFlowRunFailed, map[string]string{"turn": t.ID, "fault": outcome})
			return
		}
		if next != t.Executor && d.playbook() {
			// Another executor's permission card decides the step's effects again before its turn starts (§7.2).
			if step, ok := d.step(); ok && d.effects(step, next) != effectsGo {
				return
			}
		}
		d.startTurn(Turn{No: t.No, Gen: st.Gen, Step: t.Step, Executor: next, Role: t.Role, Runner: t.Runner, Retries: t.Retries + 1,
			Supplement: t.Supplement, SupplementReason: t.SupplementReason, Tried: tried})
	default: // exited, timeout, turn_ended
		if !t.Supplement {
			d.startTurn(Turn{No: t.No, Gen: st.Gen, Step: t.Step, Executor: t.Executor, Role: t.Role, Runner: t.Runner,
				Supplement: true, SupplementReason: clip(sig.Detail["error"], supplementReasonRunes), Tried: t.Tried})
			return
		}
		d.handBack(domain.AskFlowNoReport, map[string]string{"turn": t.ID})
	}
}

// orphaned settles a turn in flight whose settling signal was lost (the maintenance scan found the flow without a wake
// guarantee, so a step failed after Sync read the signal): a turn that reported is decided on its result, one whose
// run is gone is handled as a run that ended without a result. A live turn is left alone.
func (d *decider) orphaned() {
	t := d.st().Turn
	if t == nil {
		return
	}
	f := d.in.Facts.Turn
	switch {
	case f != nil && f.ID == t.ID && f.Result != nil:
		d.reported(Signal{Kind: SigReported, Ref: t.ID})
	case f == nil || f.ID != t.ID || !f.Live:
		d.runEnded(Signal{Kind: SigRunEnded, Ref: t.ID, Detail: map[string]string{"outcome": OutcomeExited, "error": "the turn's run is gone"}})
	}
}

// capacityEnded handles OutcomeCapacity (G5, §7.3): record tried[].retry_after, switch to an untried executor in the
// role's pool (through d.failover, which applies the G4 separation filter) without consuming a transient retry; once
// the pool is exhausted, wait via WaitTime until earliest retry_after + 60s or exponential backoff (300s..1800s), and
// hand back flow_run_failed{fault: capacity} after 12 hours from state.capacity_since.
func (d *decider) capacityEnded(t *Turn, retryAfterRaw string) {
	st := d.st()
	var ra *time.Time
	if retryAfterRaw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, retryAfterRaw); err == nil && !parsed.IsZero() {
			ra = at(parsed)
		}
	}
	tried := append(slices.Clone(t.Tried), TriedEntry{Executor: t.Executor, RetryAfter: ra})
	if st.CapacitySince == nil {
		st.CapacitySince = at(d.in.Now)
	}
	next, fresh := d.failover(t, tried)
	if fresh {
		if next != t.Executor && d.playbook() {
			if step, ok := d.step(); ok && d.effects(step, next) != effectsGo {
				return
			}
		}
		d.startTurn(Turn{No: t.No, Gen: st.Gen, Step: t.Step, Executor: next, Role: t.Role, Runner: t.Runner, Retries: t.Retries,
			Supplement: t.Supplement, SupplementReason: t.SupplementReason, Tried: tried})
		return
	}
	limit := st.CapacitySince.Add(CapacityMaxWait)
	if !d.in.Now.Before(limit) {
		d.handBack(domain.AskFlowRunFailed, map[string]string{"turn": t.ID, "fault": OutcomeCapacity})
		return
	}
	var until time.Time
	for _, tr := range tried {
		if tr.RetryAfter == nil {
			continue
		}
		cand := tr.RetryAfter.Add(CapacityWaitMargin)
		if !cand.After(d.in.Now) {
			continue
		}
		if until.IsZero() || cand.Before(until) {
			until = cand
		}
	}
	if until.IsZero() {
		backoff := CapacityBackoffInit
		for i := 0; i < st.CapacityWaits && backoff < CapacityBackoffMax; i++ {
			backoff *= 2
		}
		if backoff > CapacityBackoffMax {
			backoff = CapacityBackoffMax
		}
		st.CapacityWaits++
		until = d.in.Now.Add(backoff)
	}
	if until.After(limit) {
		until = limit
	}
	// Refund the unfinished turn's slot before waiting so budgetOK and startTurn count uniformly on wake. Only a turn
	// that took a slot is refunded: a supplementary turn or a retry ran on the slot of the turn before it.
	if st.Turns > 0 && !t.Supplement && t.Retries == 0 {
		st.Turns--
	}
	d.setWait(&WaitState{Kind: WaitTime, Since: d.in.Now, Until: at(until)})
}

// failover is the executor a failed turn is started again on: the first of its role's available executors for its
// runner (Facts.Pools, already ordered by priority/load and the shared hook for G4 distinct_from filtering) that is
// not among tried (fresh), else the first of them; the turn's own executor when the role has no pool (one executor,
// or a role the flow maps itself).
func (d *decider) failover(t *Turn, tried []TriedEntry) (next string, fresh bool) {
	pool := d.in.Facts.Pools[RoleRun{t.Role, t.Runner}]
	if e, ok := pickFailover(pool, triedIDs(tried)); ok {
		return e, true
	}
	if len(pool) > 0 {
		return pool[0], false
	}
	return t.Executor, false
}

// pickFailover is the first executor of an available pool that is not among tried. Decide, flow.failover and the flow
// view share it, so the executor a switch is offered on is the one it runs on.
func pickFailover(pool, tried []string) (string, bool) {
	for _, e := range pool {
		if !slices.Contains(tried, e) {
			return e, true
		}
	}
	return "", false
}

// switchExecutor applies flow.failover (§7.3): the turn in flight is closed (its run is stopped with it) and run again,
// with the same number, on the next executor of its role's pool it has not run on, in this step, so one turn stays in
// flight. It uses no turn budget and no transient retry. A turn that reported, settled or moved on since the command is
// left alone, as is a role with no executor left.
func (d *decider) switchExecutor(sig Signal) {
	st := d.st()
	t := st.Turn
	if t == nil || t.ID != sig.Ref || t.Gen < st.Gen || !d.playbook() {
		return
	}
	if f := d.in.Facts.Turn; f != nil && f.ID == t.ID && f.Result != nil {
		return // the result is in; its report signal decides
	}
	tried := append(slices.Clone(t.Tried), TriedEntry{Executor: t.Executor})
	next, fresh := d.failover(t, tried)
	if !fresh {
		return
	}
	d.closeTurn("failover")
	// Another executor's permission card decides the step's effects again before its turn starts (§7.2).
	if step, ok := d.step(); ok && d.effects(step, next) != effectsGo {
		return
	}
	d.startTurn(Turn{No: t.No, Gen: st.Gen, Step: t.Step, Executor: next, Role: t.Role, Runner: t.Runner, Retries: t.Retries,
		Supplement: t.Supplement, SupplementReason: t.SupplementReason, Tried: tried, Cause: CauseSwitched})
}

// answered continues per the owner's answer to the flow's question (A11).
func (d *decider) answered(sig Signal) {
	st := d.st()
	q := st.Asked
	if q == nil || d.preempted { // an answer read with this step was given to the question the violation replaced
		return
	}
	st.Asked = nil
	choice, text := sig.Detail["choice"], sig.Detail["text"]
	if q.Code == domain.AskFlowPlanChange {
		d.planChangeAnswered(q, choice, text, sig.Ev)
		return
	}
	d.newGen("answered")
	d.phase = domain.PhaseOpen
	if q.Origin != FromHandBack {
		st.Wait = nil // a turn starts next; an earlier wait is over
	}
	rec := Decided{Class: q.Class, Code: q.Code, Question: q.Question, Choice: choice, Text: text, Via: "owner", Permit: q.Permit}
	switch q.Origin {
	case FromDecision:
		st.Decided = append(st.Decided, rec)
	case FromPermit:
		granted := choice == "yes"
		st.Decided = append(st.Decided, rec)
		d.act(Action{Kind: ActPermitSet, Permit: q.Permit, Granted: granted})
		if d.settled == nil {
			d.settled = map[string]bool{}
		}
		d.settled[q.Permit] = true
		if granted {
			st.Permits = append(st.Permits, q.Permit)
		} else if d.playbook() && st.Turn == nil && d.declares(q.Class) { // an effect the step declared and the owner declined: the step's declined way
			d.declined()
		}
	case FromHandBack:
		d.handBackAnswer(q, choice, text)
	}
	if i := slices.IndexFunc(q.Waives, func(w Waive) bool { return w.Option == choice }); i >= 0 {
		d.waive(q.Waives[i], sig.Ev)
	}
}

// answeredHeld applies an answer to the flow's question while the owner holds the flow (A1): the answer decides as
// it would (a new generation, a permit settled, the flow ended), and the flow stays held, waiting, until the owner
// resumes it. Otherwise the answered flow would sit open with nothing to wake it.
func (d *decider) answeredHeld(sig Signal) {
	st := d.st()
	hold := st.Wait
	if st.Asked == nil || d.preempted {
		return
	}
	d.answered(sig)
	if !d.phase.Terminal() {
		st.Wait, d.phase = hold, domain.PhaseWaiting
	}
}

func (d *decider) handBackAnswer(q *Pending, choice, text string) {
	st := d.st()
	switch choice {
	case "end":
		if d.inFlight() {
			d.closeTurn("flow_ended")
		}
		st.Wait, st.Pending = nil, nil
		d.phase = domain.PhaseDropped
		d.act(Action{Kind: ActDrop, Reason: "owner_ended"})
		return
	case "more_turns":
		st.GrantedTurns += MoreTurns
		d.lift(q)
	case ChoiceMoreFixes: // the owner raises the fix budget the hand-back named; the step's turn proposes its fixes again
		d.raiseFixes(q.Params)
		st.Idle = 0
	case "replan": // the owner re-estimated: the note goes into the next brief and the step's rework count starts over
		st.Decided = append(st.Decided, Decided{Code: q.Code, Question: q.Question, Choice: choice, Text: text, Via: "owner"})
		st.Idle = 0
		d.goOn(q)
	case "change_executor": // the executor id is the answer's note (a hand-back allows free text, so a choice may carry it)
		if e := strings.TrimSpace(text); e != "" && !d.playbook() {
			d.s.Coordinator = e
		} else if e != "" { // a playbook flow: the current step's role is played by the new executor in this flow
			if step, ok := d.step(); ok && step.Role != "" {
				if d.s.RoleExecutor == nil {
					d.s.RoleExecutor = map[string]domain.ExecutorPool{}
				}
				d.s.RoleExecutor[d.s.ownKey(d.stepRole(step))] = domain.ExecutorPool{{e}}
			}
		}
		st.Idle = 0
		if q.Code == domain.AskFlowNotConverging {
			st.Fingerprints = nil
		}
		d.goOn(q) // the new executor gets turns to run, as "more turns" would
	case "continue", "retry", "accept", ChoiceWaive:
		st.Idle = 0
		if q.Code == domain.AskFlowNotConverging {
			st.Fingerprints = nil
		}
	case "wait_again":
		if w := st.Wait; w != nil && w.Until != nil {
			span := w.Until.Sub(w.Since)
			d.setWait(&WaitState{Kind: w.Kind, Since: d.in.Now, Until: at(d.in.Now.Add(span)), Children: w.Children, Mode: w.Mode, Fact: w.Fact})
			return
		}
	case "skip": // stop waiting: a wait step goes on as if what it waited for came
		if step, ok := d.step(); d.playbook() && ok && step.Kind() == packs.StepKindWait {
			st.Wait = nil
			d.move(d.s.Graph.Next(step.ID, "advance"))
			return
		}
	default: // free text: carried into the next turn as the owner's note, which goes on as a choice to go on would
		st.Decided = append(st.Decided, Decided{Code: q.Code, Question: q.Question, Text: text, Via: "owner"})
		if q.Code == domain.AskFlowIdle {
			st.Idle = 0
		}
		d.goOn(q)
	}
	st.Wait = nil
}

// goOn lifts the budget of a flow_budget_exhausted hand-back the owner goes on from without choosing "more turns" (a
// new executor or a note): N more turns when the turn limit is reached, whichever limit the hand-back named, and the
// named limit lifted. Otherwise budgetOK would hand the flow back again at once.
func (d *decider) goOn(q *Pending) {
	if q.Code != domain.AskFlowBudgetExhausted {
		return
	}
	if st, b := d.st(), d.s.Budget; b.MaxTurns > 0 && st.Turns >= b.MaxTurns+st.GrantedTurns {
		st.GrantedTurns += MoreTurns
	}
	d.lift(q)
}

// ChoiceMoreFixes is the answer to a fix-budget hand-back that raises the named budget (MoreFixes more fix units in all,
// or one more for the suspected unit), up to the kernel caps, as flow.budget would.
const (
	ChoiceMoreFixes = "more_fixes"
	MoreFixes       = 5
)

// raiseFixes applies ChoiceMoreFixes to the budget a fix-budget hand-back named (its params limit and max).
func (d *decider) raiseFixes(p map[string]string) {
	b := &d.s.Budget
	cur, _ := strconv.Atoi(p["max"])
	switch p["limit"] {
	case LimitFixes:
		b.MaxFixes = min(max(cur, b.MaxFixes)+MoreFixes, MaxFixesCap)
	case LimitFixesPerUnit:
		b.MaxFixesPerUnit = min(max(cur, b.fixesPerUnitMax())+1, MaxFixesPerUnitCap)
	}
}

// fixesRaisable reports whether the fix budget a hand-back named is still below its kernel cap.
func fixesRaisable(p map[string]string) bool {
	cur, _ := strconv.Atoi(p["max"])
	switch p["limit"] {
	case LimitFixes:
		return cur < MaxFixesCap
	case LimitFixesPerUnit:
		return cur < MaxFixesPerUnitCap
	}
	return false
}

// lift lifts the exhausted limits of a flow_budget_exhausted hand-back the owner chose to go on from: the named step's
// rework count starts over, and so does every limit exceeded now besides the one the hand-back named (budgetOK checks
// them in turn, so the turn limit may hide an exceeded rework count or a passed deadline): the current step's rework
// count, a passed deadline (the turn budget still bounds the flow). Otherwise budgetOK would hand the flow back again
// at once for the next limit.
func (d *decider) lift(q *Pending) {
	if q.Code != domain.AskFlowBudgetExhausted {
		return
	}
	st, b := d.st(), &d.s.Budget
	if q.Params["limit"] == "again" {
		st.Again[q.Params["step"]] = 0
	}
	if b.MaxAgain > 0 && st.Again[st.Step] > b.MaxAgain {
		st.Again[st.Step] = 0
	}
	if b.Deadline != nil && !d.in.Now.Before(*b.Deadline) {
		b.Deadline = nil
	}
}

// ---- C: the wake guarantee ----

func (d *decider) guarantee() {
	st := d.st()
	if d.paused() || d.phase == domain.PhaseReview {
		return
	}
	d.askPlanChange()
	// C5: permits asked during the turn become the flow's question once the turn is over; one question at a time.
	if !d.inFlight() {
		for _, p := range d.in.Facts.AskedPermits {
			if !d.pendingPermit(p.ID) && !d.settled[p.ID] {
				st.Pending = append(st.Pending, Pending{Origin: FromPermit, Code: domain.AskFlowDecision, Class: p.Effect, Permit: p.ID,
					Question: domain.T("要做这件对外的事吗：", "Do this outward effect: ") + string(p.Effect) + " " + p.Subject,
					Options:  []domain.AskOption{{ID: "yes", Label: domain.T("做", "Do it")}, {ID: "no", Label: domain.T("不做", "Do not")}},
					Params:   map[string]string{"class": string(p.Effect), "subject": p.Subject, "version": p.Version}})
			}
		}
		// A playbook flow first walks to the step the question holds it at (gates decided on this generation's facts, a
		// turn step stopping at its asked effect, no turn started while a question waits), so that step is what the
		// state records and the answer, which starts a new generation, goes on from it instead of deciding the gates again.
		if d.playbook() && d.phase == domain.PhaseOpen && st.Asked == nil && len(st.Pending) > 0 {
			d.enter()
		}
		if st.Asked == nil && len(st.Pending) > 0 && (d.phase == domain.PhaseOpen || d.phase == domain.PhaseWaiting) {
			next := st.Pending[0]
			st.Pending = st.Pending[1:]
			if len(st.Pending) == 0 {
				st.Pending = nil
			}
			d.putAsk(next)
			return
		}
	}
	switch d.phase {
	case domain.PhaseOpen:
		// The owner answered the flow's question (the item left needs_input) but the answer is not read yet: the
		// answer's signal decides what comes next (wait again, a denied permit, ...), never a turn of the old generation.
		if st.Asked != nil {
			return
		}
		if d.playbook() {
			d.enter()
			return
		}
		if !d.inFlight() && d.budgetOK() {
			d.startTurn(Turn{Gen: st.Gen, Step: st.Step, Executor: d.s.Coordinator})
		}
	case domain.PhaseWaiting: // C4: a wait the kernel does not govern always has its timer
		if w := st.Wait; d.playbook() && w != nil {
			switch w.Kind {
			case WaitUnits:
				if step, ok := d.step(); ok && step.ID == w.Ref {
					d.expand(step)
				}
			case WaitTrain:
				d.checkTrain()
			case WaitMaterial:
				d.checkMaterial()
			case WaitUpstream:
				d.checkUpstream()
			}
			if d.phase != domain.PhaseWaiting {
				d.guarantee()
				return
			}
		}
		if w := st.Wait; w != nil && w.Until != nil && !d.acted(ActWait) {
			if t := d.in.Facts.TimerAt; t == nil || !t.Equal(*w.Until) {
				d.act(Action{Kind: ActWait, Reason: w.Kind})
			}
		}
	}
}

func (d *decider) acted(k ActionKind) bool {
	return slices.ContainsFunc(d.acts, func(a Action) bool { return a.Kind == k })
}

func (d *decider) pendingPermit(id string) bool {
	st := d.st()
	if st.Asked != nil && st.Asked.Permit == id {
		return true
	}
	return slices.ContainsFunc(st.Pending, func(p Pending) bool { return p.Permit == id })
}

// budgetOK is C2: before a new turn, the budgets and the chain depth.
func (d *decider) budgetOK() bool {
	st, b := d.st(), d.s.Budget
	switch {
	case b.MaxTurns > 0 && st.Turns >= b.MaxTurns+st.GrantedTurns:
		d.handBack(domain.AskFlowBudgetExhausted, map[string]string{"limit": "turns", "turns": strconv.Itoa(st.Turns)})
	case b.Deadline != nil && !d.in.Now.Before(*b.Deadline):
		d.handBack(domain.AskFlowBudgetExhausted, map[string]string{"limit": "deadline"})
	case b.MaxAgain > 0 && st.Again[st.Step] > b.MaxAgain:
		d.handBack(domain.AskFlowBudgetExhausted, againParams(st.Step, st.Again[st.Step], b.MaxAgain))
	case b.MaxIdle > 0 && st.Idle >= b.MaxIdle:
		d.handBack(domain.AskFlowIdle, map[string]string{"idle": strconv.Itoa(st.Idle)})
	case d.in.Facts.ChainOver:
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": domain.ReasonChainDepthExceeded})
	default:
		return true
	}
	return false
}

func (d *decider) startTurn(t Turn) {
	if d.separated(t.Role, t.Executor) {
		return
	}
	st := d.st()
	if !t.Supplement && t.Retries == 0 && len(t.Tried) == 0 { // a turn run again on another executor is the same turn
		st.Turns++
	}
	if t.No == 0 {
		t.No = st.Turns
	}
	if t.Handles == nil { // an increment turn names the parked reports not handled yet (G2)
		t.Handles = d.unhandled()
	}
	st.Turn, st.Wait = &t, nil
	d.phase = domain.PhaseOpen
	tc := t
	d.act(Action{Kind: ActStartTurn, Turn: &tc})
}

// handBack hands the flow back to the owner with a kernel code (§6.2 of the W29 design); only flow_violation is
// person-only (Decision 159). waives adds the option ChoiceWaive (handBackUnchanged).
func (d *decider) handBack(code domain.AskCode, params map[string]string, waives ...Waive) {
	if d.playbook() { // runner: how the current step's turn runs, so "change the executor" offers who can take it
		if step, ok := d.step(); ok && step.Kind() == packs.StepKindTurn {
			params["runner"] = runnerOf(d.s.Graph, step, d.stepRole(step))
		}
	}
	p := handBackPending(code, params)
	if len(waives) > 0 {
		p.Waives = waives
		p.Options = slices.Insert(p.Options, 1, domain.AskOption{ID: ChoiceWaive, Label: domain.T("接受这些问题，按通过继续", "Accept these blockers and go on as passed")})
	}
	d.ask(p)
}

func handBackPending(code domain.AskCode, params map[string]string) Pending {
	return Pending{Origin: FromHandBack, Code: code, Question: handBackQuestion(code, params), Options: handBackOptions(code, params), FreeText: true, Params: params}
}

// ask puts a question on the flow, or queues it behind the one already asked (C5).
func (d *decider) ask(p Pending) {
	st := d.st()
	if st.Asked != nil || d.inFlight() {
		st.Pending = append(st.Pending, p)
		return
	}
	d.putAsk(p)
}

func (d *decider) putAsk(p Pending) {
	st := d.st()
	st.Asked = &p
	d.phase = domain.PhaseNeedsInput
	kind := ActAsk
	if p.Origin == FromHandBack {
		kind = ActHandBack
	}
	pp := p
	d.act(Action{Kind: kind, Ask: &pp})
}

func handBackQuestion(code domain.AskCode, params map[string]string) string {
	switch code {
	case domain.AskFlowBudgetExhausted:
		if l := params["limit"]; l == LimitFixes || l == LimitFixesPerUnit {
			return domain.T("修复单元的预算用完了：追加修复预算后重试，再试一回合（提出更少的修复单元），或结束这个流程。",
				"The fix budget is used up: raise it and try again, try another turn (proposing fewer fix units), or end the flow.")
		}
		if params["limit"] == "again" {
			return domain.T("这一步的返工次数用完了。同一步反复返工多半是计划或拆分有问题：重估方案或拆小改动，还是再给几回合？",
				"The rework limit of this step is used up. Repeated rework usually means the plan or the split is wrong: re-plan or split the change smaller, or grant more turns?")
		}
		return domain.T("这个流程的预算用完了，怎么继续？", "This flow used up its budget. How should it go on?")
	case domain.AskFlowIdle:
		if params["reason"] == ReasonUnchanged {
			return domain.T("计划没有新改动，这一步又被同样退回了，怎么办？", "The plan has not changed and this step sent the work back again. What now?")
		}
		return domain.T("这个流程连续几回合没有进展，怎么办？", "This flow made no progress for several turns. What now?")
	case domain.AskFlowNotConverging:
		return domain.T("同一个问题修过又出现了，怎么办？", "The same blocker came back after it was fixed. What now?")
	case domain.AskFlowWaitTimeout:
		return domain.T("等的东西过了时限还没到，怎么办？", "What the flow was waiting for did not arrive in time. What now?")
	case domain.AskFlowNoReport:
		return domain.T("回合结束了但没有交结果，怎么办？", "A turn ended without a result. What now?")
	case domain.AskFlowRunFailed:
		return domain.T("回合的运行失败了，怎么办？", "A turn's run failed. What now?")
	case domain.AskFlowViolation:
		return domain.T("有一件对外的事没有许可就发生了，流程已暂停。", "An outward effect happened without a permit; the flow is paused.")
	}
	return domain.T("流程的这一步做不下去，怎么办？", "This flow cannot go on with this step. What now?")
}

func handBackOptions(code domain.AskCode, params map[string]string) []domain.AskOption {
	end := domain.AskOption{ID: "end", Label: domain.T("结束这个流程", "End the flow"), Next: domain.PhaseDropped}
	change := domain.AskOption{ID: "change_executor", Label: domain.T("换执行者（在说明里写执行者 id）", "Change the executor (write its id as text)")}
	switch code {
	case domain.AskFlowBudgetExhausted:
		if l := params["limit"]; l == LimitFixes || l == LimitFixesPerUnit {
			if fixesRaisable(params) {
				return []domain.AskOption{{ID: ChoiceMoreFixes, Label: domain.T("追加修复预算并重试", "Raise the fix budget and try again")},
					{ID: "retry", Label: domain.T("再试一回合", "Try another turn")}, change, end}
			}
			break // at the kernel cap: another turn must propose fewer fix units
		}
		if params["limit"] == "again" {
			return []domain.AskOption{{ID: "replan", Label: domain.T("重估方案或拆小改动（在说明里写新的做法）", "Re-plan or split the change smaller (write the new approach as text)")},
				{ID: "more_turns", Label: domain.T("再给 5 回合", "Grant 5 more turns")}, change, end}
		}
		return []domain.AskOption{{ID: "more_turns", Label: domain.T("再给 5 回合", "Grant 5 more turns")}, change, end}
	case domain.AskFlowIdle:
		return []domain.AskOption{{ID: "continue", Label: domain.T("继续", "Go on")}, change, end}
	case domain.AskFlowNotConverging:
		return []domain.AskOption{{ID: "continue", Label: domain.T("继续修", "Keep fixing")}, change, end}
	case domain.AskFlowWaitTimeout:
		return []domain.AskOption{{ID: "wait_again", Label: domain.T("再等同样长", "Wait as long again")},
			{ID: "skip", Label: domain.T("不等了，接着做", "Stop waiting and go on")}, end}
	case domain.AskFlowViolation:
		return []domain.AskOption{{ID: "accept", Label: domain.T("认可这件事，继续", "Accept it and go on")}, end}
	}
	return []domain.AskOption{{ID: "retry", Label: domain.T("再试一回合", "Try another turn")}, change, end}
}
