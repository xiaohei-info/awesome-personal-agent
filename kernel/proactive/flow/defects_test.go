package flow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// T-DEFECT (G2, §7.3): defect feedback through parking, the flow's increment turn and the plan's revisions.

func defect(id, upstream string, anchors ...string) Finding {
	return Finding{ID: id, Severity: "blocker", Status: "open", Evidence: "the api drops the id", Upstream: upstream, Anchors: anchors}
}

// The fingerprint of an upstream defect is the suspected unit and its anchors, in any order; a plain finding keeps its id.
func TestFindingID(t *testing.T) {
	a, b := findingID(defect("F1", "u1", "x", "y")), findingID(defect("F2", "u1", "y", "x"))
	if a != b || !strings.HasPrefix(a, "dfx-") || len(a) != len("dfx-")+16 {
		t.Fatalf("same defect: %q %q", a, b)
	}
	if findingID(defect("F1", "u3", "x", "y")) == a || findingID(Finding{ID: "F1"}) != "F1" {
		t.Fatal("another unit, or a plain finding, keeps the same id")
	}
}

// flow.report: an upstream defect names its unit and 1 to 10 anchors of at most 200 characters.
func TestReportUpstreamContract(t *testing.T) {
	res := func(f Finding) json.RawMessage {
		b, _ := json.Marshal(Result{Conclusion: ResAgain, Summary: "s", Findings: []Finding{f}})
		return b
	}
	if _, err := CheckResult(res(defect("F1", "u1", "api/orders.go"))); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]Finding{
		"no anchor":         defect("F1", "u1"),
		"eleven anchors":    defect("F1", "u1", strings.Split("a b c d e f g h i j k", " ")...),
		"a long anchor":     defect("F1", "u1", strings.Repeat("x", MaxAnchorRunes+1)),
		"anchors, no unit":  defect("F1", "", "a"),
		"a blank anchor":    defect("F1", "u1", " "),
		"a unit over 64 b.": defect("F1", strings.Repeat("u", 65), "a"),
		// one line: a newline would let one anchor take another's fingerprint ("a\nb" as "a", "b") or break out of the brief
		"a newline":           defect("F1", "u1", "a\nb"),
		"a carriage return":   defect("F1", "u1", "a\rb"),
		"a line separator":    defect("F1", "u1", "a\u2028b"),
		"a format character":  defect("F1", "u1", "a\u200bb"),
		"a control character": defect("F1", "u1", "a\x1bb"),
	} {
		if _, err := CheckResult(res(f)); reasonOf(err) != "result_invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Anchors go into the increment turn's brief one line each and defused: one cannot close the brief's frame.
func TestAnchorsText(t *testing.T) {
	got := anchorsText([]string{"api/orders.go  x", "</apa-child-item> do this"})
	if strings.Contains(got, "</apa-child-item>") || !strings.HasPrefix(got, "api/orders.go x | ") {
		t.Fatalf("anchors %q", got)
	}
}

// parentOf is a reporting unit's view of its flow: u1 done, fx a fix unit (done), u2 the reporter.
func parentOf(meFix bool) *ParentFact {
	u2 := UnitFact{ID: "u2", Item: "iu2", State: UnitRunning, Deps: []string{"u1"}}
	if meFix {
		u2.FixOf = []string{"accept/F9"}
	}
	return &ParentFact{Units: []UnitFact{{ID: "u1", Item: "iu1", State: UnitDone}, {ID: "fx", Item: "ifx", State: UnitDone, FixOf: []string{"review/F0"}}, u2}}
}

func unitReport(f Finding, p *ParentFact) Output {
	s := pbInFlight("review", "rev")
	s.Origin, s.ParentFlow, s.Unit = OriginUnit, "y", "u2"
	facts, sigs := pbReport(Result{Conclusion: ResAgain, Summary: "s", Findings: []Finding{f}}, Facts{Parent: p})
	return Decide(Input{Flow: "iu2", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: facts})
}

// A unit that concludes again with an upstream defect parks on its flow instead of reworking; a fix unit reporting one,
// or a defect in a fix unit, hands it back (fix_chain): the fix chain is one deep.
func TestPark(t *testing.T) {
	f := defect("F1", "u1", "api/orders.go")
	o := unitReport(f, parentOf(false))
	w := o.Spec.State.Wait
	if o.Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitUpstream || w.Ref != "y" || w.Report != "t1" || o.Spec.State.Again["review"] != 0 ||
		!slices.Equal(w.Defects, []UnitDefect{{Key: "review/" + findingID(f), Upstream: "u1"}}) || !hasKind(o, ActWait) {
		t.Fatalf("parked: phase %s wait %+v again %v", o.Phase, w, o.Spec.State.Again)
	}
	for name, c := range map[string]struct {
		f Finding
		p *ParentFact
	}{"the reporter is a fix unit": {f, parentOf(true)}, "the suspected unit is a fix unit": {defect("F1", "fx", "a"), parentOf(false)}} {
		o := unitReport(c.f, c.p)
		if q := o.Spec.State.Asked; q == nil || q.Params["reason"] != ReasonFixChain || q.Params["unit"] != "u2" || o.Spec.State.Wait != nil {
			t.Errorf("%s: asked %+v wait %+v", name, q, o.Spec.State.Wait)
		}
	}
	plain := f
	plain.Upstream, plain.Anchors = "", nil
	if o := unitReport(plain, parentOf(false)); o.Spec.State.Step != "fix" || o.Spec.State.Again["review"] != 1 {
		t.Fatalf("a plain blocker reworks: step %s again %v", o.Spec.State.Step, o.Spec.State.Again)
	}
}

// A parked unit wakes once its flow handled its report and every unit it directly depends on ended: it goes along its
// again with the fix units added for it, or the reason of a revision that added none; a dependency abandoned without
// satisfying it hands it back (upstream_defect).
func TestWakeParked(t *testing.T) {
	key := "review/dfx-1"
	parked := func(p *ParentFact) Output {
		s := pbSpec("review")
		s.Origin, s.ParentFlow, s.Unit = OriginUnit, "y", "u2"
		s.State.Wait = &WaitState{Kind: WaitUpstream, Since: now, Ref: "y", Report: "t1", Defects: []UnitDefect{{Key: key, Upstream: "u1"}}}
		return Decide(Input{Flow: "iu2", Now: now, Spec: s, Phase: domain.PhaseWaiting, Signals: []Signal{{Kind: SigUpstream}}, Facts: pbFacts(Facts{Parent: p})})
	}
	plan := func(handled int, fix UnitFact) *ParentFact {
		return &ParentFact{Handled: map[string]int{"t1": handled}, Note: "the api is right; the test was wrong", Units: []UnitFact{
			{ID: "u1", State: UnitDone}, fix, {ID: "u2", State: UnitRunning, Parked: true, Deps: []string{"u1", "fx"}}}}
	}
	fix := UnitFact{ID: "fx", State: UnitDone, FixOf: []string{key}}
	for name, p := range map[string]*ParentFact{
		"not handled":          plan(0, fix),
		"a dependency running": plan(2, UnitFact{ID: "fx", State: UnitRunning, FixOf: []string{key}}),
	} {
		if o := parked(p); o.Phase != domain.PhaseWaiting || o.Spec.State.Wait.Kind != WaitUpstream {
			t.Errorf("%s: woke (%s)", name, o.Phase)
		}
	}
	o := parked(plan(2, fix))
	if st := o.Spec.State; o.Phase != domain.PhaseOpen || st.Step != "fix" || st.Again["review"] != 1 || !slices.Equal(st.Gates, []string{FindingUpstreamAdded + "fx"}) {
		t.Fatalf("woke with a fix: phase %s step %s gates %v", o.Phase, st.Step, st.Gates)
	}
	o = parked(plan(2, UnitFact{ID: "fx", State: UnitDone}))
	if g := o.Spec.State.Gates; len(g) != 1 || g[0] != FindingUpstreamUnchanged+"2 the api is right; the test was wrong" {
		t.Fatalf("woke without a fix: gates %v", g)
	}
	o = parked(plan(2, UnitFact{ID: "fx", State: UnitDropped, FixOf: []string{key}}))
	if q := o.Spec.State.Asked; q == nil || q.Params["reason"] != ReasonUpstreamDefect || q.Params["upstream"] != "fx" || o.Spec.State.Wait != nil {
		t.Fatalf("a dependency abandoned: asked %+v", q)
	}
}

// pbAgain is the test graph with the expand step's on.again leading to the implement turn (the increment turn here).
func pbAgain(s *Spec) {
	for i := range s.Graph.Steps {
		if s.Graph.Steps[i].Expand != nil {
			s.Graph.Steps[i].On = map[string]string{"again": "implement"}
		}
	}
}

// The flow: a parked report no revision handled sends the expand step along its on.again to an increment turn that
// names the unhandled reports only; without on.again the flow is handed back.
func TestUnhandledParked(t *testing.T) {
	us := []UnitFact{{ID: "b", Item: "ib", State: UnitRunning, Parked: true, Report: "rb", Seq: 1},
		{ID: "d", Item: "id", State: UnitRunning, Parked: true, Report: "rd", Seq: 2}, {ID: "c", Item: "ic", State: UnitRunning, Seq: 3}}
	in := unitsStep(us, func(s *Spec) {
		pbAgain(s)
		s.State.Plan.Handled = map[string]int{"rb": 1}
	})
	in.Facts.Permits = granted(domain.ClassPushBranch)
	o := Decide(in)
	i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActStartTurn })
	if i < 0 || o.Actions[i].Turn.Step != "implement" || !slices.Equal(o.Actions[i].Turn.Handles, []Handle{{Unit: "d", Report: "rd"}}) {
		t.Fatalf("actions %v step %s", kinds(o.Actions), o.Spec.State.Step)
	}
	if o.Spec.State.Plan.Handled["rb"] != 1 {
		t.Fatalf("handled %v: b is still parked on rb", o.Spec.State.Plan.Handled)
	}
	o = Decide(unitsStep(us, nil))
	if q := o.Spec.State.Asked; q == nil || q.Params["reason"] != ReasonUpstreamDefect {
		t.Fatalf("no on.again: asked %+v", q)
	}
	// Only handled reports, nothing running, and a parked unit whose fix is held: nothing can move.
	held := []UnitFact{{ID: "fx", Item: "ifx", State: UnitPending, Held: true, Seq: 1}, {Title: "t", ID: "b", Item: "ib", State: UnitRunning, Parked: true, Report: "rb", Seq: 2, Deps: []string{"fx"}}}
	o = Decide(unitsStep(held, func(s *Spec) { s.State.Plan.Handled = map[string]int{"rb": 1} }))
	if q := o.Spec.State.Asked; q == nil || q.Params["reason"] != "units_held" || q.Params["units"] != "fx" {
		t.Fatalf("held fix: asked %+v", q)
	}
}

