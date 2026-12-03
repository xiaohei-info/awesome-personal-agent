package attention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	builtin "github.com/xiaohei-info/awesome-personal-agent/packs"
	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/modelstub"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/channel"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var (
	bg = context.Background()
	t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	owner  = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	worker = command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "wrk", Via: domain.ViaCLI, OnBehalfOf: "owner"}, Level: authz.LevelWorker}
)

type env struct {
	t   *testing.T
	st  *store.Store
	x   *command.Executor
	q   *delivery.Queue
	a   *Attention
	clk *clock.Clock
	now time.Time
}

// useClockNow 为真时 setup 不注入 Now（测试时钟构建的测试用）。
var useClockNow bool

// setup 搭好触达；给了 drafter 时决策投递先经它起草卡片文案与阈值判定。
func setup(t *testing.T, drafter ...Drafter) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, items.Module, delivery.Module, kcontext.Module, materials.Module, proc.Module, registry.Module, direct.Module, background.Module, channel.Module, Module, executors.Module, delegation.Module, instances.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, now: t0}
	now := func() time.Time { return e.now }
	if useClockNow {
		now = nil // 不注入：各组件取 kernel/clock 的默认时钟
	}
	e.x = command.New(st, now)
	if err := items.Register(e.x, items.NewKinds()); err != nil {
		t.Fatal(err)
	}
	if err := decisions.Register(e.x); err != nil {
		t.Fatal(err)
	}
	if err := projects.Register(e.x); err != nil {
		t.Fatal(err)
	}
	e.q = delivery.New(delivery.Options{Now: now, UnclaimedAfter: 5 * time.Minute, Lease: 24 * time.Hour})
	e.a = New(Options{Queue: e.q, Now: now})
	if len(drafter) > 0 {
		e.a = New(Options{Queue: e.q, Now: now, Drafter: drafter[0]})
	}
	e.a.Attach(e.x, st, func(err error) { t.Errorf("attention: %v", err) })
	e.clk, err = clock.New(st, func(tx *store.Tx, c clock.Command) error {
		switch {
		case e.a.Owns(c):
			return e.a.HandleTimer(tx, c)
		case decisions.Owns(c):
			return decisions.HandleTimer(tx, c)
		}
		return items.HandleTimer(tx, c)
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	e.update(e.a.Start)
	return e
}

func (e *env) update(fn func(*store.Tx) error) {
	e.t.Helper()
	if err := e.st.Update(bg, fn); err != nil {
		e.t.Fatal(err)
	}
}

// advance 把时间拨到 d 之后并跑一次时钟扫描（含触达的周期 Timer）。
func (e *env) advance(d time.Duration) {
	e.t.Helper()
	e.now = e.now.Add(d)
	if _, err := e.clk.Tick(bg); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) policy(f func(*policy.Policy)) {
	e.t.Helper()
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error { f(p); return nil })
		return err
	})
}

func (e *env) do(id command.Identity, cmd string, in any) json.RawMessage {
	e.t.Helper()
	b, _ := json.Marshal(in)
	r, err := e.x.Do(bg, command.Request{Identity: id, Command: cmd, Input: b, Owner: "owner"})
	if err != nil {
		e.t.Fatalf("%s: %v", cmd, err)
	}
	return r.Value
}

func (e *env) item(extra map[string]any) string {
	e.t.Helper()
	in := map[string]any{"title": "t", "kind": "task", "phase": "open", "assignee": "wrk"}
	for k, v := range extra {
		in[k] = v
	}
	var out struct{ ID string }
	_ = json.Unmarshal(e.do(owner, "item.create", in), &out)
	return out.ID
}

func (e *env) ask(item string, extra map[string]any) {
	e.t.Helper()
	a := map[string]any{"question": "ship it?", "options": []map[string]any{{"id": "A", "label": "yes"}, {"id": "B", "label": "no"}}}
	for k, v := range extra {
		a[k] = v
	}
	e.do(worker, "decision.request", map[string]any{"id": item, "ask": a})
}

// asked 建事项并提交决策请求。
func (e *env) asked(extra map[string]any) string {
	e.t.Helper()
	id := e.item(nil)
	e.ask(id, extra)
	return id
}

func (e *env) claim(route string) (d *domain.Delivery) {
	e.t.Helper()
	e.update(func(tx *store.Tx) (err error) { d, err = e.q.Claim(tx, route); return })
	return
}

func (e *env) unread() (ds []domain.Delivery) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { ds, err = e.q.Unread(tx); return }); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) injectable() (ds []domain.Delivery) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { ds, err = e.q.Injectable(tx); return }); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) get(id string) (d domain.Delivery) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { d, err = e.q.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) phase(id string) domain.Phase {
	var it domain.Item
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { it, err = items.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return it.Phase
}

// route 把默认打扰策略的 decision / reminder 都指向渠道 chan，便于用 claim 观察。
func (e *env) toChannel() {
	e.policy(func(p *policy.Policy) {
		p.Disturb.Routes["decision"], p.Disturb.Routes["reminder"] = "chan", "chan"
	})
}

func quiet(from, to time.Time) func(*policy.Policy) {
	return func(p *policy.Policy) {
		p.Disturb.Quiet = &policy.Quiet{Start: from.Format("15:04"), End: to.Format("15:04")}
	}
}

// ---- ACT-DLV-02 ----

func TestQuietHoursHoldDeliveryUntilClockReleasesIt(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(2*time.Minute)))
	e.asked(nil)

	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("delivered during quiet hours: %+v", d)
	}
	e.advance(time.Minute)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatal("delivered before quiet hours ended")
	}
	e.advance(90 * time.Second)
	d := e.claim("channel:chan")
	if d == nil || d.Class != domain.DeliveryDecision || d.Content.Title == "" || len(d.Content.Options) != 2 {
		t.Fatalf("quiet end did not release the decision: %+v", d)
	}
}

// ---- ACT-DLV-03 ----

func TestNearDeadlineDecisionIgnoresQuietOnlyWhenExempted(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(time.Hour)))
	soon := e.now.Add(10 * time.Minute)

	e.asked(map[string]any{"deadline": soon})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("default must be quiet-first, got %+v", d)
	}

	e.policy(func(p *policy.Policy) { p.Disturb.QuietExempt = true })
	second := e.asked(map[string]any{"deadline": soon})
	d := e.claim("channel:chan")
	if d == nil || d.Item != second {
		t.Fatalf("exempt near-deadline decision not delivered: %+v", d)
	}
	// 截止远的决策即使开启豁免也要静默
	e.asked(map[string]any{"deadline": e.now.Add(5 * time.Hour)})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("far deadline bypassed quiet: %+v", d)
	}
}

