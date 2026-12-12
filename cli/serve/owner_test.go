package serve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	sregistry "github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// identitySource registers a pull source run by a stand-in for the bundled code-hosting program (its declaration says
// sender.self: identity) whose identity mode answers "octo", and has the kernel ask it as at the start of the loops.
func identitySource(t *testing.T, k *kernel) domain.Source {
	t.Helper()
	prog := filepath.Join(t.TempDir(), "github-source")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ncat >/dev/null\n[ \"$1\" = identity ] || exit 9\necho '{\"sender\":\"octo\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	k.do(t, command.Chain{}, sregistry.CmdRegisterExec, map[string]any{"id": "src_gh", "type": "script", "source_type": "github",
		"command": prog, "config": map[string]any{"repos": []string{"o/r"}}, "schedule": "1h", "timeout": 10})
	k.owners.run(context.Background())
	k.owners.wait()
	return k.source(t, "src_gh")
}

func (k *kernel) source(t *testing.T, id string) (s domain.Source) {
	t.Helper()
	if err := k.st.View(context.Background(), func(tx *store.Tx) (err error) { s, err = sregistry.Get(tx, id); return }); err != nil {
		t.Fatal(err)
	}
	return s
}

func (k *kernel) ownerAct(t *testing.T, ev domain.SourceEvent) (owner bool) {
	t.Helper()
	if err := k.st.View(context.Background(), func(tx *store.Tx) error { owner = k.owners.ownerAct(tx, ev); return nil }); err != nil {
		t.Fatal(err)
	}
	return owner
}

// The owner's account a source program reports in identity mode (§9.1, §9.2) tells the owner's own acts apart: a
// verified sender equal to it is the owner, an unverified one or someone else is not. It never joins the identifiers
// that go into prompts, and after the registration changes the old answer is not used until the program is asked again.
func TestOwnerActRecognizesIdentityAccount(t *testing.T) {
	k := assembled(t)
	src := identitySource(t, k)
	for _, c := range []struct {
		ev   domain.SourceEvent
		want bool
	}{
		{domain.SourceEvent{SourceID: src.ID, Sender: "octo", SenderVerified: true}, true},
		{domain.SourceEvent{SourceID: src.ID, Sender: "octo"}, false},
		{domain.SourceEvent{SourceID: src.ID, Sender: "alice", SenderVerified: true}, false},
		{domain.SourceEvent{SourceID: src.ID, SenderVerified: true}, false},
	} {
		if got := k.ownerAct(t, c.ev); got != c.want {
			t.Errorf("ownerAct(%q verified %v) = %v, want %v", c.ev.Sender, c.ev.SenderVerified, got, c.want)
		}
	}
	if ids := ownerIDs(src); slices.Contains(ids, "octo") {
		t.Fatalf("the identity-mode account went into the prompt identifiers: %v", ids)
	}

	k.do(t, command.Chain{}, sregistry.CmdUpdateExec, map[string]any{"id": src.ID, "config": map[string]any{"repos": []string{"o/other"}}})
	if k.ownerAct(t, domain.SourceEvent{SourceID: src.ID, Sender: "octo", SenderVerified: true}) {
		t.Fatal("an answer given for the old registration was used after it changed")
	}
}

// The source fact check (§7.2) sees a merge by the owner's account known only from identity mode: merging a flow's
// pull request without a permit is a flow violation; the same merge by someone else is only a fact.
func TestIdentityOwnerMergeWithoutPermitIsViolation(t *testing.T) {
	k := assembled(t)
	src := identitySource(t, k)
	k.usableAgent(t) // the flows' coordinator
	ctx := context.Background()
	pull := func(run string, lines ...string) {
		code := 0
		res := proc.Result{Run: domain.Run{ID: run, Category: domain.RunSource, Target: src.ID, State: domain.RunSucceeded, ExitCode: &code},
			Stdout: []byte(strings.Join(lines, "\n") + "\n{\"cursor\":\"" + run + "\"}\n")}
		if err := k.rn.Handle(ctx, res); err != nil {
			t.Fatal(err)
		}
	}
	ev := func(id, typ, key, sender string) string {
		b, _ := json.Marshal(map[string]any{"id": id, "type": typ, "subject": "PR " + key, "occurred_at": "2026-01-01T00:00:00Z",
			"correlation_keys": []string{key}, "version": "sha1", "sender": sender, "sender_verified": true})
		return string(b)
	}
	start := func(key string) string {
		var evs []domain.SourceEvent
		if err := k.st.View(ctx, func(tx *store.Tx) (err error) { evs, err = runner.Events(tx, src.ID); return }); err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if e.Type == "pr.opened" && slices.Contains(e.CorrelationKeys, key) {
				f, err := k.flow.StartForEvent(ctx, e, "", flow.Pack+"/pr-review", kpacks.FlowParams{Coordinator: "main", UntilTemplate: "coordinator-turn"})
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
		}
		t.Fatalf("no pr.opened for %s", key)
		return ""
	}
	violations := func(f string) int {
		var n int
		if err := k.st.View(ctx, func(tx *store.Tx) error {
			es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvFlowViolation, Object: f}, 0, 10)
			n = len(es)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	pull("run_1", ev("pr-1-opened", "pr.opened", "o/r#1", "alice"), ev("pr-2-opened", "pr.opened", "o/r#2", "alice"))
	mine, theirs := start("o/r#1"), start("o/r#2")
	pull("run_2", ev("pr-1-merged", "pr.merged", "o/r#1", "octo"), ev("pr-2-merged", "pr.merged", "o/r#2", "alice"))
	if err := k.in.Process(ctx); err != nil { // follow-up attachment brings the merges to their flows (§9.4)
		t.Fatal(err)
	}
	if err := k.flow.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := violations(mine); n != 1 {
		t.Fatalf("merge by the owner's identity-mode account without a permit: %d violations, want 1", n)
	}
	if n := violations(theirs); n != 0 {
		t.Fatalf("merge by someone else: %d violations, want 0", n)
	}
}
