package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const acceptedHead = "abcdef1234567"

// atFinalAccept drives a design-plan flow with two acceptance flows (place, pay) to its final acceptance; the project
// decides everything by itself except deploying and the classes given, owner.accept.result included.
func atFinalAccept(t *testing.T, owners ...domain.AskClass) (*env, string) {
	e, proj := deliveryEnv(t)
	pk, _ := packFS(t)
	if err := materials.RegisterWith(e.x, packMaterialSource{multiPacks{ps: []*packs.Pack{pk}}}); err != nil {
		t.Fatal(err)
	}
	autonomy := map[string]string{"deploy": "owner", "owner.accept.result": "auto"}
	for _, c := range owners {
		autonomy[string(c)] = "owner"
	}
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": autonomy,
		"role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev", "acceptor": "ops", "implementer": "impl",
			"verifier": "rev", "reviewer": "rev", "integrator": "ops"}})
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "design-plan")
	e.play(y, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: "---\nproblem: p\nnon_goals: []\nmodules: [orders]\ncontracts: []\nregistries: []\ncompat: []\n---\n# Design\n"}}})
	e.play(y, "design_review", Result{Conclusion: ResAdvance})
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc",
		Content: `{"flows":[{"id":"place","actions":[]},{"id":"pay","actions":[]}],"requirements":[]}`}}})
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: []Claim{{Kind: "flow", ID: "place"}, {Kind: "flow", ID: "pay"}}, Contract: testContract}})})
	e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	e.play(y, "confirm", Result{Conclusion: ResAdvance})
	e.deliver(e.unit(y, "u1").Item)
	return e, y
}

// notRun is a final acceptance that could not run the flows given: a failed row and obligation and an open blocker each.
func notRun(c Conclusion, flows ...string) Result {
	r := Result{Conclusion: c, Verification: "walkthrough=fail@" + acceptedHead, Obligations: []ObligationAnswer{{ID: "runtime:stubs", Status: ObligationPass, Locator: "test:stubs"}}}
	var rows []string
	for _, id := range []string{"place", "pay"} {
		status, answer := "pass", ObligationAnswer{ID: "flow:" + id, Status: ObligationPass, Locator: "test:" + id}
		if slices.Contains(flows, id) {
			status, answer = "fail", ObligationAnswer{ID: "flow:" + id, Status: ObligationFail}
			r.Findings = append(r.Findings, Finding{ID: "not-run-" + id, Severity: "blocker", Status: "open", Evidence: "no real gateway here"})
		}
		rows = append(rows, fmt.Sprintf(`{"id":%q,"status":%q,"evidence":"e"}`, id, status))
		r.Obligations = append(r.Obligations, answer)
	}
	r.Artifacts = []Artifact{{Kind: "acceptance_report", Content: `{"flows":[` + strings.Join(rows, ",") + `]}`}}
	return r
}

func heldBy(flows ...string) []string {
	var out []string
	for _, id := range flows {
		out = append(out, "final_accept/not-run-"+id, "final_accept/obligation:flow:"+id)
	}
	return out
}

// askAccept is a turn asking the owner to accept the result: "defer" waives the blockers given, "fix" none.
func askAccept(blockers []string) Result {
	dec := &Decision{Class: domain.ClassAcceptResult, Question: "accept without the real gateway?", Recommend: "defer",
		Options: []domain.AskOption{{ID: "defer", Label: "accept"}, {ID: "fix", Label: "fix first"}}}
	if blockers != nil {
		dec.Waives = []Waive{{Option: "defer", Blockers: blockers}}
	}
	return Result{Conclusion: ResDecide, Decision: dec}
}

func (e *env) answer(flow, choice string) {
	e.t.Helper()
	e.must(ownerID, "decision.answer", map[string]any{"id": flow, "choice": choice})
	e.sync()
}

// reaccept is a later final acceptance: its report revises the first one, which the owner confirms.
func (e *env) reaccept(flow string, r Result) {
	e.t.Helper()
	e.play(flow, "final_accept", r)
	e.must(ownerID, "revision.confirm", map[string]any{"id": e.spec(flow).State.Artifacts["acceptance_report"].Revision, "reason": "read"})
	e.sync()
}

func (e *env) refused(flow string, r Result, why string) {
	e.t.Helper()
	tn := e.current(flow)
	r.Summary = "s"
	raw, _ := json.Marshal(r)
	_, err := e.do(as(tn.Executor), "flow.report", map[string]any{"id": tn.ID, "result": json.RawMessage(raw)})
	if reasonOf(err) != "result_invalid" || !strings.Contains(err.Error(), why) {
		e.t.Fatalf("report in %s: %v, want result_invalid with %q", tn.Step, err, why)
	}
}

