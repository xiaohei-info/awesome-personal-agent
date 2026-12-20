package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Feed research (§7.3, W30): every test drives the command and service clock (e.at); the schedule is in UTC so days
// start at 00:00 UTC whatever the host's zone.
const (
	feedRule     = "feed/clock_rules/scheduled-feed"
	feedSchedule = "CRON_TZ=UTC 0 8 * * *"
	secretBody   = "PRIVATE-WHY-IT-MATTERS"
	secretEvt    = "evt_PRIVATE"
)

var day1 = time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)

// feedEnv is an instance of the feed pack with the everyday executor hx (the noOutcome double).
func feedEnv(t *testing.T) (*env, string) {
	e := setup(t)
	e.harness("hx", "noOutcome")
	e.setDailyExecutor("hx")
	return e, e.feedInstance(`{"schedule":"` + feedSchedule + `"}`)
}

func (e *env) feedInstance(params string) string {
	e.t.Helper()
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "instance.create", map[string]any{"pack": "feed", "params": json.RawMessage(params)}).Value, &ref)
	return ref.ID
}

// interests creates n open interests whose body and evidence must never reach the run. The evidence is written into the
// stored spec after creation (as an accepted discovery candidate carries it): creating an open interest with evidence
// goes through the discovery write checks, which a made-up event id would not pass.
func (e *env) interests(n int) []string {
	e.t.Helper()
	var ids []string
	for i := range n {
		var ref struct{ ID string }
		_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "interest", "title": fmt.Sprintf("topic %d", i), "phase": "open",
			"body": secretBody, "spec": map[string]any{"focus": "news", "avoid": "rumours"}}).Value, &ref)
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET data = json_set(data, '$.spec.evidence', json(?)) WHERE id = ?`, `["`+secretEvt+`"]`, ref.ID)
			return err
		}); err != nil {
			e.t.Fatal(err)
		}
		ids = append(ids, ref.ID)
	}
	return ids
}

// fire is one firing of the feed instance as the rules engine runs it: the gate, then create_item and call_agent.
// It returns the skip reason, or the edition and its run directory ("" when no run started).
func (e *env) fire(inst string) (skip, edition, runDir string) {
	e.t.Helper()
	var in instances.Instance
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { in, err = instances.Get(tx, inst); return })
	f := rules.Fired{ID: inst, Pack: "feed", Params: in.Params, Due: e.cmdClock()}
	do := []packs.Action{{"action": "create_item", "kind": "brief"}, {"action": "call_agent", "prompt": "write-feed"}}
	skip, err := e.svc.Gate(bg, feedRule, do, f)
	if err != nil || skip != "" {
		if err != nil {
			e.t.Fatal(err)
		}
		return skip, "", ""
	}
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "brief", "title": "资讯", "phase": "open",
		"origin": map[string]string{"source": domain.OriginInstancePrefix + inst}}).Value, &ref)
	it := e.item(ref.ID)
	c := rules.Call{Rule: feedRule, Action: do[1], Item: &it, Bound: true, Instance: &f,
		Do: func(cmd string, in any) (command.Result, error) { return e.do(owner, cmd, in) }}
	if err := e.svc.CallAgent(AgentOptions{})(bg, c); err != nil {
		e.t.Fatal(err)
	}
	for _, r := range e.runList() {
		if r.Run.Target == ref.ID {
			return "", ref.ID, filepath.Join(e.runs, r.Run.ID)
		}
	}
	return "", ref.ID, ""
}

// research lets the run of runDir write spec (built from the batch) with its own key, then end.
func (e *env) research(edition, runDir string, spec func(batch []string) map[string]any) {
	e.t.Helper()
	id := e.keyFor(runDir)
	e.must(id, "item.update", map[string]any{"id": edition, "spec": spec(e.batch(edition)), "reason": "research"})
	if err := os.WriteFile(filepath.Join(runDir, "go"), nil, 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.waitResult()
}

func (e *env) batch(edition string) []string {
	var sp feedSpec
	_ = json.Unmarshal(e.item(edition).Spec, &sp)
	return sp.Batch
}

// checkedAll is a valid result: every interest checked, one article on the first.
func checkedAll(batch []string) map[string]any {
	return map[string]any{"checked": batch, "sections": []map[string]any{{"interest": batch[0], "title": "News of " + batch[0], "body": "- it happened", "sources": []string{"https://example.org/" + batch[0]}}}}
}

func (e *env) alerts(inst string, code domain.NoticeCode) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, inst)
		for _, x := range es {
			var p map[string]any
			if x.Event.Type == domain.EvHealthAlert && json.Unmarshal(x.Event.Payload, &p) == nil && p["code"] == string(code) {
				out = append(out, p)
			}
		}
		return err
	})
	return out
}

func (e *env) relays(inst string) int {
	n := 0
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, inst)
		for _, x := range es {
			if x.Event.Type == instances.EvFired && x.Event.Actor.Principal == feedRelay.Actor.Principal {
				n++
			}
		}
		return err
	})
	return n
}

// Acceptance 2 and 6 (§7.3): 7 open interests run as batches of 3, 3 and 1, each relayed after the previous settles;
// none is researched twice within 20 hours, and the next day all are due again. The material holds only titles, focus,
// avoid, earlier titles and links and the blocked topics: no body, evidence or other ledger data.
func TestFeedWorksThroughDueInterestsInBatches(t *testing.T) {
	e, inst := feedEnv(t)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error {
			p.Interests = &policy.Interests{Discover: true, BlockedTopics: []string{" crypto "}}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	all := e.interests(7)
	e.at(day1)
	var seen []string
	for i, want := range []int{3, 3, 1} {
		skip, ed, dir := e.fire(inst)
		if skip != "" || dir == "" {
			t.Fatalf("batch %d: skip %q dir %q", i, skip, dir)
		}
		b := e.batch(ed)
		if len(b) != want {
			t.Fatalf("batch %d holds %d interests, want %d: %v", i, len(b), want, b)
		}
		for _, id := range b {
			if slices.Contains(seen, id) {
				t.Fatalf("interest %s researched twice in one day", id)
			}
		}
		seen = append(seen, b...)
		mats := read(t, filepath.Join(dir, "materials.json"))
		for _, never := range []string{secretBody, secretEvt, "evidence", "ledger_snapshot"} {
			if strings.Contains(mats, never) {
				t.Fatalf("the material carries %q: %s", never, mats)
			}
		}
		if !strings.Contains(mats, `\"blocked_topics\":[\"crypto\"]`) || !strings.Contains(mats, `\"focus\":\"news\"`) || !strings.Contains(mats, `\"avoid\":\"rumours\"`) {
			t.Fatalf("the material lacks focus, avoid or the blocked topics: %s", mats)
		}
		e.research(ed, dir, checkedAll)
		if it := e.item(ed); it.Phase != domain.PhaseDone || !slices.Equal(e.batch(ed), b) || it.Ask != nil {
			t.Fatalf("edition %d: %s ask %+v batch %v", i, it.Phase, it.Ask, e.batch(ed))
		}
		if got, want := e.relays(inst), min(i+1, 2); got != want {
			t.Fatalf("after batch %d: %d relays, want %d", i, got, want)
		}
	}
	slices.Sort(seen)
	if !slices.Equal(seen, func() []string { s := slices.Clone(all); slices.Sort(s); return s }()) {
		t.Fatalf("researched %v, want all of %v", seen, all)
	}
	e.at(day1.Add(19 * time.Hour))
	if skip, _, _ := e.fire(inst); !strings.Contains(skip, SkipNoDueInterest) {
		t.Fatalf("within the 20-hour cooldown: skip %q", skip)
	}
	e.at(day1.Add(24 * time.Hour))
	_, ed, dir := e.fire(inst)
	if dir == "" || len(e.batch(ed)) != 3 {
		t.Fatal("the next day the interests are due again")
	}
	if mats := read(t, filepath.Join(dir, "materials.json")); !strings.Contains(mats, "https://example.org/") {
		t.Fatalf("earlier articles come with their links: %s", mats)
	}
}

