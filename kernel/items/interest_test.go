package items

import (
	"errors"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) interestTimer(t *testing.T, id string) (time.Time, bool) {
	t.Helper()
	var at int64
	var found bool
	if err := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT at FROM clock_timer WHERE id = ? AND kind = ?`, interestTimerID(id), string(domain.TimerDue))
		if err != nil {
			return err
		}
		defer r.Close()
		if found = r.Next(); found {
			return r.Scan(&at)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, at).UTC(), found
}

func (e *env) expiry(t *testing.T, id string) time.Time {
	t.Helper()
	at, ok := InterestExpiry(e.get(t, id))
	if !ok {
		t.Fatalf("%s has no spec.expires_at: %s", id, e.get(t, id).Spec)
	}
	return at
}

// §6.3, §6.8, §14.3 (W30): an accepted interest lives 14 days, the interest_expiry Timer moves it to done with
// interest_expired; renewing within 14 days and reviving an expired one are "Organize items", while renewing past 14
// days and reviving a dropped one are "Decide for me" (23 on the default card).
func TestInterestLifecycleAndGrouping(t *testing.T) {
	e := setup(t)
	e.setTier(t, "agent_dlg", policy.DefaultCard())
	life := 14 * 24 * time.Hour
	id := e.create(t, delegate, map[string]any{"kind": "interest", "title": "Kids football club", "spec": map[string]any{"focus": "fixtures"}})
	if _, ok := InterestExpiry(e.get(t, id)); ok {
		t.Fatal("a proposal has no expiry yet")
	}
	e.must(t, owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "accept"})
	if got := e.expiry(t, id); !got.Equal(t0.Add(life)) {
		t.Fatalf("accepted at %v expires %v", t0, got)
	}
	if at, ok := e.interestTimer(t, id); !ok || !at.Equal(t0.Add(life)) {
		t.Fatalf("timer %v %v", at, ok)
	}

	// Renewal: an Agent may move the expiry to at most now + 14 days.
	e.now = t0.Add(48 * time.Hour)
	within := e.now.Add(life).Format(time.RFC3339)
	e.must(t, delegate, "item.update", map[string]any{"id": id, "spec": map[string]any{"focus": "fixtures", "expires_at": within}})
	if at, _ := e.interestTimer(t, id); !at.Equal(e.now.Add(life)) {
		t.Fatalf("renewal must reschedule the timer: %v", at)
	}
	past := e.now.Add(life + time.Hour).Format(time.RFC3339)
	if _, err := e.do(delegate, "item.update", map[string]any{"id": id, "spec": map[string]any{"expires_at": past}}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("renewing past 14 days: want 23, got %v", err)
	}
	e.must(t, delegate, "item.update", map[string]any{"id": id, "title": "Kids football"}) // an unrelated edit keeps the expiry and stays organize
	if got := e.expiry(t, id); !got.Equal(e.now.Add(life)) {
		t.Fatalf("expiry after an unrelated edit: %v", got)
	}

	// Expiry: the Timer moves it to done with the reason code.
	e.now = e.now.Add(life + time.Minute)
	if n, err := e.clk.Tick(bg); n != 1 || err != nil {
		t.Fatalf("expiry tick: %d %v", n, err)
	}
	if it := e.get(t, id); it.Phase != domain.PhaseDone {
		t.Fatalf("expired interest: %s", it.Phase)
	}
	if last := e.events(t)[len(e.events(t))-1]; last.Type != domain.EvItemPhaseChanged || last.Reason != ReasonInterestExpired || last.Actor.Via != domain.ViaClock {
		t.Fatalf("expiry event: %+v", last)
	}
	if _, ok := e.interestTimer(t, id); ok {
		t.Fatal("a done interest keeps no timer")
	}

	// Reviving an expired one is organize and resets the expiry; stopping is organize; reviving a dropped one is 23.
	e.must(t, delegate, "item.transition", map[string]any{"id": id, "to": "open", "reason": "mentioned again"})
	if got := e.expiry(t, id); !got.Equal(e.now.Add(life)) {
		t.Fatalf("revived expiry %v", got)
	}
	e.must(t, delegate, "item.transition", map[string]any{"id": id, "to": "dropped", "reason": "stop"})
	if _, ok := e.interestTimer(t, id); ok {
		t.Fatal("a stopped interest keeps no timer")
	}
	if _, err := e.do(delegate, "item.transition", map[string]any{"id": id, "to": "open", "reason": "again"}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("reviving a dropped interest: want 23, got %v", err)
	}
	e.verify(t)
}

// Accepting keeps a proposal's own earlier expiry; an Agent cannot accept an interest through item.transition even with
// "Decide for me" open: it is proposal.accept, which follows the autonomy row (§7.2).
func TestInterestAcceptance(t *testing.T) {
	e := setup(t)
	soon := t0.Add(72 * time.Hour)
	id := e.create(t, owner, map[string]any{"kind": "interest", "title": "Rust 2027", "spec": map[string]any{"expires_at": soon.Format(time.RFC3339)}})
	e.must(t, owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "accept"})
	if got := e.expiry(t, id); !got.Equal(soon) {
		t.Fatalf("an earlier proposal date stands: %v", got)
	}
	e.setTier(t, "agent_dlg", policy.DefaultCard().With(policy.GroupDecide))
	p := e.create(t, delegate, map[string]any{"kind": "interest", "title": "Go 1.30"})
	if _, err := e.do(delegate, "item.transition", map[string]any{"id": p, "to": "open", "reason": "accept"}); exit(err) != domain.ExitUsage {
		t.Fatalf("an Agent accepting through item.transition: want 2, got %v", err)
	}
	if e.get(t, p).Phase != domain.PhaseProposed {
		t.Fatal("refused acceptance must not take effect")
	}
}

// §7.2, §14.3: an Agent cannot reach open by a second step. A proposal leaves proposed only by proposal.accept or by
// being dismissed, even with "Decide for me" open (proposed -> done -> open would skip owner.accept.proposal); done is
// the expiry Timer's end, so an Agent never moves an interest there; and leaving dropped by any phase is "Decide for
// me" (dropped -> done -> open would revive a dismissed interest as "Organize items").
func TestInterestNoTwoStepAcceptOrRevival(t *testing.T) {
	e := setup(t)
	e.setTier(t, "agent_dlg", policy.DefaultCard().With(policy.GroupDecide))
	p := e.create(t, delegate, map[string]any{"kind": "interest", "title": "Go 1.30"})
	for _, to := range []string{"done", "waiting"} {
		in := map[string]any{"id": p, "to": to, "reason": "two steps"}
		if to == "waiting" {
			in["waiting_on"] = map[string]any{"kind": "external", "ref": "x"}
		}
		if _, err := e.do(delegate, "item.transition", in); exit(err) != domain.ExitUsage {
			t.Fatalf("proposed -> %s by an Agent: want 2, got %v", to, err)
		}
	}
	if e.get(t, p).Phase != domain.PhaseProposed {
		t.Fatal("the proposal stays proposed")
	}
	e.must(t, owner, "item.transition", map[string]any{"id": p, "to": "open", "reason": "accept"})
	if _, err := e.do(delegate, "item.transition", map[string]any{"id": p, "to": "done", "reason": "finished"}); exit(err) != domain.ExitUsage {
		t.Fatalf("open -> done by an Agent: want 2, got %v", err)
	}
	e.must(t, delegate, "item.transition", map[string]any{"id": p, "to": "dropped", "reason": "stop"})

	e.setTier(t, "agent_dlg", policy.DefaultCard())
	for _, to := range []string{"done", "waiting"} {
		in := map[string]any{"id": p, "to": to, "reason": "back"}
		if to == "waiting" {
			in["waiting_on"] = map[string]any{"kind": "external", "ref": "x"}
		}
		if _, err := e.do(delegate, "item.transition", in); exit(err) != domain.ExitTierClosed {
			t.Fatalf("dropped -> %s on the default card: want 23, got %v", to, err)
		}
	}
	if e.get(t, p).Phase != domain.PhaseDropped {
		t.Fatal("the stopped interest stays dropped")
	}
	e.verify(t)
}

// §14.3: writing preferred_executor ("Change routines") does not let an Agent pass a "Decide for me" interest change in
// the same item.update: the mix is refused and nothing changes; each alone is judged by its own group.
func TestInterestUpdateWithExecutorKeepsDecide(t *testing.T) {
	e := setup(t)
	e.setTier(t, "agent_dlg", policy.DefaultCard().With(policy.GroupRules))
	id := e.create(t, owner, map[string]any{"kind": "interest", "title": "Rust 2027"})
	e.must(t, owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "accept"})
	was := e.expiry(t, id)
	past := t0.Add(InterestLife + 24*time.Hour).Format(time.RFC3339)
	if _, err := e.do(delegate, "item.update", map[string]any{"id": id, "preferred_executor": "hx", "spec": map[string]any{"expires_at": past}}); exit(err) != domain.ExitUsage {
		t.Fatalf("executor + renewal past 14 days: want 2, got %v", err)
	}
	if got := e.expiry(t, id); !got.Equal(was) || e.get(t, id).PreferredExecutor != "" {
		t.Fatalf("a refused update changes nothing: %v %q", got, e.get(t, id).PreferredExecutor)
	}
	if _, err := e.do(delegate, "item.update", map[string]any{"id": id, "spec": map[string]any{"expires_at": past}}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("renewal past 14 days alone: want 23, got %v", err)
	}
	e.must(t, delegate, "item.update", map[string]any{"id": id, "preferred_executor": "hx"})
	e.verify(t)
}

// §6.3, §9.3 (W30): every interest proposal with the title of an open or proposed interest is refused with
// duplicate_interest and that interest's id (case and spacing do not matter); a discovery candidate's evidence is
// refused when no evidence check is given; nothing is created on a refusal.
func TestInterestProposalWriteChecks(t *testing.T) {
	e := setup(t)
	first := e.create(t, delegate, map[string]any{"kind": "interest", "title": "Rust 2027"})
	_, err := e.do(delegate, "item.create", map[string]any{"kind": "interest", "title": " rust   2027 "})
	var de *domain.Error
	if !errors.As(err, &de) || exit(err) != domain.ExitConflict || de.Reason != domain.ReasonDuplicateInterest || de.Item != first {
		t.Fatalf("same title as a proposed interest: %v", err)
	}
	_, err = e.do(delegate, "item.create", map[string]any{"kind": "interest", "title": "Rust 2028", "spec": map[string]any{"evidence": []string{"a", "b", "c"}}})
	if !errors.As(err, &de) || de.Reason != domain.ReasonEvidenceInsufficient {
		t.Fatalf("evidence without a check: %v", err)
	}
	e.must(t, owner, "item.transition", map[string]any{"id": first, "to": "dropped", "reason": "stop"})
	e.create(t, delegate, map[string]any{"kind": "interest", "title": "Rust 2027"}) // only open and proposed ones count without evidence
	var n int
	if err := e.st.View(bg, func(tx *store.Tx) error {
		ins, err := Interests(tx)
		n = len(ins)
		return err
	}); err != nil || n != 2 {
		t.Fatalf("interests: %d (%v)", n, err)
	}
}

// §6.3 (W30): the write checks also apply to an interest created directly in the phase open (apa item add --phase open):
// the same title as an open or proposed interest is refused with duplicate_interest and that interest's id, evidence is
// checked like a proposal's, and a title nobody has is created.
func TestInterestCreatedOpenGoesThroughWriteChecks(t *testing.T) {
	e := setup(t)
	open := e.create(t, owner, map[string]any{"kind": "interest", "phase": "open", "title": "Rust 2027"})
	var de *domain.Error
	for name, in := range map[string]map[string]any{
		"open twin":     {"kind": "interest", "phase": "open", "title": " rust  2027 "},
		"proposed twin": {"kind": "interest", "title": "RUST 2027"},
	} {
		if _, err := e.do(owner, "item.create", in); !errors.As(err, &de) || exit(err) != domain.ExitConflict || de.Reason != domain.ReasonDuplicateInterest || de.Item != open {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := e.do(owner, "item.create", map[string]any{"kind": "interest", "phase": "open", "title": "Rust 2028",
		"spec": map[string]any{"evidence": []string{"a", "b", "c"}}}); !errors.As(err, &de) || de.Reason != domain.ReasonEvidenceInsufficient {
		t.Fatalf("evidence without a check: %v", err)
	}
	e.create(t, owner, map[string]any{"kind": "interest", "phase": "open", "title": "Go 1.30", "spec": map[string]any{"focus": "release notes"}})
}