func (e *env) turnsOf(flow, step string) int {
	n := 0
	e.view(func(tx *store.Tx) error {
		its, err := items.TurnsOf(tx, flow)
		for _, it := range its {
			if ts, _, _ := turnOf(it); ts.Step == step {
				n++
			}
		}
		return err
	})
	return n
}

// The dead loop of itm_33afbfbd3bc82587: the owner accepts what the final acceptance could not run. The question has to
// name the blockers it waives, is put to the owner although the autonomy row is automatic, and the answer takes the flow
// straight to the merge, with the acceptance's verified commit and a record that leads to the answer.
func TestWaivedAcceptanceGoesToMerge(t *testing.T) {
	e, y := atFinalAccept(t)
	e.play(y, "final_accept", notRun(ResAgain, "place", "pay"))
	if b := e.item(e.current(y).ID).Body; !strings.Contains(b, "final_accept/obligation:flow:pay") {
		t.Fatalf("the increment brief does not list what holds the flow:\n%s", b)
	}
	e.refused(y, askAccept(nil), "decision.waives is required")
	e.refused(y, askAccept([]string{"final_accept/other"}), "does not hold the flow")
	e.play(y, "increment", askAccept(heldBy("place", "pay")))
	it := e.item(y)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || !strings.Contains(it.Ask.Params["waives"], "accept: final_accept/not-run-place") {
		t.Fatalf("waiving was not put to the owner: %s %+v", it.Phase, it.Ask)
	}
	e.answer(y, "defer")

	tn, st := e.current(y), e.spec(y).State
	if tn.Step != "merge" || e.turnsOf(y, "final_accept") != 1 || e.turnsOf(y, "increment") != 1 {
		t.Fatalf("after the owner accepted: step %s, gates %v, held %+v", tn.Step, st.Gates, st.Held)
	}
	var in TurnInput
	for _, s := range e.sp.starts {
		if s.Turn == tn.ID {
			_ = json.Unmarshal(s.TurnInput, &in)
		}
	}
	if in.Results["final_accept"].Verification != "walkthrough=fail@"+acceptedHead {
		t.Fatalf("the merge lost the commit the acceptance verified: %+v", in.Results)
	}
	if len(st.Waivers) != 1 || len(st.Waivers[0].Keys) != 4 || st.Waivers[0].Choice != "defer" || st.Waivers[0].Turn == "" {
		t.Fatalf("waivers %+v", st.Waivers)
	}
	e.view(func(tx *store.Tx) error {
		es, err := eventlog.Read(tx, st.Waivers[0].Event-1, 1)
		if err == nil && (len(es) != 1 || es[0].Event.Type != domain.EvDecisionResolved || es[0].Event.Object != y || es[0].Event.Actor.Type != domain.ActorHuman) {
			t.Errorf("the waiver does not lead to the owner's answer: %+v", es)
		}
		return err
	})
	e.guaranteed(y)
	e.verify()
}

// Without a waiver nothing changes for the gates: the owner's other answer leaves the blockers open. Sent back again on
// the same plan revision, the flow asks the owner itself instead of going round; its own option waives what holds it.
func TestUnchangedWorkSentBackAsksOwner(t *testing.T) {
	e, y := atFinalAccept(t)
	e.play(y, "final_accept", notRun(ResAgain, "pay"))
	e.play(y, "increment", askAccept(heldBy("pay")))
	e.answer(y, "fix")
	e.play(y, "increment", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "the gateway is back"}})
	e.reaccept(y, notRun(ResAdvance, "pay")) // advancing with an open blocker fails the gate all the same
	it := e.item(y)
	if it.Ask == nil || it.Ask.Code != domain.AskFlowIdle || it.Ask.Params["reason"] != ReasonUnchanged || len(e.spec(y).State.Waivers) != 0 {
		t.Fatalf("the same work sent back again: %s %+v", it.Phase, it.Ask)
	}
	if it.Ask.Params["waivable"] != "1" {
		t.Fatalf("the waive option is not marked: %+v", it.Ask.Params)
	}
	e.answer(y, ChoiceWaive)
	if tn := e.current(y); tn.Step != "merge" || len(e.spec(y).State.Waivers) != 1 {
		t.Fatalf("after waiving: step %s, gates %v", tn.Step, e.spec(y).State.Gates)
	}
	e.verify()
}

