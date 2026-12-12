//go:build e2e

// Package feedkit is the shared environment of the feed acceptance packages (tests/e2e/feed, tests/e2e/feedgates):
// the feed executor double, the clock, Web and CLI calls, interests, editions, deliveries and script sources. It is
// test code only and is never imported by the apa binary or the kernel.
package feedkit

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

const (
	WaitMax = 90 * time.Second // a maintenance tick is one minute; waits that depend on it get one tick and a margin
	Day     = 24 * 60 * 60     // seconds
	// MailBodyMark starts the private body of every event Mail queues: it must never reach a discovery prompt.
	MailBodyMark = "PRIVATE-MAIL-BODY-"
)

// Exit codes (Appendix B.1).
const (
	ExitUsage    = 2
	ExitConflict = 6
	ExitTier     = 23
)

// Fx is one acceptance environment (baseline.Setup) with acc-feed-stub as the everyday executor.
type Fx struct {
	*baseline.Env
	t       *testing.T
	offset  int64           // seconds the test clock was moved (kernel time = wall time + offset)
	seenRun map[string]bool // STUB_HARNESS save directories already read
	queues  map[string]string
	seq     int
}

// Setup builds the environment; every test gets its own APA_HOME and apa serve.
func Setup(t *testing.T) *Fx {
	t.Helper()
	f := &Fx{Env: baseline.Setup(t), t: t, seenRun: map[string]bool{}, queues: map[string]string{}}
	f.declareFeedHarness()
	return f
}

// ---- clock, steps, calls ----

// Advance moves the test clock forward and signs in again (a session does not outlive a long jump).
func (f *Fx) Advance(sec int64) {
	f.t.Helper()
	f.TCAdvance(sec)
	f.offset += sec
	f.WebLogin()
}

// Now is the kernel's current time.
func (f *Fx) Now() time.Time { return time.Now().Add(time.Duration(f.offset) * time.Second) }

// At is hour:00 local time, days after the kernel's current local date.
func (f *Fx) At(days, hour int) time.Time {
	y, m, d := f.Now().Date()
	return time.Date(y, m, d+days, hour, 0, 0, 0, time.Local)
}

// Yearly is a schedule that never fires within a test (its next firing is about six months after the kernel's current
// date, past every clock move a test makes): research batches start by Run once now and by relay only.
func (f *Fx) Yearly() string { return fmt.Sprintf("0 3 15 %d *", (f.Now().Month()+5)%12+1) }

// MoveTo moves the test clock to t (forward only).
func (f *Fx) MoveTo(t time.Time) {
	f.t.Helper()
	sec := int64(time.Until(t).Seconds()) - f.offset
	if sec <= 0 {
		f.t.Fatalf("moveTo %v: the clock only moves forward (now %v)", t, f.Now())
	}
	f.Advance(sec)
}

// Step runs one acceptance step as a subtest; a failed step stops the steps after it.
func (f *Fx) Step(name string, fn func(t *testing.T)) {
	f.t.Helper()
	parent := f.t
	ok := parent.Run(name, func(t *testing.T) {
		f.t, f.Env.T = t, t
		defer func() { f.t, f.Env.T = parent, parent }()
		fn(t)
	})
	if !ok {
		parent.Fatalf("%s failed; later steps do not start", name)
	}
}

// ApaWant runs apa with token and fails unless it exits with want.
func (f *Fx) ApaWant(token string, want int, args ...string) baseline.Result {
	f.t.Helper()
	r := f.Apa(token, "", args...)
	if r.Code != want {
		f.t.Fatalf("apa %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.Code, want, r.Stdout, r.Stderr)
	}
	return r
}

// WebWant calls the API as the owner signed in on the Web; path is under /v1.
func (f *Fx) WebWant(method, path, body string, want int) string {
	f.t.Helper()
	r := f.Web(method, "/v1"+path, body)
	if r.Code != want {
		f.t.Fatalf("Web %s %s: HTTP %d, want %d: %s", method, path, r.Code, want, r.Body)
	}
	return r.Body
}

// Until waits up to WaitMax for cond.
func (f *Fx) Until(what string, cond func() bool) {
	f.t.Helper()
	if !f.WaitFor(WaitMax, cond) {
		f.t.Fatalf("not within %v: %s\n%s", WaitMax, what, f.ServiceLog())
	}
}

// Decode parses s as JSON into T.
func Decode[T any](t testing.TB, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not the JSON expected: %v\n%.800s", err, s)
	}
	return v
}

