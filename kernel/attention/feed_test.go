package attention

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Feed notices (§7.4 "Feed notices", W30): every test drives the injected clock (e.now, e.advance).

// interest creates an open interest.
func (e *env) interest(title string) string {
	e.t.Helper()
	var out struct{ ID string }
	_ = json.Unmarshal(e.do(owner, "item.create", map[string]any{"kind": "interest", "title": title, "phase": "open"}), &out)
	return out.ID
}

// edition writes a checked feed edition of the feed schedule ins_f with one article on interest and the notice
// (priority, link) on it, then moves it to done as the research run's settlement does.
func (e *env) edition(interest, article, link, priority string) string {
	e.t.Helper()
	id := e.item(map[string]any{"kind": "brief", "title": "资讯", "origin": map[string]any{"source": domain.OriginInstancePrefix + "ins_f"}, "spec": map[string]any{
		"batch": []string{interest}, "checked": []string{interest},
		"sections": []map[string]any{{"interest": interest, "title": article, "body": "- it happened", "sources": []string{link}}},
		"notice":   map[string]any{"section": article, "text": "worth a look", "priority": priority, "source": link}}})
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "feed batch researched"})
	return id
}

// feedEnv routes reminders (and so feed_notice, whose factory value is rule_reminder's) to the channel chan, without a
// merge window.
func feedEnv(t *testing.T) *env {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 0 })
	e.task("ins_f", "feed")
	return e
}

// One notice per batch on the row feed_notice, attached to the edition; the same link (normalized) never twice.
func TestFeedNoticeOncePerLink(t *testing.T) {
	e := feedEnv(t)
	in := e.interest("Kids football club")
	ed := e.edition(in, "Spring fixtures out", "https://Club.example.org/fixtures/", "time_sensitive")
	got := e.drain("channel:chan")
	if len(got) != 1 || got[0].ID != FeedNoticeID("https://club.example.org/fixtures") || got[0].Item != ed ||
		got[0].Class != domain.DeliveryReminder || got[0].Content.Title != "Spring fixtures out" ||
		!strings.Contains(got[0].Content.Summary, "worth a look") || !strings.Contains(got[0].Content.Summary, "https://Club.example.org/fixtures/") {
		t.Fatalf("notice = %+v", got)
	}
	var r row
	e.update(func(tx *store.Tx) (err error) { r, err = rowOf(tx, held{id: got[0].ID, item: ed}); return })
	if len(r.keys) != 1 || r.keys[0] != policy.RowFeedNotice {
		t.Fatalf("row = %+v", r.keys)
	}
	e.edition(in, "Fixtures again", "https://club.example.org/fixtures#top", "time_sensitive")
	e.advance(time.Minute)
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("same link notified twice: %+v", got)
	}
	if got := e.unread(); len(got) != 0 {
		t.Fatalf("same link left as Web unread: %+v", got)
	}
}

// Ordinary notices are low priority and wait in the merge window; time-sensitive ones go at once.
func TestFeedNoticeOrdinaryWaitsForMergeWindow(t *testing.T) {
	e := feedEnv(t)
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 120 })
	in := e.interest("Rust")
	e.edition(in, "Rust 2.0", "https://example.org/rust", "ordinary")
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("ordinary notice before the merge window ended: %+v", got)
	}
	e.edition(in, "Rust security fix", "https://example.org/cve", "time_sensitive")
	if got := e.drain("channel:chan"); len(got) != 1 || got[0].Content.Title != "Rust security fix" {
		t.Fatalf("time-sensitive notice must go at once: %+v", got)
	}
	e.advance(3 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 1 || got[0].Content.Title != "Rust 2.0" {
		t.Fatalf("ordinary notice after the merge window: %+v", got)
	}
}

// Quiet hours hold the channel notice and release it when they end.
func TestFeedNoticeHeldInQuietHours(t *testing.T) {
	e := feedEnv(t)
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(2*time.Minute)))
	e.edition(e.interest("Rust"), "Rust 2.0", "https://example.org/rust", "time_sensitive")
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("notice during quiet hours: %+v", got)
	}
	e.advance(3 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 1 || got[0].Content.Title != "Rust 2.0" {
		t.Fatalf("notice after quiet hours: %+v", got)
	}
}

// The daily limit stops a notice from the channel: it stays as Web unread.
func TestFeedNoticeStoppedByDailyCap(t *testing.T) {
	e := feedEnv(t)
	e.policy(func(p *policy.Policy) { p.Disturb.DailyCap = 1 })
	in := e.interest("Rust")
	e.edition(in, "First", "https://example.org/1", "time_sensitive")
	e.edition(in, "Second", "https://example.org/2", "time_sensitive")
	got := e.drain("channel:chan")
	if len(got) != 2 || got[0].Content.Title != "First" || !strings.HasPrefix(got[1].ID, "capnotice:") {
		t.Fatalf("channel under the daily limit = %+v", got)
	}
	if u := e.unread(); len(u) != 1 || u[0].Content.Title != "Second" || u[0].Suppressed != "daily_cap" {
		t.Fatalf("over the daily limit = %+v", u)
	}
}

