// Package ics is the pull program for subscribed calendars (main document §9.1, §9.2, Appendix D): it fetches an
// iCalendar (ICS) feed from an http, https or webcal address, expands recurring events within a window and writes
// standard event JSONL on stdout, the last line being the new cursor. It talks to the kernel only through the
// stdin/stdout contract and does not write the ledger.
//
// Parsing uses github.com/arran4/golang-ical (tolerant property parsing, Windows time zone names) and recurrence
// expansion uses github.com/teambition/rrule-go; replacing either only changes parse.go.
//
// Event ids and correlation keys follow the calendar convention of §9.7: the correlation key is UID|RECURRENCE-ID
// (RECURRENCE-ID empty for a single event, otherwise the instance's original start), and the event id adds a content
// digest so every changed version is a new event. The cursor remembers each instance's digest, so an unchanged
// instance is not written again, a changed one is written as event.updated, and an instance that disappeared from the
// feed while still inside the window is written as event.cancelled. A fetch failure writes nothing on stdout, so the
// kernel keeps the cursor.
package ics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/sources/internal/content"
)

// Exit codes follow the Source contract of §9.2.
const (
	ExitOK        = 0
	ExitTransient = 1 // unreachable, timeout, 5xx/429, unparsable feed: retry with backoff
	ExitAuth      = 2 // bad configuration, refused address, 401/403: needs the owner
	ExitBadConfig = ExitAuth
	ExitPermanent = 3 // 404/410: disabled, with a health delivery
)

const (
	defaultPastDays    = 30
	maxPastDays        = 365
	defaultHorizonDays = 365
	maxHorizonDays     = 730
	// maxInstances caps the instances written per run (earliest first); a feed with more is cut and says so on stderr.
	maxInstances = 5000
	// revalidateAfter is how long a conditional request (If-None-Match) may stand in for a full expansion: the window
	// moves every day, so at least once a day the feed is fetched and expanded in full even when unchanged.
	revalidateAfter = 24 * time.Hour
	defaultOutputMB = 32
	maxTitleInCursor = 80
)

// Input is the Source contract input on stdin.
type Input struct {
	Cursor string `json:"cursor"`
	Config Config `json:"config"`
}

// Config is the registration's configuration.
type Config struct {
	URL         string `json:"url"`                    // http, https, webcal or webcals; required
	PastDays    int    `json:"past_days,omitempty"`    // days before today kept in the window, default 30
	HorizonDays int    `json:"horizon_days,omitempty"` // days after today expanded, default 365
	// MaxOutputMB is the kernel's max_source_output_mb (default 32): output stops at three quarters of it (§9.2).
	MaxOutputMB int `json:"max_output_mb,omitempty"`
}

type event struct {
	ID              string         `json:"id"`
	Type            string         `json:"type"`
	Subject         string         `json:"subject"`
	Summary         string         `json:"summary,omitempty"`
	Detail          string         `json:"detail,omitempty"`
	Link            string         `json:"link,omitempty"`
	OccurredAt      string         `json:"occurred_at"`
	CorrelationKeys []string       `json:"correlation_keys"`
	Sender          string         `json:"sender,omitempty"`
	MergeKey        string         `json:"merge_key,omitempty"`
	StartsAt        string         `json:"starts_at,omitempty"`
	EndsAt          string         `json:"ends_at,omitempty"`
	AllDay          bool           `json:"all_day,omitempty"`
	Headers         map[string]any `json:"headers,omitempty"`
}

// cursor is the program's own state between runs.
type cursor struct {
	V validators `json:"v,omitempty"`
	// At is when the feed was last expanded in full; a conditional request is sent only within revalidateAfter of it.
	At time.Time `json:"at,omitempty"`
	// Seen maps each instance's correlation key to its digest, start and title, for updates and cancellations.
	Seen map[string]seen `json:"seen,omitempty"`
}

type seen struct {
	H string `json:"h"`
	S int64  `json:"s"` // start, Unix seconds
	T string `json:"t,omitempty"`
}

type runErr struct {
	exit int
	msg  string
}

func (e *runErr) Error() string { return e.msg }

