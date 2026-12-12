package projects

import (
	"encoding/json"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

func draftOf(t *testing.T, r []byte) string {
	t.Helper()
	var out struct{ Draft string }
	if err := json.Unmarshal(r, &out); err != nil || out.Draft == "" {
		t.Fatalf("propose result %s", r)
	}
	return out.Draft
}

// An Agent's draft of the automatic-progression settings (§6.5) is stored beside what is in effect and changes nothing;
// only the owner's project.automation carrying the pending draft's id makes the (possibly edited) settings take effect.
func TestAutomationDraftTakesEffectOnlyWhenTheOwnerConfirms(t *testing.T) {
	e := setup(t)
	id := e.create(t, "app")
	e.must(t, owner, "project.automation", map[string]any{"id": id, "autonomy": map[string]string{"merge_own": "owner"}})

	first := draftOf(t, e.must(t, delegate, "project.automation.propose", map[string]any{"id": id, "reason": "first try",
		"autonomy": map[string]string{"merge_own": "auto"}}).Value)
	second := draftOf(t, e.must(t, delegate, "project.automation.propose", map[string]any{"id": id, "reason": "match the release flow",
		"autonomy": map[string]string{"merge_own": "auto", "deploy": "owner"}, "role_executor": map[string]string{"implementer": " exe-a "},
		"release_train": map[string]any{"quiet_min": 45}}).Value)
	p := e.get(t, id)
	if p.Autonomy["merge_own"] != "owner" || len(p.Autonomy) != 1 || p.RoleExecutor != nil || p.ReleaseTrain != nil {
		t.Fatalf("a draft changed the settings in effect: %+v", p)
	}
	d := p.AutomationDraft
	if d == nil || d.ID != second || first == second || d.By != "dlg" || d.Reason != "match the release flow" ||
		d.RoleExecutor["implementer"] != "exe-a" || d.Autonomy["deploy"] != "owner" || d.ReleaseTrain.QuietMin != 45 || d.At.IsZero() {
		t.Fatalf("the newer draft does not replace the older one: %+v", d)
	}

	// The Agent cannot make it take effect itself; the owner cannot confirm a draft that is no longer pending.
	if _, err := e.do(t, delegate, "project.automation", map[string]any{"id": id, "autonomy": d.Autonomy, "draft": second}); exit(err) != domain.ExitWebOnly {
		t.Fatalf("an Agent confirming a draft: %v", err)
	}
	if _, err := e.do(t, owner, "project.automation", map[string]any{"id": id, "autonomy": d.Autonomy, "draft": first}); exit(err) != domain.ExitConflict {
		t.Fatalf("confirming a replaced draft: %v", err)
	}
	if p := e.get(t, id); p.Autonomy["merge_own"] != "owner" || p.AutomationDraft.ID != second {
		t.Fatalf("a refused confirmation changed something: %+v", p)
	}

	// The owner edits the draft in the form and confirms: the edited body takes effect and the draft is gone.
	e.must(t, owner, "project.automation", map[string]any{"id": id, "draft": second, "autonomy": map[string]string{"merge_own": "auto"},
		"role_executor": map[string]string{"implementer": "exe-a"}})
	p = e.get(t, id)
	if p.AutomationDraft != nil || p.Autonomy["merge_own"] != "auto" || len(p.Autonomy) != 1 || p.RoleExecutor["implementer"] != "exe-a" || p.ReleaseTrain != nil {
		t.Fatalf("confirmed settings: %+v", p)
	}
	ev := e.events(t)
	var op struct{ Op string }
	_ = json.Unmarshal(ev[len(ev)-1].Payload, &op)
	if last := ev[len(ev)-1]; last.Type != domain.EvProjectUpdated || op.Op != "automation.confirm" {
		t.Fatalf("confirmation event: %s %s", last.Type, last.Payload)
	}
}

// Discarding is answering a proposal ("Decide for me", closed on the default card): it removes exactly the draft the
// caller saw and leaves the settings in effect as they were.
func TestAutomationDraftDiscard(t *testing.T) {
	e := setup(t)
	id := e.create(t, "app")
	e.must(t, owner, "project.automation", map[string]any{"id": id, "autonomy": map[string]string{"deploy": "owner"}})
	d := draftOf(t, e.must(t, delegate, "project.automation.propose", map[string]any{"id": id, "reason": "r", "autonomy": map[string]string{}}).Value)
	if _, err := e.do(t, delegate, "project.automation.discard", map[string]any{"id": id, "draft": d}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("an Agent without Decide for me discarding: %v", err)
	}
	if _, err := e.do(t, owner, "project.automation.discard", map[string]any{"id": id, "draft": "drf_other"}); exit(err) != domain.ExitConflict {
		t.Fatalf("discarding another draft: %v", err)
	}
	e.must(t, owner, "project.automation.discard", map[string]any{"id": id, "draft": d})
	if p := e.get(t, id); p.AutomationDraft != nil || p.Autonomy["deploy"] != "owner" {
		t.Fatalf("after discard: %+v", p)
	}
	if _, err := e.do(t, owner, "project.automation.discard", map[string]any{"id": id, "draft": d}); exit(err) != domain.ExitConflict {
		t.Fatalf("discarding twice: %v", err)
	}
}

// A draft is checked as strictly as the settings themselves, and a refused draft stores nothing.
func TestAutomationDraftRejectsInvalidDrafts(t *testing.T) {
	e := setup(t)
	id := e.create(t, "app")
	limited := e.create(t, "limited")
	e.must(t, owner, "project.allowed_executors.set", map[string]any{"id": limited, "executors": []string{"exe-b"}})
	inbox, err := EnsureInbox(bg, e.x, e.st, "owner")
	if err != nil {
		t.Fatal(err)
	}
	ok := map[string]any{"id": id, "reason": "r", "autonomy": map[string]string{}}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range ok {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for name, c := range map[string]struct {
		in   map[string]any
		exit int
	}{
		"no autonomy":   {map[string]any{"id": id, "reason": "r"}, domain.ExitUsage},
		"no reason":     {with("reason", " "), domain.ExitUsage},
		"unknown row":   {with("autonomy", map[string]string{"owner.everything": "auto"}), domain.ExitUsage},
		"bad value":     {with("autonomy", map[string]string{"deploy": "maybe"}), domain.ExitUsage},
		"bad role":      {with("role_executor", map[string]string{"Impl": "exe-a"}), domain.ExitUsage},
		"blank exec":    {with("role_executor", map[string]string{"impl": " "}), domain.ExitUsage},
		"bad path":      {with("small_change", map[string]any{"core_paths": []string{"a/["}}), domain.ExitUsage},
		"out of range":  {with("release_train", map[string]any{"quiet_min": -1}), domain.ExitUsage},
		"unknown field": {with("draft", "drf_x"), domain.ExitUsage},
		"inbox":         {with("id", inbox), domain.ExitUsage},
		"not allowed":   {map[string]any{"id": limited, "reason": "r", "autonomy": map[string]string{}, "role_executor": map[string]string{"impl": "exe-a"}}, domain.ExitExecutorNotAllowed},
	} {
		if _, err := e.do(t, delegate, "project.automation.propose", c.in); exit(err) != c.exit {
			t.Errorf("%s: exit %d, want %d (%v)", name, exit(err), c.exit, err)
		}
	}
	if _, err := e.do(t, worker, "project.automation.propose", ok); exit(err) != domain.ExitPermissionDenied {
		t.Errorf("a worker key proposing: %v", err)
	}
	for _, p := range []string{id, limited, inbox} {
		if d := e.get(t, p).AutomationDraft; d != nil {
			t.Errorf("%s: a refused draft was stored: %+v", p, d)
		}
	}
}
