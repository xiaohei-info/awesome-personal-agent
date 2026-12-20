package decisions

import (
	"context"
	"encoding/json"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiitems "github.com/xiaohei-info/awesome-personal-agent/api/items"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kdec "github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	_ "modernc.org/sqlite"
)

const (
	ownerPW = "correct horse battery"
	webBase = "http://apa.example"
	askBody  = `{"ask":{"class":"owner.tradeoff","question":"ship it?","options":[{"id":"A","label":"yes"},{"id":"B","label":"no","next":"dropped"}]}}`
	webAsk   = `{"ask":{"question":"ship it?","options":[{"id":"A","label":"yes"},{"id":"B","label":"no","next":"dropped"}]}}` // 本人写的问题：没有类别
)

var bg = context.Background()

type env struct {
	t      *testing.T
	st     *store.Store
	auth   *auth.Auth
	srv    *core.Server
	cookie *http.Cookie
	csrf   string
}

// setup 装配真实账本、命令执行器、事项与决策命令和 HTTP 服务，并以本人口令登录一个 Web 会话。
func setup(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, kitems.Module, core.Module, proc.Module, kdec.Module} {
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
	if err := kdec.Register(x); err != nil {
		t.Fatal(err)
	}
	a := auth.New(nil)
	if err := st.Update(bg, func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	srv, err := core.New(core.Deps{Store: st, Auth: a, Groups: []core.RouteGroup{apiitems.Routes(x, st), Routes(x, webBase)}})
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
	req.RemoteAddr = "127.0.0.1:5000" // 回环来源，明文登录才被接受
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

func hdr(kv ...string) func(*http.Request) {
	return func(r *http.Request) {
		for i := 0; i < len(kv); i += 2 {
			r.Header.Set(kv[i], kv[i+1])
		}
	}
}

func both(fs ...func(*http.Request)) func(*http.Request) {
	return func(r *http.Request) {
		for _, f := range fs {
			f(r)
		}
	}
}

func (e *env) token(kind auth.Kind, executor string) func(*http.Request) {
	e.t.Helper()
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: kind, Executor: executor})
		secret = s
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return hdr("Authorization", "Bearer "+secret, "X-APA-Session", "s1")
}

// agent 签一把归属 Agent id 的 delegate 钥匙，并由本人把该 Agent 的档位设为 tier（organize/decide/rules）。
func (e *env) agent(id string, tier policy.Card) func(*http.Request) {
	e.t.Helper()
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: id, Harness: "h"})
		if err != nil {
			return err
		}
		secret = s
		_, err = policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test tier", func(p *policy.Policy) error {
			p.AgentCards[id] = tier
			return nil
		})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return hdr("Authorization", "Bearer "+secret)
}

// item 以本人身份创建一个事项并返回 id。
func (e *env) item(body string) string {
	e.t.Helper()
	rec := e.do("POST", "/v1/items", body, e.web)
	if rec.Code != 201 {
		e.t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var w struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &w)
	return w.ID
}

func (e *env) get(id string) domain.Item {
	e.t.Helper()
	var g struct{ Item domain.Item }
	_ = json.Unmarshal(e.do("GET", "/v1/items/"+id, "", e.web).Body.Bytes(), &g)
	return g.Item
}

// asked 建一个指派给 wrk1 的事项并由其 worker 凭据提出决策请求（本人定的类别，不是红线：开了「拍板」的 Agent 能代答，决定 159）。
func (e *env) asked(extraItem string, wrk func(*http.Request)) string {
	e.t.Helper()
	return e.askedWith(extraItem, askBody, false, wrk)
}