func fail(exit int, f string, a ...any) error { return &runErr{exit, fmt.Sprintf(f, a...)} }

// now is the clock; tests fix it.
var now = time.Now

// Run performs one pull and returns the exit code; diagnostics go to stderr, stdout is written only on success.
func Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) int {
	out, err := pull(ctx, stdin, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		var re *runErr
		if errors.As(err, &re) {
			return re.exit
		}
		return ExitTransient
	}
	_, _ = stdout.Write(out)
	return ExitOK
}

func pull(ctx context.Context, stdin io.Reader, stderr io.Writer) ([]byte, error) {
	var in Input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return nil, fail(ExitBadConfig, "stdin is not valid JSON: %v", err)
	}
	u, err := normalizeURL(in.Config.URL)
	if err != nil {
		return nil, fail(ExitBadConfig, "%v", err)
	}
	if allowCIDRs, err = parseAllowCIDRs(os.Getenv(EnvAllowCIDRs)); err != nil {
		return nil, fail(ExitBadConfig, "%v", err)
	}
	past, horizon := in.Config.PastDays, in.Config.HorizonDays
	if past == 0 {
		past = defaultPastDays
	}
	if horizon == 0 {
		horizon = defaultHorizonDays
	}
	if past < 0 || past > maxPastDays {
		return nil, fail(ExitBadConfig, "config.past_days must be within 1..%d", maxPastDays)
	}
	if horizon < 0 || horizon > maxHorizonDays {
		return nil, fail(ExitBadConfig, "config.horizon_days must be within 1..%d", maxHorizonDays)
	}
	var cur cursor
	if in.Cursor != "" {
		if err := json.Unmarshal([]byte(in.Cursor), &cur); err != nil {
			return nil, fail(ExitBadConfig, "the cursor was not written by this program: %v", err)
		}
	}
	t := now()
	var cond *validators
	if !cur.At.IsZero() && t.Sub(cur.At) < revalidateAfter && (cur.V.ETag != "" || cur.V.LastModified != "") {
		cond = &cur.V
	}
	got, err := fetch(ctx, u, cond)
	if err != nil {
		return nil, err
	}
	if got.NotModified { // unchanged and expanded recently: nothing new, same cursor
		return cursorLine(nil, cur)
	}
	insts, skipped, err := parse(got.Body)
	if err != nil {
		return nil, fail(ExitTransient, "%s is not a valid iCalendar feed: %v", display(u), err)
	}
	if skipped > 0 {
		fmt.Fprintf(stderr, "skipped %d events that could not be read\n", skipped)
	}
	from, to := t.AddDate(0, 0, -past), t.AddDate(0, 0, horizon)
	var in2 []instance
	for _, x := range expandAll(insts, from, to, stderr) {
		if x.end.After(from) || (x.end.Equal(x.start) && !x.start.Before(from)) {
			in2 = append(in2, x)
		}
	}
	sort.SliceStable(in2, func(i, j int) bool { return in2[i].start.Before(in2[j].start) })
	if len(in2) > maxInstances {
		fmt.Fprintf(stderr, "the feed has %d instances in the window; only the first %d are kept\n", len(in2), maxInstances)
		in2 = in2[:maxInstances]
	}
	return emit(in2, cur, got.Validators, t, from, in.Config.MaxOutputMB)
}

