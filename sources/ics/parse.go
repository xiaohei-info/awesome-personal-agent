package ics

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	ical "github.com/arran4/golang-ical"
	"github.com/teambition/rrule-go"
)

// vevent is one VEVENT as read from the feed: a single event, a recurring master, or an override of one instance
// (it has a RECURRENCE-ID).
type vevent struct {
	uid        string
	start, end time.Time
	allDay     bool
	hasEnd     bool
	recurID    *time.Time
	rrule      string
	exdates    []time.Time
	rdates     []time.Time
	title      string
	location   string
	detail     string
	link       string
	organizer  string
	status     string
}

// maxIterations bounds how many occurrences of one rule are walked (from its DTSTART) before giving up on it, so a
// rule like FREQ=MINUTELY that started years ago cannot stall a run.
const maxIterations = 200000

// maxPerSeries bounds the instances one recurring event contributes to the window.
const maxPerSeries = 2000

// parse reads the feed. Malformed content lines are skipped rather than failing the whole calendar, and an event whose
// UID or start cannot be read is skipped and counted; a body that is not a VCALENDAR at all is an error.
func parse(body []byte) ([]vevent, int, error) {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	cal, err := ical.ParseCalendarWithOptions(bytes.NewReader(body),
		ical.WithPropertyParser(func(line ical.ContentLine) (*ical.BaseProperty, error) {
			p, err := ical.ParseProperty(line)
			if err != nil {
				return nil, nil // tolerate one bad line (an unescaped parameter, a stray character) instead of the whole feed
			}
			return p, nil
		}),
		ical.WithTimezoneMapper(resolveTZ))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	if cal == nil {
		return nil, 0, errors.New("no VCALENDAR")
	}
	var out []vevent
	skipped := 0
	for _, e := range cal.Events() {
		v, ok := readEvent(e)
		if !ok {
			skipped++
			continue
		}
		out = append(out, v)
	}
	if len(out) == 0 && skipped == 0 && !bytes.Contains(bytes.ToUpper(body), []byte("BEGIN:VCALENDAR")) {
		return nil, 0, errors.New("no VCALENDAR")
	}
	return out, skipped, nil
}

func readEvent(e *ical.VEvent) (vevent, bool) {
	v := vevent{uid: strings.TrimSpace(propValue(e.GetProperty(ical.ComponentPropertyUniqueId)))}
	sp := e.GetProperty(ical.ComponentPropertyDtStart)
	if v.uid == "" || sp == nil {
		return v, false
	}
	var err error
	if v.start, v.allDay, err = parseTime(sp.Value, sp.ICalParameters); err != nil {
		return v, false
	}
	if ep := e.GetProperty(ical.ComponentPropertyDtEnd); ep != nil {
		if end, _, err := parseTime(ep.Value, ep.ICalParameters); err == nil && end.After(v.start) {
			v.end, v.hasEnd = end, true
		}
	}
	if !v.hasEnd {
		if dp := e.GetProperty(ical.ComponentPropertyDuration); dp != nil {
			if d, err := parseDuration(dp.Value); err == nil && d > 0 {
				v.end, v.hasEnd = v.start.Add(d), true
			}
		}
	}
	if !v.hasEnd {
		v.end = v.start
		if v.allDay {
			v.end = v.start.AddDate(0, 0, 1)
		}
	}
	if rp := e.GetProperty(ical.ComponentPropertyRecurrenceId); rp != nil {
		if t, _, err := parseTime(rp.Value, rp.ICalParameters); err == nil {
			v.recurID = &t
		}
	}
	if rr := e.GetProperty(ical.ComponentPropertyRrule); rr != nil {
		v.rrule = strings.TrimSpace(rr.Value)
	}
	v.exdates = multiTimes(e.GetProperties(ical.ComponentPropertyExdate))
	v.rdates = multiTimes(e.GetProperties(ical.ComponentPropertyRdate))
	v.title = text(e.GetProperty(ical.ComponentPropertySummary))
	v.location = text(e.GetProperty(ical.ComponentPropertyLocation))
	v.detail = text(e.GetProperty(ical.ComponentPropertyDescription))
	v.link = strings.TrimSpace(propValue(e.GetProperty(ical.ComponentPropertyUrl)))
	v.status = strings.ToUpper(strings.TrimSpace(propValue(e.GetProperty(ical.ComponentPropertyStatus))))
	if op := e.GetProperty(ical.ComponentPropertyOrganizer); op != nil {
		mail := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(op.Value), "mailto:"), "MAILTO:")
		if cn := first(op.ICalParameters["CN"]); cn != "" && mail != "" {
			v.organizer = strings.Trim(cn, `"`) + " <" + mail + ">"
		} else {
			v.organizer = mail
		}
	}
	return v, true
}