// Acceptance 3 (§7.3): no due interest, or an executor that cannot run, records only the skip: no edition, no run.
func TestFeedSkipsWithoutDueInterestOrExecutor(t *testing.T) {
	e, inst := feedEnv(t)
	e.at(day1)
	if skip, ed, _ := e.fire(inst); !strings.Contains(skip, SkipNoDueInterest) || ed != "" {
		t.Fatalf("no interests: skip %q edition %q", skip, ed)
	}
	e.interests(1)
	e.setDailyExecutor("")
	if skip, ed, _ := e.fire(inst); !strings.Contains(skip, SkipAgentNotReady) || ed != "" || len(e.runList()) != 0 {
		t.Fatalf("no executor: skip %q edition %q runs %d", skip, ed, len(e.runList()))
	}
}

// Acceptance 7 and 5 (§7.3, §6.14 item 20): empty sources, non-http links and checked outside the batch drop the
// edition with feed_result_invalid and ask nothing, and those interests come up again; an all-unable result settles the
// edition, records feed_research_unable with the executor and counts nothing as researched.
func TestFeedResultChecks(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	bad := map[string]func([]string) map[string]any{
		"sources_empty": func(b []string) map[string]any {
			return map[string]any{"checked": b, "sections": []map[string]any{{"interest": b[0], "title": "x", "body": "y", "sources": []string{}}}}
		},
		"source_not_http": func(b []string) map[string]any {
			return map[string]any{"checked": b, "sections": []map[string]any{{"interest": b[0], "title": "x", "body": "y", "sources": []string{"file:///etc/passwd"}}}}
		},
		"checked_outside_batch": func(b []string) map[string]any { return map[string]any{"checked": append(b, "itm_other")} },
	}
	for _, detail := range []string{"sources_empty", "source_not_http", "checked_outside_batch"} {
		_, ed, dir := e.fire(inst)
		if dir == "" {
			t.Fatalf("%s: the interest is due again after an invalid result", detail)
		}
		e.research(ed, dir, bad[detail])
		if it := e.item(ed); it.Phase != domain.PhaseDropped || it.Ask != nil {
			t.Fatalf("%s: edition %s ask %+v", detail, it.Phase, it.Ask)
		}
		got := e.alerts(inst, domain.NoticeFeedResultInvalid)
		if last := got[len(got)-1]; last["item"] != ed || last["dropped"] != true || last["params"].(map[string]any)["detail"] != detail {
			t.Fatalf("%s: alert %+v", detail, last)
		}
	}

	e2, inst2 := feedEnv(t)
	ids := e2.interests(2)
	e2.at(day1)
	_, ed, dir := e2.fire(inst2)
	e2.research(ed, dir, func(b []string) map[string]any { return map[string]any{"checked": []string{}, "unable": b} })
	if it := e2.item(ed); it.Phase != domain.PhaseDone {
		t.Fatalf("an all-unable result settles the edition: %s", it.Phase)
	}
	un := e2.alerts(inst2, domain.NoticeFeedResearchUnable)
	if len(un) != 1 || un[0]["params"].(map[string]any)["executor"] != "hx" || !strings.Contains(un[0]["params"].(map[string]any)["items"].(string), ids[0]) {
		t.Fatalf("feed_research_unable: %+v", un)
	}
	var v feedView
	_ = e2.st.View(bg, func(tx *store.Tx) (err error) {
		v, err = readFeed(tx, inst2, "", day1.Add(25*time.Hour), time.UTC)
		return
	})
	if len(v.last) != 0 || len(v.due) != 2 {
		t.Fatalf("unable interests are not researched: last %v due %d", v.last, len(v.due))
	}
}

