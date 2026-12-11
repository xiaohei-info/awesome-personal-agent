package flow

import (
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// TimerPrefix names the flow's wait timer: flow_wait_<flow>.
const TimerPrefix = "flow_wait_"

// TimerID is the clock timer of a flow's wait.
func TimerID(flow string) string { return TimerPrefix + flow }

// facts reads what one step needs for a flow, in the step's transaction (§4.2 of the W29 design).
func (s *Service) facts(tx *store.Tx, it domain.Item, sp Spec, limit int) (Facts, error) {
	var f Facts
	if t := sp.State.Turn; t != nil && t.ID != "" {
		ti, err := items.Get(tx, t.ID)
		if err != nil && !notFound(err) {
			return f, err
		}
		if err == nil {
			_, res, _ := turnOf(ti)
			f.Turn = &TurnFact{ID: ti.ID, Phase: ti.Phase, Result: res}
		}
	}
	var err error
	if f.Children, err = children(tx, it.ID); err != nil {
		return f, err
	}
	ps, err := decisions.FlowPermits(tx, it.ID)
	if err != nil {
		return f, err
	}
	for _, p := range ps {
		if p.State == decisions.PermitAsked {
			f.AskedPermits = append(f.AskedPermits, PermitFact{ID: p.ID, Effect: p.Effect, Subject: p.Subject, Version: p.Version})
		}
	}
	if tm, ok, err := clock.Get(tx, TimerID(it.ID)); err != nil {
		return f, err
	} else if ok {
		at := tm.At.UTC()
		f.TimerAt = &at
	}
	depth, err := items.ChainDepth(tx, it.ID)
	if err != nil {
		return f, err
	}
	f.ChainOver = depth+1 > limit
	return f, nil
}

// children are the delegated items under the flow and under each of its turns.
func children(tx *store.Tx, flow string) ([]Child, error) {
	kids, err := items.Children(tx, flow)
	if err != nil {
		return nil, err
	}
	var out []Child
	add := func(k domain.Item) error {
		if k.Kind != domain.KindDelegation {
			return nil
		}
		c := Child{ID: k.ID}
		reps, err := delegation.Reports(tx, k.ID)
		if err != nil {
			return err
		}
		var seq int64
		var last string
		for _, r := range reps {
			if r.Outcome == delegation.OutcomeDone || r.Outcome == delegation.OutcomeBlocked {
				seq, last = r.Seq, r.Outcome
			}
		}
		switch {
		case k.Phase == domain.PhaseDropped:
			c.Ended, c.Outcome = true, string(domain.PhaseDropped)
		case k.Phase == domain.PhaseDone:
			c.Ended, c.Outcome = true, string(domain.PhaseDone)
		case strings.HasPrefix(k.StatusLabel, "blocked: ") || last == delegation.OutcomeBlocked:
			c.Ended, c.Outcome = true, delegation.OutcomeBlocked
		}
		if c.Ended {
			c.Key = k.ID + ":" + strconv.FormatInt(seq, 10)
			if seq == 0 {
				c.Key = k.ID + ":" + c.Outcome
			}
		}
		out = append(out, c)
		return nil
	}
	for _, k := range kids {
		if k.Kind == domain.KindFlowTurn {
			sub, err := items.Children(tx, k.ID)
			if err != nil {
				return nil, err
			}
			for _, g := range sub {
				if err := add(g); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := add(k); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scope is what decisions.Effective reads for a flow: the project's and the flow's row overrides and the permission
// card of the Agent the coordinator belongs to (§7.2).
func (s *Service) scope(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, pv int, now time.Time) (decisions.Scope, error) {
	sc := decisions.Scope{Project: it.Project, FlowRows: sp.Autonomy, Now: now, PolicyVersion: pv}
	rows, err := projectRows(tx, it.Project)
	if err != nil {
		return sc, err
	}
	sc.ProjectRows = rows
	t, err := executors.Resolve(tx, pol, executors.Want{Executor: sp.Coordinator, Source: executors.SourceExplicit, Runner: executors.RunnerMainSession})
	if err != nil {
		return sc, err
	}
	card := pol.Card(t.Key)
	sc.Card = &card
	return sc, nil
}

// autonomy gives all 16 effective rows in one call (decisions.EffectiveAll): true is automatic.
func (s *Service) autonomy(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, pv int, now time.Time) (map[domain.AskClass]bool, error) {
	sc, err := s.scope(tx, it, sp, pol, pv, now)
	if err != nil {
		return nil, err
	}
	out := map[domain.AskClass]bool{}
	for _, r := range decisions.EffectiveAll(pol, sc) {
		out[r.Row] = r.Value == policy.AutonomyAuto
	}
	return out, nil
}

// authoredByOwner reports whether the subject was opened by the owner's account: a source event attached to the flow
// or that started it, carrying the subject key, whose verified sender is the owner. Unknown counts as not the owner.
func (s *Service) authoredByOwner(tx *store.Tx, flow, subject string) bool {
	if s.o.OwnerOf == nil {
		return false
	}
	for _, ev := range s.sourceEvents(tx, flow) {
		if strings.HasSuffix(ev.Type, ".opened") && hasKey(ev, subject) && s.o.OwnerOf(tx, ev) {
			return true
		}
	}
	return false
}

func hasKey(ev domain.SourceEvent, key string) bool {
	for _, k := range ev.CorrelationKeys {
		if k == key {
			return true
		}
	}
	return false
}

// sourceEvents are the source events the flow item holds, oldest first: the ones attached to it (followmsg.attached)
// and the one it was proposed from (an item accepted from a proposal, then made a flow by hand).
func (s *Service) sourceEvents(tx *store.Tx, flow string) []domain.SourceEvent {
	evs, err := runner.Held(tx, flow, nil)
	if err != nil {
		return nil
	}
	return evs
}

func notFound(err error) bool {
	de, ok := err.(*domain.Error)
	return ok && de.Code == domain.CodeNotFound
}
