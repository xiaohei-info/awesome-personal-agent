package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// identityCall is one run of a stand-in identity mode; the test answers it.
type identityCall struct {
	src   domain.Source
	reply chan identityReply
}

type identityReply struct {
	who string
	err error
}

// fakeOwners is an ownerAccounts whose identity mode and clock the test drives: every run waits on calls for its
// answer, and now moves only when the test advances it.
type fakeOwners struct {
	*ownerAccounts
	calls chan identityCall
	at    atomic.Int64
}

func newFakeOwners(ctx context.Context) *fakeOwners {
	f := &fakeOwners{calls: make(chan identityCall)}
	f.at.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	f.ownerAccounts = &ownerAccounts{
		fetch: func(_ context.Context, s domain.Source) (string, error) {
			c := identityCall{src: s, reply: make(chan identityReply)}
			f.calls <- c
			r := <-c.reply
			return r.who, r.err
		},
		now: func() time.Time { return time.Unix(0, f.at.Load()).UTC() },
		ctx: ctx, // as run does, without the store read of warm
	}
	return f
}

func (f *fakeOwners) advance(d time.Duration) { f.at.Add(int64(d)) }

// next is the identity run started by now; it fails the test when none is.
func (f *fakeOwners) next(t *testing.T) identityCall {
	t.Helper()
	select {
	case c := <-f.calls:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no identity run started")
		return identityCall{}
	}
}

// answer replies to the run in flight and waits until its answer is recorded.
func (f *fakeOwners) answer(t *testing.T, who string, err error) {
	t.Helper()
	f.next(t).reply <- identityReply{who, err}
	f.wg.Wait()
}

// idle fails the test when an identity run has been started.
func (f *fakeOwners) idle(t *testing.T) {
	t.Helper()
	select {
	case c := <-f.calls:
		t.Fatalf("unexpected identity run for config %s", c.src.Config)
	default:
	}
}

func identityReg(config string) domain.Source {
	return domain.Source{ID: "src_gh", Type: "script", Command: "/opt/apa/github-source", Config: json.RawMessage(config)}
}

// An answer is used for identityTTL and then asked again; a failed run is retried after identityRetry and keeps the
// answer known for the same registration, but never carries one over to another registration.
func TestOwnerIdentityTTLAndRetry(t *testing.T) {
	f := newFakeOwners(context.Background())
	s := identityReg(`{"repos":["o/r"]}`)
	if got := f.account(s); got != "" {
		t.Fatalf("before any answer: %q", got)
	}
	f.answer(t, "octo", nil)

	f.advance(identityTTL - time.Second)
	if got := f.account(s); got != "octo" {
		t.Fatalf("within the TTL: %q, want octo", got)
	}
	f.idle(t)

	f.advance(time.Second)
	if got := f.account(s); got != "octo" {
		t.Fatalf("at expiry the known answer is still returned while asking again: %q", got)
	}
	f.answer(t, "", errors.New("rate limited"))
	f.advance(identityRetry - time.Second)
	if got := f.account(s); got != "octo" {
		t.Fatalf("after a failed retry on the same registration: %q, want octo", got)
	}
	f.idle(t)
	f.advance(time.Second)
	f.account(s)
	f.answer(t, "octo2", nil)
	if got := f.account(s); got != "octo2" {
		t.Fatalf("after the retry succeeded: %q, want octo2", got)
	}

	other := identityReg(`{"repos":["o/other"]}`)
	if got := f.account(other); got != "" {
		t.Fatalf("an answer crossed to another registration: %q", got)
	}
	f.answer(t, "", errors.New("bad credentials"))
	if got := f.account(other); got != "" {
		t.Fatalf("a failed run on the new registration brought back the old answer: %q", got)
	}
	f.idle(t)
}

// An answer belongs to the command, credentials path and config it was given for.
func TestOwnerIdentityKeyedByRegistration(t *testing.T) {
	base := identityReg(`{"repos":["o/r"]}`)
	for name, change := range map[string]func(*domain.Source){
		"command":          func(s *domain.Source) { s.Command = "/usr/local/bin/github-source" },
		"credentials_path": func(s *domain.Source) { s.CredentialsPath = "/creds/other.json" },
		"config":           func(s *domain.Source) { s.Config = json.RawMessage(`{"repos":["o/x"]}`) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeOwners(context.Background())
			f.account(base)
			f.answer(t, "octo", nil)
			s := base
			change(&s)
			if got := f.account(s); got != "" {
				t.Fatalf("answer used after the %s changed: %q", name, got)
			}
			if c := f.next(t); identityKey(c.src) != identityKey(s) {
				t.Fatalf("the refresh asked for the old registration")
			} else {
				c.reply <- identityReply{"octo", nil}
			}
			f.wg.Wait()
		})
	}
}

