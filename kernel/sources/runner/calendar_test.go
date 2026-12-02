package runner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const calendarFeed = `cat > /dev/null
echo '{"id":"k1#a","type":"event.created","subject":"Old title","occurred_at":"2026-03-02T09:00:00Z","starts_at":"2026-03-02T09:00:00Z","ends_at":"2026-03-02T10:00:00Z","correlation_keys":["k1|"]}'
echo '{"id":"k1#b","type":"event.updated","subject":"New title","occurred_at":"2026-03-02T09:00:00Z","starts_at":"2026-03-02T09:30:00Z","ends_at":"2026-03-02T10:00:00Z","correlation_keys":["k1|"],"link":"https://example.com/k1"}'
echo '{"id":"k2#a","type":"event.created","subject":"Fair","occurred_at":"2026-03-05T00:00:00Z","starts_at":"2026-03-05","ends_at":"2026-03-06","all_day":true,"correlation_keys":["k2|"],"headers":{"Location":"Hall"}}'
echo '{"id":"k3#a","type":"event.created","subject":"Dropped","occurred_at":"2026-03-03T08:00:00Z","starts_at":"2026-03-03T08:00:00Z","correlation_keys":["k3|"]}'
echo '{"id":"k3#cancelled","type":"event.cancelled","subject":"Dropped","occurred_at":"2026-03-03T08:00:00Z","correlation_keys":["k3|"]}'
echo '{"id":"k4#a","type":"event.created","subject":"Later","occurred_at":"2026-05-01T08:00:00Z","starts_at":"2026-05-01T08:00:00Z","correlation_keys":["k4|"]}'
echo '{"cursor":"c1"}'
`

// source.pull queues one pull outside the schedule; a second request while one is queued counts as the same refresh;
// a disabled source cannot be pulled. The pulled entries of a "calendar only" source are read back per instance:
// the latest version, cancelled ones left out, filtered by overlap with the range.
func TestPullNowAndCalendarEntries(t *testing.T) {
	e := setup(t, defaults())
	e.register("src_cal", e.script("cal.sh", calendarFeed), m{"source_type": "calendar", "schedule": "24h"})
	pull := func() (PullResult, error) {
		res, err := e.x.Do(bg, command.Request{Identity: owner, Command: CmdPull, Input: js(m{"id": "src_cal"})})
		var out PullResult
		if err == nil {
			_ = json.Unmarshal(res.Value, &out)
		}
		return out, err
	}
	first, err := pull()
	if err != nil || first.Run == "" || first.Already {
		t.Fatalf("first pull: %+v %v", first, err)
	}
	if again, err := pull(); err != nil || !again.Already || again.Run != "" {
		t.Fatalf("a second request while queued is the same refresh: %+v %v", again, err)
	}
	e.tick(1)
	if s, st := e.source("src_cal"); s.Cursor != "c1" || st.LastSuccessAt.IsZero() || len(e.events("src_cal")) != 6 {
		t.Fatalf("pull did not run: cursor %q stats %+v events %d", s.Cursor, st, len(e.events("src_cal")))
	}

	entries := func(from, to string) []CalendarEntry {
		t.Helper()
		f, _ := time.Parse(time.DateOnly, from)
		u, _ := time.Parse(time.DateOnly, to)
		var out []CalendarEntry
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { out, err = CalendarEntries(tx, f, u.AddDate(0, 0, 1), time.UTC); return }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := entries("2026-03-01", "2026-03-08"); len(got) != 0 {
		t.Fatalf("a normal-mode source is not read for the calendar: %+v", got)
	}
	if _, err := e.x.Do(bg, command.Request{Identity: owner, Command: registry.CmdSetHandling,
		Input: js(m{"id": "src_cal", "mode": domain.HandlingCalendarOnly})}); err != nil {
		t.Fatal(err)
	}
	got := entries("2026-03-01", "2026-03-08")
	if len(got) != 2 || got[0].Title != "New title" || got[0].StartsAt != "2026-03-02T09:30:00Z" || got[0].Link != "https://example.com/k1" ||
		got[1].Title != "Fair" || !got[1].AllDay || got[1].Location != "Hall" || got[1].Source != "src_cal" {
		t.Fatalf("entries: %+v", got)
	}
	if got := entries("2026-03-06", "2026-03-07"); len(got) != 0 {
		t.Fatalf("an all-day entry ends at the start of its end date: %+v", got)
	}

	if _, err := e.x.Do(bg, command.Request{Identity: owner, Command: registry.CmdSetEnabled, Input: js(m{"id": "src_cal", "enabled": false})}); err != nil {
		t.Fatal(err)
	}
	if _, err := pull(); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("a disabled source cannot be pulled: %v", err)
	}
	if got := entries("2026-03-01", "2026-03-08"); len(got) != 2 {
		t.Fatalf("stopping the pull keeps what was fetched on the calendar: %+v", got)
	}
}
