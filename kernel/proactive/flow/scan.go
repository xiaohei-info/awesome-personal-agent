package flow

import (
	"context"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Guarantee reports whether an unfinished flow has its one wake guarantee (§6.14 item 24): an open flow has its turn in
// flight (the turn item open and its run queued or running), or its question's answer not yet read by Sync; a waiting flow has its timer no later than the wait's
// limit, or is held by the owner; a needs_input flow has an unanswered question; a review flow waits on the owner. The
// maintenance scan and the health view use this one function.
func Guarantee(tx *store.Tx, it domain.Item) (bool, error) {
	sp, ok := specOf(it)
	if !ok || it.Phase.Terminal() {
		return true, nil
	}
	st := sp.State
	// A revision waiting for the owner whose question the step that took it did not put (it failed): a step asks it.
	if (it.Phase == domain.PhaseOpen || it.Phase == domain.PhaseWaiting && (st.Wait == nil || st.Wait.Kind != WaitHold)) && planChangeUnasked(st) {
		return false, nil
	}
	switch it.Phase {
	case domain.PhaseOpen:
		if st.Asked != nil { // answered, the answer not applied: its decision.resolved wakes the engine while Sync has not read it
			if it.Ask == nil || it.Ask.Resolution == nil {
				return false, nil
			}
			return answerUnread(tx, it.ID)
		}
		if st.Turn == nil || st.Turn.ID == "" {
			return false, nil
		}
		t, err := items.Get(tx, st.Turn.ID)
		if err != nil {
			return false, ignoreNotFound(err)
		}
		if t.Phase != domain.PhaseOpen {
			return false, nil
		}
		return proc.InFlight(tx, t.ID)
	case domain.PhaseWaiting:
		w := st.Wait
		switch {
		case w == nil:
			return false, nil
		case w.Kind == WaitHold:
			return true, nil
		case w.Kind == WaitUnits:
			return unitsGuaranteed(tx, it.ID, st)
		case w.Kind == WaitTrain:
			return trainGuaranteed(tx, it.Project, w.Ref)
		case w.Kind == WaitMaterial:
			return materialGuaranteed(tx, w)
		case w.Kind == WaitUpstream:
			return upstreamGuaranteed(tx, it.ID, w)
		case w.Until == nil:
			return false, nil
		}
		tm, ok, err := clock.Get(tx, TimerID(it.ID))
		if err != nil || !ok {
			return false, err
		}
		return !tm.At.After(*w.Until), nil
	case domain.PhaseNeedsInput:
		return it.Ask != nil && it.Ask.Resolution == nil, nil
	case domain.PhaseReview:
		return true, nil
	}
	return false, nil
}

// unitsGuaranteed: a flow waiting on units has at least one running unit that is not parked, every such unit's subflow
// is still active (each has its own wake guarantee) and no unit is parked on a report the flow has not handled (the flow
// owes it an increment turn, G2); a unit that ended but is not yet read wakes the flow at the next step. A subflow step
// waits on its child flow the same way.
func unitsGuaranteed(tx *store.Tx, flow string, st State) (bool, error) {
	if w := st.Wait; len(w.Children) > 0 {
		c, err := items.Get(tx, w.Children[0])
		if err != nil {
			return false, ignoreNotFound(err)
		}
		return items.ActiveFlow(c), nil
	}
	us, err := items.UnitsOf(tx, flow)
	if err != nil {
		return false, err
	}
	active := 0
	for _, u := range us {
		spec, ok := unitSpecOf(u)
		if !ok {
			continue
		}
		state, parked := unitState(u, spec)
		if w := parkedOn(u); parked && w != nil && (st.Plan == nil || st.Plan.Handled[w.Report] == 0) {
			return false, nil
		}
		if state != UnitRunning || parked {
			continue
		}
		if !items.ActiveFlow(u) {
			return false, nil
		}
		active++
	}
	return active > 0, nil
}

// upstreamGuaranteed: a unit parked on an upstream defect (G2) is woken by its flow, active, while the flow has not
// handled its report (the flow's own guarantee covers the increment turn), then by the end of a unit it directly depends
// on that has not ended. Once both hold it wakes at its next step: without one, the scan steps it.
func upstreamGuaranteed(tx *store.Tx, unit string, w *WaitState) (bool, error) {
	p, err := items.Get(tx, w.Ref)
	if err != nil || !items.ActiveFlow(p) {
		return false, ignoreNotFound(err)
	}
	if psp, _ := specOf(p); psp.State.Plan == nil || psp.State.Plan.Handled[w.Report] == 0 {
		return true, nil
	}
	ups, err := items.RelatedFrom(tx, unit, domain.RelBlocks)
	if err != nil {
		return false, err
	}
	for _, id := range ups {
		u, err := items.Get(tx, id)
		if err != nil && !notFound(err) {
			return false, err
		}
		if err == nil && !u.Phase.Terminal() {
			return true, nil
		}
	}
	return false, nil
}

// trainGuaranteed: a member riding a release is woken by the release (an active flow with its own guarantee); a member
// at the station by the project's train timer, or by the release in progress when it ends.
func trainGuaranteed(tx *store.Tx, project, ref string) (bool, error) {
	if ref != "" {
		r, err := items.Get(tx, ref)
		if err != nil {
			return false, ignoreNotFound(err)
		}
		return items.ActiveFlow(r), nil
	}
	if project == "" {
		return false, nil
	}
	if _, ok, err := clock.Get(tx, TrainTimerID(project)); err != nil || ok {
		return ok, err
	}
	t, err := readTrain(tx, project)
	return t.release != "", err
}

// answerUnread reports whether the flow's newest decision.resolved is past the engine's cursor, so Sync still reads it.
// Once Sync has read it, an answer still not applied (its step failed and the cursor moved on) is the scan's to replay.
func answerUnread(tx *store.Tx, flow string) (bool, error) {
	after, err := cursor(tx)
	if err != nil {
		return false, err
	}
	l, err := eventlog.LatestOf(tx, []string{flow}, []string{domain.EvDecisionResolved}, domain.EvDecisionResolved)
	if err != nil {
		return false, err
	}
	return l[flow].Seq > after, nil
}

// Missing returns the active flows without a wake guarantee (the health view's count, always 0 when all is well).
func Missing(tx *store.Tx) ([]string, error) {
	fs, err := missing(tx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range fs {
		out = append(out, f.ID)
	}
	return out, nil
}

func missing(tx *store.Tx) ([]domain.Item, error) {
	fs, err := items.ActiveFlows(tx)
	if err != nil {
		return nil, err
	}
	var out []domain.Item
	for _, f := range fs {
		ok, err := Guarantee(tx, f)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// scanSignal is the signal the scan steps a flow with: a flow whose answer Sync read but did not apply (the flow open,
// its question answered, the state still asked) gets the answer again from the item's resolution, so the answer
// decides once; any other flow gets a scan signal.
// The answer's signal carries its decision.resolved event, as when Sync reads it.
func scanSignal(tx *store.Tx, it domain.Item) (Signal, error) {
	sp, _ := specOf(it)
	if it.Phase == domain.PhaseOpen && sp.State.Asked != nil && it.Ask != nil && it.Ask.Resolution != nil {
		l, err := eventlog.LatestOf(tx, []string{it.ID}, []string{domain.EvDecisionResolved}, domain.EvDecisionResolved)
		if err != nil {
			return Signal{}, err
		}
		return answerSignal(it.Ask.Resolution, Signal{Ev: l[it.ID].Seq}), nil
	}
	return Signal{Kind: SigScan}, nil
}

// Scan is the maintenance scan (§4.8 of the W29 design): at start and every maintenance interval, every active flow
// without a wake guarantee gets one step with a scan signal, which restores it (start the turn, re-arm the timer, hand
// back, apply an answer whose step failed). Kernel restarts do not fail runs; a lost timer comes back here. It holds the
// Sync lock and catches up with the event log first, so a signal already written (an answer, a report) is decided
// before the scan judges the flow.
func (s *Service) Scan(ctx context.Context) error {
	s.syncMu.lock()
	defer s.syncMu.unlock()
	if err := s.sync(ctx); err != nil {
		return err
	}
	var fs []domain.Item
	var sigs []Signal
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if fs, err = missing(tx); err != nil {
			return err
		}
		sigs = make([]Signal, len(fs))
		for i, f := range fs {
			if sigs[i], err = scanSignal(tx, f); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for i, f := range fs {
		if err := s.Step(ctx, f.ID, []Signal{sigs[i]}); err != nil && ctx.Err() == nil {
			s.fail(err)
		}
	}
	var ps []string
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { ps, err = trainProjects(tx); return }); err != nil {
		return err
	}
	for _, p := range ps { // the release trains are recomputed too (§4.8)
		if err := s.Train(ctx, p, false); err != nil && ctx.Err() == nil {
			s.fail(err)
		}
	}
	return nil
}