// IDOf is the id field of a JSON object.
func IDOf(t testing.TB, s string) string {
	t.Helper()
	id := Decode[struct {
		ID string `json:"id"`
	}](t, s).ID
	if id == "" {
		t.Fatalf("no id in %.500s", s)
	}
	return id
}

// JS is v as JSON.
func JS(v any) string { b, _ := json.Marshal(v); return string(b) }

// ---- items ----

// Item is an item as the CLI and the Web read it (only the fields these tests use).
type Item struct {
	ID     string         `json:"id"`
	Kind   string         `json:"kind"`
	Title  string         `json:"title"`
	Body   string         `json:"body"`
	Phase  string         `json:"phase"`
	Spec   map[string]any `json:"spec"`
	Origin *struct {
		Source string `json:"source"`
		Ref    string `json:"ref"`
	} `json:"origin"`
	Ask      any            `json:"ask"`
	Proposal map[string]any `json:"proposal"`
	Updated  time.Time      `json:"updated_at"`
}

// Show reads an item in full (apa item show --full, observer key).
func (f *Fx) Show(id string) Item {
	f.t.Helper()
	return Decode[struct {
		Item Item `json:"item"`
	}](f.t, f.ApaWant(f.OBS, 0, "item", "show", id, "--full").Stdout).Item
}

// List reads GET /items with query (the Web session).
func (f *Fx) List(query string) []Item {
	f.t.Helper()
	return Decode[struct {
		Items []Item `json:"items"`
	}](f.t, f.WebWant("GET", "/items?limit=500&"+query, "", 200)).Items
}

// Interests are all interests, as the Feed page lists them.
func (f *Fx) Interests() []Item { f.t.Helper(); return f.List("kind=interest") }

// OpenInterest creates an open interest as the owner does on the Feed page.
func (f *Fx) OpenInterest(title, body string, spec map[string]any) string {
	f.t.Helper()
	in := map[string]any{"kind": "interest", "phase": "open", "title": title}
	if body != "" {
		in["body"] = body
	}
	if spec != nil {
		in["spec"] = spec
	}
	r := f.Web("POST", "/v1/items", JS(in))
	if r.Code != 200 && r.Code != 201 {
		f.t.Fatalf("create interest %q: HTTP %d %s", title, r.Code, r.Body)
	}
	return IDOf(f.t, r.Body)
}

// Transition moves an item as the owner on the Web.
func (f *Fx) Transition(id, to, reason string) {
	f.t.Helper()
	f.WebWant("POST", "/items/"+id+"/transition", JS(map[string]string{"to": to, "reason": reason}), 200)
}

// Expiry is spec.expires_at of an interest.
func Expiry(t testing.TB, it Item) time.Time {
	t.Helper()
	s, _ := it.Spec["expires_at"].(string)
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("interest %s has no spec.expires_at: %v", it.ID, it.Spec)
	}
	return at
}

// Near reports whether a is within a minute of b (RFC 3339 drops sub-seconds; the CLI and the run take a moment).
func Near(a, b time.Time) bool { d := a.Sub(b); return d > -time.Minute && d < time.Minute }

// Strs reads a JSON array of strings.
func Strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// ---- audit events ----

// Event is one audit event (GET /audit/events).
type Event struct {
	Seq     int64          `json:"seq"`
	Type    string         `json:"type"`
	Object  string         `json:"object"`
	Reason  string         `json:"reason"`
	Payload map[string]any `json:"payload"`
	Actor   struct {
		Type      string `json:"type"`
		Principal string `json:"principal"`
	} `json:"actor"`
}