// A waiver covers the keys named and nothing else: the other blocker still needs its fix unit, the new acceptance passes
// over the waived keys only, and a blocker under another id holds the flow again.
func TestWaiverCoversNamedBlockersOnly(t *testing.T) {
	e, y := atFinalAccept(t)
	e.play(y, "final_accept", notRun(ResAgain, "place", "pay"))
	e.play(y, "increment", askAccept(heldBy("pay")))
	e.answer(y, "defer")
	if st := e.spec(y).State; e.current(y).Step != "increment" || !slices.Equal(st.Held.Keys, heldBy("place")) || st.Fingerprints["final_accept/not-run-pay"].Open {
		t.Fatalf("after a partial waiver: step %s held %+v", e.current(y).Step, st.Held)
	}
	e.play(y, "increment", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "fix placing", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fix-place", Title: "fix placing", Deps: []string{"u1"}, Contract: testContract}, Purpose: PurposeFix,
			FixOf: []string{"final_accept/not-run-place"}}}}})
	e.deliver(e.unit(y, "fix-place").Item)

	e.refused(y, notRun(ResAgain, "pay"), "the owner waived every open blocker of this result: conclude advance")
	unmet := notRun(ResAgain, "pay")
	unmet.Obligations[slices.IndexFunc(unmet.Obligations, func(o ObligationAnswer) bool { return o.ID == "flow:place" })].Status = ObligationFail
	e.refused(y, unmet, "these failed obligations are not waived: flow:place")
	worse := notRun(ResAdvance, "pay")
	worse.Findings = append(worse.Findings, Finding{ID: "double-charge", Severity: "blocker", Status: "open", Evidence: "pay.go:7"})
	e.reaccept(y, worse)
	if st := e.spec(y).State; e.current(y).Step != "increment" || !slices.Equal(st.Held.Keys, []string{"final_accept/double-charge"}) {
		t.Fatalf("a new blocker passed behind a waiver: step %s held %+v", e.current(y).Step, st.Held)
	}
	e.play(y, "increment", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 2, Reason: "fix charging", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fix-pay", Title: "fix charging", Deps: []string{"u1"}, Contract: testContract}, Purpose: PurposeFix,
			FixOf: []string{"final_accept/double-charge"}}}}})
	e.deliver(e.unit(y, "fix-pay").Item)
	e.reaccept(y, notRun(ResAdvance, "pay"))
	if st := e.spec(y).State; st.Step != "merge" {
		t.Fatalf("waived keys reported again held the flow: step %s gates %v", st.Step, st.Gates)
	}
	e.verify()
}

// With merge_own the owner's, the merge asks before its turn, and a failed merge hands back. Each answer starts a generation,
// and the turn input keeps the accepted acceptance's verified commit through them.
func TestWaivedResultCarriedAcrossAnswers(t *testing.T) {
	e, y := atFinalAccept(t, "merge_own")
	e.play(y, "final_accept", notRun(ResAgain, "pay"))
	e.play(y, "increment", askAccept(heldBy("pay")))
	e.answer(y, "defer")
	carried := func() {
		t.Helper()
		tn := e.current(y)
		var in TurnInput
		for _, s := range e.sp.starts {
			if s.Turn == tn.ID {
				_ = json.Unmarshal(s.TurnInput, &in)
			}
		}
		if tn.Step != "merge" || in.Results["final_accept"].Verification != "walkthrough=fail@"+acceptedHead {
			t.Fatalf("gen %d, turn in %s, results %+v", tn.Gen, tn.Step, in.Results)
		}
	}
	e.answer(y, "yes") // the merge_own question
	carried()
	e.play(y, "merge", Result{Conclusion: ResFail})
	e.answer(y, "retry")
	carried()
}

