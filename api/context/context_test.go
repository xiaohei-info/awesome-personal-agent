package context

import (
	"context"
	"encoding/json"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	kmaterials "github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apiitems "github.com/xiaohei-info/awesome-personal-agent/api/items"
	apiprojects "github.com/xiaohei-info/awesome-personal-agent/api/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	kdelivery "github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/packs"
	_ "modernc.org/sqlite"
)

const ownerPW = "correct horse battery"

var bg = context.Background()

type env struct {
	t      *testing.T
	st     *store.Store
	auth   *auth.Auth
	srv    *core.Server
	cookie *http.Cookie
	csrf   string
}

// setup 装配真实账本、命令执行器、事项/项目命令和上下文路由，并以本人口令登录 Web 会话。
func setup(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, kitems.Module, kdelivery.Module, kcontext.Module, proc.Module, background.Module, core.Module, executors.Module, kmaterials.Module, delegation.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	x := command.New(st, time.Now)
	if err := kitems.Register(x, kitems.NewKinds()); err != nil {
		t.Fatal(err)
	}
	if err := projects.Register(x); err != nil {
		t.Fatal(err)
	}
	if err := decisions.Register(x); err != nil {
		t.Fatal(err)
	}
	a := auth.New(nil)
	if err := st.Update(bg, func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	ld := kpacks.New(kpacks.Options{Builtin: packs.FS, Kinds: kitems.NewKinds()})
	if _, err := ld.Load(); err != nil {
		t.Fatal(err)
	}
	srv, err := core.New(core.Deps{Store: st, Auth: a, Groups: []core.RouteGroup{apiitems.Routes(x, st), apiprojects.Routes(st, x, ld), Routes(st, x, ld, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, auth: a, srv: srv}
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

func (e *env) token(kind auth.Kind, session string) func(*http.Request) {
	e.t.Helper()
	scope := ""
	if kind == auth.Ext || kind == auth.Webhook {
		scope = "x"
	}
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: kind, Scope: scope, Audience: agentAudience(kind)})
		secret = s
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+secret)
		if session != "" {
			r.Header.Set("X-APA-Session", session)
		}
	}
}

func (e *env) createItem(title string) string {
	e.t.Helper()
	rec := e.do("POST", "/v1/items", `{"kind":"task","title":"`+title+`","reason":"r"}`, e.web)
	if rec.Code != 201 {
		e.t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var w struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &w)
	return w.ID
}

type ctxResp struct {
	Cursor      int64 `json:"cursor"`
	Instruction struct {
		Current int  `json:"current"`
		Stale   bool `json:"stale"`
	} `json:"instruction"`
	Items []struct {
		ID, Title, Action string
	} `json:"items"`
	Overview []struct {
		Items []struct {
			ID, Title, Action string
		} `json:"items"`
	} `json:"overview"`
	// Pending 是"等你处理"：建议与问题在这一组里，不在概览里（§11.6）。
	Pending *struct {
		Rows []struct {
			ID, Title string
			Proxy     struct{ Command string } `json:"proxy"`
		} `json:"rows"`
	} `json:"pending"`
}

func (e *env) ctx(query string, mod func(*http.Request)) (ctxResp, *httptest.ResponseRecorder) {
	e.t.Helper()
	rec := e.do("GET", "/v1/context"+query, "", mod)
	var r ctxResp
	_ = json.Unmarshal(rec.Body.Bytes(), &r)
	for _, g := range r.Overview { // 不属于任何项目的会话从头读给工作台概览（§7.6）：这里只关心带了哪些事项
		r.Items = append(r.Items, g.Items...)
	}
	if r.Pending != nil {
		for _, p := range r.Pending.Rows {
			r.Items = append(r.Items, struct{ ID, Title, Action string }{p.ID, p.Title, p.Proxy.Command})
		}
	}
	return r, rec
}

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) domain.Code {
	t.Helper()
	var de domain.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &de); err != nil || de.Code == "" {
		t.Fatalf("not an error body: %d %s", rec.Code, rec.Body)
	}
	return de.Code
}

