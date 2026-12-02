package runner

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CalendarEntry is one entry of a "calendar only" source as the calendar page shows it (§9.3, UI design §9.12):
// the latest version of one calendar instance. Times are the source's own unified time fields.
type CalendarEntry struct {
	Event    string `json:"event"` // source event id of the latest version
	Source   string `json:"source"`
	Title    string `json:"title"`
	StartsAt string `json:"starts_at"`
	EndsAt   string `json:"ends_at,omitempty"`
	AllDay   bool   `json:"all_day,omitempty"`
	Location string `json:"location,omitempty"`
	Link     string `json:"link,omitempty"`
}

// CalendarEntries returns the entries of all "calendar only" sources that overlap [from, to): for each correlation key
// only the latest version counts, and a latest version that is a cancellation is left out. Date-only times stand for
// whole days in loc. Sources in other handling modes are not read: their entries become items and the calendar shows
// those. Disabled sources are still shown (stopping the pull does not hide what was already fetched).
//
// shortcut: reads every event of those sources and keeps the latest per key in memory; a calendar with hundreds of
// thousands of stored versions would want an index on (source, correlation key).
func CalendarEntries(tx *store.Tx, from, to time.Time, loc *time.Location) ([]CalendarEntry, error) {
	srcs, err := registry.List(tx)
	if err != nil {
		return nil, err
	}
	var ids []any
	for _, s := range srcs {
		if s.HandlingMode == domain.HandlingCalendarOnly {
			ids = append(ids, s.ID)
		}
	}
	out := []CalendarEntry{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(`SELECT e.id, e.source_id, e.type, e.subject, e.link, e.correlation_keys, e.starts_at, e.ends_at, e.all_day,
		COALESCE((SELECT CASE WHEN json_valid(CAST(p.content AS TEXT)) THEN json_extract(CAST(p.content AS TEXT), '$.Location') END
			FROM sources_runner_event_part p WHERE p.event_id = e.id AND p.part = 'headers'), '')
		FROM sources_runner_event e WHERE e.source_id IN (?`+strings.Repeat(",?", len(ids)-1)+`) ORDER BY e.seq`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		CalendarEntry
		cancelled bool
	}
	latest := map[string]row{}
	var order []string
	for rows.Next() {
		var r row
		var typ, keys string
		var allDay int64
		var location any
		if err := rows.Scan(&r.Event, &r.Source, &typ, &r.Title, &r.Link, &keys, &r.StartsAt, &r.EndsAt, &allDay, &location); err != nil {
			return nil, err
		}
		r.AllDay, r.cancelled = allDay != 0, typ == "event.cancelled"
		if s, ok := location.(string); ok {
			r.Location = s
		}
		k := r.Source + "\x00" + r.Event
		var ks []string
		if json.Unmarshal([]byte(keys), &ks) == nil && len(ks) > 0 {
			k = r.Source + "\x00" + ks[0]
		}
		if _, seen := latest[k]; !seen {
			order = append(order, k)
		}
		latest[k] = r // rows come in ingest order, so a later version replaces an earlier one
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, k := range order {
		r := latest[k]
		if r.cancelled {
			continue
		}
		s, e, ok := span(r.StartsAt, r.EndsAt, loc)
		if !ok || !s.Before(to) || !(e.After(from) || e.Equal(s) && !s.Before(from)) {
			continue
		}
		out = append(out, r.CalendarEntry)
	}
	return out, nil
}

// span resolves an entry's start and end. A date-only value is the start of that day in loc; a missing or unreadable
// end is the start for a timed entry and the next day for an all-day one.
func span(starts, ends string, loc *time.Location) (time.Time, time.Time, bool) {
	at := func(v string) (time.Time, bool, bool) {
		t, ok := domain.ParseEventTime(v)
		if !ok {
			return time.Time{}, false, false
		}
		if t.DateOnly {
			return time.Date(t.At.Year(), t.At.Month(), t.At.Day(), 0, 0, 0, 0, loc), true, true
		}
		return t.At, false, true
	}
	s, dateOnly, ok := at(starts)
	if !ok {
		return s, s, false
	}
	e, _, ok := at(ends)
	if !ok || !e.After(s) {
		e = s
		if dateOnly {
			e = s.AddDate(0, 0, 1)
		}
	}
	return s, e, true
}
