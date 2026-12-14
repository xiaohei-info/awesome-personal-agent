package task

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const reviewEvalRule = "review-eval/scheduled-review-eval"

func (e *env) reviewEvalInstance(params string) string {
	e.t.Helper()
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "instance.create", map[string]any{"pack": "review-eval", "params": json.RawMessage(params)}).Value, &ref)
	return ref.ID
}

// rawItem creates an item and rewrites its kind, project, phase and spec the way the flow engine leaves them.
func (e *env) rawItem(kind, project, phase, spec string) string {
	e.t.Helper()
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "task", "title": kind + " " + project, "phase": "open"}).Value, &ref)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET kind = ?1, project = ?2, phase = ?3, data = json_set(data, '$.kind', ?1, '$.project', ?2, '$.phase', ?3, '$.spec', json(?4)) WHERE id = ?5`,
			kind, project, phase, spec, ref.ID)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return ref.ID
}

func (e *env) emit(typ, object string, payload any) {
	e.t.Helper()
	b, _ := json.Marshal(payload)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := eventlog.Append(tx, domain.Event{Type: typ, Object: object, Actor: owner.Actor, Payload: b, At: e.now})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// reviewTurn records one reported review turn of flow with its findings.
func (e *env) reviewTurn(flow string, no int, conclusion string, findings ...map[string]any) {
	e.t.Helper()
	spec, _ := json.Marshal(map[string]any{"turn": map[string]any{"flow": flow, "no": no, "step": "review", "executor": "rv"},
		"result": map[string]any{"conclusion": conclusion, "summary": "s", "findings": findings}})
	turn := e.rawItem("flow_turn", "prj", "done", string(spec))
	e.emit(domain.EvFlowTurnReported, flow, map[string]any{"turn": turn, "no": no, "gen": 1, "conclusion": conclusion})
}

func finding(id, sev, status string, pre bool) map[string]any {
	return map[string]any{"id": id, "severity": sev, "status": status, "pre_existing": pre}
}

func (e *env) scan(cursor int64, scope map[string]bool) reviewEvalData {
	e.t.Helper()
	var d reviewEvalData
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { d, err = reviewEvalScan(tx, cursor, scope); return }); err != nil {
		e.t.Fatal(err)
	}
	return d
}

// Findings are settled per (flow, finding id) across the rounds: fixed by a later round, wontfix, still open at the end,
// and a known historical defect counted on its own, outside the false-positive denominator.
func TestReviewEvalReconcilesFindingsAcrossRounds(t *testing.T) {
	e := setup(t)
	flow := e.rawItem("task", "prj", "done", `{}`)
	e.reviewTurn(flow, 1, "again", finding("a", "blocker", "open", false), finding("b", "important", "open", false),
		finding("c", "nit", "open", false), finding("d", "blocker", "open", true), finding("e", "important", "open", false))
	e.reviewTurn(flow, 2, "advance", finding("b", "important", "wontfix", false), finding("c", "nit", "open", false), finding("e", "important", "fixed", false))
	d := e.scan(0, nil)
	if len(d.Buckets) != 1 {
		t.Fatalf("buckets: %+v", d.Buckets)
	}
	b := d.Buckets[0]
	// a: open in round 1 and gone in round 2 -> fixed; b: wontfix; c: open at the end -> unresolved; d: pre-existing; e: fixed.
	if b.FixedCount != 2 || b.WontfixCount != 1 || b.UnresolvedCount != 1 || b.PreExistingCount != 1 {
		t.Fatalf("counts fixed=%d wontfix=%d unresolved=%d pre=%d", b.FixedCount, b.WontfixCount, b.UnresolvedCount, b.PreExistingCount)
	}
	if b.FlowsReviewed != 1 || b.ReviewTurns != 2 || b.AvgReviewRounds != 2 || b.FirstPassRate != 0 || b.WontfixRate != 0.25 || b.BlockerAcceptanceRate != 1 {
		t.Fatalf("bucket %+v", b)
	}
	if len(b.Wontfix) != 1 || b.Wontfix[0].Finding != "b" || b.FindingsBySeverity["blocker"] != 1 {
		t.Fatalf("samples %+v severities %+v", b.Wontfix, b.FindingsBySeverity)
	}
	if got := e.scan(d.LastSeq, nil); !got.empty() {
		t.Fatalf("nothing new after the cursor, got %+v", got)
	}
}

// Rollback turns of a release flow, hand-backs and incident-tagged items come with their project; the instance's projects filter them.
func TestReviewEvalRollbacksIncidentsAndScope(t *testing.T) {
	e := setup(t)
	flow := e.rawItem("task", "prj", "done", `{}`)
	other := e.rawItem("task", "elsewhere", "done", `{}`)
	rb, _ := json.Marshal(map[string]any{"turn": map[string]any{"flow": flow, "no": 1, "step": "rollback"}, "result": map[string]any{"conclusion": "advance", "summary": "s", "evidence": []string{"pr:owner/repo#7", "note"}}})
	turn := e.rawItem("flow_turn", "prj", "done", string(rb))
	e.emit(domain.EvFlowTurnStarted, flow, map[string]any{"turn": turn, "no": 1, "step": "rollback"})
	e.emit(domain.EvFlowTurnReported, flow, map[string]any{"turn": turn, "no": 1, "conclusion": "advance"})
	e.emit(domain.EvFlowHandedBack, other, map[string]any{"code": domain.AskFlowNotConverging})
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "prod outage", "phase": "open", "tags": []string{"incident"}})
	d := e.scan(0, nil)
	if len(d.Rollbacks) != 1 || d.Rollbacks[0].Project != "prj" || len(d.Rollbacks[0].PRs) != 1 || d.Rollbacks[0].PRs[0] != "pr:owner/repo#7" {
		t.Fatalf("rollbacks %+v", d.Rollbacks)
	}
	if len(d.Incidents) != 1 || d.Incidents[0].Title != "prod outage" {
		t.Fatalf("incidents %+v", d.Incidents)
	}
	var elsewhere *reBucket
	for _, b := range d.Buckets {
		if b.Project == "elsewhere" {
			elsewhere = b
		}
	}
	if elsewhere == nil || elsewhere.NotConvergingHandback != 1 {
		t.Fatalf("hand-back not bucketed: %+v", d.Buckets)
	}
	if got := e.scan(0, map[string]bool{"prj": true}); len(got.Rollbacks) != 1 || len(got.Buckets) != 0 {
		t.Fatalf("scope prj: %+v", got)
	}
}

// With nothing new reviewed or rolled back the firing is skipped before any item or run: only the skip is recorded.
func TestReviewEvalSkipsWithoutDataAndRunsWithIt(t *testing.T) {
	e := setup(t)
	e.harness("hx", "noOutcome")
	e.setDailyExecutor("hx")
	inst := e.reviewEvalInstance(`{"schedule":"CRON_TZ=UTC 0 10 1,15 * *"}`)
	var in instances.Instance
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { in, err = instances.Get(tx, inst); return })
	f := rules.Fired{ID: inst, Pack: "review-eval", Params: in.Params, Due: e.cmdClock()}
	do := []packs.Action{{"action": "create_item", "kind": "brief"}, {"action": "call_agent", "prompt": "write-review-eval"}}
	if skip, err := e.svc.Gate(bg, reviewEvalRule, do, f); err != nil || !strings.Contains(skip, SkipNoReviewEvalData) {
		t.Fatalf("no data: skip %q err %v", skip, err)
	}
	flow := e.rawItem("task", "prj", "done", `{}`)
	e.reviewTurn(flow, 1, "advance")
	if skip, err := e.svc.Gate(bg, reviewEvalRule, do, f); err != nil || skip != "" {
		t.Fatalf("with data: skip %q err %v", skip, err)
	}
}

// The scan reads each event type through eventlog_event_type (type, seq): no table scan, no temp sort.
func TestReviewEvalQueryUsesTypeIndex(t *testing.T) {
	e := setup(t)
	var plan []string
	err := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query("EXPLAIN QUERY PLAN SELECT seq FROM eventlog_event WHERE seq > ? AND type = ? AND tombstone = 0 AND import_batch = '' ORDER BY seq LIMIT 500", 0, domain.EvFlowTurnReported)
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
			plan = append(plan, detail)
		}
		return r.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Join(plan, "\n")
	if !strings.Contains(p, "eventlog_event_type") || strings.Contains(p, "SCAN eventlog_event") || strings.Contains(p, "TEMP B-TREE") {
		t.Fatalf("plan: %s", p)
	}
}

// The replay check refuses bad parameters and a project with nothing to replay before creating anything; with samples it
// creates exactly one brief item and starts the run on it.
func TestReplayChecksParametersAndCreatesOneBrief(t *testing.T) {
	e := setup(t)
	e.harness("hx", "noOutcome")
	e.setDailyExecutor("hx")
	for _, in := range []ReplayIn{{}, {Project: "prj", Limit: 21}, {Project: "prj", Clean: -1}, {Project: "prj"}} {
		if _, err := e.svc.Replay(bg, in); err == nil {
			t.Fatalf("%+v: want an error", in)
		}
	}
	if n := len(e.runList()); n != 0 {
		t.Fatalf("%d runs after refused requests", n)
	}
	var prj struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "P"}).Value, &prj)
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "regressed", "phase": "open", "project": prj.ID, "tags": []string{"review-miss"}})
	out, err := e.svc.Replay(bg, ReplayIn{Project: prj.ID})
	if err != nil || out.Run == "" || out.Misses != 1 {
		t.Fatalf("replay: %+v %v", out, err)
	}
	if it := e.item(out.Item); it.Kind != domain.KindBrief {
		t.Fatalf("the replay target is a %s, want brief", it.Kind)
	}
	if err := os.WriteFile(filepath.Join(e.runs, out.Run, "go"), nil, 0o600); err != nil { // let the stub run end
		t.Fatal(err)
	}
	e.waitResult()
}