func TestQuietHoursHoldOnlyTheChannelLayer(t *testing.T) {
	e := setup(t)
	e.matrix(map[string]policy.Target{policy.RowDecision: {Agent: policy.AgentNextChat, User: policy.UserDefault}})
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(time.Hour)))
	id := e.asked(nil)
	base := fmt.Sprintf("decision:%s:%d", id, e.version(id))
	if got := e.drain("channel:chan"); len(got) != 0 {
		t.Fatalf("channel during quiet hours = %+v", got)
	}
	if got := e.injectable(); len(got) != 1 || got[0].ID != base+AgentSuffix {
		t.Fatalf("agent layer during quiet hours = %+v", got)
	}
	e.advance(61 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 1 || got[0].ID != base {
		t.Fatalf("channel after quiet hours = %+v", got)
	}
	if got := e.injectable(); len(got) != 1 || got[0].ID != base+AgentSuffix {
		t.Fatalf("agent layer repeated or lost = %+v", got)
	}
}

func TestQuietHoursDoNotRepeatAgentLayersInMergedReminder(t *testing.T) {
	e := setup(t)
	e.matrix(map[string]policy.Target{policy.RowOverdue: {Agent: policy.AgentNextChat, User: policy.UserDefault}})
	e.policy(func(p *policy.Policy) {
		p.Disturb.Quiet = &policy.Quiet{Start: e.now.Add(-time.Hour).Format("15:04"), End: e.now.Add(time.Minute).Format("15:04")}
		p.Disturb.MergeWindowSec = 60
	})
	for i := 0; i < 2; i++ {
		id := e.item(map[string]any{"priority": "low"})
		it := e.getItem(id)
		e.update(func(tx *store.Tx) error {
			return e.a.Remind(tx, it, "due", e.now.Add(-time.Minute), "截止已过：事项", "还没完成")
		})
	}
	if got := e.injectable(); len(got) != 2 {
		t.Fatalf("agent layers during quiet hours = %+v", got)
	}
	e.advance(2 * time.Minute)
	if got := e.drain("channel:chan"); len(got) != 1 || !strings.HasPrefix(got[0].ID, "digest:") {
		t.Fatalf("channel digest after quiet hours = %+v", got)
	}
	if got := e.injectable(); len(got) != 2 {
		t.Fatalf("agent layers repeated or lost = %+v", got)
	}
}

func TestQuietHoursLeaveWebUnreadImmediate(t *testing.T) {
	e := setup(t)
	e.matrix(map[string]policy.Target{policy.RowDecision: {Agent: policy.AgentOff, User: policy.UserOff}})
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(time.Hour)))
	id := e.asked(nil)
	if got := e.unread(); len(got) != 1 || got[0].Item != id {
		t.Fatalf("Web unread during quiet hours = %+v", got)
	}
}

// ---- ACT-DLV-04 ----

func TestLowPriorityRemindersMergeButDecisionsDoNot(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 120 })
	for i := 0; i < 3; i++ {
		e.item(map[string]any{"priority": "low", "deadline": e.now.Add(time.Duration(i+1) * 10 * time.Second)})
	}
	e.asked(nil)
	e.advance(30 * time.Second) // 三个截止都到了，产生三条低优先级提醒

	d := e.claim("channel:chan")
	if d == nil || d.Class != domain.DeliveryDecision {
		t.Fatalf("the decision must go out alone and immediately: %+v", d)
	}
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("reminders sent before the merge window ended: %+v", d)
	}
	e.advance(2 * time.Minute)
	d = e.claim("channel:chan")
	if d == nil || d.Class != domain.DeliveryReminder {
		t.Fatalf("no merged digest after window: %+v", d)
	}
	if !strings.Contains(d.Content.Title, "3") {
		t.Errorf("digest should say how many it merged: %q", d.Content.Title)
	}
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("reminders were not merged into one: %+v", d)
	}
}

func TestSingleReminderInWindowIsNotWrappedInADigest(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 60 })
	id := e.item(map[string]any{"title": "pay rent", "priority": "low", "deadline": e.now.Add(10 * time.Second)})
	e.advance(20 * time.Second)
	e.advance(2 * time.Minute)
	d := e.claim("channel:chan")
	if d == nil || d.Item != id || !strings.Contains(d.Content.Title, "pay rent") {
		t.Fatalf("lone reminder should go out as itself: %+v", d)
	}
}

// ---- ACT-DLV-05 ----

func TestPriorityDecidesRoute(t *testing.T) {
	e := setup(t)
	e.policy(func(p *policy.Policy) {
		p.Disturb.Routes["reminder:high"] = "chan"
		p.Disturb.Routes["reminder:low"] = "inject"
		p.Disturb.MergeWindowSec = 0
	})
	hi := e.item(map[string]any{"priority": "high", "deadline": e.now.Add(10 * time.Second)})
	lo := e.item(map[string]any{"priority": "low", "deadline": e.now.Add(10 * time.Second)})
	e.advance(20 * time.Second)

	d := e.claim("channel:chan")
	if d == nil || d.Item != hi {
		t.Fatalf("high priority must reach the channel: %+v", d)
	}
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("low priority leaked to the channel: %+v", d)
	}
	inj := e.injectable()
	if len(inj) != 1 || inj[0].Item != lo {
		t.Fatalf("low priority must be injectable: %+v", inj)
	}
	// 同一条投递经 apa context --format inject 带出，且只记注入、不算送达
	var ctxRes kcontext.Result
	e.update(func(tx *store.Tx) (err error) {
		ctxRes, err = kcontext.Build(tx, kcontext.Request{Session: "s1"})
		return
	})
	if len(ctxRes.Deliveries) != 1 || ctxRes.Deliveries[0].Item != lo || !strings.Contains(ctxRes.Inject(), "截止已过") {
		t.Fatalf("apa context did not carry the injected reminder: %+v", ctxRes.Deliveries)
	}
	if got := e.get(inj[0].ID); got.State == domain.DeliveryAcknowledged || len(got.Injections) != 1 {
		t.Fatalf("injection must not acknowledge: %+v", got)
	}
}

func TestWebRouteGoesStraightToUnread(t *testing.T) {
	e := setup(t) // 默认 health/wake 之外 decision 走 inject；改成 web
	e.policy(func(p *policy.Policy) { p.Disturb.Routes["decision"] = "web" })
	id := e.asked(nil)
	if u := e.unread(); len(u) != 1 || u[0].Item != id {
		t.Fatalf("web route should be unread at once: %+v", u)
	}
}