// A new version of the subject while the question is open: the late answer waives nothing on the new version.
func TestStaleAnswerWaivesNothing(t *testing.T) {
	p, _ := setupPRPlaybook(t)
	f := p.openReview(pr("pr-301-opened", "pr.opened", "o/r#301", "sha1", "alice", size(12, 400, 20)))
	p.play(f, "ack", Result{Conclusion: ResAdvance, Change: reportedSmall})
	p.play(f, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	p.play(f, "reply", askAccept([]string{"review/F1"}))
	if !p.attach(p.arriveWith(pr("pr-301-updated", "pr.updated", "o/r#301", "sha2", "", size(12, 400, 20)))) {
		t.Fatal("pr.updated did not attach")
	}
	p.sync()
	p.answer(f, "defer")
	if st := p.spec(f).State; st.Subject != "sha2" || len(st.Waivers) != 0 {
		t.Fatalf("subject %s, waivers %+v", st.Subject, st.Waivers)
	}
}

// What a waiver does not reach: stub debt, obligations left unanswered, and blockers of a step with an outward effect
// (a merge conflict); nor does it skip a judgement of work that changed since.
func TestWaiverLimits(t *testing.T) {
	accept := packs.Step{ID: "accept", Role: "rev", Brief: "b", Pass: []string{packs.GateObligationsMet, packs.GateFindingsClear, packs.GateStubsClear},
		On: map[string]string{"advance": "merge", "again": "increment"}}
	g := &packs.Playbook{ID: "g", Roles: map[string]packs.Role{"rev": {}}, Steps: []packs.Step{accept, {ID: "increment", Role: "rev", Brief: "b"}, {ID: "merge", Role: "rev", Brief: "b"}}}
	key := "accept/F1"
	after := func(change func(*State)) string {
		st := State{Step: "increment", Gen: 2, Plan: &PlanState{Rev: 1}, Last: &Last{Turn: "t2"}, Review: &ReviewState{Gen: 1, Open: 1, ReviewedTurn: "t1"},
			Held: &HeldState{Step: "accept", Turn: "t1", Keys: []string{key}, Rev: 1, Answered: true}}
		change(&st)
		d := &decider{s: Spec{Driver: DriverPlaybook, Graph: g, State: st}, phase: domain.PhaseOpen}
		d.waive(Waive{Option: "ok", Blockers: []string{key}}, 7)
		return d.st().Step
	}
	for name, c := range map[string]struct {
		change func(*State)
		want   string
	}{
		"nothing else holds it": {func(*State) {}, "merge"},
		"stub debt":             {func(st *State) { st.Stubs = map[string]StubDebt{"s": {Open: true}} }, "increment"},
		"unanswered obligation": {func(st *State) { st.Held.Answered = false }, "increment"},
		"another revision":      {func(st *State) { st.Plan.Rev = 2 }, "increment"},
		"no plan, a later turn": {func(st *State) { st.Plan, st.Held.Rev = nil, 0 }, "increment"},
		"no plan, same turn":    {func(st *State) { st.Plan, st.Held.Rev, st.Last.Turn = nil, 0, "t1" }, "merge"},
		"keys not listed":       {func(st *State) { st.Held.More = 1 }, "increment"},
	} {
		if got := after(c.change); got != c.want {
			t.Errorf("%s: step %s, want %s", name, got, c.want)
		}
	}
	conflict := []Finding{{ID: "conflict:1", Severity: "blocker", Status: "open", Evidence: "a.go"}}
	if ks := (&State{}).holding(packs.Step{ID: "merge", Effects: []string{"merge_own"}, Pass: []string{packs.GateHasVerification}}, conflict, nil); len(ks) > 0 {
		t.Errorf("a merge conflict can be waived: %v", ks)
	}
	if errs := checkFields(Result{Conclusion: ResDecide, Summary: "s", Decision: &Decision{Class: domain.ClassTradeoff, Question: "q",
		Options: []domain.AskOption{{ID: "a", Label: "a"}, {ID: "b", Label: "b"}}, Waives: []Waive{{Option: "c", Blockers: []string{key}}}}}); len(errs) != 2 {
		t.Errorf("waives of another class and option: %v", errs)
	}
}

// Without a plan the same holds at a gate step: pr-review goes to the merge question once the owner waived the review's
// blocker.
func TestWaiverPassesGateStep(t *testing.T) {
	p, _ := setupPRPlaybook(t)
	f := p.openReview(pr("pr-300-opened", "pr.opened", "o/r#300", "sha1", "alice", size(12, 400, 20)))
	p.play(f, "ack", Result{Conclusion: ResAdvance, Change: reportedSmall})
	p.play(f, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	p.play(f, "reply", askAccept([]string{"review/F1"}))
	p.answer(f, "defer")
	p.play(f, "reply", Result{Conclusion: ResAdvance})
	if st := p.spec(f).State; st.Step != "merge_ask" {
		t.Fatalf("step %s, review %+v", st.Step, st.Review)
	}
}

// A cross-host turn checks its waives and waived blockers offline as flow.report does.
func TestWaiversOffline(t *testing.T) {
	ctx := OfflineValidationContext{V: ValidationContextVersion, Step: "final_accept", Pass: []string{packs.GateFindingsClear, packs.GateObligationsMet},
		Obligations: []string{"flow:pay"}, Waived: heldBy("pay")}
	r := Result{Conclusion: ResAdvance, Summary: "s", Findings: []Finding{{ID: "not-run-pay", Severity: "blocker", Status: "open", Evidence: "e"}},
		Obligations: []ObligationAnswer{{ID: "flow:pay", Status: ObligationFail}}}
	raw, _ := json.Marshal(r)
	if errs := ValidateOffline(ctx, raw); len(errs) != 0 {
		t.Errorf("waived blockers refused offline: %v", errs)
	}
	ctx.Waived = nil
	if errs := ValidateOffline(ctx, raw); len(errs) != 2 {
		t.Errorf("open blockers passed offline: %v", errs)
	}
	ctx = OfflineValidationContext{V: ValidationContextVersion, Step: "increment", Held: heldBy("pay")}
	for want, res := range map[int]Result{0: askAccept(heldBy("pay")), 1: askAccept(nil)} {
		res.Summary = "s"
		raw, _ := json.Marshal(res)
		if errs := ValidateOffline(ctx, raw); len(errs) != want {
			t.Errorf("want %d problems: %v", want, errs)
		}
	}
}
