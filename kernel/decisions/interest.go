package decisions

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Accepting an interest proposal (§6.3, §7.2, §14.3, W30, Decision 140) is "Decide for me" like any proposal, and
// whether an Agent may do it follows the autonomy row owner.accept.proposal intersected with its card: with the group
// closed the pipeline refuses it (exit code 23); open, an automatic row accepts it as decided by the autonomy policy
// (resolved_via autonomy, listed in *Decided for you* and revertible with item.revert), and an owner row lets the Agent
// accept it on the owner's behalf like any proposal (resolved_via agent, revertible; owner.accept.proposal is not a red
// line, Decision 159).

// acceptChoice is the choice recorded when the autonomy policy accepts an interest proposal.
const acceptChoice = "accept"

// interestRoute is the automatic route of an Agent's proposal.accept of the interest o; nil when the rule does not apply
// (not an interest, the owner on the Web, the kernel, "Decide for me" not open for the project, which the pipeline
// refuses, or an owner row, which leaves an ordinary accept on the owner's behalf).
func interestRoute(tx *store.Tx, c command.Caller, o authz.Object, now time.Time) (*Routed, error) {
	if o.Kind != string(domain.KindInterest) || c.Actor.Type == domain.ActorSystem || c.Level == authz.LevelWeb {
		return nil, nil
	}
	pv, pol, err := policy.Current(tx)
	if err != nil {
		return nil, err
	}
	card := pol.Card(c.Agent())
	if !authz.DecideOpen(card, o.Project, now) {
		return nil, nil
	}
	s := Scope{Project: o.Project, Card: &card, Now: now, PolicyVersion: pv}
	if o.Project != "" {
		p, err := projects.Get(tx, o.Project)
		var de *domain.Error
		switch {
		case err == nil:
			s.ProjectRows = p.Autonomy
		case !(errors.As(err, &de) && de.Code == domain.CodeNotFound):
			return nil, err
		}
	}
	v, b := Effective(domain.ClassAcceptProposal, pol, s)
	if v == policy.AutonomyAuto {
		return &Routed{Routed: RoutedAuto, Class: domain.ClassAcceptProposal, Choice: acceptChoice, Via: ViaAutonomy, Basis: &b}, nil
	}
	return nil, nil
}

// acceptByAutonomy accepts the interest proposal id as decided by the autonomy policy: decision.routed with the
// proposal as before, so reverting it puts the proposal back. A batch accept keeps its batch on the snapshot, as an
// accept the owner makes does.
func acceptByAutonomy(c *command.Ctx, id, reason, batch string, r Routed) (any, error) {
	_, it, snap, err := items.Revise(c.Tx, id, OpRoutedAutonomy, c.Now(), func(it *domain.Item) error {
		it.Phase = domain.PhaseOpen
		return nil
	})
	if err == nil && batch != "" {
		snap, err = items.TagBatch(snap, batch)
	}
	if err != nil {
		return nil, err
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(snap, &p); err != nil {
		return nil, err
	}
	if p["routed"], err = json.Marshal(r); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvDecisionRouted, Object: it.ID, Reason: reasonOr(reason, "decided by ask class "+string(r.Class)),
		Payload: payload, ResolvedVia: ViaAutonomy})
	return ref{it.ID}, err
}