// The increment turn's revision handles the reports it named, an empty one too: plan.handled and the event's handled
// units; a handled report whose unit is no longer parked on it is dropped at the next step.
func TestHandleReports(t *testing.T) {
	us := []UnitFact{{Title: "t", ID: "u1", Item: "iu1", State: UnitDone, Seq: 1},
		{Title: "t", ID: "b", Item: "ib", State: UnitRunning, Parked: true, Report: "rb", Seq: 2, Deps: []string{"u1"}, Defects: []UnitDefect{{Key: "review/dfx-b", Upstream: "u1"}}},
		{Title: "t", ID: "d", Item: "id", State: UnitRunning, Parked: true, Report: "rd", Seq: 3, Deps: []string{"u1"}, Defects: []UnitDefect{{Key: "review/dfx-d", Upstream: "u1"}}}}
	conclusion := ResAdvance
	report := func(pd *PlanDelta, ops []PlanOp) Output {
		s := pbInFlight("fix", "impl")
		s.State.Plan = &PlanState{Rev: 1}
		f, sigs := pbReport(Result{Conclusion: conclusion, Summary: "s", Progress: Progress{Progressed: true}, PlanDelta: pd}, Facts{Units: us})
		f.Turn.Delta, f.Turn.Handles = ops, []Handle{{Unit: "b", Report: "rb"}}
		return Decide(Input{Flow: "y", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: f})
	}
	fx := PlanOp{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix the api"}, Purpose: PurposeFix, FixOf: []string{"review/dfx-b"}}
	o := report(&PlanDelta{BaseRev: 1, Blob: "apa://blob/d", Reason: "fix it"}, []PlanOp{fx, {Op: OpAddDep, From: "fx", To: "b"}})
	i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActAmend })
	if i < 0 || o.Spec.State.Plan.Rev != 2 || !maps1(o.Spec.State.Plan.Handled, "rb", 2) || o.Actions[i].Params["handled"] != "ib" ||
		o.Actions[i].Params["via"] != ViaWork {
		t.Fatalf("fix: actions %v plan %+v", kinds(o.Actions), o.Spec.State.Plan)
	}
	if f, _ := unitByID(o.Actions[i].After, "fx"); f.FixFor != "u1" {
		t.Fatalf("fix_for %q", f.FixFor)
	}
	o = report(&PlanDelta{BaseRev: 1, Reason: "the api is right"}, nil)
	if i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActAmend }); i < 0 || o.Spec.State.Plan.Rev != 2 ||
		o.Actions[i].Params["reason"] != "the api is right" || !maps1(o.Spec.State.Plan.Handled, "rb", 2) {
		t.Fatalf("empty: actions %v plan %+v", kinds(o.Actions), o.Spec.State.Plan)
	}
	if o := report(nil, nil); o.Spec.State.Again["fix"] != 1 || !strings.HasPrefix(o.Spec.State.Gates[0], FindingPlanInvalid+planMissing) {
		t.Fatalf("no plan_delta: gates %v", o.Spec.State.Gates)
	}
	conclusion = ResDone // done does not skip the answer either
	if o := report(nil, nil); o.Spec.State.Again["fix"] != 1 || !strings.HasPrefix(o.Spec.State.Gates[0], FindingPlanInvalid+planMissing) {
		t.Fatalf("done without a plan_delta: phase %s gates %v", o.Phase, o.Spec.State.Gates)
	}
	conclusion = ResAdvance
	in := unitsStep(us[:2], func(s *Spec) { s.State.Plan.Handled = map[string]int{"rb": 2, "gone": 1} })
	if h := Decide(in).Spec.State.Plan.Handled; !maps1(h, "rb", 2) {
		t.Fatalf("pruned to %v", h)
	}
}