// Acceptance 4 (§7.3): 3 batches in a row without progress stop relaying for the day with feed_drain_stopped (once);
// the next day starts again.
func TestFeedStopsAfterThreeBatchesWithoutProgress(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	empty := func(b []string) map[string]any {
		return map[string]any{"checked": b, "sections": []map[string]any{{"interest": b[0], "title": "x", "body": "y"}}}
	}
	for i := range 3 {
		_, ed, dir := e.fire(inst)
		if dir == "" {
			t.Fatalf("batch %d did not start", i)
		}
		e.research(ed, dir, empty)
	}
	if got := e.relays(inst); got != 2 {
		t.Fatalf("relays before the stop: %d", got)
	}
	if n := len(e.alerts(inst, domain.NoticeFeedDrainStopped)); n != 1 {
		t.Fatalf("feed_drain_stopped recorded %d times", n)
	}
	if err := e.svc.relay(bg, inst, "run_again"); err != nil || len(e.alerts(inst, domain.NoticeFeedDrainStopped)) != 1 || e.relays(inst) != 2 {
		t.Fatalf("a stopped day neither relays nor alerts again: %v", err)
	}
	e.at(day1.Add(24 * time.Hour))
	if _, _, dir := e.fire(inst); dir == "" {
		t.Fatal("the next day starts again")
	}
}

