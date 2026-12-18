package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Interest discovery (§9.3, W30, Decision 140), acceptance 12–16 of the design: tests drive the clock by hand.

const club = "club@fc.example"

// discoveryRun is the source handling executor's background run proposing interests.
var discoveryRun = command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "stub-harness", Via: domain.ViaCLI},
	Level: authz.LevelDelegate, Unattended: true, CredentialHarness: "stub-harness"}

type discEnv struct {
	*env
	runsDir string
	day     time.Time // local midnight of the first day
}

// newDiscEnv has the source handling executor, the daily start time 05:00, a mail source whose sender club is
// trusted, and the feed on (an enabled feed instance).
func newDiscEnv(t *testing.T) *discEnv {
	t.Helper()
	e := setupUnifiedJudgeEnv(t, nil, "", "")
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{})
	setDailyReview(t, e, policy.DailyReview{At: "05:00"})
	for _, src := range []string{"src_mail", "src_other"} {
		e.must(registry.CmdRegisterExec, map[string]any{"id": src, "type": "script", "source_type": "mail", "command": "/bin/true", "schedule": "1h", "timeout": 30})
	}
	setPolicy(t, e, func(p *policy.Policy) {
		p.ForwardAllowlist = map[string][]string{"src_mail": {club}, "src_other": {club}}
	})
	d := &discEnv{env: e, runsDir: runsDir, day: time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)}
	d.feed(true)
	return d
}

func setPolicy(t *testing.T, e *env, f func(*policy.Policy)) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error { f(p); return nil })
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (d *discEnv) exec(q string, args ...any) {
	d.t.Helper()
	if err := d.st.Update(bg, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
		d.t.Fatal(err)
	}
}

func (d *discEnv) feed(on bool) {
	d.exec(`INSERT OR REPLACE INTO instances_instance (id, pack, project, params, enabled) VALUES ('ins_feed', 'feed', '', '{"schedule":"0 8 * * *"}', ?)`, on)
}