// Events are the audit events of object (empty: all) of type typ (empty: all).
func (f *Fx) Events(object, typ string) []Event {
	f.t.Helper()
	q := url.Values{"limit": {"500"}}
	if object != "" {
		q.Set("object", object)
	}
	if typ != "" {
		q.Set("type", typ)
	}
	return Decode[struct {
		Events []Event `json:"events"`
	}](f.t, f.WebWant("GET", "/audit/events?"+q.Encode(), "", 200)).Events
}

// Alerts are the health alerts with code recorded on object (a feed schedule).
func (f *Fx) Alerts(object, code string) []Event {
	f.t.Helper()
	var out []Event
	for _, e := range f.Events(object, "health.alert") {
		if e.Payload["code"] == code {
			out = append(out, e)
		}
	}
	return out
}

// ---- the feed: executor, schedule, editions ----

// FeedHarness is the executor of the feed and brief schedules: STUB_HARNESS in the mode FeedMode sets.
const FeedHarness = "acc-feed-stub"

// declareFeedHarness declares acc-feed-stub and makes it the everyday executor, so the feed and brief schedules run
// it. The wrapper reads its STUB_HARNESS mode and switches from a file: a run's child process does not inherit the
// kernel's environment. It writes back with its own Agent's key (APA_AGENT, §17.4).
func (f *Fx) declareFeedHarness() {
	f.t.Helper()
	f.FeedMode("feed", nil)
	wrapper := filepath.Join(f.Root, "acc-feed-harness.sh")
	script := fmt.Sprintf("#!/bin/sh\nexport APA_AGENT=%s\nexport STUB_HARNESS_APA=%q\nset -a\n. %q\nset +a\nexec %q \"$@\"\n",
		FeedHarness, f.Bin["apa"], filepath.Join(f.Root, "feed-mode.env"), f.Bin["stub-harness"])
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		f.t.Fatal(err)
	}
	decl := JS(map[string]any{"harness": FeedHarness, "headless": map[string]any{
		"command": []string{wrapper, "{prompt}"},
		"session": map[string]any{"extract": "$.session_id"},
		"access":  map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}},
	}})
	if r := f.Apa(f.DEL, decl, "declare", "-"); r.Code != 0 {
		f.t.Fatalf("apa declare: %d %s%s", r.Code, r.Stdout, r.Stderr)
	}
	f.WebWant("POST", "/settings/declarations/"+FeedHarness+"/1/confirm", "", 200)
	f.AgentKey(FeedHarness)
	f.WebWant("PUT", "/settings/policy", `{"default_executor":"`+FeedHarness+`","main_executor":"`+FeedHarness+`"}`, 200)
}