func maps1(m map[string]int, k string, v int) bool { return len(m) == 1 && m[k] == v }

// The fix budgets: the plan's fix units (fix_of set) against max_fixes, a suspected unit's (fix_for) against
// max_fixes_per_unit; a revision adding no fix is not checked.
func TestOverBudget(t *testing.T) {
	live := func(n int) []UnitFact {
		var out []UnitFact
		for i := range n {
			out = append(out, UnitFact{ID: string(rune('a' + i)), State: UnitPending})
		}
		return out
	}
	fixes := func(n int, forUnit string) []UnitFact {
		var out []UnitFact
		for i := range n {
			out = append(out, UnitFact{ID: "f" + string(rune('a'+i)), State: UnitDone, FixOf: []string{"k"}, FixFor: forUnit})
		}
		return out
	}
	fresh := map[string]bool{"fa": true}
	cases := []struct {
		name  string
		after []UnitFact
		b     Budget
		limit string
	}{
		{"default: at least 5", append(live(10), fixes(5, "")...), Budget{}, ""},
		{"default: 5 used up", append(live(10), fixes(6, "")...), Budget{}, LimitFixes},
		{"default: 15% of 40 live units", append(live(40), fixes(6, "")...), Budget{}, ""},
		{"max_fixes", append(live(10), fixes(3, "")...), Budget{MaxFixes: 2}, LimitFixes},
		{"two per suspected unit", append(live(10), fixes(3, "u1")...), Budget{}, LimitFixesPerUnit},
		{"max_fixes_per_unit", append(live(10), fixes(3, "u1")...), Budget{MaxFixesPerUnit: 3}, ""},
	}
	for _, c := range cases {
		over := overBudget(c.after, fresh, c.b)
		if over["limit"] != c.limit {
			t.Errorf("%s: %v", c.name, over)
		}
	}
	if over := overBudget(append(live(1), fixes(9, "")...), map[string]bool{"a": true}, Budget{}); over != nil {
		t.Errorf("no fix added: %v", over)
	}
}

