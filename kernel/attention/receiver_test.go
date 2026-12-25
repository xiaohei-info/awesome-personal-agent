package attention

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Which conversation gets a wake notice (§7.4): originating conversation > the project's notify session > the main one.

// notifyProject creates a project whose notices go to session ("" leaves it unset).
func (e *env) notifyProject(name, session string) string {
	e.t.Helper()
	id := e.project(name)
	if session != "" {
		e.do(owner, "project.notify_session.set", map[string]any{"id": id, "session": session})
	}
	return id
}

func (e *env) source(id, project string) {
	e.t.Helper()
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_registry_source (id, name, type, source_type, command, schedule, timeout, credentials_path, dedupe_domain,
			default_project, config, cursor, enabled, stats) VALUES (?, ?, 'script', '', 'x', '1h', 1, '', '', ?, '', '', 1, '{}')`, id, id, project)
		return err
	})
}

// everyRow sends the given rows to the main Agent only, with the given session choice.
func (e *env) everyRow(session string, rows ...string) {
	e.t.Helper()
	e.policy(func(p *policy.Policy) {
		m := policy.FactoryDelivery()
		for _, r := range rows {
			m.Rows[r] = policy.Target{Agent: policy.AgentMain, User: policy.UserOff, Session: session}
		}
		p.Disturb.Delivery = &m
	})
}

// sessions are the conversations of the wake deliveries claimable now, in order.
func (e *env) sessions() []string {
	out := []string{}
	for _, d := range e.wakes() {
		out = append(out, d.OriginSession)
	}
	return out
}

func (e *env) wantSessions(what string, want ...string) {
	e.t.Helper()
	if got := e.sessions(); !slices.Equal(got, want) {
		e.t.Fatalf("%s: sessions %q, want %q", what, got, want)
	}
}

func TestReceiverPrecedence(t *testing.T) {
	e := setup(t)
	e.mainSession()
	e.everyRow("", policy.RowDecision)
	trade, plain := e.notifyProject("trade", "th_trader"), e.notifyProject("plain", "")

	created := func(project string, actor domain.Actor) string {
		id := e.item(map[string]any{"project": project})
		e.update(func(tx *store.Tx) error {
			_, err := eventlog.Append(tx, domain.Event{Type: domain.EvDelegationCreated, Object: id, Actor: actor, Basis: &domain.Basis{Agent: "hx"}, Payload: []byte(`{}`), At: e.now})
			return err
		})
		return id
	}
	from := func(session string, assumed bool) domain.Actor {
		return domain.Actor{Type: domain.ActorAgent, Principal: "hx", Via: domain.ViaCLI, Session: session, SessionAssumed: assumed}
	}

	e.ask(created(plain, from("th_a", false)), nil)
	e.wantSessions("no notify session, category on the main conversation", "")
	e.ask(created(trade, from("th_a", false)), nil)
	e.wantSessions("notify session, category on the main conversation", "th_trader")

	e.everyRow(policy.SessionOrigin, policy.RowDecision)
	e.ask(created(trade, from("th_a", false)), nil)
	e.wantSessions("a named originating conversation wins", "th_a")
	e.ask(created(trade, from("th_main", false)), nil)
	e.wantSessions("the main conversation wins too when it named itself", "th_main")
	e.ask(created(trade, from("th_main", true)), nil)
	e.wantSessions("an assumed main session does not beat the notify session", "th_trader")
	e.ask(created(plain, from("th_main", true)), nil)
	e.wantSessions("without a notify session an assumed one is used as before", "th_main")

	e.do(owner, "project.notify_session.set", map[string]any{"id": trade, "session": ""})
	e.everyRow("", policy.RowDecision)
	e.ask(created(trade, from("th_a", false)), nil)
	e.wantSessions("cleared", "")
}

// Notices without an item go by the source's default project; an urgent proposal goes by its own project.
func TestSourceNoticesFollowTheDefaultProject(t *testing.T) {
	e := setup(t)
	e.mainSession()
	e.everyRow("", policy.RowSourceAlert, policy.RowSourceFailing)
	trade, plain := e.notifyProject("trade", "th_trader"), e.notifyProject("plain", "")
	e.source("src_trade", trade)
	e.source("src_none", "")

	e.alert("sev_1", "src_trade")
	e.wantSessions("alert", "th_trader")
	e.alert("sev_2", "src_none")
	e.wantSessions("alert of a source without a default project", "")
	proposal := e.item(map[string]any{"project": plain, "phase": "proposed"})
	e.update(func(tx *store.Tx) error {
		return e.a.Urgent(tx, domain.DeliveryOrigin{SourceEvent: "sev_3", Rule: "r", Source: "src_trade", Item: proposal}, domain.DeliveryContent{Title: "urgent"})
	})
	e.wantSessions("urgent proposal in another project", "")
	e.update(func(tx *store.Tx) error {
		return e.a.Notify(tx, Notice{ID: "push:source:src_trade:1:fail", Item: "src_trade", Class: domain.DeliveryHealth, Content: domain.DeliveryContent{Title: "failing"}})
	})
	e.wantSessions("failing source", "th_trader")
}

func TestMergedNoticesSplitByReceiver(t *testing.T) {
	e := setup(t)
	e.mainSession()
	e.everyRow("", policy.RowOverdue)
	a, b, plain := e.notifyProject("a", "th_trader"), e.notifyProject("b", "th_trader"), e.notifyProject("plain", "")
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 60 })
	for i, project := range []string{a, b, plain, plain} {
		e.item(map[string]any{"title": "t" + string(rune('0'+i)), "project": project, "priority": "low", "deadline": e.now.Add(time.Second)})
	}
	e.advance(31 * time.Second)
	e.advance(61 * time.Second)
	got := map[string]string{}
	for _, d := range e.wakes() {
		if d.Item != DigestItem {
			t.Fatalf("want digests only: %+v", d)
		}
		got[d.OriginSession] += d.Content.Summary
	}
	trader, main := got["th_trader"], got[""]
	if len(got) != 2 || !strings.Contains(trader, "t0") || !strings.Contains(trader, "t1") || strings.Contains(trader, "t2") ||
		!strings.Contains(main, "t2") || !strings.Contains(main, "t3") || strings.Contains(main, "t0") {
		t.Fatalf("digests: %+v", got)
	}
}

// On-time reminders: one combined message per receiving conversation, each counting toward the daily message limit.
func TestScheduledRemindersSplitByReceiver(t *testing.T) {
	e := setup(t)
	e.mainSession()
	trade := e.notifyProject("trade", "th_trader")
	e.at(local("2026-11-23", "08:00"))
	e.item(map[string]any{"title": "one", "planned_for": "2026-11-23", "project": trade})
	e.item(map[string]any{"title": "two", "planned_for": "2026-11-23"})
	e.enable(func(s *policy.Proactive) { s.MaxBatches = 2 })
	e.to(local("2026-11-23", "09:00"))
	got := e.sessions()
	slices.Sort(got)
	if !slices.Equal(got, []string{"", "th_trader"}) {
		t.Fatalf("sessions %q", got)
	}

	e.item(map[string]any{"title": "three", "daily_at": "10:00", "project": trade})
	e.to(local("2026-11-23", "10:00"))
	none(t, e.wakes(), "over the daily message limit")
	e.to(local("2026-11-24", "09:00"))
	e.wantSessions("held to the next workday", "th_trader")
}

// The stale reminder lists items of every project in one text and hangs on whichever sorts first: that item decides nothing.
func TestStaleReminderGoesToTheMainConversation(t *testing.T) {
	e := setup(t)
	e.mainSession()
	trade := e.item(map[string]any{"title": "one", "project": e.notifyProject("trade", "th_trader")})
	e.item(map[string]any{"title": "two", "project": e.notifyProject("plain", "")})
	for _, session := range []string{"", policy.SessionOrigin} {
		e.everyRow(session, policy.RowStale)
		e.update(func(tx *store.Tx) error {
			anchor, err := items.Get(tx, trade)
			if err != nil {
				return err
			}
			return e.a.RemindGroup(tx, anchor, "stale:"+session, "2 items", "one, two", "/today#stale")
		})
		e.wantSessions("stale items of two projects, session "+session, "")
	}
}

func TestBatchResultNeedsTheWholeBatchInOneSession(t *testing.T) {
	e := setup(t)
	e.mainSession()
	e.source("src_a", e.notifyProject("a", "th_trader"))
	e.source("src_b", e.notifyProject("b", "th_trader"))
	e.source("src_c", e.notifyProject("c", "th_other"))
	e.source("src_none", "")
	inPlain := e.item(map[string]any{"project": e.notifyProject("plain", "")})

	result := func(run string, evs ...[2]string) {
		e.t.Helper()
		e.update(func(tx *store.Tx) error {
			for i, ev := range evs {
				id := run + "_" + string(rune('0'+i))
				if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link, occurred_at,
					correlation_keys, sender, sender_verified, item, queue_state, queue_run) VALUES ('d', ?, ?, ?, '', 'x', '', '', '', '', 0, '[]', '', 0, ?, 'done', ?)`,
					id, id, ev[0], ev[1], run); err != nil {
					return err
				}
			}
			return e.a.SourceResult(tx, run, "handled", nil)
		})
	}
	result("run_same", [2]string{"src_a"}, [2]string{"src_b"})
	e.wantSessions("two projects, one conversation", "th_trader")
	result("run_two", [2]string{"src_a"}, [2]string{"src_c"})
	e.wantSessions("two conversations", "")
	result("run_mixed", [2]string{"src_a"}, [2]string{"src_none"})
	e.wantSessions("one event belongs to the main conversation", "")
	result("run_item", [2]string{"src_a"}, [2]string{"src_b", inPlain})
	e.wantSessions("an event's item decides over its source", "")
}
