package flow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// graph is a playbook exercising every step kind: implement (effect push_branch, pass has_verification) → classify
// (small_change) → review ↔ fix → wait for a fact → release train → expand units → subflow → done.
func graph() *packs.Playbook {
	return &packs.Playbook{ID: "g",
		Roles: map[string]packs.Role{"impl": {DefaultRunner: "task"}, "rev": {DefaultRunner: "task"}, "light": {DefaultRunner: "main_session"}},
		Steps: []packs.Step{
			{ID: "implement", Role: "impl", Brief: "b", Effects: []string{"push_branch"}, Pass: []string{packs.GateHasVerification}},
			{ID: "classify", Gate: packs.GateSmallChange, On: map[string]string{"pass": "await", "fail": "review"}},
			{ID: "review", Role: "rev", RoleIfSmall: "light", Brief: "b", Pass: []string{packs.GateFindingsClear}, On: map[string]string{"again": "fix", "advance": "await"}},
			{ID: "fix", Role: "impl", Brief: "b", On: map[string]string{"advance": "review"}},
			{ID: "await", Wait: "fact:pr.updated"},
			{ID: "train", Wait: packs.WaitReleaseTrain, On: map[string]string{"advance": "done"}},
			{ID: "units", Expand: &packs.Expand{Unit: "g", MaxParallel: 2}},
			{ID: "one", Subflow: "g"},
		}}
}

func pbSpec(step string) Spec {
	return Spec{V: 1, Driver: DriverPlaybook, Playbook: "g", Pack: "p@1", Graph: graph(), Requires: []string{packs.GateHasVerification},
		Budget: Budget{MaxTurns: 20, MaxAgain: 3, MaxIdle: 2, MaxParallel: 3}, State: State{Step: step, Gen: 1, Seq: 1}}
}

func pbInFlight(step, role string) Spec {
	s := pbSpec(step)
	s.State.Turns = 1
	s.State.Turn = &Turn{ID: "t1", No: 1, Gen: 1, Step: step, Role: role, Runner: "task", Executor: "x-" + role}
	return s
}

var roles = map[RoleRun]string{{"impl", "task"}: "x-impl", {"rev", "task"}: "x-rev", {"light", "main_session"}: "x-light"}

func granted(effect domain.AskClass) []PermitFact {
	return []PermitFact{{ID: "p1", Effect: effect, Gen: 1, State: "granted", Live: true}}
}

func pbFacts(f Facts) Facts {
	if f.Roles == nil {
		f.Roles = roles
	}
	f.Small = (*domain.SmallChange)(nil).Effective()
	return f
}

func pbReport(r Result, f Facts) (Facts, []Signal) {
	f.Turn = &TurnFact{ID: "t1", Phase: domain.PhaseDone, Result: &r}
	return pbFacts(f), []Signal{{Kind: SigReported, Ref: "t1", Ev: 10}}
}

func hasKind(o Output, k ActionKind) bool { return slices.Contains(kinds(o.Actions), k) }