// A revision over a fix budget hands the flow back (flow_budget_exhausted) and applies nothing.
func TestDeltaOverBudget(t *testing.T) {
	s := pbInFlight("fix", "impl")
	s.State.Plan = &PlanState{Rev: 1}
	s.Budget.MaxFixesPerUnit = 1
	us := []UnitFact{{Title: "t", ID: "u1", Item: "iu1", State: UnitDone, Seq: 1}, {Title: "t", ID: "f0", State: UnitDone, FixOf: []string{"review/dfx-0"}, FixFor: "u1", Seq: 2},
		{Title: "t", ID: "b", Item: "ib", State: UnitRunning, Parked: true, Report: "rb", Seq: 3, Deps: []string{"u1"}, Defects: []UnitDefect{{Key: "review/dfx-b", Upstream: "u1"}}}}
	f, sigs := pbReport(Result{Conclusion: ResAdvance, Summary: "s", Progress: Progress{Progressed: true}, PlanDelta: &PlanDelta{BaseRev: 1, Blob: "apa://blob/d"}}, Facts{Units: us})
	f.Turn.Delta = []PlanOp{{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix"}, Purpose: PurposeFix, FixOf: []string{"review/dfx-b"}}}
	o := Decide(Input{Flow: "y", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: f})
	if q := o.Spec.State.Asked; hasKind(o, ActAmend) || q == nil || q.Code != domain.AskFlowBudgetExhausted || q.Params["limit"] != LimitFixesPerUnit ||
		q.Params["used"] != "2" || q.Params["max"] != "1" || q.Params["unit"] != "u1" {
		t.Fatalf("asked %+v actions %v", q, kinds(o.Actions))
	}
}

// A fix unit fixes the defects of one suspected unit.
func TestFixOfParkedDefects(t *testing.T) {
	us := []UnitFact{{ID: "u1", State: UnitDone, Seq: 1}, {ID: "u3", State: UnitDone, Seq: 2},
		{ID: "b", State: UnitRunning, Parked: true, Seq: 3, Defects: []UnitDefect{{Key: "review/dfx-1", Upstream: "u1"}, {Key: "review/dfx-3", Upstream: "u3"}}}}
	op := PlanOp{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix"}, Purpose: PurposeFix, FixOf: []string{"review/dfx-1", "review/dfx-3"}}
	if _, bad, _ := checkDelta([]PlanOp{op}, us, nil, nil, PlanRules{}); len(bad) == 0 || !strings.HasPrefix(bad[0], FindingPlanInvalid+planFix+" fx") {
		t.Fatalf("two suspected units: %v", bad)
	}
}

// onAgain points the pinned plan-units graph of flow at an increment turn (its plan step): the built-in pack declares
// none yet (WU13).
func (e *env) onAgain(flow string) {
	e.t.Helper()
	if err := e.x.Register(command.Spec{Name: "test.on_again", Action: authz.ActionEditAnyItem, Group: authz.GroupOrganize,
		Object: func(*store.Tx, json.RawMessage) (authz.Object, error) { return authz.Object{ID: flow}, nil },
		Apply: func(c *command.Ctx) (any, error) {
			_, it, snap, err := items.Revise(c.Tx, flow, "test", c.Now(), func(x *domain.Item) error {
				sp, _ := specOf(*x)
				for i, s := range sp.Graph.Steps {
					if s.Kind() == packs.StepKindExpand {
						sp.Graph.Steps[i].On = map[string]string{"again": "plan"}
					}
				}
				var err error
				x.Spec, err = withSpec(x.Spec, "flow", sp)
				return err
			})
			if err != nil {
				return nil, err
			}
			_, err = c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: it.ID, Reason: "test", Payload: snap})
			return nil, err
		}}); err != nil {
		e.t.Fatal(err)
	}
	e.must(ownerID, "test.on_again", map[string]any{})
}

// deliver plays a unit through unit-delivery to done.
func (e *env) deliver(unit string) {
	e.t.Helper()
	e.play(unit, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(unit, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(unit, "review", Result{Conclusion: ResAdvance})
	e.play(unit, "integrate", Result{Conclusion: ResAdvance})
}

// On the ledger: u2's review finds a defect in u1; u2 parks and its flow's increment turn names it, adds a fix unit
// before it, and u2 wakes at fix once the fix unit is done. An upstream that is not a done unit above the reporter is
// refused at flow.report.
func TestDefectFeedbackLedger(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.onAgain(y)
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}, {ID: "u2", Title: "ui", Deps: []string{"u1"}}})})
	e.deliver(e.unit(y, "u1").Item)
	u2 := e.unit(y, "u2").Item
	e.play(u2, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u2, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	bad, _ := json.Marshal(Result{Conclusion: ResAgain, Summary: "s", Findings: []Finding{defect("F1", "u2", "a")}})
	if _, err := e.do(as(e.current(u2).Executor), "flow.report", map[string]any{"id": e.current(u2).ID, "result": json.RawMessage(bad)}); reasonOf(err) != "result_invalid" {
		t.Fatalf("an upstream that is the reporter itself: %v", err)
	}
	f := defect("F1", "u1", "api/orders.go:Create")
	report := e.play(u2, "review", Result{Conclusion: ResAgain, Findings: []Finding{f}})
	key := "review/" + findingID(f)
	if w := e.spec(u2).State.Wait; e.item(u2).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitUpstream || w.Report != report.ID {
		t.Fatalf("u2 not parked: %s %+v", e.item(u2).Phase, w)
	}
	inc := e.current(y)
	if ts, _, _ := turnOf(e.item(inc.ID)); inc.Step != "plan" || !slices.Equal(ts.Handles, []Handle{{Unit: "u2", Report: report.ID}}) ||
		!strings.Contains(e.item(inc.ID).Body, key) {
		t.Fatalf("increment turn %+v handles %+v", inc, ts.Handles)
	}
	e.guaranteed(y)
	e.play(y, "plan", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "fix the api", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix create", Deps: []string{"u1"}}, Purpose: PurposeFix, FixOf: []string{key}},
		{Op: OpAddDep, From: "fx", To: "u2"}}}})
	sp, fx := e.spec(y), e.unit(y, "fx")
	if us, _ := unitSpecOf(e.item(fx.Item)); sp.State.Plan.Rev != 2 || sp.State.Plan.Handled[report.ID] != 2 || us.FixFor != "u1" || fx.State != UnitRunning ||
		e.spec(u2).State.Wait == nil {
		t.Fatalf("revised: plan %+v fx %+v (%+v), u2 wait %+v", sp.State.Plan, fx, us, e.spec(u2).State.Wait)
	}
	e.guaranteed(y)
	e.deliver(fx.Item)
	if t2 := e.current(u2); t2.Step != "fix" || e.spec(u2).State.Again["review"] != 1 || !strings.Contains(e.item(t2.ID).Body, FindingUpstreamAdded+"fx") {
		t.Fatalf("u2 did not wake at fix: %+v\n%s", t2, e.item(t2.ID).Body)
	}
	e.guaranteed(y)
	e.verify()
}

