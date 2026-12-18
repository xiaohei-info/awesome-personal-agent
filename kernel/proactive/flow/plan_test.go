package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func units(n int, f func(i int, u *PlanUnit)) []PlanUnit {
	us := make([]PlanUnit, n)
	for i := range us {
		us[i] = PlanUnit{ID: fmt.Sprintf("u%03d", i), Title: "t"}
		if f != nil {
			f(i, &us[i])
		}
	}
	return us
}

// T-PLAN: the structural check of a plan, one case per finding code.
func TestCheckPlan(t *testing.T) {
	repos := []string{"github.com/o/a", "github.com/o/b"}
	cases := []struct {
		name string
		us   []PlanUnit
		want string // the first finding's prefix; "" when the plan holds
	}{
		{"500 units hold", units(MaxPlanUnits, nil), ""},
		{"no units", nil, "plan_invalid:size"},
		{"more than 500 units", units(MaxPlanUnits+1, nil), "plan_invalid:size"},
		{"duplicate id", units(2, func(_ int, u *PlanUnit) { u.ID = "a" }), "plan_invalid:id a"},
		{"id over 64 bytes", units(1, func(_ int, u *PlanUnit) { u.ID = strings.Repeat("x", 65) }), "plan_invalid:id"},
		{"blank title", units(1, func(_ int, u *PlanUnit) { u.Title = " " }), "plan_invalid:title u000"},
		{"unknown dependency", units(1, func(_ int, u *PlanUnit) { u.Deps = []string{"zz"} }), "plan_invalid:dep u000"},
		{"self dependency", units(1, func(_ int, u *PlanUnit) { u.Deps = []string{"u000"} }), "plan_invalid:dep u000"},
		{"dependency twice", units(2, func(i int, u *PlanUnit) {
			if i == 1 {
				u.Deps = []string{"u000", "u000"}
			}
		}), "plan_invalid:dep u001"},
		{"more than 64 dependencies", units(66, func(i int, u *PlanUnit) {
			if i == 65 {
				for k := range 65 {
					u.Deps = append(u.Deps, fmt.Sprintf("u%03d", k))
				}
			}
		}), "plan_invalid:deps_over u065"},
		{"more than 4000 dependencies", units(200, func(i int, u *PlanUnit) {
			for k := max(i-MaxUnitDeps, 0); k < i; k++ {
				u.Deps = append(u.Deps, fmt.Sprintf("u%03d", k))
			}
		}), "plan_invalid:edges_over"},
		{"cycle", units(3, func(i int, u *PlanUnit) { u.Deps = []string{fmt.Sprintf("u%03d", (i+1)%3)} }), "plan_invalid:cycle u000"},
		{"repo outside the project", units(1, func(_ int, u *PlanUnit) { u.Repo = "github.com/o/c" }), "plan_invalid:repo u000"},
		{"repo of the project, other spelling", units(1, func(_ int, u *PlanUnit) { u.Repo = "https://github.com/o/b.git" }), ""},
		{"claim without id", units(1, func(_ int, u *PlanUnit) { u.Claims = []Claim{{Kind: "flow"}} }), "plan_invalid:claim u000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := checkPlan(c.us, repos)
			switch {
			case c.want == "" && len(got) > 0:
				t.Fatalf("findings %v, want none", got)
			case c.want != "" && (len(got) == 0 || !strings.HasPrefix(got[0], c.want)):
				t.Fatalf("findings %v, want %q first", got, c.want)
			}
		})
	}
	if got := checkPlan(units(120, func(_ int, u *PlanUnit) { u.Title = "" }), repos); len(got) != maxPlanFinding {
		t.Fatalf("%d findings, want at most %d", len(got), maxPlanFinding)
	}
	if got := checkPlan(units(1, func(_ int, u *PlanUnit) { u.Repo = "github.com/o/a" }), nil); len(got) != 1 {
		t.Fatalf("a repo on a project without repositories: %v", got)
	}
}