// Acceptance 1 (§13.6, Decision 130): an executor on another machine gets the material in its start prompt and no key;
// the kernel writes its report into the edition and the same checks apply.
func TestFeedOnAnotherMachine(t *testing.T) {
	e := setup(t)
	ids := e.interests(1)
	far := e.remote("hr", `{"outcome":"done","summary":"researched","spec":{"checked":["`+ids[0]+`"],"sections":[{"interest":"`+ids[0]+`","title":"T","body":"B","sources":["https://example.org/a"]}]}}`)
	inst := e.feedInstance(`{"schedule":"` + feedSchedule + `","executor":"` + far + `"}`)
	e.at(day1)
	_, ed, dir := e.fire(inst)
	res := e.waitResult()
	if dir == "" || res.Run.AgentSnapshot == nil || res.Run.AgentSnapshot.Executor != far {
		t.Fatalf("run %+v", res.Run)
	}
	if p := read(t, filepath.Join(dir, "prompt.seen")); !strings.Contains(p, ids[0]) || strings.Contains(p, secretBody) || strings.Contains(p, secretEvt) {
		t.Fatalf("the remote prompt carries the batch and nothing private: %s", p)
	}
	if args := read(t, filepath.Join(dir, "args")); strings.Contains(args, "APA_") {
		t.Fatalf("no key goes to another machine: %s", args)
	}
	if it := e.item(ed); it.Phase != domain.PhaseDone || !slices.Equal(e.batch(ed), ids) {
		t.Fatalf("the kernel writes the report: %s %s", it.Phase, it.Spec)
	}
}

// Acceptance 8 (§7.3): the brief's feed section lists the titles of articles completed within its window, so the same
// article is never in two briefs.
func TestBriefFeedSectionByWindow(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	_, ed, dir := e.fire(inst)
	e.research(ed, dir, checkedAll)
	done := e.item(ed).UpdatedAt
	section := func(since, until time.Time) []feedArticle {
		m, err := e.svc.feedSection(bg, window{Since: since, Until: until}, briefPlan{base: "http://web"})
		if err != nil {
			t.Fatal(err)
		}
		var out map[string][]feedArticle
		_ = json.Unmarshal([]byte(m.Body), &out)
		return out[feedBriefMaterial]
	}
	first := section(done.Add(-time.Hour), done.Add(time.Hour))
	if len(first) != 1 || first[0].Title == "" || len(first[0].Links) != 1 || first[0].Interest != "topic 0" {
		t.Fatalf("first brief: %+v", first)
	}
	if next := section(done.Add(time.Hour), done.Add(25*time.Hour)); len(next) != 0 {
		t.Fatalf("the next brief repeats it: %+v", next)
	}
	if p := policy.DefaultProactive(); p.PushTask("feed", "") {
		t.Fatal("task_push.feed is off by default")
	}
}

