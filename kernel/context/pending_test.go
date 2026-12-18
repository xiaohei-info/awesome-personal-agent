package kcontext

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// agentCaller 是主会话里的 Agent（声明 h）：能否替办按它的权限卡判。
var agentCaller = command.Caller{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "dlg", Via: domain.ViaCLI, Harness: "h", Session: "main"},
	Level: authz.LevelDelegate, CredentialHarness: "h"}

func (e *env) sources(t *testing.T) Sources {
	t.Helper()
	if err := attention.RegisterRead(e.x, delivery.New(delivery.Options{})); err != nil && !strings.Contains(err.Error(), "already registered") {
		t.Fatal(err)
	}
	return Sources{Check: func(tx *store.Tx, cmd string, in json.RawMessage) error { return e.x.Allowed(tx, agentCaller, cmd, in) }}
}

func (e *env) card(t *testing.T, groups ...string) {
	t.Helper()
	e.policy(t, func(p *policy.Policy) {
		if p.AgentCards == nil {
			p.AgentCards = map[string]policy.Card{}
		}
		p.AgentCards["h"] = policy.Card{Groups: map[string]policy.GroupGrant{}, Tool: policy.PermRead}.With(groups...)
	})
}

func (e *env) policy(t *testing.T, f func(*policy.Policy)) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error { f(p); return nil })
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) reminder(t *testing.T, id, item string, entries []domain.DeliveryEntry) {
	t.Helper()
	if item == "" {
		item = "attention:test" // 不属于事项的提醒（合并摘要之类）用占位
	}
	d := domain.Delivery{ID: id, Item: item, Class: domain.DeliveryReminder, Route: delivery.RouteWeb, Version: 1,
		Content: domain.DeliveryContent{Title: "提醒 " + id, Entries: entries}}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := delivery.New(delivery.Options{}).Create(tx, d); return err }); err != nil {
		t.Fatal(err)
	}
}

func (e *env) asked(t *testing.T, title string, deadline *time.Time) string {
	t.Helper()
	id := e.item(t, map[string]any{"title": title, "deadline": deadline})
	e.do(t, owner, "decision.request", map[string]any{"id": id, "ask": map[string]any{"question": "怎么办？",
		"options": []map[string]any{{"id": "A", "label": "a"}, {"id": "B", "label": "b"}}}})
	return id
}

func rowKeys(r Result) []string {
	if r.Pending == nil {
		return nil
	}
	var out []string
	for _, p := range r.Pending.Rows {
		out = append(out, p.Key)
	}
	return out
}

func rowOf(r Result, key string) (Pending, bool) {
	if r.Pending != nil {
		for _, p := range r.Pending.Rows {
			if p.Key == key {
				return p, true
			}
		}
	}
	return Pending{}, false
}

// 等你处理（§11.6）：建议、问题、未读提醒卡（带条目状态）都进本人在场的会话；第一轮全带，之后只带变化，
// 离开清单的给一行"已不再等你"；后台运行的读取不给、不记。
func TestPendingKindsAndOnlyChanges(t *testing.T) {
	e := setup(t)
	src := e.sources(t)
	prop := e.item(t, map[string]any{"title": "看看这个", "phase": "proposed"})
	q := e.asked(t, "选方案", nil)
	sub := e.item(t, map[string]any{"title": "条目里的建议", "phase": "proposed"})
	e.reminder(t, "dlv_r", "", []domain.DeliveryEntry{{Kind: domain.EntryDecide, Item: sub, Title: "条目里的建议", State: domain.EntryPending}})

	r := e.build(t, Request{Session: "main", Pending: src})
	for _, k := range []string{"proposal:" + prop, "question:" + q, "reminder:dlv_r"} {
		if _, ok := rowOf(r, k); !ok {
			t.Fatalf("lacks %s: %v", k, rowKeys(r))
		}
	}
	out := r.Inject()
	for _, want := range []string{"## 等你处理（" + strings.TrimSpace(r.Pending.render()[len("## 等你处理（"):strings.Index(r.Pending.render(), "）\n")]),
		"- question:" + q + " | 选方案 | 截止 无 | 问题，要你回答 |", "  条目：要你定 " + sub + " 条目里的建议（还没处理）", "| 没提过"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}
	if r := e.build(t, Request{Session: "main", Pending: src}); r.Pending != nil || r.Inject() != "" {
		t.Fatalf("nothing changed, nothing injected: %+v %q", r.Pending, r.Inject())
	}
	e.do(t, owner, "proposal.dismiss", map[string]any{"id": prop})
	e.do(t, owner, "item.update", map[string]any{"id": q, "title": "选方案（改）"})
	r = e.build(t, Request{Session: "main", Pending: src})
	if got := rowKeys(r); len(got) != 1 || got[0] != "question:"+q || len(r.Pending.Gone) != 1 || r.Pending.Gone[0].Key != "proposal:"+prop {
		t.Fatalf("only the changed row and the gone one: %v %+v", got, r.Pending.Gone)
	}
	if !strings.Contains(r.Inject(), "- 已不再等你：proposal:"+prop+" 看看这个") {
		t.Fatalf("gone line missing:\n%s", r.Inject())
	}
	// 新会话（或压缩后的新游标）从头带全；后台运行的读取没有这一组。
	if r := e.build(t, Request{Session: "other", Pending: src}); len(rowKeys(r)) != 3 {
		t.Fatalf("a new session gets all: %v", rowKeys(r))
	}
	if r := e.build(t, Request{Session: "run-session", Reader: Reader{Unattended: true}, Pending: src}); r.Pending != nil {
		t.Fatalf("a background run gets no pending: %+v", r.Pending)
	}
}