// layout: submission order, the number of units below each one, the longest chain above it, the repo resolved.
func TestLayout(t *testing.T) {
	// a → b → d, a → c → d, e alone
	us := []PlanUnit{{ID: "d", Title: "d", Deps: []string{"b", "c"}}, {ID: "b", Title: "b", Deps: []string{"a"}}, {ID: "c", Title: "c", Deps: []string{"a"}},
		{ID: "a", Title: "a"}, {ID: "e", Title: "e", Repo: "o/b"}}
	got := map[string]LaidUnit{}
	for _, u := range layout(us, []string{"github.com/o/a", "github.com/o/b"}) {
		got[u.ID] = u
	}
	want := map[string][3]int{"d": {1, 0, 2}, "b": {2, 1, 1}, "c": {3, 1, 1}, "a": {4, 3, 0}, "e": {5, 0, 0}}
	for id, w := range want {
		if u := got[id]; [3]int{u.Seq, u.Weight, u.Depth} != w {
			t.Errorf("%s: seq, weight, depth = %d %d %d, want %v", id, u.Seq, u.Weight, u.Depth, w)
		}
	}
	if got["a"].Repo != "github.com/o/a" || got["e"].Repo != "github.com/o/b" {
		t.Errorf("repos %q %q", got["a"].Repo, got["e"].Repo)
	}
}

func unitsStep(units []UnitFact, mutate func(*Spec)) Input {
	s := pbSpec("units")
	s.State.Plan = &PlanState{Rev: 1}
	s.State.Wait = &WaitState{Kind: WaitUnits, Since: now, Ref: "units"}
	if mutate != nil {
		mutate(&s)
	}
	return Input{Flow: "f", Now: now, Spec: s, Phase: domain.PhaseWaiting, Signals: []Signal{{Kind: SigScan}}, Facts: pbFacts(Facts{Units: units})}
}

func started(o Output) []string {
	var out []string
	for _, a := range o.Actions {
		if a.Kind == ActExpand {
			out = append(out, a.Unit)
		}
	}
	return out
}

