package deliveries

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apidecisions "github.com/xiaohei-info/awesome-personal-agent/api/decisions"
	apiitems "github.com/xiaohei-info/awesome-personal-agent/api/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kdec "github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	_ "modernc.org/sqlite"
)

const ownerPW = "correct horse battery"

var bg = context.Background()

type env struct {
	t      *testing.T
	st     *store.Store
	auth   *auth.Auth
	q      *delivery.Queue
	x      *command.Executor
	srv    *core.Server
	cookie *http.Cookie
	csrf   string

	mu  sync.Mutex
	now time.Time // 队列的时钟，测试里手动推进租约与退避
}

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

// setup 装配真实账本、命令执行器、事项与决策命令、投递队列和 HTTP 服务，并以本人口令登录一个 Web 会话。
func setup(t *testing.T, o delivery.Options) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, kitems.Module, delivery.Module, core.Module, proc.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, auth: auth.New(nil), now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)}
	o.Now = e.clock
	e.q = delivery.New(o)
	x := command.New(st, time.Now)
	e.x = x
	if err := kitems.Register(x, kitems.NewKinds()); err != nil {
		t.Fatal(err)
	}
	if err := kdec.Register(x); err != nil {
		t.Fatal(err)
	}
	if err := attention.RegisterRead(x, e.q); err != nil {
		t.Fatal(err)
	}
	if err := st.Update(bg, func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	e.srv, err = core.New(core.Deps{Store: st, Auth: e.auth,
		Groups: []core.RouteGroup{apiitems.Routes(x, st), apidecisions.Routes(x, "http://apa.example"), Routes(st, e.q, x, 5*time.Millisecond)}})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.do("POST", "/v1/auth/login", `{"password":"`+ownerPW+`"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	for _, c := range rec.Result().Cookies() {
		if c.Name == core.SessionCookie {
			e.cookie = c
		}
	}
	e.csrf = out.CSRF
	return e
}

func (e *env) do(method, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (e *env) web(r *http.Request) {
	r.AddCookie(e.cookie)
	r.Header.Set(core.CSRFHeader, e.csrf)
}

// key 签发凭据并返回它的 Bearer 修饰函数与凭据 id。
func (e *env) key(spec auth.Spec) (func(*http.Request), string) {
	e.t.Helper()
	var secret, id string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		c, s, err := e.auth.Issue(tx, spec)
		secret, id = s, c.ID
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }, id
}

func (e *env) chan_(name string) func(*http.Request) {
	m, _ := e.key(auth.Spec{Kind: auth.Ext, Scope: ChannelScopePrefix + name})
	return m
}

func (e *env) enqueue(id, route string, version int64) {
	e.t.Helper()
	d := domain.Delivery{ID: id, Item: "item-" + id, Class: domain.DeliveryDecision, Route: route, Version: version,
		Content: domain.DeliveryContent{Title: "ship it?", Summary: "s", Options: []string{"yes", "no"}, WebURL: "http://apa/items/x"}}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := e.q.Create(tx, d); return err }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) state(id string) domain.Delivery {
	e.t.Helper()
	var d domain.Delivery
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { d, err = e.q.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return d
}

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) domain.Code {
	t.Helper()
	var de domain.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &de); err != nil || de.Code == "" {
		t.Fatalf("not an error body: %d %s", rec.Code, rec.Body)
	}
	return de.Code
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) domain.Delivery {
	t.Helper()
	var d domain.Delivery
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
		t.Fatalf("expected a delivery: %d %s", rec.Code, rec.Body)
	}
	return d
}

// ACT-DLV-01：渠道 ext 领到的投递带标题、摘要、选项、Web 链接和版本号。
func TestNextReturnsDeliveryWithContract(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("acc-chan"), 3)
	rec := e.do("GET", "/v1/deliveries/next?wait=1", "", e.chan_("acc-chan"))
	d := decode(t, rec)
	if d.ID != "d1" || d.Class != domain.DeliveryDecision || d.Version != 3 || d.State != domain.DeliveryClaimed ||
		d.Content.Title != "ship it?" || d.Content.Summary != "s" || len(d.Content.Options) != 2 || d.Content.WebURL == "" {
		t.Fatalf("delivery = %+v", d)
	}
}

// 没有可领投递：不带 wait 立即 204；带 wait 等到期后 204；等待期间入队的投递被领到。
func TestNextLongPoll(t *testing.T) {
	e := setup(t, delivery.Options{})
	ch := e.chan_("acc-chan")
	if rec := e.do("GET", "/v1/deliveries/next", "", ch); rec.Code != http.StatusNoContent {
		t.Fatalf("empty queue: %d %s", rec.Code, rec.Body)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		e.enqueue("late", delivery.ChannelRoute("acc-chan"), 1)
	}()
	start := time.Now()
	if d := decode(t, e.do("GET", "/v1/deliveries/next?wait=5", "", ch)); d.ID != "late" {
		t.Fatalf("got %s", d.ID)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("long poll did not return as soon as a delivery arrived")
	}
	for _, bad := range []string{"abc", "-1"} {
		if rec := e.do("GET", "/v1/deliveries/next?wait="+bad, "", ch); rec.Code != 400 {
			t.Fatalf("wait=%s: %d", bad, rec.Code)
		}
	}
}

// ACT-CHP-01：租约内其他消费者领不到，到期后同一条可再次领取。
func TestLeaseBlocksOthersThenExpires(t *testing.T) {
	e := setup(t, delivery.Options{Lease: time.Minute})
	e.enqueue("d1", delivery.ChannelRoute("c"), 1)
	a, b := e.chan_("c"), e.chan_("c")
	decode(t, e.do("GET", "/v1/deliveries/next", "", a))
	if rec := e.do("GET", "/v1/deliveries/next", "", b); rec.Code != http.StatusNoContent {
		t.Fatalf("second consumer inside the lease: %d", rec.Code)
	}
	e.advance(2 * time.Minute)
	if d := decode(t, e.do("GET", "/v1/deliveries/next", "", b)); d.ID != "d1" {
		t.Fatalf("after lease: %s", d.ID)
	}
}

// ACT-CHP-02：渠道由密钥确定，别的渠道的密钥领不到，也不能回报别人的投递。
func TestChannelIsDecidedByKey(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("acc-chan"), 1)
	other := e.chan_("acc-chan2")
	if rec := e.do("GET", "/v1/deliveries/next", "", other); rec.Code != http.StatusNoContent {
		t.Fatalf("cross-channel claim: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":1,"external_ref":"m1"}`, other)
	if rec.Code != 404 || e.state("d1").State != domain.DeliveryPending {
		t.Fatalf("cross-channel ack: %d %s state=%s", rec.Code, rec.Body, e.state("d1").State)
	}
	if rec := e.do("POST", "/v1/deliveries/d1/fail", `{"version":1,"reason":"x"}`, other); rec.Code != 404 {
		t.Fatalf("cross-channel fail: %d", rec.Code)
	}
}

