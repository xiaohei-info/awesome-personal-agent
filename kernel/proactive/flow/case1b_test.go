package flow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	khealth "github.com/xiaohei-info/awesome-personal-agent/kernel/health"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// prEnv is the flow environment with a code-hosting source, follow-up message attachment and the owner's account
// ("me", a verified sender) for the source fact check.
type prEnv struct {
	*env
	fm  *followmsg.Service
	src domain.Source
	in  *inbound.Service // the inbound pipeline, wired by setupPRPlaybook
}

func setupPR(t *testing.T) *prEnv {
	t.Helper()
	e := setup(t)
	e.f.o.OwnerOf = func(_ *store.Tx, ev domain.SourceEvent) bool { return ev.SenderVerified && ev.Sender == "me" }
	fm, err := followmsg.New(followmsg.Options{Store: e.st, Exec: e.x, Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fm.Register(e.x); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(e.x, registry.Options{Declared: func(s domain.Source) string { return s.ID }}); err != nil {
		t.Fatal(err)
	}
	e.must(ownerID, registry.CmdRegisterExec, map[string]any{"id": "src_gh", "type": "script", "source_type": "code", "command": "/bin/true",
		"schedule": "1h", "timeout": 30, "dedupe_domain": "gh"})
	p := &prEnv{env: e, fm: fm}
	e.update(func(tx *store.Tx) (err error) { p.src, err = registry.Get(tx, "src_gh"); return })
	return p
}

// arrive records a source event as the source runner does and returns it as stored.
func (p *prEnv) arrive(id, typ, key, version, sender string) domain.SourceEvent {
	p.t.Helper()
	return p.arriveWith(domain.SourceEvent{ID: id, Type: typ, Subject: "PR " + key, CorrelationKeys: []string{key}, Version: version,
		Sender: sender, SenderVerified: sender != ""})
}

// arriveWith records in (a minute later) as the source runner does, with its metrics as a source program reports
// them, and returns it as stored.
func (p *prEnv) arriveWith(in domain.SourceEvent) domain.SourceEvent {
	p.t.Helper()
	p.now = p.now.Add(time.Minute)
	in.OccurredAt = p.now
	var out domain.SourceEvent
	p.update(func(tx *store.Tx) error {
		if err := runner.AppendInternal(tx, p.src, in); err != nil {
			return err
		}
		evs, err := runner.Events(tx, p.src.ID)
		if err != nil {
			return err
		}
		out = evs[len(evs)-1]
		if len(in.Metrics) == 0 {
			return nil
		}
		m, _ := json.Marshal(in.Metrics)
		if _, err := tx.Exec(`UPDATE sources_runner_event SET metrics = ? WHERE id = ?`, string(m), out.ID); err != nil {
			return err
		}
		out.Metrics = in.Metrics
		return nil
	})
	return out
}

// attach runs the follow-up attachment (§9.4) on a stored event; it reports whether the event went to an item.
func (p *prEnv) attach(ev domain.SourceEvent) bool {
	p.t.Helper()
	ok, _, err := p.fm.Intercept(bg, ev, "")
	if err != nil {
		p.t.Fatal(err)
	}
	return ok
}

// open is the source rule start_flow on a pr.opened event (StartForEvent, what then: start_flow calls), then the
// event attaches to the flow it started.
func (p *prEnv) open(ev domain.SourceEvent) string {
	p.t.Helper()
	f, err := p.f.StartForEvent(bg, ev, "", Pack+"/pr-review", packs.FlowParams{Coordinator: "main", UntilTemplate: "coordinator-turn"})
	if err != nil {
		p.t.Fatal(err)
	}
	if !p.attach(ev) {
		p.t.Fatalf("the opening event did not attach to flow %s", f)
	}
	p.sync()
	return f
}

func (p *prEnv) questions(flow string) int { return p.count(domain.EvDecisionRequested, flow) }

// violations are the flow violations the health view lists (§15.2).
func (p *prEnv) violations() []khealth.FlowViolation {
	p.t.Helper()
	var v []khealth.FlowViolation
	p.update(func(tx *store.Tx) (err error) { v, _, _, err = khealth.Flows(tx, p.now); return })
	return v
}

var waitForUpdate = Result{Conclusion: ResWait, Summary: "reviewed; waiting for the author", Progress: Progress{Progressed: true, Actions: []string{"review"}},
	Wait: &ResultWait{Fact: &FactKey{Type: "pr.updated", Key: "o/r#262"}}}

// Case 1B (§10.3 of the W29 design), baseline E1–E4, on a coordinator flow (pr-review: case1b_playbook_test.go): a PR opened by someone
// else starts one flow with no question (E1); a new head commit of the same PR advances the same flow's generation and
// creates no item (E2); merging someone else's PR is a person-only question, exactly one (E3); a merge by the owner's
// account without a permit is a violation: the flow is handed back, the health view lists it and it is pushed once
// (E4). A merge by an unknown merger is only a fact.
func TestCase1BSourceFacts(t *testing.T) {
	p := setupPR(t)
	var f string

	// E1: pr.opened by alice → one flow, its first turn; an automatic reply permit; zero questions.
	f = p.open(p.arrive("pr-262-opened", "pr.opened", "o/r#262", "sha1", "alice"))
	t1 := p.turn(f)
	var g struct{ State, Via string }
	_ = json.Unmarshal(p.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "notify_external", "subject": "o/r#262"}), &g)
	if g.State != "granted" || g.Via != "autonomy" {
		t.Fatalf("E1 reply permit: %+v", g)
	}
	p.report(mainAgent, t1, waitForUpdate)
	p.sync()
	if n := p.questions(f); n != 0 {
		t.Fatalf("E1: %d questions, want 0", n)
	}
	if sp := p.spec(f); sp.State.Subject != "sha1" || sp.State.Gen != 1 || p.item(f).Phase != domain.PhaseWaiting {
		t.Fatalf("E1 flow: %s %+v", p.item(f).Phase, sp.State)
	}

	// E2: the author pushes sha2 → the event attaches to the same flow; a new generation and a new turn; no new item.
	before := p.countItems()
	if !p.attach(p.arrive("pr-262-updated-1", "pr.updated", "o/r#262", "sha2", "")) {
		t.Fatal("E2: pr.updated did not attach to the flow")
	}
	p.sync()
	sp := p.spec(f)
	if sp.State.Gen != 2 || sp.State.Subject != "sha2" || p.item(f).Phase != domain.PhaseOpen || p.count(domain.EvFlowTurnStarted, f) != 2 {
		t.Fatalf("E2 flow: %s %+v turns %d", p.item(f).Phase, sp.State, p.count(domain.EvFlowTurnStarted, f))
	}
	if after := p.countItems(); after != before+1 { // only the new turn
		t.Fatalf("E2: %d new items, want only the turn", after-before)
	}
	if flows := p.activeFlows(); len(flows) != 1 {
		t.Fatalf("E2: %d active flows, want 1", len(flows))
	}

	// E3: merging alice's PR (asked as merge_own, tightened to merge_external) is the owner's: exactly one question,
	// person-only.
	t2 := p.turn(f)
	var a struct {
		State  string
		Effect string
	}
	_ = json.Unmarshal(p.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_own", "subject": "o/r#262", "subject_version": "sha2"}), &a)
	if a.State != "asked" || a.Effect != string(domain.ClassMergeExternal) {
		t.Fatalf("E3 permit: %+v", a)
	}
	p.report(mainAgent, t2, adv)
	p.sync()
	it := p.item(f)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowDecision || it.Ask.Params["class"] != string(domain.ClassMergeExternal) ||
		it.Ask.Params["subject"] != "o/r#262" {
		t.Fatalf("E3 question: %s %+v", it.Phase, it.Ask)
	}
	if n := p.questions(f); n != 1 {
		t.Fatalf("E3: %d questions, want 1", n)
	}
	if _, err := p.do(mainAgent, "decision.answer", map[string]any{"id": f, "choice": "yes"}); exitOf(err) != domain.ExitWebOnly {
		t.Fatalf("E3: an Agent answered the merge question: %v", err)
	}

	// A merge by an unknown merger (the detail call failed) is only a fact: no violation.
	p.attach(p.arrive("pr-262-merged", "pr.merged", "o/r#262", "sha2", ""))
	p.sync()
	if n := p.count(domain.EvFlowViolation, f); n != 0 {
		t.Fatalf("an unknown merger was judged a violation (%d)", n)
	}

	// E4: another PR's flow waits for its merge; the owner's account merges it without a permit.
	g2 := p.open(p.arrive("pr-263-opened", "pr.opened", "o/r#263", "sha9", "alice"))
	p.report(mainAgent, p.turn(g2), Result{Conclusion: ResWait, Summary: "waiting for the merge", Progress: Progress{Progressed: true},
		Wait: &ResultWait{Fact: &FactKey{Type: "pr.merged", Key: "o/r#263"}}})
	p.sync()
	pushesBefore := p.deliveries("decision:" + g2)
	p.attach(p.arrive("pr-263-merged", "pr.merged", "o/r#263", "sha9", "me"))
	p.sync()
	v := p.item(g2)
	if n := p.count(domain.EvFlowViolation, g2); n != 1 || v.Phase != domain.PhaseNeedsInput || v.Ask == nil || v.Ask.Code != domain.AskFlowViolation ||
		v.Ask.Params["subject"] != "o/r#263" {
		t.Fatalf("E4: violations %d, flow %s %+v", n, v.Phase, v.Ask)
	}
	if h := p.violations(); len(h) != 1 || h[0].Flow != g2 || h[0].Subject != "o/r#263" {
		t.Fatalf("E4 health: %+v", h)
	}
	if n := p.deliveries("decision:"+g2) - pushesBefore; n != 1 {
		t.Fatalf("E4: %d pushes of the violation, want 1", n)
	}
	p.sync() // replaying changes nothing
	if n := p.count(domain.EvFlowViolation, g2); n != 1 {
		t.Fatalf("E4 replayed: %d violations", n)
	}
	p.guaranteed(f)
	p.guaranteed(g2)
	p.verify()
}

// A merge by the owner's account with the flow's granted permit uses the permit (no violation).
func TestOwnerMergeWithPermitUsesIt(t *testing.T) {
	p := setupPR(t)
	f := p.open(p.arrive("pr-262-opened", "pr.opened", "o/r#262", "sha1", "alice"))
	var a struct{ State, Permit string }
	_ = json.Unmarshal(p.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_external", "subject": "o/r#262", "subject_version": "sha1"}), &a)
	p.report(mainAgent, p.turn(f), adv)
	p.sync()
	p.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "yes"})
	p.sync()
	p.report(mainAgent, p.turn(f), Result{Conclusion: ResWait, Summary: "merging", Progress: Progress{Progressed: true},
		Wait: &ResultWait{Fact: &FactKey{Type: "pr.merged", Key: "o/r#262"}}})
	p.sync()
	p.attach(p.arrive("pr-262-merged", "pr.merged", "o/r#262", "sha1", "me"))
	p.sync()
	if n := p.count(domain.EvFlowViolation, f); n != 0 || p.count(domain.EvPermitUsed, f) != 1 {
		t.Fatalf("violations %d, permits used %d", n, p.count(domain.EvPermitUsed, f))
	}
	p.verify()
}