// askedWith 同 asked，问题体与是否只限本人回答由调用方给。
func (e *env) askedWith(extraItem, body string, personOnly bool, wrk func(*http.Request)) string {
	e.t.Helper()
	id := e.item(`{"kind":"task","title":"t","phase":"open","assignee":"wrk1"` + extraItem + `}`)
	rec := e.do("POST", "/v1/items/"+id+"/ask", body, wrk)
	var out struct {
		Routed     string `json:"routed"`
		PersonOnly bool   `json:"person_only"`
		Version    int64  `json:"version"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Routed != "asked" || out.PersonOnly != personOnly || out.Version != 2 {
		e.t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	return id
}

// ownerAsked 建一个事项并由本人在 Web 提问（没有类别，不是只限本人回答的：档位放开的 Agent 能代答）。
func (e *env) ownerAsked() string {
	e.t.Helper()
	id := e.item(`{"kind":"task","title":"t","phase":"open","assignee":"wrk1"}`)
	if rec := e.do("POST", "/v1/items/"+id+"/ask", webAsk, e.web); rec.Code != 200 {
		e.t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	return id
}

func errBody(t *testing.T, rec *httptest.ResponseRecorder) domain.Error {
	t.Helper()
	var de domain.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &de); err != nil || de.Code == "" {
		t.Fatalf("not an error body: %d %s", rec.Code, rec.Body)
	}
	return de
}

// flow-decision-answer：worker 带红线类别提问进 needs_input，只限本人回答：卡上开没开「拍板」的 Agent 都是 20（person_only），
// Web 本人答生效；只认第一次回答（409）。非红线类别与本人写的问题回答是二档：档位未放开的 Agent 为 23，放开「拍板」的 Agent 自答生效并记 agent（决定 159）。
func TestAskAndDecide(t *testing.T) {
	e := setup(t)
	wrk, closed, open := e.token(auth.Worker, "wrk1"), e.token(auth.Delegate, ""), e.agent("agent_a", policy.DefaultCard().With(policy.GroupDecide))
	person := e.askedWith("", strings.Replace(askBody, "owner.tradeoff", "spend", 1), true, wrk)
	if it := e.get(person); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Question != "ship it?" || it.Ask.Class != domain.ClassSpend {
		t.Fatalf("after ask: %+v", it)
	}
	for _, who := range []func(*http.Request){closed, open} {
		rec := e.do("POST", "/v1/items/"+person+"/decide", `{"choice":"A"}`, who)
		if de := errBody(t, rec); rec.Code != 403 || de.Code != domain.CodeWebOnly || de.Reason != "person_only" {
			t.Fatalf("an Agent answers a person-only question = %d %s", rec.Code, rec.Body)
		}
	}
	if rec := e.do("POST", "/v1/items/"+person+"/decide", `{"choice":"A"}`, e.web); rec.Code != 200 || e.get(person).Ask.Resolution.ResolvedVia != "web" {
		t.Fatalf("owner answers = %d %s", rec.Code, rec.Body)
	}

	tradeoff := e.asked("", wrk)
	if rec := e.do("POST", "/v1/items/"+tradeoff+"/decide", `{"choice":"A"}`, closed); rec.Code != 403 || errBody(t, rec).Code != domain.CodeTierClosed {
		t.Fatalf("an Agent without decide answers owner.tradeoff = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+tradeoff+"/decide", `{"choice":"A"}`, open); rec.Code != 200 || e.get(tradeoff).Ask.Resolution.ResolvedVia != kdec.ViaAgent {
		t.Fatalf("an Agent with decide answers owner.tradeoff = %d %s", rec.Code, rec.Body)
	}

	id := e.ownerAsked()
	rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, closed)
	if de := errBody(t, rec); rec.Code != 403 || de.Code != domain.CodeTierClosed || de.WebURL == nil || *de.WebURL != webBase+"/items/"+id {
		t.Fatalf("decide with tier closed = %d %s", rec.Code, rec.Body)
	}
	if e.get(id).Ask.Resolution != nil {
		t.Fatal("a refused answer must not resolve")
	}
	if rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, open); rec.Code != 200 {
		t.Fatalf("decide = %d %s", rec.Code, rec.Body)
	}
	it := e.get(id)
	if it.Phase != domain.PhaseOpen || it.Ask.Resolution == nil || it.Ask.Resolution.Choice != "A" || it.Ask.Resolution.ResolvedVia != kdec.ViaAgent {
		t.Fatalf("after decide: %+v", it.Ask.Resolution)
	}

	// 后到的回答（含 Web 本人）返回 6，已生效的结果不变。
	rec = e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"B"}`, e.web)
	if rec.Code != 409 || errBody(t, rec).Code != domain.CodeConflict {
		t.Fatalf("second answer = %d %s", rec.Code, rec.Body)
	}
	if e.get(id).Ask.Resolution.Choice != "A" {
		t.Fatal("first answer must stand")
	}
}

