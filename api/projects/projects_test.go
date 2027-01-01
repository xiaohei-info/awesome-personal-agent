package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apiitems "github.com/xiaohei-info/awesome-personal-agent/api/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	km "github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	kp "github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
	_ "modernc.org/sqlite"
)

const ownerPW = "correct horse battery"

// loadedPacks stands in for the pack loader: two packs whose playbooks declare overlapping roles.
type loadedPacks []*kpacks.Pack

func (l loadedPacks) List() []*kpacks.Pack { return l }

var testPacks = loadedPacks{
	{Name: "a", Playbooks: []kpacks.Playbook{{ID: "x", Roles: map[string]kpacks.Role{"reviewer": {}, "implementer": {}}}}},
	{Name: "b", Playbooks: []kpacks.Playbook{{ID: "y", Roles: map[string]kpacks.Role{"implementer": {}, "custom_role": {}}}}},
}

type env struct {
	t   *testing.T
	st  *store.Store
	au  *auth.Auth
	srv *core.Server
}

func setup(t *testing.T) *env { return setupWithPacks(t, testPacks) }

func setupWithPacks(t *testing.T, ps PackSource) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, kp.Module, core.Module, clock.Module, kitems.Module, km.Module, registry.Module, runner.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	x := command.New(st, nil)
	if err := kp.Register(x); err != nil {
		t.Fatal(err)
	}
	if err := kitems.Register(x, nil); err != nil {
		t.Fatal(err)
	}
	au := auth.New(nil)
	if err := st.Update(context.Background(), func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	srv, err := core.New(core.Deps{Store: st, Auth: au, Groups: []core.RouteGroup{Routes(st, x, ps), apiitems.Routes(x, st)}})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, st: st, au: au, srv: srv}
}

func (e *env) token(kind auth.Kind) string {
	e.t.Helper()
	var secret string
	spec := auth.Spec{Kind: kind}
	if kind == auth.Ext || kind == auth.Webhook {
		spec.Scope = "src_1"
	}
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		_, s, err := e.au.Issue(tx, spec)
		secret = s
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return secret
}

type resp struct{ *httptest.ResponseRecorder }

func (r resp) into(v any) {
	if err := json.Unmarshal(r.Body.Bytes(), v); err != nil {
		panic("not json: " + r.Body.String())
	}
}

func (r resp) code() string {
	var m struct{ Code string }
	r.into(&m)
	return m.Code
}

func (e *env) do(secret, method, path, body string, hdr ...string) resp {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("X-APA-Session", "s1")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return resp{rec}
}

func (e *env) project(secret, id string) domain.Project {
	e.t.Helper()
	r := e.do(secret, "GET", "/v1/projects/"+id, "")
	if r.Code != 200 {
		e.t.Fatalf("get %s: %d %s", id, r.Code, r.Body)
	}
	var p domain.Project
	r.into(&p)
	return p
}