// The feed's reads go through indexes: editions by one range of items_origin, open interests by items_phase; neither
// scans items nor sorts in a temporary B-tree.
func TestFeedQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	explain := func(q string, args ...any) string {
		var plan []string
		if err := e.st.View(bg, func(tx *store.Tx) error {
			r, err := tx.Query("EXPLAIN QUERY PLAN "+q, args...)
			if err != nil {
				return err
			}
			defer r.Close()
			for r.Next() {
				var id, parent, notused int64
				var detail string
				if err := r.Scan(&id, &parent, &notused, &detail); err != nil {
					return err
				}
				plan = append(plan, detail)
			}
			return r.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return strings.Join(plan, "; ")
	}
	for q, want := range map[string]string{
		`SELECT data FROM items WHERE json_extract(data, '$.origin.source') = ? AND json_extract(data, '$.origin.ref') >= ? ORDER BY json_extract(data, '$.origin.ref'), id`: "USING INDEX items_origin",
		`SELECT data FROM items WHERE phase = ? AND kind = ? ORDER BY id`: "USING INDEX items_phase",
	} {
		plan := explain(q, "x", "y")
		if !strings.Contains(plan, want) || strings.Contains(plan, "SCAN items") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("%s\nplan: %s", q, plan)
		}
		t.Logf("EXPLAIN QUERY PLAN %s => %s", q, plan)
	}
}

// runError is the error the run's run.finished recorded on the edition.
func (e *env) runError(edition string) string {
	e.t.Helper()
	evs := e.agentEvents(edition)
	if len(evs) == 0 {
		e.t.Fatalf("%s has no run.finished", edition)
	}
	var p struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(evs[len(evs)-1].Payload, &p)
	return p.Error
}

func (e *env) lastInvalid(inst, edition, detail string) {
	e.t.Helper()
	got := e.alerts(inst, domain.NoticeFeedResultInvalid)
	if len(got) == 0 {
		e.t.Fatalf("%s: no feed_result_invalid", detail)
	}
	if last := got[len(got)-1]; last["item"] != edition || last["dropped"] != true || last["params"].(map[string]any)["detail"] != detail {
		e.t.Fatalf("%s: alert %+v", detail, last)
	}
}

// §6.14 item 20, §7.3: a feed edition never waits for the owner. A local run that asks a question (here one only the
// owner answers, a red-line class) or leaves the edition waiting has the edition dropped, the question cleared and feed_result_invalid
// recorded; its interests come up again in the relayed batch.
func TestFeedEditionLeftAskingOrWaitingIsDropped(t *testing.T) {
	e, inst := feedEnv(t)
	if err := decisions.Register(e.x); err != nil { // the run asks through decision.request, as apa ask does
		t.Fatal(err)
	}
	e.interests(1)
	e.at(day1)
	leave := map[string]func(id command.Identity, ed string){
		"ask_not_allowed": func(id command.Identity, ed string) {
			e.must(id, "decision.request", map[string]any{"id": ed, "reason": "unsure", "ask": map[string]any{"question": "Which club?",
				"class": string(domain.ClassSpend), "options": []map[string]string{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}}}})
			if it := e.item(ed); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || !it.Ask.PersonOnly() {
				t.Fatalf("the run's question: %s %+v", it.Phase, it.Ask)
			}
		},
		"phase_unexpected": func(id command.Identity, ed string) {
			e.must(id, "item.transition", map[string]any{"id": ed, "to": "waiting", "reason": "later",
				"waiting_on": map[string]any{"kind": "external", "ref": "a reply"}})
		},
	}
	for _, detail := range []string{"ask_not_allowed", "phase_unexpected"} {
		_, ed, dir := e.fire(inst)
		if dir == "" {
			t.Fatalf("%s: no run", detail)
		}
		leave[detail](e.keyFor(dir), ed)
		if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.waitResult()
		if it := e.item(ed); it.Phase != domain.PhaseDropped || it.Ask != nil {
			t.Fatalf("%s: edition %s ask %+v", detail, it.Phase, it.Ask)
		}
		e.lastInvalid(inst, ed, detail)
		if !strings.Contains(e.runError(ed), detail) {
			t.Fatalf("%s: run error %q", detail, e.runError(ed))
		}
	}
}

