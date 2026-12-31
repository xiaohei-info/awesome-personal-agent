package flow

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// focusKinds is the pack source of the project-level material kinds the flow pack declares.
type focusKinds struct{}

func (focusKinds) MaterialKinds() map[string]string {
	return map[string]string{"review_focus": "proposed", "verify_guide": "proposed"}
}

// Review hardening of the playbook flow: pre-existing findings, the second-round baseline, the delivery note gates and
// the rework hand-back.

func finding(id string, pre bool) Finding {
	return Finding{ID: id, Severity: "blocker", Status: "open", Evidence: "a.go:1", PreExisting: pre}
}

func reportOn(spec Spec, r Result) Output {
	f, sigs := pbReport(r, Facts{})
	return Decide(Input{Flow: "f", Now: now, Spec: spec, Phase: domain.PhaseOpen, Facts: f, Signals: sigs})
}

// A pre-existing blocker neither fails findings_clear nor counts as a blocker that came back.
func TestPreExistingFindingIsExempt(t *testing.T) {
	adv := func(fs ...Finding) Result {
		return Result{Conclusion: ResAdvance, Summary: "s", Findings: fs, Progress: Progress{Progressed: true}}
	}
	if o := reportOn(pbInFlight("review", "rev"), adv(finding("F1", true))); o.Spec.State.Again["review"] != 0 || o.Spec.State.Review.Open != 0 {
		t.Errorf("a pre-existing blocker held the gate: again %v review %+v", o.Spec.State.Again, o.Spec.State.Review)
	}
	if o := reportOn(pbInFlight("review", "rev"), adv(finding("F1", false))); o.Spec.State.Again["review"] != 1 || o.Spec.State.Review.Open != 1 {
		t.Errorf("a new blocker did not hold the gate: again %v review %+v", o.Spec.State.Again, o.Spec.State.Review)
	}
	again := func(pre bool) Output {
		s := pbInFlight("review", "rev")
		s.State.Fingerprints = map[string]Fingerprint{"review/F1": {Closed: true}}
		return reportOn(s, adv(finding("F1", pre)))
	}
	if q := again(true).Spec.State.Asked; q != nil {
		t.Errorf("a pre-existing blocker came back as not converging: %+v", q)
	}
	if q := again(false).Spec.State.Asked; q == nil || q.Code != domain.AskFlowNotConverging {
		t.Errorf("a real blocker that came back was not handed back: %+v", q)
	}
}

// The review state counts rounds across generations and takes the reviewed commit from the first source that has one.
func TestReviewStateBaseline(t *testing.T) {
	rv := func(s Spec, r Result) *ReviewState {
		r.Conclusion, r.Summary, r.Progress = ResAdvance, "s", Progress{Progressed: true}
		return reportOn(s, r).Spec.State.Review
	}
	s := pbInFlight("review", "rev")
	s.State.Subject = "abcdef1234567"
	s.State.Handoff = &Handoff{Commit: "1111111"}
	got := rv(s, Result{ReviewedCommit: "2222222"})
	if got.Round != 1 || got.ReviewedCommit != "2222222" || got.ReviewedTurn != "t1" {
		t.Errorf("reviewed_commit first: %+v", got)
	}
	if got := rv(s, Result{Evidence: []string{"commit:3333333"}}); got.ReviewedCommit != "abcdef1234567" {
		t.Errorf("a commit-like subject version before evidence: %+v", got)
	}
	s.State.Subject = "v7"
	if got := rv(s, Result{Evidence: []string{"pr:o/r#1", "commit:3333333"}}); got.ReviewedCommit != "3333333" {
		t.Errorf("the turn's evidence before the delivering turn's commit: %+v", got)
	}
	if got := rv(s, Result{}); got.ReviewedCommit != "1111111" {
		t.Errorf("the delivering turn's commit: %+v", got)
	}
	s.State.Handoff = nil
	s.State.Gen, s.State.Review = 2, &ReviewState{Gen: 1, Round: 1, ReviewedCommit: "4444444"}
	s.State.Turn.Gen = 2
	if got := rv(s, Result{}); got.Round != 2 || got.ReviewedCommit != "4444444" || got.Gen != 2 {
		t.Errorf("the round counts across generations and the old commit stays: %+v", got)
	}
}