// create 以 delegate 建项目，返回 id。
func (e *env) create(dlg string) string {
	e.t.Helper()
	r := e.do(dlg, "POST", "/v1/projects", `{"name":"Work","intro":"x","tags":["a"]}`)
	if r.Code != 201 {
		e.t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	var p domain.Project
	r.into(&p)
	return p.ID
}

func TestProjectCRUDAndPermissions(t *testing.T) {
	e := setup(t)
	obs, wrk, dlg := e.token(auth.Observer), e.token(auth.Worker), e.token(auth.Delegate)

	if r := e.do(wrk, "POST", "/v1/projects", `{"name":"n"}`); r.Code != 403 || r.code() != "permission_denied" {
		t.Fatalf("worker create must be denied: %d %s", r.Code, r.Body)
	}
	if r := e.do("", "GET", "/v1/projects", ""); r.Code != 401 {
		t.Fatalf("anonymous list: %d", r.Code)
	}
	id := e.create(dlg)
	p := e.project(obs, id)
	if p.Name != "Work" || p.Status != domain.ProjectActive || p.AllowedExecutors != nil {
		t.Fatalf("created project: %+v", p)
	}

	r := e.do(dlg, "PATCH", "/v1/projects/"+id, `{"name":"Renamed","status":"paused"}`)
	if r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if p := e.project(obs, id); p.Name != "Renamed" || p.Status != domain.ProjectPaused || p.Intro != "x" {
		t.Fatalf("patched project: %+v", p)
	}
	if r := e.do(obs, "PATCH", "/v1/projects/"+id, `{"name":"z"}`); r.Code != 403 {
		t.Fatalf("observer patch: %d", r.Code)
	}
	if r := e.do(dlg, "PATCH", "/v1/projects/"+id, `{}`); r.Code != 400 {
		t.Fatalf("empty patch: %d", r.Code)
	}
	if r := e.do(dlg, "PATCH", "/v1/projects/"+id, `{"bogus":1}`); r.Code != 400 {
		t.Fatalf("unknown field: %d", r.Code)
	}
	if r := e.do(obs, "GET", "/v1/projects/prj_missing", ""); r.Code != 404 {
		t.Fatalf("missing project: %d", r.Code)
	}

	var list struct{ Projects []domain.Project }
	lr := e.do(obs, "GET", "/v1/projects", "")
	lr.into(&list)
	if lr.Code != 200 || len(list.Projects) != 1 || list.Projects[0].ID != id {
		t.Fatalf("list: %d %s", lr.Code, lr.Body)
	}
}

func TestCreateIsIdempotentWithKey(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	a := e.do(dlg, "POST", "/v1/projects", `{"name":"Once"}`, "Idempotency-Key", "k1")
	b := e.do(dlg, "POST", "/v1/projects", `{"name":"Once"}`, "Idempotency-Key", "k1")
	var pa, pb domain.Project
	a.into(&pa)
	b.into(&pb)
	if a.Code != 201 || b.Code != 201 || pa.ID != pb.ID {
		t.Fatalf("replay must return the first project: %s / %s", a.Body, b.Body)
	}
	var list struct{ Projects []domain.Project }
	e.do(dlg, "GET", "/v1/projects", "").into(&list)
	if len(list.Projects) != 1 {
		t.Fatalf("replay must not create twice: %d", len(list.Projects))
	}
}

// 普通 PATCH / POST 带 allowed_executors 一律被拒绝；名单不变。
func TestAllowedExecutorsCannotBeWrittenThroughProjectRoutes(t *testing.T) {
	e := setup(t)
	dlg, wrk := e.token(auth.Delegate), e.token(auth.Worker)
	id := e.create(dlg)
	body := `{"name":"x","allowed_executors":["evil.host"]}`

	if r := e.do(dlg, "PATCH", "/v1/projects/"+id, body); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate PATCH with allowed_executors needs the agents group: %d %s", r.Code, r.Body)
	}
	if r := e.do(wrk, "PATCH", "/v1/projects/"+id, body); r.Code != 403 || r.code() != "permission_denied" {
		t.Fatalf("worker PATCH with allowed_executors is out of scope: %d %s", r.Code, r.Body)
	}
	if r := e.do(dlg, "POST", "/v1/projects", `{"name":"y","allowed_executors":[]}`); r.Code != 400 {
		t.Fatalf("POST with allowed_executors: %d %s", r.Code, r.Body)
	}
	if p := e.project(dlg, id); p.AllowedExecutors != nil || p.Name != "Work" {
		t.Fatalf("rejected request must change nothing: %+v", p)
	}
	// 内核管线为 delegate 的尝试留拒绝事件。
	var rejected int
	if err := e.st.View(context.Background(), func(tx *store.Tx) error {
		es, err := eventlog.Read(tx, 0, 1000)
		for _, en := range es {
			if en.Event.Type == domain.EvCommandRejected && en.Event.Object == id {
				rejected++
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rejected != 2 { // 硬线拒绝一律留痕：delegate 与 worker 的 PATCH 各一条
		t.Fatalf("want exactly 2 rejection events, got %d", rejected)
	}
}

// web 以本人 Web 会话（登录即刚验过口令）发请求。
func (e *env) web(method, path, body string) resp {
	login := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"password":"`+ownerPW+`"}`))
	login.RemoteAddr = "127.0.0.1:50000"
	lrec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(lrec, login)
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	resp{lrec}.into(&out)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.AddCookie(lrec.Result().Cookies()[0])
	req.Header.Set(core.CSRFHeader, out.CSRF)
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return resp{rec}
}

func TestWebOwnerPatchWithAllowedExecutorsIsStillRejected(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	id := e.create(dlg)

	login := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"password":"`+ownerPW+`"}`))
	login.RemoteAddr = "127.0.0.1:50000" // plain-HTTP login is only accepted from this host
	lrec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(lrec, login)
	lr := resp{lrec}
	if lr.Code != 200 {
		t.Fatalf("login: %d %s", lr.Code, lr.Body)
	}
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	lr.into(&out)
	req := httptest.NewRequest("PATCH", "/v1/projects/"+id, strings.NewReader(`{"allowed_executors":[]}`))
	req.AddCookie(lr.Result().Cookies()[0])
	req.Header.Set(core.CSRFHeader, out.CSRF)
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "settings/projects/") {
		t.Fatalf("web PATCH must point to the settings route: %d %s", rec.Code, rec.Body)
	}
	if p := e.project(dlg, id); p.AllowedExecutors != nil {
		t.Fatalf("allowed_executors changed: %+v", p.AllowedExecutors)
	}
}