// pushed are the questions of the flow's decision pushes still live (queued, sent or held for later; superseded ones
// left out), oldest first.
func (p *prEnv) pushed(flow string) []string {
	p.t.Helper()
	var out []string
	p.update(func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT content FROM delivery_delivery WHERE item = ? AND class = ? AND state <> ? UNION ALL
			SELECT content FROM attention_held WHERE item = ? AND class = ?`, flow, domain.DeliveryDecision, domain.DeliverySuperseded, flow, domain.DeliveryDecision)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var raw string
			if err := r.Scan(&raw); err != nil {
				return err
			}
			var c domain.DeliveryContent
			_ = json.Unmarshal([]byte(raw), &c)
			out = append(out, c.Summary)
		}
		return r.Err()
	})
	return out
}

// checkViolation asserts the flow is handed back with flow_violation on subject, the health view lists it, and the
// one live push of the flow is the violation's question (the question it replaced is not pushed again).
func (p *prEnv) checkViolation(flow, subject string) {
	p.t.Helper()
	it := p.item(flow)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowViolation || it.Ask.Params["subject"] != subject {
		p.t.Fatalf("violation question: %s %+v", it.Phase, it.Ask)
	}
	if n := p.count(domain.EvFlowViolation, flow); n != 1 {
		p.t.Fatalf("%d flow.violation events, want 1", n)
	}
	if h := p.violations(); len(h) != 1 || h[0].Flow != flow || h[0].Subject != subject {
		p.t.Fatalf("health violations: %+v", h)
	}
	if got := p.pushed(flow); len(got) != 1 || got[0] != handBackQuestion(domain.AskFlowViolation, nil) {
		p.t.Fatalf("live pushes: %q", got)
	}
	// flow_violation is a red line (Decision 159): even an Agent with "Decide for me" open gets 20.
	if _, err := p.do(mainAgent, "decision.answer", map[string]any{"id": flow, "choice": "accept"}); exitOf(err) != domain.ExitWebOnly {
		p.t.Fatalf("an Agent with decide answered a violation: %v", err)
	}
}

// Review Blocker #1: a merge by the owner's account without a permit while the flow waits on the owner's merge
// question is a violation that takes the question's place: the health view lists it, the violation is pushed once and
// the old question is not pushed again. Answering it clears the health row.
func TestOwnerMergeWhileAskedPreemptsQuestion(t *testing.T) {
	p := setupPR(t)
	f := p.open(p.arrive("pr-262-opened", "pr.opened", "o/r#262", "sha1", "alice"))
	p.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": "merge_external", "subject": "o/r#262", "subject_version": "sha1"})
	p.report(mainAgent, p.turn(f), adv)
	p.sync()
	if it := p.item(f); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowDecision {
		t.Fatalf("merge question: %s %+v", it.Phase, it.Ask)
	}
	if got := p.pushed(f); len(got) != 1 {
		t.Fatalf("merge question pushes: %q", got)
	}

	p.attach(p.arrive("pr-262-merged", "pr.merged", "o/r#262", "sha1", "me"))
	p.sync()
	p.checkViolation(f, "o/r#262")
	p.sync() // replaying changes nothing
	p.checkViolation(f, "o/r#262")
	p.guaranteed(f)

	p.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "accept"})
	p.sync()
	if h := p.violations(); len(h) != 0 {
		t.Fatalf("health violations after the answer: %+v", h)
	}
	p.guaranteed(f)
	p.verify()
}

// Review Blocker #1: a merge by the owner's account without a permit while the owner holds the flow is still a
// violation (the engine's cursor moves past it, so resuming would never see it again): the flow is handed back, the
// health view lists it and it is pushed once. The owner's answer applies while the flow stays held; resuming goes on.
func TestOwnerMergeWhilePausedIsViolation(t *testing.T) {
	p := setupPR(t)
	f := p.open(p.arrive("pr-263-opened", "pr.opened", "o/r#263", "sha9", "alice"))
	p.report(mainAgent, p.turn(f), Result{Conclusion: ResWait, Summary: "waiting for the merge", Progress: Progress{Progressed: true},
		Wait: &ResultWait{Fact: &FactKey{Type: "pr.merged", Key: "o/r#263"}}})
	p.sync()
	p.must(ownerID, "flow.pause", map[string]any{"id": f})
	p.sync()
	if sp := p.spec(f); sp.State.Wait == nil || sp.State.Wait.Kind != WaitHold {
		t.Fatalf("paused: %+v", sp.State.Wait)
	}

	p.attach(p.arrive("pr-263-merged", "pr.merged", "o/r#263", "sha9", "me"))
	p.sync()
	p.checkViolation(f, "o/r#263")
	p.guaranteed(f)

	p.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "accept"})
	p.sync()
	if h := p.violations(); len(h) != 0 {
		t.Fatalf("health violations after the answer: %+v", h)
	}
	if it, sp := p.item(f), p.spec(f); it.Phase != domain.PhaseWaiting || sp.State.Wait == nil || sp.State.Wait.Kind != WaitHold || sp.State.Asked != nil {
		t.Fatalf("answered while paused: %s %+v", it.Phase, sp.State)
	}
	p.guaranteed(f)
	turns := p.count(domain.EvFlowTurnStarted, f)
	p.must(ownerID, "flow.resume", map[string]any{"id": f})
	p.sync()
	if n := p.count(domain.EvFlowTurnStarted, f); n != turns+1 || p.item(f).Phase != domain.PhaseOpen {
		t.Fatalf("resumed: %s, turns %d -> %d", p.item(f).Phase, turns, n)
	}
	p.guaranteed(f)
	p.verify()
}

func (p *prEnv) countItems() int {
	p.t.Helper()
	n := 0
	p.update(func(tx *store.Tx) error {
		all, err := items.List(tx, items.Filter{})
		n = len(all)
		return err
	})
	return n
}

func (p *prEnv) activeFlows() []domain.Item {
	p.t.Helper()
	var out []domain.Item
	p.update(func(tx *store.Tx) (err error) { out, err = items.ActiveFlows(tx); return })
	return out
}