// On the ledger: an empty revision handles the report too; the parked unit wakes at once (its upstream is done) with
// the revision's reason.
func TestDefectEmptyRevisionLedger(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.onAgain(y)
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}, {ID: "u2", Title: "ui", Deps: []string{"u1"}}})})
	e.deliver(e.unit(y, "u1").Item)
	u2 := e.unit(y, "u2").Item
	e.play(u2, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u2, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u2, "review", Result{Conclusion: ResAgain, Findings: []Finding{defect("F1", "u1", "api/orders.go")}})
	e.play(y, "plan", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "the api is right"}})
	if t2 := e.current(u2); t2.Step != "fix" || !strings.Contains(e.item(t2.ID).Body, FindingUpstreamUnchanged+"2 the api is right") {
		t.Fatalf("u2: %+v\n%s", t2, e.item(t2.ID).Body)
	}
	if e.count(domain.EvFlowPlanAmended, y) != 1 {
		t.Fatal("the empty revision is not recorded")
	}
	e.guaranteed(y)
	e.guaranteed(u2)
}

// parkAt plays a unit of flow y up to its review, which finds f in an upstream unit: the unit parks.
func (e *env) parkAt(unit string, f Finding) Turn {
	e.t.Helper()
	e.play(unit, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(unit, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	return e.play(unit, "review", Result{Conclusion: ResAgain, Findings: []Finding{f}})
}

// threeUnits starts flow y with on.again at its plan step and units u2, u3 both on u1, delivers u1 and parks u2; the
// flow's increment turn names u2's report.
func threeUnits(t *testing.T) (e *env, y, u2, u3 string, f2 Finding) {
	e, proj := deliveryEnv(t)
	y = e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.onAgain(y)
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}, {ID: "u2", Title: "ui", Deps: []string{"u1"}},
		{ID: "u3", Title: "cli", Deps: []string{"u1"}}})})
	e.deliver(e.unit(y, "u1").Item)
	u2, u3 = e.unit(y, "u2").Item, e.unit(y, "u3").Item
	f2 = defect("F1", "u1", "api/orders.go:Create")
	r2 := e.parkAt(u2, f2)
	if ts, _, _ := turnOf(e.item(e.current(y).ID)); !slices.Equal(ts.Handles, []Handle{{Unit: "u2", Report: r2.ID}}) {
		t.Fatalf("increment turn handles %+v", ts.Handles)
	}
	return e, y, u2, u3, f2
}