// 能否替办与真去执行处理命令同一份判定：卡上开了组可替办；没开为 tier_closed 并带组名；"Agent 替你答了"只限本人。
func TestPendingProxyFollowsTheCard(t *testing.T) {
	e := setup(t)
	src := e.sources(t)
	prop := e.item(t, map[string]any{"title": "建议", "phase": "proposed"})
	e.reminder(t, "dlv_r", "", nil)
	e.reminder(t, delivery.AgentAnswerPrefix+"x", "", nil)
	e.card(t, policy.GroupView, policy.GroupSourceEvents)
	r := e.build(t, Request{Session: "main", Pending: src})
	if p, _ := rowOf(r, "proposal:"+prop); p.Proxy.OK || p.Proxy.Reason != "tier_closed" || p.Proxy.Group != policy.GroupDecide {
		t.Fatalf("decide closed: %+v", p.Proxy)
	}
	if p, _ := rowOf(r, "reminder:dlv_r"); !p.Proxy.OK || p.Why != WhyReminder {
		t.Fatalf("reminder with source events open: %+v", p)
	}
	if p, _ := rowOf(r, "reminder:"+delivery.AgentAnswerPrefix+"x"); p.Proxy.OK || p.Proxy.Reason != "hard_line" || p.Why != WhyAgentAnswered {
		t.Fatalf("agent answered stays with the owner: %+v", p)
	}
	if out := r.Inject(); !strings.Contains(out, "不能替办：权限卡没开 decide") || !strings.Contains(out, "只限本人，不能替办") {
		t.Fatalf("proxy text:\n%s", out)
	}
	e.card(t, policy.GroupView, policy.GroupSourceEvents, policy.GroupDecide)
	r = e.build(t, Request{Session: "main", Pending: src}) // 能否替办变了就是变化，重新带上
	if p, ok := rowOf(r, "proposal:"+prop); !ok || !p.Proxy.OK {
		t.Fatalf("decide open: %+v", p)
	}
}