// 网关插件 token（worker 及以上）只领唤醒类投递；observer 不行。
func TestGatewayTokenClaimsOnlyWake(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("ch", delivery.ChannelRoute("c"), 1)
	e.enqueue("wk", delivery.RouteWake, 1)
	for _, k := range []auth.Spec{{Kind: auth.Worker}, {Kind: auth.Delegate}} {
		m, _ := e.key(k)
		e.enqueue("wk-"+string(k.Kind), delivery.RouteWake, 1)
		if d := decode(t, e.do("GET", "/v1/deliveries/next", "", m)); d.Route != delivery.RouteWake {
			t.Fatalf("%s claimed route %s", k.Kind, d.Route)
		}
	}
	m, _ := e.key(auth.Spec{Kind: auth.Worker})
	if rec := e.do("POST", "/v1/deliveries/ch/ack", `{"version":1,"external_ref":"m"}`, m); rec.Code != 404 {
		t.Fatalf("token acked a channel delivery: %d", rec.Code)
	}
	obs, _ := e.key(auth.Spec{Kind: auth.Observer})
	if rec := e.do("GET", "/v1/deliveries/next", "", obs); rec.Code != 403 {
		t.Fatalf("observer: %d", rec.Code)
	}
}

// ack：送达，同 ref 重复回报幂等；ref 缺失 400；不同 ref 409。
func TestAckDeliversAndIsIdempotent(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("c"), 2)
	ch := e.chan_("c")
	decode(t, e.do("GET", "/v1/deliveries/next", "", ch))
	if rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":2}`, ch); rec.Code != 400 {
		t.Fatalf("missing ref: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/deliveries/d1/ack", `{"external_ref":"m"}`, ch); rec.Code != 400 {
		t.Fatalf("missing version: %d", rec.Code)
	}
	for i := 0; i < 2; i++ {
		d := decode(t, e.do("POST", "/v1/deliveries/d1/ack", `{"version":2,"external_ref":"m1"}`, ch))
		if d.State != domain.DeliveryDelivered || d.ExternalRef != "m1" {
			t.Fatalf("ack #%d: %+v", i, d)
		}
	}
	if rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":2,"external_ref":"other"}`, ch); rec.Code != 409 {
		t.Fatalf("different ref: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/deliveries/nope/ack", `{"version":1,"external_ref":"m"}`, ch); rec.Code != 404 {
		t.Fatalf("unknown delivery: %d", rec.Code)
	}
}