// ---- ACT-DLV-06 ----

func TestUnclaimedChannelFallsBackToWebUnread(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.asked(nil)
	if len(e.unread()) != 0 {
		t.Fatal("fresh delivery is not unread yet")
	}
	e.advance(10 * time.Minute) // 超过 UnclaimedAfter，时钟扫描时清扫
	u := e.unread()
	if len(u) != 1 || u[0].Item != id || u[0].State != domain.DeliveryFallbackWeb {
		t.Fatalf("expected one fallback_web delivery, got %+v", u)
	}
}

// ---- ACT-DLV-07 ----

// 本人直接回答的那条投递记 acknowledged（不是 superseded），且不再可领。
func TestAnsweringAcknowledgesAnsweredDelivery(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.asked(nil)
	e.do(owner, "decision.answer", map[string]any{"id": id, "choice": "A"})

	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("stale delivery still claimable: %+v", d)
	}
	if got := e.get("decision:" + id + ":" + versionOf(e, id, -1)); got.State != domain.DeliveryAcknowledged {
		t.Fatalf("answered delivery state = %s", got.State)
	}
}

// versionOf 返回事项当前版本减 back（回答前的版本），用来推导旧投递 id。
func versionOf(e *env, id string, back int) string {
	e.t.Helper()
	var v int64
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { v, err = command.Version(tx, id); return })
	return itoa(v + int64(back))
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestEditingPendingDecisionReissuesAtNewVersion(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.asked(nil)
	e.do(owner, "item.update", map[string]any{"id": id, "title": "renamed"})
	d := e.claim("channel:chan")
	if d == nil || d.Item != id {
		t.Fatalf("no current-version delivery: %+v", d)
	}
	if d2 := e.claim("channel:chan"); d2 != nil {
		t.Fatalf("old version must be superseded, got a second claim: %+v", d2)
	}
}

// ---- 不变量 ----

func TestProposedItemsProduceNoDeliveries(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.item(map[string]any{"phase": "proposed", "deadline": e.now.Add(10 * time.Second)})
	e.advance(time.Minute)
	if d := e.claim("channel:chan"); d != nil || len(e.injectable()) != 0 || len(e.unread()) != 0 {
		t.Fatalf("proposed %s produced a delivery", id)
	}
}

// ---- ACT-TMO-02 / ACT-LIF-06 ----

func TestUnansweredDecisionPastDeadlineStaysAndIsRemindedAgain(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 0 })
	id := e.asked(map[string]any{"deadline": e.now.Add(time.Minute)})
	first := e.claim("channel:chan")
	if first == nil || first.Class != domain.DeliveryDecision {
		t.Fatalf("decision not delivered: %+v", first)
	}
	e.advance(2 * time.Minute)

	if e.phase(id) != domain.PhaseNeedsInput {
		t.Fatalf("item left needs_input: %s", e.phase(id))
	}
	re := e.claim("channel:chan")
	if re == nil || re.Class != domain.DeliveryReminder || re.Item != id || !strings.Contains(re.Content.Summary, "ship it?") {
		t.Fatalf("no deadline re-reminder: %+v", re)
	}
	e.advance(5 * time.Minute)
	if d := e.claim("channel:chan"); d != nil && d.Class == domain.DeliveryReminder && d.ID != re.ID {
		t.Fatalf("reminder repeated every tick: %+v", d)
	}
}

func TestDeadlineReminderOffSwitchIsHonored(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.RemindOnDeadline = false })
	e.asked(map[string]any{"deadline": e.now.Add(time.Minute)})
	e.claim("channel:chan")
	e.advance(2 * time.Minute)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("reminded though policy turned it off: %+v", d)
	}
}

func TestDeadlinePassedReminderSkipsFinishedItems(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.item(map[string]any{"deadline": e.now.Add(time.Minute)})
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "finished"})
	e.advance(2 * time.Minute)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("reminded about a done item: %+v", d)
	}
}

func TestTickIsIdempotentAndHeldEntriesDieWithTheirItem(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 300 })
	id := e.item(map[string]any{"priority": "low", "deadline": e.now.Add(time.Second)})
	e.advance(5 * time.Second)
	e.advance(5 * time.Second)
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "finished"})
	e.advance(10 * time.Minute)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("held reminder for a finished item was released: %+v", d)
	}
}

func TestNewInvalidQuietPolicyIsRejected(t *testing.T) {
	e := setup(t)
	for name, q := range map[string]*policy.Quiet{
		"same": {Start: "22:00", End: "22:00"},
		"bad":  {Start: "25:00", End: "07:00"},
		"zone": {Start: "22:00", End: "07:00", Zone: "Mars/Base"},
	} {
		err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := policy.Update(tx, owner.Actor, "t", func(p *policy.Policy) error { p.Disturb.Quiet = q; return nil })
			return err
		})
		if err == nil {
			t.Errorf("%s: quiet %+v accepted", name, q)
		}
	}
}

func TestOvernightQuietWrapsPastMidnight(t *testing.T) {
	p := policy.Default()
	p.Disturb.Quiet = &policy.Quiet{Start: "22:00", End: "07:00", Zone: "Asia/Shanghai"}
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.UTC) } // 上海 = UTC+8
	if end, ok := quietEnd(p, at(15, 0)); !ok || !end.Equal(at(23, 0)) {                  // 23:00 上海，次日 07:00 上海 = 23:00 UTC
		t.Errorf("late evening: %v %v", end, ok)
	}
	if end, ok := quietEnd(p, at(20, 0)); !ok || !end.Equal(at(23, 0)) { // 04:00 上海 → 当天 07:00
		t.Errorf("early morning: %v %v", end, ok)
	}
	if _, ok := quietEnd(p, at(3, 0)); ok { // 11:00 上海
		t.Error("midday must not be quiet")
	}
}

// 回归：已退回 Web 未读的投递，事项被回答后不再展示。
func TestAnsweredDecisionLeavesWebUnread(t *testing.T) {
	for name, route := range map[string]string{"web route": "web", "unclaimed channel": "chan"} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.policy(func(p *policy.Policy) { p.Disturb.Routes["decision"] = route })
			id := e.asked(nil)
			e.advance(10 * time.Minute) // 渠道无人领取，清扫后退回 Web
			if len(e.unread()) != 1 {
				t.Fatalf("setup: expected one unread, got %+v", e.unread())
			}
			e.do(owner, "decision.answer", map[string]any{"id": id, "choice": "A"})
			if u := e.unread(); len(u) != 0 {
				t.Fatalf("answered decision still unread: %+v", u)
			}
			if got := e.get("decision:" + id + ":" + versionOf(e, id, -1)); got.State != domain.DeliveryAcknowledged {
				t.Fatalf("answered delivery state = %s (fallback_web must still be confirmable)", got.State)
			}
		})
	}
}