// Every playbook rule of Decide (W29 design §4.4 A8, A13, A14, B playbook column, C1–C3; Appendix C.6a) has one case.
func TestDecidePlaybook(t *testing.T) {
	adv := Result{Conclusion: ResAdvance, Summary: "s", Progress: Progress{Progressed: true}}
	verified := adv
	verified.Verification = "go test ok"
	cases := []struct {
		name  string
		spec  Spec
		phase domain.Phase
		facts Facts
		sigs  []Signal
		check func(t *testing.T, o Output)
	}{
		{name: "C3: an undecided effect is requested before the turn, nothing starts", spec: pbSpec("implement"), phase: domain.PhaseOpen,
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigStart}},
			check: func(t *testing.T, o Output) {
				if !slices.Equal(kinds(o.Actions), []ActionKind{ActPermitReq}) || o.Actions[0].Effect != domain.ClassPushBranch || o.Actions[0].Executor != "x-impl" {
					t.Errorf("actions %+v", o.Actions)
				}
			}},
		{name: "C1: a granted effect lets the turn start with the role's executor", spec: pbSpec("implement"), phase: domain.PhaseOpen,
			facts: pbFacts(Facts{Permits: granted(domain.ClassPushBranch)}), sigs: []Signal{{Kind: SigStart}},
			check: func(t *testing.T, o Output) {
				tn := o.Spec.State.Turn
				if !hasKind(o, ActStartTurn) || tn.Executor != "x-impl" || tn.Role != "impl" || tn.Runner != "task" || tn.Step != "implement" {
					t.Errorf("turn %+v", tn)
				}
			}},
		{name: "C3: an asked effect becomes the flow's question", spec: pbSpec("implement"), phase: domain.PhaseOpen,
			facts: pbFacts(Facts{Permits: []PermitFact{{ID: "p1", Effect: domain.ClassPushBranch, Gen: 1, State: "asked"}},
				AskedPermits: []PermitFact{{ID: "p1", Effect: domain.ClassPushBranch, Gen: 1, State: "asked"}}}),
			check: func(t *testing.T, o Output) {
				if o.Phase != domain.PhaseNeedsInput || o.Spec.State.Asked == nil || o.Spec.State.Asked.Permit != "p1" || hasKind(o, ActStartTurn) {
					t.Errorf("%s %+v", o.Phase, o.Spec.State.Asked)
				}
			}},
		{name: "C3: an effect the owner declined before takes the declined way (to the owner's review, not the step named review)", spec: pbSpec("implement"), phase: domain.PhaseOpen,
			facts: pbFacts(Facts{Declined: []domain.AskClass{domain.ClassPushBranch}}),
			check: func(t *testing.T, o Output) {
				if o.Phase != domain.PhaseReview || !hasKind(o, ActFinish) {
					t.Errorf("%s %v", o.Phase, kinds(o.Actions))
				}
			}},
		{name: "B advance: pass gates hold, the gate step routes a big change to review", spec: pbInFlight("implement", "impl"), phase: domain.PhaseOpen,
			facts: func() Facts {
				r := verified
				r.Change = &Change{Files: 40, Additions: 900}
				f, _ := pbReport(r, Facts{})
				return f
			}(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if tn := o.Spec.State.Turn; tn == nil || tn.Step != "review" || tn.Executor != "x-rev" {
					t.Errorf("turn %+v", tn)
				}
			}},
		{name: "B advance: a small change skips the review", spec: pbInFlight("implement", "impl"), phase: domain.PhaseOpen,
			facts: func() Facts {
				r := verified
				r.Change = &Change{Files: 1, Additions: 2, Paths: []string{"docs/a.md"}}
				f, _ := pbReport(r, Facts{})
				return f
			}(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; o.Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitFact || w.Fact.Type != "pr.updated" || w.Until == nil {
					t.Errorf("%s wait %+v", o.Phase, w)
				}
			}},
		{name: "small_change: the source's metrics larger than the report send the change to review", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbInFlight("implement", "impl")
				s.State.Source = &Change{Files: 2, Additions: 450, Deletions: 30}
				return s
			}(),
			facts: func() Facts {
				r := verified
				r.Change = &Change{Files: 1, Additions: 2, Paths: []string{"docs/a.md"}}
				f, _ := pbReport(r, Facts{})
				return f
			}(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if tn := o.Spec.State.Turn; tn == nil || tn.Step != "review" || tn.Role != "rev" {
					t.Errorf("turn %+v", tn)
				}
			}},
		{name: "small_change: low-risk paths do not cover the files the source counts", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbInFlight("implement", "impl")
				s.State.Source = &Change{Files: 14, Additions: 20}
				return s
			}(),
			facts: func() Facts {
				r := verified
				r.Change = &Change{Files: 1, Additions: 2, Paths: []string{"docs/a.md"}}
				f, _ := pbReport(r, Facts{})
				f.Small.LowRiskPaths = []string{"docs/**"}
				return f
			}(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if tn := o.Spec.State.Turn; tn == nil || tn.Step != "review" {
					t.Errorf("turn %+v", tn)
				}
			}},
		{name: "small_change: a fact's metrics are recorded for the subject's version", phase: domain.PhaseOpen,
			spec:  func() Spec { s := pbInFlight("implement", "impl"); s.State.Subject = "sha1"; return s }(),
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigFact, Ref: "e1", Detail: map[string]string{"type": "pr.updated", "key": "o/r#1",
				"subject_version": "sha1", "metric.additions": "450", "metric.deletions": "30", "metric.changed_files": "2"}}},
			check: func(t *testing.T, o Output) {
				if c := o.Spec.State.Source; c == nil || c.Files != 2 || c.Additions != 450 || c.Deletions != 30 || o.Spec.State.Turn == nil {
					t.Errorf("source %+v turn %+v", c, o.Spec.State.Turn)
				}
			}},
		{name: "small_change: a new version without metrics drops the earlier measure; the report alone decides", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbSpec("classify")
				s.State.Subject, s.State.Source = "sha1", &Change{Files: 30, Additions: 900}
				s.State.Change = &Change{Files: 1, Additions: 2, Paths: []string{"docs/a.md"}}
				return s
			}(),
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigFact, Ref: "e2", Detail: map[string]string{"type": "pr.updated", "key": "o/r#1", "subject_version": "sha2"}}},
			check: func(t *testing.T, o Output) {
				if st := o.Spec.State; st.Source != nil || st.Step != "train" { // small: past review; the pr.updated just seen meets await

					t.Errorf("source %+v step %s", st.Source, st.Step)
				}
			}},
		{name: "B advance: a failed pass gate is rework with a kernel finding", spec: pbInFlight("implement", "impl"), phase: domain.PhaseOpen,
			facts: func() Facts { f, _ := pbReport(adv, Facts{Permits: granted(domain.ClassPushBranch)}); return f }(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				st := o.Spec.State
				if st.Again["implement"] != 1 || st.Turn == nil || st.Turn.Step != "implement" || !slices.Contains(st.Gates, "gate:has_verification") {
					t.Errorf("again %v turn %+v gates %v", st.Again, st.Turn, st.Gates)
				}
			}},
		{name: "B again: past the step's rework budget the flow is handed back for the step", phase: domain.PhaseOpen,
			spec:  func() Spec { s := pbInFlight("review", "rev"); s.State.Again = map[string]int{"review": 3}; return s }(),
			facts: func() Facts { f, _ := pbReport(Result{Conclusion: ResAgain, Summary: "s"}, Facts{}); return f }(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				q := o.Spec.State.Asked
				if q == nil || q.Code != domain.AskFlowBudgetExhausted || q.Params["step"] != "review" || o.Spec.State.Step != "fix" {
					t.Errorf("asked %+v step %s", q, o.Spec.State.Step)
				}
			}},
		{name: "B done: requires not met is rework", spec: pbInFlight("review", "rev"), phase: domain.PhaseOpen,
			facts: func() Facts {
				f, _ := pbReport(Result{Conclusion: ResDone, Summary: "s", Verification: " "}, Facts{})
				return f
			}(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Again["review"] != 1 || hasKind(o, ActFinish) {
					t.Errorf("again %v %v", o.Spec.State.Again, kinds(o.Actions))
				}
			}},
		{name: "B fail: no fail way hands back flow_step_failed", spec: pbInFlight("fix", "impl"), phase: domain.PhaseOpen,
			facts: func() Facts { f, _ := pbReport(Result{Conclusion: ResFail, Summary: "s"}, Facts{}); return f }(), sigs: []Signal{{Kind: SigReported, Ref: "t1"}},
			check: func(t *testing.T, o Output) {
				if q := o.Spec.State.Asked; q == nil || q.Code != domain.AskFlowStepFailed || q.Params["reason"] != "no_way_on" {
					t.Errorf("asked %+v", q)
				}
			}},
		{name: "role_if_small: a small change is reviewed by the lighter role", phase: domain.PhaseOpen,
			spec:  func() Spec { s := pbSpec("review"); s.State.Change = &Change{Files: 1, Additions: 1}; return s }(),
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigScan}},
			check: func(t *testing.T, o Output) {
				if tn := o.Spec.State.Turn; tn == nil || tn.Role != "light" || tn.Executor != "x-light" || tn.Runner != "main_session" {
					t.Errorf("turn %+v", tn)
				}
			}},
		{name: "wait step: a fact of this generation already attached goes on at once", phase: domain.PhaseOpen,
			spec:  func() Spec { s := pbSpec("await"); s.State.Seen = []string{"pr.updated"}; return s }(),
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigScan}},
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; o.Spec.State.Step != "train" || w == nil || w.Kind != WaitTrain {
					t.Errorf("step %s wait %+v", o.Spec.State.Step, w)
				}
			}},
		{name: "A8: the awaited fact goes on to the next step", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("await")
				s.State.Wait = &WaitState{Kind: WaitFact, Since: now, Until: at(now.Add(FactWait)), Fact: &FactKey{Type: "pr.updated"}}
				return s
			}(),
			facts: pbFacts(Facts{}), sigs: []Signal{{Kind: SigFact, Detail: map[string]string{"type": "pr.updated", "key": "o/r#1"}}},
			check: func(t *testing.T, o Output) {
				if o.Spec.State.Step != "train" || !slices.Contains(o.Spec.State.Seen, "pr.updated") {
					t.Errorf("step %s seen %v", o.Spec.State.Step, o.Spec.State.Seen)
				}
			}},
		{name: "expand: a draft that no longer holds sends the planning step back", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbSpec("units")
				s.State.Plan = &PlanState{Draft: &PlanDraft{Blob: "b", Turn: "t0", Step: "fix", Units: 1}}
				return s
			}(),
			facts: pbFacts(Facts{Draft: []PlanUnit{{ID: "a", Title: "a", Deps: []string{"zz"}}}}), sigs: []Signal{{Kind: SigScan}},
			check: func(t *testing.T, o Output) {
				st := o.Spec.State
				if st.Again["fix"] != 1 || st.Turn == nil || st.Turn.Step != "fix" || len(st.Gates) != 1 || !strings.HasPrefix(st.Gates[0], FindingPlanInvalid+"dep a") || hasKind(o, ActMaterialize) {
					t.Errorf("again %v turn %+v gates %v", st.Again, st.Turn, st.Gates)
				}
			}},
		{name: "A13: expand materializes the draft and starts ready units by weight up to max_parallel", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbSpec("units")
				s.State.Plan = &PlanState{Draft: &PlanDraft{Blob: "b", Digest: "d", Turn: "t0", Step: "fix", Units: 4}}
				return s
			}(),
			facts: pbFacts(Facts{Draft: []PlanUnit{{ID: "a", Title: "a"}, {ID: "b", Title: "b"}, {ID: "c", Title: "c", Deps: []string{"b"}}, {ID: "d", Title: "d", Deps: []string{"c"}}}}),
			sigs:  []Signal{{Kind: SigScan}},
			check: func(t *testing.T, o Output) {
				var started []string
				var laid []LaidUnit
				for _, a := range o.Actions {
					switch a.Kind {
					case ActExpand:
						started = append(started, a.Unit)
					case ActMaterialize:
						laid = a.Units
					}
				}
				if len(laid) != 4 || laid[1].Weight != 2 || laid[3].Depth != 2 || o.Spec.State.Plan.Rev != 1 || o.Spec.State.Plan.Draft != nil {
					t.Errorf("laid %+v plan %+v", laid, o.Spec.State.Plan)
				}
				if !slices.Equal(started, []string{"b", "a"}) || o.Phase != domain.PhaseWaiting || o.Spec.State.Wait.Kind != WaitUnits {
					t.Errorf("started %v phase %s", started, o.Phase)
				}
			}},
		{name: "A13: a dropped unit skips its dependents; the others go on", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("units")
				s.State.Plan = &PlanState{Rev: 1}
				s.State.Wait = &WaitState{Kind: WaitUnits, Since: now, Ref: "units"}
				return s
			}(),
			facts: pbFacts(Facts{Units: []UnitFact{{ID: "a", Item: "ia", State: UnitDropped, Seq: 1}, {ID: "d", Item: "id", Deps: []string{"a"}, State: UnitPending, Seq: 2},
				{ID: "b", Item: "ib", State: UnitRunning, Seq: 3}}}), sigs: []Signal{{Kind: SigSubflow, Ref: "ia"}},
			check: func(t *testing.T, o Output) {
				if !slices.ContainsFunc(o.Actions, func(a Action) bool { return a.Kind == ActSkip && a.Unit == "d" }) || o.Phase != domain.PhaseWaiting || hasKind(o, ActExpand) {
					t.Errorf("actions %+v phase %s", o.Actions, o.Phase)
				}
			}},
		{name: "A13: every unit has an outcome: join and go on to the next step", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("units")
				s.State.Plan = &PlanState{Rev: 1}
				s.State.Wait = &WaitState{Kind: WaitUnits, Since: now, Ref: "units"}
				return s
			}(),
			facts: pbFacts(Facts{Units: []UnitFact{{ID: "a", Item: "ia", State: UnitDone}, {ID: "b", Item: "ib", State: UnitSkipped}}}), sigs: []Signal{{Kind: SigSubflow, Ref: "ia"}},
			check: func(t *testing.T, o Output) {
				st := o.Spec.State
				if st.Step != "one" || st.Wait == nil || st.Wait.Ref != "one" || !hasKind(o, ActExpand) {
					t.Errorf("step %s wait %+v %v", st.Step, st.Wait, kinds(o.Actions))
				}
			}},
		{name: "A13: a subflow that did not get done takes the fail way", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("one")
				s.State.Wait = &WaitState{Kind: WaitUnits, Since: now, Ref: "one", Children: []string{"i1"}}
				return s
			}(),
			facts: func() Facts { ph := domain.PhaseDropped; return pbFacts(Facts{Subflow: &ph}) }(), sigs: []Signal{{Kind: SigSubflow, Ref: "i1"}},
			check: func(t *testing.T, o Output) {
				if q := o.Spec.State.Asked; q == nil || q.Code != domain.AskFlowStepFailed {
					t.Errorf("asked %+v", q)
				}
			}},
		{name: "A14: the release a member rides is achieved, the member goes on", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("train")
				s.State.Wait = &WaitState{Kind: WaitTrain, Since: now, Ref: "r1"}
				return s
			}(),
			facts: func() Facts { ph := domain.PhaseDone; return pbFacts(Facts{Release: &ph}) }(), sigs: []Signal{{Kind: SigTrain, Ref: "r1"}},
			check: func(t *testing.T, o Output) {
				if !hasKind(o, ActFinish) || o.Phase != domain.PhaseReview {
					t.Errorf("%s %v", o.Phase, kinds(o.Actions))
				}
			}},
		{name: "A14: the owner ended the release, the member returns to the station", phase: domain.PhaseWaiting,
			spec: func() Spec {
				s := pbSpec("train")
				s.State.Wait = &WaitState{Kind: WaitTrain, Since: now.Add(-time.Hour), Ref: "r1"}
				return s
			}(),
			facts: func() Facts { ph := domain.PhaseDropped; return pbFacts(Facts{Release: &ph}) }(), sigs: []Signal{{Kind: SigTrain, Ref: "r1"}},
			check: func(t *testing.T, o Output) {
				if w := o.Spec.State.Wait; o.Phase != domain.PhaseWaiting || w.Ref != "" || !w.Since.Equal(now) {
					t.Errorf("%s %+v", o.Phase, w)
				}
			}},
		{name: "A11: change the executor plays the step's role in this flow", phase: domain.PhaseOpen,
			spec: func() Spec {
				s := pbSpec("review")
				s.State.Asked = &Pending{Origin: FromHandBack, Code: domain.AskFlowIdle, FreeText: true}
				return s
			}(),
			facts: pbFacts(Facts{}), sigs: answer("change_executor", "x-new"),
			check: func(t *testing.T, o Output) {
				if ex := o.Spec.RoleExecutor["rev"].Executors(); len(ex) != 1 || ex[0] != "x-new" || o.Spec.State.Turn == nil || o.Spec.State.Turn.Executor != "x-new" {
					t.Errorf("roles %v turn %+v", o.Spec.RoleExecutor, o.Spec.State.Turn)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Flow: "f", Now: now, Spec: c.spec, Phase: c.phase, Signals: c.sigs, Facts: c.facts}
			o := Decide(in)
			c.check(t, o)
			// Level-triggered: replaying the same input gives the same output.
			if again := Decide(in); !slices.Equal(kinds(again.Actions), kinds(o.Actions)) || again.Phase != o.Phase {
				t.Errorf("replay differs: %v / %v", kinds(again.Actions), kinds(o.Actions))
			}
		})
	}
}