// emit writes the changed instances and the cancellations, then the cursor. When the output budget runs out it stops;
// instances not written keep their old cursor entry and the next run expands in full again.
func emit(insts []instance, cur cursor, v validators, t, from time.Time, outMB int) ([]byte, error) {
	if outMB <= 0 {
		outMB = defaultOutputMB
	}
	batch := content.NewBatcher(outMB)
	next := cursor{V: v, At: t, Seen: map[string]seen{}}
	var b bytes.Buffer
	write := func(e event) (bool, error) {
		var line bytes.Buffer
		enc := json.NewEncoder(&line)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(e); err != nil {
			return false, fail(ExitTransient, "encoding an event failed: %v", err)
		}
		if !batch.Add(line.Len()) {
			return false, nil
		}
		b.Write(line.Bytes())
		return true, nil
	}
	full := true
	present := map[string]bool{}
	for _, x := range insts {
		present[x.key] = true
	}
	// Cancellations first: instances gone from the feed that would still be in the window.
	gone := make([]string, 0)
	for k := range cur.Seen {
		if !present[k] {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	for _, k := range gone {
		s := cur.Seen[k]
		if s.S < from.Unix() { // aged out of the window: forget it quietly
			continue
		}
		if !full {
			next.Seen[k] = s
			continue
		}
		start := time.Unix(s.S, 0).UTC()
		ok, err := write(event{ID: k + "#cancelled:" + s.H, Type: "event.cancelled", Subject: orUntitled(s.T), OccurredAt: start.Format(time.RFC3339),
			CorrelationKeys: []string{k}, MergeKey: k})
		if err != nil {
			return nil, err
		}
		if !ok {
			full = false
			next.Seen[k] = s
		}
	}
	for _, x := range insts {
		h := x.digest()
		old, had := cur.Seen[x.key]
		entry := seen{H: h, S: x.start.Unix(), T: clip(x.title, maxTitleInCursor)}
		if had && old.H == h {
			next.Seen[x.key] = entry
			continue
		}
		typ := "event.created"
		switch {
		case x.cancelled:
			typ = "event.cancelled"
			if !had { // never shown, nothing to take back
				continue
			}
		case had:
			typ = "event.updated"
		}
		if !full {
			if had {
				next.Seen[x.key] = old
			}
			continue
		}
		ok, err := write(x.event(typ, h))
		if err != nil {
			return nil, err
		}
		if !ok {
			full = false
			if had {
				next.Seen[x.key] = old
			}
			continue
		}
		next.Seen[x.key] = entry
	}
	if !full {
		next.At = time.Time{} // the rest is written by the next run, which must not be answered with 304
	}
	return cursorLine(b.Bytes(), next)
}

func cursorLine(events []byte, c cursor) ([]byte, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, fail(ExitTransient, "encoding the cursor failed: %v", err)
	}
	line, _ := json.Marshal(map[string]string{"cursor": string(raw)})
	return append(append(events, line...), '\n'), nil
}

// instance is one occurrence of an event.
type instance struct {
	key        string
	start, end time.Time
	allDay     bool
	cancelled  bool
	title      string
	location   string
	detail     string
	link       string
	organizer  string
	status     string
}

func (x instance) digest() string {
	h := sha256.Sum256([]byte(strings.Join([]string{x.title, x.startsAt(), x.endsAt(), x.location, x.detail, x.link, x.status, x.organizer}, "\x00")))
	return hex.EncodeToString(h[:8])
}

func (x instance) startsAt() string {
	if x.allDay {
		return x.start.Format(time.DateOnly)
	}
	return x.start.Format(time.RFC3339)
}

func (x instance) endsAt() string {
	if x.allDay {
		return x.end.Format(time.DateOnly)
	}
	if x.end.Equal(x.start) {
		return ""
	}
	return x.end.Format(time.RFC3339)
}

func (x instance) event(typ, h string) event {
	summary := x.startsAt()
	if e := x.endsAt(); e != "" && !x.allDay {
		summary += " – " + e
	}
	if x.location != "" {
		summary += " @ " + x.location
	}
	hs := []content.Header{{Name: "Start", Value: x.startsAt()}, {Name: "End", Value: x.endsAt()}, {Name: "Location", Value: x.location},
		{Name: "Organizer", Value: x.organizer}, {Name: "Status", Value: x.status}}
	return event{ID: x.key + "#" + h, Type: typ, Subject: orUntitled(x.title), Summary: clip(summary, 400), Detail: x.detail, Link: x.link,
		OccurredAt: x.start.UTC().Format(time.RFC3339), CorrelationKeys: []string{x.key}, Sender: x.organizer, MergeKey: x.key,
		StartsAt: x.startsAt(), EndsAt: x.endsAt(), AllDay: x.allDay, Headers: content.NormalizeHeaders(hs)}
}

func orUntitled(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(untitled)"
	}
	return s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
