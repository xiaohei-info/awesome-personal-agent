package runner

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// settle hands the runner a successful run of src whose stdout is lines (no process: the result path only).
func (e *env) settle(src string, n int, lines ...string) {
	e.t.Helper()
	zero := 0
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	now := e.Now()
	res := proc.Result{Run: domain.Run{ID: fmt.Sprintf("run_t%d", n), Category: domain.RunSource, Target: src, State: domain.RunSucceeded,
		ExitCode: &zero, FinishedAt: &now}, Stdout: []byte(out)}
	if err := e.r.Handle(bg, res); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) targets(src string) map[string]TargetRow {
	e.t.Helper()
	out := map[string]TargetRow{}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		rows, err := Targets(tx, src)
		for _, r := range rows {
			out[r.Target] = r
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) stdin(src string) (doc stdinDoc) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) error {
		s, err := registry.Get(tx, src)
		if err != nil {
			return err
		}
		_, spec, err := e.r.pullPlan(tx, s, Stats{}, e.Now())
		if err != nil {
			return err
		}
		return json.Unmarshal(spec.Stdin, &doc)
	}); err != nil {
		e.t.Fatal(err)
	}
	return doc
}

func (e *env) typesOn(object string) (out []string) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, object)
		for _, en := range es {
			out = append(out, en.Event.Type)
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func count(xs []string, x string) (n int) {
	for _, s := range xs {
		if s == x {
			n++
		}
	}
	return
}

// gone or denied quarantines at once; transient three times in a row quarantines; ok resets the count; a quarantined
// target is left out of stdin and probed once every 24 hours; a successful probe restores it (§9.2).
func TestSourceTargetsQuarantineProbeAndRestore(t *testing.T) {
	e := setup(t, defaults())
	e.register("src_chat", "/bin/true", nil)
	last := func(ts string) string { return `{"cursor":"c","targets":` + ts + `}` }

	e.settle("src_chat", 1, last(`[{"id":"g1","status":"transient","code":"PAGE_NOT_READY"},{"id":"g2","status":"gone"},{"id":"g3","status":"ok"}]`))
	ts := e.targets("src_chat")
	if ts["g1"].State != TargetStateFailing || ts["g1"].Fails != 1 || ts["g2"].State != TargetStateQuarantined || ts["g3"].State != TargetStateOK {
		t.Fatalf("after one run: %+v", ts)
	}
	e.advance(time.Minute)
	e.settle("src_chat", 2, last(`[{"id":"g1","status":"transient","code":"PAGE_NOT_READY"}]`))
	e.advance(time.Minute)
	e.settle("src_chat", 3, last(`[{"id":"g1","status":"ok"}]`)) // ok in between: the count starts again
	if ts = e.targets("src_chat"); ts["g1"].State != TargetStateOK || ts["g1"].Fails != 0 {
		t.Fatalf("ok resets the count: %+v", ts["g1"])
	}
	for i := 4; i <= 6; i++ {
		e.advance(time.Minute)
		e.settle("src_chat", i, last(`[{"id":"g1","status":"transient","code":"PAGE_NOT_READY"}]`))
	}
	ts = e.targets("src_chat")
	if ts["g1"].State != TargetStateQuarantined || ts["g1"].Code != "PAGE_NOT_READY" || ts["g1"].Since == nil {
		t.Fatalf("three transient reports in a row quarantine: %+v", ts["g1"])
	}
	if got := count(e.typesOn("src_chat"), domain.EvSourceTargetQuarantined); got != 2 {
		t.Errorf("source.target_quarantined = %d, want 2 (g2 at once, g1 on the third)", got)
	}

	// stdin: both quarantined targets are skipped; none is due for a probe yet.
	doc := e.stdin("src_chat")
	if !slices.Equal(doc.SkipTargets, []string{"g1", "g2"}) || len(doc.ProbeTargets) != 0 {
		t.Fatalf("stdin skip %v probe %v", doc.SkipTargets, doc.ProbeTargets)
	}
	e.advance(TargetProbeEvery - 3*time.Minute) // g2 is due (quarantined first), g1 not yet
	if doc = e.stdin("src_chat"); !slices.Equal(doc.ProbeTargets, []string{"g2"}) {
		t.Fatalf("probe after 24 hours: %v", doc.ProbeTargets)
	}
	e.settle("src_chat", 7, last(`[{"id":"g2","status":"ok"}]`))
	if ts = e.targets("src_chat"); ts["g2"].State != TargetStateOK {
		t.Fatalf("a successful probe restores: %+v", ts["g2"])
	}
	if got := count(e.typesOn("src_chat"), domain.EvSourceTargetRestored); got != 1 {
		t.Errorf("source.target_restored = %d, want 1", got)
	}

	// The same report again changes nothing and records nothing.
	before := len(e.typesOn("src_chat"))
	e.settle("src_chat", 8, last(`[{"id":"g2","status":"ok"}]`))
	if after := len(e.typesOn("src_chat")); after != before {
		t.Errorf("an unchanged target recorded events: %d -> %d", before, after)
	}
}

// A last line that also carries malformed targets keeps its cursor; the bad entries are left out.
func TestBadTargetsKeepTheCursor(t *testing.T) {
	p := parse([]byte(`{"cursor":"c1","targets":[{"id":"ok1","status":"ok"},{"id":"","status":"ok"},{"id":"x","status":"weird"},{"id":"has space","status":"gone"}]}`+"\n"), 1<<20)
	if !p.cursorOK || p.cursor != "c1" || len(p.targets) != 1 || p.targets[0].ID != "ok1" {
		t.Fatalf("parsed %+v", p)
	}
	if p := parse([]byte(`{"cursor":"c1","other":1}`+"\n"), 1<<20); p.cursorOK {
		t.Errorf("an unknown key beside the cursor is not a cursor line")
	}
	if p := parse([]byte(`{"id":"e1","type":"pr.updated","subject":"s","occurred_at":"2026-03-01T00:00:00Z","version":"a b"}`+"\n"+`{"cursor":"c"}`+"\n"), 1<<20); len(p.rejects) != 1 {
		t.Errorf("a version with whitespace is rejected: %+v", p)
	}
}

// The owner lifts a quarantine, or excludes the target through the source's own exclusion field (§9.2).
func TestOwnerRestoresOrExcludesATarget(t *testing.T) {
	e := setup(t, defaults())
	e.r.o.ExcludeField = func(s domain.Source) string {
		if s.ID == "src_chat" {
			return "exclude_chats"
		}
		return ""
	}
	e.register("src_chat", "/bin/true", m{"config": m{"exclude_chats": []string{"g0"}}})
	e.register("src_other", "/bin/true", nil)
	e.settle("src_chat", 1, `{"cursor":"c","targets":[{"id":"g1","status":"gone"},{"id":"g2","status":"denied"}]}`)
	e.settle("src_other", 2, `{"cursor":"c","targets":[{"id":"h1","status":"gone"}]}`)

	do := func(cmd, src, target string) error {
		_, err := e.x.Do(bg, command.Request{Identity: owner, Command: cmd, Input: js(m{"id": src, "target": target})})
		return err
	}
	if err := do(CmdTargetRestore, "src_chat", "g1"); err != nil {
		t.Fatal(err)
	}
	if ts := e.targets("src_chat"); ts["g1"].State != TargetStateOK {
		t.Fatalf("restored: %+v", ts["g1"])
	}
	if err := do(CmdTargetRestore, "src_chat", "g1"); err == nil {
		t.Error("restoring a target that is not quarantined must fail")
	}
	if err := do(CmdTargetExclude, "src_chat", "g2"); err != nil {
		t.Fatal(err)
	}
	s, _ := e.source("src_chat")
	var cfg struct {
		Exclude []string `json:"exclude_chats"`
	}
	if err := json.Unmarshal(s.Config, &cfg); err != nil || !slices.Equal(cfg.Exclude, []string{"g0", "g2"}) {
		t.Fatalf("exclude_chats = %s", s.Config)
	}
	if _, ok := e.targets("src_chat")["g2"]; ok {
		t.Error("an excluded target leaves source_target")
	}
	if got := count(e.typesOn("src_chat"), registry.EvUpdated); got != 1 {
		t.Errorf("exclusion goes through the source configuration (source.updated = %d)", got)
	}
	var de *domain.Error
	if err := do(CmdTargetExclude, "src_other", "h1"); err == nil || !asErr(err, &de) || de.Code != domain.CodeInvalidRequest {
		t.Errorf("a source without an exclusion field cannot exclude: %v", err)
	}
}

func asErr(err error, de **domain.Error) bool {
	e, ok := err.(*domain.Error)
	*de = e
	return ok
}

// ok rows untouched for 30 days are purged; quarantined rows stay.
func TestExpireTargetsKeepsQuarantined(t *testing.T) {
	e := setup(t, defaults())
	e.register("src_chat", "/bin/true", nil)
	e.settle("src_chat", 1, `{"cursor":"c","targets":[{"id":"g1","status":"ok"},{"id":"g2","status":"gone"}]}`)
	var n int64
	if err := e.st.Update(bg, func(tx *store.Tx) (err error) {
		n, err = ExpireTargets(tx, e.Now().Add(time.Second))
		return
	}); err != nil {
		t.Fatal(err)
	}
	ts := e.targets("src_chat")
	if n != 1 || len(ts) != 1 || ts["g2"].State != TargetStateQuarantined {
		t.Fatalf("expired %d, left %+v", n, ts)
	}
}

// The health view lists quarantined targets through the partial index (no table scan).
func TestQuarantinedUsesPartialIndex(t *testing.T) {
	e := setup(t, defaults())
	if err := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query(`EXPLAIN QUERY PLAN ` + selectTargets + `INDEXED BY source_target_probe WHERE state = 'quarantined' ORDER BY since, source, target`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id, parent, unused int64
			var detail string
			if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			if detail == "SCAN source_target" {
				t.Errorf("plan scans the table: %s", detail)
			}
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

// Review Major #4: Held, read in the transaction of every item that ends (closure fingerprints), goes through the
// partial index sources_runner_event_item in seq order: no table scan, no temporary sort.
func TestHeldUsesItemIndex(t *testing.T) {
	st := queueStore(t, 3)
	if err := st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query("EXPLAIN QUERY PLAN SELECT seq, "+eventCols+" FROM sources_runner_event "+heldWhere+" ORDER BY seq",
			"itm_1", string(domain.DispositionProposed), string(domain.DispositionAttached))
		if err != nil {
			return err
		}
		defer r.Close()
		var plan []string
		for r.Next() {
			var id, parent, unused int64
			var detail string
			if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		p := strings.Join(plan, "; ")
		t.Logf("Held plan: %s", p)
		if !strings.Contains(p, "INDEX sources_runner_event_item") || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("Held plan %s, want the item index without a temporary sort", p)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
}
