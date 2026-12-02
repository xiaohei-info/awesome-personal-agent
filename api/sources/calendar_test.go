package sources

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const subscribed = `{"id":"src_hol","name":"Holidays","type":"pull","command":"fetch-feed","source_type":"calendar","schedule":"1h","timeout":60,"enabled":false,"config":{"url":"https://example.com/h.ics"}}`

// A subscribed calendar is a pull source set to "calendar only" (§9.3): only calendar sources may choose it, and
// GET /calendar/events lists its latest, non-cancelled entries in the date range; the range follows GET /items rules.
func TestCalendarEventsRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", subscribed); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register hook: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_hook", `{"handling_mode":"calendar_only"}`); r.Code != 400 {
		t.Fatalf("a non-calendar source cannot be calendar only: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_hol", `{"handling_mode":"calendar_only"}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"handling_mode":"calendar_only"`) {
		t.Fatalf("calendar only: %d %s", r.Code, r.Body)
	}
	src := domain.Source{ID: "src_hol"}
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		for _, ev := range []domain.SourceEvent{
			{ID: "a#1", Type: "event.created", Subject: "New Year", StartsAt: "2026-03-02", EndsAt: "2026-03-03", AllDay: true, CorrelationKeys: []string{"a|"}},
			{ID: "b#1", Type: "event.created", Subject: "Gone", StartsAt: "2026-03-03T09:00:00Z", CorrelationKeys: []string{"b|"}},
			{ID: "b#c", Type: "event.cancelled", Subject: "Gone", CorrelationKeys: []string{"b|"}},
			{ID: "c#1", Type: "event.created", Subject: "Far", StartsAt: "2026-06-01T09:00:00Z", CorrelationKeys: []string{"c|"}},
		} {
			ev.OccurredAt = e.now
			if err := runner.AppendInternal(tx, src, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := e.web("GET", "/v1/calendar/events?from=2026-03-01&to=2026-03-07", "")
	var out struct {
		Events    []runner.CalendarEntry `json:"events"`
		Today     string                 `json:"today"`
		UTCOffset string                 `json:"utc_offset"`
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil || len(out.Events) != 1 || out.Events[0].Title != "New Year" || !out.Events[0].AllDay ||
		out.Today == "" || out.UTCOffset == "" {
		t.Fatalf("events: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Observer), "GET", "/v1/calendar/events?from=2026-03-01&to=2026-03-07", ""); r.Code != 200 {
		t.Fatalf("observer reads the calendar: %d %s", r.Code, r.Body)
	}
	for _, q := range []string{"", "from=2026-03-01", "from=2026-03-07&to=2026-03-01", "from=2026-01-01&to=2026-04-01"} {
		if r := e.web("GET", "/v1/calendar/events?"+q, ""); r.Code != 400 {
			t.Fatalf("%q: %d %s", q, r.Code, r.Body)
		}
	}
}

// POST /sources/{id}/pull queues one pull now (202); while it is queued a second refresh answers 200 "already";
// a disabled source is 409, a webhook source 400; it is in "Handle source events" (open for an Agent by default) and
// a read-only key cannot do it.
func TestPullRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", subscribed); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_hol/pull", ""); r.Code != 409 {
		t.Fatalf("disabled: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_hol", `{"enabled":true}`); r.Code != 200 {
		t.Fatalf("enable: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_hol/pull", ""); r.Code != 202 || !strings.Contains(r.Body.String(), `"run":"run_`) {
		t.Fatalf("pull: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_hol/pull", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"already":true`) {
		t.Fatalf("second pull: %d %s", r.Code, r.Body)
	}
	if e.events(runner.EvPullRequested) != 1 {
		t.Fatalf("one audit record per queued pull, got %d", e.events(runner.EvPullRequested))
	}
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register hook: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_hook/pull", ""); r.Code != 400 {
		t.Fatalf("webhook: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Delegate), "POST", "/v1/sources/src_hol/pull", ""); r.Code != 200 {
		t.Fatalf("an agent may refresh: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Observer), "POST", "/v1/sources/src_hol/pull", ""); r.Code != 403 {
		t.Fatalf("an observer key may not: %d %s", r.Code, r.Body)
	}
}
