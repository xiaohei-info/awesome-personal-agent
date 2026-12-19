package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// batch is how many live events Sync reads at a time.
const batch = 500

// Sync reads the live event log after the flow engine's cursor, maps events to (flow, signal), folds the signals of
// one flow in one batch into one step, then moves the cursor (§2.3, §4.3 of the W29 design). Steps are idempotent, so a
// replay after a crash between a step and the cursor changes nothing. A step that fails is reported and left to the
// maintenance scan; the cursor still moves, so one bad flow does not hold up the others.
func (s *Service) Sync(ctx context.Context) error {
	s.syncMu.lock()
	defer s.syncMu.unlock()
	return s.sync(ctx)
}

// sync is Sync with the lock held.
func (s *Service) sync(ctx context.Context) error {
	for {
		var (
			order  []string
			sigs   = map[string][]Signal{}
			trains []string
			last   int64
			n      int
		)
		if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
			after, err := cursor(tx)
			if err != nil {
				return err
			}
			es, err := eventlog.ReadLive(tx, after, batch)
			if err != nil {
				return err
			}
			n = len(es)
			memo := map[string]string{} // child → governing flow, once per batch
			for _, en := range es {
				last = en.Event.Seq
				if en.Tombstone {
					continue
				}
				if p := trainFired(en.Event); p != "" {
					if !slices.Contains(trains, p) {
						trains = append(trains, p)
					}
					continue
				}
				targets, err := s.signals(tx, en.Event, memo)
				if err != nil {
					return err
				}
				for _, tg := range targets {
					if _, seen := sigs[tg.flow]; !seen {
						order = append(order, tg.flow)
					}
					sigs[tg.flow] = append(sigs[tg.flow], tg.sig)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		for _, f := range order {
			if err := s.Step(ctx, f, sigs[f]); err != nil && ctx.Err() == nil {
				s.fail(err)
			}
		}
		for _, p := range trains {
			if err := s.Train(ctx, p, true); err != nil && ctx.Err() == nil {
				s.fail(err)
			}
		}
		if err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO flow_cursor (id, seq) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET seq = excluded.seq`, last)
			return err
		}); err != nil {
			return err
		}
		// Steps write events of their own (a started unit or release, a flow that ended under its parent or its train):
		// read on until the log is caught up, so a cascade is decided in one Sync.
	}
}

func cursor(tx *store.Tx) (int64, error) {
	var seq int64
	r, err := tx.Query(`SELECT seq FROM flow_cursor WHERE id = 1`)
	if err != nil {
		return 0, err
	}
	if r.Next() {
		if err := r.Scan(&seq); err != nil {
			r.Close()
			return 0, err
		}
	}
	if err := r.Close(); err != nil {
		return 0, err
	}
	head, err := eventlog.Head(tx)
	if err != nil {
		return 0, err
	}
	if seq > head { // the ledger was restored to an earlier state: start over rather than miss signals
		return 0, nil
	}
	return seq, nil
}

type target struct {
	flow string
	sig  Signal
}

// signals maps one live event to the flow signals it carries (§4.3 of the W29 design): the event's own flow, flows
// waiting on a material revision (SigMaterial), and, when a flow item ends, its parent flow (a unit subflow's outcome,
// SigSubflow) and the members a release carried (SigTrain). Defect feedback (G2) adds three: a unit parking on an
// upstream defect wakes its flow (SigSubflow); a revision that handled parked reports wakes those units, and a unit
// that ends wakes the units parked directly below it (SigUpstream).
func (s *Service) signals(tx *store.Tx, e domain.Event, memo map[string]string) ([]target, error) {
	var out []target
	flow, sig, ok, err := s.signal(tx, e, memo)
	if err != nil {
		return nil, err
	}
	if ok {
		out = append(out, target{flow, sig})
	}
	switch e.Type {
	case domain.EvMaterialRevised, materials.EvRevisionRejected, domain.EvMaterialRevisionProposed:
		flows, err := items.RelatedFrom(tx, e.Object, domain.RelOutput)
		if err != nil {
			return nil, err
		}
		for _, fid := range flows {
			it, err := items.Get(tx, fid)
			if err != nil {
				if notFound(err) {
					continue
				}
				return nil, err
			}
			sp, ok := specOf(it)
			if !ok || !items.ActiveFlow(it) || sp.State.Wait == nil || sp.State.Wait.Kind != WaitMaterial {
				continue
			}
			if slices.ContainsFunc(sp.State.Wait.Materials, func(m MaterialWait) bool { return m.Material == e.Object }) {
				out = append(out, target{fid, Signal{Kind: SigMaterial, Ref: e.Object, Ev: e.Seq}})
			}
		}
		return out, nil
	case domain.EvFlowWaiting:
		var p struct {
			Wait WaitState `json:"wait"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.Wait.Kind == WaitUpstream && p.Wait.Ref != "" {
			out = append(out, target{p.Wait.Ref, Signal{Kind: SigSubflow, Ref: e.Object, Ev: e.Seq}})
		}
		return out, nil
	case domain.EvFlowPlanAmended:
		var p struct {
			Handled []string `json:"handled"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		for _, u := range p.Handled {
			out = append(out, target{u, Signal{Kind: SigUpstream, Ref: e.Object, Ev: e.Seq}})
		}
		return out, nil
	case domain.EvItemPhaseChanged, domain.EvItemUpdated, domain.EvDecisionResolved:
	default:
		return out, nil
	}
	if !items.Ended(e) {
		return out, nil
	}
	it, err := items.Get(tx, e.Object)
	if err != nil {
		return out, ignoreNotFound(err)
	}
	if it.Kind == domain.KindFlowUnit { // started or not: the units parked directly below it may wake
		down, err := items.RelatedTo(tx, it.ID, domain.RelBlocks)
		if err != nil {
			return nil, err
		}
		for _, id := range down {
			di, err := items.Get(tx, id)
			if err != nil && !notFound(err) {
				return nil, err
			}
			if err == nil && parkedOn(di) != nil {
				out = append(out, target{id, Signal{Kind: SigUpstream, Ref: it.ID, Ev: e.Seq}})
			}
		}
	}
	sp, isFlow := specOf(it)
	if !isFlow {
		return out, nil
	}
	if sp.ParentFlow != "" {
		out = append(out, target{sp.ParentFlow, Signal{Kind: SigSubflow, Ref: it.ID, Ev: e.Seq}})
	}
	if sp.Train != nil {
		for _, m := range sp.Train.Members {
			out = append(out, target{m, Signal{Kind: SigTrain, Ref: it.ID, Ev: e.Seq, Detail: map[string]string{"phase": string(it.Phase)}}})
		}
	}
	return out, nil
}

// trainFired is the project whose release train timer fired (flow.timer_fired on the project), else "".
func trainFired(e domain.Event) string {
	if e.Type != domain.EvFlowTimerFired {
		return ""
	}
	var p struct {
		Train string `json:"train"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	return p.Train
}

// Train recomputes a project's release train as the flow engine: fired when its timer fired, not when the maintenance
// scan recomputes it.
func (s *Service) Train(ctx context.Context, project string, fired bool) error {
	b, err := json.Marshal(trainIn{Project: project, Fired: fired})
	if err != nil {
		return err
	}
	_, err = s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "flow.train", Input: b, Owner: s.o.Owner})
	return err
}

// signal maps one live event to a flow signal (§4.3 of the W29 design).
func (s *Service) signal(tx *store.Tx, e domain.Event, memo map[string]string) (flow string, sig Signal, ok bool, err error) {
	sig = Signal{Ev: e.Seq}
	payload := map[string]json.RawMessage{}
	_ = json.Unmarshal(e.Payload, &payload)
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(payload[k], &v)
		return v
	}
	switch e.Type {
	case domain.EvFlowStarted:
		sig.Kind = SigStart
		return e.Object, sig, true, nil
	case domain.EvFlowMigrated: // a migrated goal: the guarantee starts its first turn or keeps its wait
		sig.Kind = SigScan
		return e.Object, sig, true, nil
	case domain.EvFlowTurnReported:
		sig.Kind, sig.Ref = SigReported, str("turn")
		return e.Object, sig, true, nil
	case domain.EvFlowTurnEnded:
		sig.Kind, sig.Ref = SigTurnEnded, str("turn")
		return e.Object, sig, true, nil
	case domain.EvFlowTimerFired:
		sig.Kind, sig.Detail = SigTimer, map[string]string{"until": str("until")}
		return e.Object, sig, true, nil
	case domain.EvFlowPaused, domain.EvFlowResumed, domain.EvFlowStopped:
		if e.Actor.Principal == Principal {
			return "", sig, false, nil // the engine's own record of a hold it applied
		}
		sig.Kind, sig.Detail = SigControl, map[string]string{"op": str("op")}
		return e.Object, sig, true, nil
	case domain.EvFlowUpdated:
		sig.Kind, sig.Ref, sig.Detail = SigOwnerEdit, str("turn"), map[string]string{"field": str("field")}
		return e.Object, sig, true, nil
	case domain.EvFlowPlanAmended: // flow.amend applied a revision: the expand step starts what is ready now
		if e.Actor.Principal == Principal {
			return "", sig, false, nil // the engine's own revision, applied in its step
		}
		sig.Kind = SigScan
		return e.Object, sig, true, nil
	case domain.EvRunFinished, domain.EvRunStopped:
		it, err := items.Get(tx, e.Object)
		if err != nil || it.Kind != domain.KindFlowTurn {
			return "", sig, false, ignoreNotFound(err)
		}
		ts, _, _ := turnOf(it)
		detail := map[string]string{"outcome": outcomeOf(e)}
		if ra := retryAfterOf(e); ra != "" {
			detail["retry_after"] = ra
		}
		if reason := runErrorOf(e); reason != "" {
			detail["error"] = reason
		}
		sig.Kind, sig.Ref, sig.Detail = SigRunEnded, it.ID, detail
		return ts.Flow, sig, ts.Flow != "", nil
	case domain.EvDelegationReported:
		var p struct {
			Report delegation.Report `json:"report"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		if p.Report.Outcome != delegation.OutcomeDone && p.Report.Outcome != delegation.OutcomeBlocked {
			return "", sig, false, nil
		}
		return s.child(tx, e.Object, sig, memo)
	case domain.EvItemPhaseChanged, domain.EvDecisionResolved, domain.EvItemUpdated:
		if e.Type == domain.EvDecisionResolved {
			return s.answered(tx, e, sig)
		}
		if !items.Ended(e) {
			return "", sig, false, nil
		}
		it, err := items.Get(tx, e.Object)
		if err != nil {
			return "", sig, false, ignoreNotFound(err)
		}
		switch {
		case it.Kind == domain.KindDelegation:
			return s.child(tx, it.ID, sig, memo)
		case items.IsFlow(it) && e.Actor.Principal != Principal: // ended by the owner or an answer: nothing may stay in flight
			sig.Kind = SigScan
			return it.ID, sig, true, nil
		}
		return "", sig, false, nil
	case "followmsg.attached":
		return s.fact(tx, e, str("message"), sig)
	}
	return "", sig, false, nil
}

func ignoreNotFound(err error) error {
	if notFound(err) {
		return nil
	}
	return err
}

// child maps a child task's end to the nearest active flow up its parent chain (§5.2).
func (s *Service) child(tx *store.Tx, child string, sig Signal, memo map[string]string) (string, Signal, bool, error) {
	flow, cached := memo[child]
	if !cached {
		up, ok, err := items.ParentOf(tx, child)
		if err != nil || !ok {
			return "", sig, false, err
		}
		if flow, _, err = items.ActiveFlowAncestor(tx, up); err != nil {
			return "", sig, false, err
		}
		memo[child] = flow
	}
	sig.Kind, sig.Ref = SigChild, child
	return flow, sig, flow != "", nil
}

// answered maps an answer on a flow's question to SigAnswered.
func (s *Service) answered(tx *store.Tx, e domain.Event, sig Signal) (string, Signal, bool, error) {
	it, err := items.Get(tx, e.Object)
	if err != nil || !items.IsFlow(it) || it.Ask == nil || it.Ask.Resolution == nil {
		return "", sig, false, ignoreNotFound(err)
	}
	return it.ID, answerSignal(it.Ask.Resolution, sig), true, nil
}

// answerSignal is SigAnswered carrying an answer on the flow's question.
func answerSignal(r *domain.Resolution, sig Signal) Signal {
	sig.Kind, sig.Detail = SigAnswered, map[string]string{"choice": r.Choice, "text": r.Text}
	return sig
}

// fact maps a source event attached to a flow item to SigFact.
func (s *Service) fact(tx *store.Tx, e domain.Event, message string, sig Signal) (string, Signal, bool, error) {
	it, err := items.Get(tx, e.Object)
	if err != nil || !items.ActiveFlow(it) {
		return "", sig, false, ignoreNotFound(err)
	}
	ev, err := runner.Event(tx, message)
	if err != nil {
		return "", sig, false, ignoreNotFound(err)
	}
	keys, err := items.Correlations(tx, it.ID)
	if err != nil {
		return "", sig, false, err
	}
	sig.Kind, sig.Ref, sig.Detail = SigFact, ev.ID, factDetail(ev, keys)
	key := sig.Detail["key"]
	if ev.Type == "pr.merged" { // the source fact check (§7.2): only a merge by the owner's account is checked
		owner := s.o.OwnerOf != nil && s.o.OwnerOf(tx, ev)
		outcome, p, err := decisions.CheckFact(tx, it.ID, decisions.MergeFact{Subject: key, Version: ev.Version, ByOwner: owner}, s.o.Now())
		if err != nil {
			return "", sig, false, err
		}
		if outcome != decisions.FactRecorded {
			sig.Detail["owner_merge"], sig.Detail["permit"] = "1", p
		}
	}
	return it.ID, sig, true, nil
}

// factDetail is the detail of a fact signal for source event ev on a flow with subject keys keys: its type, the subject
// key it matched and, on a match, the subject's version and the source's measure of its change.
func factDetail(ev domain.SourceEvent, keys []items.Correlation) map[string]string {
	key := ""
	for _, k := range ev.CorrelationKeys {
		if slices.ContainsFunc(keys, func(c items.Correlation) bool { return c.Key == k }) {
			key = k
			break
		}
	}
	d := map[string]string{"type": ev.Type, "key": key}
	if key == "" {
		return d
	}
	if ev.Version != "" { // a version of the flow's own subject: a new one starts a new generation (A4)
		d["subject_version"] = ev.Version
	}
	for _, m := range changeMetrics { // the size of the subject's change as the source measured it (gate small_change)
		if v, ok := ev.Metrics[m]; ok {
			d[metricPrefix+m] = strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return d
}

// seedFacts records on a flow about to start the source events it already holds (§9.4): the events attached to or
// proposed under the item, and the source event it came from (then: start_flow settles that one as attached after the
// flow starts). No followmsg.attached carries them to the flow, so without this the first version and measure of the
// subject would be missed.
// Like a fact signal without a step: the latest version of the subject, its measure and, on a playbook, the fact types
// seen; no generation starts, the flow has none before. A later attachment of the same event changes nothing.
func seedFacts(tx *store.Tx, it domain.Item, subjects []string, sp *Spec) error {
	keys, err := items.Correlations(tx, it.ID)
	if err != nil {
		return err
	}
	for _, k := range subjects {
		keys = append(keys, items.Correlation{Key: strings.TrimSpace(k)})
	}
	var also []string
	if o := it.Origin; o != nil && strings.HasPrefix(o.Source, "source:") && o.Ref != "" {
		also = []string{o.Ref}
	}
	evs, err := runner.Held(tx, it.ID, also)
	if err != nil {
		return err
	}
	st, playbook := &sp.State, sp.Driver == DriverPlaybook
	for _, ev := range evs {
		d := factDetail(ev, keys)
		if v := d["subject_version"]; v != "" && v != st.Subject {
			st.Subject, st.Source = v, nil
		}
		if !playbook {
			continue
		}
		if typ := d["type"]; typ != "" && !slices.Contains(st.Seen, typ) {
			st.Seen = append(st.Seen, typ)
		}
		if c := sourceChange(d); c != nil {
			st.Source = c
		}
	}
	return nil
}

// outcomeOf classifies a turn run's settlement (A7): transient faults are retried, environment faults are not.
func outcomeOf(e domain.Event) string {
	if e.Type == domain.EvRunStopped {
		return OutcomeStopped
	}
	var p struct {
		State string        `json:"state"`
		Fault *domain.Fault `json:"fault"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	switch p.State {
	case "succeeded", "":
		return OutcomeExited
	case string(domain.RunTimeout):
		return OutcomeTimeout
	case string(domain.RunStopped):
		return OutcomeStopped
	}
	if p.Fault != nil && p.Fault.Code == domain.FaultCapacity {
		return OutcomeCapacity
	}
	if p.Fault != nil && transient[p.Fault.Code] {
		return OutcomeTransient
	}
	if p.Fault == nil { // a run that ended without its result and no fault: a supplementary turn decides
		return OutcomeExited
	}
	return OutcomeFailed
}

// retryAfterOf extracts the optional RFC3339 reset time carried by a capacity fault on run.finished (G5).
func retryAfterOf(e domain.Event) string {
	if e.Type == domain.EvRunStopped {
		return ""
	}
	var p struct {
		Fault *domain.Fault `json:"fault"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.Fault == nil || p.Fault.Code != domain.FaultCapacity {
		return ""
	}
	return p.Fault.Params["retry_after"]
}

// runErrorOf extracts the failure or refusal detail recorded on run.finished (e.g. why flow.report refused a result).
func runErrorOf(e domain.Event) string {
	if e.Type == domain.EvRunStopped {
		return ""
	}
	var p struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(e.Payload, &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.Error)
}

// transient are run faults worth another try: the run started and then exited non-zero, was killed, lost or cut off.
// Faults of the environment (could not start, not executable, not found) fail again until someone fixes them.
var transient = map[domain.RunFaultCode]bool{domain.FaultExitNonzero: true, domain.FaultKilled: true, domain.FaultLost: true,
	domain.FaultInterrupted: true, domain.FaultUnreachable: true}

// ---- timer ----

// Owns reports whether c is a flow's wait timer or a project's release train timer.
func Owns(c clock.Command) bool {
	for _, p := range []string{TimerPrefix, TrainPrefix} {
		if len(c.TimerID) > len(p) && c.TimerID[:len(p)] == p {
			return true
		}
	}
	return false
}

// HandleTimer fires a flow's wait timer inside the clock's transaction: it only appends flow.timer_fired with the time
// it was set for; the next Sync decides (a timer of an earlier wait is stale there and ignored). A release train timer
// appends flow.timer_fired on the project; the next Sync recomputes the train.
func HandleTimer(tx *store.Tx, c clock.Command) error {
	if len(c.TimerID) > len(TrainPrefix) && c.TimerID[:len(TrainPrefix)] == TrainPrefix {
		b, _ := json.Marshal(map[string]string{"train": c.Target, "until": c.Due.UTC().Format(time.RFC3339Nano)})
		_, err := eventlog.Append(tx, domain.Event{Type: domain.EvFlowTimerFired, Object: c.Target, Actor: system.Actor, Reason: "release train timer",
			Payload: b, At: c.Due})
		return err
	}
	it, err := items.Get(tx, c.Target)
	if notFound(err) || (err == nil && !items.ActiveFlow(it)) {
		return nil
	}
	if err != nil {
		return err
	}
	depth, err := items.ChainDepth(tx, it.ID)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]string{"until": c.Due.UTC().Format(time.RFC3339Nano)})
	_, err = eventlog.Append(tx, domain.Event{Type: domain.EvFlowTimerFired, Object: it.ID, Actor: system.Actor, Reason: "flow timer " + strconv.Quote(c.TimerID),
		Payload: b, ChainDepth: depth, At: c.Due})
	return err
}
