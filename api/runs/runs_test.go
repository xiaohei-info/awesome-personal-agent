package runs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/runidentity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/wake"
	_ "modernc.org/sqlite"
)

const ownerPW = "correct horse battery"

var bg = context.Background()

type env struct {
	t      *testing.T
	x      *command.Executor
	st     *store.Store
	auth   *auth.Auth
	srv    *core.Server
	cookie *http.Cookie
	csrf   string
	steers []string // 递话桩收到的发言 id
}

// steerStub 代替后台运行模块的递话：记下收到的发言，排队中的交回 queued，其余算送达。
type steerStub struct{ e **env }

func (s steerStub) SteerNow(_ context.Context, run, comment string, queued bool) (background.Delivery, error) {
	(*s.e).steers = append((*s.e).steers, comment)
	return background.Delivery{Delivered: !queued, Queued: queued}, nil
}

// setup 装配真实账本与 Run 表、runs 路由，并以本人口令登录一个 Web 会话。
func setup(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, proc.Module, projects.Module, clock.Module, kitems.Module, command.Module, runidentity.Module, wake.Module, core.Module, delegation.Module, executors.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := auth.New(nil)
	if err := st.Update(bg, func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	wk, err := wake.New(wake.Options{Delivery: delivery.New(delivery.Options{})})
	if err != nil {
		t.Fatal(err)
	}
	// whoami 回显认证出的级别：运行身份只由是否携带运行凭据决定。
	whoami := func(r *core.Router) {
		r.Handle(core.Route{Method: "GET", Path: "/whoami", Handler: func(w http.ResponseWriter, _ *http.Request, p *core.Principal) error {
			return core.WriteJSON(w, 200, map[string]string{"level": string(p.Caller.Level)})
		}})
	}
	x := command.New(st, time.Now)
	if err := kitems.Register(x, kitems.NewKinds()); err != nil {
		t.Fatal(err)
	}
	if err := background.Register(x); err != nil {
		t.Fatal(err)
	}
	disp := proc.New(st, config.Default(), proc.Options{})
	t.Cleanup(disp.Close)
	var e *env
	srv, err := core.New(core.Deps{Store: st, Auth: a, Groups: []core.RouteGroup{Routes(st, wk, x, disp, steerStub{&e}), whoami}})
	if err != nil {
		t.Fatal(err)
	}
	e = &env{t: t, x: x, st: st, auth: a, srv: srv}
	rec := e.do("POST", "/v1/auth/login", `{"password":"`+ownerPW+`"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == core.SessionCookie {
			e.cookie = c
		}
	}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	e.csrf = login.CSRF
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

func (e *env) web(r *http.Request) { r.AddCookie(e.cookie); r.Header.Set(core.CSRFHeader, e.csrf) }

func (e *env) token(kind auth.Kind) func(*http.Request) {
	e.t.Helper()
	_, set := e.credential(kind)
	return set
}

// credential 签发一个凭据，返回凭据 id 与设置 Bearer 的请求修改器。
func (e *env) credential(kind auth.Kind) (string, func(*http.Request)) {
	e.t.Helper()
	scope := ""
	if kind == auth.Ext || kind == auth.Webhook {
		scope = "x"
	}
	var id, secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		c, s, err := e.auth.Issue(tx, auth.Spec{Kind: kind, Scope: scope})
		id, secret = c.ID, s
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return id, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
}

// enqueue 经内核入口写一条 queued 的 Run；命令规格里放一个秘密标记，用来证明响应不外泄它。
func (e *env) enqueue(r domain.Run) string {
	e.t.Helper()
	var out domain.Run
	err := e.st.Update(bg, func(tx *store.Tx) (err error) {
		out, err = proc.Enqueue(tx, proc.Request{Run: r,
			Spec: proc.Spec{Command: []string{"/bin/true", "SECRET-ARGV"}, Stdin: json.RawMessage(`{"k":"SECRET-STDIN"}`)}}, time.Now())
		return
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out.ID
}

func (e *env) sql(q string, args ...any) {
	e.t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
		e.t.Fatal(err)
	}
}

func runOf(t *testing.T, rec *httptest.ResponseRecorder) domain.Run {
	t.Helper()
	var r domain.Run
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &r) != nil {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	return r
}

func listOf(t *testing.T, rec *httptest.ResponseRecorder) []domain.Run {
	t.Helper()
	var out struct{ Runs []domain.Run }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	return out.Runs
}

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) domain.Code {
	t.Helper()
	var de domain.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &de); err != nil || de.Code == "" {
		t.Fatalf("not an error body: %d %s", rec.Code, rec.Body)
	}
	return de.Code
}

// 超限排队的现场（ACT-OUT-01）：一个 running、两个 queued，observer 看到状态、授权依据和统计，
// 看不到命令规格；终态 Run 带退出码与结束时间。
func TestGetRunReturnsStateStatsAndBasis(t *testing.T) {
	e := setup(t)
	running := e.enqueue(domain.Run{Category: domain.RunTask, Target: "item_1", Harness: "work-host.stub", SessionID: "s1",
		Access: "worker", Basis: &domain.Basis{PolicyVersion: 3, RuleID: "rule.auto"}, ChainDepth: 2, TimeoutSec: 120})
	queued := e.enqueue(domain.Run{Category: domain.RunTask, Target: "item_2", TimeoutSec: 120})
	done := e.enqueue(domain.Run{Category: domain.RunSource, Target: "src_1", TimeoutSec: 60})
	e.sql(`UPDATE outcall_run SET state='running', started_at=? WHERE id=?`, time.Now().UnixNano(), running)
	e.sql(`UPDATE outcall_run SET state='running', started_at=? WHERE id=?`, time.Now().UnixNano(), done)
	exit := 0
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		return proc.Settle(tx, done, domain.RunSucceeded, &exit, "", time.Now())
	}); err != nil {
		t.Fatal(err)
	}

	for name, mod := range map[string]func(*http.Request){"observer": e.token(auth.Observer), "owner": e.web} {
		rec := e.do("GET", "/v1/runs/"+running, "", mod)
		r := runOf(t, rec)
		if r.State != domain.RunRunning || r.Category != domain.RunTask || r.Target != "item_1" || r.StartedAt == nil ||
			r.Basis == nil || r.Basis.PolicyVersion != 3 || r.Basis.RuleID != "rule.auto" || r.ChainDepth != 2 || r.TimeoutSec != 120 {
			t.Fatalf("%s running = %s", name, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "SECRET") {
			t.Fatalf("%s response leaks spec: %s", name, rec.Body)
		}
	}
	if r := runOf(t, e.do("GET", "/v1/runs/"+queued, "", e.token(auth.Observer))); r.State != domain.RunQueued || r.StartedAt != nil {
		t.Fatalf("queued = %+v", r)
	}
	if r := runOf(t, e.do("GET", "/v1/runs/"+done, "", e.token(auth.Observer))); r.State != domain.RunSucceeded || r.ExitCode == nil || *r.ExitCode != 0 || r.FinishedAt == nil {
		t.Fatalf("done = %+v", r)
	}
}

// 列表按入队顺序返回，可按 state/category/target 筛选，limit 保留最新的若干条。
func TestListFiltersAndLimit(t *testing.T) {
	e := setup(t)
	a := e.enqueue(domain.Run{Category: domain.RunTask, Target: "item_1", TimeoutSec: 10})
	b := e.enqueue(domain.Run{Category: domain.RunTask, Target: "item_2", TimeoutSec: 10})
	c := e.enqueue(domain.Run{Category: domain.RunSource, Target: "src_1", TimeoutSec: 10})
	e.sql(`UPDATE outcall_run SET state='running' WHERE id=?`, a)
	obs := e.token(auth.Observer)

	ids := func(path string) []string {
		var out []string
		for _, r := range listOf(t, e.do("GET", path, "", obs)) {
			out = append(out, r.ID)
		}
		return out
	}
	eq := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	eq(ids("/v1/runs"), a, b, c)
	eq(ids("/v1/runs?state=queued"), b, c)
	eq(ids("/v1/runs?state=running"), a)
	eq(ids("/v1/runs?category=source"), c)
	eq(ids("/v1/runs?target=item_2"), b)
	eq(ids("/v1/runs?state=queued&category=task"), b)
	eq(ids("/v1/runs?limit=2"), b, c)
	// 逗号分隔取并集；before 只取该条之前入队的，与筛选、limit 叠加（翻页）。
	eq(ids("/v1/runs?category=task,source"), a, b, c)
	eq(ids("/v1/runs?state=running,queued&category=task"), a, b)
	eq(ids("/v1/runs?before="+c), a, b)
	eq(ids("/v1/runs?before="+c+"&limit=1"), b)
	eq(ids("/v1/runs?before="+c+"&category=task&state=queued"), b)
	eq(ids("/v1/runs?before=" + a))
	if got := listOf(t, e.do("GET", "/v1/runs?state=timeout", "", obs)); got == nil || len(got) != 0 {
		t.Fatalf("empty result must be [] not null: %v", got)
	}
	if body := e.do("GET", "/v1/runs?state=timeout", "", obs).Body.String(); !strings.Contains(body, `"runs":[]`) {
		t.Fatalf("body = %s", body)
	}
}

// 错误语义：未登录 401、未知 id 404、ext/webhook 凭据 403、非法筛选与 limit 400。
func TestErrors(t *testing.T) {
	e := setup(t)
	id := e.enqueue(domain.Run{Category: domain.RunTask, Target: "item_1", TimeoutSec: 10})
	for _, path := range []string{"/v1/runs", "/v1/runs/" + id} {
		if rec := e.do("GET", path, "", nil); rec.Code != 401 || codeOf(t, rec) != domain.CodeUnauthenticated {
			t.Fatalf("anonymous %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := e.do("GET", "/v1/runs/run_missing", "", e.token(auth.Observer)); rec.Code != 404 || codeOf(t, rec) != domain.CodeNotFound {
		t.Fatalf("unknown id = %d %s", rec.Code, rec.Body)
	}
	for _, k := range []auth.Kind{auth.Ext, auth.Webhook} {
		for _, path := range []string{"/v1/runs", "/v1/runs/" + id} {
			if rec := e.do("GET", path, "", e.token(k)); rec.Code != 403 || codeOf(t, rec) != domain.CodePermissionDenied {
				t.Fatalf("%s %s = %d %s", k, path, rec.Code, rec.Body)
			}
		}
	}
	if rec := e.do("GET", "/v1/runs?state=interrupted,stopped", "", e.token(auth.Observer)); rec.Code != 200 { // 只增的终态都能筛
		t.Fatalf("state=interrupted = %d %s", rec.Code, rec.Body)
	}
	for _, q := range []string{"state=bogus", "category=bogus", "state=failed,bogus", "category=task,bogus", "before=run_missing", "limit=0", "limit=501", "limit=x"} {
		rec := e.do("GET", "/v1/runs?"+q, "", e.token(auth.Observer))
		if rec.Code != 400 || codeOf(t, rec) != domain.CodeInvalidRequest {
			t.Fatalf("%s = %d %s", q, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "bogus") { // why/next 只写机制，不回显输入
			t.Fatalf("error echoes input: %s", rec.Body)
		}
	}
}

// POST /runs/{id}/credential（§13.6）：插件 token 换出运行凭据，换出的凭据认证为该运行；其他凭据 403。
func TestExchangeWakeRunCredentialRoute(t *testing.T) {
	e := setup(t)
	x := e.x
	owner := command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	res, err := x.Do(bg, command.Request{Identity: owner, Command: "item.create", Input: json.RawMessage(`{"kind":"task","title":"t"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var item struct{ ID string }
	_ = json.Unmarshal(res.Value, &item)
	var run string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Launch: runidentity.LaunchWake, Target: item.ID, TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"true"}}}, time.Now())
		run = r.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path := "/v1/runs/" + run + "/credential"
	for _, deny := range []func(*http.Request){e.token(auth.Observer), e.token(auth.Ext), e.token(auth.Webhook)} {
		if rec := e.do("POST", path, "", deny); rec.Code != 403 {
			t.Fatalf("denied credential: %d %s", rec.Code, rec.Body)
		}
	}
	rec := e.do("POST", path, "", e.token(auth.Worker))
	var out struct {
		Run, Token string
		ExpiresAt  time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.Run != run || !runidentity.IsSecret(out.Token) || out.ExpiresAt.IsZero() {
		t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+out.Token) }
	if rec := e.do("GET", "/v1/runs/"+run, "", bearer); rec.Code != 200 {
		t.Fatalf("exchanged credential cannot read: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", path, "", bearer); rec.Code != 403 {
		t.Fatalf("run credential exchanged itself: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/runs/run_none/credential", "", e.token(auth.Delegate)); rec.Code != 404 {
		t.Fatalf("unknown run: %d", rec.Code)
	}

	// 2026-11-24 起 delegate 换取后仍按 delegate 认证（只记租约，不降级）；换出的运行凭据才是运行级。
	level := func(set func(*http.Request)) string {
		var out struct{ Level string }
		rec := e.do("GET", "/v1/whoami", "", set)
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Level
	}
	_, dlg := e.credential(auth.Delegate)
	if got := level(dlg); got != string(authz.LevelDelegate) {
		t.Fatalf("delegate before exchange: %q", got)
	}
	rec = e.do("POST", path, "", dlg)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("delegate exchange: %d %s", rec.Code, rec.Body)
	}
	if got := level(dlg); got != string(authz.LevelDelegate) {
		t.Fatalf("delegate after exchange must keep its own level: %q", got)
	}
	if got := level(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+out.Token) }); got != string(authz.LevelRun) {
		t.Fatalf("run credential: %q", got)
	}
	if rec := e.do("POST", path, "", dlg); rec.Code != 200 { // 运行中仍能再换（插件续期）
		t.Fatalf("delegate re-exchange: %d %s", rec.Code, rec.Body)
	}
}