// T-READY: which units an expand step starts (max_parallel 2 on the test graph), and when it joins.
func TestProgressUnits(t *testing.T) {
	pending := func(id string, seq, weight int, deps ...string) UnitFact {
		return UnitFact{ID: id, Item: "i" + id, State: UnitPending, Seq: seq, Weight: weight, Deps: deps}
	}
	running := func(id string, parked bool) UnitFact { // a parked unit's report is handled (G2): it waits for its fix
		u := UnitFact{ID: id, Item: "i" + id, State: UnitRunning, Parked: parked}
		if parked {
			u.Report = "r-" + id
		}
		return u
	}
	cases := []struct {
		name    string
		units   []UnitFact
		started []string
		check   func(t *testing.T, o Output)
	}{
		{"by weight, then submission order, up to the limit", []UnitFact{pending("a", 1, 0), pending("b", 2, 3), pending("c", 3, 3)}, []string{"b", "c"}, nil},
		{"a held unit is not started", []UnitFact{func() UnitFact { u := pending("a", 1, 9); u.Held = true; return u }(), pending("b", 2, 0)}, []string{"b"}, nil},
		{"a unit waits for its dependency to be done", []UnitFact{running("a", false), pending("b", 2, 0, "a")}, nil, nil},
		{"running units use the limit", []UnitFact{running("a", false), running("b", false), pending("c", 3, 0)}, nil, nil},
		{"parked units do not count against the limit", []UnitFact{running("a", true), running("b", true), pending("c", 3, 0), pending("d", 4, 0)}, []string{"c", "d"}, nil},
		{"every unit has an outcome: join", []UnitFact{{ID: "a", State: UnitDone}, {ID: "b", State: UnitDropped}, {ID: "c", State: UnitSkipped}}, []string{"one"}, // the next step is a subflow
			func(t *testing.T, o Output) {
				if o.Spec.State.Step != "one" {
					t.Errorf("step %s, want the next one", o.Spec.State.Step)
				}
			}},
		{"only held units left: handed back", []UnitFact{{ID: "a", State: UnitDone}, func() UnitFact { u := pending("h", 2, 1); u.Held = true; return u }(), pending("x", 3, 0, "h")}, nil,
			func(t *testing.T, o Output) {
				q := o.Spec.State.Asked
				if o.Phase != domain.PhaseNeedsInput || q == nil || q.Code != domain.AskFlowStepFailed || q.Params["reason"] != "units_held" || q.Params["units"] != "h" || o.Spec.State.Wait != nil {
					t.Errorf("phase %s asked %+v", o.Phase, q)
				}
			}},
		{"a parked unit with nothing else running keeps the step waiting", []UnitFact{running("a", true), pending("b", 2, 0, "a")}, nil,
			func(t *testing.T, o Output) {
				if o.Phase != domain.PhaseWaiting || o.Spec.State.Asked != nil {
					t.Errorf("phase %s asked %+v", o.Phase, o.Spec.State.Asked)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := unitsStep(c.units, func(s *Spec) { s.State.Plan.Handled = map[string]int{"r-a": 1, "r-b": 1} })
			o := Decide(in)
			if got := started(o); !slices.Equal(got, c.started) {
				t.Errorf("started %v, want %v", got, c.started)
			}
			if hasKind(o, ActMaterialize) {
				t.Error("a materialized plan is materialized again")
			}
			if c.check != nil {
				c.check(t, o)
			}
		})
	}
}

// A second plan on a flow that already has one sends the step back with plan_exists; an invalid plan with its
// findings; a valid one becomes the draft, materialized when the flow reaches the expand step.
func TestTakePlan(t *testing.T) {
	report := func(plan []PlanUnit, mutate func(*Spec)) Output {
		s := pbInFlight("fix", "impl")
		if mutate != nil {
			mutate(&s)
		}
		f, sigs := pbReport(Result{Conclusion: ResAdvance, Summary: "s", Plan: &Plan{Blob: "apa://blob/x", Digest: "x"}}, Facts{})
		f.Turn.Plan = plan
		return Decide(Input{Flow: "f", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: f})
	}
	o := report([]PlanUnit{{ID: "a", Title: "a"}}, func(s *Spec) { s.State.Plan = &PlanState{Rev: 1} })
	if st := o.Spec.State; st.Again["fix"] != 1 || !slices.Equal(st.Gates, []string{FindingPlanExists}) || st.Plan.Rev != 1 {
		t.Errorf("plan_exists: again %v gates %v plan %+v", st.Again, st.Gates, st.Plan)
	}
	o = report([]PlanUnit{{ID: "a"}}, nil)
	if st := o.Spec.State; st.Again["fix"] != 1 || len(st.Gates) != 1 || !strings.HasPrefix(st.Gates[0], FindingPlanInvalid+"title") || st.Plan != nil {
		t.Errorf("invalid: again %v gates %v plan %+v", st.Again, st.Gates, st.Plan)
	}
	o = report(nil, nil)
	if st := o.Spec.State; len(st.Gates) != 1 || !strings.HasPrefix(st.Gates[0], FindingPlanInvalid+"missing") {
		t.Errorf("missing blob: gates %v", st.Gates)
	}
	o = report([]PlanUnit{{ID: "a", Title: "a"}}, nil)
	if d := o.Spec.State.Plan; d == nil || d.Rev != 0 || d.Draft == nil || d.Draft.Turn != "t1" || d.Draft.Step != "fix" || d.Draft.Units != 1 || d.Draft.Blob != "apa://blob/x" {
		t.Errorf("draft %+v", d)
	}
}

// Re-entry: a flow that comes back to its expand step with a materialized plan does not materialize again and starts
// only the units still pending (one added by a later revision).
func TestExpandReentry(t *testing.T) {
	in := unitsStep([]UnitFact{{ID: "a", Item: "ia", State: UnitDone}, {ID: "fix1", Item: "if", State: UnitPending, Seq: 2}}, func(s *Spec) {
		s.State.Wait = nil
	})
	in.Phase = domain.PhaseOpen
	o := Decide(in)
	if hasKind(o, ActMaterialize) || !slices.Equal(started(o), []string{"fix1"}) || o.Phase != domain.PhaseWaiting || o.Spec.State.Wait.Ref != "units" {
		t.Fatalf("actions %v phase %s wait %+v", kinds(o.Actions), o.Phase, o.Spec.State.Wait)
	}
}

// The plan ledger end to end: flow.report keeps the plan in a blob (the result holds its reference), the expand step
// creates one flow_unit per unit with blocks relations and flow.plan_set, a unit whose dependency was dropped is
// skipped, and ending the flow drops the units not ended; the projection matches the event fold throughout.
func TestPlanLedger(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	t1 := e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema", Brief: "the schema"},
		{ID: "u2", Title: "api", Deps: []string{"u1"}}, {ID: "u3", Title: "ui", Deps: []string{"u2"}}, {ID: "u4", Title: "docs"}})})
	_, res, _ := turnOf(e.item(t1.ID))
	if res == nil || res.Plan == nil || len(res.Plan.Units) != 0 || !strings.HasPrefix(res.Plan.Blob, "apa://blob/") || res.Plan.Bytes == 0 {
		t.Fatalf("result plan %+v", res.Plan)
	}
	if n := e.count(domain.EvFlowPlanSet, y); n != 1 {
		t.Fatalf("flow.plan_set %d", n)
	}
	var edges []domain.Relation
	e.update(func(tx *store.Tx) (err error) { edges, err = items.UnitEdges(tx, y); return })
	us := e.units(y)
	if len(us) != 4 || len(edges) != 2 || !slices.Equal(us[1].Deps, []string{"u1"}) || us[0].Weight != 2 {
		t.Fatalf("units %+v edges %+v", us, edges)
	}
	if it := e.item(us[0].Item); it.Kind != domain.KindFlowUnit || it.Body != "the schema" {
		t.Fatalf("unit item %+v", it)
	}
	if spec, _ := unitSpecOf(e.item(us[2].Item)); spec.Flow != y || spec.Rev != 1 || spec.Depth != 2 || spec.Seq != 3 {
		t.Fatalf("spec.unit %+v", spec)
	}
	// The owner ends u1: u2 and u3 are skipped, u4 runs on.
	e.must(ownerID, "flow.stop", map[string]any{"id": us[0].Item})
	e.sync()
	got := map[string]string{}
	for _, u := range e.units(y) {
		got[u.ID] = u.State
	}
	if got["u1"] != UnitDropped || got["u2"] != UnitSkipped || got["u3"] != UnitSkipped || got["u4"] != UnitRunning {
		t.Fatalf("states %v", got)
	}
	e.sync() // replaying skips and starts nothing more
	if n := e.count(domain.EvFlowPlanSet, y); n != 1 {
		t.Fatalf("flow.plan_set %d after replay", n)
	}
	e.guaranteed(y)
	e.must(ownerID, "flow.stop", map[string]any{"id": y})
	e.sync()
	if u := e.unit(y, "u4"); u.State != UnitDropped {
		t.Fatalf("u4 %+v after the flow ended", u)
	}
	e.verify()
}

// flow.report: units[] is gone (result_invalid, pointing to plan), a plan cannot name a blob itself, and the plan is
// bounded apart from the rest of the result.
func TestReportPlanContract(t *testing.T) {
	for _, c := range []struct {
		name, raw, want string
	}{
		{"units", `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"units":[{"id":"a","title":"a"}]}`, "replaced by plan"},
		{"forged blob", `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"plan":{"blob":"apa://blob/x"}}`, "only units"},
		{"plan over 2 MB", `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"plan":{"units":[{"id":"a","title":"` + strings.Repeat("x", MaxAttachBytes) + `"}]}}`, "2 MB"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := CheckResult(json.RawMessage(c.raw))
			de, ok := err.(*domain.Error)
			if !ok || de.Reason != "result_invalid" || !strings.Contains(de.Why, c.want) {
				t.Fatalf("err %v", err)
			}
		})
	}
	big := `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"plan":{"units":[{"id":"a","title":"a","brief":"` + strings.Repeat("x", 200<<10) + `"}]}}`
	if _, err := CheckResult(json.RawMessage(big)); err != nil {
		t.Fatalf("a 200 KB plan: %v", err)
	}
}