// handled records a source event the inbound pipeline already disposed of (disposition), recorded when it occurred.
func (d *discEnv) handled(id, src, typ, sender, subject string, at time.Time, disposition domain.Disposition) {
	d.exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
		occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition) VALUES (?, ?, ?, ?, 'r', ?, ?, '', 'SECRET-BODY', '', ?, '[]', ?, 1, ?, ?)`,
		src, id, id, src, typ, subject, at.UnixNano(), sender, at.UnixNano(), string(disposition))
}

func (d *discEnv) mail(id string, at time.Time) {
	d.handled(id, "src_mail", "mail.received", club, "Training schedule", at, domain.DispositionDigest)
}

func (d *discEnv) tickAt(at time.Time) {
	d.t.Helper()
	d.now = at
	if err := d.svc.TickQueue(bg); err != nil {
		d.t.Fatal(err)
	}
}

func (d *discEnv) runs() []proc.Record {
	d.t.Helper()
	var out []proc.Record
	if err := d.st.View(bg, func(tx *store.Tx) error {
		recs, err := proc.List(tx)
		for _, r := range recs {
			if r.Run.Target == DiscoveryTarget {
				out = append(out, r)
			}
		}
		return err
	}); err != nil {
		d.t.Fatal(err)
	}
	return out
}

func (d *discEnv) prompt(r proc.Record) string {
	d.t.Helper()
	b, err := os.ReadFile(filepath.Join(d.runsDir, r.Run.ID, "prompt.txt"))
	if err != nil {
		d.t.Fatal(err)
	}
	return string(b)
}

// succeed ends a discovery run as the dispatcher would: started at its enqueue time, then succeeded.
func (d *discEnv) succeed(r proc.Record) {
	d.exec(`UPDATE outcall_run SET state = 'running', started_at = enqueued_at WHERE id = ?`, r.Run.ID)
	if err := d.st.Update(bg, func(tx *store.Tx) error { return proc.Settle(tx, r.Run.ID, domain.RunSucceeded, nil, "", d.now) }); err != nil {
		d.t.Fatal(err)
	}
}

func (d *discEnv) propose(who command.Trusted, title string, evidence ...string) error {
	spec := map[string]any{}
	if len(evidence) > 0 {
		spec["evidence"] = evidence
	}
	_, err := d.do(who, "item.create", "", map[string]any{"kind": "interest", "phase": "proposed", "title": title, "spec": spec})
	return err
}

// The owner's discovery prompt (source_pipeline.discovery_prompt) replaces the template body; the kernel's sections stay.
func TestDiscoveryPromptFollowsSetting(t *testing.T) {
	d := newDiscEnv(t)
	setPolicy(t, d.env, func(p *policy.Policy) { p.SourcePipeline.DiscoveryPrompt = "  OWNER-DISCOVERY-RULES  " })
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(33*time.Hour))
	d.mail("ev_3", d.day.Add(34*time.Hour))
	d.tickAt(d.day.Add(53 * time.Hour))
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("one discovery run expected: %d", len(runs))
	}
	if p := d.prompt(runs[0]); !strings.HasPrefix(strings.TrimSpace(p), "OWNER-DISCOVERY-RULES") || !strings.Contains(p, "key=") {
		t.Fatalf("prompt:\n%s", p)
	}
}

func refusal(err error) (reason, item string) {
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		return "", ""
	}
	return de.Reason, de.Item
}

// Acceptance 12: three mails from one sender on two days start one discovery run at the next start time, whose prompt
// carries the group's metadata and samples but no body; the Agent's proposal citing them is created, with the evidence
// kept out of proposal.sources. The same three mails on one day start nothing.
func TestDiscoveryFindsCrossDayRecurrence(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(20*time.Hour))
	d.tickAt(d.day.Add(24*time.Hour + 4*time.Hour)) // 04:00 of day 2: before the start time
	if n := len(d.runs()); n != 0 {
		t.Fatalf("no group is over the line yet: %d runs", n)
	}
	d.mail("ev_3", d.day.Add(24*time.Hour+4*time.Hour+30*time.Minute))
	d.tickAt(d.day.Add(24*time.Hour + 5*time.Hour)) // 05:00 of day 2
	runs := d.runs()
	if len(runs) != 1 || runs[0].Run.Category != domain.RunSourceBatch || runs[0].Run.Runner != executors.RunnerSourceBatch {
		t.Fatalf("one discovery run on the source handling line expected: %+v", runs)
	}
	p := d.prompt(runs[0])
	for _, want := range []string{"key=", "src_mail/", "events=3", "days=2", "ev_1", "ev_2", "ev_3", "Create at most 2 interests|本次最多新建 2 条兴趣"} {
		if !containsAny(p, strings.Split(want, "|")) {
			t.Fatalf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "SECRET-BODY") {
		t.Fatalf("the prompt carries a body:\n%s", p)
	}
	d.tickAt(d.now.Add(time.Hour))
	if n := len(d.runs()); n != 1 {
		t.Fatalf("one check per day: %d runs", n)
	}

	if err := d.propose(discoveryRun, "Kids football club", "ev_1", "ev_2", "ev_3"); err != nil {
		t.Fatal(err)
	}
	var its []domain.Item
	if err := d.st.View(bg, func(tx *store.Tx) (err error) {
		its, err = items.List(tx, items.Filter{Kind: domain.KindInterest})
		return
	}); err != nil {
		t.Fatal(err)
	}
	if len(its) != 1 || its[0].Phase != domain.PhaseOpen || its[0].Proposal != nil {
		t.Fatalf("the candidate is created open, with no proposal to accept: %+v", its)
	}
	if at, ok := items.InterestExpiry(its[0]); !ok || !at.Equal(d.now.Add(items.InterestLife)) {
		t.Fatalf("the candidate expires %v, want now + 14 days", at)
	}
	var sp struct{ Evidence []string }
	_ = json.Unmarshal(its[0].Spec, &sp)
	if strings.Join(sp.Evidence, ",") != "ev_1,ev_2,ev_3" {
		t.Fatalf("evidence %v", sp.Evidence)
	}
	// The evidence is never changed: an edit that leaves it out or rewrites it keeps the stored one.
	for _, spec := range []map[string]any{{"focus": "fixtures"}, {"focus": "fixtures", "evidence": []string{"ev_x"}}} {
		if _, err := d.do(discoveryRun, "item.update", "", map[string]any{"id": its[0].ID, "spec": spec, "reason": "focus"}); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Focus    string
			Evidence []string
		}
		_ = d.st.View(bg, func(tx *store.Tx) error {
			it, err := items.Get(tx, its[0].ID)
			_ = json.Unmarshal(it.Spec, &got)
			return err
		})
		if got.Focus != "fixtures" || strings.Join(got.Evidence, ",") != "ev_1,ev_2,ev_3" {
			t.Fatalf("after an edit: %+v", got)
		}
	}

	// The same three mails on one day are not over the line.
	d2 := newDiscEnv(t)
	for i, id := range []string{"ev_a", "ev_b", "ev_c"} {
		d2.mail(id, d2.day.Add(time.Duration(9+i)*time.Hour))
	}
	d2.tickAt(d2.day.Add(29 * time.Hour))
	if n := len(d2.runs()); n != 0 {
		t.Fatalf("three mails on one day start nothing: %d runs", n)
	}
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Discovery runs only while the feed and the discovery switch are on.
func TestDiscoveryNeedsFeedAndSwitch(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(10*time.Hour))
	d.mail("ev_3", d.day.Add(33*time.Hour))
	d.feed(false)
	d.tickAt(d.day.Add(53 * time.Hour)) // 05:00 of day 3
	setPolicy(t, d.env, func(p *policy.Policy) { p.Interests = &policy.Interests{Discover: false} })
	d.feed(true)
	d.tickAt(d.day.Add(77 * time.Hour)) // 05:00 of day 4
	if n := len(d.runs()); n != 0 {
		t.Fatalf("feed off, then discovery off: %d runs", n)
	}
	setPolicy(t, d.env, func(p *policy.Policy) { p.Interests = nil }) // absent reads as on
	d.tickAt(d.day.Add(101 * time.Hour))
	if n := len(d.runs()); n != 1 {
		t.Fatalf("feed and discovery on: %d runs", n)
	}
}

// Acceptance 13: a group the run proposed nothing for is not shown the next day, nor when new events come, until it
// is over the line again after leaving the window.
func TestDiscoveryShowsAGroupOnce(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(33*time.Hour))
	d.mail("ev_3", d.day.Add(34*time.Hour))
	d.tickAt(d.day.Add(53 * time.Hour)) // day 3, 05:00
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("first crossing: %d runs", len(runs))
	}
	d.succeed(runs[0]) // proposed nothing

	d.tickAt(d.day.Add(77 * time.Hour)) // day 4
	d.mail("ev_4", d.day.Add(80*time.Hour))
	d.tickAt(d.day.Add(101 * time.Hour)) // day 5, with a new event in the group
	if n := len(d.runs()); n != 1 {
		t.Fatalf("a group already shown is not shown again: %d runs", n)
	}

	// Weeks later the old events have left the window and the group crosses again.
	back := d.day.Add(40 * 24 * time.Hour)
	d.mail("ev_5", back.Add(9*time.Hour))
	d.mail("ev_6", back.Add(10*time.Hour))
	d.mail("ev_7", back.Add(33*time.Hour))
	d.tickAt(back.Add(53 * time.Hour))
	runs = d.runs()
	if len(runs) != 2 {
		t.Fatalf("crossing again after leaving the window: %d runs", len(runs))
	}
	if p := d.prompt(runs[1]); !strings.Contains(p, "ev_7") || strings.Contains(p, "ev_1") || !strings.Contains(p, "events=3") {
		t.Fatalf("the second run shows the new crossing only:\n%s", p)
	}
}

// Acceptance 14: the write checks refuse with their reasons and create nothing; with the slots full no discovery run
// starts that day.
func TestDiscoveryWriteChecks(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(33*time.Hour))
	d.mail("ev_3", d.day.Add(34*time.Hour))
	d.mail("ev_same", d.day.Add(10*time.Hour))
	d.mail("ev_day2", d.day.Add(35*time.Hour))
	d.now = d.day.Add(40 * time.Hour)
	ev := []string{"ev_1", "ev_2", "ev_3"}

	// An open interest of the same title: refused, naming it, so the caller renews it; also without evidence.
	open := struct{ ID string }{}
	_ = json.Unmarshal(d.must("item.create", map[string]any{"kind": "interest", "phase": "open", "title": "Kids  Football club"}), &open)
	for _, e := range [][]string{nil, ev} {
		if r, it := refusal(d.propose(discoveryRun, "kids football CLUB", e...)); r != domain.ReasonDuplicateInterest || it != open.ID {
			t.Fatalf("same title as an open interest: %q %q", r, it)
		}
	}
	// A dismissed one of the same title: refused for a candidate, without an id to renew.
	d.must("item.transition", map[string]any{"id": open.ID, "to": "dropped", "reason": "stop"})
	if r, it := refusal(d.propose(discoveryRun, "Kids football club", ev...)); r != domain.ReasonDuplicateInterest || it != "" {
		t.Fatalf("same title as a dropped interest: %q %q", r, it)
	}
	setPolicy(t, d.env, func(p *policy.Policy) {
		p.Interests = &policy.Interests{Discover: true, BlockedTopics: []string{"Crypto"}}
	})
	if r, _ := refusal(d.propose(discoveryRun, "crypto markets", ev...)); r != domain.ReasonExcludedTopic {
		t.Fatalf("blocked topic: %q", r)
	}
	for name, cited := range map[string][]string{
		"two events":    {"ev_1", "ev_2"},
		"one day":       {"ev_2", "ev_3", "ev_day2", "ev_3"},
		"not handled":   {"ev_1", "ev_2", "ev_missing"},
		"out of window": {"ev_1", "ev_2", "ev_3"}, // read 40 days later
	} {
		at := d.now
		if name == "out of window" {
			d.now = d.day.Add(40 * 24 * time.Hour)
		}
		if r, _ := refusal(d.propose(discoveryRun, "Topic "+name, cited...)); r != domain.ReasonEvidenceInsufficient {
			t.Fatalf("%s: %q", name, r)
		}
		d.now = at
	}
	// Discovery does not apply the forwarding allowlist (Decision 140): an untrusted sender's events still qualify
	// as evidence as long as the source itself is read (not remind_only, calendar_only or outbound none). A fresh
	// env keeps this candidate from eating into the slots the rest of this test depends on.
	dx := newDiscEnv(t)
	dx.now = dx.day.Add(40 * time.Hour)
	dx.handled("ev_x1", "src_other", "mail.received", "stranger@x.example", "s", dx.day.Add(9*time.Hour), domain.DispositionDigest)
	dx.handled("ev_x2", "src_other", "mail.received", "stranger@x.example", "s", dx.day.Add(33*time.Hour), domain.DispositionDigest)
	dx.handled("ev_x3", "src_other", "mail.received", "stranger@x.example", "s", dx.day.Add(34*time.Hour), domain.DispositionDigest)
	if err := dx.propose(discoveryRun, "Stranger", "ev_x1", "ev_x2", "ev_x3"); err != nil {
		t.Fatalf("untrusted sender: %v", err)
	}

	// Slots: two candidates in 7 days fill them.
	if err := d.propose(discoveryRun, "Topic A", ev...); err != nil {
		t.Fatal(err)
	}
	if err := d.propose(discoveryRun, "Topic B", "ev_1", "ev_same", "ev_2"); err != nil {
		t.Fatal(err)
	}
	if r, _ := refusal(d.propose(discoveryRun, "Topic C", ev...)); r != domain.ReasonSlotsFull {
		t.Fatalf("2 in 7 days: %q", r)
	}
	if err := d.propose(discoveryRun, "Topic D"); err != nil { // a proposal without evidence is not a candidate
		t.Fatalf("a plain interest proposal: %v", err)
	}
	var n int
	_ = d.st.View(bg, func(tx *store.Tx) error {
		ins, err := items.Interests(tx)
		n = len(ins)
		return err
	})
	if n != 4 { // the dropped one, A, B and D: nothing was created on a refusal
		t.Fatalf("interests created: %d", n)
	}
	d.tickAt(d.day.Add(53 * time.Hour)) // a group is over the line, but the slots are full: no discovery run today
	if runs := d.runs(); len(runs) != 0 {
		t.Fatalf("slots full: %d runs", len(runs))
	}
}

// Acceptance 15: with discovery on, the source batch's prompt and claim do not change, and a discovery run and a
// source batch are in flight together.
func TestDiscoveryLeavesSourceBatchUnchanged(t *testing.T) {
	batch := func(discover bool) (string, []string) {
		d := newDiscEnv(t)
		d.feed(discover)
		d.mail("ev_1", d.day.Add(9*time.Hour))
		d.mail("ev_2", d.day.Add(33*time.Hour))
		d.mail("ev_3", d.day.Add(34*time.Hour))
		d.now = d.day.Add(53 * time.Hour)
		enqueueEvent(t, d.env, "ev_q1", runner.LevelUrgent, "SECRET", d.now)
		enqueueEvent(t, d.env, "ev_q2", runner.LevelNormal, "SECRET", d.now)
		setPolicy(t, d.env, func(p *policy.Policy) { p.SourcePipeline.UrgentImmediate = true })
		d.tickAt(d.now)
		if got := len(d.runs()); got != map[bool]int{true: 1, false: 0}[discover] {
			t.Fatalf("discover=%v: %d discovery runs", discover, got)
		}
		rec := latestOf(t, d, BatchTarget)
		var claimed []string
		_ = d.st.View(bg, func(tx *store.Tx) error {
			evs, err := runner.InRun(tx, rec.Run.ID)
			for _, e := range evs {
				claimed = append(claimed, e.ID)
			}
			if busy, _ := proc.InFlight(tx, DiscoveryTarget); discover && !busy {
				t.Fatal("the discovery run should still be in flight beside the batch")
			}
			return err
		})
		return d.prompt(rec), claimed
	}
	offPrompt, offClaim := batch(false)
	onPrompt, onClaim := batch(true)
	if offPrompt != onPrompt || strings.Join(offClaim, ",") != strings.Join(onClaim, ",") || len(onClaim) != 2 {
		t.Fatalf("the source batch changed with discovery on:\n--- off %v\n%s\n--- on %v\n%s", offClaim, offPrompt, onClaim, onPrompt)
	}
}

func latestOf(t *testing.T, d *discEnv, target string) proc.Record {
	t.Helper()
	var out proc.Record
	_ = d.st.View(bg, func(tx *store.Tx) error {
		recs, err := proc.Query(tx, proc.Filter{Target: target, Newest: true, Limit: 1})
		if len(recs) == 1 {
			out = recs[0]
		}
		return err
	})
	if out.Run.ID == "" {
		t.Fatalf("no %s run", target)
	}
	return out
}

// Acceptance 16: events from remind-only, calendar-only and outbound-none sources, ignored and still pending ones (a
// recording the live reading skips is never disposed), unjudged and expired ones, and conversation windows do not enter
// the window.
func TestDiscoveryWindowExclusions(t *testing.T) {
	d := newDiscEnv(t)
	for _, src := range []string{"src_remind", "src_cal", "src_none"} {
		typ := "mail"
		if src == "src_cal" {
			typ = "calendar"
		}
		d.must(registry.CmdRegisterExec, map[string]any{"id": src, "type": "script", "source_type": typ, "command": "/bin/true", "schedule": "1h", "timeout": 30})
	}
	d.must(registry.CmdSetHandling, map[string]any{"id": "src_remind", "mode": domain.HandlingRemindOnly})
	d.must(registry.CmdSetHandling, map[string]any{"id": "src_cal", "mode": domain.HandlingCalendarOnly})
	d.must(registry.CmdSetOutbound, map[string]any{"id": "src_none", "local": registry.ScopeNone})
	setPolicy(t, d.env, func(p *policy.Policy) {
		p.ForwardAllowlist = map[string][]string{"src_remind": {club}, "src_cal": {club}, "src_none": {club}, "src_mail": {club}}
	})
	at := []time.Duration{9 * time.Hour, 33 * time.Hour, 34 * time.Hour}
	for i, h := range at {
		n := string(rune('1' + i))
		d.handled("r"+n, "src_remind", "mail.received", club, "a", d.day.Add(h), domain.DispositionReminded)
		d.handled("c"+n, "src_cal", "event.created", club, "b", d.day.Add(h), domain.DispositionDigest)
		d.handled("n"+n, "src_none", "mail.received", club, "c", d.day.Add(h), domain.DispositionDigest)
		d.handled("i"+n, "src_mail", "mail.received", club, "d", d.day.Add(h), domain.DispositionIgnored)
		d.handled("p"+n, "src_mail", "mail.received", club, "e", d.day.Add(h), domain.DispositionPending)
		d.handled("u"+n, "src_mail", "mail.received", club, "h", d.day.Add(h), domain.DispositionUnjudged)
		d.handled("x"+n, "src_mail", "mail.received", club, "j", d.day.Add(h), domain.DispositionExpired)
	}
	d.tickAt(d.day.Add(53 * time.Hour))
	if runs := d.runs(); len(runs) != 0 {
		t.Fatalf("excluded events started a run:\n%s", d.prompt(runs[0]))
	}
	for i, h := range at { // a disposed conversation.window from the ordinary src_mail counts: it is listed, not grouped
		d.handled("w"+string(rune('1'+i)), "src_mail", domain.ConversationWindow, club, "f", d.day.Add(h), domain.DispositionDigest)
	}
	for _, p := range []string{"r", "c", "n", "i", "p", "u", "x"} { // and they are no evidence either
		if r, _ := refusal(d.propose(discoveryRun, "Topic "+p, p+"1", p+"2", p+"3")); r != domain.ReasonEvidenceInsufficient {
			t.Fatalf("evidence from %s: %q", p, r)
		}
	}
	// A disposed conversation.window (w1-w3, from the ordinary src_mail) is a valid evidence citation.
	if err := d.propose(discoveryRun, "Topic w", "w1", "w2", "w3"); err != nil {
		t.Fatalf("conversation.window as evidence: %v", err)
	}
	// The same pattern handled from an ordinary source does count, and only it is shown.
	for i, h := range at {
		d.handled("m"+string(rune('1'+i)), "src_mail", "mail.received", club, "g", d.day.Add(h), domain.DispositionAttached)
	}
	d.tickAt(d.day.Add(77 * time.Hour))
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("the ordinary source's events: %d runs", len(runs))
	}
	for _, x := range []string{"r1", "c1", "n1", "i1", "p1", "u1", "x1"} {
		if regexp.MustCompile(`\b` + x + `\b`).MatchString(d.prompt(runs[0])) { // not inside a random item id
			t.Fatalf("excluded event %s is in the prompt:\n%s", x, d.prompt(runs[0]))
		}
	}
}

// An executor that cannot start is alerted like the source batch's (once per reason), no run is recorded, and the
// check is made again on the next tick, so the run starts once the executor is back.
func TestDiscoveryAlertsWhenExecutorCannotStart(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(33*time.Hour))
	d.mail("ev_3", d.day.Add(34*time.Hour))
	setPolicy(t, d.env, func(p *policy.Policy) { p.DefaultExecutor = "nobody" })
	d.tickAt(d.day.Add(53 * time.Hour))
	d.tickAt(d.now.Add(time.Minute))
	alerts := 0
	for _, ev := range d.eventsOf(DiscoveryTarget) {
		if ev.Type == domain.EvHealthAlert {
			alerts++
		}
	}
	if alerts != 1 || len(d.runs()) != 0 {
		t.Fatalf("alerts %d, runs %d", alerts, len(d.runs()))
	}
	setPolicy(t, d.env, func(p *policy.Policy) { p.DefaultExecutor = "stub-harness" })
	d.tickAt(d.now.Add(time.Minute))
	if n := len(d.runs()); n != 1 {
		t.Fatalf("the executor is back: %d runs", n)
	}
}

// sampleLine is the group line of a discovery prompt with its sample ids, first and last time.
func sampleLine(t *testing.T, p string) (ids []string, first, last string) {
	t.Helper()
	for _, line := range strings.Split(p, "\n") {
		if !strings.Contains(line, "samples=") {
			continue
		}
		for _, f := range strings.Split(line, " | ") {
			switch k, v, _ := strings.Cut(f, "="); k {
			case "first":
				first = v
			case "last":
				last = v
			case "samples":
				ids = strings.Split(v, ", ")
			}
		}
		return ids, first, last
	}
	t.Fatalf("no group line:\n%s", p)
	return nil, "", ""
}

// A group over the line with one event on its first day and the rest on its last day is sampled across both days,
// so citing the samples passes the evidence check; first and last are the group's earliest and latest occurrence,
// also when an event is recorded after later ones occurred.
func TestDiscoverySamplesSpanTwoDays(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_old", d.day.Add(9*time.Hour))
	for i, id := range []string{"ev_a", "ev_b", "ev_c", "ev_d"} {
		d.mail(id, d.day.Add(time.Duration(33+i)*time.Hour))
	}
	// Occurred on the first day before the others, recorded last.
	d.exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
		occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition) VALUES ('src_mail', 'ev_late', 'ev_late', 'src_mail', 'r', 'mail.received', 'Training schedule', '', '', '', ?, '[]', ?, 1, ?, 'digest')`,
		d.day.Add(8*time.Hour).UnixNano(), club, d.day.Add(37*time.Hour).UnixNano())
	d.tickAt(d.day.Add(53 * time.Hour))
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
	ids, first, last := sampleLine(t, d.prompt(runs[0]))
	if want := d.day.Add(8 * time.Hour).UTC().Format(time.RFC3339); first != want {
		t.Fatalf("first = %s, want %s", first, want)
	}
	if want := d.day.Add(36 * time.Hour).UTC().Format(time.RFC3339); last != want {
		t.Fatalf("last = %s, want %s", last, want)
	}
	if len(ids) != 3 || ids[0] != "ev_late" || ids[1] != "ev_d" {
		t.Fatalf("samples %v: the newest recorded, then the newest on another day", ids)
	}
	if err := d.propose(discoveryRun, "Kids football club", ids...); err != nil {
		t.Fatalf("citing the samples: %v", err)
	}

	// Without the late one: the first day's only event is sampled beside the newest of the last day.
	d2 := newDiscEnv(t)
	d2.mail("ev_old", d2.day.Add(9*time.Hour))
	for i, id := range []string{"ev_a", "ev_b", "ev_c", "ev_d"} {
		d2.mail(id, d2.day.Add(time.Duration(33+i)*time.Hour))
	}
	d2.tickAt(d2.day.Add(53 * time.Hour))
	ids, _, _ = sampleLine(t, d2.prompt(d2.runs()[0]))
	if strings.Join(ids, ",") != "ev_d,ev_c,ev_old" {
		t.Fatalf("samples %v", ids)
	}
	if err := d2.propose(discoveryRun, "Kids football club", ids...); err != nil {
		t.Fatalf("citing the samples: %v", err)
	}
}