// A refresh that ends after the registration changed does not overwrite what is known for the new one, and the new
// registration is asked once the old run returns.
func TestOwnerIdentityStaleRefresh(t *testing.T) {
	old, cur := identityReg(`{"repos":["o/r"]}`), identityReg(`{"repos":["o/other"]}`)

	t.Run("change while in flight asks the new registration", func(t *testing.T) {
		f := newFakeOwners(context.Background())
		f.account(old)
		stale := f.next(t)
		if got := f.account(cur); got != "" {
			t.Fatalf("new registration during the old run: %q", got)
		}
		stale.reply <- identityReply{"octo-old", nil}
		c := f.next(t)
		if identityKey(c.src) != identityKey(cur) {
			t.Fatalf("follow-up run asked config %s, want %s", c.src.Config, cur.Config)
		}
		if got := f.account(cur); got != "" {
			t.Fatalf("the old registration's answer was recorded for the new one: %q", got)
		}
		c.reply <- identityReply{"octo-new", nil}
		f.wg.Wait()
		if got := f.account(cur); got != "octo-new" {
			t.Fatalf("after the follow-up run: %q, want octo-new", got)
		}
		f.idle(t)
	})

	t.Run("self-sender answer is not overwritten", func(t *testing.T) {
		f := newFakeOwners(context.Background())
		f.account(old)
		stale := f.next(t)
		done := make(chan string)
		go func() { who, _ := f.selfSender(context.Background(), cur); done <- who }()
		f.next(t).reply <- identityReply{"octo-new", nil}
		if who := <-done; who != "octo-new" {
			t.Fatalf("self-sender: %q", who)
		}
		if got := f.account(cur); got != "octo-new" {
			t.Fatalf("self-sender answer not kept: %q", got)
		}
		stale.reply <- identityReply{"octo-old", nil}
		f.wg.Wait()
		if got := f.account(cur); got != "octo-new" {
			t.Fatalf("a stale refresh overwrote the self-sender answer: %q", got)
		}
		f.idle(t)
	})
}

// A failed background run is logged while serving; not when it failed because serving stopped.
func TestOwnerIdentityRefreshFailureWarns(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)

	f := newFakeOwners(context.Background())
	f.account(identityReg(`{}`))
	f.answer(t, "", context.DeadlineExceeded)
	if !strings.Contains(logs.String(), "owner identity") || !strings.Contains(logs.String(), "src_gh") {
		t.Fatalf("failed refresh not logged: %q", logs.String())
	}

	logs.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	f = newFakeOwners(ctx)
	f.account(identityReg(`{}`))
	c := f.next(t)
	cancel()
	c.reply <- identityReply{"", context.Canceled}
	f.wg.Wait()
	if logs.Len() != 0 {
		t.Fatalf("a refresh cut short by shutdown was logged: %q", logs.String())
	}
}

// Changing a registered source asks its program again in the background, so the answer is ready before the next pull.
func TestOwnerIdentityRefreshOnCommit(t *testing.T) {
	k := assembled(t)
	src := identitySource(t, k)
	calls := make(chan domain.Source, 1)
	k.owners.fetch = func(_ context.Context, s domain.Source) (string, error) { calls <- s; return "octo2", nil }
	k.owners.run(context.Background())
	k.do(t, command.Chain{}, sregistry.CmdUpdateExec, map[string]any{"id": src.ID, "config": map[string]any{"repos": []string{"o/other"}}})
	select {
	case s := <-calls:
		if !strings.Contains(string(s.Config), "o/other") {
			t.Fatalf("the refresh asked for config %s", s.Config)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no identity run after the registration changed")
	}
	k.owners.wait()
	if !k.ownerAct(t, domain.SourceEvent{SourceID: src.ID, Sender: "octo2", SenderVerified: true}) {
		t.Fatal("the answer for the changed registration was not kept")
	}
}