// has_assumptions and has_rollback decide on the report and on the recorded state, and refuse placeholders.
func TestDeliveryNoteGates(t *testing.T) {
	spec := func() Spec {
		s := pbInFlight("implement", "impl")
		s.Graph.Steps[0].Pass = []string{packs.GateHasVerification, packs.GateHasAssumptions, packs.GateHasRollback}
		return s
	}
	ok := Result{Conclusion: ResAdvance, Summary: "s", Verification: "go test ok", Progress: Progress{Progressed: true},
		Assumptions: []string{"the queue is idle at deploy time"}, Rollback: "revert the merge commit and redeploy"}
	o := reportOn(spec(), ok)
	if o.Spec.State.Step != "review" || !o.Spec.State.Last.HasAssumptions || !o.Spec.State.Last.HasRollback {
		t.Errorf("a full delivery note: step %s last %+v", o.Spec.State.Step, o.Spec.State.Last)
	}
	for name, mod := range map[string]func(*Result){
		"no assumptions":       func(r *Result) { r.Assumptions = nil },
		"placeholder":          func(r *Result) { r.Assumptions = []string{"N/A"} },
		"too short assumption": func(r *Result) { r.Assumptions = []string{"ok"} },
		"no rollback":          func(r *Result) { r.Rollback = "" },
		"short rollback":       func(r *Result) { r.Rollback = "revert" },
		"placeholder rollback": func(r *Result) { r.Rollback = "  待定  " },
	} {
		r := ok
		mod(&r)
		o := reportOn(spec(), r)
		if o.Spec.State.Step != "implement" || o.Spec.State.Again["implement"] != 1 {
			t.Errorf("%s: step %s again %v", name, o.Spec.State.Step, o.Spec.State.Again)
		}
	}
	if len(o.Spec.State.Handoff.Assumptions) != 1 || o.Spec.State.Handoff.Rollback == "" {
		t.Errorf("the delivery note is not handed on: %+v", o.Spec.State.Handoff)
	}
}

// A hand-back for the rework limit names the step and the counts, offers a re-plan, and the re-plan starts the count
// over and puts the owner's note into the next brief.
func TestReworkHandBackReplan(t *testing.T) {
	s := pbInFlight("review", "rev")
	s.State.Again = map[string]int{"review": 3}
	q := reportOn(s, Result{Conclusion: ResAgain, Summary: "s"}).Spec.State.Asked
	if q == nil || q.Code != domain.AskFlowBudgetExhausted || q.Params["limit"] != "again" || q.Params["step"] != "review" || q.Params["count"] != "4" || q.Params["max"] != "3" {
		t.Fatalf("hand-back %+v", q)
	}
	ids := map[string]bool{}
	for _, o := range q.Options {
		ids[o.ID] = true
	}
	if !ids["replan"] || !ids["more_turns"] || !ids["change_executor"] || !ids["end"] {
		t.Errorf("options %+v", q.Options)
	}
	if turns := handBackOptions(domain.AskFlowBudgetExhausted, map[string]string{"limit": "turns"}); turns[0].ID != "more_turns" {
		t.Errorf("a turn-limit hand-back is unchanged: %+v", turns)
	}
	nc := handBackOptions(domain.AskFlowNotConverging, nil)
	if !strings.Contains(fmt.Sprint(nc), "change_executor") {
		t.Errorf("not converging offers a new executor: %+v", nc)
	}
	h := handedBack(domain.AskFlowBudgetExhausted, q.Params)
	h.Graph, h.State.Step, h.State.Again = graph(), "review", map[string]int{"review": 4}
	o := Decide(Input{Flow: "f", Now: now, Spec: h, Phase: domain.PhaseOpen, Facts: pbFacts(Facts{}), Signals: answer("replan", "split into two changes")})
	st := o.Spec.State
	if st.Again["review"] != 0 || len(st.Decided) != 1 || st.Decided[0].Choice != "replan" || st.Decided[0].Text != "split into two changes" {
		t.Errorf("after the re-plan: again %v decided %+v", st.Again, st.Decided)
	}
}