func TestReposWorkerEditsCheckoutsOwnerEditsRemotes(t *testing.T) {
	e := setup(t)
	dlg, wrk, obs := e.token(auth.Delegate), e.token(auth.Worker), e.token(auth.Observer)
	id := e.create(dlg)
	path := "/v1/projects/" + id + "/repos"
	const remote = "git@github.com:me/app.git"

	// worker 不能增删远程地址
	for _, body := range []string{
		`{"op":"add_remote","remote":"` + remote + `"}`,
		`{"op":"remove_remote","remote":"` + remote + `"}`,
	} {
		if r := e.do(wrk, "POST", path, body); r.Code != 403 {
			t.Fatalf("worker %s: %d %s", body, r.Code, r.Body)
		}
	}
	// 远程仓库属"Agent 与执行者配置"：没开这一组的 delegate 是 23，Web 本人能增删。
	if r := e.do(dlg, "POST", path, `{"op":"add_remote","remote":"`+remote+`"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate add_remote: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", path, `{"op":"add_remote","remote":"`+remote+`"}`); r.Code != 200 {
		t.Fatalf("web add_remote: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", path, `{"op":"add_remote","remote":"`+remote+`"}`); r.Code != 409 {
		t.Fatalf("duplicate remote: %d %s", r.Code, r.Body)
	}
	// 基线分支与远程地址同组；空串清除
	for _, base := range []string{"feature/x", ""} {
		body := `{"op":"update_remote","remote":"` + remote + `","base":"` + base + `"}`
		if r := e.do(dlg, "POST", path, body); r.Code != 403 || r.code() != "tier_closed" {
			t.Fatalf("delegate update_remote: %d %s", r.Code, r.Body)
		}
		var p domain.Project
		r := e.web("POST", path, body)
		if r.into(&p); r.Code != 200 || p.Repos[0].Base != base {
			t.Fatalf("web update_remote %q: %d %s", base, r.Code, r.Body)
		}
	}
	// worker 可增改本机检出
	co := `{"op":"set_checkout","remote":"` + remote + `","host":"mac","path":"/src/app"}`
	r := e.do(wrk, "POST", path, co)
	var p domain.Project
	r.into(&p)
	if r.Code != 200 || len(p.Repos) != 1 || len(p.Repos[0].Checkouts) != 1 || p.Repos[0].Checkouts[0].Path != "/src/app" {
		t.Fatalf("worker set_checkout: %d %s", r.Code, r.Body)
	}
	if r := e.do(wrk, "POST", path, `{"op":"set_checkout","remote":"`+remote+`","host":"mac","path":"relative"}`); r.Code != 400 {
		t.Fatalf("relative path: %d", r.Code)
	}
	if r := e.do(obs, "POST", path, co); r.Code != 403 {
		t.Fatalf("observer set_checkout: %d", r.Code)
	}
	if r := e.do(wrk, "POST", path, `{"op":"nope"}`); r.Code != 400 {
		t.Fatalf("unknown op: %d", r.Code)
	}
	if r := e.do(wrk, "POST", path, `{"remote":"x"}`); r.Code != 400 {
		t.Fatalf("missing op: %d", r.Code)
	}
	if r := e.do(wrk, "POST", "/v1/projects/prj_missing/repos", co); r.Code != 404 {
		t.Fatalf("missing project: %d", r.Code)
	}
	if r := e.do(wrk, "POST", path, `{"op":"remove_checkout","remote":"`+remote+`","host":"mac","path":"/src/app"}`); r.Code != 200 {
		t.Fatalf("remove_checkout: %d %s", r.Code, r.Body)
	}
	if got := e.project(obs, id); len(got.Repos[0].Checkouts) != 0 {
		t.Fatalf("checkout not removed: %+v", got.Repos)
	}
	if r := e.do(dlg, "POST", path, `{"op":"remove_remote","remote":"`+remote+`"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate remove_remote: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", path, `{"op":"remove_remote","remote":"`+remote+`"}`); r.Code != 200 {
		t.Fatalf("remove_remote: %d %s", r.Code, r.Body)
	}
	if got := e.project(obs, id); len(got.Repos) != 0 {
		t.Fatalf("remote not removed: %+v", got.Repos)
	}
}

func TestResolveMapsDirectoryToProject(t *testing.T) {
	e := setup(t)
	dlg, wrk, obs := e.token(auth.Delegate), e.token(auth.Worker), e.token(auth.Observer)
	id := e.create(dlg)
	path := "/v1/projects/" + id + "/repos"
	e.web("POST", path, `{"op":"add_remote","remote":"git@h:a/b.git"}`)
	e.do(wrk, "POST", path, `{"op":"set_checkout","remote":"git@h:a/b.git","host":"mac","path":"/src/app"}`)

	resolve := func(q string) (int, struct{ Project *domain.Project }) {
		r := e.do(obs, "GET", "/v1/projects/resolve?"+q, "")
		var out struct{ Project *domain.Project }
		r.into(&out)
		return r.Code, out
	}
	if c, out := resolve("path=/src/app/pkg/x&host=mac"); c != 200 || out.Project == nil || out.Project.ID != id {
		t.Fatalf("inside checkout: %d %+v", c, out)
	}
	if c, out := resolve("path=/src/other&host=mac"); c != 200 || out.Project != nil {
		t.Fatalf("outside checkout must be no project: %d %+v", c, out)
	}
	if c, out := resolve("path=/src/app&host=other"); c != 200 || out.Project != nil {
		t.Fatalf("other host must not match: %d %+v", c, out)
	}
	if c, out := resolve("project=" + id); c != 200 || out.Project == nil {
		t.Fatalf("explicit project: %d %+v", c, out)
	}
	if c, _ := resolve("project=prj_missing"); c != 404 {
		t.Fatalf("explicit missing project must not fall back: %d", c)
	}
	if c, _ := resolve("path=/src/app"); c != 400 {
		t.Fatalf("path without host: %d", c)
	}
	if c, _ := resolve("path=rel&host=mac"); c != 400 {
		t.Fatalf("relative path: %d", c)
	}
}

func TestMethodsOutsideContractAreNotRouted(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	if r := e.do(dlg, "DELETE", "/v1/projects/prj_x", ""); r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE: %d", r.Code)
	}
}