// §7.3, §13.6: a cross-host report that asks writes nothing and drops the edition (no needs_input); a report of
// blocked keeps its own reason on the run and in the alert's detail, drops the edition and relays the next batch.
func TestFeedOnAnotherMachineReportNotCounted(t *testing.T) {
	for _, c := range []struct{ name, report, detail, err string }{
		{"asks", `{"outcome":"done","summary":"s","spec":{"checked":[]},"ask":{"question":"Which?","options":["a","b"]}}`, "ask_not_allowed", ""},
		{"blocked", `{"outcome":"blocked","summary":"no web tools here"}`, "report_blocked", "no web tools here"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.interests(4)
			far := e.remote("hr", c.report)
			inst := e.feedInstance(`{"schedule":"` + feedSchedule + `","executor":"` + far + `"}`)
			e.at(day1)
			_, ed, dir := e.fire(inst)
			if dir == "" {
				t.Fatal("no run")
			}
			e.waitResult()
			if it := e.item(ed); it.Phase != domain.PhaseDropped || it.Ask != nil {
				t.Fatalf("edition %s ask %+v", it.Phase, it.Ask)
			}
			e.lastInvalid(inst, ed, c.detail)
			if got := e.runError(ed); got == "" || !strings.Contains(got, c.err) {
				t.Fatalf("the run keeps the report's reason: %q", got)
			}
			if e.relays(inst) != 1 {
				t.Fatalf("the next batch is relayed: %d", e.relays(inst))
			}
		})
	}
}

// §7.3: a result that checks nothing and reports nothing unable, or lists an interest as both, is invalid: the edition
// is dropped with feed_result_invalid instead of settling the batch for the day.
func TestFeedEmptyOrContradictoryResultIsInvalid(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	for detail, spec := range map[string]func([]string) map[string]any{
		"result_empty":       func([]string) map[string]any { return map[string]any{"checked": []string{}, "unable": []string{}} },
		"checked_and_unable": func(b []string) map[string]any { return map[string]any{"checked": b, "unable": b} },
	} {
		_, ed, dir := e.fire(inst)
		if dir == "" {
			t.Fatalf("%s: the interest is due again after an invalid result", detail)
		}
		e.research(ed, dir, spec)
		if it := e.item(ed); it.Phase != domain.PhaseDropped {
			t.Fatalf("%s: edition %s", detail, it.Phase)
		}
		e.lastInvalid(inst, ed, detail)
	}
}

// §7.3: pausing the feed (or deleting its schedule) stops relaying after the batch in flight.
func TestFeedRelayStopsWhenPaused(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	e.must(owner, "instance.toggle", map[string]any{"id": inst, "enabled": false})
	if err := e.svc.relay(bg, inst, "run_paused"); err != nil || e.relays(inst) != 0 {
		t.Fatalf("a paused feed relays: %v %d", err, e.relays(inst))
	}
	if err := e.svc.relay(bg, "ins_gone", "run_gone"); err != nil {
		t.Fatalf("a deleted schedule: %v", err)
	}
	e.must(owner, "instance.toggle", map[string]any{"id": inst, "enabled": true})
	if err := e.svc.relay(bg, inst, "run_on"); err != nil || e.relays(inst) != 1 {
		t.Fatalf("switched on again it relays: %v %d", err, e.relays(inst))
	}
}

