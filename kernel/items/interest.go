package items

import (
	"encoding/json"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Interests (§6.3, §6.8, §14.3, W30, Decision 140): an item of kind interest lives InterestLife after it is accepted.
// spec.expires_at is kept by this package on every way into open, and the interest_expiry Timer exists only while the
// interest is open; it moves an expired interest to done with the reason code ReasonInterestExpired.

// InterestLife is how long an accepted, renewed or revived interest lives (a kernel constant, not a setting).
const InterestLife = 14 * 24 * time.Hour

// ReasonInterestExpired is the reason code of the move to done when an interest expires.
const ReasonInterestExpired = "interest_expired"

func interestTimerID(item string) string { return "interest_" + item }

// InterestExpiry reads spec.expires_at of an interest; ok is false when it is absent or not an RFC 3339 time.
func InterestExpiry(it domain.Item) (time.Time, bool) {
	var sp struct {
		ExpiresAt string `json:"expires_at"`
	}
	if json.Unmarshal(it.Spec, &sp) != nil || sp.ExpiresAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, sp.ExpiresAt)
	return t, err == nil
}

// withExpiry returns spec with expires_at set to at; the other keys stay as they are.
func withExpiry(spec json.RawMessage, at time.Time) json.RawMessage {
	m := map[string]json.RawMessage{}
	_ = json.Unmarshal(spec, &m) // a spec that is not an object is replaced; the kind's schema requires an object
	m["expires_at"], _ = json.Marshal(at.UTC().Format(time.RFC3339))
	b, _ := json.Marshal(m)
	return b
}

// interestNext keeps spec.expires_at of an interest that is (or becomes) open: accepting a proposal sets it to
// now + InterestLife, or keeps the proposal's own date when that is earlier; reviving a done or dropped interest resets
// it to now + InterestLife; any other way into open, and an edit that drops it, keep the stored value or set the
// default. Other kinds and phases are returned unchanged.
func interestNext(cur, next domain.Item, now time.Time) domain.Item {
	if next.Kind != domain.KindInterest || next.Phase != domain.PhaseOpen {
		return next
	}
	life := now.Add(InterestLife)
	at, has := InterestExpiry(next)
	switch {
	case cur.Phase == domain.PhaseProposed && (!has || at.After(life)):
		at, has = life, false
	case cur.Phase == domain.PhaseDone || cur.Phase == domain.PhaseDropped:
		at, has = life, false
	case !has:
		if was, ok := InterestExpiry(cur); ok && cur.Phase == domain.PhaseOpen {
			at = was
		} else {
			at = life
		}
	}
	if !has {
		next.Spec = withExpiry(next.Spec, at)
	}
	return next
}

// interestAt is when the interest_expiry Timer of it is due: only an open interest has one.
func interestAt(it domain.Item) *time.Time {
	if it.Kind != domain.KindInterest || it.Phase != domain.PhaseOpen {
		return nil
	}
	if at, ok := InterestExpiry(it); ok {
		return &at
	}
	return nil
}

// syncInterestTimer reschedules the interest_expiry Timer only when its due time changes (renewal, leaving open).
func syncInterestTimer(tx *store.Tx, cur, next domain.Item) error {
	was, at := interestAt(cur), interestAt(next)
	if was == at || (was != nil && at != nil && was.Equal(*at)) {
		return nil
	}
	id := interestTimerID(next.ID)
	if err := clock.Cancel(tx, id); err != nil && !isNotFound(err) {
		return err
	}
	if at == nil {
		return nil
	}
	_, err := clock.Add(tx, domain.Timer{ID: id, Target: next.ID, Kind: domain.TimerDue, At: *at})
	return err
}

// interestDecides reports whether a write to an interest is "Decide for me" (§14.3): any move out of dropped (reviving
// a dismissed or stopped one, by whatever phase), and setting spec.expires_at later than now + InterestLife. Renewing
// within that, reviving an expired one and stopping stay "Organize items".
func interestDecides(cur, next domain.Item, now time.Time) bool {
	if next.Kind != domain.KindInterest {
		return false
	}
	if cur.Phase == domain.PhaseDropped && next.Phase != domain.PhaseDropped {
		return true
	}
	at, ok := InterestExpiry(next)
	if !ok {
		return false
	}
	if was, had := InterestExpiry(cur); had && was.Equal(at) {
		return false // unchanged: an edit of something else is not a renewal
	}
	return at.After(now.Add(InterestLife))
}

// interestGroup is the group of a write from cur to next on an interest, or base when the interest rules do not apply.
func interestGroup(base authz.Group, cur, next domain.Item, now time.Time) authz.Group {
	if interestDecides(cur, next, now) {
		return authz.GroupDecide
	}
	return base
}

// interestByAgent limits an Agent's item.transition of an interest (§6.3, §7.2, §14.3): a proposal leaves proposed
// only by proposal.accept, which follows the autonomy row owner.accept.proposal, or by being dismissed (to dropped);
// and done is the expiry Timer's own end (stopping is dropped). Otherwise proposed -> done -> open would accept a
// proposal without the autonomy row, and dropped -> done -> open would revive a dismissed one as "Organize items".
func interestByAgent(c command.Caller, cur domain.Item, to domain.Phase) error {
	if cur.Kind != domain.KindInterest || c.Actor.Type == domain.ActorSystem || c.Level == authz.LevelWeb {
		return nil
	}
	switch {
	case cur.Phase == domain.PhaseProposed && to != domain.PhaseDropped:
		return domain.NewError(domain.CodeInvalidRequest, "an interest proposal is accepted with proposal.accept, not item.transition",
			"use apa proposal accept <id>; whether the owner is asked follows the autonomy row owner.accept.proposal")
	case to == domain.PhaseDone:
		return domain.NewError(domain.CodeInvalidRequest, "an interest moves to done only when it expires",
			"to stop researching an interest, move it to dropped")
	}
	return nil
}

// expireInterest is the interest_expiry Timer (§6.8): an interest that is still open and past spec.expires_at moves to
// done with ReasonInterestExpired. A Timer left over from before a renewal, or for an interest that left open, is stale:
// nil lets the clock clear it.
func expireInterest(tx *store.Tx, c clock.Command) error {
	cur, err := Get(tx, c.Target)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	at := interestAt(cur)
	if at == nil || at.After(c.Due) {
		return nil
	}
	next := cur
	next.Phase = domain.PhaseDone
	next = stamped(next, c.Due)
	if err := save(tx, next); err != nil {
		return err
	}
	if err := syncDueTimer(tx, cur, next); err != nil {
		return err
	}
	if _, err := command.Bump(tx, next.ID); err != nil {
		return err
	}
	depth, err := lastDepth(tx, next.ID)
	if err != nil {
		return err
	}
	b, err := marshalPayload(payload{Op: "timer", Before: &cur, Item: next})
	if err != nil {
		return err
	}
	_, err = eventlog.Append(tx, domain.Event{Type: domain.EvItemPhaseChanged, Object: next.ID, Actor: c.Actor,
		Reason: ReasonInterestExpired, Payload: b, ChainDepth: depth, At: c.Due})
	return err
}