// 回归：静默期内决策从远截止推进到临近截止，豁免生效，不必等静默结束。
func TestDecisionBecomingNearDeadlineDuringQuietIsReleased(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(5*time.Hour)))
	e.policy(func(p *policy.Policy) { p.Disturb.QuietExempt = true })
	id := e.asked(map[string]any{"deadline": e.now.Add(2 * time.Hour)})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("far deadline bypassed quiet: %+v", d)
	}
	e.advance(time.Hour) // 距截止 1h，仍不临近
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("not near yet: %+v", d)
	}
	e.advance(40 * time.Minute) // 距截止 20 分钟，进入临近窗口
	d := e.claim("channel:chan")
	if d == nil || d.Item != id {
		t.Fatalf("decision not released when it became near its deadline: %+v", d)
	}
}

// 静默期内才开启豁免开关：已暂存的临近截止决策随即放行。
func TestEnablingExemptionDuringQuietReleasesHeldNearDeadlineDecision(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(5*time.Hour)))
	id := e.asked(map[string]any{"deadline": e.now.Add(10 * time.Minute)})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("held decision leaked: %+v", d)
	}
	e.policy(func(p *policy.Policy) { p.Disturb.QuietExempt = true })
	e.advance(time.Minute)
	if d := e.claim("channel:chan"); d == nil || d.Item != id {
		t.Fatalf("exemption switched on but held decision not released: %+v", d)
	}
}

// 回归：合并进摘要的提醒算已提醒；之后多个 Tick 不再重复产出，新增的逾期提醒是新的投递，且不含旧成员。
func TestMergedMembersAreRememberedAndLaterRemindersGetFreshDigest(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 60 })
	e.item(map[string]any{"title": "old-1", "priority": "low", "deadline": e.now.Add(5 * time.Second)})
	e.item(map[string]any{"title": "old-2", "priority": "low", "deadline": e.now.Add(6 * time.Second)})
	e.advance(10 * time.Second)
	e.advance(2 * time.Minute)
	first := e.claim("channel:chan")
	if first == nil || !strings.Contains(first.Content.Title, "2") {
		t.Fatalf("expected a 2-member digest: %+v", first)
	}
	for i := 0; i < 6; i++ { // 多个窗口过去，旧成员不能被重新暂存和重发
		e.advance(time.Minute)
	}
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("merged members re-reminded: %+v", d)
	}

	e.item(map[string]any{"title": "new-1", "priority": "low", "deadline": e.now.Add(-time.Second)})
	e.advance(time.Minute)
	e.advance(2 * time.Minute)
	d := e.claim("channel:chan")
	if d == nil || d.ID == first.ID || !strings.Contains(d.Content.Title, "new-1") || strings.Contains(d.Content.Title+d.Content.Summary, "old-") {
		t.Fatalf("new reminder swallowed or mixed with old members: %+v", d)
	}
}

// 决策投递带推荐（§6.9）；不给推荐时省略。
func TestDecisionDeliveryCarriesRecommend(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.asked(map[string]any{"recommend": "A"})
	if d := e.claim("channel:chan"); d == nil || d.Content.Recommend != "A" || len(d.Content.Options) != 2 {
		t.Fatalf("delivery %+v", d)
	}
	e.asked(nil)
	if d := e.claim("channel:chan"); d == nil || d.Content.Recommend != "" {
		t.Fatalf("delivery without recommend: %+v", d)
	}
}

func hasCode(err error, code domain.Code) bool {
	de, ok := err.(*domain.Error)
	return ok && de.Code == code
}

// fakeDrafter 按模板回固定结果；err 非空时每次卡片调用都失败。
type fakeDrafter struct {
	card  string
	err   error
	calls []direct.Call
}

func (f *fakeDrafter) Do(_ context.Context, c direct.Call) (direct.Outcome, error) {
	f.calls = append(f.calls, c)
	if f.err != nil {
		return direct.Outcome{}, f.err
	}
	return direct.Outcome{Settled: true, Steps: []direct.Step{{Result: json.RawMessage(f.card)}}}, nil
}

func (e *env) withModel() {
	e.policy(func(p *policy.Policy) {
		p.GenerateEndpoint = policy.GenerateEndpoint{URL: "http://model.invalid", Model: "m"}
	})
}

func (e *env) drafts() {
	e.t.Helper()
	if !e.a.DraftDue() {
		e.t.Fatal("no draft was registered")
	}
	if err := e.a.Drafts(bg, e.st); err != nil {
		e.t.Fatal(err)
	}
}

// 决策卡片文案由生成型起草：起草返回前不投递，返回后标题、摘要、选项说明、推荐取卡片，选项 id 与回答不变（§7.4、§6.9）。
// 起草返回后立即按矩阵投递，只有卡片这一次模型调用（投递推迟判定已取消，2026-11-23；出厂合并窗口 30 分钟也不推迟决策）。
func TestDecisionCardDraftShapesContent(t *testing.T) {
	f := &fakeDrafter{card: `{"insufficient_info":false,"title":"要不要发版","question":"今天发 1.2 吗？",
		"options":[{"id":"A","label":"发","consequence":"用户今晚拿到修复"},{"id":"B","label":"不发"}],
		"recommendation":"先发，回滚成本低","why_now":"窗口今晚关闭"}`}
	e := setup(t, f)
	e.toChannel()
	e.withModel()
	id := e.asked(map[string]any{"recommend": "A"})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("delivered before the card draft returned: %+v", d)
	}
	e.drafts()
	d := e.claim("channel:chan")
	want := domain.DeliveryContent{Title: "要不要发版", Summary: "今天发 1.2 吗？\n为什么现在：窗口今晚关闭",
		Options: []string{"A: 发（用户今晚拿到修复）", "B: 不发"}, Recommend: "A: 先发，回滚成本低", WebURL: "/items/" + id}
	if d == nil || !reflect.DeepEqual(d.Content, want) {
		t.Fatalf("card content %+v, want %+v", d, want)
	}
	if len(f.calls) != 1 || f.calls[0].Actor.Type != domain.ActorSystem || f.calls[0].Basis == nil || f.calls[0].Template != TemplateCard {
		t.Fatalf("want exactly the card call, recorded as system with basis: %+v", f.calls)
	}
}