func TestCheckResultDeliveryNote(t *testing.T) {
	base := func(extra string) json.RawMessage {
		return json.RawMessage(`{"conclusion":"advance","summary":"s","progress":{"progressed":true}` + extra + `}`)
	}
	for extra, valid := range map[string]bool{
		``:                                     true,
		`,"reviewed_commit":"abc1234"`:         true,
		`,"reviewed_commit":"not-a-commit"`:    false,
		`,"reviewed_commit":"abc12"`:           false,
		`,"assumptions":["a real assumption"]`: true,
		`,"assumptions":[" "]`:                 false,
		`,"rollback":"` + strings.Repeat("x", 1001) + `"`:                                    false,
		`,"findings":[{"id":"F1","severity":"blocker","status":"open","pre_existing":true}]`: true,
	} {
		if _, err := CheckResult(base(extra)); (err == nil) != valid {
			t.Errorf("%.60s: valid %v, err %v", extra, valid, err)
		}
	}
	var many []string
	for range MaxAssumptions + 1 {
		many = append(many, "an assumption")
	}
	b, _ := json.Marshal(many)
	if _, err := CheckResult(base(`,"assumptions":` + string(b))); err == nil {
		t.Error("21 assumptions were accepted")
	}
}

// The brief carries the second-round baseline, the last-round warning, the delivery note and the focus material.
func TestBriefCarriesReviewHardening(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a")
	x := e.projectItem(proj, "x")
	e.must(ownerID, "flow.start", map[string]any{"item": x, "playbook": "change-delivery"})
	e.sync()
	var focus strings.Builder
	for i := range 20 {
		fmt.Fprintf(&focus, "focus line %d\n\n", i)
	}
	if err := materials.RegisterWith(e.x, focusKinds{}); err != nil {
		t.Fatal(err)
	}
	e.must(ownerID, "material.commit", map[string]any{"project": proj, "kind": "review_focus", "title": "focus", "content": focus.String(), "reason": "test"})
	sp := e.spec(x)
	sp.State.Step = "review"
	sp.State.Again = map[string]int{"review": 3}
	sp.State.Review = &ReviewState{Gen: 1, Round: 1, ReviewedCommit: "abc1234", ReviewedTurn: "t0"}
	sp.State.Handoff = &Handoff{Assumptions: []string{"the cache is warm"}, Rollback: "revert the merge"}
	fi := e.item(x)
	e.update(func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		b, _, err := e.f.brief(tx, fi, sp, Facts{}, pol, &Turn{No: 3, Gen: 1, Step: "review", Role: "reviewer", Executor: "px.a"}, nil, nil)
		if err != nil {
			return err
		}
		for _, want := range []string{"abc1234（回合 t0）", "the cache is warm", "revert the merge", "focus line 0", "focus line 14", "3/3"} {
			if !strings.Contains(b, want) {
				t.Errorf("the brief lacks %q:\n%s", want, b)
			}
		}
		if strings.Contains(b, "git") { // how to read the change since the baseline is the step template's to say
			t.Errorf("the kernel brief names a tool:\n%s", b)
		}
		if strings.Contains(b, "focus line 15") {
			t.Errorf("the focus text is not cut at 15 lines:\n%s", b)
		}
		if i, j := strings.Index(b, "focus line 0"), strings.Index(b, "预算："); i < 0 || j < 0 || i > j {
			t.Errorf("the focus text is not at the top:\n%s", b)
		}
		return nil
	})
}

// The project's verify_guide reaches the acceptance turn's brief on its own; a project without one briefs as before.
func TestVerifyGuideReachesTheAcceptanceBrief(t *testing.T) {
	e := setup(t)
	proj := e.deliveryProject()
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "plan-units")
	brief := func() (b string) {
		fi, sp := e.item(x), e.spec(x)
		e.update(func(tx *store.Tx) error {
			_, pol, err := policy.Current(tx)
			if err != nil {
				return err
			}
			b, _, err = e.f.brief(tx, fi, sp, Facts{}, pol, &Turn{No: 3, Gen: 1, Step: "accept", Role: "acceptor", Executor: "planner"}, nil, nil)
			return err
		})
		return b
	}
	if b := brief(); b == "" || strings.Contains(b, "参考材料") {
		t.Errorf("a brief without a verify_guide:\n%s", b)
	}
	if err := materials.RegisterWith(e.x, focusKinds{}); err != nil {
		t.Fatal(err)
	}
	e.must(ownerID, "material.commit", map[string]any{"project": proj, "kind": "verify_guide", "title": "guide", "content": "run make smoke first", "reason": "test"})
	if b := brief(); !strings.Contains(b, "verify_guide") || !strings.Contains(b, "run make smoke first") {
		t.Errorf("the brief lacks the verify_guide:\n%s", b)
	}
}