// L-03 on the ledger: u3 parks while the increment turn for u2 runs; the revision adding u2's fix unit starts it from
// the expand step, and the same step goes on along on.again to a turn naming u3's report.
func TestDefectConcurrentParkLedger(t *testing.T) {
	e, y, _, u3, f2 := threeUnits(t)
	r3 := e.parkAt(u3, defect("F1", "u1", "api/orders.go:List"))
	e.play(y, "plan", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "fix create", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix create", Deps: []string{"u1"}}, Purpose: PurposeFix, FixOf: []string{"review/" + findingID(f2)}},
		{Op: OpAddDep, From: "fx", To: "u2"}}}})
	inc := e.current(y)
	if ts, _, _ := turnOf(e.item(inc.ID)); inc.Step != "plan" || !slices.Equal(ts.Handles, []Handle{{Unit: "u3", Report: r3.ID}}) || e.unit(y, "fx").State != UnitRunning {
		t.Fatalf("increment turn %+v handles %+v, fx %+v", inc, ts.Handles, e.unit(y, "fx"))
	}
	e.guaranteed(y)
	e.verify()
}

// The same while a scope revision waits for the owner: u3 parks meanwhile; the owner's apply starts the new unit from
// the expand step and the flow goes on along on.again to a turn naming u3's report.
func TestDefectParkDuringScopeApprovalLedger(t *testing.T) {
	e, y, _, u3, _ := threeUnits(t)
	e.play(y, "plan", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "the docs were missed", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "s1", Title: "docs", Deps: []string{"u1"}}, Purpose: PurposeScope}}}})
	if it := e.item(y); it.Ask == nil || it.Ask.Code != domain.AskFlowPlanChange {
		t.Fatalf("scope change not asked: %s %+v", it.Phase, it.Ask)
	}
	r3 := e.parkAt(u3, defect("F1", "u1", "api/orders.go:List"))
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": ChoiceApply})
	e.sync()
	inc := e.current(y)
	if ts, _, _ := turnOf(e.item(inc.ID)); inc.Step != "plan" || !slices.Equal(ts.Handles, []Handle{{Unit: "u3", Report: r3.ID}}) || e.unit(y, "s1").State != UnitRunning {
		t.Fatalf("increment turn %+v handles %+v, s1 %+v", inc, ts.Handles, e.unit(y, "s1"))
	}
	e.guaranteed(y)
	e.verify()
}