const cardJSON = `{"insufficient_info":false,"title":"t","question":"q","options":[{"id":"A","label":"a"},{"id":"B","label":"b"}],"recommendation":"r","why_now":"w"}`

// 模型未配置时不等待起草，按规则内容与路由立即投递，不调用模型（§5.6）。
func TestDecisionCardWithoutModelFallsBackToRules(t *testing.T) {
	f := &fakeDrafter{}
	e := setup(t, f)
	e.toChannel()
	e.asked(nil)
	d := e.claim("channel:chan")
	if d == nil || d.Content.Title != "t" || d.Content.Summary != "ship it?" || len(d.Content.Options) != 2 || len(f.calls) != 0 {
		t.Fatalf("rule delivery %+v, calls %d", d, len(f.calls))
	}
}

// 起草失败按规则投递，不阻塞；失败记 kind=decision-card 的 health.alert，进健康视图（§5.6）。
func TestDecisionCardFailureFallsBackToRulesAndAlerts(t *testing.T) {
	f := &fakeDrafter{err: errors.New("direct: model unavailable")}
	e := setup(t, f)
	e.toChannel()
	e.withModel()
	id := e.asked(nil)
	e.drafts()
	d := e.claim("channel:chan")
	if d == nil || d.Content.Title != "t" || d.Content.Summary != "ship it?" || len(d.Content.Options) != 2 || d.Route != "channel:chan" {
		t.Fatalf("fallback delivery %+v", d)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvHealthAlert}, 0, 10)
		if err != nil {
			return err
		}
		// 卡片文案失败一次记一条，带 kind 与所用模板，健康视图据此归类并按模板清除。
		if len(es) != 1 || es[0].Event.Object != id {
			t.Fatalf("health alerts %+v", es)
		}
		if p := string(es[0].Event.Payload); !strings.Contains(p, `"kind":"decision-card"`) || !strings.Contains(p, `"template":"decision-card-copy"`) {
			t.Fatalf("alert payload %s", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// 只有本人在 Web 给出真实回答才算确认；Agent 自答、旧记录里的聊天转述、超时默认、授权单代答、relocate 之类系统收口都不是。
func TestAnsweredByPersonIsAnAllowlistOfRealAnswers(t *testing.T) {
	for _, c := range []struct {
		r    domain.Resolution
		want bool
	}{
		{domain.Resolution{ResolvedVia: decisions.ViaWeb, Choice: "A"}, true},
		{domain.Resolution{ResolvedVia: decisions.ViaAgent, Choice: "A"}, false},
		{domain.Resolution{ResolvedVia: decisions.ViaChat, Text: "ok"}, false},
		{domain.Resolution{ResolvedVia: decisions.ViaTimeout, Choice: "A"}, false},
		{domain.Resolution{ResolvedVia: decisions.ViaGrant, Choice: "A"}, false},
		{domain.Resolution{ResolvedVia: "relocate"}, false},
		{domain.Resolution{ResolvedVia: decisions.ViaWeb}, false},
	} {
		if got := answeredByPerson(&c.r); got != c.want {
			t.Errorf("%+v = %v, want %v", c.r, got, c.want)
		}
	}
}

// 系统收口（无回答、via=relocate）把待决事项关掉：投递作废而不是被记成本人确认。
func TestSystemCloseSupersedesInsteadOfAcknowledging(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.asked(nil)
	e.update(func(tx *store.Tx) error {
		_, _, _, err := items.Revise(tx, id, "material.relocate", e.now, func(it *domain.Item) error {
			it.Phase = domain.PhaseDropped
			it.Ask.Resolution = &domain.Resolution{ResolvedVia: "relocate", ResolvedAt: e.now}
			return nil
		})
		if err != nil {
			return err
		}
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		return e.a.reconcile(tx, pol, id)
	})
	if got := e.get("decision:" + id + ":" + versionOf(e, id, 0)); got.State != domain.DeliverySuperseded {
		t.Fatalf("system close state = %s, want superseded", got.State)
	}
}

// ---- 日上限与静音（ACT-DLV-17..28、ACT-DGA-12） ----

// dueReminder 建一个截止已到的事项并跑一轮，产生一条普通提醒。
func (e *env) dueReminder(extra map[string]any) string {
	e.t.Helper()
	in := map[string]any{"deadline": e.now.Add(5 * time.Second)}
	for k, v := range extra {
		in[k] = v
	}
	id := e.item(in)
	e.advance(31 * time.Second)
	return id
}

func (e *env) drain(route string) (ds []domain.Delivery) {
	for d := e.claim(route); d != nil; d = e.claim(route) {
		ds = append(ds, *d)
	}
	return
}

func TestDailyCapKeepsOverflowInWebWithOneNotice(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.DailyCap, p.Disturb.MergeWindowSec = 3, 0 })
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, e.dueReminder(nil))
	}
	got := e.drain("channel:chan")
	if len(got) != 4 {
		t.Fatalf("want 3 reminders + 1 notice on the channel, got %d: %+v", len(got), got)
	}
	notices := 0
	for _, d := range got {
		if strings.HasPrefix(d.ID, "capnotice:") {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("exactly one notice expected, got %d", notices)
	}
	unread := e.unread()
	if len(unread) != 2 || unread[0].Item != ids[3] || unread[1].Item != ids[4] || unread[0].Suppressed != "daily_cap" {
		t.Fatalf("overflow reminders must be in Web unread: %+v", unread)
	}
}

func TestDailyCapExemptsInjectionHealthAndNearDeadline(t *testing.T) {
	e := setup(t)
	e.policy(func(p *policy.Policy) {
		p.Disturb.DailyCap, p.Disturb.MergeWindowSec, p.Disturb.QuietExempt = 1, 0, true
		p.Disturb.Routes["reminder:normal"], p.Disturb.Routes["decision"] = "inject", "chan"
		p.Disturb.Routes["reminder:high"] = "chan"
	})
	e.dueReminder(map[string]any{"priority": "normal"}) // 注入
	e.dueReminder(map[string]any{"priority": "normal"})
	if n := len(e.injectable()); n != 2 {
		t.Fatalf("injections: %d", n)
	}
	e.dueReminder(map[string]any{"priority": "high"}) // 渠道额度仍在
	if d := e.claim("channel:chan"); d == nil {
		t.Fatal("injections must not consume the cap")
	}
	e.dueReminder(map[string]any{"priority": "high"}) // 超限
	if d := e.claim("channel:chan"); d == nil || !strings.HasPrefix(d.ID, "capnotice:") {
		t.Fatalf("expected the notice, got %+v", d)
	}
	near := e.item(nil)
	e.ask(near, map[string]any{"deadline": e.now.Add(10 * time.Minute)})
	far := e.item(nil)
	e.ask(far, map[string]any{"deadline": e.now.Add(72 * time.Hour)})
	got := map[string]domain.Delivery{}
	for _, d := range e.drain("channel:chan") {
		got[d.Item] = d
	}
	if _, ok := got[near]; !ok {
		t.Error("near-deadline decision must bypass the cap when exemption is on")
	}
	if _, ok := got[far]; ok {
		t.Error("far-deadline decision must respect the cap")
	}
}