// FeedMode sets the STUB_HARNESS mode of the next runs and its switches (STUB_HARNESS_FEED_*).
func (f *Fx) FeedMode(mode string, env map[string]string) {
	f.t.Helper()
	b := strings.Builder{}
	fmt.Fprintf(&b, "STUB_HARNESS_MODE=%s\n", mode)
	for k, v := range env {
		fmt.Fprintf(&b, "%s=%s\n", k, v)
	}
	if err := os.WriteFile(filepath.Join(f.Root, "feed-mode.env"), []byte(b.String()), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// FeedOn turns on the feed as the Feed page does (one feed instance), with a schedule that never fires in the test.
func (f *Fx) FeedOn() string {
	f.t.Helper()
	r := f.Web("POST", "/v1/instances", JS(map[string]any{"pack": "feed", "params": map[string]any{"schedule": f.Yearly()}}))
	if r.Code != 200 && r.Code != 201 {
		f.t.Fatalf("turn on the feed: HTTP %d %s", r.Code, r.Body)
	}
	return IDOf(f.t, r.Body)
}

// Editions are the feed editions of inst, all phases, oldest first.
func (f *Fx) Editions(inst string) []Item {
	f.t.Helper()
	eds := f.List("kind=brief&origin_source=" + url.QueryEscape("instance:"+inst))
	slices.SortFunc(eds, func(a, b Item) int { return strings.Compare(a.Origin.Ref, b.Origin.Ref) })
	return eds
}

// RunOnce presses Run once now on a schedule (POST /instances/{id}/run, the owner's session).
func (f *Fx) RunOnce(inst string) {
	f.t.Helper()
	f.WebWant("POST", "/instances/"+inst+"/run", "", 202)
}

// Settled waits until inst has n editions and none is open (every batch settled, relaying done).
func (f *Fx) Settled(inst string, n int) []Item {
	f.t.Helper()
	var eds []Item
	f.Until(fmt.Sprintf("%d settled editions of %s", n, inst), func() bool {
		eds = f.Editions(inst)
		return len(eds) == n && !slices.ContainsFunc(eds, func(e Item) bool { return e.Phase == "open" })
	})
	return eds
}

// Skipped is how many rule.skipped inst recorded.
func (f *Fx) Skipped(inst string) int {
	f.t.Helper()
	n := 0
	for _, e := range f.Events("", "rule.skipped") {
		if strings.Contains(JS(e), inst) {
			n++
		}
	}
	return n
}

// InterestsMaterial is the research material section interests (§7.3): per interest only the keys research may send
// out, plus the blocked topics.
type InterestsMaterial struct {
	Interests []map[string]json.RawMessage `json:"interests"`
	Blocked   []string                     `json:"blocked_topics"`
}

// Materials returns the sections named section of the STUB_HARNESS runs not read before, in no particular order.
func (f *Fx) Materials(section string) []string {
	f.t.Helper()
	var out []string
	dirs, _ := filepath.Glob(filepath.Join(f.Home, "runs", "*", "stub-harness-saved"))
	for _, d := range dirs {
		if f.seenRun[d] {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(d, "materials.json"))
		if err != nil {
			continue
		}
		f.seenRun[d] = true
		var m struct {
			Materials []struct{ Name, Body string }
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			f.t.Fatalf("materials.json: %v", err)
		}
		for _, x := range m.Materials {
			if x.Name == section {
				out = append(out, x.Body)
			}
		}
	}
	return out
}

// ---- deliveries ----

// Delivery is one delivery as the Web unread list and the channel ext read it.
type Delivery struct {
	ID         string `json:"id"`
	Item       string `json:"item"`
	Class      string `json:"class"`
	State      string `json:"state"`
	Suppressed string `json:"suppressed"`
	Version    int64  `json:"version"`
	Content    struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"content"`
}

// NoticesTo routes the row feed_notice (and only it) to user ("default" with no default channel is Web unread,
// "channel:acc-chan" the channel ext with CHAN), with the merge window off and the rest of disturb as given.
func (f *Fx) NoticesTo(user string, disturb map[string]any) {
	f.t.Helper()
	d := f.Disturb()
	m, _ := d["delivery"].(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	rows, _ := m["rows"].(map[string]any)
	if rows == nil {
		rows = map[string]any{}
	}
	rows["feed_notice"] = map[string]any{"agent": "off", "user": user}
	m["rows"], m["default_channel"] = rows, ""
	delete(m, "delivery_saved")
	d["delivery"], d["merge_window_sec"] = m, 0
	for k, v := range disturb {
		d[k] = v
	}
	f.WebWant("PUT", "/settings/policy", JS(map[string]any{"disturb": d}), 200)
}

// Disturb is the effective disturb section as the settings page reads it.
func (f *Fx) Disturb() map[string]any {
	f.t.Helper()
	return Decode[struct {
		Disturb map[string]any `json:"disturb"`
	}](f.t, f.WebWant("GET", "/settings/policy", "", 200)).Disturb
}

// Unread is the owner's Web unread.
func (f *Fx) Unread() []Delivery {
	f.t.Helper()
	return Decode[struct {
		Deliveries []Delivery `json:"deliveries"`
	}](f.t, f.WebWant("GET", "/deliveries/unread", "", 200)).Deliveries
}

// FeedUnread are the Web unread feed notices.
func (f *Fx) FeedUnread() []Delivery {
	f.t.Helper()
	var out []Delivery
	for _, d := range f.Unread() {
		if strings.HasPrefix(d.ID, "feed:") {
			out = append(out, d)
		}
	}
	return out
}

// Claim long-polls the channel acc-chan once with its ext key and acknowledges what it got, as the channel ext does
// after sending; nil when nothing is there.
func (f *Fx) Claim(waitSec int) *Delivery {
	f.t.Helper()
	r := f.APIRaw("GET", fmt.Sprintf("/v1/deliveries/next?wait=%d", waitSec), "", f.CHAN)
	switch r.Code {
	case 204:
		return nil
	case 200:
		d := Decode[Delivery](f.t, r.Body)
		if a := f.APIRaw("POST", "/v1/deliveries/"+d.ID+"/ack", fmt.Sprintf(`{"version":%d,"external_ref":"acc-chan-msg-%s"}`, d.Version, d.ID), f.CHAN); a.Code >= 300 {
			f.t.Fatalf("ack %s: HTTP %d %s", d.ID, a.Code, a.Body)
		}
		return &d
	}
	f.t.Fatalf("claim: HTTP %d %s", r.Code, r.Body)
	return nil
}

// ---- sources (the source handling line) ----

// sourceScript prints the queued events of its directory once each, then the cursor.
const sourceScript = `#!/bin/sh
Q="$1"
for f in "$Q"/in/*.jsonl; do
  [ -e "$f" ] || continue
  cat "$f"
  mv "$f" "$Q/done/"
done
echo '{"cursor":"c'"$(ls "$Q/done" | wc -l | tr -d ' ')"'"}'
`

// RegisterSource registers a script source pulled every second (default project acc-open).
func (f *Fx) RegisterSource(id string) {
	f.t.Helper()
	q := filepath.Join(f.Root, "src-"+id)
	for _, d := range []string{"in", "done"} {
		if err := os.MkdirAll(filepath.Join(q, d), 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	script := filepath.Join(q, "source.sh")
	if err := os.WriteFile(script, []byte(sourceScript), 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.queues[id] = q
	f.WebWant("POST", "/sources", JS(map[string]any{"id": id, "name": id, "type": "script", "source_type": "acc",
		"command": script + " " + q, "schedule": "1s", "timeout": 30, "default_project": f.Projects["acc-open"]}), 201)
}

// Mail queues one event of src from sender, occurring at at, with the private body MailBodyMark+id (as its summary
// and its original); it returns the event's id at the source.
func (f *Fx) Mail(src, sender, subject string, at time.Time) string {
	f.t.Helper()
	f.seq++
	id := fmt.Sprintf("m%03d", f.seq)
	body := MailBodyMark + id
	b, _ := json.Marshal(map[string]any{"id": id, "type": "acc.mail", "subject": subject, "sender": sender,
		"sender_verified": true, "occurred_at": at.UTC().Format(time.RFC3339), "summary": body,
		"original": map[string]string{"media_type": "text/plain", "text": body}})
	q := f.queues[src]
	tmp := filepath.Join(q, "tmp-"+id)
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(q, "in", fmt.Sprintf("%04d.jsonl", f.seq))); err != nil {
		f.t.Fatal(err)
	}
	return id
}

type srcEvent struct {
	ID          string `json:"id"`
	Disposition string `json:"disposition"`
	DedupeKey   struct {
		EventID string `json:"event_id"`
	} `json:"dedupe_key"`
}

// Handled waits until every event of src (ids at the source) is pulled and handled, and returns their ledger ids.
func (f *Fx) Handled(src string, ids ...string) []string {
	f.t.Helper()
	var out []string
	f.Until(fmt.Sprintf("events %v of %s handled", ids, src), func() bool {
		evs := Decode[struct {
			Events []srcEvent `json:"events"`
		}](f.t, f.WebWant("GET", "/sources/"+src+"/events?limit=500", "", 200)).Events
		out = out[:0]
		for _, id := range ids {
			i := slices.IndexFunc(evs, func(e srcEvent) bool { return e.DedupeKey.EventID == id })
			if i < 0 || evs[i].Disposition == "" || evs[i].Disposition == "pending" {
				return false
			}
			out = append(out, evs[i].ID)
		}
		return true
	})
	return out
}
