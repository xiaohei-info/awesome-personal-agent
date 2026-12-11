package flow

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// setupPRPlaybook is the code-hosting source of Case 1B with the Case 2A project, the roles of pr-review mapped.
func setupPRPlaybook(t *testing.T) (*prEnv, string) {
	p := setupPR(t)
	proj := p.deliveryProject()
	p.mapPRReview(proj)
	return p, proj
}

// pr is a code-hosting source event on key; metrics are the PR's size as the source measured it (none: the detail
// call failed).
func pr(id, typ, key, version, sender string, metrics map[string]float64) domain.SourceEvent {
	return domain.SourceEvent{ID: id, Type: typ, Subject: "PR " + key, CorrelationKeys: []string{key}, Version: version,
		Sender: sender, SenderVerified: sender != "", Metrics: metrics}
}

// openReview records a pr.opened event, runs the source rule start_flow {playbook: pr-review} on it in the project, then
// the event attaches to the flow it started.
func (p *prEnv) openReview(in domain.SourceEvent, proj string) string {
	p.t.Helper()
	ev := p.arriveWith(in)
	f, err := p.f.StartForEvent(bg, ev, proj, Pack+"/pr-review", packs.FlowParams{Playbook: "pr-review", UntilTemplate: "coordinator-turn"})
	if err != nil {
		p.t.Fatal(err)
	}
	if !p.attach(ev) {
		p.t.Fatalf("the opening event did not attach to flow %s", f)
	}
	p.sync()
	return f
}

func size(files, additions, deletions float64) map[string]float64 {
	return map[string]float64{"changed_files": files, "additions": additions, "deletions": deletions}
}

// The executor's report of a one-line documentation change: small by its own account.
var reportedSmall = &Change{Files: 1, Additions: 3, Deletions: 1, Paths: []string{"docs/a.md"}}

// Case 1B (W29 design §10.3, rows 1–6) on the built-in playbook pr-review with source facts: a PR opened by someone
// else starts one flow with no question (E1); the gate small_change takes the larger of the executor's report and the
// source's PR metrics, so a PR the executor calls small but the source measures large gets the full review; review
// findings are replied to and the flow waits for the author; a new head commit advances the same flow's generation and
// creates no item (E2), and its metrics (now small) send it to the light review; merging someone else's PR is exactly
// one person-only question (E3); the owner's yes leads to the merge turn, and the merge by the owner's account uses the
// permit (no violation).
func TestCase1BPlaybookSourceFacts(t *testing.T) {
	p, proj := setupPRPlaybook(t)

	// Row 1: pr.opened by alice (sha1; 12 files, 420 lines) → one pr-review flow, its ack turn; notify_external automatic.
	f := p.openReview(pr("pr-262-opened", "pr.opened", "o/r#262", "sha1", "alice", size(12, 400, 20)), proj)
	if sp := p.spec(f); sp.Playbook != "pr-review" || sp.State.Subject != "sha1" || sp.State.Source == nil || sp.State.Source.Files != 12 {
		t.Fatalf("row 1 flow: %+v", sp.State)
	}
	if p.current(f).Step != "ack" || p.questions(f) != 0 {
		t.Fatalf("row 1: turn %+v, %d questions", p.spec(f).State.Turn, p.questions(f))
	}

	// Row 2: ack reports the change as small; the source measures 12 files and 420 lines: the full review.
	p.play(f, "ack", Result{Conclusion: ResAdvance, Change: reportedSmall})
	if tn := p.current(f); tn.Step != "review" || tn.Role != "reviewer" {
		t.Fatalf("row 2: a PR the source measures large went to %s (%s)", tn.Step, tn.Role)
	}

	// Row 3: the review finds a blocker → reply (automatic) → findings_clear fails → wait for the author's update.
	p.play(f, "review", Result{Conclusion: ResAgain, Findings: []Finding{{ID: "F1", Severity: "blocker", Evidence: "a.go:1 nil map", Status: "open"}}})
	p.play(f, "reply", Result{Conclusion: ResAdvance})
	if w := p.spec(f).State.Wait; p.item(f).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitFact || w.Fact.Type != "pr.updated" || p.questions(f) != 0 {
		t.Fatalf("row 3: %s wait %+v, %d questions", p.item(f).Phase, w, p.questions(f))
	}

	// Row 4: the author pushes sha2 (1 file, 6 lines) → the same flow, a new generation, no new item but the turn;
	// small by both the report and the source: the light review.
	before := p.countItems()
	if !p.attach(p.arriveWith(pr("pr-262-updated", "pr.updated", "o/r#262", "sha2", "", size(1, 5, 1)))) {
		t.Fatal("row 4: pr.updated did not attach to the flow")
	}
	p.sync()
	sp := p.spec(f)
	if sp.State.Gen != 2 || sp.State.Subject != "sha2" || sp.State.Source == nil || sp.State.Source.Files != 1 {
		t.Fatalf("row 4 flow: %+v", sp.State)
	}
	if tn := p.current(f); tn.Step != "review_light" || tn.Role != "reviewer_light" {
		t.Fatalf("row 4: the update went to %s (%s)", tn.Step, tn.Role)
	}
	if after := p.countItems(); after != before+1 || len(p.activeFlows()) != 1 {
		t.Fatalf("row 4: %d new items, %d active flows", after-before, len(p.activeFlows()))
	}

	// Row 5: no blocker left → reply → route passes → merge_ask: merging alice's PR is the owner's, one question.
	p.play(f, "review_light", Result{Conclusion: ResAdvance, Findings: []Finding{{ID: "F1", Severity: "blocker", Status: "fixed"}}})
	p.play(f, "reply", Result{Conclusion: ResAdvance})
	it := p.item(f)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowDecision || it.Ask.Params["class"] != string(domain.ClassMergeExternal) ||
		it.Ask.Params["subject"] != "o/r#262" || it.Ask.Params["version"] != "sha2" || p.spec(f).State.Step != "merge_ask" {
		t.Fatalf("row 5 question: %s %+v", it.Phase, it.Ask)
	}
	if n := p.questions(f); n != 1 {
		t.Fatalf("row 5: %d questions, want 1", n)
	}
	if _, err := p.do(command.Trusted{Actor: mainAgent.Actor, Level: mainAgent.Level}, "decision.answer", map[string]any{"id": f, "choice": "yes"}); exitOf(err) != domain.ExitWebOnly {
		t.Fatalf("row 5: an Agent answered the merge question: %v", err)
	}

	// Row 6: the owner's yes → the merge turn; the merge by the owner's account uses the permit; the turn ends the flow.
	p.must(ownerID, "decision.answer", map[string]any{"id": f, "choice": "yes"})
	p.sync()
	p.current(f)
	p.attach(p.arriveWith(pr("pr-262-merged", "pr.merged", "o/r#262", "sha2", "me", nil)))
	p.sync()
	p.play(f, "merge_ask", Result{Conclusion: ResAdvance, Evidence: []string{"pr:o/r#262 merged"}})
	if n, used := p.count(domain.EvFlowViolation, f), p.count(domain.EvPermitUsed, f); n != 0 || used != 1 {
		t.Fatalf("row 6: violations %d, permits used %d", n, used)
	}
	if ph := p.item(f).Phase; ph != domain.PhaseReview && ph != domain.PhaseDone {
		t.Fatalf("row 6: flow %s", ph)
	}
	if n := p.questions(f); n != 1 {
		t.Fatalf("questions in the whole flow = %d, want only the merge", n)
	}
	p.verify()
}