// expandAll turns the feed's events into instances overlapping [from, to). Overrides (same UID with a RECURRENCE-ID)
// replace the master's instance at that recurrence; an EXDATE removes one.
func expandAll(evs []vevent, from, to time.Time, stderr io.Writer) []instance {
	overrides := map[string]map[int64]bool{}
	for _, v := range evs {
		if v.recurID != nil {
			if overrides[v.uid] == nil {
				overrides[v.uid] = map[int64]bool{}
			}
			overrides[v.uid][v.recurID.Unix()] = true
		}
	}
	var out []instance
	keys := map[string]bool{}
	add := func(x instance) {
		if !keys[x.key] { // a feed repeating the same UID keeps the first copy
			keys[x.key] = true
			out = append(out, x)
		}
	}
	for _, v := range evs {
		switch {
		case v.recurID != nil:
			add(v.instance(v.start, v.end, recurrenceID(*v.recurID, v.allDay)))
		case v.rrule == "" && len(v.rdates) == 0:
			if v.end.After(from) && v.start.Before(to) || v.end.Equal(v.start) && !v.start.Before(from) && v.start.Before(to) {
				add(v.instance(v.start, v.end, ""))
			}
		default:
			starts, err := occurrences(v, from, to)
			if err != nil {
				fmt.Fprintf(stderr, "event %q: recurrence not understood (%v); only its first occurrence is kept\n", clip(v.title, 40), err)
				starts = []time.Time{v.start}
			}
			dur := v.end.Sub(v.start)
			for _, s := range starts {
				if overrides[v.uid][s.Unix()] {
					continue
				}
				end := s.Add(dur)
				if v.allDay { // keep whole days across daylight-saving changes
					end = s.AddDate(0, 0, int(dur.Hours()/24+0.5))
				}
				if !(end.After(from) || end.Equal(s) && !s.Before(from)) || !s.Before(to) {
					continue
				}
				add(v.instance(s, end, recurrenceID(s, v.allDay)))
			}
		}
	}
	return out
}

// occurrences walks the recurrence set of a master from its DTSTART and returns the starts before to whose instance
// may overlap the window (ends are checked by the caller).
func occurrences(v vevent, from, to time.Time) ([]time.Time, error) {
	set := &rrule.Set{}
	if v.rrule != "" {
		opt, err := rrule.StrToROptionInLocation(v.rrule, v.start.Location())
		if err != nil {
			return nil, err
		}
		opt.Dtstart = v.start
		r, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, err
		}
		set.RRule(r)
	}
	set.DTStart(v.start)
	set.RDate(v.start) // DTSTART is always the first instance (RFC 5545 §3.8.5.3), even when the rule would not produce it
	for _, d := range v.rdates {
		set.RDate(d)
	}
	for _, d := range v.exdates {
		set.ExDate(d)
	}
	dur := v.end.Sub(v.start)
	next := set.Iterator()
	var out []time.Time
	for i := 0; i < maxIterations; i++ {
		s, ok := next()
		if !ok || !s.Before(to) {
			return out, nil
		}
		if s.Add(dur).Before(from) {
			continue
		}
		out = append(out, s)
		if len(out) == maxPerSeries {
			return out, nil
		}
	}
	return out, nil
}

func (v vevent) instance(start, end time.Time, recur string) instance {
	return instance{key: v.uid + "|" + recur, start: start, end: end, allDay: v.allDay, cancelled: v.status == "CANCELLED",
		title: v.title, location: v.location, detail: v.detail, link: v.link, organizer: v.organizer, status: v.status}
}