// Stopping an interest withdraws its notices not yet sent (held in quiet hours, or not yet claimed); its next edition
// gets none, while another interest's notice is unaffected. Expiry (done) withdraws the same way.
func TestFeedNoticeWithdrawnWhenInterestEnds(t *testing.T) {
	e := feedEnv(t)
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(2*time.Minute)))
	stopped, expired, kept := e.interest("Rust"), e.interest("Go"), e.interest("Zig")
	e.edition(stopped, "Rust 2.0", "https://example.org/rust", "time_sensitive")
	e.edition(kept, "Zig 1.0", "https://example.org/zig", "time_sensitive")
	e.do(owner, "item.transition", map[string]any{"id": stopped, "to": "dropped", "reason": "stop following"})
	e.advance(3 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 1 || got[0].Content.Title != "Zig 1.0" {
		t.Fatalf("after quiet hours only the open interest's notice goes: %+v", got)
	}
	e.edition(stopped, "Rust 2.1", "https://example.org/rust-2-1", "time_sensitive")
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("a stopped interest got a notice: %+v", got)
	}

	ed := e.edition(expired, "Go 2", "https://example.org/go", "time_sensitive") // never claimed: Web unread after the sweep
	e.advance(15 * 24 * time.Hour)                                               // the interest's expiry Timer moves it to done (interest_expired)
	e.advance(time.Minute)                                                       // the next Tick reads that event
	if e.phase(expired) != domain.PhaseDone {
		t.Fatalf("interest not expired: %s", e.phase(expired))
	}
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("an expired interest's pending notice was sent: %+v", got)
	}
	if d := e.get(FeedNoticeID("https://example.org/go")); d.State != domain.DeliverySuperseded || d.Item != ed {
		t.Fatalf("pending notice not withdrawn: %+v", d)
	}
	e.do(owner, "item.update", map[string]any{"id": ed, "title": "资讯 again"}) // a later event of the edition offers nothing again
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("withdrawn notice offered again: %+v", got)
	}
}

// A blocked topic (in the interest's title or the article's title, normalized) holds back only the notice: the edition
// is done with its article as usual.
func TestFeedNoticeNotCreatedOnBlockedTopic(t *testing.T) {
	e := feedEnv(t)
	e.policy(func(p *policy.Policy) {
		p.Interests = &policy.Interests{Discover: true, BlockedTopics: []string{"  Crypto   Prices "}}
	})
	a := e.edition(e.interest("Weekly crypto prices"), "Markets", "https://example.org/m", "time_sensitive")
	b := e.edition(e.interest("Finance"), "Crypto  prices tumble", "https://example.org/c", "time_sensitive")
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("blocked topic notified: %+v", got)
	}
	if u := e.unread(); len(u) != 0 {
		t.Fatalf("blocked topic left as Web unread: %+v", u)
	}
	for _, id := range []string{a, b} {
		if e.phase(id) != domain.PhaseDone {
			t.Fatalf("edition %s not published", id)
		}
	}
	e.edition(e.interest("Gardening"), "Roses", "https://example.org/r", "time_sensitive")
	if got := e.drain("channel:chan"); len(got) != 1 {
		t.Fatalf("an unblocked topic must still notify: %+v", got)
	}
}

// A delivery matrix saved before the feed rows existed (task_result:other pushes to the channel, no task_result:feed)
// still publishes a feed edition silently: the edition reads task_result:feed's factory value, not task_result:other.
func TestFeedEditionSilentUnderMatrixSavedBeforeFeedRows(t *testing.T) {
	e := feedEnv(t)
	e.policy(func(p *policy.Policy) {
		m := policy.FactoryDelivery()
		for _, k := range []string{policy.RowTaskResult + "feed", policy.RowTaskFailed + "feed", policy.RowFeedNotice} {
			delete(m.Rows, k)
		}
		m.DefaultChannel = "channel:chan"
		m.Rows[policy.RowTaskResult+policy.TaskOther] = policy.Target{Agent: policy.AgentOff, User: policy.UserDefault}
		p.Disturb.Delivery = &m
	})
	ed := e.edition(e.interest("Rust"), "Rust 2.0", "https://example.org/rust", "time_sensitive")
	all := append(append(e.drain("channel:chan"), e.unread()...), e.injectable()...)
	for _, d := range all {
		if strings.HasPrefix(d.ID, delivery.BriefID(ed)) { // also its @agent copy
			t.Fatalf("feed edition delivered: %+v", d)
		}
	}
}

// An interest leaving open for any phase, not only a terminal one (here open -> review), withdraws its notices held in
// quiet hours, as feedNotice creates none for it then; reopening it does not bring them back.
func TestFeedNoticeWithdrawnWhenInterestLeavesOpen(t *testing.T) {
	e := feedEnv(t)
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(2*time.Minute)))
	in := e.interest("Rust")
	e.edition(in, "Rust 2.0", "https://example.org/rust", "time_sensitive")
	e.do(owner, "item.transition", map[string]any{"id": in, "to": "review", "reason": "check the interest"})
	if e.phase(in) != domain.PhaseReview {
		t.Fatalf("interest phase = %s", e.phase(in))
	}
	e.advance(3 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("a notice of an interest in review was sent: %+v", got)
	}
	if u := e.unread(); len(u) != 0 {
		t.Fatalf("withdrawn notice left as Web unread: %+v", u)
	}
	e.do(owner, "item.transition", map[string]any{"id": in, "to": "open", "reason": "keep following"})
	e.advance(time.Minute)
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("a withdrawn notice came back when the interest reopened: %+v", got)
	}
}