// §7.3: interests_unchecked counts a never-researched interest from when it was last written, not from its expiry
// minus 14 days, skips expired ones, and never counts from before the schedule was switched on.
func TestFeedUncheckedAlert(t *testing.T) {
	e := setup(t)
	e.harness("hx", "noOutcome")
	e.setDailyExecutor("hx")
	e.at(day1.Add(-72 * time.Hour))
	inst := e.feedInstance(`{"schedule":"` + feedSchedule + `"}`)
	old := e.interests(1)[0] // open for 72 hours, never researched
	e.at(day1.Add(-time.Hour))
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "interest", "title": "soon", "phase": "open",
		"spec": map[string]any{"expires_at": day1.Add(48 * time.Hour).Format(time.RFC3339)}}).Value, &ref)
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "interest", "title": "expired", "phase": "open",
		"spec": map[string]any{"expires_at": day1.Add(-time.Minute).Format(time.RFC3339)}}).Value, &ref)
	e.at(day1)
	e.fire(inst)
	got := e.alerts(inst, domain.NoticeInterestsUnchecked)
	if len(got) != 1 || got[0]["params"].(map[string]any)["items"] != old {
		t.Fatalf("interests_unchecked: %+v (want only %s)", got, old)
	}

	// Switched on an hour ago: nothing is late yet, however long the interests have been open.
	e2 := setup(t)
	e2.harness("hx", "noOutcome")
	e2.setDailyExecutor("hx")
	e2.at(day1.Add(-72 * time.Hour))
	e2.interests(1)
	e2.at(day1.Add(-time.Hour))
	inst2 := e2.feedInstance(`{"schedule":"` + feedSchedule + `"}`)
	e2.at(day1)
	e2.fire(inst2)
	if got := e2.alerts(inst2, domain.NoticeInterestsUnchecked); len(got) != 0 {
		t.Fatalf("a feed switched on an hour ago: %+v", got)
	}
}

// §7.3: the brief's feed section keeps the newest feedBriefMax articles.
func TestBriefFeedSectionKeepsNewest(t *testing.T) {
	e, inst := feedEnv(t)
	e.interests(1)
	e.at(day1)
	_, ed, dir := e.fire(inst)
	e.research(ed, dir, func(b []string) map[string]any {
		var secs []map[string]any
		for i := range feedBriefMax + 5 {
			secs = append(secs, map[string]any{"interest": b[0], "title": fmt.Sprintf("a%02d", i), "body": "-", "sources": []string{"https://example.org/x"}})
		}
		return map[string]any{"checked": b, "sections": secs}
	})
	done := e.item(ed).UpdatedAt
	m, err := e.svc.feedSection(bg, window{Since: done.Add(-time.Hour), Until: done.Add(time.Hour)}, briefPlan{base: "http://web"})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string][]feedArticle
	_ = json.Unmarshal([]byte(m.Body), &out)
	if a := out[feedBriefMaterial]; len(a) != feedBriefMax || a[0].Title != "a05" || a[len(a)-1].Title != fmt.Sprintf("a%02d", feedBriefMax+4) {
		t.Fatalf("feed section: %d articles, %+v", len(a), a)
	}
}

// §7.3 (review minor): a run that moved its edition to done itself and then faulted still has the result checked;
// an invalid one drops the edition with feed_result_invalid, a valid one keeps it done.
func TestFeedFaultedAfterDoneStillChecked(t *testing.T) {
	for _, c := range []struct {
		name   string
		spec   func([]string) map[string]any
		phase  domain.Phase
		detail string
	}{
		{"invalid", func(b []string) map[string]any { return map[string]any{"checked": append(b, "itm_other")} }, domain.PhaseDropped, "checked_outside_batch"},
		{"valid", checkedAll, domain.PhaseDone, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.harness("hx", "noOutcomeFail")
			e.setDailyExecutor("hx")
			inst := e.feedInstance(`{"schedule":"` + feedSchedule + `"}`)
			e.interests(1)
			e.at(day1)
			_, ed, dir := e.fire(inst)
			if dir == "" {
				t.Fatal("no run")
			}
			id := e.keyFor(dir)
			e.must(id, "item.update", map[string]any{"id": ed, "spec": c.spec(e.batch(ed)), "reason": "research"})
			e.must(id, "item.transition", map[string]any{"id": ed, "to": "done", "reason": "researched", "evidence": "run result"})
			if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if r := e.waitResult(); r.Run.State == domain.RunSucceeded {
				t.Fatalf("the run should fault: %s", r.Run.State)
			}
			if it := e.item(ed); it.Phase != c.phase {
				t.Fatalf("edition %s, want %s", it.Phase, c.phase)
			}
			if c.detail != "" {
				e.lastInvalid(inst, ed, c.detail)
			} else if got := e.alerts(inst, domain.NoticeFeedResultInvalid); len(got) != 0 {
				t.Fatalf("a valid result raised feed_result_invalid: %+v", got)
			}
		})
	}
}