// ACT-CHP-03：事项变化后旧版本 ack 返回 409，投递是 superseded，不会被送达。
func TestAckWithStaleVersionConflicts(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("c"), 1)
	ch := e.chan_("c")
	decode(t, e.do("GET", "/v1/deliveries/next", "", ch))
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := e.q.Supersede(tx, "item-d1", 2); return err }); err != nil {
		t.Fatal(err)
	}
	rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":1,"external_ref":"m1"}`, ch)
	if rec.Code != 409 || codeOf(t, rec) != domain.CodeConflict {
		t.Fatalf("stale ack: %d %s", rec.Code, rec.Body)
	}
	if got := e.state("d1"); got.State != domain.DeliverySuperseded || got.ExternalRef != "" {
		t.Fatalf("after stale ack: %+v", got)
	}
	if rec := e.do("POST", "/v1/deliveries/d1/fail", `{"version":1,"reason":"x"}`, ch); rec.Code != 409 {
		t.Fatalf("stale fail: %d", rec.Code)
	}
}

// ACT-CHP-04：失败回报按 1、3、7、15、30 分钟退避，第 6 次转 fallback_web 并出现在 Web 未读。
func TestFailBacksOffThenFallsBackToWeb(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("c"), 1)
	ch := e.chan_("c")
	for i, wait := range []time.Duration{1, 3, 7, 15, 30} {
		wait *= time.Minute
		decode(t, e.do("GET", "/v1/deliveries/next", "", ch))
		d := decode(t, e.do("POST", "/v1/deliveries/d1/fail", `{"version":1,"reason":"offline"}`, ch))
		if d.State != domain.DeliveryPending || d.Attempts != i+1 {
			t.Fatalf("fail #%d: %+v", i+1, d)
		}
		e.advance(wait - time.Second)
		if rec := e.do("GET", "/v1/deliveries/next", "", ch); rec.Code != http.StatusNoContent {
			t.Fatalf("claimable %v early: %d", wait, rec.Code)
		}
		e.advance(time.Second)
	}
	decode(t, e.do("GET", "/v1/deliveries/next", "", ch))
	if d := decode(t, e.do("POST", "/v1/deliveries/d1/fail", `{"version":1,"reason":"offline"}`, ch)); d.State != domain.DeliveryFallbackWeb {
		t.Fatalf("after the 5 retries: %+v", d)
	}
	var out struct{ Deliveries []domain.Delivery }
	rec := e.do("GET", "/v1/deliveries/unread", "", e.web)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Deliveries) != 1 || out.Deliveries[0].ID != "d1" {
		t.Fatalf("unread: %d %s", rec.Code, rec.Body)
	}
}

