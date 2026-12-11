package decisions

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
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

	// The worker's card no longer opens "Decide for me": the same close asks the owner, person-only.
	e.setTier(t, "agent_wrk", policy.DefaultCard())
	asked := e.item(t, map[string]any{"assignee": "wrk"})
	in["id"] = asked
	e.must(t, worker, CmdClose, "", in)
	q := e.get(t, asked)
	if q.Phase != domain.PhaseNeedsInput || q.Ask == nil || q.Ask.Code != domain.AskCloseEvidence || !q.Ask.PersonOnly() ||
		q.Ask.Params["reason"] != "already_done" || q.Ask.Params["evidence"] != "pr:o/r#7 commit:abc123" {
		t.Fatalf("close asked: %s %+v", q.Phase, q.Ask)
	}
	if _, err := e.do(delegate, "decision.answer", "", map[string]any{"id": asked, "choice": "close"}); exit(err) != domain.ExitWebOnly {
		t.Fatalf("an Agent answered a close question: %v", err)
	}
	e.must(t, owner, "decision.answer", "", map[string]any{"id": asked, "choice": "close"})
	if got := e.get(t, asked).Phase; got != domain.PhaseDone {
		t.Fatalf("the owner's close: %s", got)
	}
	e.verify(t)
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