// Web 本人直接回答记 web，证据可走请求头；Idempotency-Key 重放不重复写入。
func TestDecideOnWebWithHeadersAndIdempotency(t *testing.T) {
	e := setup(t)
	wrk := e.token(auth.Worker, "wrk1")
	id := e.asked("", wrk)
	mod := both(e.web, hdr("Idempotency-Key", "k1", "If-Match", `"2"`))
	rec := e.do("POST", "/v1/items/"+id+"/decide", `{"text":"x"}`, mod) // 此决策不收自由文本
	if rec.Code != 400 {
		t.Fatalf("free text on option-only ask = %d %s", rec.Code, rec.Body)
	}
	first := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"B"}`, mod)
	again := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"B"}`, mod)
	var f, a struct {
		ID       string
		Version  int64
		Replayed bool
	}
	_ = json.Unmarshal(first.Body.Bytes(), &f)
	_ = json.Unmarshal(again.Body.Bytes(), &a)
	if first.Code != 200 || f.ID != id || f.Replayed || again.Code != 200 || !a.Replayed || a.Version != f.Version {
		t.Fatalf("first = %d %s, replay = %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	it := e.get(id)
	if it.Phase != domain.PhaseDropped || it.Ask.Resolution.ResolvedVia != "web" {
		t.Fatalf("option B drops the item via web: %+v", it)
	}
	// 过期的 If-Match 返回 409。
	id2 := e.asked("", wrk)
	if rec := e.do("POST", "/v1/items/"+id2+"/decide", `{"choice":"A"}`, both(e.web, hdr("If-Match", "1"))); rec.Code != 409 {
		t.Fatalf("stale If-Match = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id2+"/decide", `{"choice":"A"}`, both(e.web, hdr("If-Match", "abc"))); rec.Code != 400 {
		t.Fatalf("bad If-Match = %d %s", rec.Code, rec.Body)
	}
}

// 回答的范围与档位：observer 在钥匙范围外（4）；只整理的 Agent 是 23；本人在 Web 直接生效。
func TestDecidePermission(t *testing.T) {
	e := setup(t)
	dlg, obs := e.agent("agent_a", policy.DefaultCard()), e.token(auth.Observer, "")
	id := e.ownerAsked()
	if rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, obs); rec.Code != 403 || errBody(t, rec).Code != domain.CodePermissionDenied {
		t.Fatalf("observer = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, dlg); rec.Code != 403 || errBody(t, rec).Code != domain.CodeTierClosed {
		t.Fatalf("organize-only Agent = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, e.web); rec.Code != 200 {
		t.Fatalf("owner on Web = %d %s", rec.Code, rec.Body)
	}
}

// ask 的授权与状态：观察者不能提问（4）；已有未决请求不能再问（6）；他人的事项 worker 不能问。
func TestAskAuthorizationAndState(t *testing.T) {
	e := setup(t)
	wrk, other, obs := e.token(auth.Worker, "wrk1"), e.token(auth.Worker, "wrk2"), e.token(auth.Observer, "")
	id := e.item(`{"kind":"task","title":"t","phase":"open","assignee":"wrk1"}`)
	if rec := e.do("POST", "/v1/items/"+id+"/ask", askBody, obs); rec.Code != 403 {
		t.Fatalf("observer ask = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/ask", askBody, other); rec.Code != 403 {
		t.Fatalf("other worker ask = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/ask", `{"ask":{"question":""}}`, wrk); rec.Code != 400 {
		t.Fatalf("empty question = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/ask", askBody, wrk); rec.Code != 200 {
		t.Fatalf("ask = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/ask", askBody, wrk); rec.Code != 409 {
		t.Fatalf("second ask = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/nope/ask", askBody, wrk); rec.Code != 404 {
		t.Fatalf("missing item = %d %s", rec.Code, rec.Body)
	}
}

// flow-proposal-triage：接受与丢弃建议是二档：worker 对别人的建议在范围外（4），只整理的 Agent 为 23，
// 放开拍板的 Agent 与 Web 本人直接生效；已处理的建议再处理为 6。
func TestAcceptAndDismissProposal(t *testing.T) {
	e := setup(t)
	wrk, closed, open := e.token(auth.Worker, "wrk1"), e.token(auth.Delegate, ""), e.agent("agent_a", policy.DefaultCard().With(policy.GroupDecide))
	a := e.item(`{"kind":"task","title":"a"}`)
	d := e.item(`{"kind":"task","title":"d"}`)
	if e.get(a).Phase != domain.PhaseProposed {
		t.Fatal("setup: items start as proposals")
	}
	if rec := e.do("POST", "/v1/items/"+a+"/accept", `{}`, closed); rec.Code != 403 || errBody(t, rec).Code != domain.CodeTierClosed {
		t.Fatalf("accept with tier closed = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+a+"/accept", `{}`, wrk); rec.Code != 403 || errBody(t, rec).Code != domain.CodePermissionDenied {
		t.Fatalf("worker accept = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+a+"/accept", `{}`, open); rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/items/"+d+"/dismiss", `{"reason":"not now"}`, e.web); rec.Code != 200 {
		t.Fatalf("dismiss = %d %s", rec.Code, rec.Body)
	}
	if e.get(a).Phase != domain.PhaseOpen || e.get(d).Phase != domain.PhaseDropped {
		t.Fatal("accept opens, dismiss drops")
	}
	if rec := e.do("POST", "/v1/items/"+a+"/dismiss", `{}`, e.web); rec.Code != 409 {
		t.Fatalf("dismiss after accept = %d %s", rec.Code, rec.Body)
	}
}

// 输入严格性：URL 提供 id；体必须是单个 JSON 对象；未知字段与重复键都是 400，且不改动事项。
func TestStrictInput(t *testing.T) {
	e := setup(t)
	wrk := e.token(auth.Worker, "wrk1")
	id := e.asked("", wrk)
	for _, body := range []string{`{"choice":"A","id":"other"}`, `{"choice":"A","ID":"other"}`, `null`, `[]`,
		`{"choice":"A"} {}`, `{"choice":"A","bogus":1}`, `{"choice":"A","choice":"B","text":"x"}`} {
		if rec := e.do("POST", "/v1/items/"+id+"/decide", body, e.web); rec.Code != 400 {
			t.Errorf("%s = %d %s, want 400", body, rec.Code, rec.Body)
		}
	}
	if it := e.get(id); it.Phase != domain.PhaseNeedsInput || it.Ask.Resolution != nil {
		t.Fatalf("rejected writes changed state: %+v", it)
	}
	if rec := e.do("POST", "/v1/items/"+id+"/decide", `{"choice":"A"}`, nil); rec.Code != 401 {
		t.Fatalf("anonymous = %d", rec.Code)
	}
}

// webBase 为空时链接取请求的 Host。
func TestWebURLFallsBackToHost(t *testing.T) {
	h := &handlers{}
	r := httptest.NewRequest("POST", "/v1/items/itm_1/decide", nil)
	r.SetPathValue("id", "itm_1")
	r.Host = "127.0.0.1:7777"
	if got := h.webURL(r); got != "http://127.0.0.1:7777/items/itm_1" {
		t.Fatalf("got %q", got)
	}
}
