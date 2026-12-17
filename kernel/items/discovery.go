package items

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Write checks of interest proposals (main document §6.3, §9.3, W30, Decision 140). They apply to an interest created in
// the phase proposed and to one created directly in the phase open. Every such interest is refused
// when an open or proposed interest has the same normalized title, with that interest's id so the caller renews it
// instead. A discovery candidate (an interest proposal that carries spec.evidence) also goes through the slots, the
// blocked topics, the same title in any phase and its evidence. A refusal is exit code 6 with a stable reason, and
// nothing is created.

// Discovery slots and window (kernel constants, not settings).
const (
	DiscoveryPerWeek = 2                   // discovery candidates created in the last DiscoveryWeek
	DiscoveryWeek    = 7 * 24 * time.Hour  // the rolling week of DiscoveryPerWeek
	DiscoveryWindow  = 14 * 24 * time.Hour // the window evidence and recurring groups are read from
)

// Evidence reports whether the source events ids cited by a discovery candidate qualify (main document §9.3): all of them
// qualifying within DiscoveryWindow before now, read the way caller reads them, and either at least one a conversation
// window or at least 3 on at least 2 days. It is given by the module that owns the source events; without it no
// evidence qualifies.
type Evidence func(tx *store.Tx, c command.Caller, ids []string, now time.Time) (bool, error)

// Options configures RegisterWith.
type Options struct {
	Evidence Evidence
}

// Interest is one interest as the write checks and interest discovery read it.
type Interest struct {
	ID        string
	Title     string
	Phase     domain.Phase
	CreatedAt time.Time
	// ExpiresAt is spec.expires_at (zero when absent) and Focus is spec.focus: interest discovery shows them so an
	// Agent can renew or revive an interest a conversation mentions again.
	ExpiresAt time.Time
	Focus     string
	// Candidate is true for a discovery candidate: it carries spec.evidence.
	Candidate bool
}

