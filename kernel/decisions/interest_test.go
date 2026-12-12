package decisions

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) interest(t *testing.T) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"kind": "interest", "title": "Kids football club"})
	r, err := e.x.Do(bg, command.Request{Identity: delegate, Command: "item.create", Input: b})
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ ID string }
	_ = json.Unmarshal(r.Value, &out)
	return out.ID
}

func (e *env) preset(t *testing.T, preset string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error { p.Autonomy.Preset = preset; return nil })
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// §7.2, §14.3 (W30, Decision 140): an Agent accepting an interest proposal gets 23 on the default card; with
// "Decide for me" open, Ask me first and Routine auto leave it to the owner in person (20); Full auto accepts it as
// decided by the autonomy policy, listed in Decided for you, with the 14-day expiry; reverting puts the proposal back.
func TestInterestProposalConsentGate(t *testing.T) {
	e := setup(t)
	e.setTier(t, "agent_dlg", policy.DefaultCard())
	p := e.interest(t)
	if _, err := e.do(delegate, "proposal.accept", "", map[string]any{"id": p}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("default card: want 23, got %v", err)
	}
	e.setTier(t, "agent_dlg", policy.DefaultCard().With(policy.GroupDecide))
	for _, preset := range []string{policy.PresetAskMe, policy.PresetRoutine} {
		e.preset(t, preset)
		if _, err := e.do(delegate, "proposal.accept", "", map[string]any{"id": p}); exit(err) != domain.ExitWebOnly {
			t.Fatalf("%s: want 20 (person only), got %v", preset, err)
		}
		if e.get(t, p).Phase != domain.PhaseProposed {
			t.Fatalf("%s: the proposal stays with the owner", preset)
		}
	}
	e.preset(t, policy.PresetFull)
	e.must(t, delegate, "proposal.accept", "", map[string]any{"id": p})
	it := e.get(t, p)
	if at, ok := items.InterestExpiry(it); it.Phase != domain.PhaseOpen || !ok || !at.Equal(t0.Add(items.InterestLife)) {
		t.Fatalf("auto-accepted interest: %s %v %v", it.Phase, at, ok)
	}
	ev := e.last(t, p, domain.EvDecisionRouted)
	if ev.ResolvedVia != ViaAutonomy {
		t.Fatalf("routed event: %+v", ev)
	}
	var rows []Autonomous
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rows, _, err = ListAutonomous(tx, AutonomousFilter{Now: t0}); return }); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Item != p || rows[0].Class != domain.ClassAcceptProposal {
		t.Fatalf("Decided for you: %+v", rows)
	}
	e.now = t0.Add(time.Minute)
	e.must(t, owner, "item.revert", "", map[string]any{"id": p, "event": ev.Seq, "reason": "not this one"})
	if e.get(t, p).Phase != domain.PhaseProposed {
		t.Fatal("reverting the automatic acceptance puts the proposal back")
	}
	// The owner on the Web accepts directly, whatever the preset.
	e.preset(t, policy.PresetAskMe)
	e.must(t, owner, "proposal.accept", "", map[string]any{"id": p})
	if e.get(t, p).Phase != domain.PhaseOpen {
		t.Fatal("owner accepts")
	}
	e.verify(t)
}
