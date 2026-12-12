//go:build e2e

package feedgates

import (
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/stubharness"
	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/feed/feedkit"
)

// TestFeedNoticeGates (§7.4 "Feed notices", Decision 140 ③): feed notices go through the existing gates. The row
// feed_notice is routed to the channel acc-chan (claimed with its ext key CHAN): quiet hours hold a notice and release
// it when they end, an interest that stops has its held notice withdrawn, the daily limit leaves a notice as Web unread,
// and a blocked topic publishes the article with no notice.
func TestFeedNoticeGates(t *testing.T) {
	f := feedkit.Setup(t)
	// Tomorrow at noon UTC: the quiet hours below (in UTC) and the daily limit stay within one day.
	y, m, dd := f.Now().UTC().Date()
	f.MoveTo(time.Date(y, m, dd+1, 12, 0, 0, 0, time.UTC))
	var inst, rust, zig string
	research := func(title string) (string, feedkit.Item) {
		t.Helper()
		id := f.OpenInterest(title, "", nil)
		n := len(f.Editions(inst))
		f.Advance(60)
		f.RunOnce(inst)
		eds := f.Settled(inst, n+1)
		ed := eds[n]
		if ed.Phase != "done" || feedkit.Strs(ed.Spec["checked"])[0] != id {
			f.Env.T.Fatalf("edition for %s: %s %v", title, ed.Phase, ed.Spec["checked"])
		}
		return id, ed
	}
	noClaim := func(what string) {
		t.Helper()
		if d := f.Claim(2); d != nil {
			f.Env.T.Fatalf("%s: claimed %+v", what, d)
		}
	}

	f.Step("quiet hours hold the notices of two batches on the channel", func(t *testing.T) {
		now := f.Now().UTC()
		f.NoticesTo("channel:acc-chan", map[string]any{"quiet": map[string]string{
			"start": now.Add(-time.Hour).Format("15:04"), "end": now.Add(30 * time.Minute).Format("15:04"), "zone": "UTC"}})
		inst = f.FeedOn()
		rust, _ = research("Rust")
		zig, _ = research("Zig")
		noClaim("during quiet hours")
		if u := f.FeedUnread(); len(u) != 0 {
			t.Fatalf("held notices left as Web unread: %+v", u)
		}
	})

	f.Step("stopping an interest withdraws its held notice; the other one goes when quiet hours end", func(t *testing.T) {
		f.Transition(rust, "dropped", "stop following")
		f.Advance(35 * 60)
		var d *feedkit.Delivery
		f.Until("the held notice is released", func() bool { d = f.Claim(2); return d != nil })
		if !strings.HasPrefix(d.ID, "feed:") || d.Content.Title != stubharness.FeedArticle("Zig") ||
			!strings.Contains(d.Content.Summary, stubharness.FeedLink(zig, false)) {
			t.Fatalf("released notice = %+v", d)
		}
		noClaim("the stopped interest's notice")
		if u := f.FeedUnread(); len(u) != 0 {
			t.Fatalf("the withdrawn notice is Web unread: %+v", u)
		}
	})

	f.Step("over the daily limit a notice stays as Web unread", func(t *testing.T) {
		f.NoticesTo("channel:acc-chan", map[string]any{"quiet": nil, "daily_cap": 1})
		_, ed := research("Go")
		var u []feedkit.Delivery
		f.Until("the notice over the daily limit as Web unread", func() bool { u = f.FeedUnread(); return len(u) == 1 })
		if u[0].Item != ed.ID || u[0].Suppressed != "daily_cap" || u[0].Content.Title != stubharness.FeedArticle("Go") {
			t.Fatalf("unread over the daily limit = %+v", u[0])
		}
		for d := f.Claim(2); d != nil; d = f.Claim(2) {
			if strings.HasPrefix(d.ID, "feed:") {
				t.Fatalf("a notice over the daily limit reached the channel: %+v", d)
			}
		}
	})

	f.Step("a blocked topic publishes the article without a notice; an unblocked one still notifies", func(t *testing.T) {
		f.NoticesTo("channel:acc-chan", map[string]any{"quiet": nil, "daily_cap": 0})
		f.WebWant("PUT", "/settings/interests", `{"interests":{"discover":true,"blocked_topics":["Crypto  PRICES"]}}`, 200)
		_, ed := research("Weekly crypto prices")
		if secs, _ := ed.Spec["sections"].([]any); len(secs) != 1 {
			t.Fatalf("the blocked topic's article is not published: %v", ed.Spec)
		}
		noClaim("a blocked topic")
		if u := f.FeedUnread(); len(u) != 1 {
			t.Fatalf("a blocked topic left a Web unread notice: %+v", u)
		}
		gardening, _ := research("Gardening")
		var d *feedkit.Delivery
		f.Until("the unblocked notice", func() bool { d = f.Claim(2); return d != nil })
		if !strings.Contains(d.Content.Summary, stubharness.FeedLink(gardening, false)) {
			t.Fatalf("notice = %+v", d)
		}
	})
}