// POST /runs/{id}/stop（§13.6）：排队中的直接出队、记一条 run.stopped（操作者是停的人），事项不动；重复停止幂等，不再记；
// 停下之后同一事项可以再排一次（重跑）。正在跑与运行轨迹读得到它；观察者钥匙不能停。
func TestStopRunRoute(t *testing.T) {
	e := setup(t)
	owner := command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	res, err := e.x.Do(bg, command.Request{Identity: owner, Command: "item.create", Input: json.RawMessage(`{"kind":"task","title":"t"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var item struct{ ID string }
	_ = json.Unmarshal(res.Value, &item)
	run := e.enqueue(domain.Run{Category: domain.RunBackground, Target: item.ID, TimeoutSec: 60})

	rec := e.do("GET", "/v1/runs/active", "", e.web)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), run) {
		t.Fatalf("active: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/runs/"+run+"/stop", "", e.token(auth.Observer)); rec.Code == 200 {
		t.Fatalf("observer stopped a run: %s", rec.Body)
	}
	stop := func() (state string, already bool) {
		rec := e.do("POST", "/v1/runs/"+run+"/stop", "", e.web)
		var out struct {
			Run     domain.Run
			Already bool
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("stop: %d %s", rec.Code, rec.Body)
		}
		return string(out.Run.State), out.Already
	}
	if st, already := stop(); st != "stopped" || already {
		t.Fatalf("first stop: %s %v", st, already)
	}
	if st, already := stop(); st != "stopped" || !already {
		t.Fatalf("repeat stop: %s %v", st, already)
	}
	var n int
	var phase string
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvRunStopped}, 0, 10)
		n = len(es)
		if n == 1 && (es[0].Event.Actor.Type != domain.ActorHuman || es[0].Event.Object != item.ID) {
			t.Fatalf("stopped by: %+v", es[0].Event)
		}
		it, err2 := kitems.Get(tx, item.ID)
		phase = string(it.Phase)
		return errors.Join(err, err2)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 || phase != "proposed" { // 建出来就是 proposed；停止不改它
		t.Fatalf("run.stopped written %d times, item %s", n, phase)
	}
	rec = e.do("GET", "/v1/runs/"+run+"/trace", "", e.web)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"stopped"`) {
		t.Fatalf("trace: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/runs/active", "", e.web); strings.Contains(rec.Body.String(), run) {
		t.Fatalf("a stopped run is still active: %s", rec.Body)
	}
	// 重跑：同一事项可以再排一次。
	again := e.enqueue(domain.Run{Category: domain.RunBackground, Target: item.ID, TimeoutSec: 60})
	if again == run {
		t.Fatal("rerun reused the stopped run")
	}
}

// 递话路由（§13.6）：observer 不能递；声明没有递话命令的运行 400；能递的运行把话记成一条发言、交给后台运行模块递出，响应带送达状态。
func TestSteerRunRoute(t *testing.T) {
	e := setup(t)
	owner := command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	res, err := e.x.Do(bg, command.Request{Identity: owner, Command: "item.create", Input: json.RawMessage(`{"kind":"task","title":"t"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var item, other struct{ ID string }
	_ = json.Unmarshal(res.Value, &item)
	res, err = e.x.Do(bg, command.Request{Identity: owner, Command: "item.create", Input: json.RawMessage(`{"kind":"task","title":"u"}`)})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(res.Value, &other)
	plain := e.enqueue(domain.Run{Category: domain.RunBackground, Target: other.ID, TimeoutSec: 60})
	var steerable domain.Run
	if err := e.st.Update(bg, func(tx *store.Tx) (err error) {
		steerable, err = proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunTask, Target: item.ID, TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"/bin/true"}, Steer: []string{"/bin/true", "{text}"}}}, time.Now())
		return
	}); err != nil {
		t.Fatal(err)
	}
	if r := runOf(t, e.do("GET", "/v1/runs/"+steerable.ID, "", e.web)); !r.Steerable {
		t.Fatalf("a run with a steer command reads as steerable: %+v", r)
	}
	if rec := e.do("POST", "/v1/runs/"+steerable.ID+"/steer", `{"text":"x"}`, e.token(auth.Observer)); rec.Code == 200 {
		t.Fatalf("observer steered a run: %s", rec.Body)
	}
	if rec := e.do("POST", "/v1/runs/"+plain+"/steer", `{"text":"x"}`, e.web); rec.Code != 400 || !strings.Contains(rec.Body.String(), "headless.steer") {
		t.Fatalf("no steer command: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/runs/"+steerable.ID+"/steer", `{"text":"  "}`, e.web); rec.Code != 400 {
		t.Fatalf("empty text: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("POST", "/v1/runs/"+steerable.ID+"/steer", `{"text":"也看看重试"}`, e.web)
	var out struct {
		Item, Comment     string
		Delivered, Queued bool
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Item != item.ID || !out.Queued || out.Delivered {
		t.Fatalf("steer: %d %s", rec.Code, rec.Body)
	}
	if len(e.steers) != 1 || e.steers[0] != out.Comment {
		t.Fatalf("handed to the background module once: %v", e.steers)
	}
	var n int
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvRunSteered, Run: steerable.ID}, 0, 10)
		n = len(es)
		return err
	}); err != nil || n != 1 {
		t.Fatalf("run.steered: %d %v", n, err)
	}
}
