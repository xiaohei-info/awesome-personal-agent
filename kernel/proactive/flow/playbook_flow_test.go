package flow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// as is the Agent of an executor reporting its own turns (the turn's assignee).
func as(executor string) command.Identity {
	return command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: executor, Via: domain.ViaCLI}, Level: authz.LevelDelegate}
}

// deliveryEnv is the Case 2A project: routine autonomy, merge_own and deploy are the owner's in the project, core paths
// under kernel/orders, roles mapped to executors of an Agent whose card opens "Decide for me".
func deliveryEnv(t *testing.T) (*env, string) {
	e := setup(t)
	return e, e.deliveryProject()
}

// deliveryProject creates the Case 2A project and the executors its roles map to.
func (e *env) deliveryProject() string {
	for _, id := range []string{"impl", "planner", "ops"} {
		e.must(ownerID, "executor.put", map[string]any{"id": id, "kind": "external-cli"})
	}
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE executors_entry SET harness = 'agentx'`)
		return err
	})
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(ownerID, "project.create", map[string]any{"name": "ledger-app"}), &p)
	e.must(ownerID, "project.automation", map[string]any{"id": p.ID,
		"autonomy":      map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]string{"implementer": "impl", "reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"},
		"small_change":  map[string]any{"core_paths": []string{"kernel/orders/**", "kernel/risk/**"}}})
	return p.ID
}

func (e *env) projectItem(project, title string) string {
	var out struct{ ID string }
	_ = json.Unmarshal(e.must(ownerID, "item.create", map[string]any{"kind": "task", "title": title, "phase": "open", "project": project}), &out)
	return out.ID
}

func (e *env) startPlaybook(item, playbook string) {
	e.t.Helper()
	e.must(ownerID, "flow.start", map[string]any{"item": item, "playbook": playbook})
	e.sync()
}

// current is the flow's turn in flight with its step and executor.
func (e *env) current(flow string) Turn {
	e.t.Helper()
	t := e.spec(flow).State.Turn
	if t == nil {
		e.t.Fatalf("flow %s has no turn in flight (phase %s, state %+v)", flow, e.item(flow).Phase, e.spec(flow).State)
	}
	return *t
}

// play reports the current turn of flow as its executor, after checking the step it is in, then lets the engine run.
func (e *env) play(flow, step string, r Result) Turn {
	e.t.Helper()
	t := e.current(flow)
	if t.Step != step {
		e.t.Fatalf("flow %s: turn in step %s, want %s", flow, t.Step, step)
	}
	if r.Summary == "" {
		r.Summary = step + " done"
	}
	if !r.Progress.Progressed {
		r.Progress = Progress{Progressed: true, Actions: []string{step}}
	}
	if step == "implement" && r.Conclusion == ResAdvance && r.Assumptions == nil { // the delivery note the implement step requires
		r.Assumptions, r.Rollback = []string{"the base branch is green"}, "revert the merge commit"
	}
	// The executor reports from inside its turn's run, as a background caller does: its commands carry the run's chain
	// depth plus one (§14.9).
	who := as(t.Executor).(command.Trusted)
	for _, st := range e.sp.starts {
		if st.Turn == t.ID {
			who.Unattended, who.RunDepth = true, st.Depth
		}
	}
	e.report(who, t.ID, r)
	e.sync()
	return t
}

// questions counts the questions put on these items (decision.requested).
func (e *env) questions(ids ...string) int {
	n := 0
	for _, id := range ids {
		n += e.count(domain.EvDecisionRequested, id)
	}
	return n
}

func (e *env) tick(d time.Duration) {
	e.t.Helper()
	e.now = e.now.Add(d)
	if _, err := e.clk.Tick(bg); err != nil {
		e.t.Fatal(err)
	}
	e.sync()
}

func (e *env) timerAt(id string) (time.Time, bool) {
	var at time.Time
	var ok bool
	e.update(func(tx *store.Tx) error {
		tm, found, err := clock.Get(tx, id)
		at, ok = tm.At, found
		return err
	})
	return at, ok
}

func (e *env) releases(project string) []string {
	var out []string
	e.update(func(tx *store.Tx) error {
		all, err := items.List(tx, items.Filter{})
		for _, it := range all {
			if sp, ok := specOf(it); ok && sp.Train != nil && it.Project == project {
				out = append(out, it.ID)
			}
		}
		return err
	})
	return out
}

var (
	bigChange   = &Change{Files: 14, Additions: 600, Deletions: 20, Paths: []string{"kernel/orders/place.go", "kernel/orders/place_test.go"}}
	smallChange = &Change{Files: 1, Additions: 3, Deletions: 1, Paths: []string{"docs/a.md"}}
	blocker     = func(id string) Finding {
		return Finding{ID: id, Severity: "blocker", Evidence: "kernel/orders/place.go:42 double charge", Status: "open"}
	}
)

// implemented drives a change-delivery flow from its start to the merge question: implement (core paths, so review),
// review sends F1 back, fix, review passes.
func (e *env) implemented(x string) {
	e.t.Helper()
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "go test ./kernel/orders/... ok", Evidence: []string{"pr:o/r#7"}})
	e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1"), {ID: "F2", Severity: "nit", Status: "open"}}})
	e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange})
	e.play(x, "review", Result{Conclusion: ResAdvance})
}

// Case 2A (W29 design §10.4): change-delivery under the project's safety valve. The reports come from inside the turn
// runs, so a long flow must not use up the chain depth turn by turn. From the start to green no question;
// the merge and the deploy are the only two questions; the train departs after the quiet window and the release carries
// the member to done.
func TestCase2AChangeDelivery(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "fix the double charge")
	e.startPlaybook(x, "change-delivery")
	sp := e.spec(x)
	if b := sp.Budget; b.MaxTurns != 20 || b.MaxAgain != 3 || b.MaxIdle != 2 || b.MaxParallel != 3 || sp.Pack != "flow@1.3.0" || sp.Graph == nil {
		t.Fatalf("budget or pin: %+v %s", b, sp.Pack)
	}
	t1 := e.current(x)
	if t1.Step != "implement" || t1.Executor != "impl" || t1.Runner != "task" || e.sp.starts[0].Runner != "task" {
		t.Fatalf("first turn: %+v", t1)
	}
	var ps []decisions.PermitRow
	e.update(func(tx *store.Tx) (err error) { ps, err = decisions.FlowPermits(tx, x); return })
	if len(ps) != 1 || ps[0].Effect != domain.ClassPushBranch || ps[0].State != decisions.PermitGranted || ps[0].Via != decisions.ViaAutonomy {
		t.Fatalf("push_branch permit: %+v", ps)
	}
	if !strings.Contains(e.item(t1.ID).Body, ps[0].ID) {
		t.Error("the implement brief does not list its permit")
	}

	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "go test ./kernel/orders/... ok"})
	t2 := e.current(x)
	if t2.Step != "review" || t2.Executor != "rev" {
		t.Fatalf("core paths must be reviewed by the reviewer: %+v", t2)
	}
	// 3: a work-internal question during the turn is decided at once; the turn stays open, nothing is pushed.
	e.must(as("rev"), "decision.request", map[string]any{"id": t2.ID, "ask": map[string]any{"question": "fix the nit now or later?",
		"class": "work.fix", "options": []map[string]string{{"id": "now", "label": "now"}, {"id": "later", "label": "later"}}, "recommend": "now"}})
	if e.item(t2.ID).Phase != domain.PhaseOpen {
		t.Fatal("a work.fix question moved the turn")
	}
	e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1"), {ID: "F2", Severity: "nit", Status: "open"}}})
	if fp := e.spec(x).State.Fingerprints["review/F1"]; !fp.Open {
		t.Fatalf("fingerprint review/F1 not open: %+v", e.spec(x).State.Fingerprints)
	}
	e.play(x, "fix", Result{Conclusion: ResAdvance, Change: bigChange})
	if fp := e.spec(x).State.Fingerprints["review/F1"]; fp.Open || !fp.Closed {
		t.Fatalf("the fix did not close review/F1: %+v", fp)
	}
	t4 := e.current(x)
	if t4.Step != "review" || !strings.Contains(e.item(t4.ID).Body, "review/F1") {
		t.Fatalf("the second review does not carry F1: %+v", t4)
	}
	if n := e.questions(x); n != 0 {
		t.Fatalf("questions from the start to green = %d, want 0", n)
	}
	e.play(x, "review", Result{Conclusion: ResAdvance})
	// 5: merge_own is the owner's in this project: exactly one question.
	it := e.item(x)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowDecision || e.questions(x) != 1 {
		t.Fatalf("merge question: %s %+v (%d questions)", it.Phase, it.Ask, e.questions(x))
	}
	if c := domain.AskClass(it.Ask.Params["class"]); c != domain.ClassMergeOwn && c != domain.ClassMergeExternal {
		t.Fatalf("merge question class %s", c)
	}
	if _, err := e.do(as("impl"), "decision.answer", map[string]any{"id": x, "choice": "yes"}); exitOf(err) != domain.ExitWebOnly {
		t.Fatalf("an Agent answered the merge question: %v", err)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	if g := e.spec(x).State.Gen; g != 2 {
		t.Fatalf("gen after the answer = %d", g)
	}
	e.play(x, "merge", Result{Conclusion: ResAdvance, Evidence: []string{"commit:abc"}})
	// 6: at the station; quiet project, the timer is 30 minutes away.
	if w := e.spec(x).State.Wait; e.item(x).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitTrain || w.Ref != "" {
		t.Fatalf("not at the station: %+v", w)
	}
	if at, ok := e.timerAt(TrainTimerID(proj)); !ok || !at.Equal(e.now.Add(30*time.Minute)) {
		t.Fatalf("train timer %v %v", at, ok)
	}
	e.guaranteed(x)
	e.tick(29 * time.Minute)
	if len(e.releases(proj)) != 0 {
		t.Fatal("departed before the quiet window")
	}
	e.tick(time.Minute)
	rs := e.releases(proj)
	if len(rs) != 1 {
		t.Fatalf("releases = %v", rs)
	}
	r := rs[0]
	if rsp := e.spec(r); rsp.Playbook != "release" || !slices.Equal(rsp.Train.Members, []string{x}) || rsp.Train.Reason != DepartQuiet || e.spec(x).State.Wait.Ref != r {
		t.Fatalf("release %+v, member wait %+v", rsp.Train, e.spec(x).State.Wait)
	}
	// 7: the deploy is the owner's: the second question.
	if it := e.item(r); it.Phase != domain.PhaseNeedsInput || it.Ask.Params["class"] != string(domain.ClassDeploy) {
		t.Fatalf("deploy question: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": r, "choice": "yes"})
	e.sync()
	if d := e.current(r); d.Step != "deploy" || d.Executor != "ops" {
		t.Fatalf("deploy turn %+v", d)
	}
	e.play(r, "deploy", Result{Conclusion: ResAdvance, Evidence: []string{"commit:abc"}})
	e.play(r, "verify", Result{Conclusion: ResAdvance, Verification: "version = main HEAD, health ok, smoke ok"})
	e.play(r, "publish", Result{Conclusion: ResAdvance, Evidence: []string{"commit:abc"}})
	if p := e.item(r).Phase; p != domain.PhaseDone {
		t.Fatalf("release phase %s", p)
	}
	if p := e.item(x).Phase; p != domain.PhaseReview && p != domain.PhaseDone {
		t.Fatalf("member after the release: %s %+v", p, e.spec(x).State)
	}
	if n := e.questions(x, r); n != 2 {
		t.Fatalf("questions in the whole delivery = %d, want 2 (merge, deploy)", n)
	}
	if e.count(domain.EvFlowFinished, x) != 1 || e.count(domain.EvFlowFinished, r) != 1 {
		t.Fatal("each flow finishes once")
	}
	if _, ok := e.timerAt(TrainTimerID(proj)); ok {
		t.Error("a train timer is left behind")
	}
	e.guaranteed(x)
	e.verify()
}

// Case 2A row 2: an implementation without verification counts as rework; the next implement turn carries the kernel
// finding gate:has_verification.
func TestCase2AMissingVerificationIsRework(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	t1 := e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange})
	t2 := e.current(x)
	if t2.Step != "implement" || t2.ID == t1.ID || e.spec(x).State.Again["implement"] != 1 {
		t.Fatalf("not reworked: %+v again %v", t2, e.spec(x).State.Again)
	}
	if !strings.Contains(e.item(t2.ID).Body, "gate:has_verification") {
		t.Fatalf("the rework brief lacks the kernel finding:\n%s", e.item(t2.ID).Body)
	}
}

// Case 2A rows 6 and the small path: a small change skips the review; a change that affects the runtime departs at once.
func TestCase2ASmallChangeAndRuntimeDeparture(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "typo")
	e.startPlaybook(x, "change-delivery")
	rt := *smallChange
	rt.AffectsRuntime = true
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: &rt, Verification: "ok"})
	if e.item(x).Ask == nil || e.questions(x) != 1 {
		t.Fatalf("a small change goes straight to the merge question: %s %+v", e.item(x).Phase, e.spec(x).State)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	e.play(x, "merge", Result{Conclusion: ResAdvance})
	rs := e.releases(proj)
	if len(rs) != 1 || e.spec(rs[0]).Train.Reason != DepartRuntime {
		t.Fatalf("no immediate departure: %v", rs)
	}
}

// Case 2A row 8: the review lists F1 open again after the fix closed it: not converging, exactly one question.
func TestCase2ANotConverging(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	e.play(x, "fix", Result{Conclusion: ResAdvance})
	e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	it := e.item(x)
	if it.Ask == nil || it.Ask.Code != domain.AskFlowNotConverging || !strings.Contains(it.Ask.Params["fingerprints"], "review/F1") || e.questions(x) != 1 {
		t.Fatalf("not handed back as not converging: %s %+v", it.Phase, it.Ask)
	}
}

// Case 2A row 9: the review sends work back a fourth time: flow_budget_exhausted for the step review; "more turns" goes
// on with the fix.
func TestCase2AReworkBudget(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "ok"})
	for i, id := range []string{"F1", "F2", "F3", "F4"} {
		e.play(x, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker(id)}})
		if i < 3 {
			e.play(x, "fix", Result{Conclusion: ResAdvance})
		}
	}
	it := e.item(x)
	if it.Ask == nil || it.Ask.Code != domain.AskFlowBudgetExhausted || it.Ask.Params["step"] != "review" || it.Ask.Params["limit"] != "again" {
		t.Fatalf("rework budget: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "more_turns"})
	e.sync()
	if t4 := e.current(x); t4.Step != "fix" {
		t.Fatalf("after more turns: %+v", t4)
	}
}

// boarded drives a change-delivery flow to the station.
func (e *env) boarded(x string) {
	e.t.Helper()
	e.implemented(x)
	e.must(ownerID, "decision.answer", map[string]any{"id": x, "choice": "yes"})
	e.sync()
	e.play(x, "merge", Result{Conclusion: ResAdvance})
}

// Case 2A rows 10 and 11: a second delivery boarding inside the quiet window rides the same release; a failed release
// verification rolls back with the deploy permit of the same generation and hands the release back; the members stay
// on the train.
func TestCase2ATrainSharedAndRollback(t *testing.T) {
	e, proj := deliveryEnv(t)
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.boarded(x)
	e.tick(10 * time.Minute)
	x2 := e.projectItem(proj, "x2")
	e.startPlaybook(x2, "change-delivery")
	if at, _ := e.timerAt(TrainTimerID(proj)); !at.Equal(t0.Add(24 * time.Hour)) {
		t.Fatalf("a delivery in flight: the train waits for max_wait, timer %v", at)
	}
	e.boarded(x2)
	if at, _ := e.timerAt(TrainTimerID(proj)); !at.Equal(e.now.Add(30 * time.Minute)) {
		t.Fatalf("quiet again: timer %v", at)
	}
	e.tick(30 * time.Minute)
	rs := e.releases(proj)
	if len(rs) != 1 || len(e.spec(rs[0]).Train.Members) != 2 {
		t.Fatalf("one release with both members, got %v", rs)
	}
	r := rs[0]
	e.must(ownerID, "decision.answer", map[string]any{"id": r, "choice": "yes"})
	e.sync()
	e.play(r, "deploy", Result{Conclusion: ResAdvance})
	asked := e.questions(r)
	e.play(r, "verify", Result{Conclusion: ResFail, Summary: "smoke failed"})
	if rb := e.current(r); rb.Step != "rollback" || e.questions(r) != asked {
		t.Fatalf("rollback must start with the deploy permit of the generation: %+v, questions %d", e.spec(r).State.Turn, e.questions(r))
	}
	e.play(r, "rollback", Result{Conclusion: ResFail, Summary: "rolled back to v1"})
	if it := e.item(r); it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed {
		t.Fatalf("release not handed back: %s %+v", it.Phase, it.Ask)
	}
	for _, m := range []string{x, x2} {
		if w := e.spec(m).State.Wait; w == nil || w.Kind != WaitTrain || w.Ref != r {
			t.Fatalf("member %s left the train: %+v", m, w)
		}
		e.guaranteed(m)
	}
	// The owner ends the release: the members return to the station and wait for the next train.
	e.must(ownerID, "decision.answer", map[string]any{"id": r, "choice": "end"})
	e.sync()
	for _, m := range []string{x, x2} {
		if w := e.spec(m).State.Wait; w == nil || w.Ref != "" {
			t.Fatalf("member %s not back at the station: %+v", m, w)
		}
	}
	if _, ok := e.timerAt(TrainTimerID(proj)); !ok {
		t.Fatal("no next train")
	}
	e.verify()
}

// Case 2B (W29 design §10.5): plan-units expands three units by dependency, at most three in parallel; a unit that does
// not converge is handed back on itself, not on the parent; ending it joins the units and the acceptance brief
// summarizes them.
func TestCase2BPlanUnits(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Units: []Unit{{ID: "u1", Title: "schema"}, {ID: "u2", Title: "api", Deps: []string{"u1"}}, {ID: "u3", Title: "ui"}}})
	st := e.spec(y).State
	if e.item(y).Phase != domain.PhaseWaiting || st.Wait == nil || st.Wait.Kind != WaitUnits {
		t.Fatalf("not waiting on units: %s %+v", e.item(y).Phase, st.Wait)
	}
	unit := func(id string) UnitState {
		for _, u := range e.spec(y).State.Units {
			if u.ID == id {
				return u
			}
		}
		t.Fatalf("no unit %s", id)
		return UnitState{}
	}
	u1, u3 := unit("u1"), unit("u3")
	if u1.Item == "" || u3.Item == "" || unit("u2").State != UnitPending {
		t.Fatalf("units: %+v", e.spec(y).State.Units)
	}
	if usp := e.spec(u1.Item); usp.ParentFlow != y || usp.Unit != "u1" || usp.Playbook != "unit-delivery" {
		t.Fatalf("unit subflow: %+v", usp)
	}
	e.guaranteed(y)
	// u1 is delivered; u2 starts only now.
	e.play(u1.Item, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u1.Item, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1.Item, "review", Result{Conclusion: ResAdvance})
	if p := e.item(u1.Item).Phase; p != domain.PhaseDone {
		t.Fatalf("u1 phase %s", p)
	}
	u2 := unit("u2")
	if u2.State != UnitRunning || u2.Item == "" {
		t.Fatalf("u2 did not start after u1: %+v", u2)
	}
	// u3 does not converge: its own question, none on the parent.
	e.play(u3.Item, "implement", Result{Conclusion: ResAdvance})
	e.play(u3.Item, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u3.Item, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	e.play(u3.Item, "fix", Result{Conclusion: ResAdvance})
	e.play(u3.Item, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u3.Item, "review", Result{Conclusion: ResAgain, Findings: []Finding{blocker("F1")}})
	if it := e.item(u3.Item); it.Ask == nil || it.Ask.Code != domain.AskFlowNotConverging {
		t.Fatalf("u3 not handed back: %s %+v", it.Phase, it.Ask)
	}
	if e.questions(y) != 0 || e.item(y).Phase != domain.PhaseWaiting {
		t.Fatal("the parent got a question or left its wait")
	}
	e.play(u2.Item, "implement", Result{Conclusion: ResAdvance})
	e.play(u2.Item, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u2.Item, "review", Result{Conclusion: ResAdvance})
	// The owner ends u3: every unit has an outcome; the acceptance turn summarizes them.
	e.must(ownerID, "decision.answer", map[string]any{"id": u3.Item, "choice": "end"})
	e.sync()
	acc := e.current(y)
	brief := e.item(acc.ID).Body
	if acc.Step != "accept" || !strings.Contains(brief, "u3") || !strings.Contains(brief, UnitDropped) || !strings.Contains(brief, u2.Item) {
		t.Fatalf("acceptance turn %+v brief:\n%s", acc, brief)
	}
	if n := e.questions(y, u1.Item, u2.Item, u3.Item); n != 1 {
		t.Fatalf("questions in the whole flow = %d, want only u3's", n)
	}
	e.play(y, "accept", Result{Conclusion: ResAdvance, Verification: "integration ok"})
	if it := e.item(y); it.Ask == nil || it.Ask.Code != domain.AskFlowDecision {
		t.Fatalf("merge question: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": "yes"})
	e.sync()
	e.play(y, "merge", Result{Conclusion: ResAdvance})
	if w := e.spec(y).State.Wait; w == nil || w.Kind != WaitTrain {
		t.Fatalf("not on the train: %+v", w)
	}
	for _, id := range []string{y, u1.Item, u2.Item, u3.Item} {
		e.guaranteed(id)
	}
	e.verify()
}

// Case 2B row 2: planned units that form a cycle send the plan back (rework, kernel finding units_invalid).
func TestCase2BCyclicUnitsAreReplanned(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "y")
	e.startPlaybook(y, "plan-units")
	t1 := e.play(y, "plan", Result{Conclusion: ResAdvance, Units: []Unit{{ID: "a", Title: "a", Deps: []string{"b"}}, {ID: "b", Title: "b", Deps: []string{"a"}}}})
	t2 := e.current(y)
	if t2.Step != "plan" || t2.ID == t1.ID || e.spec(y).State.Again["plan"] != 1 || len(e.spec(y).State.Units) != 0 {
		t.Fatalf("not replanned: %+v %+v", t2, e.spec(y).State)
	}
	if !strings.Contains(e.item(t2.ID).Body, FindingUnitsInvalid) {
		t.Fatalf("the replanning brief lacks units_invalid:\n%s", e.item(t2.ID).Body)
	}
}

// A role executor not allowed in the project: the turn is not started and the flow is handed back (executor_not_allowed).
func TestPlaybookRoleExecutorNotAllowed(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.allowed_executors.set", map[string]any{"id": proj, "executors": []string{"rev"}})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	it := e.item(x)
	if it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed || it.Ask.Params["reason"] != "executor_not_allowed" {
		t.Fatalf("not handed back: %s %+v", it.Phase, it.Ask)
	}
	if _, err := e.do(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{},
		"role_executor": map[string]string{"implementer": "impl"}}); exitOf(err) != domain.ExitExecutorNotAllowed {
		t.Fatalf("mapping a role to an executor the project does not allow: %v", err)
	}
}

// The train's read of a project's active flows goes through the partial index (no scan of the items table).
func TestTrainQueryPlan(t *testing.T) {
	e, proj := deliveryEnv(t)
	for i := 0; i < 50; i++ {
		e.projectItem(proj, "filler")
	}
	var plan []string
	e.update(func(tx *store.Tx) error {
		r, err := tx.Query(`EXPLAIN QUERY PLAN SELECT data FROM items INDEXED BY items_flow_active WHERE `+
			`json_extract(data, '$.spec.flow.driver') IS NOT NULL AND phase NOT IN ('done', 'dropped') AND project = ? ORDER BY id`, proj)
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
	got := strings.Join(plan, "\n")
	if !strings.Contains(got, "items_flow_active") || strings.Contains(got, "SCAN items\n") || strings.HasSuffix(got, "SCAN items") {
		t.Fatalf("train query plan:\n%s", got)
	}
	// The same read is what readTrain runs: the station and the release come from it.
	e.update(func(tx *store.Tx) error {
		_, err := readTrain(tx, proj)
		return err
	})
	_ = eventlog.Head
}