// ext 与 webhook 凭据另有用途，不能读项目账本（与 api/items 一致）。
func TestExtAndWebhookCredentialsCannotReadProjects(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	id := e.create(dlg)
	for _, kind := range []auth.Kind{auth.Ext, auth.Webhook} {
		tok := e.token(kind)
		for _, path := range []string{"/v1/projects", "/v1/projects/" + id, "/v1/projects/resolve?project=" + id} {
			r := e.do(tok, "GET", path, "")
			if r.Code != 403 || r.code() != "permission_denied" || strings.Contains(r.Body.String(), "Work") {
				t.Fatalf("%s GET %s: %d %s", kind, path, r.Code, r.Body)
			}
		}
	}
	for _, kind := range []auth.Kind{auth.Observer, auth.Worker, auth.Delegate} {
		if r := e.do(e.token(kind), "GET", "/v1/projects/"+id, ""); r.Code != 200 {
			t.Fatalf("%s must still read: %d", kind, r.Code)
		}
	}
}

// 项目卡片（§12.1）：列表带各阶段条数与最近活动日；单个项目另带最近变更（不含已放弃）与材料条数。
func TestProjectCardsCountItems(t *testing.T) {
	e := setup(t)
	dlg, obs := e.token(auth.Delegate), e.token(auth.Observer)
	id := e.create(dlg)
	for _, ph := range []string{"open", "open", "done", "dropped"} {
		if r := e.web("POST", "/v1/items", `{"kind":"task","title":"t-`+ph+`","phase":"`+ph+`","project":"`+id+`"}`); r.Code != 201 {
			t.Fatalf("item: %d %s", r.Code, r.Body)
		}
	}
	var l struct {
		Cards map[string]Card `json:"cards"`
	}
	e.do(obs, "GET", "/v1/projects", "").into(&l)
	if c := l.Cards[id]; c.Counts["open"] != 2 || c.Counts["done"] != 1 || c.Counts["dropped"] != 1 || c.LastActivity == "" || c.Recent != nil {
		t.Fatalf("list card: %+v", c)
	}
	var one struct {
		Name string
		Card Card `json:"card"`
	}
	e.do(obs, "GET", "/v1/projects/"+id, "").into(&one)
	if one.Name != "Work" || len(one.Card.Recent) != 3 || one.Card.Materials == nil || *one.Card.Materials != 0 {
		t.Fatalf("show card: %+v", one)
	}
}