func (e *env) project(name string) string {
	e.t.Helper()
	var out struct{ ID string }
	_ = json.Unmarshal(e.do(owner, "project.create", map[string]any{"name": name}), &out)
	return out.ID
}

func TestMuteByProjectAndItemKeepsDecisionInInbox(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 0 })
	homeP, workP := e.project("home"), e.project("work")
	e.policy(func(p *policy.Policy) { p.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteProject, ID: homeP}} })
	home2 := e.dueReminder(map[string]any{"project": homeP})
	work2 := e.dueReminder(map[string]any{"project": workP})
	var pushed []string
	for _, d := range e.drain("channel:chan") {
		pushed = append(pushed, d.Item)
	}
	if len(pushed) != 1 || pushed[0] != work2 {
		t.Fatalf("pushed %v", pushed)
	}
	for _, u := range e.unread() {
		if u.Item == home2 && u.Suppressed == "muted" {
			goto ask
		}
	}
	t.Fatal("muted project's reminder must be in Web unread")
ask:
	id := e.item(map[string]any{"project": homeP})
	e.ask(id, nil)
	if e.phase(id) != domain.PhaseNeedsInput {
		t.Fatal("muted object's decision must still wait for the owner")
	}
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("muted decision must not be pushed: %+v", d)
	}
}

func TestMuteExpiresAndGoesBackToChannel(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 0 })
	a := e.item(nil)
	until := e.now.Add(2 * time.Minute)
	e.policy(func(p *policy.Policy) {
		p.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteItem, ID: a, Until: &until}}
	})
	remind := func(kind string) {
		e.update(func(tx *store.Tx) error {
			it, err := items.Get(tx, a)
			if err != nil {
				return err
			}
			return e.a.Remind(tx, it, kind, e.now, "ping", "s")
		})
	}
	remind("k1")
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("pushed before mute expired: %+v", d)
	}
	e.advance(3 * time.Minute)
	remind("k2")
	if d := e.claim("channel:chan"); d == nil || d.Item != a {
		t.Fatalf("not pushed after mute expired: %+v", d)
	}
}

func TestMutedMemberLeavesTheDigest(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) { p.Disturb.MergeWindowSec = 120 })
	homeP := e.project("home")
	muted := e.dueReminder(map[string]any{"priority": "low", "project": homeP})
	e.dueReminder(map[string]any{"priority": "low"})
	e.dueReminder(map[string]any{"priority": "low"})
	e.policy(func(p *policy.Policy) { p.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteProject, ID: homeP}} })
	e.advance(3 * time.Minute)
	got := e.drain("channel:chan")
	if len(got) != 1 || !strings.Contains(got[0].Content.Title, "2") {
		t.Fatalf("digest should hold only the 2 unmuted: %+v", got)
	}
	found := false
	for _, u := range e.unread() {
		found = found || u.Item == muted
	}
	if !found {
		t.Fatal("muted member must be in Web unread")
	}
}

// ---- 规则 alert 出口的提醒：没有事项（§7.4、§6.9） ----

func (e *env) alert(event, source string) {
	e.t.Helper()
	e.update(func(tx *store.Tx) error {
		return e.a.Alert(tx, domain.DeliveryOrigin{SourceEvent: event, Rule: "p/source_rules/over", Source: source},
			domain.DeliveryContent{Title: "磁盘", Summary: "96%", WebURL: "https://mon.example/a"})
	})
}

// 无事项的提醒经渠道送出、带 origin；同一来源事件重复触达只提醒一次。
func TestAlertWithoutItemReachesChannelOnce(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.alert("sev_1", "src_m")
	e.alert("sev_1", "src_m")
	got := e.drain("channel:chan")
	if len(got) != 1 {
		t.Fatalf("want one delivery, got %+v", got)
	}
	d := got[0]
	if d.ID != AlertID("sev_1") || d.Item != "" || d.Class != domain.DeliveryReminder || d.Origin == nil || d.Origin.SourceEvent != "sev_1" ||
		d.Origin.Rule != "p/source_rules/over" || d.Content.Title != "磁盘" || d.Content.WebURL != "https://mon.example/a" {
		t.Fatalf("delivery %+v", d)
	}
}

// 静默期内先暂存（连同 origin），静默结束再放行。
func TestAlertHeldInQuietHoursKeepsOrigin(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(quiet(e.now.Add(-time.Hour), e.now.Add(2*time.Minute)))
	e.alert("sev_q", "src_m")
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("delivered during quiet hours: %+v", d)
	}
	e.advance(3 * time.Minute)
	d := e.claim("channel:chan")
	if d == nil || d.Item != "" || d.Origin == nil || d.Origin.SourceEvent != "sev_q" || d.Origin.Source != "src_m" {
		t.Fatalf("released alert lost its origin: %+v", d)
	}
}

// ACT-DGA-12：当天额度被普通提醒用完，上穿的提醒只留在 Web 未读；被静音的来源同样。
func TestAlertObeysDailyCapAndSourceMute(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) {
		p.Disturb.DailyCap, p.Disturb.MergeWindowSec = 1, 0
		p.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteSource, ID: "src_noisy"}}
	})
	e.dueReminder(nil)
	e.alert("sev_cap", "src_m")
	got := e.get(AlertID("sev_cap"))
	if got.Route != delivery.RouteWeb || got.Suppressed != delivery.SuppressedDailyCap {
		t.Fatalf("over the cap: %+v", got)
	}
	e.policy(func(p *policy.Policy) { p.Disturb.DailyCap = 0 })
	e.alert("sev_mute", "src_noisy")
	if m := e.get(AlertID("sev_mute")); m.Route != delivery.RouteWeb || m.Suppressed != delivery.SuppressedMuted {
		t.Fatalf("muted source: %+v", m)
	}
}

