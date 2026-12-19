//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// DrillPoints are the seven commits the crash drill faults (blueprint §8.1 V1), as APA_TEST_COMMIT_FAULT rules without
// at: the plan report once its blob is written, the plan's materialization, the owner's revision, the revision of the
// increment turn that adds the fix unit and handles the parked report, the owner's answer to flow_plan_change, the
// settlement of a run that hit capacity, and the timer that ends the capacity wait.
var DrillPoints = []struct{ Name, Rule string }{
	{"report-blob", "cmd=flow.report,has=apa://blob/"},
	{"materialize", "cmd=flow.step,event=flow.plan_set"},
	{"amend", "cmd=flow.amend,event=flow.plan_amended"},
	{"apply-handled", `cmd=flow.step,event=flow.plan_amended,has="via":"work"`},
	{"plan-change-answer", "cmd=decision.answer"},
	{"settle-capacity", `event=run.finished,has="code":"capacity"`},
	{"timer", "event=flow.timer_fired"},
}

// DrillFaults are the three faults of each point: kill before COMMIT, kill after it, and the reply lost after it (the
// client sends again with the same Idempotency-Key; an internal caller retries on its own).
var DrillFaults = []string{"before", "after", "lost"}

// DrillOutcome is what the drill's delivery ends with when nothing faults.
const DrillOutcome = "parent=review rev=4 units=[fx-u02:done u01:done u02:done u03:done u4:done u5:done] release=done"

// DrillRig is the rig of the drill: the executors declare capacity exits, the kernel restarts whenever it dies, and a
// report refused because its turn was superseded while the kernel was down does not fail the run. env is the first
// serve's extra environment (the fault).
func DrillRig(t testing.TB, env ...string) *Rig {
	r := NewRig(t, Options{ServeEnv: env, Watchdog: true})
	r.Tolerant = true
	return r
}

// Drill delivers plan-units with three units (u2 and u3 on u1) through every fault point and returns the outcome:
// u1's first implement run hits capacity and waits for its reset (a timer), the owner adds u4, an Agent's scope
// revision adding u5 is applied by the owner's answer, u2's review finds a defect in u1 and parks, the increment turn
// adds the fix unit fx-u02, and the flow goes through acceptance and the release train to the owner's review. It returns
// the flow and its outcome (DrillOutcome when the kernel recovers from every fault).
func Drill(r *Rig) (flowID, outcome string) {
	r.T.Helper()
	r.Scenario = Scenario{Units: Units(3, 0, func(i int) []int {
		if i > 1 {
			return []int{1}
		}
		return nil
	})}
	defectF := flow.Finding{ID: "F1", Severity: "blocker", Status: "open", Evidence: "the api drops the order id", Upstream: UnitID(1), Anchors: []string{"api/orders.go:Create"}}
	var y string
	r.Owner = func(q Question) (string, bool) {
		if q.View.Ask.Code == "flow_plan_change" {
			return flow.ChoiceApply, true
		}
		return DefaultOwner(q)
	}
	r.Play = func(tn Turn) *Reply {
		switch {
		case tn.Unit == UnitID(1) && tn.Step == "implement" && tn.Attempt == 1:
			return &Reply{Exit: ExitCapacity, Stdout: `{"retry_after_sec": 30}`}
		case tn.Unit == UnitID(1) && tn.Step == "implement": // u1 goes on only once both revisions are in
			r.Gate("revised")
		case tn.Unit == UnitID(2) && tn.Step == "review" && tn.Attempt == 1:
			res := adv(tn)
			res.Conclusion, res.Findings = flow.ResAgain, []flow.Finding{defectF}
			return &Reply{Result: res}
		case tn.Step == "increment":
			return &Reply{Result: r.fixDelta(tn)}
		}
		return nil
	}
	y = r.Start("drill", "plan-units", nil)
	// u1 waits for its capacity reset, or (when the kernel died before settling that run) its turn runs again.
	r.Until("the plan materialized and u1 held", func() bool {
		u1 := r.unitItem(y, UnitID(1))
		w := r.flowOrNil(u1).Flow.State.Wait
		return r.planRev(y) >= 1 && (w != nil && w.Kind == flow.WaitTime || r.Attempts(u1, "implement") >= 2)
	})
	scope := func(id string) map[string]any {
		return map[string]any{"op": flow.OpAddUnit, "id": id, "title": id, "brief": "the " + id, "purpose": flow.PurposeScope,
			"deps": []string{UnitID(1)}, "contract": Contract(id), "scope": []string{"dir-" + id}}
	}
	b, _ := json.Marshal(map[string]any{"base_rev": 1, "ops": []any{scope("u4")}, "reason": "the owner adds the export"})
	if res, err := r.Retry("POST", "/v1/flows/"+y+"/amend", string(b), "", "drill-owner-amend"); err != nil || res.Code != 200 {
		r.T.Fatalf("the owner's revision: %v HTTP %d %s", err, res.Code, res.Body)
	}
	b, _ = json.Marshal(map[string]any{"base_rev": 2, "ops": []any{scope("u5")}, "reason": "the docs were missed"})
	if res, err := r.Retry("POST", "/v1/flows/"+y+"/amend", string(b), r.Key, "drill-agent-amend"); err != nil || res.Code != 200 {
		r.T.Fatalf("the Agent's revision: %v HTTP %d %s", err, res.Code, res.Body)
	}
	r.Until("the owner applied the Agent's scope revision", func() bool { return r.planRev(y) >= 3 })
	r.Tick = r.passTimeWaits
	r.Open("revised")
	r.Until("the flow at the release train", func() bool {
		w := r.flowOrNil(y).Flow.State.Wait
		return w != nil && w.Kind == flow.WaitTrain
	})
	r.Tick = nil
	r.TCAdvance(31 * 60)
	r.Until("the release carried the flow to the owner's review", func() bool { return r.flowOrNil(y).Phase == "review" })
	return y, r.outcome(y)
}