// Interests returns the interests in phases (every phase when none is given). With phases the read goes through
// items_phase; every phase reads all item rows, since there is no kind index (the ledger structure is not changed for
// W30): that is done once per discovery check and once per discovery candidate.
func Interests(tx *store.Tx, phases ...domain.Phase) ([]Interest, error) {
	where, args := "kind = ?", []any{string(domain.KindInterest)}
	if len(phases) > 0 {
		where = "phase IN (?" + strings.Repeat(", ?", len(phases)-1) + ") AND " + where
		args = args[:0]
		for _, ph := range phases {
			args = append(args, string(ph))
		}
		args = append(args, string(domain.KindInterest))
	}
	r, err := tx.Query(`SELECT id, phase, COALESCE(json_extract(data, '$.title'), ''), created_at,
		COALESCE(json_array_length(data, '$.spec.evidence'), 0), COALESCE(json_extract(data, '$.spec.expires_at'), ''),
		COALESCE(json_extract(data, '$.spec.focus'), '') FROM items WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Interest
	for r.Next() {
		var (
			in       Interest
			phase    string
			at, nEvd int64
			expires  string
		)
		if err := r.Scan(&in.ID, &phase, &in.Title, &at, &nEvd, &expires, &in.Focus); err != nil {
			return nil, err
		}
		in.ExpiresAt, _ = time.Parse(time.RFC3339, expires) // absent or malformed: zero
		in.Phase, in.CreatedAt, in.Candidate = domain.Phase(phase), time.Unix(0, at).UTC(), nEvd > 0
		out = append(out, in)
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Interest) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID)) })
	return out, nil
}

// SlotsLeft is how many discovery candidates may still be created at now: fewer than DiscoveryPerWeek in the last
// DiscoveryWeek. 0 means the slots are full.
func SlotsLeft(ins []Interest, now time.Time) int {
	week := 0
	for _, in := range ins {
		if in.Candidate && !in.CreatedAt.Before(now.Add(-DiscoveryWeek)) {
			week++
		}
	}
	return max(0, DiscoveryPerWeek-week)
}

// openCandidate is it, a discovery candidate that passed the write checks, stored as an open interest researched from
// the next feed run: the owner is told afterwards and lets it expire if it is not wanted (Decision 148). Its expiry is
// the kernel's, now + InterestLife, whatever the proposal carried. Anything else is returned unchanged.
func openCandidate(it domain.Item, now time.Time) domain.Item {
	if it.Kind != domain.KindInterest || it.Phase != domain.PhaseProposed || len(evidenceOf(it.Spec)) == 0 {
		return it
	}
	it.Phase = domain.PhaseOpen
	it.Spec = withExpiry(it.Spec, now.Add(InterestLife))
	return it
}

// NormalizeTopic is the form titles and blocked topics are compared in: case-folded, whitespace collapsed.
func NormalizeTopic(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// Blocked reports whether title equals or contains one of the blocked topics (both normalized).
func Blocked(title string, topics []string) bool {
	t := NormalizeTopic(title)
	return slices.ContainsFunc(topics, func(b string) bool {
		b = NormalizeTopic(b)
		return b != "" && strings.Contains(t, b)
	})
}

// evidenceOf reads spec.evidence of an interest; nil when it has none.
func evidenceOf(spec json.RawMessage) []string {
	var sp struct {
		Evidence []string `json:"evidence"`
	}
	_ = json.Unmarshal(spec, &sp) // a malformed spec is refused by the kind's schema
	return sp.Evidence
}

func refused(reason, why, next string) *domain.Error {
	e := domain.NewError(domain.CodeConflict, why, next)
	e.Reason = reason
	return e
}

// checkInterestProposal runs the write checks on it, an interest about to be created by c at now in the phase proposed
// or, for a direct creation by the main session ("Decide for me" open, apa item add --phase open), open. An interest
// created in any other phase is not checked.
func (s *svc) checkInterestProposal(tx *store.Tx, c command.Caller, it domain.Item, now time.Time) error {
	if it.Kind != domain.KindInterest || (it.Phase != domain.PhaseProposed && it.Phase != domain.PhaseOpen) {
		return nil
	}
	live, err := Interests(tx, domain.PhaseOpen, domain.PhaseProposed)
	if err != nil {
		return err
	}
	title := NormalizeTopic(it.Title)
	for _, in := range live {
		if NormalizeTopic(in.Title) == title {
			e := refused(domain.ReasonDuplicateInterest, "an interest with the same title is already "+string(in.Phase), "renew or edit that interest instead of proposing it again")
			e.Item = in.ID
			return e
		}
	}
	ev := evidenceOf(it.Spec)
	if len(ev) == 0 {
		return nil
	}
	ins, err := Interests(tx)
	if err != nil {
		return err
	}
	if SlotsLeft(ins, now) == 0 {
		return refused(domain.ReasonSlotsFull, "the discovery slots are full (2 candidates in 7 days)", "start no more interests from discovery for now")
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	if Blocked(it.Title, pol.InterestSettings().BlockedTopics) {
		return refused(domain.ReasonExcludedTopic, "the title matches a blocked topic", "do not propose blocked topics")
	}
	for _, in := range ins {
		if NormalizeTopic(in.Title) == title {
			return refused(domain.ReasonDuplicateInterest, "an interest with the same title exists ("+string(in.Phase)+")", "do not propose an interest the owner already has, dismissed or stopped")
		}
	}
	ok := false
	if s.evidence != nil {
		if ok, err = s.evidence(tx, c, ev, now); err != nil {
			return err
		}
	}
	if !ok {
		return refused(domain.ReasonEvidenceInsufficient, "the evidence is neither a qualifying conversation window nor 3 qualifying source events on 2 days within the last 14 days", "cite events listed in the discovery prompt")
	}
	return nil
}

// keepEvidence carries spec.evidence of an interest from cur into next: it is written only when the proposal is created
// and never changed (main document §6.3), so an edit that leaves it out, changes it or adds it keeps the stored value.
func keepEvidence(cur, next domain.Item) domain.Item {
	if next.Kind != domain.KindInterest || slices.Equal(evidenceOf(cur.Spec), evidenceOf(next.Spec)) {
		return next
	}
	m := map[string]json.RawMessage{}
	_ = json.Unmarshal(next.Spec, &m) // a spec that is not an object is refused by the kind's schema
	if ev := evidenceOf(cur.Spec); len(ev) > 0 {
		m["evidence"], _ = json.Marshal(ev)
	} else {
		delete(m, "evidence")
	}
	next.Spec, _ = json.Marshal(m)
	return next
}