// Web 未读与已读：渠道密钥与未登录碰不到；本人读过后不再出现；没有这条为 404。Agent 的读写见下面两条。
func TestUnreadAndRead(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("w1", delivery.RouteWeb, 1)
	e.enqueue("p1", delivery.ChannelRoute("c"), 1)
	for _, mod := range []func(*http.Request){e.chan_("c"), func(*http.Request) {}} {
		if rec := e.do("GET", "/v1/deliveries/unread", "", mod); rec.Code != 401 && rec.Code != 403 {
			t.Fatalf("non-web unread: %d", rec.Code)
		}
	}
	if rec := e.do("POST", "/v1/deliveries/w1/read", "", e.chan_("c")); rec.Code != 403 {
		t.Fatalf("ext read: %d", rec.Code)
	}
	unread := func() []domain.Delivery {
		var out struct{ Deliveries []domain.Delivery }
		rec := e.do("GET", "/v1/deliveries/unread", "", e.web)
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
			t.Fatalf("unread: %d %s", rec.Code, rec.Body)
		}
		return out.Deliveries
	}
	if u := unread(); len(u) != 1 || u[0].ID != "w1" {
		t.Fatalf("unread = %+v", u)
	}
	for i := 0; i < 2; i++ { // 幂等
		if rec := e.do("POST", "/v1/deliveries/w1/read", "", e.web); rec.Code != 200 {
			t.Fatalf("read #%d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if u := unread(); len(u) != 0 {
		t.Fatalf("after read: %+v", u)
	}
	if rec := e.do("POST", "/v1/deliveries/p1/read", "", e.web); rec.Code != 200 { // 点击即确认，不论投递处于哪个未作废状态
		t.Fatalf("read of a pending delivery: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/deliveries/nope/read", "", e.web); rec.Code != 404 {
		t.Fatalf("read of unknown: %d", rec.Code)
	}
	// Web 登录自己不领取、不回报：投递协议只给消费方。
	if rec := e.do("GET", "/v1/deliveries/next", "", e.web); rec.Code != 403 {
		t.Fatalf("web claim: %d", rec.Code)
	}
}

// ACT-CHP-08：吊销立即生效，领取和回报都回 401；重新签发后恢复。
func TestRevokedKeyIsRejectedImmediately(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("c"), 1)
	ch, id := e.key(auth.Spec{Kind: auth.Ext, Scope: ChannelScopePrefix + "c"})
	decode(t, e.do("GET", "/v1/deliveries/next", "", ch))
	if err := e.st.Update(bg, func(tx *store.Tx) error { return e.auth.Revoke(tx, id) }); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("GET", "/v1/deliveries/next", "", ch); rec.Code != 401 {
		t.Fatalf("claim after revoke: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":1,"external_ref":"m"}`, ch); rec.Code != 401 {
		t.Fatalf("ack after revoke: %d", rec.Code)
	}
	if e.state("d1").State != domain.DeliveryClaimed {
		t.Fatal("a revoked key changed delivery state")
	}
	if rec := e.do("POST", "/v1/deliveries/d1/ack", `{"version":1,"external_ref":"m"}`, e.chan_("c")); rec.Code != 200 {
		t.Fatalf("re-issued key: %d %s", rec.Code, rec.Body)
	}
}

// ACT-CHP-09：渠道密钥读不了、写不了账本；导出与转发 ext 密钥、webhook 密钥碰不到投递协议。
func TestExtKeysStayInTheirLane(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.enqueue("d1", delivery.ChannelRoute("c"), 1)
	id := func() string {
		rec := e.do("POST", "/v1/items", `{"kind":"task","title":"t","reason":"r"}`, e.web)
		var w struct{ ID string }
		_ = json.Unmarshal(rec.Body.Bytes(), &w)
		return w.ID
	}()
	ch := e.chan_("c")
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/items", ""},
		{"POST", "/v1/items", `{"kind":"task","title":"x","reason":"r"}`},
		{"POST", "/v1/items/" + id + "/decide", `{"option":"A"}`},
	} {
		if rec := e.do(c.method, c.path, c.body, ch); rec.Code != 403 {
			t.Fatalf("channel key %s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	for name, spec := range map[string]auth.Spec{
		"export":  {Kind: auth.Ext, Scope: "export.notes"},
		"forward": {Kind: auth.Ext, Scope: "forward.hooks"},
		"bare":    {Kind: auth.Ext, Scope: "channel."},
		"webhook": {Kind: auth.Webhook, Scope: "src"},
	} {
		m, _ := e.key(spec)
		for _, c := range []struct{ method, path, body string }{
			{"GET", "/v1/deliveries/next", ""},
			{"POST", "/v1/deliveries/d1/ack", `{"version":1,"external_ref":"m"}`},
			{"POST", "/v1/deliveries/d1/fail", `{"version":1,"reason":"x"}`},
		} {
			if rec := e.do(c.method, c.path, c.body, m); rec.Code != 403 {
				t.Fatalf("%s key %s %s: %d", name, c.method, c.path, rec.Code)
			}
		}
		if rec := e.do("POST", "/v1/items", `{"kind":"task","title":"x","reason":"r"}`, m); rec.Code != 403 {
			t.Fatalf("%s key created an item: %d", name, rec.Code)
		}
	}
	if e.state("d1").State != domain.DeliveryPending {
		t.Fatal("a rejected call changed delivery state")
	}
	if rec := e.do("GET", "/v1/deliveries/next", "", nil); rec.Code != 401 {
		t.Fatalf("no credential: %d", rec.Code)
	}
}

// ACT-PROP-02：建议不产生投递——只有触达产出的投递才会被领到，没有投递时领取为空、Web 未读无新增。
func TestNoDeliveryMeansNothingToClaimOrRead(t *testing.T) {
	e := setup(t, delivery.Options{})
	rec := e.do("POST", "/v1/items", `{"kind":"task","title":"idea","reason":"r"}`, func(r *http.Request) { m, _ := e.key(auth.Spec{Kind: auth.Observer}); m(r) })
	if rec.Code != 201 {
		t.Fatalf("propose: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/deliveries/next?wait=1", "", e.chan_("acc-chan")); rec.Code != http.StatusNoContent {
		t.Fatalf("claim: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/deliveries/unread", "", e.web); !strings.Contains(rec.Body.String(), `"deliveries":[]`) {
		t.Fatalf("unread: %s", rec.Body)
	}
}

// GET /deliveries/today：按"查看"读（Agent 也能读），渠道钥匙与未登录不能；pushed 与日上限同口径，cap 取当前策略，被静音压下的单独计数。
func TestTodayCountsAreReadable(t *testing.T) {
	e := setup(t, delivery.Options{})
	pol := policy.Default()
	pol.Disturb.Mutes = []policy.Mute{{Scope: policy.MuteItem, ID: "item-m"}}
	for _, id := range []string{"p", "m"} {
		d := domain.Delivery{ID: id, Item: "item-" + id, Class: domain.DeliveryReminder, Route: delivery.ChannelRoute("c"), Version: 1, Content: domain.DeliveryContent{Title: id}}
		if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := e.q.CreateGated(tx, pol, d, delivery.Target{}); return err }); err != nil {
			t.Fatal(err)
		}
	}
	obs, _ := e.key(auth.Spec{Kind: auth.Observer})
	for _, mod := range []func(*http.Request){e.chan_("c"), func(*http.Request) {}} {
		if rec := e.do("GET", "/v1/deliveries/today", "", mod); rec.Code != 401 && rec.Code != 403 {
			t.Fatalf("channel key or no login: %d", rec.Code)
		}
	}
	if rec := e.do("GET", "/v1/deliveries/today", "", obs); rec.Code != 200 {
		t.Fatalf("agent key today: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("GET", "/v1/deliveries/today", "", e.web)
	var c map[string]int
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &c) != nil {
		t.Fatalf("today: %d %s", rec.Code, rec.Body)
	}
	want := map[string]int{"pushed": 1, "cap": policy.DefaultDailyCap, "suppressed_daily_cap": 0, "suppressed_muted": 1}
	if len(c) != len(want) {
		t.Fatalf("today = %v, want %v", c, want)
	}
	for k, v := range want {
		if c[k] != v {
			t.Fatalf("today = %v, want %v", c, want)
		}
	}
}

// 来源处理结论的条目（§9.3）：未读现算条目状态，整卡处理完视同已读不再列出；/source-results 按"查看"读，带 handled。
func TestSourceResultEntries(t *testing.T) {
	e := setup(t, delivery.Options{})
	var it struct{ ID string }
	in, _ := json.Marshal(map[string]any{"kind": "task", "title": "回复报价", "phase": "proposed"})
	r, err := e.x.Do(bg, command.Request{Identity: command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true},
		Command: "item.create", Input: in, Owner: "owner"})
	if err != nil || json.Unmarshal(r.Value, &it) != nil {
		t.Fatalf("create proposal: %v", err)
	}
	d := domain.Delivery{ID: "batch-result:run_1", Class: domain.DeliveryReminder, Route: delivery.RouteWeb, Version: 1,
		Origin:  &domain.DeliveryOrigin{SourceEvent: "batch:run_1", Rule: "source_batch"},
		Content: domain.DeliveryContent{Title: "来源处理结果", Entries: []domain.DeliveryEntry{{Kind: domain.EntryDecide, Item: it.ID, Title: "回复报价"}}}}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := e.q.Create(tx, d); return err }); err != nil {
		t.Fatal(err)
	}
	unread := func() []domain.Delivery {
		var out struct{ Deliveries []domain.Delivery }
		rec := e.do("GET", "/v1/deliveries/unread", "", e.web)
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
			t.Fatalf("unread: %d %s", rec.Code, rec.Body)
		}
		return out.Deliveries
	}
	if u := unread(); len(u) != 1 || u[0].Content.Entries[0].State != domain.EntryPending {
		t.Fatalf("unread = %+v", u)
	}
	if rec := e.do("POST", "/v1/items/"+it.ID+"/accept", `{}`, e.web); rec.Code != 200 {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	if u := unread(); len(u) != 0 {
		t.Fatalf("a fully handled card counts as read: %+v", u)
	}
	obs, _ := e.key(auth.Spec{Kind: auth.Observer})
	day := e.clock().In(time.Local).Format(time.DateOnly) // 投递按队列时钟记创建时刻
	rec := e.do("GET", "/v1/source-results?date="+day, "", obs)
	var out struct {
		Date    string
		Results []struct {
			ID      string
			Handled bool
			Content domain.DeliveryContent
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.Date != day || len(out.Results) != 1 ||
		!out.Results[0].Handled || out.Results[0].Content.Entries[0].State != domain.EntryAccepted {
		t.Fatalf("source results: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/source-results?date=yesterday", "", obs); rec.Code != 400 {
		t.Fatalf("bad date: %d", rec.Code)
	}
	if rec := e.do("GET", "/v1/source-results", "", e.chan_("c")); rec.Code != 403 {
		t.Fatalf("channel key: %d", rec.Code)
	}
}

// put 直接入队一条投递（任意类别与路由）。
func (e *env) put(id string, class domain.DeliveryClass, route string) {
	e.t.Helper()
	d := domain.Delivery{ID: id, Class: class, Route: route, Version: 1, Content: domain.DeliveryContent{Title: id},
		Origin: &domain.DeliveryOrigin{SourceEvent: "batch:" + id, Rule: "source_batch"}}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := e.q.Create(tx, d); return err }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) events(typ string) []domain.Event {
	e.t.Helper()
	var out []domain.Event
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: typ}, 0, 50)
		for _, en := range es {
			out = append(out, en.Event)
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) unreadAs(mod func(*http.Request), query string) []string {
	e.t.Helper()
	var out struct{ Deliveries []domain.Delivery }
	rec := e.do("GET", "/v1/deliveries/unread"+query, "", mod)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		e.t.Fatalf("unread: %d %s", rec.Code, rec.Body)
	}
	ids := []string{}
	for _, d := range out.Deliveries {
		ids = append(ids, d.ID)
	}
	return ids
}

// Agent 替本人标已读（§14.3"处理来源事件"）：理由必填并记进事件；两层都推的另一条一并标；撤销回到 Web 未读；
// 本人在 Web 点"知道了"照旧不要理由。
func TestAgentMarksReminderReadWithReasonAndCanUndo(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.put("batch-result:run_9", domain.DeliveryReminder, delivery.RouteWeb)
	e.put("batch-result:run_9@agent", domain.DeliveryReminder, delivery.RouteInject)
	e.put("other", domain.DeliveryReminder, delivery.RouteWeb)
	e.put("health:x", domain.DeliveryHealth, delivery.RouteWeb)
	dlg, _ := e.key(auth.Spec{Kind: auth.Delegate, AgentID: "agent_a", Harness: "h"})
	if got := e.unreadAs(dlg, "?class=reminder"); strings.Join(got, ",") != "batch-result:run_9,other" { // Agent 按"查看"读未读，可只看提醒
		t.Fatalf("agent unread reminders = %v", got)
	}
	if rec := e.do("POST", "/v1/deliveries/batch-result:run_9@agent/read", `{}`, dlg); rec.Code != 400 || codeOf(t, rec) != domain.CodeInvalidRequest {
		t.Fatalf("read without reason: %d %s", rec.Code, rec.Body)
	}
	const why = "本人已在主会话拍板，主会话已改好"
	if rec := e.do("POST", "/v1/deliveries/batch-result:run_9@agent/read", `{"reason":"`+why+`"}`, dlg); rec.Code != 200 {
		t.Fatalf("agent read: %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"batch-result:run_9", "batch-result:run_9@agent"} {
		if s := e.state(id).State; s != domain.DeliveryAcknowledged {
			t.Fatalf("%s = %s, want acknowledged", id, s)
		}
	}
	if got := e.unreadAs(e.web, ""); strings.Join(got, ",") != "other,health:x" {
		t.Fatalf("web unread after agent read = %v", got)
	}
	evs := e.events(delivery.EvRead)
	if len(evs) != 1 || evs[0].Reason != why || evs[0].Actor.Type != domain.ActorAgent || evs[0].Object != "batch-result:run_9@agent" ||
		evs[0].Basis == nil || evs[0].Basis.Tier != policy.GroupSourceEvents || evs[0].Basis.Agent != "agent_a" {
		t.Fatalf("read event = %+v", evs)
	}
	// 撤销：本人那份回到 Web 未读，事件记谁、为什么。
	if rec := e.do("POST", "/v1/deliveries/batch-result:run_9@agent/unread", `{"reason":"看错了"}`, dlg); rec.Code != 200 {
		t.Fatalf("agent unread: %d %s", rec.Code, rec.Body)
	}
	if got := e.unreadAs(e.web, ""); strings.Join(got, ",") != "batch-result:run_9,other,health:x" {
		t.Fatalf("web unread after undo = %v", got)
	}
	if evs := e.events(delivery.EvUnread); len(evs) != 1 || evs[0].Reason != "看错了" || evs[0].Actor.Type != domain.ActorAgent {
		t.Fatalf("unread event = %+v", evs)
	}
	if rec := e.do("POST", "/v1/deliveries/other/unread", `{"reason":"x"}`, dlg); rec.Code != 409 { // 没读过的不能"撤销"
		t.Fatalf("undo of an unread reminder: %d %s", rec.Code, rec.Body)
	}
	// 本人在 Web：不要理由，任何类别都能标。
	for _, id := range []string{"batch-result:run_9", "health:x"} {
		if rec := e.do("POST", "/v1/deliveries/"+id+"/read", "", e.web); rec.Code != 200 {
			t.Fatalf("web read %s: %d %s", id, rec.Code, rec.Body)
		}
	}
	if got := e.unreadAs(e.web, ""); strings.Join(got, ",") != "other" {
		t.Fatalf("web unread after owner read = %v", got)
	}
}

// 权限卡关了"处理来源事件"：Agent 标已读为 23 并带组名，不写入；提醒类以外与"Agent 替你答了"只有本人（20）；
// 钥匙够不到（observer）为 4，渠道 ext 密钥碰不到。
func TestAgentReadIsJudgedByCardAndOwnerOnlyStays(t *testing.T) {
	e := setup(t, delivery.Options{})
	e.put("r1", domain.DeliveryReminder, delivery.RouteWeb)
	e.put("agent-answer:itm_1:1", domain.DeliveryReminder, delivery.RouteWeb)
	e.put("health:x", domain.DeliveryHealth, delivery.RouteWeb)
	e.put("decision:itm_2", domain.DeliveryDecision, delivery.RouteWeb)
	dlg, _ := e.key(auth.Spec{Kind: auth.Delegate, AgentID: "agent_c", Harness: "h"})
	body := `{"reason":"本人已在对话里说不用管了"}`
	for _, id := range []string{"agent-answer:itm_1:1", "health:x", "decision:itm_2"} {
		rec := e.do("POST", "/v1/deliveries/"+id+"/read", body, dlg)
		if rec.Code != 403 || codeOf(t, rec) != domain.CodeWebOnly {
			t.Fatalf("agent read of owner-only %s: %d %s", id, rec.Code, rec.Body)
		}
		if e.state(id).State == domain.DeliveryAcknowledged {
			t.Fatalf("%s was marked read", id)
		}
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
			p.AgentCards["agent_c"] = policy.Card{Groups: map[string]policy.GroupGrant{policy.GroupView: {}, policy.GroupOrganize: {}}}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := e.do("POST", "/v1/deliveries/r1/read", body, dlg)
	var de domain.Error
	if json.Unmarshal(rec.Body.Bytes(), &de); rec.Code != 403 || de.Code != domain.CodeTierClosed || de.Group != policy.GroupSourceEvents || de.SettingsURL == nil {
		t.Fatalf("card closed: %d %s", rec.Code, rec.Body)
	}
	if e.state("r1").State == domain.DeliveryAcknowledged || len(e.events(delivery.EvRead)) != 0 || len(e.events(domain.EvCommandRejected)) < 4 {
		t.Fatal("a rejected read changed the ledger or left no trace")
	}
	obs, _ := e.key(auth.Spec{Kind: auth.Observer})
	if rec := e.do("POST", "/v1/deliveries/r1/read", body, obs); rec.Code != 403 || codeOf(t, rec) != domain.CodePermissionDenied {
		t.Fatalf("observer read: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/deliveries/unread", "", e.chan_("c")); rec.Code != 403 {
		t.Fatalf("channel key unread: %d", rec.Code)
	}
}

// Agent 读未读按钥匙的受众裁（§14.14）：外部钥匙读不到出自多个来源的结论正文，内部钥匙与本人看到的相同。
func TestUnreadForExternalKeysKeepsOnlyMetadata(t *testing.T) {
	e := setup(t, delivery.Options{})
	d := domain.Delivery{ID: "batch-result:run_3", Class: domain.DeliveryReminder, Route: delivery.RouteWeb, Version: 1,
		Origin: &domain.DeliveryOrigin{SourceEvent: "batch:run_3", Rule: "source_batch"}, Content: domain.DeliveryContent{Title: "来源处理结果", Summary: "邮件原文摘录"}}
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, _, err := e.q.Create(tx, d); return err }); err != nil {
		t.Fatal(err)
	}
	summary := func(mod func(*http.Request)) string {
		var out struct{ Deliveries []domain.Delivery }
		rec := e.do("GET", "/v1/deliveries/unread?class=reminder", "", mod)
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil || rec.Code != 200 || len(out.Deliveries) != 1 || out.Deliveries[0].Content.Title != "来源处理结果" {
			t.Fatalf("unread: %d %s", rec.Code, rec.Body)
		}
		return out.Deliveries[0].Content.Summary
	}
	ext, _ := e.key(auth.Spec{Kind: auth.Delegate})
	in, _ := e.key(auth.Spec{Kind: auth.Delegate, Audience: auth.AudienceInternal})
	if got := summary(ext); got != "" {
		t.Fatalf("external key read the summary: %q", got)
	}
	if got := summary(in); got != "邮件原文摘录" || summary(e.web) != got {
		t.Fatalf("internal key summary = %q", got)
	}
}

func TestNextReturnsOriginSessionOnWakeRoute(t *testing.T) {
	e := setup(t, delivery.Options{})
	dlg, _ := e.key(auth.Spec{Kind: auth.Delegate, AgentID: "agent_a", Harness: "h"})
	rt := delivery.WakeRoute("agent_a")
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, _, err := e.q.Create(tx, domain.Delivery{
			ID: "delegation:itm_1:1", Item: "itm_1", Class: domain.DeliveryReminder, Route: rt, Version: 1,
			OriginSession: "th_origin_9",
			Content:       domain.DeliveryContent{Title: "Delegation done: work", Summary: "all good"},
		}); err != nil {
			return err
		}
		_, _, err := e.q.Create(tx, domain.Delivery{
			ID: "delegation:itm_2:2", Item: "itm_2", Class: domain.DeliveryReminder, Route: rt, Version: 1,
			Content: domain.DeliveryContent{Title: "Delegation done: plain", Summary: "ok"},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec1 := e.do("GET", "/v1/deliveries/next", "", dlg)
	var body1 map[string]any
	if err := json.Unmarshal(rec1.Body.Bytes(), &body1); err != nil || rec1.Code != 200 {
		t.Fatalf("first next: %d %s", rec1.Code, rec1.Body)
	}
	if body1["origin_session"] != "th_origin_9" || body1["text"] == "" {
		t.Fatalf("first delivery missing origin_session or text: %v", body1)
	}
	// 承接类别随领取现算（决定 137）：这条委派查不到发起方，按知会；开标签带同一个 act。
	if text, _ := body1["text"].(string); body1["act"] != "inform" || !strings.Contains(text, `act="inform"`) {
		t.Fatalf("wake-route claim carries act: %v", body1)
	}
	rec2 := e.do("GET", "/v1/deliveries/next", "", dlg)
	var body2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil || rec2.Code != 200 {
		t.Fatalf("second next: %d %s", rec2.Code, rec2.Body)
	}
	if _, present := body2["origin_session"]; present {
		t.Fatalf("empty origin_session must be omitted: %v", body2)
	}
}

// A gateway plugin parses the claimed delivery with a double-precision JSON parser (JavaScript) and reports the version
// back as parsed. The round trip must land the ack for new wake deliveries and for wake rows stored before the fix with
// version 2^63-1, so an acknowledged wake is not claimed again when its lease runs out.
func TestWakeAckSurvivesDoublePrecisionJSON(t *testing.T) {
	e := setup(t, delivery.Options{})
	dlg, _ := e.key(auth.Spec{Kind: auth.Delegate})
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO delivery_delivery (id, item, run, class, route, content, version, state, next_attempt_at, created_at)
			VALUES ('wake_run_old', 'itm_w', 'run_old', 'wake', ?, '{"title":"t"}', 9223372036854775807, 'pending', 0, 0)`, delivery.RouteWake); err != nil {
			return err
		}
		_, _, err := e.q.Create(tx, domain.Delivery{ID: "wake_run_new", Item: "itm_w", Run: "run_new", Class: domain.DeliveryWake,
			Route: delivery.RouteWake, Version: 1, Content: domain.DeliveryContent{Title: "t"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wake_run_old", "wake_run_new"} {
		rec := e.do("GET", "/v1/deliveries/next", "", dlg)
		var got struct {
			ID      string  `json:"id"`
			Version float64 `json:"version"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.ID != want {
			t.Fatalf("claim %s: %d %s", want, rec.Code, rec.Body)
		}
		if got.Version < 1 || got.Version > delivery.MaxVersion {
			t.Fatalf("%s: version %v is not an exact double-precision integer", got.ID, got.Version)
		}
		body, _ := json.Marshal(map[string]any{"version": got.Version, "external_ref": "run"})
		if rec := e.do("POST", "/v1/deliveries/"+got.ID+"/ack", string(body), dlg); rec.Code != 200 {
			t.Fatalf("ack %s: %d %s", got.ID, rec.Code, rec.Body)
		}
		if d := e.state(got.ID); d.State != domain.DeliveryDelivered {
			t.Fatalf("%s after ack: %+v", got.ID, d)
		}
	}
	e.advance(2 * time.Minute) // past the claim lease
	if rec := e.do("GET", "/v1/deliveries/next", "", dlg); rec.Code != 204 {
		t.Fatalf("acknowledged wake claimed again: %d %s", rec.Code, rec.Body)
	}
}
