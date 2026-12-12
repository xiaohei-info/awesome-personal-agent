//go:build e2e

package feed

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/stubharness"
	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/feed/feedkit"
)

const privateBody = "PRIVATE-BODY-never-sent"

// TestFeedResearch (§7.3, §7.4, Decision 140 ②③): turning on the feed, 7 open interests researched by relay as
// batches of 3, 3 and 1, the material, silent publishing with at most one notice per batch, the 20-hour cooldown, the
// next day's batches with their earlier articles and no second notice for a link, and the brief's feed section.
func TestFeedResearch(t *testing.T) {
	f := feedkit.Setup(t)
	// Tomorrow at noon, local time (the days of the feed instance): the batches of the first day and the 20-hour
	// cooldown both stay within one day, and the second day's batches 25 hours later fall on the next day.
	f.MoveTo(f.At(1, 12))
	var inst string
	var ids []string
	titles := map[string]string{}
	var first []feedkit.Item

	f.Step("the owner sets a blocked topic, adds 7 open interests and turns on the feed", func(t *testing.T) {
		f.WebWant("PUT", "/settings/interests", `{"interests":{"discover":false,"blocked_topics":[" crypto "]}}`, 200)
		f.NoticesTo("default", nil) // no default channel: Web unread
		for i := range 7 {
			title := fmt.Sprintf("Topic %d", i+1)
			body, spec := "", map[string]any(nil)
			if i == 0 {
				body, spec = privateBody, map[string]any{"focus": "release notes", "avoid": "rumours"}
			}
			id := f.OpenInterest(title, body, spec)
			ids, titles[id] = append(ids, id), title
		}
		inst = f.FeedOn()
	})

	f.Step("Run once now researches them as batches of 3, 3 and 1, each researched once", func(t *testing.T) {
		f.RunOnce(inst)
		first = f.Settled(inst, 3)
		var seen []string
		for i, ed := range first {
			batch, checked := feedkit.Strs(ed.Spec["batch"]), feedkit.Strs(ed.Spec["checked"])
			if ed.Phase != "done" || len(batch) != []int{3, 3, 1}[i] || !slices.Equal(batch, checked) || ed.Ask != nil {
				t.Fatalf("edition %d: %s batch %v checked %v ask %v", i, ed.Phase, batch, checked, ed.Ask)
			}
			seen = append(seen, batch...)
		}
		if !slices.Equal(seen[:3], ids[:3]) {
			t.Fatalf("the earliest opened interests go first: %v, want %v", seen[:3], ids[:3])
		}
		slices.Sort(seen)
		want := slices.Clone(ids)
		slices.Sort(want)
		if !slices.Equal(seen, want) {
			t.Fatalf("researched %v, want each of %v once", seen, want)
		}
	})

	f.Step("the material holds only id, title, focus, avoid and earlier articles, plus the blocked topics", func(t *testing.T) {
		mats := f.Materials("interests")
		if len(mats) != 3 {
			t.Fatalf("%d research runs saved their material, want 3", len(mats))
		}
		for _, raw := range mats {
			if strings.Contains(raw, privateBody) {
				t.Fatalf("the interest body reached the research run: %s", raw)
			}
			m := feedkit.Decode[feedkit.InterestsMaterial](t, raw)
			if !slices.Equal(m.Blocked, []string{"crypto"}) {
				t.Fatalf("blocked topics in the material = %v", m.Blocked)
			}
			for _, en := range m.Interests {
				for k := range en {
					if !slices.Contains([]string{"id", "title", "focus", "avoid", "earlier"}, k) {
						t.Fatalf("material key %q is not allowed: %s", k, raw)
					}
				}
			}
		}
	})

	f.Step("the Feed page lists the articles; one notice per batch, attached to its edition; editions are not pushed", func(t *testing.T) {
		done := f.List("kind=brief&phase=done&origin_source=instance:" + inst)
		if len(done) != 3 {
			t.Fatalf("Feed page editions = %d", len(done))
		}
		for _, ed := range first {
			for _, s := range ed.Spec["sections"].([]any) {
				sec := s.(map[string]any)
				if sec["title"] != stubharness.FeedArticle(titles[sec["interest"].(string)]) {
					t.Fatalf("article %v", sec)
				}
			}
		}
		var notices []feedkit.Delivery
		f.Until("three feed notices", func() bool { notices = f.FeedUnread(); return len(notices) >= 3 })
		if len(notices) != 3 {
			t.Fatalf("feed notices = %+v", notices)
		}
		for _, ed := range first {
			if n := slices.IndexFunc(notices, func(d feedkit.Delivery) bool { return d.Item == ed.ID }); n < 0 {
				t.Fatalf("no notice for edition %s: %+v", ed.ID, notices)
			}
		}
		for _, d := range f.Unread() {
			if !strings.HasPrefix(d.ID, "feed:") && slices.ContainsFunc(first, func(ed feedkit.Item) bool { return ed.ID == d.Item }) {
				t.Fatalf("a feed edition was delivered as a result: %+v", d)
			}
		}
	})

	f.Step("within 20 hours nothing is due: Run once now records rule.skipped and creates no edition", func(t *testing.T) {
		n := f.Skipped(inst)
		f.Advance(60)
		f.RunOnce(inst)
		f.Until("rule.skipped", func() bool { return f.Skipped(inst) > n })
		if eds := f.Editions(inst); len(eds) != 3 {
			t.Fatalf("editions after a skipped firing = %d", len(eds))
		}
	})

	f.Step("the next day they are due again, with their earlier articles; the same link is not notified twice", func(t *testing.T) {
		f.Advance(25 * 60 * 60) // past the cooldown and into the next day (also across a daylight saving change)
		f.FeedMode("feed", map[string]string{"STUB_HARNESS_FEED_VARIANT": "1"})
		f.RunOnce(inst)
		eds := f.Settled(inst, 6)
		for _, ed := range eds[3:] {
			if ed.Phase != "done" {
				t.Fatalf("second-day edition %s is %s", ed.ID, ed.Phase)
			}
		}
		mats := f.Materials("interests")
		if len(mats) != 3 {
			t.Fatalf("%d second-day runs, want 3", len(mats))
		}
		for _, raw := range mats {
			for _, en := range feedkit.Decode[feedkit.InterestsMaterial](t, raw).Interests {
				var id string
				var earlier []struct {
					Title string   `json:"title"`
					Links []string `json:"links"`
				}
				_ = json.Unmarshal(en["id"], &id)
				_ = json.Unmarshal(en["earlier"], &earlier)
				if len(earlier) != 1 || earlier[0].Title != stubharness.FeedArticle(titles[id]) ||
					!slices.Equal(earlier[0].Links, []string{stubharness.FeedLink(id, false)}) {
					t.Fatalf("earlier articles of %s = %+v", id, earlier)
				}
			}
		}
		f.Advance(60) // a maintenance pass after the notices would have been offered
		if n := f.FeedUnread(); len(n) != 3 {
			t.Fatalf("feed notices after the same links again = %d, want 3: %+v", len(n), n)
		}
	})

	f.Step("the brief's feed section lists the articles once: the next brief has none of them", func(t *testing.T) {
		f.FeedMode("brief", nil)
		brief := feedkit.IDOf(t, f.ApaWant(f.DEL, 0, "instance", "add", "brief", "--param", "schedule="+f.Yearly()).Stdout)
		feedSection := func() []map[string]any {
			n := len(f.List("kind=brief&phase=done&origin_source=instance:" + brief))
			f.Advance(120)
			f.RunOnce(brief)
			f.Until("the brief is written", func() bool {
				return len(f.List("kind=brief&phase=done&origin_source=instance:"+brief)) == n+1
			})
			var secs []string
			f.Until("the brief run saved its material", func() bool { secs = f.Materials("feed"); return len(secs) == 1 })
			return feedkit.Decode[struct {
				Feed []map[string]any `json:"feed"`
			}](t, secs[0]).Feed
		}
		// The first brief's window starts at its schedule's previous firing: both days' articles, one per interest
		// and day, the second day's with the links spelled differently.
		got := feedSection()
		want := map[string]bool{}
		for _, id := range ids {
			for _, variant := range []bool{false, true} {
				want[fmt.Sprint(stubharness.FeedArticle(titles[id]), []string{stubharness.FeedLink(id, variant)})] = true
			}
		}
		seen := map[string]bool{}
		for _, a := range got {
			k := fmt.Sprint(a["title"], a["links"])
			if seen[k] {
				t.Fatalf("article twice in one brief: %v", a)
			}
			if !want[k] {
				t.Fatalf("feed section article %v is not one this test researched", a)
			}
			seen[k] = true
		}
		if len(got) != len(want) {
			t.Fatalf("feed section of the first brief = %d articles, want %d: %v", len(got), len(want), got)
		}
		if again := feedSection(); len(again) != 0 {
			t.Fatalf("the next brief repeats feed articles: %v", again)
		}
	})
}