// Case 1B rows 7 and 8 on pr-review. Without the source's metrics (the detail call failed) the executor's report
// decides the gate small_change. A merge by the owner's account without a permit is a violation: the flow is handed
// back, the health view lists it, it is pushed once (E4). The owner's no to a merge question takes the declined way.
func TestCase1BPlaybookFallbackViolationAndDecline(t *testing.T) {
	p, proj := setupPRPlaybook(t)

	// No metrics: the report alone counts, small → the light review.
	g := p.openReview(pr("pr-263-opened", "pr.opened", "o/r#263", "sha9", "alice", nil), proj)
	if sp := p.spec(g); sp.State.Source != nil {
		t.Fatalf("a source measure without metrics: %+v", sp.State.Source)
	}
	p.play(g, "ack", Result{Conclusion: ResAdvance, Change: reportedSmall})
	if tn := p.current(g); tn.Step != "review_light" {
		t.Fatalf("without metrics the report decides: %s", tn.Step)
	}

	// Row 7: waiting for the author, the owner's account merges without a permit.
	p.play(g, "review_light", Result{Conclusion: ResAgain, Findings: []Finding{{ID: "F1", Severity: "blocker", Evidence: "b.go:2", Status: "open"}}})
	p.play(g, "reply", Result{Conclusion: ResAdvance})
	if w := p.spec(g).State.Wait; w == nil || w.Kind != WaitFact {
		t.Fatalf("row 7: not waiting for the author: %+v", w)
	}
	p.attach(p.arriveWith(pr("pr-263-merged", "pr.merged", "o/r#263", "sha9", "me", nil)))
	p.sync()
	p.checkViolation(g, "o/r#263")
	p.sync() // replaying changes nothing
	p.checkViolation(g, "o/r#263")
	p.guaranteed(g)

	// Row 8: another PR reaches the merge question; the owner declines: the declined way ends the flow, no merge turn.
	h := p.openReview(pr("pr-264-opened", "pr.opened", "o/r#264", "shaA", "alice", size(1, 2, 0)), proj)
	p.play(h, "ack", Result{Conclusion: ResAdvance, Change: reportedSmall})
	p.play(h, "review_light", Result{Conclusion: ResAdvance})
	p.play(h, "reply", Result{Conclusion: ResAdvance})
	if it := p.item(h); it.Ask == nil || it.Ask.Params["class"] != string(domain.ClassMergeExternal) {
		t.Fatalf("row 8 question: %s %+v", it.Phase, it.Ask)
	}
	turns := p.spec(h).State.Turns
	p.must(ownerID, "decision.answer", map[string]any{"id": h, "choice": "no"})
	p.sync()
	st := p.spec(h).State
	if ph := p.item(h).Phase; (ph != domain.PhaseReview && ph != domain.PhaseDone) || st.Turn != nil || st.Turns != turns {
		t.Fatalf("row 8: %s, turns %d→%d, turn %+v", ph, turns, st.Turns, st.Turn)
	}
	p.verify()
}
