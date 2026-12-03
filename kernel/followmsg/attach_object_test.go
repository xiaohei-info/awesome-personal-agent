package followmsg

import (
	"errors"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func opened(id, key, subject string) map[string]any {
	return map[string]any{"id": id, "type": "pr.opened", "subject": subject, "detail": "please review", "occurred_at": "2026-03-01T00:00:00Z",
		"correlation_keys": []string{key}, "sender": "author", "sender_verified": true}
}

// A new object that continues the owner's item (another person's implementation PR after the design PR the owner is
// reviewing) keeps its own action: the batch Agent cannot attach it to the item, and making it a proposal related to the
// item puts it under "For you to decide" with the link to the earlier item kept.
func TestNewObjectKeepsItsOwnActionNextToTheItemItContinues(t *testing.T) {
	e := newEnv(t)
	e.emit(opened("design", "o/app#228", "docs: approval design"))
	review := e.propose("design")
	e.must(owner, "item.transition", map[string]any{"id": review, "to": "open", "reason": "accept"})

	e.emit(opened("impl", "o/app#250", "feat: approval implementation"), map[string]any{"id": "chat", "type": "chat.window",
		"subject": "team chat", "detail": "the design review notes are in", "occurred_at": "2026-03-01T00:00:00Z", "sender": "author"})
	var run string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		claimed, err := runner.Claim(tx, "run_batch", 10)
		if len(claimed) > 0 {
			run = "run_batch"
		}
		return err
	}); err != nil || run == "" {
		t.Fatalf("claim: %v", err)
	}
	impl := e.msg("impl")

	_, err := e.in.AttachEvent(bg, e.as("DEL"), impl.ID, review, "continues the design under review")
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict || de.Reason != domain.ReasonDistinctObject || exitOf(err) != 6 {
		t.Fatalf("attach of another object: %v", err)
	}
	if m := e.msg("impl"); m.Disposition != domain.DispositionPending || m.Item != "" || !runner.Running(m) {
		t.Fatalf("refused attach changed the event: %+v", m)
	}

	// Plain progress without an object of its own still attaches.
	if ev, err := e.in.AttachEvent(bg, e.as("DEL"), e.msg("chat").ID, review, "notes on the item"); err != nil || ev.Disposition != domain.DispositionAttached {
		t.Fatalf("progress attach: %+v %v", ev, err)
	}

	ev, err := e.in.ProposeRelated(bg, e.as("DEL"), impl.ID, review)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Disposition != domain.DispositionProposed || ev.Item == "" || ev.Item == review {
		t.Fatalf("propose related: %+v", ev)
	}
	if it := e.item(ev.Item); it.Phase != domain.PhaseProposed {
		t.Fatalf("new proposal phase: %s", it.Phase)
	}
	var (
		rels    []domain.Relation
		entries []domain.DeliveryEntry
	)
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if rels, err = items.Relations(tx, ev.Item); err != nil {
			return err
		}
		entries, err = inbound.BatchEntries(tx, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rels, domain.Relation{Type: domain.RelRelates, From: ev.Item, To: review}) {
		t.Fatalf("relation to the earlier item: %+v", rels)
	}
	if !slices.ContainsFunc(entries, func(x domain.DeliveryEntry) bool { return x.Kind == domain.EntryDecide && x.Item == ev.Item }) {
		t.Fatalf("new proposal is not under For you to decide: %+v", entries)
	}
}

func TestProposeRelatedRefusesAClosedItem(t *testing.T) {
	e := newEnv(t)
	done := e.own("finished", domain.PhaseOpen, nil)
	e.must(owner, "item.transition", map[string]any{"id": done, "to": "done", "reason": "done"})
	e.emit(opened("impl", "o/app#250", "feat"))
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := runner.Claim(tx, "run_batch", 10); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.in.ProposeRelated(bg, e.as("DEL"), e.msg("impl").ID, done); exitOf(err) != 6 {
		t.Fatalf("related to a closed item: %v", err)
	}
	if n := e.itemCount(); n != 1 {
		t.Fatalf("a refused propose left a proposal behind: %d items", n)
	}
}

func TestProposeRelatedRefusesAMissingItem(t *testing.T) {
	e := newEnv(t)
	e.emit(opened("impl", "o/app#250", "feat"))
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := runner.Claim(tx, "run_batch", 10); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.in.ProposeRelated(bg, e.as("DEL"), e.msg("impl").ID, "itm_missing"); exitOf(err) != 5 {
		t.Fatalf("related to a missing item: %v", err)
	}
	if n := e.itemCount(); n != 0 {
		t.Fatalf("a refused propose left a proposal behind: %d items", n)
	}
}

// An event attached by judgment stays pending and does not make its object the item's own: otherwise each such attach
// would widen what the item tracks, and the next event about that object would attach without a check.
func TestAgentAttachDoesNotAddToTheItemsObjects(t *testing.T) {
	e := newEnv(t)
	loose := e.own("theme of work", domain.PhaseOpen, nil)
	e.emit(opened("other", "o/app#300", "feat: something else"))
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := runner.Claim(tx, "run_batch", 10); return err }); err != nil {
		t.Fatal(err)
	}
	if ev, err := e.in.AttachEvent(bg, e.as("DEL"), e.msg("other").ID, loose, "same theme"); err != nil || ev.Disposition != domain.DispositionAttached {
		t.Fatalf("attach to an item that tracks no object: %+v %v", ev, err)
	}
	if m := e.msg("other"); m.AttachState != runner.AttachPending {
		t.Fatalf("attach state: %q", m.AttachState)
	}
	var keys []string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { keys, err = runner.ObjectKeys(tx, loose); return err }); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("a pending attach counted as an object the item tracks: %v", keys)
	}
}

// otherObject only refuses when both sides name objects and they differ, on an item nobody else acts on.
func TestOtherObjectNeedsTwoDifferentObjectsOnTheOwnersItem(t *testing.T) {
	e := newEnv(t)
	e.emit(opened("design", "o/app#228", "design"))
	pinned := e.propose("design")
	loose := e.own("theme of work", domain.PhaseOpen, nil)
	registered := e.own("tracks a registered key", domain.PhaseOpen, nil)
	if err := e.relate(registered, "o/app#250", "", false); err != nil {
		t.Fatal(err)
	}
	ev := func(keys ...string) domain.SourceEvent {
		return domain.SourceEvent{CorrelationKeys: keys, DedupeKey: domain.DedupeKey{Domain: e.src}}
	}
	for _, c := range []struct {
		name string
		item string
		kind domain.Kind
		ev   domain.SourceEvent
		want bool
	}{
		{"another object", pinned, "", ev("o/app#250"), true},
		{"same object among other keys", pinned, "", ev("thread:x", "o/app#228"), false},
		{"event names no object", pinned, "", ev(), false},
		{"item tracks no object", loose, "", ev("o/app#250"), false},
		{"key the owner registered", registered, "", ev("o/app#250"), false},
		{"delegated item has an executor", pinned, domain.KindDelegation, ev("o/app#250"), false},
	} {
		var got bool
		if err := e.st.View(bg, func(tx *store.Tx) error {
			it, err := items.Get(tx, c.item)
			if err != nil {
				return err
			}
			if c.kind != "" {
				it.Kind = c.kind
			}
			got, err = otherObject(tx, c.ev, it)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
