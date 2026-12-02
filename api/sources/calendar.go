package sources

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/search"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// pull: POST /sources/{id}/pull pulls the source now (source.pull, "Handle source events"). 202 with the queued run;
// a pull already queued or running answers 200 with "already": true.
func (a *api) pull(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	id, _ := json.Marshal(r.PathValue("id"))
	res, err := a.run(r, p, runner.CmdPull, map[string]json.RawMessage{"id": id}, false)
	if err != nil {
		return err
	}
	status := http.StatusAccepted
	var v runner.PullResult
	if json.Unmarshal(res.Value, &v) == nil && v.Already {
		status = http.StatusOK
	}
	return core.WriteJSON(w, status, res.Value)
}

// calendarEvents: GET /calendar/events?from=&to= lists the entries of "calendar only" sources overlapping the date range
// (inclusive, at most 62 days, host time zone — the same rules as GET /items?from=&to=). Each entry is the latest
// version of one calendar instance; cancelled ones are left out.
func (a *api) calendarEvents(w http.ResponseWriter, r *http.Request, _ *core.Principal) error {
	q := r.URL.Query()
	if err := search.CheckRange("from", "to", q.Get("from"), q.Get("to")); err != nil {
		return err
	}
	loc := time.Local
	f, _ := time.ParseInLocation(time.DateOnly, q.Get("from"), loc)
	t, _ := time.ParseInLocation(time.DateOnly, q.Get("to"), loc)
	var out []runner.CalendarEntry
	if err := a.st.View(r.Context(), func(tx *store.Tx) (err error) {
		out, err = runner.CalendarEntries(tx, f, t.AddDate(0, 0, 1), loc)
		return err
	}); err != nil {
		return err
	}
	now := clock.Now().In(loc)
	return core.WriteJSON(w, http.StatusOK, map[string]any{"events": out, "today": items.Today(now), "utc_offset": now.Format("-07:00")})
}
