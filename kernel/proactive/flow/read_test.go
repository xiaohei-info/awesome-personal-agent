package flow

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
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
	if u2v.Step != "fix" || len(u2v.Steps) != 4 || u2v.Rework != 1 || u2v.OpenBlockers != 1 || len(u2v.Blockers) != 1 || u2v.Blockers[0].ID != "B1" {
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

	// Verify risk becomes stuck when a flow has a hand-back failure ask.
	if got := classifyRisk(domain.Item{Phase: domain.PhaseNeedsInput, Ask: &domain.Ask{AskInput: domain.AskInput{Code: domain.AskFlowRunFailed}}}, true, false, nil); got != RiskStuck {
		t.Fatalf("fault ask risk = %q, want %q", got, RiskStuck)
	}
	if got := classifyRisk(domain.Item{Phase: domain.PhaseNeedsInput, Ask: &domain.Ask{AskInput: domain.AskInput{Code: domain.AskFlowDecision}}}, true, false, nil); got != RiskNeedsYou {
		t.Fatalf("decision ask risk = %q, want %q", got, RiskNeedsYou)
	}
	if got := classifyRisk(domain.Item{Phase: domain.PhaseReview}, true, false, nil); got != RiskNeedsYou {
		t.Fatalf("review risk = %q, want %q", got, RiskNeedsYou)
	}
	if got := classifyRisk(domain.Item{Phase: domain.PhaseOpen}, false, false, nil); got != RiskStuck {
		t.Fatalf("unguaranteed risk = %q, want %q", got, RiskStuck)
	}

	// Verify CorrelationsMany hits primary key index without full table scan or temp B-tree.
	e.update(func(tx *store.Tx) error {
		r, err := tx.Query(`EXPLAIN QUERY PLAN SELECT item, key FROM item_correlation WHERE item IN (?, ?) ORDER BY item, domain, key`, normal, multi)
		if err != nil {
			return err
		}
		defer r.Close()
		var plans []string
		for r.Next() {
			var id, parent, notused int64
			var detail string
			if err := r.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			plans = append(plans, detail)
		}
		joined := strings.Join(plans, " | ")
		if strings.Contains(joined, "SCAN") || strings.Contains(joined, "TEMP B-TREE") {
			t.Fatalf("CorrelationsMany query plan should use PK seek without SCAN/TEMP B-TREE: %s", joined)
		}
		return r.Err()
	})
}