// PUT /settings/projects/{id}/automation replaces the project's autonomy overrides as a whole, so the field must be
// sent: an empty body or an unknown field is 400 and leaves the overrides as they were; {"autonomy": {}} clears them.
func TestAutomationPutNeedsTheAutonomyField(t *testing.T) {
	e := setup(t)
	id := e.create(e.token(auth.Delegate))
	path := "/v1/settings/projects/" + id + "/automation"
	rows := func() map[string]string {
		t.Helper()
		r := e.web("GET", path, "")
		var out struct {
			Autonomy map[string]string `json:"autonomy"`
		}
		if r.Code != 200 {
			t.Fatalf("get: %d %s", r.Code, r.Body)
		}
		r.into(&out)
		return out.Autonomy
	}
	if r := e.web("PUT", path, `{"autonomy":{"merge_own":"auto"}}`); r.Code != 200 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	for _, bad := range []string{`{}`, `{"autonomy":null}`, `{"autonomy":{"merge_own":"owner"},"rows":{}}`, `{"rows":{"merge_own":"owner"}}`} {
		if r := e.web("PUT", path, bad); r.Code != 400 {
			t.Fatalf("%s: %d %s", bad, r.Code, r.Body)
		}
		if got := rows(); got["merge_own"] != "auto" || len(got) != 1 {
			t.Fatalf("%s changed the overrides: %v", bad, got)
		}
	}
	if r := e.web("PUT", path, `{"autonomy":{}}`); r.Code != 200 {
		t.Fatalf("clear: %d %s", r.Code, r.Body)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("not cleared: %v", got)
	}
}

