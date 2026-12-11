package inbound

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Closure fingerprints (§9.3, W29): an item that ends records its keys with their subject versions; within 30 days
// the same version raised again is settled as ignored (closed_recently, proposal.suppressed), a new version is not,
// and after 30 days the same version is raised again.
func TestClosedSubjectVersionIsNotRaisedAgain(t *testing.T) {
	e := newEnv(t, false)
	items.RegisterClosures(e.x, runner.SubjectVersions)
	keys := []string{"org/web#7"}
	e.emit("src_t", "ticket", ev("t1", "ticket.opened", "login 500", map[string]any{"correlation_keys": keys, "version": "v1"}))
	first := e.events("src_t")[0]
	if first.Disposition != domain.DispositionProposed || first.Version != "v1" {
		t.Fatalf("first event %+v", first)
	}
	e.must("item.transition", map[string]any{"id": first.Item, "to": "dropped", "reason": "not now"})
	var closure items.Closure
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		var ok bool
		closure, ok, err = items.RecentClosure(tx, "src_t", "org/web#7", "v1", e.now.Add(-time.Hour))
		if err == nil && !ok {
			t.Fatal("no closure fingerprint after the proposal was dismissed")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if closure.Item != first.Item || closure.Outcome != string(domain.PhaseDropped) || closure.Domain != "" {
		t.Fatalf("fingerprint %+v (a code-hosting key is global)", closure)
	}

	e.emit("src_t", "ticket", ev("t2", "ticket.labeled", "login 500", map[string]any{"correlation_keys": keys, "version": "v1"}))
	e.emit("src_t", "ticket", ev("t3", "ticket.labeled", "login 500", map[string]any{"correlation_keys": keys, "version": "v2"}))
	e.emit("src_t", "ticket", ev("t4", "ticket.labeled", "login 500", map[string]any{"correlation_keys": keys}))
	evs := e.events("src_t")
	if evs[1].Disposition != domain.DispositionIgnored || evs[1].Item != "" {
		t.Errorf("the same version within 30 days must be suppressed: %+v", evs[1])
	}
	if evs[2].Disposition != domain.DispositionProposed {
		t.Errorf("a new version is raised: %+v", evs[2])
	}
	if evs[3].Disposition != domain.DispositionProposed {
		t.Errorf("an unknown version is raised: %+v", evs[3])
	}
	var suppressed []eventlog.Entry
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		suppressed, err = eventlog.Query(tx, eventlog.Filter{Type: domain.EvProposalSuppressed}, 0, 100)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if len(suppressed) != 1 || suppressed[0].Event.Object != evs[1].ID || suppressed[0].Event.Reason != ClosedRecentlyReason {
		t.Fatalf("proposal.suppressed: %+v", suppressed)
	}

	// Review Major #3: a suppressed re-raise is not a judge's ignore; restoring the backlog leaves it ignored.
	from, to := time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	if err := e.st.View(bg, func(tx *store.Tx) error {
		p, err := PreviewRestore(tx, from, to, "src_t")
		if err == nil && p.Matched != 0 {
			t.Errorf("restore preview matches a suppressed re-raise: %+v", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r, err := e.do(owner, CmdBacklogRestore, "", map[string]any{"from": from, "to": to, "source": "src_t"})
	if err != nil || restored(r) != 0 {
		t.Fatalf("restore: %s %v", r.Value, err)
	}
	if x := e.events("src_t")[1]; x.Disposition != domain.DispositionIgnored {
		t.Errorf("restore put a suppressed re-raise back: %+v", x)
	}

	e.now = e.now.Add(items.ClosureCooldown + time.Hour)
	e.emit("src_t", "ticket", ev("t5", "ticket.labeled", "login 500", map[string]any{"correlation_keys": keys, "version": "v1"}))
	if last := e.events("src_t")[4]; last.Disposition != domain.DispositionProposed {
		t.Errorf("after the cooldown the same version is raised again: %+v", last)
	}
}