// ---- 简报触达入队（§3.6 第 4 步） ----

func (e *env) briefDone(extra map[string]any) string {
	e.t.Helper()
	in := map[string]any{"kind": "brief", "title": "每日简报", "assignee": "owner",
		"spec": map[string]any{"period": "2026-01-01 08:00", "sections": []map[string]any{{"project": "alpha", "body": "b"}}}}
	for k, v := range extra {
		in[k] = v
	}
	id := e.item(in)
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "written back"})
	return id
}

// 简报写回完成后只产出一条 class=brief 的投递：默认路由注入，无人领取退回 Web 未读，重复事件不重复入队。
func TestBriefDoneEnqueuesExactlyOneBriefDelivery(t *testing.T) {
	e := setup(t)
	id := e.briefDone(nil)
	ds := e.injectable()
	if len(ds) != 1 || ds[0].Class != domain.DeliveryBrief || ds[0].Item != id || ds[0].ID != delivery.BriefID(id) ||
		ds[0].Content.Title != "每日简报" || ds[0].Content.WebURL != "/items/"+id {
		t.Fatalf("want one brief delivery for the item, got %+v", ds)
	}
	e.do(owner, "item.update", map[string]any{"id": id, "title": "改名"}) // 事项再变：旧投递不作废、不重复
	e.advance(time.Minute)
	if ds := e.injectable(); len(ds) != 1 || ds[0].ID != delivery.BriefID(id) || ds[0].State == domain.DeliverySuperseded {
		t.Fatalf("brief delivery must survive later item events: %+v", ds)
	}
	e.advance(10 * time.Minute)
	if u := e.unread(); len(u) != 1 || u[0].Class != domain.DeliveryBrief {
		t.Fatalf("unclaimed brief must stay in Web unread: %+v", u)
	}
}

// 简报没写完（未 done）不入队；渠道路由可被 ext 领取。
func TestBriefNotDoneProducesNothingAndChannelRouteIsClaimable(t *testing.T) {
	e := setup(t)
	e.policy(func(p *policy.Policy) { p.Disturb.Routes["brief"] = "chan" })
	e.item(map[string]any{"kind": "brief", "title": "未写完"})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("unfinished brief must not be delivered: %+v", d)
	}
	id := e.briefDone(nil)
	if d := e.claim("channel:chan"); d == nil || d.Item != id || d.Class != domain.DeliveryBrief {
		t.Fatalf("channel ext should claim the brief: %+v", d)
	}
}

// 打扰策略仍然约束简报：被静音的事项，简报只留 Web 未读，不经渠道。
func TestBriefHonorsMute(t *testing.T) {
	e := setup(t)
	e.policy(func(p *policy.Policy) { p.Disturb.Routes["brief"] = "chan" })
	id := e.item(map[string]any{"kind": "brief", "title": "被静音的简报"})
	e.policy(func(p *policy.Policy) { p.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteItem, ID: id}} })
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "written back"})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("muted brief must not reach the channel: %+v", d)
	}
	if u := e.unread(); len(u) != 1 || u[0].Class != domain.DeliveryBrief || u[0].Suppressed != "muted" {
		t.Fatalf("muted brief should be Web unread: %+v", u)
	}
}

// lateDrafter 让真实 direct.Service 在 setup 建好存储之后再接入。
type lateDrafter struct{ Drafter }

// 真实统一出口：来源 external 范围未选择、生成端点在外部时，卡片起草对生成端点零请求（即使事项没有正文），
// 且不卡投递；范围选定后同一事项的下一次起草正常发出请求。
func TestCardDraftSendsNothingToExternalEndpointWhenScopeNotChosen(t *testing.T) {
	late := &lateDrafter{}
	e := setup(t, late)
	stub := modelstub.New()
	t.Cleanup(stub.Close)
	stub.SetDefault(modelstub.Reply{Content: cardJSON})
	ld := packs.New(packs.Options{Builtin: builtin.FS, Kinds: items.NewKinds()})
	if rej, err := ld.Load(); err != nil || len(rej) != 0 {
		t.Fatalf("load: %v %+v", err, rej)
	}
	svc, err := direct.New(direct.Options{Store: e.st, Packs: ld, Model: &model.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	late.Drafter = svc
	e.policy(func(p *policy.Policy) {
		p.GenerateEndpoint = policy.GenerateEndpoint{URL: stub.URL(), Model: "m", APIKey: "k", Locality: policy.LocalityExternal}
	})
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_registry_source
			(id, type, source_type, command, schedule, timeout, credentials_path, dedupe_domain, default_project, outbound_local, outbound_external, config, cursor, enabled, stats)
			VALUES ('src_a', 'pull', 'k', '', '', 0, '', '', '', 'full', '', '', '', 1, '')`)
		return err
	})
	e.toChannel()
	id := e.item(map[string]any{"title": "Calendar event #11", "origin": map[string]string{"source": "src_a"}}) // 没有正文：标题也是来源内容
	e.ask(id, nil)
	e.drafts()
	if n := len(stub.Requests()); n != 0 {
		t.Fatalf("external endpoint got %d requests for source content with scope unset", n)
	}
	if d := e.claim("channel:chan"); d == nil {
		t.Fatal("a blocked card draft must not hold the delivery back")
	}
}

// 外发范围拦下卡片起草（direct.ErrOutboundBlocked）不是起草失败：不重试、不卡投递，投递按没有卡片文案的路径走；
// 与摘要起草是同一个统一出口（kernel/agents/direct）的第二个调用方。
func TestCardDraftOutboundBlockedIsNotAFailure(t *testing.T) {
	f := &fakeDrafter{err: fmt.Errorf("%w (outbound_unset, source src_a)", direct.ErrOutboundBlocked)}
	e := setup(t, f)
	e.toChannel()
	e.withModel()
	e.asked(nil)
	e.drafts()
	if len(f.calls) != 1 {
		t.Fatalf("draft calls = %d, want exactly 1 (no retry)", len(f.calls))
	}
}

// 导入的事件不触发触达（§6.7 "现场"读法）：事项现状变了而没有普通事件时，带导入标记的 item.updated 不会让触达重算它
// （待决投递原样保留）；同样的事件按普通事件写入则重算并作废投递，作对照。
func TestImportedEventsDoNotReconcileDeliveries(t *testing.T) {
	e := setup(t)
	e.policy(func(p *policy.Policy) { p.Disturb.Routes["decision"] = "web" })
	id := e.asked(nil)
	if len(e.unread()) != 1 {
		t.Fatalf("setup: want one unread delivery, got %+v", e.unread())
	}
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET phase = 'done', data = json_set(data, '$.phase', 'done') WHERE id = ?`, id)
		return err
	})
	touch := func(batch string) {
		t.Helper()
		e.update(func(tx *store.Tx) error {
			_, err := eventlog.Append(tx, domain.Event{Type: domain.EvItemUpdated, Object: id, Actor: owner.Actor, Payload: json.RawMessage(`{}`), Imported: batch})
			return err
		})
		e.update(e.a.Sync)
	}
	touch("imp_1")
	if u := e.unread(); len(u) != 1 {
		t.Fatalf("imported event re-triggered delivery reconcile: %+v", u)
	}
	touch("")
	if u := e.unread(); len(u) != 0 {
		t.Fatalf("control: live event must reconcile and supersede, got %+v", u)
	}
}