// PUT /settings/projects/{id}/automation also takes the role mapping, the small-change rule and the release train
// (W29, §6.5): GET gives them with the defaults filled in under effective and the loaded playbooks' roles under
// known_roles; an executor the project does not allow is
// exit code 21 (403) and changes nothing; a bad path pattern is 400; a field left out is cleared.
func TestAutomationPlaybookSettings(t *testing.T) {
	e := setup(t)
	id := e.create(e.token(auth.Delegate))
	path := "/v1/settings/projects/" + id + "/automation"
	full := `{"autonomy":{"deploy":"owner"},"role_executor":{"implementer":"exe-a","reviewer":["exe-a","exe-b"]},` +
		`"small_change":{"core_paths":["kernel/**"],"max_files":5},"release_train":{"quiet_min":45,"runtime_paths":["deploy/**"]}}`
	if r := e.web("PUT", path, full); r.Code != 200 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	var got struct {
		KnownRoles   []string             `json:"known_roles"`
		RoleExecutor map[string]any       `json:"role_executor"`
		SmallChange  *domain.SmallChange  `json:"small_change"`
		ReleaseTrain *domain.ReleaseTrain `json:"release_train"`
		Effective    struct {
			SmallChange  domain.SmallChange  `json:"small_change"`
			ReleaseTrain domain.ReleaseTrain `json:"release_train"`
		} `json:"effective"`
	}
	e.web("GET", path, "").into(&got)
	// known_roles: the roles the loaded playbooks declare, deduplicated and sorted, for the page to offer.
	if want := []string{"custom_role", "implementer", "reviewer"}; !slices.Equal(got.KnownRoles, want) {
		t.Fatalf("known_roles %v, want %v", got.KnownRoles, want)
	}
	// A pool of one reads back as the single executor id (as before pools), a longer one as the ordered list.
	if got.RoleExecutor["implementer"] != "exe-a" || fmt.Sprint(got.RoleExecutor["reviewer"]) != "[exe-a exe-b]" || got.SmallChange.MaxFiles != 5 || got.Effective.SmallChange.MaxLines != 300 ||
		got.Effective.ReleaseTrain.QuietMin != 45 || got.Effective.ReleaseTrain.MaxWaitHours != 24 || got.Effective.ReleaseTrain.Playbook != "release" {
		t.Fatalf("automation: %+v", got)
	}
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE projects SET allowed_executors = '["exe-b"]' WHERE id = ?`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, roles := range []string{`{"implementer":"exe-a"}`, `{"implementer":["exe-b","exe-a"]}`} {
		if r := e.web("PUT", path, `{"autonomy":{},"role_executor":`+roles+`}`); r.Code != 403 || r.code() != "executor_not_allowed" {
			t.Fatalf("a role pool with an executor the project does not allow %s: %d %s", roles, r.Code, r.Body)
		}
	}
	if r := e.web("PUT", path, `{"autonomy":{},"small_change":{"core_paths":["a/["]}}`); r.Code != 400 {
		t.Fatalf("bad path pattern: %d %s", r.Code, r.Body)
	}
	e.web("GET", path, "").into(&got)
	if got.RoleExecutor["implementer"] != "exe-a" {
		t.Fatal("a refused PUT changed the settings")
	}
	if r := e.web("PUT", path, `{"autonomy":{}}`); r.Code != 200 {
		t.Fatalf("clear: %d %s", r.Code, r.Body)
	}
	var cleared struct {
		RoleExecutor map[string]any       `json:"role_executor"`
		SmallChange  *domain.SmallChange  `json:"small_change"`
		ReleaseTrain *domain.ReleaseTrain `json:"release_train"`
	}
	e.web("GET", path, "").into(&cleared)
	if len(cleared.RoleExecutor) != 0 || cleared.SmallChange != nil || cleared.ReleaseTrain != nil {
		t.Fatalf("not cleared: %+v", cleared)
	}
}

// An Agent proposes the automation settings through PUT /projects/{id}/automation-draft (W29, §6.5): the owner's GET
// shows the draft beside the unchanged settings, PUT /settings/... with the draft id confirms the (edited) settings, and
// DELETE ...?draft= discards a draft. Fields of the other route are 400.
func TestAutomationDraftRoutes(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	id := e.create(dlg)
	settings, draftPath := "/v1/settings/projects/"+id+"/automation", "/v1/projects/"+id+"/automation-draft"
	type doc struct {
		Autonomy map[string]string `json:"autonomy"`
		Draft    *struct {
			ID       string            `json:"id"`
			Autonomy map[string]string `json:"autonomy"`
			Reason   string            `json:"reason"`
		} `json:"draft"`
	}
	read := func() doc {
		t.Helper()
		var d doc
		if r := e.web("GET", settings, ""); r.Code != 200 {
			t.Fatalf("get: %d %s", r.Code, r.Body)
		} else {
			r.into(&d)
		}
		return d
	}
	if r := e.do(dlg, "PUT", draftPath, `{"autonomy":{"deploy":"owner"},"draft":"drf_x","reason":"r"}`); r.Code != 400 {
		t.Fatalf("a draft carrying draft: %d %s", r.Code, r.Body)
	}
	if r := e.web("PUT", settings, `{"autonomy":{},"reason":"r"}`); r.Code != 400 {
		t.Fatalf("settings carrying reason: %d %s", r.Code, r.Body)
	}
	var put doc
	if r := e.do(dlg, "PUT", draftPath, `{"autonomy":{"deploy":"owner","merge_own":"auto"},"reason":"keep deploys asked"}`); r.Code != 200 {
		t.Fatalf("propose: %d %s", r.Code, r.Body)
	} else {
		r.into(&put)
	}
	got := read()
	if put.Draft == nil || got.Draft == nil || got.Draft.ID != put.Draft.ID || got.Draft.Reason != "keep deploys asked" || len(got.Autonomy) != 0 {
		t.Fatalf("draft pending beside unchanged settings: %+v %+v", put, got)
	}
	if r := e.web("PUT", settings, `{"autonomy":{"deploy":"owner"},"draft":"`+got.Draft.ID+`"}`); r.Code != 200 {
		t.Fatalf("confirm: %d %s", r.Code, r.Body)
	}
	if got := read(); got.Draft != nil || got.Autonomy["deploy"] != "owner" || len(got.Autonomy) != 1 {
		t.Fatalf("after confirm: %+v", got)
	}
	e.do(dlg, "PUT", draftPath, `{"autonomy":{},"reason":"clear"}`).into(&put)
	if r := e.web("DELETE", draftPath+"?draft="+put.Draft.ID, ""); r.Code != 200 {
		t.Fatalf("discard: %d %s", r.Code, r.Body)
	}
	if got := read(); got.Draft != nil || got.Autonomy["deploy"] != "owner" {
		t.Fatalf("after discard: %+v", got)
	}
}

// GET /settings/projects/{id}/automation returns the built-in flow@2.0.0 automation_presets ({id, title, role_executor, note})
// and keeps the route owner-only (Agents still get 403 hard_line).
func TestAutomationPresetsAndAuth(t *testing.T) {
	ld := kpacks.New(kpacks.Options{Builtin: rootpacks.FS, Kinds: kitems.NewKinds()})
	if rej, err := ld.Load(); err != nil || len(rej) > 0 {
		t.Fatalf("load builtin packs: rej=%v err=%v", rej, err)
	}
	e := setupWithPacks(t, ld)
	id := e.create(e.token(auth.Delegate))
	path := "/v1/settings/projects/" + id + "/automation"

	for _, kind := range []auth.Kind{auth.Observer, auth.Worker, auth.Delegate} {
		r := e.do(e.token(kind), "GET", path, "")
		var body struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		r.into(&body)
		if r.Code != 403 || body.Code != "web_only" || body.Reason != "hard_line" {
			t.Fatalf("%s GET automation: %d %s", kind, r.Code, r.Body)
		}
	}

	r := e.web("GET", path, "")
	if r.Code != 200 {
		t.Fatalf("owner GET automation: %d %s", r.Code, r.Body)
	}
	var got struct {
		Presets []kpacks.AutomationPreset `json:"automation_presets"`
	}
	r.into(&got)
	if len(got.Presets) != 2 || got.Presets[0].ID != "verify-ci" || got.Presets[1].ID != "verify-local" {
		t.Fatalf("presets = %+v", got.Presets)
	}
	for _, pr := range got.Presets {
		if pr.Title == "" || pr.Note == "" || len(pr.RoleExecutor["verifier"]) != 1 || !slices.Equal(pr.RoleExecutor["integrator"], []string{"merge-git"}) {
			t.Fatalf("unexpected preset shape: %+v", pr)
		}
	}
}
