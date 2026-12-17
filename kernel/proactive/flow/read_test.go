package flow

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func TestListSummaryAndUnitInlineProgress(t *testing.T) {
	e := setup(t)
	proj := e.poolProject()

	// 1. A normal playbook flow in flight with a subject and a live run.
	normal := e.projectItem(proj, "Normal change")
	e.must(ownerID, "flow.start", map[string]any{
		"item":     normal,
		"playbook": "change-delivery",
		"subjects": []string{"pr:699"},
	})
	e.sync()

	// 2. A multi-unit plan-units flow: plan splits into 3 units (u1 done, u2 running with open blocker, u3 pending).
	multi := e.projectItem(proj, "Multi-unit delivery")
	e.startPlaybook(multi, "plan-units")
	e.play(multi, "plan", Result{
		Conclusion: ResAdvance,
		Summary:    "split into three units",
		Units: []Unit{
			{ID: "u1", Title: "Schema"},
			{ID: "u2", Title: "API", Deps: []string{"u1"}},
			{ID: "u3", Title: "UI", Deps: []string{"u2"}},
		},
	})

	// Finish u1 so u2 starts; u3 stays pending.
	u1Item := e.spec(multi).State.Units[0].Item
	if u1Item == "" {
		t.Fatal("u1 subflow did not start")
	}
	e.play(u1Item, "implement", Result{
		Conclusion: ResAdvance,
		Evidence:   []string{"commit:4f56d262"},
	})
	e.play(u1Item, "verify", Result{
		Conclusion:   ResAdvance,
		Verification: "go test ./kernel/proactive/flow/...",
	})
	e.play(u1Item, "review", Result{Conclusion: ResAdvance})
	e.play(u1Item, "integrate", Result{Conclusion: ResAdvance})

	u2Item := e.spec(multi).State.Units[1].Item
	if u2Item == "" {
		t.Fatal("u2 subflow did not start after u1 completed")
	}
	e.play(u2Item, "implement", Result{Conclusion: ResAdvance})
	e.play(u2Item, "verify", Result{Conclusion: ResAdvance, Verification: "go test ./..."})
	e.play(u2Item, "review", Result{
		Conclusion: ResAgain,
		Summary:    "found 1 blocker",
		Findings: []Finding{
			{ID: "B1", Severity: "blocker", Status: "open", Evidence: "missing concurrency cap"},
		},
	})

	// Verify List summaries.
	var list []Summary
	e.update(func(tx *store.Tx) (err error) {
		list, err = List(tx, "", "")
		return err
	})
	byID := map[string]Summary{}
	for _, s := range list {
		byID[s.ID] = s
	}

	ns := byID[normal]
	if ns.ParentFlow != "" || ns.Step != "implement" || ns.StepIndex != 1 || ns.StepTotal != 6 || ns.MaxTurns != 20 {
		t.Fatalf("normal summary mismatch: %+v", ns)
	}
	if len(ns.Subjects) != 1 || ns.Subjects[0] != "pr:699" {
		t.Fatalf("normal subjects = %v, want [pr:699]", ns.Subjects)
	}
	if len(ns.ActiveRuns) != 1 || ns.ActiveRuns[0].Run != e.spec(normal).State.Turn.Run {
		t.Fatalf("normal active_runs = %+v", ns.ActiveRuns)
	}
	if ns.Risk != RiskNormal || !ns.Guaranteed {
		t.Fatalf("normal risk=%q guaranteed=%v, want normal/true", ns.Risk, ns.Guaranteed)
	}

	ms := byID[multi]
	if ms.ParentFlow != "" || ms.Units == nil || ms.Units.Total != 3 || ms.Units.Done != 1 || ms.Units.Running != 1 || ms.Units.Pending != 1 {
		t.Fatalf("multi units summary = %+v", ms.Units)
	}
	if len(ms.ActiveRuns) != 1 || ms.ActiveRuns[0].Unit != "u2" || ms.ActiveRuns[0].Step != "fix" {
		t.Fatalf("multi active_runs = %+v, want u2 at fix", ms.ActiveRuns)
	}
	us := byID[u2Item]
	if us.ParentFlow != multi || us.Origin != OriginUnit {
		t.Fatalf("u2 summary should carry parent_flow=%s origin=unit, got %+v", multi, us)
	}

	// Verify Show inline unit progress and CurrentRun.
	v := e.show(multi)
	if len(v.Units) != 3 {
		t.Fatalf("view units len = %d, want 3", len(v.Units))
	}
	if v.Units[0].State != UnitDone || v.Units[0].Commit != "4f56d262" {
		t.Fatalf("u1 view = %+v, want done with commit 4f56d262", v.Units[0])
	}
	u2v := v.Units[1]
	if u2v.Step != "fix" || len(u2v.Steps) != 5 || u2v.Rework != 1 || u2v.OpenBlockers != 1 || len(u2v.Blockers) != 1 || u2v.Blockers[0].ID != "B1" {
		t.Fatalf("u2 inline progress mismatch: %+v", u2v)
	}
	if u2v.Run == nil || u2v.Run.ID != e.spec(u2Item).State.Turn.Run {
		t.Fatalf("u2 run brief mismatch: %+v", u2v.Run)
	}
	if u2v.Failover == nil || u2v.Failover.To != "impl2" {
		t.Fatalf("u2 failover mismatch: %+v, want impl2", u2v.Failover)
	}
	if nv := e.show(normal); nv.CurrentRun == nil || nv.CurrentRun.ID != e.spec(normal).State.Turn.Run {
		t.Fatalf("normal current_run mismatch: %+v", nv.CurrentRun)
	}

	// Queued runs must be excluded from active_runs so liveness probing never blacklists them as unsupported (B1).
	queuedRunID := e.spec(normal).State.Turn.Run
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE outcall_run SET state = 'queued', started_at = 0 WHERE id = ?`, queuedRunID)
		return err
	})
	e.update(func(tx *store.Tx) (err error) {
		list, err = List(tx, "", "")
		return err
	})
	for _, s := range list {
		if s.ID == normal && len(s.ActiveRuns) != 0 {
			t.Fatalf("queued run should not appear in active_runs: %+v", s.ActiveRuns)
		}
	}
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE outcall_run SET state = 'running', started_at = ? WHERE id = ?`, e.now.UnixNano(), queuedRunID)
		return err
	})

	// maxAgain returns the max rework across steps, not the sum across steps (N2).
	if got := maxAgain(map[string]int{"review": 2, "verify": 1}, "fix"); got != 2 {
		t.Fatalf("maxAgain(multi-step) = %d, want 2", got)
	}
	if got := maxAgain(map[string]int{"review": 2, "fix": 1}, "fix"); got != 1 {
		t.Fatalf("maxAgain(current step) = %d, want 1", got)
	}

	// Show top-level Blockers must ignore stale Review from an earlier generation (N3).
	reviewFlow := e.projectItem(proj, "Top-level review flow")
	e.startPlaybook(reviewFlow, "unit-delivery")
	e.play(reviewFlow, "implement", Result{Conclusion: ResAdvance})
	e.play(reviewFlow, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(reviewFlow, "review", Result{
		Conclusion: ResAgain,
		Summary:    "needs fix",
		Findings:   []Finding{{ID: "R1", Severity: "blocker", Status: "open", Evidence: "nil deref"}},
	})
	if rv := e.show(reviewFlow); len(rv.Blockers) != 1 || rv.Blockers[0].ID != "R1" {
		t.Fatalf("current-gen top-level blockers = %+v, want [R1]", rv.Blockers)
	}
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, reviewFlow, "test.bump_gen", e.now, func(it *domain.Item) error {
			sp, _ := specOf(*it)
			sp.State.Gen++
			var err error
			it.Spec, err = withSpec(it.Spec, "flow", sp)
			return err
		})
		return err
	})
	if rv := e.show(reviewFlow); len(rv.Blockers) != 0 {
		t.Fatalf("older-gen top-level blockers should be empty, got %+v", rv.Blockers)
	}

	// End-to-end List risk bucketing: decision ask -> needs_you, fault ask -> stuck, review -> needs_you,
	// unit needs_owner -> parent needs_you, unguaranteed -> stuck (N10).
	needAsk := e.projectItem(proj, "Decision ask flow")
	e.startPlaybook(needAsk, "change-delivery")
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, needAsk, "test.ask", e.now, func(it *domain.Item) error {
			it.Phase = domain.PhaseNeedsInput
			it.Ask = &domain.Ask{AskInput: domain.AskInput{Code: domain.AskFlowDecision, Question: "Proceed?", FreeText: true}}
			return nil
		})
		return err
	})

	faultFlow := e.projectItem(proj, "Fault ask flow")
	e.startPlaybook(faultFlow, "change-delivery")
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, faultFlow, "test.fault", e.now, func(it *domain.Item) error {
			it.Phase = domain.PhaseNeedsInput
			it.Ask = &domain.Ask{AskInput: domain.AskInput{Code: domain.AskFlowRunFailed, Question: "Run crashed", FreeText: true}}
			return nil
		})
		return err
	})

	reviewPhaseFlow := e.projectItem(proj, "Owner review flow")
	e.startPlaybook(reviewPhaseFlow, "change-delivery")
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, reviewPhaseFlow, "test.review", e.now, func(it *domain.Item) error {
			it.Phase = domain.PhaseReview
			return nil
		})
		return err
	})

	// Put u2 in PhaseReview -> parent multi-unit flow should classify as needs_you with units.needs_owner == 1.
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, u2Item, "test.unit_review", e.now, func(it *domain.Item) error {
			it.Phase = domain.PhaseReview
			return nil
		})
		return err
	})

	e.update(func(tx *store.Tx) (err error) {
		list, err = List(tx, proj, "")
		return err
	})
	byID = map[string]Summary{}
	for _, s := range list {
		byID[s.ID] = s
	}
	if byID[normal].Risk != RiskNormal {
		t.Fatalf("normal risk = %q, want %q", byID[normal].Risk, RiskNormal)
	}
	if byID[needAsk].Risk != RiskNeedsYou || byID[needAsk].AskCode != domain.AskFlowDecision {
		t.Fatalf("needAsk summary = %+v, want risk=needs_you ask_code=flow_decision", byID[needAsk])
	}
	if byID[faultFlow].Risk != RiskStuck || byID[faultFlow].AskCode != domain.AskFlowRunFailed {
		t.Fatalf("faultFlow summary = %+v, want risk=stuck ask_code=flow_run_failed", byID[faultFlow])
	}
	if byID[reviewPhaseFlow].Risk != RiskNeedsYou {
		t.Fatalf("reviewPhaseFlow risk = %q, want %q", byID[reviewPhaseFlow].Risk, RiskNeedsYou)
	}
	if byID[multi].Risk != RiskNeedsYou || byID[multi].Units == nil || byID[multi].Units.NeedsOwner != 1 {
		t.Fatalf("multi risk with unit in review = %+v, want needs_you with needs_owner=1", byID[multi])
	}
	if got := classifyRisk(domain.Item{Phase: domain.PhaseOpen}, false, false, nil); got != RiskStuck {
		t.Fatalf("unguaranteed risk = %q, want %q", got, RiskStuck)
	}
}