// Turning the feed or the discovery switch on later on a day whose start time has passed still checks that day.
func TestDiscoveryTurnedOnTheSameDay(t *testing.T) {
	for _, off := range []func(d *discEnv){
		func(d *discEnv) { d.feed(false) },
		func(d *discEnv) {
			setPolicy(t, d.env, func(p *policy.Policy) { p.Interests = &policy.Interests{Discover: false} })
		},
	} {
		d := newDiscEnv(t)
		d.mail("ev_1", d.day.Add(9*time.Hour))
		d.mail("ev_2", d.day.Add(33*time.Hour))
		d.mail("ev_3", d.day.Add(34*time.Hour))
		off(d)
		d.tickAt(d.day.Add(53 * time.Hour)) // 05:00 of day 3, off
		if n := len(d.runs()); n != 0 {
			t.Fatalf("off: %d runs", n)
		}
		d.feed(true)
		setPolicy(t, d.env, func(p *policy.Policy) { p.Interests = nil })
		d.tickAt(d.day.Add(55 * time.Hour)) // 07:00 of day 3, on
		if n := len(d.runs()); n != 1 {
			t.Fatalf("turned on the same day: %d runs", n)
		}
	}
}

// A launch that fails is not recorded as checked: the next tick the same day launches the run.
func TestDiscoveryRetriesAFailedLaunch(t *testing.T) {
	d := newDiscEnv(t)
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(33*time.Hour))
	d.mail("ev_3", d.day.Add(34*time.Hour))
	if err := os.RemoveAll(d.runsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.runsDir, nil, 0o600); err != nil { // the run directory cannot be made
		t.Fatal(err)
	}
	d.now = d.day.Add(53 * time.Hour)
	if err := d.svc.TickQueue(bg); err == nil {
		t.Fatal("the launch failed, but the tick reports no error")
	}
	if n := len(d.runs()); n != 0 {
		t.Fatalf("failed launch: %d runs", n)
	}
	if err := os.Remove(d.runsDir); err != nil {
		t.Fatal(err)
	}
	d.tickAt(d.now.Add(time.Minute))
	if n := len(d.runs()); n != 1 {
		t.Fatalf("after the failed launch: %d runs", n)
	}
}

