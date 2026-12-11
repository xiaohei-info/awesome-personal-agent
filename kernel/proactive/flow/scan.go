package flow

import (
	"context"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func matchPermit(tx *store.Tx, flow, key, version string, now time.Time) (string, error) {
	if key == "" {
		return "", nil
	}
	return decisions.MatchPermit(tx, flow, key, []domain.AskClass{domain.ClassMergeOwn, domain.ClassMergeExternal}, version, now)
}

// Guarantee reports whether an unfinished flow has its one wake guarantee (§6.14 item 24): an open flow has its turn in
// flight (the turn item open and its run queued or running); a waiting flow has its timer no later than the wait's
// limit, or is held by the owner; a needs_input flow has an unanswered question; a review flow waits on the owner. The
// maintenance scan and the health view use this one function.
func Guarantee(tx *store.Tx, it domain.Item) (bool, error) {
	sp, ok := specOf(it)
	if !ok || it.Phase.Terminal() {
		return true, nil
	}
	st := sp.State
	switch it.Phase {
	case domain.PhaseOpen:
		if st.Asked != nil { // answered, the answer not read yet: its decision.resolved wakes the engine (Sync)
			return it.Ask != nil && it.Ask.Resolution != nil, nil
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

// Missing returns the active flows without a wake guarantee (the health view's count, always 0 when all is well).
func Missing(tx *store.Tx) ([]string, error) {
	fs, err := items.ActiveFlows(tx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range fs {
		ok, err := Guarantee(tx, f)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, f.ID)
		}
	}
	return out, nil
}

// Scan is the maintenance scan (§4.8 of the W29 design): at start and every maintenance interval, every active flow
// without a wake guarantee gets one step with a scan signal, which restores it (start the turn, re-arm the timer, hand
// back). Kernel restarts do not fail runs; a lost timer comes back here. It holds the Sync lock and catches up with
// the event log first, so a signal already written (an answer, a report) is decided before the scan judges the flow.
func (s *Service) Scan(ctx context.Context) error {
	s.syncMu.lock()
	defer s.syncMu.unlock()
	if err := s.sync(ctx); err != nil {
		return err
	}
	var missing []string
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { missing, err = Missing(tx); return }); err != nil {
		return err
	}
	for _, f := range missing {
		if err := s.Step(ctx, f, []Signal{{Kind: SigScan}}); err != nil && ctx.Err() == nil {
			s.fail(err)
		}
	}
	return nil
}
