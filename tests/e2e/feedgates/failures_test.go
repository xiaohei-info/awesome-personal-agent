//go:build e2e

package feedgates

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/feed/feedkit"
)

// TestFeedFailures (§7.3 "Failures are events", §6.14 item 20): an invalid result drops the edition with
// feed_result_invalid and asks nothing, its interests come up again, three batches in a row without progress stop
// relaying for the day with feed_drain_stopped, an all-unable result records feed_research_unable with the executor,
// and the next day research starts again.
func TestFeedFailures(t *testing.T) {
	f := feedkit.Setup(t)
	// Tomorrow at noon, local time (the days of the feed instance): "today" holds until the next-day step.
	f.MoveTo(f.At(1, 12))
	var inst string
	var ids []string

	f.Step("4 open interests; the executor returns results that fail the check", func(t *testing.T) {
		for i := range 4 {
			ids = append(ids, f.OpenInterest(fmt.Sprintf("Subject %d", i+1), "", nil))
		}
		inst = f.FeedOn()
		f.FeedMode("feed-invalid", nil)
	})

	f.Step("each invalid result drops its edition with feed_result_invalid; after 3 relaying stops (feed_drain_stopped)", func(t *testing.T) {
		f.RunOnce(inst)
		var eds []feedkit.Item
		f.Until("feed_drain_stopped", func() bool { return len(f.Alerts(inst, "feed_drain_stopped")) == 1 })
		eds = f.Settled(inst, 3)
		for _, ed := range eds {
			if ed.Phase != "dropped" || ed.Ask != nil {
				t.Fatalf("invalid edition: %s ask %v", ed.Phase, ed.Ask)
			}
		}
		// The interests of a dropped batch come up again first: every run was given the same three.
		mats := f.Materials("interests")
		if len(mats) != 3 {
			t.Fatalf("%d research runs, want 3", len(mats))
		}
		for _, raw := range mats {
			var got []string
			for _, en := range feedkit.Decode[feedkit.InterestsMaterial](t, raw).Interests {
				got = append(got, strings.Trim(string(en["id"]), `"`))
			}
			if !slices.Equal(got, ids[:3]) {
				t.Fatalf("batch after an invalid one = %v, want %v", got, ids[:3])
			}
		}
		bad := f.Alerts(inst, "feed_result_invalid")
		if len(bad) != 3 {
			t.Fatalf("feed_result_invalid alerts = %d, want 3", len(bad))
		}
		for _, a := range bad {
			p, _ := a.Payload["params"].(map[string]any)
			if p["detail"] != "source_not_http" || a.Payload["dropped"] != true || !slices.ContainsFunc(eds, func(e feedkit.Item) bool { return e.ID == a.Payload["item"] }) {
				t.Fatalf("feed_result_invalid payload = %v", a.Payload)
			}
		}
		if n := len(f.List("phase=needs_input")); n != 0 {
			t.Fatalf("a failed research batch asked the owner: %d items wait for an answer", n)
		}
	})

	f.Step("an all-unable result is done, records feed_research_unable with the executor, and stays stopped for the day", func(t *testing.T) {
		f.FeedMode("feed-unable", nil)
		f.Advance(60)
		f.RunOnce(inst)
		eds := f.Settled(inst, 4)
		last := eds[3]
		if last.Phase != "done" || len(feedkit.Strs(last.Spec["checked"])) != 0 || !slices.Equal(feedkit.Strs(last.Spec["unable"]), ids[:3]) {
			t.Fatalf("unable edition: %s checked %v unable %v", last.Phase, last.Spec["checked"], last.Spec["unable"])
		}
		f.Until("feed_research_unable", func() bool { return len(f.Alerts(inst, "feed_research_unable")) == 1 })
		p, _ := f.Alerts(inst, "feed_research_unable")[0].Payload["params"].(map[string]any)
		if ex, _ := p["executor"].(string); !strings.Contains(ex, feedkit.FeedHarness) || p["items"] != strings.Join(ids[:3], ",") {
			t.Fatalf("feed_research_unable params = %v", p)
		}
		f.Advance(60) // a relay would have started by now
		if n := len(f.Editions(inst)); n != 4 || len(f.Alerts(inst, "feed_drain_stopped")) != 1 {
			t.Fatalf("relaying resumed the same day: %d editions", n)
		}
	})

	f.Step("the next day research starts again and relays through all due interests", func(t *testing.T) {
		f.FeedMode("feed", nil)
		f.Advance(feedkit.Day)
		f.RunOnce(inst)
		eds := f.Settled(inst, 6)
		var got []string
		for _, ed := range eds[4:] {
			if ed.Phase != "done" {
				t.Fatalf("next-day edition %s", ed.Phase)
			}
			got = append(got, feedkit.Strs(ed.Spec["checked"])...)
		}
		slices.Sort(got)
		want := slices.Clone(ids)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("researched %v, want %v", got, want)
		}
	})
}