// 裁决 2：档位放开二档的 Agent 替本人答了问题，推一条提醒说它替你答了什么，链接到可撤回的「Agent 改动」；只推一次。
func TestAgentAnswerPushesWhatItAnswered(t *testing.T) {
	e := setup(t)
	e.toChannel()
	e.policy(func(p *policy.Policy) {
		p.AgentCards = map[string]policy.Card{"ag": policy.DefaultCard().With(policy.GroupDecide)}
	})
	id := e.asked(nil)
	if d := e.claim("channel:chan"); d == nil || d.Class != domain.DeliveryDecision {
		t.Fatalf("question card first: %+v", d)
	}
	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "cred_ag", Via: domain.ViaCLI}, Level: authz.LevelDelegate, CredentialAgentID: "ag"}
	e.do(agent, "decision.answer", map[string]any{"id": id, "choice": "A"})
	d := e.claim("channel:chan")
	if d == nil || d.Class != domain.DeliveryReminder || !strings.HasPrefix(d.Content.Title, "Agent 替你答了") || !strings.HasPrefix(d.Content.Summary, "已按「yes」处理") || d.Content.WebURL != "/audit?view=agents" {
		t.Fatalf("want one agent-answer reminder, got %+v", d)
	}
	e.do(owner, "item.update", map[string]any{"id": id, "title": "t2"})
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("later edits must not push again: %+v", d)
	}
}

// 逾期提醒只对未终结阶段：dropped 与 done 一样不推（§7.4）。
func TestDeadlinePassedReminderSkipsDroppedItems(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.item(map[string]any{"deadline": e.now.Add(time.Minute)})
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "dropped", "reason": "不再需要"})
	e.advance(2 * time.Minute)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("reminded about a dropped item: %+v", d)
	}
}

// 同一事项同一截止只推一次；截止改了是新的截止（提醒 id 含截止时间）。
func TestOverdueReminderOncePerDeadline(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.item(map[string]any{"deadline": e.now.Add(-time.Hour)})
	e.advance(31 * time.Second)
	first := e.claim("channel:chan")
	if first == nil || first.Item != id || !strings.Contains(first.Content.Title, "截止已过") {
		t.Fatalf("no overdue reminder: %+v", first)
	}
	for i := 0; i < 3; i++ {
		e.advance(time.Hour)
		if d := e.claim("channel:chan"); d != nil && strings.HasPrefix(d.ID, "remind:due:"+id+":") {
			t.Fatalf("same deadline reminded twice: %+v", d)
		}
	}
	e.do(owner, "item.update", map[string]any{"id": id, "deadline": e.now.Add(-time.Minute)})
	e.advance(31 * time.Second)
	if d := e.claim("channel:chan"); d == nil || d.ID == first.ID {
		t.Fatalf("a new deadline should be a new reminder: %+v", d)
	}
}

// proposedItem 建一条带建议信息、给定截止的 proposed 事项（proposal 只由入站流水线写，所以用内核身份）。
func (e *env) proposedItem(deadline time.Time) string {
	e.t.Helper()
	sys := command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:inbound", Via: domain.ViaSource, OnBehalfOf: "owner"}, Level: authz.LevelWorker}
	var out struct{ ID string }
	_ = json.Unmarshal(e.do(sys, "item.create", map[string]any{"title": "来源建议", "kind": "task", "phase": "proposed",
		"deadline": deadline, "proposal": map[string]any{"recommend": "accept", "sources": []string{"sev_1"}}}), &out)
	return out.ID
}

// 接受一条在 proposed 阶段就已过期的建议，不补推「截止已过」：那条截止在接受前就过去了，不是逾期。
func TestOverdueReminderSkipsProposalAcceptedAfterDeadline(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.proposedItem(e.now.Add(-time.Hour))
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "接受建议"})
	e.advance(31 * time.Second)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("a deadline that passed before the accept must not be re-pushed: %+v", d)
	}
}

// 接受时还没到期、之后才逾期的事项照常提醒（不接受后一律不推）。
func TestOverdueReminderFiresWhenDeadlinePassesAfterAccept(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.proposedItem(e.now.Add(10 * time.Minute))
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "接受建议"})
	e.advance(11 * time.Minute)
	if d := e.claim("channel:chan"); d == nil || d.Item != id || !strings.Contains(d.Content.Title, "截止已过") {
		t.Fatalf("want the overdue reminder for an item accepted before its deadline: %+v", d)
	}
}

// 暂存里留下的提醒在事项已终结时不放行：不依赖事件追赶先清掉它（积压、重启后的旧点）。
func TestHeldReminderForDroppedItemIsNotReleased(t *testing.T) {
	e := setup(t)
	e.toChannel()
	id := e.item(map[string]any{"deadline": e.now.Add(-time.Hour)})
	e.advance(31 * time.Second) // 先让这件事项的 created/updated 事件都被追赶过
	e.drain("channel:chan")
	e.do(owner, "item.transition", map[string]any{"id": id, "to": "dropped", "reason": "不再需要"})
	e.advance(time.Second)
	// 直接写一条旧版本留下的暂存提醒（放行时间已过）：不经 offer，它会把放行时间重置为当前。
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO attention_held (id, item, class, priority, content, version, exempt, mergeable, release_at, origin)
			VALUES (?, ?, 'reminder', 'normal', '{"title":"截止已过：旧提醒"}', 1, 0, 0, ?, '')`,
			"remind:due:"+id+":1", id, e.now.Add(-time.Second).UnixNano())
		return err
	})
	e.advance(31 * time.Second)
	if d := e.claim("channel:chan"); d != nil {
		t.Fatalf("held reminder for a dropped item was released: %+v", d)
	}
}