// recurrenceID is the instance's original start as written in correlation keys: the date for all-day events,
// otherwise RFC 3339 in UTC.
func recurrenceID(t time.Time, allDay bool) string {
	if allDay {
		return t.Format(time.DateOnly)
	}
	return t.UTC().Format(time.RFC3339)
}

// parseTime reads a DATE or DATE-TIME value. Dates are midnight UTC and stand for the calendar day; date-times are in
// UTC (trailing Z), in their TZID, or floating (host local time).
func parseTime(value string, params map[string][]string) (time.Time, bool, error) {
	value = strings.TrimSpace(value)
	if strings.EqualFold(first(params["VALUE"]), "DATE") || len(value) == 8 {
		t, err := time.ParseInLocation("20060102", value[:min(8, len(value))], time.UTC)
		return t, true, err
	}
	if strings.HasSuffix(value, "Z") {
		t, err := time.ParseInLocation("20060102T150405Z", value, time.UTC)
		return t, false, err
	}
	loc := time.Local
	if tz := first(params["TZID"]); tz != "" {
		loc = resolveTZ(tz)
	}
	t, err := time.ParseInLocation("20060102T150405", value, loc)
	return t, false, err
}

// multiTimes reads EXDATE or RDATE properties: several values per property, comma-separated; PERIOD values keep
// their start. Values that cannot be read are dropped.
func multiTimes(props []*ical.IANAProperty) []time.Time {
	var out []time.Time
	for _, p := range props {
		for _, v := range strings.Split(p.Value, ",") {
			v, _, _ = strings.Cut(v, "/")
			if t, _, err := parseTime(v, p.ICalParameters); err == nil {
				out = append(out, t)
			}
		}
	}
	return out
}

// resolveTZ maps a TZID to a location: an IANA name, a Windows name, or an IANA name at the end of a vendor prefix
// ("/mozilla.org/20050126_1/Europe/Berlin"). An unknown TZID falls back to host local time instead of dropping the
// event.
func resolveTZ(tzid string) *time.Location {
	tzid = strings.Trim(strings.TrimSpace(tzid), `"`)
	if loc, err := time.LoadLocation(tzid); err == nil && tzid != "" && tzid != "Local" {
		return loc
	}
	if loc := ical.WindowsTimezoneToIANA(tzid); loc != nil {
		return loc
	}
	parts := strings.Split(strings.Trim(tzid, "/"), "/")
	for i := 1; i < len(parts); i++ {
		if loc, err := time.LoadLocation(strings.Join(parts[i:], "/")); err == nil {
			return loc
		}
	}
	return time.Local
}

// parseDuration reads an RFC 5545 duration such as PT1H30M, P1D or P2W.
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimLeft(s, "+-")
	if !strings.HasPrefix(s, "P") {
		return 0, fmt.Errorf("duration %q", s)
	}
	var d time.Duration
	n, inTime := 0, false
	for _, c := range s[1:] {
		switch {
		case c >= '0' && c <= '9':
			n = n*10 + int(c-'0')
		case c == 'T':
			inTime = true
		case c == 'W':
			d += time.Duration(n) * 7 * 24 * time.Hour
			n = 0
		case c == 'D':
			d += time.Duration(n) * 24 * time.Hour
			n = 0
		case c == 'H' && inTime:
			d += time.Duration(n) * time.Hour
			n = 0
		case c == 'M' && inTime:
			d += time.Duration(n) * time.Minute
			n = 0
		case c == 'S' && inTime:
			d += time.Duration(n) * time.Second
			n = 0
		default:
			return 0, fmt.Errorf("duration %q", s)
		}
	}
	if neg {
		d = -d
	}
	return d, nil
}

func propValue(p *ical.IANAProperty) string {
	if p == nil {
		return ""
	}
	return p.Value
}

// text reads a TEXT value; the parser has already undone its escaping (\n, \, \; \\).
func text(p *ical.IANAProperty) string {
	return strings.TrimSpace(propValue(p))
}

func first(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[0]
}