// 提醒节奏：apa pending told 之后不再标"没提过"；状态变了标"提过之后有变化"；进入临近截止的时间窗再提一次；
// 过了再提间隔标"可再提一次"。时间窗与间隔取设置 › 给 Agent 的说明。
func TestPendingMentionPacing(t *testing.T) {
	e := setup(t)
	src := e.sources(t)
	soon := time.Now().Add(3 * time.Hour)
	q := e.asked(t, "快到期", &soon)
	far := e.item(t, map[string]any{"title": "不急", "phase": "proposed"})
	e.build(t, Request{Session: "main", Pending: src})
	tell := func(keys ...string) {
		t.Helper()
		if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := Told(tx, "main~123", keys, src); return err }); err != nil {
			t.Fatal(err)
		}
	}
	ago := func(key string, d time.Duration) {
		t.Helper()
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE context_told SET at = ? WHERE key = ?`, time.Now().Add(-d).UnixNano(), key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	mention := func(key string) string {
		t.Helper()
		var ps []Pending
		if err := e.st.View(bg, func(tx *store.Tx) (err error) {
			_, pol, err := policy.Current(tx)
			if err == nil {
				ps, err = PendingList(tx, "main", pol, src)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.Key == key {
				return p.Mention
			}
		}
		t.Fatalf("no %s", key)
		return ""
	}
	tell("question:"+q, "proposal:"+far) // 插件换过的游标后缀不影响：按对话记
	if m := mention("proposal:" + far); m != "" {
		t.Fatalf("told: %q", m)
	}
	ago("question:"+q, 22*time.Hour) // 截止前 3 小时，上次提是在进入 24 小时窗口之前
	if m := mention("question:" + q); m != MentionDue {
		t.Fatalf("due soon: %q", m)
	}
	e.policy(t, func(p *policy.Policy) { p.Injection.DueWindowHours = 2 }) // 窗口缩到 2 小时：还没进窗口
	if m := mention("question:" + q); m != "" {
		t.Fatalf("outside a 2h window: %q", m)
	}
	ago("proposal:"+far, 25*time.Hour)
	if m := mention("proposal:" + far); m != MentionAgain {
		t.Fatalf("past the default 24h repeat: %q", m)
	}
	e.policy(t, func(p *policy.Policy) { p.Injection.RepeatHours = 48 })
	if m := mention("proposal:" + far); m != "" {
		t.Fatalf("within a 48h repeat: %q", m)
	}
	e.do(t, owner, "item.update", map[string]any{"id": far, "title": "不急（改）"})
	if m := mention("proposal:" + far); m != MentionChanged {
		t.Fatalf("changed after told: %q", m)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := Told(tx, "main", []string{"proposal:nope"}, src); return err }); err == nil {
		t.Fatal("an unknown key must be refused")
	}
}

// 待验收（review）与等你决定同属"要你处理"：进"等你处理"一组；Agent 替本人验收属"替我拍板"，卡上没开为 tier_closed。
func TestPendingIncludesReview(t *testing.T) {
	e := setup(t)
	src := e.sources(t)
	id := e.item(t, map[string]any{"title": "上线了等验收"})
	e.do(t, owner, "item.transition", map[string]any{"id": id, "to": "review", "reason": "已上线"})
	e.card(t, policy.GroupView, policy.GroupOrganize)
	r := e.build(t, Request{Session: "main", Pending: src})
	p, ok := rowOf(r, PendingReview+":"+id)
	if !ok || p.Why != WhyReview || p.Proxy.OK || p.Proxy.Reason != "tier_closed" || p.Proxy.Group != policy.GroupDecide {
		t.Fatalf("review row: %+v %v", p, ok)
	}
	if out := r.Inject(); !strings.Contains(out, "待验收，做完了等你验收 | 不能替办：权限卡没开 decide") {
		t.Fatalf("inject:\n%s", out)
	}
	e.card(t, policy.GroupView, policy.GroupOrganize, policy.GroupDecide)
	r = e.build(t, Request{Session: "main", Pending: src})
	if p, _ := rowOf(r, PendingReview+":"+id); !p.Proxy.OK || !strings.Contains(r.Inject(), "可替办：apa item transition "+id+" --to done") {
		t.Fatalf("decide open: %+v\n%s", p.Proxy, r.Inject())
	}
}

// A plan unit is its flow's, not a change for the session to read: an incremental read leaves units out of Items,
// and a unit waiting on the owner still reaches the session as a pending question (§7.1).
func TestDeltaLeavesPlanUnitsOutButKeepsTheirQuestions(t *testing.T) {
	e := setup(t)
	src := e.sources(t)
	flow := e.item(t, map[string]any{"title": "flow"})
	e.build(t, Request{Session: "main", Pending: src})
	unit := func(phase domain.Phase) string {
		var id string
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			it := domain.Item{Kind: domain.KindFlowUnit, Phase: phase, Title: "u"}
			if phase == domain.PhaseNeedsInput {
				it.Ask = &domain.Ask{AskInput: domain.AskInput{Question: "q?", FreeText: true}}
			}
			it, snap, err := items.Create(tx, it, flow, time.Now())
			if err != nil {
				return err
			}
			id = it.ID
			_, err = eventlog.Append(tx, domain.Event{Type: domain.EvItemCreated, Object: id, Actor: owner.Actor, Payload: snap, At: time.Now()})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	open, asking := unit(domain.PhaseOpen), unit(domain.PhaseNeedsInput)
	r := e.build(t, Request{Session: "main", Pending: src})
	if got := ids(r); slices.Contains(got, open) || slices.Contains(got, asking) {
		t.Errorf("delta carries plan units: %v", got)
	}
	if _, ok := rowOf(r, "question:"+asking); !ok {
		t.Errorf("the asking unit is not pending: %v", rowKeys(r))
	}
}
