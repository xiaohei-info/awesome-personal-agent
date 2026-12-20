package decisions

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Closing by evidence (§7.1, W29) is routed as owner.close: automatic applies it (resolved_via autonomy, listed in
// Decided for you, revertible); otherwise it becomes a person-only question whose "close" option closes the item.
func TestCloseByEvidenceRoutesAsOwnerClose(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	auto := e.item(t, map[string]any{"assignee": "wrk"})
	in := map[string]any{"id": auto, "to": "done", "reason": "already_done", "evidence": []string{"pr:o/r#7", "commit:abc123"}}
	e.must(t, worker, CmdClose, "", in)
	it := e.get(t, auto)
	if it.Phase != domain.PhaseDone || it.Ask == nil || it.Ask.Class != domain.ClassClose || it.Ask.Resolution == nil || it.Ask.Resolution.ResolvedVia != ViaAutonomy {
		t.Fatalf("automatic close: %+v", it)
	}
	if list := e.autonomous(t); len(list) != 1 || list[0].Item != auto || list[0].Class != domain.ClassClose {
		t.Fatalf("decided for you: %+v", list)
	}

	// The worker's card no longer opens "Decide for me": the same close asks the owner. owner.close is not a red line
	// (Decision 159): an Agent answers it only with "Decide for me" open (23 otherwise).
	e.setTier(t, "agent_wrk", policy.DefaultCard())
	asked := e.item(t, map[string]any{"assignee": "wrk"})
	in["id"] = asked
	e.must(t, worker, CmdClose, "", in)
	q := e.get(t, asked)
	if q.Phase != domain.PhaseNeedsInput || q.Ask == nil || q.Ask.Code != domain.AskCloseEvidence || q.Ask.PersonOnly() ||
		q.Ask.Params["reason"] != "already_done" || q.Ask.Params["evidence"] != "pr:o/r#7 commit:abc123" {
		t.Fatalf("close asked: %s %+v", q.Phase, q.Ask)
	}
	if _, err := e.do(worker, "decision.answer", "", map[string]any{"id": asked, "choice": "close"}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("an Agent without decide answered a close question: %v", err)
	}
	e.must(t, owner, "decision.answer", "", map[string]any{"id": asked, "choice": "close"})
	if got := e.get(t, asked).Phase; got != domain.PhaseDone {
		t.Fatalf("the owner's close: %s", got)
	}
	e.verify(t)
}

// Review Major #2: leaving proposed or review is "Decide for me" whatever the command (§14.3), so a tier-one Agent
// cannot close a proposal by evidence; and "keep" on the owner's close question leaves a proposal a proposal and a
// result awaiting acceptance in review, also after item.revert turns an automatic close back into the question.
func TestCloseByEvidenceKeepsProposalAndReview(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard()})
	for _, ph := range []domain.Phase{domain.PhaseProposed, domain.PhaseReview} {
		id := e.item(t, map[string]any{"assignee": "wrk", "phase": ph})
		in := map[string]any{"id": id, "to": "dropped", "reason": "duplicate", "evidence": []string{"pr:o/r#7"}}
		if _, err := e.do(worker, CmdClose, "", in); exit(err) != domain.ExitTierClosed {
			t.Fatalf("a tier-one Agent closed a %s item by evidence: %v", ph, err)
		}
		if it := e.get(t, id); it.Phase != ph || it.Ask != nil {
			t.Fatalf("refused close changed the %s item: %s %+v", ph, it.Phase, it.Ask)
		}
	}

	// "Decide for me" open, owner.close left to the owner: the close is asked; keep leaves the phase as it was.
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetAskMe}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	for _, ph := range []domain.Phase{domain.PhaseProposed, domain.PhaseReview} {
		id := e.item(t, map[string]any{"assignee": "wrk", "phase": ph})
		e.must(t, worker, CmdClose, "", map[string]any{"id": id, "to": "dropped", "reason": "duplicate", "evidence": []string{"pr:o/r#7"}})
		if q := e.get(t, id); q.Phase != domain.PhaseNeedsInput || q.Ask == nil || q.Ask.Code != domain.AskCloseEvidence {
			t.Fatalf("%s close asked: %s %+v", ph, q.Phase, q.Ask)
		}
		e.must(t, owner, "decision.answer", "", map[string]any{"id": id, "choice": "keep"})
		if got := e.get(t, id).Phase; got != ph {
			t.Fatalf("keep moved a %s item to %s", ph, got)
		}
	}

	// An automatic close of a proposal reverted with item.revert becomes the owner's question; keep leaves it proposed.
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, nil)
	id := e.item(t, map[string]any{"assignee": "wrk", "phase": "proposed"})
	e.must(t, worker, CmdClose, "", map[string]any{"id": id, "to": "dropped", "reason": "duplicate", "evidence": []string{"pr:o/r#7"}})
	if got := e.get(t, id).Phase; got != domain.PhaseDropped {
		t.Fatalf("automatic close: %s", got)
	}
	e.must(t, owner, "item.revert", "", map[string]any{"id": id, "event": e.last(t, id, domain.EvDecisionRouted).Seq})
	if q := e.get(t, id); q.Phase != domain.PhaseNeedsInput || q.Ask == nil || q.Ask.Code != domain.AskCloseEvidence || q.Ask.Resolution != nil {
		t.Fatalf("reverted close: %s %+v", q.Phase, q.Ask)
	}
	e.must(t, owner, "decision.answer", "", map[string]any{"id": id, "choice": "keep"})
	if got := e.get(t, id).Phase; got != domain.PhaseProposed {
		t.Fatalf("keep after revert moved the proposal to %s", got)
	}
	e.verify(t)
}