// fixDelta is the increment turn's revision: one fix unit fx-<reporter> per parked report it names, on the suspected
// unit and before the reporter.
func (r *Rig) fixDelta(tn Turn) *flow.Result {
	res := adv(tn)
	var it struct {
		Spec struct {
			Turn flow.TurnSpec `json:"turn"`
		} `json:"spec"`
	}
	if b, err := r.Retry("GET", "/v1/items/"+tn.ID, "", r.Key, ""); err != nil || json.Unmarshal([]byte(b.Body), &struct {
		Item any `json:"item"`
	}{&it}) != nil {
		return res
	}
	var p flow.PlanView
	if b, err := r.Retry("GET", "/v1/flows/"+tn.Flow+"/plan?limit=500", "", "", ""); err != nil || json.Unmarshal([]byte(b.Body), &p) != nil {
		return res
	}
	d := &flow.PlanDelta{BaseRev: p.Rev, Reason: "fix the upstream defects"}
	for _, h := range it.Spec.Turn.Handles {
		var reporter flow.View
		item := ""
		for _, u := range p.Units {
			if u.ID == h.Unit {
				item = u.Item
			}
		}
		if b, err := r.Retry("GET", "/v1/flows/"+item, "", "", ""); err != nil || json.Unmarshal([]byte(b.Body), &reporter) != nil || reporter.Flow.State.Wait == nil {
			continue
		}
		fx := "fx-" + h.Unit
		var keys []string
		upstream := ""
		for _, df := range reporter.Flow.State.Wait.Defects {
			keys, upstream = append(keys, df.Key), df.Upstream
		}
		d.Ops = append(d.Ops, flow.PlanOp{Op: flow.OpAddUnit, PlanUnit: flow.PlanUnit{ID: fx, Title: "fix " + upstream, Deps: []string{upstream},
			Contract: Contract("fix " + upstream), Scope: []string{"dir-" + fx}}, Purpose: flow.PurposeFix, FixOf: keys},
			flow.PlanOp{Op: flow.OpAddDep, From: fx, To: h.Unit})
	}
	res.PlanDelta = d
	return res
}

// passTimeWaits moves the test clock past the capacity wait of any flow waiting for a time.
func (r *Rig) passTimeWaits() {
	for _, s := range r.flowsOrNil() {
		if v := r.flowOrNil(s.ID); v.Flow.State.Wait != nil && v.Flow.State.Wait.Kind == flow.WaitTime {
			r.TCAdvance(180)
			return
		}
	}
}