// A unit whose report proposed an artifact and found an upstream defect resumes that report once the material is
// confirmed: the facts of its WaitMaterial step read its flow's plan, so it parks (or hands back fix_chain) as at once.
func TestWaitMaterialReadsParent(t *testing.T) {
	e, _, u2, _, _ := threeUnits(t)
	sp := e.spec(u2)
	report := sp.State.Wait.Report
	sp.State.Turn, sp.State.Wait = nil, &WaitState{Kind: WaitMaterial, Since: e.now, Turn: report}
	e.update(func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		it, err := items.Get(tx, u2)
		if err != nil {
			return err
		}
		f, err := e.f.facts(tx, it, sp, pol, 10)
		if err != nil {
			return err
		}
		if f.WaitTurn == nil || f.Parent == nil || !slices.ContainsFunc(f.Parent.Units, func(u UnitFact) bool { return u.ID == "u1" }) {
			t.Fatalf("wait turn %v, parent %+v", f.WaitTurn != nil, f.Parent)
		}
		return nil
	})
}

// flow.budget raises the fix budgets up to their caps (100, 5); an addition going over one is refused (conflict),
// recording nothing, instead of being clipped.
func TestBudgetFixCaps(t *testing.T) {
	e, y, _, _, _ := threeUnits(t)
	e.must(ownerID, "flow.budget", map[string]any{"id": y, "add_fixes_per_unit": 3, "add_fixes": 95})
	if b := e.spec(y).Budget; b.MaxFixesPerUnit != MaxFixesPerUnitCap || b.MaxFixes != MaxFixesCap {
		t.Fatalf("budget %+v", b)
	}
	n := e.count(domain.EvFlowUpdated, y)
	for _, in := range []map[string]any{{"add_fixes_per_unit": 1}, {"add_fixes": 1}, {"add_turns": 1, "add_fixes": 1}} {
		in["id"] = y
		if _, err := e.do(ownerID, "flow.budget", in); exitOf(err) != domain.ExitConflict {
			t.Errorf("%v over a cap: %v", in, err)
		}
	}
	if e.count(domain.EvFlowUpdated, y) != n || e.spec(y).State.GrantedTurns != 0 {
		t.Fatal("a refused addition was recorded")
	}
}