// Review Nit #1: when the owner answers "close" on the close-by-evidence question (decision.answer, default reason
// "decision answered"), the closure fingerprint keeps the question's close reason code.
func TestCloseByEvidenceAnsweredKeepsReasonOnFingerprint(t *testing.T) {
	e := setup(t)
	items.RegisterClosures(e.x, func(*store.Tx, string) ([]items.SubjectKey, error) {
		return []items.SubjectKey{{Domain: "gh", Key: "o/r#7", Version: "sha1"}}, nil
	})
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetAskMe}, map[string]policy.Card{"agent_wrk": policy.DefaultCard()})
	id := e.item(t, map[string]any{"assignee": "wrk"})
	e.must(t, worker, CmdClose, "", map[string]any{"id": id, "to": "dropped", "reason": "superseded", "evidence": []string{"pr:o/r#8"}})
	e.must(t, owner, "decision.answer", "", map[string]any{"id": id, "choice": "close"})
	var c items.Closure
	var ok bool
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		c, ok, err = items.RecentClosure(tx, "gh", "o/r#7", "sha1", t0.Add(-time.Hour))
		return
	}); err != nil {
		t.Fatal(err)
	}
	if !ok || c.Item != id || c.Outcome != string(domain.PhaseDropped) || c.Reason != "superseded" {
		t.Fatalf("fingerprint %+v (found %v), want reason superseded", c, ok)
	}
}

func TestCloseByEvidenceValidates(t *testing.T) {
	e := setup(t)
	id := e.item(t, map[string]any{"assignee": "wrk"})
	for _, in := range []map[string]any{
		{"id": id, "to": "done", "reason": "already_done", "evidence": []string{}},
		{"id": id, "to": "done", "reason": "already_done", "evidence": []string{"see the chat"}},
		{"id": id, "to": "done", "reason": "finished", "evidence": []string{"pr:o/r#1"}},
		{"id": id, "to": "open", "reason": "duplicate", "evidence": []string{"pr:o/r#1"}},
	} {
		if _, err := e.do(worker, CmdClose, "", in); exit(err) != domain.ExitUsage {
			t.Errorf("%v: %v", in, err)
		}
	}
	// The owner on the Web closes directly.
	e.must(t, owner, CmdClose, "", map[string]any{"id": id, "to": "dropped", "reason": "superseded", "evidence": []string{"event:42"}})
	if it := e.get(t, id); it.Phase != domain.PhaseDropped || it.Ask != nil {
		t.Fatalf("owner close: %+v", it)
	}
	if ev := e.last(t, id, domain.EvItemPhaseChanged); ev.Reason != "superseded" || ev.Evidence != "event:42" {
		t.Fatalf("phase change: %+v", ev)
	}
}

// The source fact check (§7.2): a merge by the owner's account uses the flow's live merge permit, whose version
// matches when both are known; without one it is a violation; a merge by someone else or by an unknown merger is
// only a fact.
func TestCheckFact(t *testing.T) {
	e := setup(t)
	now := t0.Add(time.Hour)
	exp := now.Add(PermitTTL)
	e.permitRow(t, PermitRow{ID: "pmt_a", Flow: "itm_f", Effect: domain.ClassMergeExternal, Subject: "o/r#1", Version: "sha2", Gen: 1,
		State: PermitGranted, Via: ViaOwner, CreatedAt: now, DecidedAt: &now, ExpiresAt: &exp})
	e.permitRow(t, PermitRow{ID: "pmt_b", Flow: "itm_f", Effect: domain.ClassNotifyExternal, Subject: "o/r#2", Gen: 1,
		State: PermitGranted, Via: ViaAutonomy, CreatedAt: now, DecidedAt: &now, ExpiresAt: &exp})
	cases := []struct {
		f       MergeFact
		at      time.Time
		outcome string
		permit  string
	}{
		{MergeFact{Subject: "o/r#1", Version: "sha2", ByOwner: true}, now, FactUsed, "pmt_a"},
		{MergeFact{Subject: "o/r#1", ByOwner: true}, now, FactUsed, "pmt_a"},                  // unknown merged version
		{MergeFact{Subject: "o/r#1", Version: "sha3", ByOwner: true}, now, FactViolation, ""}, // another version
		{MergeFact{Subject: "o/r#1", Version: "sha2", ByOwner: true}, exp, FactViolation, ""}, // expired
		{MergeFact{Subject: "o/r#2", ByOwner: true}, now, FactViolation, ""},                  // not a merge permit
		{MergeFact{Subject: "o/r#1", Version: "sha3", ByOwner: false}, now, FactRecorded, ""}, // someone else, or unknown merger
	}
	for _, c := range cases {
		var outcome, permit string
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { outcome, permit, err = CheckFact(tx, "itm_f", c.f, c.at); return }); err != nil {
			t.Fatal(err)
		}
		if outcome != c.outcome || permit != c.permit {
			t.Errorf("%+v at %v: %q %q, want %q %q", c.f, c.at, outcome, permit, c.outcome, c.permit)
		}
	}
}