func (r *Rig) flowsOrNil() []flow.Summary {
	var l struct {
		Flows []flow.Summary `json:"flows"`
	}
	if b, err := r.Retry("GET", "/v1/flows", "", "", ""); err == nil {
		_ = json.Unmarshal([]byte(b.Body), &l)
	}
	return l.Flows
}

func (r *Rig) flowOrNil(id string) flow.View {
	var v flow.View
	if b, err := r.Retry("GET", "/v1/flows/"+id, "", "", ""); err == nil {
		_ = json.Unmarshal([]byte(b.Body), &v)
	}
	return v
}

func (r *Rig) planRev(id string) int {
	if pl := r.flowOrNil(id).Flow.State.Plan; pl != nil {
		return pl.Rev
	}
	return 0
}

func (r *Rig) unitItem(parent, unit string) string {
	var p flow.PlanView
	if b, err := r.Retry("GET", "/v1/flows/"+parent+"/plan?limit=500", "", "", ""); err == nil && json.Unmarshal([]byte(b.Body), &p) == nil {
		for _, u := range p.Units {
			if u.ID == unit {
				return u.Item
			}
		}
	}
	return ""
}

// outcome is the drill's end state in DrillOutcome's form.
func (r *Rig) outcome(y string) string {
	r.T.Helper()
	v, p := r.Flow(y), r.Plan(y)
	var units []string
	for _, u := range p.Units {
		units = append(units, u.ID+":"+u.State)
	}
	sort.Strings(units)
	release := "none"
	if id := r.SQL(`SELECT object FROM eventlog_event WHERE type = 'flow.started' AND payload LIKE '%"playbook":"release"%' LIMIT 1`); id != "" {
		release = string(r.Flow(id).Phase)
	}
	return fmt.Sprintf("parent=%s rev=%d units=[%s] release=%s", v.Phase, p.Rev, strings.Join(units, " "), release)
}

// CheckDrill checks the drill's own invariants on the running kernel (blueprint §8.1 assertions 2, 5 and 7): one
// plan per flow and each revision once; no step went past max_again; every parked report was named by at most one
// increment turn and its reporter woke from it at most once; the fix chain is one deep.
func (r *Rig) CheckDrill(y string) {
	r.T.Helper()
	if n := r.Count("flow.plan_set", y); n != 1 {
		r.T.Fatalf("flow.plan_set on the flow %d times", n)
	}
	v := r.Flow(y)
	named := map[string]int{}
	for _, tv := range v.Turns {
		var it struct {
			Spec struct {
				Turn flow.TurnSpec `json:"turn"`
			} `json:"spec"`
		}
		r.WebJSON("GET", "/items/"+tv.ID, "", 200, &struct {
			Item any `json:"item"`
		}{&it})
		for _, h := range it.Spec.Turn.Handles {
			if named[h.Report]++; named[h.Report] > 1 {
				r.T.Fatalf("the parked report %s of %s was named by %d increment turns", h.Report, h.Unit, named[h.Report])
			}
		}
	}
	for _, s := range r.AllFlows() {
		f := r.Flow(s.ID)
		for step, n := range f.Flow.State.Again {
			if n > f.Flow.Budget.MaxAgain {
				r.T.Fatalf("flow %s step %s went again %d times, max_again %d", s.ID, step, n, f.Flow.Budget.MaxAgain)
			}
		}
		if f.Flow.Unit != "" && len(f.Flow.State.Again) > 0 && f.Flow.State.Again["review"] > len(named) {
			r.T.Fatalf("unit %s woke %d times from %d named reports", f.Flow.Unit, f.Flow.State.Again["review"], len(named))
		}
	}
	p := r.Plan(y)
	fixes := map[string]bool{}
	for _, u := range p.Units {
		if len(u.FixOf) > 0 {
			fixes[u.ID] = true
		}
	}
	for _, u := range p.Units {
		for _, d := range u.Deps {
			if fixes[u.ID] && fixes[d] {
				r.T.Fatalf("fix unit %s builds on fix unit %s: the fix chain is deeper than one", u.ID, d)
			}
		}
	}
}
