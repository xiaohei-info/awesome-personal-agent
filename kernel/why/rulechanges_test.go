package why

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	_ "modernc.org/sqlite"
)

// 规矩改动清单（§14.3）：3a 的策略段与命令改动带前后值，能撤回的给出逆操作；之后又被改过的标 superseded，拉起运行的标 run_started。
func TestRuleChangesListAndReverse(t *testing.T) {
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, policy.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	agent := domain.Actor{Type: domain.ActorAgent, Principal: "cred_a", Via: domain.ViaCLI}
	rules := &domain.Basis{Tier: "rules", Agent: "ag", Via: domain.BasisAllowance}
	at := time.Unix(1_800_000_000, 0)
	tog := func(on bool) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"id": "ins", "enabled": on})
		return b
	}
	var allowSeq, toggleSeq, runSeq int64
	if err := st.Update(ctx, func(tx *store.Tx) error {
		if _, err := policy.UpdateWith(tx, agent, rules, "t", func(p *policy.Policy) error {
			p.ForwardAllowlist = map[string][]string{"mail": {"a@example.invalid"}}
			return nil
		}); err != nil {
			return err
		}
		es, _ := eventlog.Query(tx, eventlog.Filter{Type: domain.EvPolicyChanged}, 0, 10)
		allowSeq = es[len(es)-1].Event.Seq
		cmd := func(c, typ string, payload json.RawMessage) int64 {
			b := *rules
			b.Command = c
			seq, err := eventlog.Append(tx, domain.Event{Type: typ, Object: "ins", Actor: agent, Basis: &b, Payload: payload, At: at})
			if err != nil {
				t.Fatal(err)
			}
			return seq
		}
		toggleSeq = cmd("instance.toggle", "instance.toggled", tog(true))
		runSeq = cmd("instance.run", "instance.fired", tog(true))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.Update(ctx, func(tx *store.Tx) error {
		list, err := RuleChanges(tx, "ag", 0, 0)
		if err != nil || len(list) != 3 {
			t.Fatalf("want 3 changes by ag, got %d %v", len(list), err)
		}
		if list[0].Seq != runSeq || list[0].Revert.Why != RevertRunStarted {
			t.Fatalf("run now cannot be undone: %+v", list[0])
		}
		_, rv, err := ReverseOf(tx, toggleSeq)
		if err != nil || rv == nil || rv.Command != "instance.toggle" || string(rv.Input) != `{"enabled":false,"id":"ins"}` {
			t.Fatalf("toggle reversal: %+v %v", rv, err)
		}
		rc, rv, err := ReverseOf(tx, allowSeq)
		if err != nil || rv == nil || len(rv.Sections) != 1 || rv.Sections[0] != "forward_allowlist" || string(rc.Before) != `{"forward_allowlist":{}}` {
			t.Fatalf("policy reversal: %+v %+v %v", rc, rv, err)
		}
		from, err := policy.At(tx, rv.From)
		if err != nil {
			return err
		}
		if _, err := policy.Update(tx, agent, "revert", func(p *policy.Policy) error { return policy.Restore(p, from, rv.Sections) }); err != nil {
			return err
		}
		_, p, err := policy.Stored(tx)
		if len(p.ForwardAllowlist) != 0 {
			t.Fatalf("allowlist not restored: %v", p.ForwardAllowlist)
		}
		b := *rules
		b.Command = "project.notify_session.set"
		seq, err := eventlog.Append(tx, domain.Event{Type: domain.EvProjectUpdated, Object: "prj", Actor: agent, Basis: &b, Payload: json.RawMessage(`{"op":"notify_session","previous":"th_0"}`), At: at})
		if err != nil {
			return err
		}
		edit := func(op string) {
			if _, err := eventlog.Append(tx, domain.Event{Type: domain.EvProjectUpdated, Object: "prj", Actor: agent, Payload: json.RawMessage(`{"op":"` + op + `"}`), At: at}); err != nil {
				t.Fatal(err)
			}
		}
		edit("update") // another field of the project: undoing the session does not touch it
		if _, rv, err := ReverseOf(tx, seq); err != nil || rv == nil || rv.Command != b.Command || string(rv.Input) != `{"id":"prj","session":"th_0"}` {
			t.Fatalf("notify session reversal: %+v %v", rv, err)
		}
		edit("notify_session")
		if rc, rv, err := ReverseOf(tx, seq); err != nil || rv != nil || rc.Revert.Why != RevertSuperseded {
			t.Fatalf("notify session changed again: %+v %+v %v", rc, rv, err)
		}
		// 之后又改过：再撤回就会盖掉后来的改动。
		if _, err := eventlog.Append(tx, domain.Event{Type: "instance.toggled", Object: "ins", Actor: agent, Payload: tog(false), At: at}); err != nil {
			return err
		}
		rc, rv, err = ReverseOf(tx, toggleSeq)
		if err != nil || rv != nil || rc.Revert.Why != RevertSuperseded {
			t.Fatalf("superseded toggle: %+v %+v %v", rc, rv, err)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// 自治约定的改动（含升级时的一次迁移）列进规矩改动清单，带前后值，但撤不回：它只有本人在自治约定页改（§7.2、§14.3）。
func TestAutonomyChangeIsListedButNotRevertible(t *testing.T) {
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, policy.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	owner := domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}
	var list []RuleChange
	if err := st.Update(ctx, func(tx *store.Tx) error {
		if _, err := policy.Update(tx, owner, "settings: PUT /settings/autonomy", func(p *policy.Policy) error {
			p.Autonomy = policy.Autonomy{Preset: policy.PresetRoutine, Rows: map[string]string{"merge_own": "owner"}}
			return nil
		}); err != nil {
			return err
		}
		list, err = RuleChanges(tx, "", 0, 10)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Command != PolicyCommand || len(list[0].Sections) != 1 || list[0].Sections[0] != "autonomy" ||
		list[0].Revert.OK || list[0].Revert.Why != RevertNotPossible {
		t.Fatalf("autonomy change: %+v", list)
	}
}