// window records a conversation.window from the source src, as the daily queue leaves it: level and run say whether the
// daily review's run claimed it.
func (d *discEnv) window(id, src, subject string, at time.Time, disposition domain.Disposition, level, run string) {
	d.exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
		occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition, queue_level, queue_run) VALUES (?, ?, ?, ?, 'r', ?, ?, '', 'SECRET-BODY', '', ?, '[]', '', 1, ?, ?, ?, ?)`,
		src, id, id, src, domain.ConversationWindow, subject, at.UnixNano(), at.UnixNano(), string(disposition), level, run)
}

// Interest discovery reads the external source events and the conversation windows the daily review has claimed in one
// window of 14 days (§9.3): the windows are listed (id, time, session title) next to a mail group and are not grouped,
// and the prompt carries no conversation text. Windows the pipeline ignored before queueing (an APA run's own session), still-unclaimed ones, the retired
// conversation.delta type and windows older than 14 days stay out.
func TestDiscoveryScansExternalAndConversationWindows(t *testing.T) {
	d := newDiscEnv(t)
	d.must(registry.CmdRegisterExec, map[string]any{"id": "src_chat", "type": "script", "source_type": "conversation", "command": "/bin/true", "schedule": "1h", "timeout": 30})
	d.mail("ev_1", d.day.Add(9*time.Hour))
	d.mail("ev_2", d.day.Add(20*time.Hour))
	d.mail("ev_3", d.day.Add(24*time.Hour+time.Hour))
	hours := []time.Duration{10 * time.Hour, 21 * time.Hour, 24*time.Hour + 2*time.Hour}
	for i, h := range hours {
		n := string(rune('1' + i))
		d.window("w"+n, "src_chat", "Rust async runtimes", d.day.Add(h), domain.DispositionPending, runner.LevelDaily, "run_daily") // claimed, held by the review
		d.window("o"+n, "src_chat", "Own run session", d.day.Add(h), domain.DispositionIgnored, "", "")                             // APA's own run, ignored before queueing
		d.window("q"+n, "src_chat", "Not yet claimed", d.day.Add(h), domain.DispositionPending, runner.LevelDaily, "")              // still waiting in the daily queue
		d.handled("d"+n, "src_chat", "conversation.delta", "", "Retired capture type", d.day.Add(h), domain.DispositionDigest)
		d.window("old"+n, "src_chat", "Fifteen days ago", d.day.Add(h-15*24*time.Hour), domain.DispositionAttached, runner.LevelDaily, "run_old")
	}
	d.tickAt(d.day.Add(24*time.Hour + 5*time.Hour))
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("one discovery run expected: %d", len(runs))
	}
	p := d.prompt(runs[0])
	for _, want := range []string{"src_mail/", "ev_1", "w1 |", "w2 |", "w3 |", "Rust async runtimes"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, p)
		}
	}
	for _, not := range []string{"src_chat/", "own run session", "not yet claimed", "retired capture type", "fifteen days ago", "o1", "q1", "d1", "old1", "SECRET-BODY"} {
		if strings.Contains(strings.ToLower(p), strings.ToLower(not)) {
			t.Fatalf("prompt carries %q:\n%s", not, p)
		}
	}
	// A window cited as evidence qualifies by itself: a conversation needs no recurrence line.
	if err := d.propose(discoveryRun, "Rust async runtimes", "w1"); err != nil {
		t.Fatalf("claimed windows as evidence: %v", err)
	}
	if r, _ := refusal(d.propose(discoveryRun, "Own session", "o1", "o2", "o3")); r != domain.ReasonEvidenceInsufficient {
		t.Fatalf("an APA run's own windows as evidence: %q", r)
	}
}

// A discovery run that proposed no interest ends silently: nothing goes to the main session. One that proposed a
// candidate reports like any batch (§9.3).
func TestDiscoveryRunWithoutProposalIsSilent(t *testing.T) {
	var notified []string
	for _, tc := range []struct {
		name    string
		propose bool
	}{{"nothing proposed", false}, {"candidate proposed", true}} {
		d := newDiscEnv(t)
		d.svc.o.Batch.Notify = func(_ context.Context, run domain.Run, summary string) error {
			notified = append(notified, run.Target)
			return nil
		}
		notified = nil
		d.mail("ev_1", d.day.Add(9*time.Hour))
		d.mail("ev_2", d.day.Add(20*time.Hour))
		d.mail("ev_3", d.day.Add(24*time.Hour+time.Hour))
		d.tickAt(d.day.Add(24*time.Hour + 5*time.Hour))
		runs := d.runs()
		if len(runs) != 1 {
			t.Fatalf("%s: %d runs", tc.name, len(runs))
		}
		d.exec(`UPDATE outcall_run SET state = 'running', started_at = enqueued_at WHERE id = ?`, runs[0].Run.ID)
		if tc.propose {
			if err := d.propose(discoveryRun, "Kids football club", "ev_1", "ev_2", "ev_3"); err != nil {
				t.Fatal(err)
			}
		}
		if err := d.st.Update(bg, func(tx *store.Tx) error { return proc.Settle(tx, runs[0].Run.ID, domain.RunSucceeded, nil, "", d.now) }); err != nil {
			t.Fatal(err)
		}
		var rec proc.Record
		if err := d.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, runs[0].Run.ID); return }); err != nil {
			t.Fatal(err)
		}
		d.svc.SettleBatch(bg, proc.Result{Run: rec.Run, Stdout: []byte("No interest proposed.")})
		if got := len(notified) == 1; got != tc.propose {
			t.Fatalf("%s: notified %v", tc.name, notified)
		}
	}
}

// Conversation windows need no recurrence line (§9.3, Decision 147): one window on one day starts the run, the prompt
// lists the windows of the last 14 days (id, time, session title, no text) and the existing interests with what may be
// done with them (renew an open one, revive one that expired within 14 days, nothing otherwise) and the time to renew
// to; a full set of slots still starts the run (renewals need no slot) and a later day without a new window starts none.
func TestDiscoveryListsWindowsAndRenewableInterests(t *testing.T) {
	d := newDiscEnv(t)
	d.must(registry.CmdRegisterExec, map[string]any{"id": "src_chat", "type": "script", "source_type": "conversation", "command": "/bin/true", "schedule": "1h", "timeout": 30})
	now := d.day.Add(24*time.Hour + 5*time.Hour)
	ago := func(days int) string {
		return now.Add(-time.Duration(days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	mk := func(title, phase, expires string) string {
		var r struct{ ID string }
		_ = json.Unmarshal(d.must("item.create", map[string]any{"kind": "interest", "phase": phase, "title": title,
			"spec": map[string]any{"focus": "ecosystem news", "expires_at": expires}}), &r)
		return r.ID
	}
	open := mk("Open topic", "open", now.Add(24*time.Hour).UTC().Format(time.RFC3339))
	recent := mk("Recently expired topic", "done", ago(3))
	old := mk("Long expired topic", "done", ago(30))
	d.window("w_old", "src_chat", "Fifteen days ago", d.day.Add(-15*24*time.Hour), domain.DispositionAttached, runner.LevelDaily, "run_old") // recorded first: seq follows recording time
	d.window("w1", "src_chat", "Agent ecosystem chat", d.day.Add(10*time.Hour), domain.DispositionPending, runner.LevelDaily, "run_daily")
	d.tickAt(now)
	runs := d.runs()
	if len(runs) != 1 {
		t.Fatalf("one window on one day starts a run: %d", len(runs))
	}
	p := d.prompt(runs[0])
	for _, want := range []string{"w1 | ", "Agent ecosystem chat",
		open + " | Open topic | phase=open | expires_at=" + now.Add(24*time.Hour).UTC().Format(time.RFC3339) + " | can=renew | focus=ecosystem news",
		recent + " | Recently expired topic | phase=done | expires_at=" + ago(3) + " | can=revive",
		old + " | Long expired topic | phase=done | expires_at=" + ago(30) + " | can=none",
		now.Add(items.InterestLife).UTC().Format(time.RFC3339)} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, p)
		}
	}
	for _, not := range []string{"Fifteen days ago", "SECRET-BODY"} {
		if strings.Contains(p, not) {
			t.Fatalf("prompt carries %q:\n%s", not, p)
		}
	}
	d.succeed(runs[0])

	// Nothing new since that run: the next day checks and starts none.
	d.tickAt(now.Add(24 * time.Hour))
	if got := len(d.runs()); got != 1 {
		t.Fatalf("no new window: %d runs", got)
	}
	// A new window starts the next one, with the slots full (2 candidates this week).
	for i, title := range []string{"Topic A", "Topic B"} {
		if err := d.propose(discoveryRun, title, "w1"); err != nil {
			t.Fatalf("candidate %d: %v", i, err)
		}
	}
	d.window("w2", "src_chat", "Another chat", now.Add(25*time.Hour), domain.DispositionPending, runner.LevelDaily, "run_daily")
	d.tickAt(now.Add(48 * time.Hour))
	if got := len(d.runs()); got != 2 {
		t.Fatalf("a new window with full slots still starts a run (renewals need no slot): %d runs", got)
	}
}

// recentWindows (§9.3, Decision 150) includes every qualifying window recorded since the last successful discovery run
// (even beyond discoveryWindows or with an older occurrence time), topped up with the newest earlier windows up to
// discoveryWindows; without a prior run it returns the newest discoveryWindows.
func TestRecentWindowsSinceLastAndTopUp(t *testing.T) {
	now := time.Date(2026, 12, 18, 5, 0, 0, 0, time.Local)
	last := now.Add(-24 * time.Hour)
	r := reading{srcs: map[string]domain.Source{"src_chat": {ID: "src_chat"}}}
	mk := func(id string, occurred, recorded time.Time) runner.HandledEvent {
		return runner.HandledEvent{ID: id, SourceID: "src_chat", Type: domain.ConversationWindow, OccurredAt: occurred, RecordedAt: recorded}
	}

	// First run (last is zero): capped at discoveryWindows, newest first.
	var firstEvs []runner.HandledEvent
	for i := range discoveryWindows + 30 {
		at := now.Add(-time.Duration(discoveryWindows+30-i) * time.Minute)
		firstEvs = append(firstEvs, mk(fmt.Sprintf("f_%03d", i), at, at))
	}
	got, fresh := recentWindows(firstEvs, r, now, time.Time{})
	if !fresh || len(got) != discoveryWindows || got[0].ID != fmt.Sprintf("f_%03d", discoveryWindows+29) || got[len(got)-1].ID != "f_030" {
		t.Fatalf("first run: fresh=%v len=%d first=%s last=%s", fresh, len(got), got[0].ID, got[len(got)-1].ID)
	}

	// Normal run: 70 new since last (including one delayed window with an older OccurredAt) + 200 earlier -> 200 total,
	// keeping all 70 new (including the delayed one) plus the newest 130 earlier, ordered newest first.
	var mixEvs []runner.HandledEvent
	for i := range 200 {
		at := last.Add(-time.Duration(200-i) * time.Minute)
		mixEvs = append(mixEvs, mk(fmt.Sprintf("e_%03d", i), at, at))
	}
	for i := range 69 {
		at := last.Add(time.Duration(i+1) * time.Minute)
		mixEvs = append(mixEvs, mk(fmt.Sprintf("n_%03d", i), at, at))
	}
	delayedAt := last.Add(-48 * time.Hour)
	mixEvs = append(mixEvs, mk("n_delayed", delayedAt, last.Add(2*time.Hour)))
	got, fresh = recentWindows(mixEvs, r, now, last)
	if !fresh || len(got) != discoveryWindows {
		t.Fatalf("mixed run: fresh=%v len=%d, want true/%d", fresh, len(got), discoveryWindows)
	}
	if got[0].ID != "n_068" || got[len(got)-1].ID != "n_delayed" {
		t.Fatalf("mixed run order: first=%s last=%s", got[0].ID, got[len(got)-1].ID)
	}
	for i := 1; i < len(got); i++ {
		if got[i].OccurredAt.After(got[i-1].OccurredAt) {
			t.Fatalf("not sorted newest first at %d: %s after %s", i, got[i].ID, got[i-1].ID)
		}
	}
	seenIDs := map[string]bool{}
	for _, e := range got {
		seenIDs[e.ID] = true
	}
	if !seenIDs["n_delayed"] || !seenIDs["e_070"] || seenIDs["e_069"] {
		t.Fatalf("top-up boundary wrong: delayed=%v e_070=%v e_069=%v", seenIDs["n_delayed"], seenIDs["e_070"], seenIDs["e_069"])
	}

	// Busy day: more than discoveryWindows new windows since last -> all new included, no earlier windows added.
	var busyEvs []runner.HandledEvent
	for i := range 30 {
		at := last.Add(-time.Duration(30-i) * time.Minute)
		busyEvs = append(busyEvs, mk(fmt.Sprintf("be_%03d", i), at, at))
	}
	for i := range discoveryWindows + 20 {
		at := last.Add(time.Duration(i+1) * time.Minute)
		busyEvs = append(busyEvs, mk(fmt.Sprintf("bn_%03d", i), at, at))
	}
	got, fresh = recentWindows(busyEvs, r, now, last)
	if !fresh || len(got) != discoveryWindows+20 || got[0].ID != fmt.Sprintf("bn_%03d", discoveryWindows+19) || got[len(got)-1].ID != "bn_000" {
		t.Fatalf("busy day: fresh=%v len=%d first=%s last=%s", fresh, len(got), got[0].ID, got[len(got)-1].ID)
	}

	// Quiet day: no windows recorded after last -> fresh is false, earlier windows still returned up to cap.
	got, fresh = recentWindows(busyEvs[:30], r, now, last)
	if fresh || len(got) != 30 {
		t.Fatalf("quiet day: fresh=%v len=%d, want false/30", fresh, len(got))
	}
}
