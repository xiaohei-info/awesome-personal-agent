package flow

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// V2 (blueprint §8.2) scale: ten parent flows of plan-units, five of 200 units and five of 500 (about 4,000
// dependency edges), over a ledger with background items and events. Targets: materializing 500 units ≤ 2 s; one
// ready step (a unit done, the next started) p95 ≤ 50 ms; a 50-op revision ≤ 300 ms; the 500-unit plan view ≤ 150 ms
// and ≤ 100 KB gzipped; a parent's spec.flow ≤ 16 KB.
//
// By default the background is 10,000 items and 50,000 events and the timings are only reported; the release
// workflow sets APA_SCALE_FULL=1: 100,000 items, 500,000 events, and the timing targets are asserted. The sizes are
// always asserted. -short and the race detector skip it.
func TestScaleV2(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("V2 scale benchmark: slow, and its timings mean nothing under the race detector")
	}
	full := os.Getenv("APA_SCALE_FULL") == "1"
	assertTime := full
	nItems, nEvents := 10_000, 50_000
	if full {
		nItems, nEvents = 100_000, 500_000
	}
	e, proj := deliveryEnv(t)
	fillLedger(t, e, nItems, nEvents)
	within := func(what string, got, limit time.Duration) {
		t.Helper()
		t.Logf("%s: %v (target %v)", what, got, limit)
		if assertTime && got > limit {
			t.Errorf("%s took %v, target %v", what, got, limit)
		}
	}

	var big, small []string
	edges := 0
	for f := 0; f < 10; f++ {
		n := 200
		if f%2 == 1 {
			n = 500
		}
		var us []PlanUnit
		for i := 1; i <= n; i++ {
			u := PlanUnit{ID: fmt.Sprintf("u%03d", i), Title: fmt.Sprintf("unit %d", i), Brief: "build part of the orders service and its tests",
				Scope: []string{fmt.Sprintf("part%03d", i)}}
			switch {
			case n == 500 && i > 100: // 400 edges
				u.Deps = []string{fmt.Sprintf("u%03d", i-100)}
			case n == 200 && i > 2: // 396 edges
				u.Deps = []string{fmt.Sprintf("u%03d", i-1), fmt.Sprintf("u%03d", i-2)}
			}
			edges += len(u.Deps)
			us = append(us, u)
		}
		y := e.projectItem(proj, fmt.Sprintf("scale %d", f))
		e.startPlaybook(y, "plan-units")
		start := time.Now()
		e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan(us)})
		if n == 500 {
			within(fmt.Sprintf("materialize 500 units (flow %d)", f), time.Since(start), 2*time.Second)
			big = append(big, y)
		} else {
			small = append(small, y)
		}
		if got := len(e.units(y)); got != n {
			t.Fatalf("flow %d materialized %d units, want %d", f, got, n)
		}
	}
	t.Logf("%d parent flows, %d dependency edges, background %d items and %d events", len(big)+len(small), edges, nItems, nEvents)

	// Ready steps: deliver running units of a 500-unit flow one after the other. The ready step is the flow's step that
	// takes the signal of a unit that ended and starts the next ready unit: from the commit of the unit's last step to
	// the commit of its flow's next step.
	y := big[0]
	type stepCommit struct {
		at   time.Time
		flow string
	}
	var commits []stepCommit
	e.x.OnCommit(func(c command.Commit) {
		if c.Command == "flow.step" {
			commits = append(commits, stepCommit{time.Now(), c.Object})
		}
	})
	var steps, chains []time.Duration
	for len(steps) < 40 {
		var running []string
		for _, u := range e.units(y) {
			if u.State == UnitRunning {
				running = append(running, u.Item)
			}
		}
		if len(running) == 0 {
			t.Fatal("no unit running")
		}
		u := running[0]
		e.play(u, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
		e.play(u, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
		e.play(u, "review", Result{Conclusion: ResAdvance})
		tn := e.current(u)
		e.report(as(tn.Executor), tn.ID, Result{Conclusion: ResAdvance, Summary: "merged", Verification: "merged", Progress: Progress{Progressed: true}})
		commits = commits[:0]
		start := time.Now()
		e.sync()
		chains = append(chains, time.Since(start))
		var done time.Time
		for _, c := range commits {
			switch {
			case c.flow == u && done.IsZero():
				done = c.at
			case c.flow == y && !done.IsZero():
				steps = append(steps, c.at.Sub(done))
				done = time.Time{}
			}
		}
	}
	slices.Sort(steps)
	slices.Sort(chains)
	t.Logf("a unit's last report through its flow's ready step and the next unit's first turn: median %v p95 %v", chains[len(chains)/2], chains[len(chains)*95/100])
	within("ready step p95", steps[len(steps)*95/100], 50*time.Millisecond)

	// A revision of 50 ops by the owner on a 200-unit flow, applied at once.
	var ops []any
	for i := 0; i < 50; i++ {
		ops = append(ops, map[string]any{"op": OpAddUnit, "id": fmt.Sprintf("x%02d", i), "title": "more", "purpose": PurposeScope,
			"contract": testContract, "deps": []string{"u200"}, "scope": []string{fmt.Sprintf("extra%02d", i)}})
	}
	start := time.Now()
	e.must(ownerID, "flow.amend", map[string]any{"id": small[0], "base_rev": 1, "ops": ops, "reason": "fifty more"})
	e.sync()
	within("50-op revision", time.Since(start), 300*time.Millisecond)
	if got := len(e.units(small[0])); got != 250 {
		t.Fatalf("after the revision: %d units", got)
	}

	// The plan view of a 500-unit flow, as GET /flows/{id}/plan?limit=500 serves it.
	var body []byte
	start = time.Now()
	e.view(func(tx *store.Tx) error {
		v, err := e.f.PlanView(tx, y, PlanFilter{Limit: MaxPlanPage})
		if err == nil && len(v.Units) != 500 {
			t.Errorf("plan view lists %d units", len(v.Units))
		}
		body, _ = json.Marshal(v)
		return err
	})
	within("plan view of 500 units", time.Since(start), 150*time.Millisecond)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(body)
	w.Close()
	t.Logf("plan view: %d bytes, %d gzipped", len(body), gz.Len())
	if gz.Len() > 100<<10 {
		t.Errorf("the 500-unit plan view is %d bytes gzipped, target 100 KB", gz.Len())
	}
	for _, id := range append(big, small...) {
		sp, _ := json.Marshal(e.spec(id))
		if len(sp) > 16<<10 {
			t.Errorf("spec.flow of %s is %d bytes, target 16 KB", id, len(sp))
		}
	}
	sp, _ := json.Marshal(e.spec(y))
	t.Logf("spec.flow of a 500-unit flow: %d bytes", len(sp))
}

// fillLedger fills the ledger with items and events that are not part of any flow (direct inserts: the volume a
// long-used ledger has, not what the commands under test write).
func fillLedger(t *testing.T, e *env, items, events int) {
	t.Helper()
	e.update(func(tx *store.Tx) error {
		for i := 0; i < items; i++ {
			id := fmt.Sprintf("itm_bg%012x", i)
			data := fmt.Sprintf(`{"id":%q,"phase":"done","kind":"task","title":"background %d","priority":"normal","version":1}`, id, i)
			if _, err := tx.Exec(`INSERT INTO items (id, phase, kind, project, assignee, data) VALUES (?, 'done', 'task', '', '', ?)`, id, data); err != nil {
				return err
			}
		}
		for i := 0; i < events; i++ {
			if _, err := tx.Exec(`INSERT INTO eventlog_event (type, object, actor, reason, payload, chain_depth, basis, resolved_via, evidence, at)
				VALUES ('item.updated', ?, '{"type":"human","principal":"owner"}', 'background', '{}', 0, '', '', '', 0)`, fmt.Sprintf("itm_bg%012x", i%items)); err != nil {
				return err
			}
		}
		return nil
	})
}