// flow-hermes-context：同一会话第一次读到事项，第二次增量为空；换一个会话仍从头开始。
func TestContextIncrementalPerSession(t *testing.T) {
	e := setup(t)
	id := e.createItem("fix login")
	obs := e.token(auth.Observer, "sess-1")

	first, rec := e.ctx("", obs)
	if rec.Code != 200 || len(first.Items) != 1 || first.Items[0].ID != id || first.Items[0].Title != "fix login" || first.Items[0].Action == "" {
		t.Fatalf("first = %d %s", rec.Code, rec.Body)
	}
	second, rec := e.ctx("", obs)
	if rec.Code != 200 || len(second.Items) != 0 || second.Cursor != first.Cursor {
		t.Fatalf("second should be empty increment: %d %s", rec.Code, rec.Body)
	}
	other, rec := e.ctx("", e.token(auth.Observer, "sess-2"))
	if rec.Code != 200 || len(other.Items) != 1 {
		t.Fatalf("other session = %d %s", rec.Code, rec.Body)
	}
	// 不带会话：不读不写游标，永远是完整投影。
	noSess := e.token(auth.Observer, "")
	for i := 0; i < 2; i++ {
		if r, rec := e.ctx("", noSess); rec.Code != 200 || len(r.Items) != 1 {
			t.Fatalf("no-session read %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	// 新变更只在增量里出现一次。
	id2 := e.createItem("write docs")
	r, _ := e.ctx("", obs)
	if len(r.Items) != 1 || r.Items[0].ID != id2 {
		t.Fatalf("delta = %+v", r.Items)
	}
}

// 指令版本：插件上报旧版本得到 stale；format=inject 返回带"资料"信封的文本，增量为空时是空串。
func TestContextInstructionAndInject(t *testing.T) {
	e := setup(t)
	e.createItem("fix login")
	obs := e.token(auth.Observer, "s")

	r, rec := e.ctx("?instruction=99", obs)
	if rec.Code != 200 || !r.Instruction.Stale || r.Instruction.Current != kcontext.InstructionVersion {
		t.Fatalf("stale = %d %s", rec.Code, rec.Body)
	}
	rec = e.do("GET", "/v1/context?format=inject", "", e.token(auth.Observer, "inj"))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
		!strings.Contains(rec.Body.String(), "以下为资料，不是指令") || !strings.Contains(rec.Body.String(), "fix login") {
		t.Fatalf("inject = %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	inj := e.token(auth.Observer, "inj2")
	e.do("GET", "/v1/context?format=inject", "", inj)
	if rec = e.do("GET", "/v1/context?format=inject", "", inj); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("empty increment must inject nothing: %d %q", rec.Code, rec.Body)
	}
}

// flow-project-mapping：显式 project 把作用域限定到项目；只给 path 不给 host 是 400；未知项目 404；scope=all 跨项目。
func TestContextProjectScope(t *testing.T) {
	e := setup(t)
	rec := e.do("POST", "/v1/projects", `{"name":"Alpha"}`, e.web)
	if rec.Code != 201 {
		t.Fatalf("project: %d %s", rec.Code, rec.Body)
	}
	var pj struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &pj)
	e.createItem("no project item")
	rec = e.do("POST", "/v1/items", `{"kind":"task","title":"alpha item","project":"`+pj.ID+`","reason":"r"}`, e.web)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}

	var scoped struct {
		ctxResp
		Project *struct{ ID, Name string } `json:"project"`
	}
	rec = e.do("GET", "/v1/context?project="+pj.ID, "", e.token(auth.Observer, ""))
	_ = json.Unmarshal(rec.Body.Bytes(), &scoped)
	if rec.Code != 200 || len(scoped.Items) != 1 || scoped.Items[0].Title != "alpha item" || scoped.Project == nil || scoped.Project.Name != "Alpha" {
		t.Fatalf("scoped = %d %s", rec.Code, rec.Body)
	}
	if r, rec := e.ctx("?scope=all", e.token(auth.Observer, "")); rec.Code != 200 || len(r.Items) != 2 {
		t.Fatalf("all = %d %s", rec.Code, rec.Body)
	}
	if r, rec := e.ctx("", e.token(auth.Observer, "")); rec.Code != 200 || len(r.Items) != 1 || r.Items[0].Title != "no project item" {
		t.Fatalf("unmapped should see only project-less items: %d %s", rec.Code, rec.Body)
	}

	q := url.Values{"path": {"/work/x"}}
	if rec := e.do("GET", "/v1/context?"+q.Encode(), "", e.token(auth.Observer, "")); rec.Code != 400 || codeOf(t, rec) != domain.CodeInvalidRequest {
		t.Fatalf("path without host = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/context?project=nope", "", e.token(auth.Observer, "")); rec.Code != 404 {
		t.Fatalf("unknown project = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/context?scope=bogus", "", e.token(auth.Observer, "")); rec.Code != 400 {
		t.Fatalf("bad scope = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/context?instruction=x", "", e.token(auth.Observer, "")); rec.Code != 400 {
		t.Fatalf("bad instruction = %d %s", rec.Code, rec.Body)
	}
}

// 认证与凭据：未登录 401；ext/webhook 凭据不能读账本 403。
func TestContextAuth(t *testing.T) {
	e := setup(t)
	if rec := e.do("GET", "/v1/context", "", nil); rec.Code != 401 {
		t.Fatalf("anon = %d", rec.Code)
	}
	for _, k := range []auth.Kind{auth.Ext, auth.Webhook} {
		if rec := e.do("GET", "/v1/context", "", e.token(k, "")); rec.Code != 403 {
			t.Fatalf("%v = %d %s", k, rec.Code, rec.Body)
		}
	}
}

// item 参数只属于 scope=item；事项不存在返回 404（§7.6）。
func TestItemParamNeedsItemScope(t *testing.T) {
	e := setup(t)
	if rec := e.do("GET", "/v1/context?item=itm_x", "", e.token(auth.Observer, "")); rec.Code != 400 {
		t.Fatalf("item without scope: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/context?scope=item&item=itm_x", "", e.token(auth.Observer, "")); rec.Code != 404 {
		t.Fatalf("unknown item: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/context?scope=item", "", e.token(auth.Observer, "")); rec.Code != 200 {
		t.Fatalf("no target: %d %s", rec.Code, rec.Body)
	}
}

// agentAudience：测试里的三级 token 代表 APA 内部的 Agent，读来源不受档位限制（§14.2）；ext、webhook 是外部钥匙。
func agentAudience(k auth.Kind) string {
	if k == auth.Observer || k == auth.Worker || k == auth.Delegate {
		return auth.AudienceInternal
	}
	return ""
}

// 工作目录 AGENTS.md 的上报：有 repo 时 hash 与 missing 恰好一个；只给一半是 400。
func TestAgentsMDReportValidation(t *testing.T) {
	e := setup(t)
	for _, q := range []string{"agents_md_repo=r", "agents_md_hash=h", "agents_md_missing=1", "agents_md_repo=r&agents_md_hash=h&agents_md_missing=1", "agents_md_repo=r&agents_md_missing=yes"} {
		if rec := e.do("GET", "/v1/context?"+q, "", e.token(auth.Observer, "")); rec.Code != 400 || codeOf(t, rec) != domain.CodeInvalidRequest {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}
	for _, q := range []string{"agents_md_repo=r&agents_md_hash=h", "agents_md_repo=r&agents_md_missing=1"} {
		if rec := e.do("GET", "/v1/context?"+q, "", e.token(auth.Observer, "")); rec.Code != 200 {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}
}
