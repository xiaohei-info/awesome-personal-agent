package sources

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apifollowmsg "github.com/xiaohei-info/awesome-personal-agent/api/followmsg"
	apisearch "github.com/xiaohei-info/awesome-personal-agent/api/search"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/search"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/webhook"
	_ "modernc.org/sqlite"
)

const ownerPW = "correct horse battery"

type fakePacks struct{}

func (fakePacks) List() []*packs.Pack {
	return []*packs.Pack{{Name: "hooks", WebhookSchemes: []packs.WebhookScheme{
		{ID: "shared", SignatureHeader: "X-Hook-Key", Algorithm: "token", DeliveryIDHeader: "X-Delivery"},
		{ID: "signed", SignatureHeader: "X-Sig", SignaturePrefix: "sha256=", Algorithm: "hmac-sha256", DeliveryIDHeader: "X-Delivery"},
	}}}
}

// noJudge：转建议不调判断型。
type noJudge struct{}

func (noJudge) Judge(context.Context, direct.JudgeCall) (direct.Verdict, error) {
	panic("judge must not be called")
}

type env struct {
	t     *testing.T
	st    *store.Store
	au    *auth.Auth
	srv   *core.Server
	wh    *webhook.Service
	x     *command.Executor
	now   time.Time
	dir   string // 账本目录
	keys  string // HMAC 接收密钥文件目录
	blobs string // 内容寻址附件目录（GET /storage 读它）
	// 附件取回的装配方替身（真实的外呼调用器在 cli/serve 里端到端测）：canFetch 是声明了 fetch 的来源，fetcher 是 fetch 模式的运行。
	canFetch map[string]bool
	fetcher  func(s domain.Source, ev domain.SourceEvent, n int, att runner.AttachmentRef) ([]byte, error)
}

func (e *env) clock() time.Time { return e.now }

func setup(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, core.Module, registry.Module, webhook.Module,
		projects.Module, clock.Module, items.Module, runner.Module, rules.Module, proc.Module, materials.Module, search.Module, executors.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	st, err := store.Open(dir, reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, now: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), dir: dir, keys: filepath.Join(t.TempDir(), "webhook-keys"), blobs: t.TempDir()}
	x := command.New(st, e.clock)
	e.x = x
	e.au = auth.New(e.clock)
	if err := registry.Register(x, registry.Options{Bundled: []string{"fetch-feed"}, Declared: declared}); err != nil {
		t.Fatal(err)
	}
	if err := executors.Register(x, executors.Options{}); err != nil {
		t.Fatal(err)
	}
	e.wh, err = webhook.New(webhook.Options{Store: st, Exec: x, Packs: fakePacks{}, Auth: e.au, Secrets: webhook.KeyFiles{Dir: e.keys, Auth: e.au}, Now: e.clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.wh.Wait)
	if err := items.Register(x, items.NewKinds()); err != nil {
		t.Fatal(err)
	}
	in, err := inbound.New(inbound.Options{Store: st, Exec: x, Packs: fakePacks{}, Judge: noJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Register(x); err != nil {
		t.Fatal(err)
	}
	rn, err := runner.New(runner.Options{Store: st, Exec: x, Now: e.clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Register(x); err != nil {
		t.Fatal(err)
	}
	grp, err := Mount(st, x, e.au, e.wh, in, Declared{
		Name: func(s domain.Source) (string, string, bool) {
			// 只验路由把查询参数原样交给装配方并按形状返回；取名规则本身在 sources 包与 registry 的测试里。
			if s.Command == "" && s.SourceKind == "" {
				return "", "", false
			}
			return string(s.Type) + "|" + s.Command + "|" + s.SourceKind + "|" + string(s.Config), "en", true
		},
		// 声明的查表在装配层（cli/serve/sender.go）与 sources 包里测；这里只验路由按它渲染、按 self 放行。
		Sender: func(s domain.Source) Sender {
			if s.Command == "fetch-feed" {
				return Sender{Trust: "verified", Hint: &Text{Zh: "用户名", En: "username"}, Self: "identity"}
			}
			return Sender{Trust: "unverified"}
		},
		SelfSender: func(_ context.Context, s domain.Source) (string, error) { return "me-on-" + s.ID, nil },
		BlobsDir:   e.blobs,
		CanFetch:   func(s domain.Source) bool { return e.canFetch[s.ID] },
		FetchAttachment: func(_ context.Context, s domain.Source, ev domain.SourceEvent, n int, att runner.AttachmentRef) ([]byte, error) {
			return e.fetcher(s, ev, n, att)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(context.Background(), func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	e.srv, err = core.New(core.Deps{Store: st, Auth: e.au, Now: e.clock, Groups: []core.RouteGroup{grp, apifollowmsg.Routes(x), apisearch.Routes(st)}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// token 签一把钥匙：三级 token 是 APA 内部钥匙（读来源不受档位限制），ext、webhook 是外部的；外部钥匙的逐来源档位用 scoped。
func (e *env) token(kind auth.Kind) string {
	e.t.Helper()
	spec := auth.Spec{Kind: kind, Audience: auth.AudienceInternal}
	if kind == auth.Ext || kind == auth.Webhook {
		spec.Scope, spec.Audience = "src_other", ""
	}
	return e.issueSpec(spec)
}

// scoped 签一把外部钥匙，只给 scopes 里列出的来源。
func (e *env) scoped(kind auth.Kind, scopes map[string]string) string {
	e.t.Helper()
	spec := auth.Spec{Kind: kind, SourceScopes: scopes}
	if kind == auth.Ext {
		spec.Scope = "export"
	}
	return e.issueSpec(spec)
}

func (e *env) issueSpec(spec auth.Spec) string {
	e.t.Helper()
	var secret string
	if err := e.st.Update(context.Background(), func(tx *store.Tx) (err error) { _, secret, err = e.au.Issue(tx, spec); return }); err != nil {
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

// web 以本人 Web 会话发请求。
func (e *env) web(method, path, body string) resp {
	e.t.Helper()
	login := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"password":"`+ownerPW+`"}`))
	login.RemoteAddr = "[::1]:50000"
	lrec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(lrec, login)
	if lrec.Code != 200 {
		e.t.Fatalf("login: %d %s", lrec.Code, lrec.Body)
	}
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

func (e *env) events(typ string) int {
	e.t.Helper()
	var n int64
	if err := e.st.View(context.Background(), func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT COUNT(*) FROM eventlog_event WHERE type = ?`, typ)
		if err != nil {
			return err
		}
		defer r.Close()
		if r.Next() {
			return r.Scan(&n)
		}
		return r.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return int(n)
}

const (
	hook = `{"id":"src_hook","type":"webhook","source_type":"forge","config":{"scheme":"shared"}}`
	pull = `{"id":"src_feed","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`
)

// flow-source-contract：登记、读取、改、启停的契约，以及各凭据级别的权限。
func TestSourceRegistrationContract(t *testing.T) {
	e := setup(t)
	obs, wrk, dlg := e.token(auth.Observer), e.token(auth.Worker), e.token(auth.Delegate)

	if r := e.do("", "GET", "/v1/sources", ""); r.Code != 401 {
		t.Fatalf("anonymous: %d", r.Code)
	}
	if r := e.do(wrk, "POST", "/v1/sources", hook); r.Code != 403 {
		t.Fatalf("worker register: %d %s", r.Code, r.Body)
	}
	if r := e.do(obs, "POST", "/v1/sources", hook); r.Code != 403 {
		t.Fatalf("observer register: %d", r.Code)
	}
	// 登记来源属"接入来源"：没开这一组的 delegate 是 23。
	if r := e.do(dlg, "POST", "/v1/sources", hook); r.Code != 403 || r.code() != "tier_closed" || !strings.Contains(r.Body.String(), `"group":"connect"`) {
		t.Fatalf("delegate register needs the connect group: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("web webhook register: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", pull); r.Code != 201 {
		t.Fatalf("web bundled pull register: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", hook); r.Code != 409 {
		t.Fatalf("duplicate: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", `[1]`); r.Code != 400 {
		t.Fatalf("non-object: %d", r.Code)
	}
	if r := e.web("POST", "/v1/sources", `null`); r.Code != 400 {
		t.Fatalf("null body: %d", r.Code)
	}

	var list struct{ Sources []struct{ ID, Type string } }
	lr := e.do(obs, "GET", "/v1/sources", "")
	lr.into(&list)
	if lr.Code != 200 || len(list.Sources) != 2 || list.Sources[0].ID != "src_feed" {
		t.Fatalf("list: %d %s", lr.Code, lr.Body)
	}
	if r := e.do(obs, "GET", "/v1/sources/src_hook", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"source_type":"forge"`) {
		t.Fatalf("get: %d %s", r.Code, r.Body)
	}
	if r := e.do(obs, "GET", "/v1/sources/src_nope", ""); r.Code != 404 {
		t.Fatalf("missing: %d", r.Code)
	}
	for _, k := range []auth.Kind{auth.Ext, auth.Webhook} {
		if r := e.do(e.token(k), "GET", "/v1/sources", ""); r.Code != 403 {
			t.Fatalf("%s credential must not read sources: %d", k, r.Code)
		}
		if r := e.do(e.token(k), "POST", "/v1/sources", pull); r.Code != 403 {
			t.Fatalf("%s credential must not register: %d", k, r.Code)
		}
	}

	// PATCH：改字段、启停、空体、未知字段、类型不可改
	if r := e.web("PATCH", "/v1/sources/src_feed", `{"schedule":"1h","enabled":false}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"schedule":"1h"`) || !strings.Contains(r.Body.String(), `"enabled":false`) {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_feed", `{"enabled":true}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"enabled":true`) {
		t.Fatalf("enable only: %d %s", r.Code, r.Body)
	}
	for body, want := range map[string]int{`{}`: 400, `{"type":"script"}`: 400, `{"cursor":"x"}`: 400, `{"enabled":"yes"}`: 400} {
		if r := e.web("PATCH", "/v1/sources/src_feed", body); r.Code != want {
			t.Fatalf("patch %s: %d %s", body, r.Code, r.Body)
		}
	}
	// 改来源配置属"接入来源"；只启停属"改日常规则与提醒"：两组都没开的 Agent 为 23。
	if r := e.do(dlg, "PATCH", "/v1/sources/src_feed", `{"schedule":"2h"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate config patch: %d %s", r.Code, r.Body)
	}
	if r := e.do(dlg, "PATCH", "/v1/sources/src_feed", `{"enabled":false}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate enable patch without rules tier: %d %s", r.Code, r.Body)
	}
	if r := e.do(obs, "PATCH", "/v1/sources/src_feed", `{"schedule":"2h"}`); r.Code != 403 {
		t.Fatalf("observer patch: %d", r.Code)
	}
	if r := e.web("PATCH", "/v1/sources/src_nope", `{"schedule":"2h"}`); r.Code != 404 {
		t.Fatalf("patch missing: %d", r.Code)
	}
}

// flow-command-registration：自定义命令字段经 token 写入被拒绝，只有 Web 能登记。
func TestCustomCommandsRejectedForTokensAcceptedInWeb(t *testing.T) {
	e := setup(t)
	dlg, wrk := e.token(auth.Delegate), e.token(auth.Worker)
	script := `{"id":"src_mail","name":"邮件","type":"script","command":"/opt/tool --json","schedule":"10m","timeout":30}`

	r := e.do(dlg, "POST", "/v1/sources", script)
	if r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate script register must be web_only: %d %s", r.Code, r.Body)
	}
	if r := e.do(wrk, "POST", "/v1/sources", script); r.Code != 403 || r.code() != "permission_denied" {
		t.Fatalf("worker script register hits the hard line before scope: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", `{"id":"src_x","type":"pull","command":"/bin/sh -c evil","schedule":"1h","timeout":5}`); r.Code != 400 {
		t.Fatalf("non-bundled pull command: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", `{"id":"src_y","type":"webhook","command":"/bin/evil"}`); r.Code != 400 {
		t.Fatalf("webhook with command: %d %s", r.Code, r.Body)
	}
	if got := e.do(dlg, "GET", "/v1/sources", ""); strings.Contains(got.Body.String(), "src_mail") || strings.Contains(got.Body.String(), "src_x") {
		t.Fatalf("rejected registrations must not be stored: %s", got.Body)
	}
	if n := e.events("command.rejected"); n < 1 {
		t.Fatalf("web_only attempt must leave a trace, got %d command.rejected events", n)
	}

	if r := e.web("POST", "/v1/sources", script); r.Code != 201 {
		t.Fatalf("web script register: %d %s", r.Code, r.Body)
	}
	// 已有 script 来源：delegate 不能改命令，Web 可以；delegate 也不能把命令字段塞进 PATCH
	if r := e.do(dlg, "PATCH", "/v1/sources/src_mail", `{"command":"/opt/other"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate script patch: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_mail", `{"command":"/opt/other"}`); r.Code != 200 || !strings.Contains(r.Body.String(), "/opt/other") {
		t.Fatalf("web script patch: %d %s", r.Code, r.Body)
	}
	if r := e.do(dlg, "PATCH", "/v1/sources/src_mail", `{"enabled":false}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate disabling a source is 3a, closed by default: %d %s", r.Code, r.Body)
	}
}

// Built-in daily conversation review routes (§9.3): GET /daily-review reports queue depth, running state and (for Web)
// connected exporters; GET /source-events/daily-queue paginates pending windows metadata-only; POST /daily-review/run
// requires Web or rules group; retired POST /sources/conversation-export returns 404 and GET /sources omits exporters.
func TestDailyReviewStatusQueueAndRunRoutes(t *testing.T) {
	e := setup(t)
	decl := `{"harness":"acme","headless":{"command":["acme","{prompt}"],"session":{"extract":"$.session_id"},"access":{"read":[]}},` +
		`"conversation_export":{"command":"acme-apa-export","schedule":"30m"}}`
	if _, err := e.x.Do(context.Background(), command.Request{Identity: command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb},
		Level: authz.LevelWeb, Fresh: true}, Command: "executor.register", Input: json.RawMessage(decl)}); err != nil {
		t.Fatal(err)
	}
	if n, err := registry.EnsureExporters(context.Background(), e.st, time.Now()); err != nil || n != 1 {
		t.Fatalf("EnsureExporters: n=%d err=%v", n, err)
	}
	// GET /sources no longer carries conversation_exporters; POST /sources/conversation-export is gone.
	if r := e.web("GET", "/v1/sources", ""); strings.Contains(r.Body.String(), "conversation_exporters") {
		t.Fatalf("GET /sources must not return retired conversation_exporters: %s", r.Body)
	}
	if r := e.web("POST", "/v1/sources/conversation-export", `{"harness":"acme"}`); r.Code != 404 {
		t.Fatalf("retired POST /sources/conversation-export: %d %s", r.Code, r.Body)
	}

	// Enqueue 3 conversation windows into the daily queue.
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		for i := range 3 {
			id := fmt.Sprintf("sev_win_%d", i+1)
			if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
				occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition, queue_state, queue_level)
				VALUES ('d', ?, ?, 'src_acme_conversations', 'r', ?, ?, '', 'SECRET-CONVERSATION-BODY', '', ?, '[]', 'owner', 1, ?, 'pending', 'queued', 'daily')`,
				id, id, domain.ConversationWindow, fmt.Sprintf("Chat %d", i+1), time.Now().Add(-time.Hour).UnixNano(), time.Now().Add(-time.Hour).UnixNano()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// GET /daily-review: Web gets exporters + queued count; delegate omits exporters.
	type drStatus struct {
		Queued    int                 `json:"queued"`
		Running   bool                `json:"running"`
		Exporters []registry.Exporter `json:"exporters"`
	}
	var st drStatus
	e.web("GET", "/v1/daily-review", "").into(&st)
	if st.Queued != 3 || st.Running || len(st.Exporters) != 1 || st.Exporters[0].Source != "src_acme_conversations" || !st.Exporters[0].Enabled {
		t.Fatalf("GET /daily-review (web): %+v", st)
	}
	dlg := e.token(auth.Delegate)
	if r := e.do(dlg, "GET", "/v1/daily-review", ""); r.Code != 200 || strings.Contains(r.Body.String(), `"exporters"`) {
		t.Fatalf("GET /daily-review (delegate): %d %s", r.Code, r.Body)
	}

	// GET /source-events/daily-queue?state=queued&limit=2: paginates metadata-only (never leaks body).
	type page struct {
		Events    []eventView `json:"events"`
		Remaining int         `json:"remaining"`
		NextAfter int64       `json:"next_after"`
	}
	var p1 page
	r1 := e.do(dlg, "GET", "/v1/source-events/daily-queue?state=queued&limit=2", "")
	if r1.Code != 200 || strings.Contains(r1.Body.String(), "SECRET-CONVERSATION-BODY") {
		t.Fatalf("daily-queue page 1 must succeed without body text: %d %s", r1.Code, r1.Body)
	}
	r1.into(&p1)
	if len(p1.Events) != 2 || p1.Remaining != 3 || p1.NextAfter == 0 {
		t.Fatalf("page 1: %+v", p1)
	}
	var p2 page
	e.do(dlg, "GET", fmt.Sprintf("/v1/source-events/daily-queue?state=queued&limit=2&after=%d", p1.NextAfter), "").into(&p2)
	if len(p2.Events) != 1 || p2.Remaining != 3 || p2.NextAfter != 0 {
		t.Fatalf("page 2: %+v", p2)
	}
	if r := e.do(dlg, "GET", "/v1/source-events/daily-queue?state=bogus", ""); r.Code != 400 {
		t.Fatalf("bad state: %d %s", r.Code, r.Body)
	}

	// POST /daily-review/run: delegate without rules group is rejected with 403.
	if r := e.do(dlg, "POST", "/v1/daily-review/run", `{}`); r.Code != 403 {
		t.Fatalf("delegate run daily review: %d %s", r.Code, r.Body)
	}
	// Web call reaches inbound.RunDailyNow (returns 409 because test setup does not attach a subprocess queue).
	if r := e.web("POST", "/v1/daily-review/run", `{}`); r.Code != 409 {
		t.Fatalf("web run daily review without attached runner: %d %s", r.Code, r.Body)
	}
}

func receive(e *env, id, key, body, delivery string) webhook.Response {
	return e.wh.Receive(context.Background(), webhook.Request{SourceID: id, Header: map[string]string{"X-Hook-Key": key, "X-Delivery": delivery}, Body: []byte(body)})
}

// flow-webhook：创建密钥 → 接收 → 排查 → 重放 → 轮换。
func TestWebhookKeyIngestsAndReplay(t *testing.T) {
	e := setup(t)
	obs, wrk, dlg := e.token(auth.Observer), e.token(auth.Worker), e.token(auth.Delegate)
	e.web("POST", "/v1/sources", hook)
	e.web("POST", "/v1/sources", pull)

	// 发接收密钥属"接入来源"：没开这一组的 delegate 是 23，observer、worker 在钥匙范围外。
	for name, tok := range map[string]string{"observer": obs, "worker": wrk, "delegate": dlg} {
		if r := e.do(tok, "POST", "/v1/sources/src_hook/webhook", ""); r.Code != 403 || r.code() != map[bool]string{true: "tier_closed", false: "permission_denied"}[name == "delegate"] {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	if r := e.web("POST", "/v1/sources/src_nope/webhook", ""); r.Code != 404 {
		t.Fatalf("missing: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_feed/webhook", ""); r.Code != 400 {
		t.Fatalf("pull: %d %s", r.Code, r.Body)
	}
	if n := len(receiveKeys(e)); n != 0 {
		t.Fatalf("failed attempts must not issue keys, got %d", n)
	}

	var k1 struct {
		Secret, URL string
		Rotated     bool
	}
	r := e.web("POST", "/v1/sources/src_hook/webhook", "")
	r.into(&k1)
	if r.Code != 201 || k1.Rotated || !strings.HasPrefix(k1.Secret, "apa_whk_") || k1.URL != "/ingest/src_hook" {
		t.Fatalf("create key: %d %s", r.Code, r.Body)
	}
	if e.events(EvWebhookCreated) != 1 || strings.Contains(eventPayloads(e), k1.Secret) {
		t.Fatalf("create must be recorded without the secret")
	}

	if got := receive(e, "src_hook", "wrong", `{}`, "d0"); got.Status != 401 {
		t.Fatalf("wrong key: %d", got.Status)
	}
	if got := receive(e, "src_hook", k1.Secret, `{"n":1}`, "d1"); got.Status != 200 {
		t.Fatalf("receive: %d %s", got.Status, got.Body)
	}
	e.wh.Wait()

	var ing struct {
		Ingests []struct {
			ID, State, Reason, Body string
			Gen                     int
			BodySize                int `json:"body_size"`
		}
	}
	lr := e.do(obs, "GET", "/v1/sources/src_hook/ingests", "")
	lr.into(&ing)
	// 第一条是错误密钥被拒绝的元数据记录（无 payload），第二条是正常接收。
	if lr.Code != 200 || len(ing.Ingests) != 2 || ing.Ingests[0].State != webhook.StateRejected || ing.Ingests[0].Reason != "token rejected" || ing.Ingests[0].Body != "" {
		t.Fatalf("ingests: %d %s", lr.Code, lr.Body)
	}
	ing.Ingests = ing.Ingests[1:]
	if ing.Ingests[0].Body != `{"n":1}` || ing.Ingests[0].BodySize != 7 || ing.Ingests[0].State != webhook.StateFailed || ing.Ingests[0].Gen != 1 {
		t.Fatalf("ingests: %d %s", lr.Code, lr.Body)
	}
	if strings.Contains(lr.Body.String(), k1.Secret) {
		t.Fatal("ingest view must not leak the receive key")
	}
	if r := e.do(obs, "GET", "/v1/sources/src_nope/ingests", ""); r.Code != 404 {
		t.Fatalf("ingests of missing source: %d", r.Code)
	}
	if r := e.do(e.token(auth.Webhook), "GET", "/v1/sources/src_hook/ingests", ""); r.Code != 403 {
		t.Fatalf("webhook credential reading ingests: %d", r.Code)
	}

	// 重放：delegate 可以，observer 不行；代数加一
	id := ing.Ingests[0].ID
	if r := e.do(obs, "POST", "/v1/ingests/"+id+"/replay", ""); r.Code != 403 {
		t.Fatalf("observer replay: %d", r.Code)
	}
	if r := e.do(dlg, "POST", "/v1/ingests/ing_nope/replay", ""); r.Code != 404 {
		t.Fatalf("replay missing: %d %s", r.Code, r.Body)
	}
	if e.events(EvReplayed) != 0 {
		t.Fatal("rejected or missing replays must leave no replay event")
	}
	var rp struct {
		ID    string
		Gen   int
		State string
	}
	rr := e.do(dlg, "POST", "/v1/ingests/"+id+"/replay", "")
	rr.into(&rp)
	if rr.Code != 200 || rp.ID != id || rp.Gen != 2 || e.events(EvReplayed) != 1 {
		t.Fatalf("replay: %d %s", rr.Code, rr.Body)
	}

	// 轮换：旧密钥宽限期内仍有效，期满失效；新密钥可用
	var k2 struct {
		Secret  string
		Rotated bool
	}
	r = e.web("POST", "/v1/sources/src_hook/webhook", "")
	r.into(&k2)
	if r.Code != 200 || !k2.Rotated || k2.Secret == k1.Secret || e.events(EvWebhookRotated) != 1 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	if got := receive(e, "src_hook", k1.Secret, `{"n":2}`, "d2"); got.Status != 200 {
		t.Fatalf("old key within grace: %d", got.Status)
	}
	if got := receive(e, "src_hook", k2.Secret, `{"n":3}`, "d3"); got.Status != 200 {
		t.Fatalf("new key: %d", got.Status)
	}
	e.now = e.now.Add(RotateGrace + time.Minute)
	if got := receive(e, "src_hook", k1.Secret, `{"n":4}`, "d4"); got.Status != 401 {
		t.Fatalf("old key after grace: %d", got.Status)
	}
	// 再轮换一次：轮换的是新密钥，不会连带复活旧的
	var k3 struct{ Secret string }
	r = e.web("POST", "/v1/sources/src_hook/webhook", "")
	r.into(&k3)
	if r.Code != 200 || receive(e, "src_hook", k2.Secret, `{"n":5}`, "d5").Status != 200 || receive(e, "src_hook", k3.Secret, `{"n":6}`, "d6").Status != 200 {
		t.Fatalf("second rotate: %d %s", r.Code, r.Body)
	}
	e.wh.Wait()
}

func signedReceive(e *env, key, body, delivery string) webhook.Response {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(body))
	return e.wh.Receive(context.Background(), webhook.Request{SourceID: "src_signed",
		Header: map[string]string{"X-Sig": "sha256=" + hex.EncodeToString(m.Sum(nil)), "X-Delivery": delivery}, Body: []byte(body)})
}

// flow-webhook-hmac（§14.2）：HMAC 方案的接收密钥明文只在 0600 密钥文件里，签名按它校验；
// 账本、事件和任何 API 都读不回明文；轮换后新旧并存，宽限期满旧的失效并从文件里删掉。共享 token 方案不留明文。
func TestHMACWebhookKeyIsKeptOnlyInKeyFile(t *testing.T) {
	e := setup(t)
	obs := e.token(auth.Observer)
	e.web("POST", "/v1/sources", hook)
	if r := e.web("POST", "/v1/sources", `{"id":"src_signed","type":"webhook","source_type":"forge","config":{"scheme":"signed"}}`); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources/src_hook/webhook", ""); r.Code != 201 {
		t.Fatalf("token key: %d %s", r.Code, r.Body)
	}
	if _, err := os.Stat(filepath.Join(e.keys, "src_hook")); !os.IsNotExist(err) {
		t.Fatalf("shared-token sources keep only the hash, key file: %v", err)
	}

	var k1, k2 struct{ Secret string }
	e.web("POST", "/v1/sources/src_signed/webhook", "").into(&k1)
	file := filepath.Join(e.keys, "src_signed")
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file must exist with mode 0600: %v %v", fi, err)
	}
	if di, _ := os.Stat(e.keys); di.Mode().Perm() != 0o700 {
		t.Fatalf("key dir mode: %v", di.Mode())
	}

	if got := signedReceive(e, k1.Secret, `{"n":1}`, "s1"); got.Status != 200 {
		t.Fatalf("valid signature: %d %s", got.Status, got.Body)
	}
	if got := signedReceive(e, "apa_whk_wrong", `{"n":2}`, "s2"); got.Status != 401 {
		t.Fatalf("wrong key: %d", got.Status)
	}
	tampered := e.wh.Receive(context.Background(), webhook.Request{SourceID: "src_signed",
		Header: map[string]string{"X-Sig": "sha256=00", "X-Delivery": "s3"}, Body: []byte(`{}`)})
	if tampered.Status != 401 {
		t.Fatalf("bad signature: %d", tampered.Status)
	}
	// 共享 token 方案的凭据不能拿来当 HMAC 密钥，反之亦然
	if got := receive(e, "src_signed", k1.Secret, `{}`, "s4"); got.Status != 401 {
		t.Fatalf("hmac key sent as a token: %d", got.Status)
	}

	e.web("POST", "/v1/sources/src_signed/webhook", "").into(&k2)
	if signedReceive(e, k1.Secret, `{"n":5}`, "s5").Status != 200 || signedReceive(e, k2.Secret, `{"n":6}`, "s6").Status != 200 {
		t.Fatal("old and new keys must both verify within the grace period")
	}
	e.now = e.now.Add(RotateGrace + time.Minute)
	if got := signedReceive(e, k1.Secret, `{"n":7}`, "s7"); got.Status != 401 {
		t.Fatalf("old key after grace: %d", got.Status)
	}
	e.web("POST", "/v1/sources/src_signed/webhook", "")
	if b, _ := os.ReadFile(file); strings.Contains(string(b), k1.Secret) || !strings.Contains(string(b), k2.Secret) {
		t.Fatalf("rotation must drop expired keys and keep the valid one: %q", b)
	}
	e.wh.Wait()

	// 读不回：来源、入站记录、事件、账本文件里都没有明文
	for _, p := range []string{"/v1/sources", "/v1/sources/src_signed", "/v1/sources/src_signed/ingests"} {
		if r := e.do(obs, "GET", p, ""); r.Code != 200 || strings.Contains(r.Body.String(), k1.Secret) || strings.Contains(r.Body.String(), k2.Secret) {
			t.Fatalf("%s leaks the key: %d", p, r.Code)
		}
	}
	if ev := eventPayloads(e); strings.Contains(ev, k1.Secret) || strings.Contains(ev, k2.Secret) {
		t.Fatal("events must not carry the key")
	}
	if err := filepath.WalkDir(e.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && (bytes.Contains(b, []byte(k1.Secret)) || bytes.Contains(b, []byte(k2.Secret))) {
			t.Errorf("ledger file %s contains the plaintext key", filepath.Base(p))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// 吊销接收密钥：账本里的凭据全部吊销，同一事务里删掉 HMAC 明文文件；删不掉则整体回滚，账本不变。
func TestRevokeWebhookKeyDeletesKeyFile(t *testing.T) {
	e := setup(t)
	obs, dlg := e.token(auth.Observer), e.token(auth.Delegate)
	e.web("POST", "/v1/sources", `{"id":"src_signed","type":"webhook","source_type":"forge","config":{"scheme":"signed"}}`)
	var k1, k2 struct{ Secret string }
	e.web("POST", "/v1/sources/src_signed/webhook", "").into(&k1)
	e.web("POST", "/v1/sources/src_signed/webhook", "").into(&k2) // 轮换：宽限期内两把都有效
	file := filepath.Join(e.keys, "src_signed")

	for tok, want := range map[string]string{obs: "permission_denied", dlg: "tier_closed"} {
		if r := e.do(tok, "DELETE", "/v1/sources/src_signed/webhook", ""); r.Code != 403 || r.code() != want {
			t.Fatalf("revoking receive keys needs the connect group: %d %s", r.Code, r.Body)
		}
	}
	if os.Geteuid() != 0 { // root 不受目录权限限制，无法制造删除失败
		if err := os.Chmod(e.keys, 0o500); err != nil {
			t.Fatal(err)
		}
		r := e.web("DELETE", "/v1/sources/src_signed/webhook", "")
		_ = os.Chmod(e.keys, 0o700)
		if r.Code == 200 {
			t.Fatal("revoke must fail when the key file cannot be deleted")
		}
		if signedReceive(e, k2.Secret, `{}`, "r0").Status != 200 {
			t.Fatal("a failed revoke must leave the ledger untouched")
		}
	}

	var out struct{ Revoked int }
	if r := e.web("DELETE", "/v1/sources/src_signed/webhook", ""); r.Code != 200 {
		t.Fatalf("revoke: %d %s", r.Code, r.Body)
	} else {
		r.into(&out)
	}
	if out.Revoked != 2 {
		t.Fatalf("revoked %d credentials, want both", out.Revoked)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("key file must be deleted: %v", err)
	}
	if signedReceive(e, k1.Secret, `{}`, "r1").Status != 401 || signedReceive(e, k2.Secret, `{}`, "r2").Status != 401 {
		t.Fatal("revoked keys must stop verifying")
	}
	if r := e.web("DELETE", "/v1/sources/src_signed/webhook", ""); r.Code != 200 {
		t.Fatalf("revoking again must be a no-op: %d", r.Code)
	}
	if strings.Contains(eventPayloads(e), k1.Secret) {
		t.Fatal("events must not carry the key")
	}
}

func TestIngestViewEncodesBinaryAndPurged(t *testing.T) {
	v := viewOf(webhook.Ingest{ID: "i", Body: []byte{0xff, 0xfe}, BodySize: 2})
	if v.Body != nil || v.BodyBase64 != "//4=" || v.Headers == nil {
		t.Fatalf("binary payload: %+v", v)
	}
	v = viewOf(webhook.Ingest{ID: "i", Body: nil, BodySize: 9, Purged: true})
	if v.Body != nil || v.BodyBase64 != "" || !v.Purged {
		t.Fatalf("purged payload: %+v", v)
	}
}

func receiveKeys(e *env) []auth.Credential {
	var out []auth.Credential
	_ = e.st.View(context.Background(), func(tx *store.Tx) error {
		all, err := e.au.List(tx)
		for _, c := range all {
			if c.Kind == auth.Webhook && c.Scope == "src_hook" {
				out = append(out, c)
			}
		}
		return err
	})
	return out
}

func eventPayloads(e *env) string {
	var sb strings.Builder
	_ = e.st.View(context.Background(), func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT payload FROM eventlog_event`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var p string
			_ = r.Scan(&p)
			sb.WriteString(p)
		}
		return r.Err()
	})
	return sb.String()
}

// seedEvents 给来源落盘若干事件并写入处置；每项是 {事件 id（也作主题）, 处置}。
func (e *env) seedEvents(source string, evs ...[2]string) {
	e.t.Helper()
	src := domain.Source{ID: source}
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		for _, x := range evs {
			if err := runner.AppendInternal(tx, src, domain.SourceEvent{ID: x[0], Type: "forge.note", Subject: x[0], Summary: "s", Link: "https://x.example/" + x[0], OccurredAt: e.now}); err != nil {
				return err
			}
		}
		all, err := runner.Events(tx, source)
		if err != nil {
			return err
		}
		for i, x := range evs {
			if domain.Disposition(x[1]) != domain.DispositionPending {
				if err := runner.SetDisposition(tx, all[i].ID, domain.Disposition(x[1]), "", ""); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

type eventPage struct {
	Events    []domain.SourceEvent `json:"events"`
	NextAfter int64                `json:"next_after"`
}

func TestSourceEventsListFilterAndPage(t *testing.T) {
	e := setup(t)
	obs := e.token(auth.Observer)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.do(obs, "GET", "/v1/sources/src_hook/events", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"events":[]`) {
		t.Fatalf("empty list: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"a", "unjudged"}, [2]string{"b", "ignored"}, [2]string{"c", "unjudged"})

	var all, un eventPage
	e.do(obs, "GET", "/v1/sources/src_hook/events", "").into(&all)
	if len(all.Events) != 3 || all.NextAfter != 0 {
		t.Fatalf("all: %+v", all)
	}
	if a := all.Events[0]; a.Type != "forge.note" || a.Subject != "a" || a.Summary != "s" || a.Link != "https://x.example/a" || !a.OccurredAt.Equal(e.now) || a.Disposition != domain.DispositionUnjudged {
		t.Fatalf("fields: %+v", a)
	}
	e.do(obs, "GET", "/v1/sources/src_hook/events?disposition=unjudged", "").into(&un)
	if len(un.Events) != 2 || un.Events[0].Subject != "a" || un.Events[1].Subject != "c" {
		t.Fatalf("unjudged: %+v", un)
	}

	var p1, p2 eventPage
	e.do(obs, "GET", "/v1/sources/src_hook/events?disposition=unjudged&limit=1", "").into(&p1)
	if len(p1.Events) != 1 || p1.Events[0].Subject != "a" || p1.NextAfter == 0 {
		t.Fatalf("page 1: %+v", p1)
	}
	e.do(obs, "GET", "/v1/sources/src_hook/events?disposition=unjudged&limit=1&after="+strconv.FormatInt(p1.NextAfter, 10), "").into(&p2)
	if len(p2.Events) != 1 || p2.Events[0].Subject != "c" || p2.NextAfter != 0 {
		t.Fatalf("page 2: %+v", p2)
	}

	// sort=recent：从新到旧，after/next_after 是偏移。
	var r1, r2 eventPage
	e.do(obs, "GET", "/v1/sources/src_hook/events?sort=recent&limit=2", "").into(&r1)
	if len(r1.Events) != 2 || r1.Events[0].Subject != "c" || r1.Events[1].Subject != "b" || r1.NextAfter != 2 {
		t.Fatalf("recent page 1: %+v", r1)
	}
	e.do(obs, "GET", "/v1/sources/src_hook/events?sort=recent&limit=2&after=2", "").into(&r2)
	if len(r2.Events) != 1 || r2.Events[0].Subject != "a" || r2.NextAfter != 0 {
		t.Fatalf("recent page 2: %+v", r2)
	}

	for _, q := range []string{"disposition=bogus", "limit=0", "limit=501", "after=-1", "sort=oldest"} {
		if r := e.do(obs, "GET", "/v1/sources/src_hook/events?"+q, ""); r.Code != 400 {
			t.Errorf("%s: %d", q, r.Code)
		}
	}
	if r := e.do(obs, "GET", "/v1/sources/src_nope/events", ""); r.Code != 404 {
		t.Errorf("unknown source: %d", r.Code)
	}
	if r := e.do(e.token(auth.Ext), "GET", "/v1/sources/src_hook/events", ""); r.Code != 403 {
		t.Errorf("ext: %d", r.Code)
	}
	// 运行凭据与所属 Agent 的钥匙同读（§14.2）。
	if r := e.do(e.runCredential(), "GET", "/v1/sources/src_hook/events", ""); r.Code != 200 {
		t.Errorf("run credential: %d %s", r.Code, r.Body)
	}
}

// seedRejects 直接落盘拒收记录（表由 runner 模块拥有，这里只造数据）；每项是 {原始行, 原因}。
func (e *env) seedRejects(source string, rs ...[2]string) {
	e.t.Helper()
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		for i, x := range rs {
			if _, err := tx.Exec(`INSERT INTO sources_runner_reject (source_id, run_id, line, reason, raw, at) VALUES (?,?,?,?,?,?)`,
				source, "run_1", i+1, x[1], x[0], e.now.UnixNano()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

type rejectPage struct {
	Rejects   []runner.Reject `json:"rejects"`
	NextAfter int64           `json:"next_after"`
}

// ACT-SRC-04：坏事件不入账，原因在来源页可查：分页、字段、接收密钥遮蔽，运行凭据与 ext 不可读。
func TestSourceRejectsListPageAndAccess(t *testing.T) {
	e := setup(t)
	obs := e.token(auth.Observer)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.do(obs, "GET", "/v1/sources/src_hook/rejects", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"rejects":[]`) {
		t.Fatalf("empty list: %d %s", r.Code, r.Body)
	}
	e.seedRejects("src_hook", [2]string{"{bad", "invalid JSON"}, [2]string{"token apa_whk_SECRET", "missing subject"}, [2]string{"{}", "missing type"})
	e.seedRejects("src_other", [2]string{"x", "other source"})

	var p1, p2 rejectPage
	e.do(obs, "GET", "/v1/sources/src_hook/rejects?limit=2", "").into(&p1)
	if len(p1.Rejects) != 2 || p1.NextAfter == 0 {
		t.Fatalf("page 1: %+v", p1)
	}
	if a := p1.Rejects[0]; a.SourceID != "src_hook" || a.RunID != "run_1" || a.Line != 1 || a.Reason != "invalid JSON" || a.Raw != "{bad" || !a.At.Equal(e.now) {
		t.Fatalf("fields: %+v", a)
	}
	if p1.Rejects[1].Raw != "[redacted]" || p1.Rejects[1].Reason != "missing subject" {
		t.Fatalf("receive key must not be shown: %+v", p1.Rejects[1])
	}
	e.do(obs, "GET", "/v1/sources/src_hook/rejects?limit=2&after="+strconv.FormatInt(p1.NextAfter, 10), "").into(&p2)
	if len(p2.Rejects) != 1 || p2.Rejects[0].Reason != "missing type" || p2.NextAfter != 0 {
		t.Fatalf("page 2: %+v", p2)
	}

	// sort=recent：从新到旧，偏移翻页，不重复、不漏。
	var r1, r2 rejectPage
	e.do(obs, "GET", "/v1/sources/src_hook/rejects?sort=recent&limit=2", "").into(&r1)
	if len(r1.Rejects) != 2 || r1.Rejects[0].Reason != "missing type" || r1.Rejects[1].Reason != "missing subject" || r1.NextAfter != 2 {
		t.Fatalf("recent page 1: %+v", r1)
	}
	e.do(obs, "GET", "/v1/sources/src_hook/rejects?sort=recent&limit=2&after=2", "").into(&r2)
	if len(r2.Rejects) != 1 || r2.Rejects[0].Reason != "invalid JSON" || r2.NextAfter != 0 {
		t.Fatalf("recent page 2: %+v", r2)
	}

	for _, q := range []string{"limit=0", "limit=501", "after=-1", "after=x", "sort=score"} {
		if r := e.do(obs, "GET", "/v1/sources/src_hook/rejects?"+q, ""); r.Code != 400 {
			t.Errorf("%s: %d", q, r.Code)
		}
	}
	if r := e.do(obs, "GET", "/v1/sources/src_nope/rejects", ""); r.Code != 404 {
		t.Errorf("unknown source: %d", r.Code)
	}
	if r := e.do(e.token(auth.Ext), "GET", "/v1/sources/src_hook/rejects", ""); r.Code != 403 {
		t.Errorf("ext: %d", r.Code)
	}
	// 原始行是排查用的：运行凭据与内部钥匙可读，外部钥匙不行。
	if r := e.do(e.runCredential(), "GET", "/v1/sources/src_hook/rejects", ""); r.Code != 200 {
		t.Errorf("run credential: %d %s", r.Code, r.Body)
	}
}

// runCredential 建一个事项和它的后台运行，返回运行凭据明文。
func (e *env) runCredential() string {
	e.t.Helper()
	res, err := e.x.Do(context.Background(), command.Request{Identity: command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true},
		Command: "item.create", Input: json.RawMessage(`{"kind":"task","title":"t"}`)})
	if err != nil {
		e.t.Fatal(err)
	}
	var it struct{ ID string }
	if err := json.Unmarshal(res.Value, &it); err != nil {
		e.t.Fatal(err)
	}
	var run string
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{AgentSnapshot: &domain.AgentSnapshot{AgentID: "agent_run"}, Category: domain.RunBackground, Target: it.ID, TimeoutSec: 60}, Spec: proc.Spec{Command: []string{"true"}}}, e.now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE outcall_run SET state = 'running' WHERE id = ?", r.ID); err != nil {
			return err
		}
		// 运行所属 Agent 自己的内部 delegate 钥匙：运行在途期间按后台口径判（决定 108）。
		_, run, err = auth.New(nil).Issue(tx, auth.Spec{Kind: auth.Delegate, Harness: "agent_run", Audience: auth.AudienceInternal})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return run
}

// ACT-TRI-02：Web 把未判定事件转为建议；没有来源管理权的凭据被拒绝，非 unjudged 返回冲突。
func TestProposeSourceEventRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"a", "unjudged"})
	var page eventPage
	e.do(e.token(auth.Observer), "GET", "/v1/sources/src_hook/events", "").into(&page)
	path := "/v1/source-events/" + page.Events[0].ID + "/propose"

	if r := e.do(e.token(auth.Worker), "POST", path, ""); r.Code != 403 {
		t.Fatalf("worker: %d %s", r.Code, r.Body)
	}
	r := e.web("POST", path, "")
	if r.Code != 200 {
		t.Fatalf("web: %d %s", r.Code, r.Body)
	}
	var got domain.SourceEvent
	r.into(&got)
	if got.Disposition != domain.DispositionProposed || got.Item == "" {
		t.Fatalf("event: %+v", got)
	}
	if err := e.st.View(context.Background(), func(tx *store.Tx) error {
		it, err := items.Get(tx, got.Item)
		if err == nil && (it.Phase != domain.PhaseProposed || it.Origin == nil || it.Origin.Source != "src_hook") {
			t.Fatalf("item: %+v", it)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := e.web("POST", path, ""); r.Code != 409 {
		t.Fatalf("second: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/source-events/sev_nope/propose", ""); r.Code != 404 {
		t.Fatalf("missing: %d %s", r.Code, r.Body)
	}
}

// {"related": item} makes the event a new proposal related to that item; it cannot be combined with into, and a missing
// item is 404 without a proposal left behind (§9.4, appendix B.2).
func TestProposeRelatedRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"a", "unjudged"}, [2]string{"b", "unjudged"})
	var page eventPage
	e.do(e.token(auth.Observer), "GET", "/v1/sources/src_hook/events", "").into(&page)
	id := map[string]string{}
	for _, ev := range page.Events {
		id[ev.Subject] = ev.ID
	}
	var first domain.SourceEvent
	if r := e.web("POST", "/v1/source-events/"+id["a"]+"/propose", ""); r.Code != 200 {
		t.Fatalf("first: %d %s", r.Code, r.Body)
	} else {
		r.into(&first)
	}
	path := "/v1/source-events/" + id["b"] + "/propose"

	if r := e.web("POST", path, `{"into":"`+first.Item+`","related":"`+first.Item+`"}`); r.Code != 400 {
		t.Fatalf("into with related: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", path, `{"related":"itm_nope"}`); r.Code != 404 {
		t.Fatalf("missing item: %d %s", r.Code, r.Body)
	}
	r := e.web("POST", path, `{"related":"`+first.Item+`"}`)
	if r.Code != 200 {
		t.Fatalf("related: %d %s", r.Code, r.Body)
	}
	var got domain.SourceEvent
	r.into(&got)
	if got.Disposition != domain.DispositionProposed || got.Item == "" || got.Item == first.Item {
		t.Fatalf("event: %+v", got)
	}
	var (
		rels []domain.Relation
		n    int
	)
	if err := e.st.View(context.Background(), func(tx *store.Tx) (err error) {
		if rels, err = items.Relations(tx, got.Item); err != nil {
			return err
		}
		l, err := items.List(tx, items.Filter{})
		n = len(l)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rels, domain.Relation{Type: domain.RelRelates, From: got.Item, To: first.Item}) {
		t.Fatalf("relations: %+v", rels)
	}
	if n != 2 {
		t.Fatalf("refused requests left proposals behind: %d items", n)
	}
}

// 内部来源 capture:<项目> 的事件只对 Web 开放（§9.3）；运行凭据 403，其他凭据与登记外的来源一样 404。
func TestCaptureSourceEventsAreWebOnly(t *testing.T) {
	e := setup(t)
	e.seedEvents("capture:prj_1", [2]string{"c1", "unjudged"})
	path := "/v1/sources/capture:prj_1/events?disposition=unjudged"
	var page eventPage
	r := e.web("GET", path, "")
	r.into(&page)
	if r.Code != 200 || len(page.Events) != 1 || page.Events[0].Subject != "c1" {
		t.Fatalf("web: %d %s", r.Code, r.Body)
	}
	// 对话捕获与其他来源一样：内部钥匙与运行凭据可读，外部受众的钥匙读不到（§14.14）。
	for _, k := range []auth.Kind{auth.Observer, auth.Worker, auth.Delegate} {
		if r := e.do(e.token(k), "GET", path, ""); r.Code != 200 {
			t.Errorf("%s: %d", k, r.Code)
		}
	}
	if r := e.do(e.runCredential(), "GET", path, ""); r.Code != 200 {
		t.Errorf("run credential: %d", r.Code)
	}
	if r := e.do(e.scoped(auth.Observer, map[string]string{"src_hook": "full"}), "GET", path, ""); r.Code != 403 {
		t.Errorf("external key: %d", r.Code)
	}
	if r := e.web("GET", "/v1/sources/capture:/events", ""); r.Code != 404 {
		t.Errorf("empty project: %d", r.Code)
	}
}

// 入站记录的原始请求体是排查用的：运行凭据与内部钥匙可读（§14.3）。
func TestRunCredentialReadsIngests(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.runCredential(), "GET", "/v1/sources/src_hook/ingests", ""); r.Code != 200 {
		t.Fatalf("run credential: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Observer), "GET", "/v1/sources/src_hook/ingests", ""); r.Code != 200 {
		t.Fatalf("observer: %d %s", r.Code, r.Body)
	}
}

// ACT-IRL-20：digest、alerted 处置可过滤读出，v2 字段随事件返回，非法值仍是 400。
func TestSourceEventsDigestAlertedFilterAndV2Fields(t *testing.T) {
	e := setup(t)
	obs := e.token(auth.Observer)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"p", "proposed"}, [2]string{"d", "digest"}, [2]string{"a", "alerted"}, [2]string{"u", "unjudged"})
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE sources_runner_event SET metrics = '{"size":3}', merge_key = 'mk-d', items = '["itm_1","itm_2"]', judgment = 'jdg_1' WHERE subject = 'd'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var pg eventPage
	e.do(obs, "GET", "/v1/sources/src_hook/events?disposition=digest,alerted", "").into(&pg)
	if len(pg.Events) != 2 || pg.Events[0].Subject != "d" || pg.Events[1].Subject != "a" {
		t.Fatalf("digest,alerted: %+v", pg.Events)
	}
	if d := pg.Events[0]; d.Metrics["size"] != 3 || d.MergeKey != "mk-d" || len(d.Items) != 2 || d.Judgment != "jdg_1" || d.Disposition != domain.DispositionDigest {
		t.Fatalf("v2 fields: %+v", d)
	}
	if r := e.do(obs, "GET", "/v1/sources/src_hook/events?disposition=digest,bogus", ""); r.Code != 400 {
		t.Errorf("bogus: %d", r.Code)
	}
}

// 验收 ACT-OBD-10/11：来源登记与更新可带默认项目，但从不写外发范围——任何凭据（含 Web）带 outbound 都是 403；
// delegate 的尝试留 command.rejected，来源的范围不变。
func TestSourceRoutesWriteDefaultProjectButNeverOutbound(t *testing.T) {
	e := setup(t)
	dlg, obs := e.token(auth.Delegate), e.token(auth.Observer)
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO projects (id, name, intro, tags, status, repos, allowed_executors, capture) VALUES ('acc-home', 'home', '', '[]', 'active', '[]', 'null', 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reg := `{"id":"src_feed","type":"pull","command":"fetch-feed","schedule":"10m","timeout":60,"default_project":"acc-home"}`
	if r := e.web("POST", "/v1/sources", reg); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	r := e.do(obs, "GET", "/v1/sources/src_feed", "")
	if !strings.Contains(r.Body.String(), `"default_project":"acc-home"`) || !strings.Contains(r.Body.String(), `"outbound":{"local":"full","external":null}`) {
		t.Fatalf("show: %s", r.Body)
	}
	if r := e.web("POST", "/v1/sources", `{"id":"src_other","type":"pull","command":"fetch-feed","schedule":"10m","timeout":60,"default_project":"nope"}`); r.Code != 404 {
		t.Fatalf("unknown default project: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_feed", `{"default_project":""}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"default_project":""`) {
		t.Fatalf("clear default project: %d %s", r.Code, r.Body)
	}

	rejected := e.events(domain.EvCommandRejected)
	for name, call := range map[string]func() resp{
		"delegate patch": func() resp { return e.do(dlg, "PATCH", "/v1/sources/src_feed", `{"outbound":{"external":"full"}}`) },
		"delegate register": func() resp {
			return e.do(dlg, "POST", "/v1/sources", `{"id":"src_two","type":"pull","command":"fetch-feed","schedule":"1m","timeout":5,"outbound":{"external":"full"}}`)
		},
		"web register": func() resp {
			return e.web("POST", "/v1/sources", `{"id":"src_two","type":"pull","command":"fetch-feed","schedule":"1m","timeout":5,"outbound":{"external":"full"}}`)
		},
		"web patch": func() resp { return e.web("PATCH", "/v1/sources/src_feed", `{"outbound":{"external":"full"}}`) },
	} {
		if r := call(); r.Code != 403 && r.Code != 400 { // Agent 没开数据去向为 403；外发范围本就不在登记请求里，Web 为 400
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	if r := e.do(obs, "GET", "/v1/sources/src_feed", ""); !strings.Contains(r.Body.String(), `"external":null`) {
		t.Fatalf("outbound changed: %s", r.Body)
	}
	if e.events(domain.EvCommandRejected) <= rejected {
		t.Fatal("delegate's attempt left no command.rejected event")
	}
	if r := e.do(obs, "GET", "/v1/sources/src_two", ""); r.Code != 404 {
		t.Fatalf("a rejected registration created the source: %d", r.Code)
	}
}

// ACT-RST-03、04、05、06、09：预览只读且要时间段，运行凭据不能预览或放回；放回是一档；同一时间段再放回 0 条（含同一幂等键）。
func TestRestoreSourceEventsRoutes(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"old", "ignored"}, [2]string{"user", "ignored"})
	var page eventPage
	e.do(e.token(auth.Observer), "GET", "/v1/sources/src_hook/events", "").into(&page)
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		for i, who := range []domain.Actor{{Type: domain.ActorSystem, Principal: "kernel:inbound", Via: domain.ViaSource}, {Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}} {
			p, _ := json.Marshal(map[string]any{"event": page.Events[i].ID, "disposition": "ignored", "rule": ""})
			if _, err := eventlog.Append(tx, domain.Event{Type: inbound.EvDisposed, Object: page.Events[i].ID, Actor: who, Payload: p, At: e.now}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	win := "from=" + e.now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + e.now.Add(time.Hour).Format(time.RFC3339)
	body := `{"from":"` + e.now.Add(-time.Hour).Format(time.RFC3339) + `","to":"` + e.now.Add(time.Hour).Format(time.RFC3339) + `"}`
	obs := e.token(auth.Observer)
	before := e.events(inbound.EvDisposed)

	var pv inbound.RestorePreview
	if r := e.do(obs, "GET", "/v1/source-events/restorable?"+win, ""); r.Code != 200 {
		t.Fatalf("preview: %d %s", r.Code, r.Body)
	} else if r.into(&pv); pv.Matched != 1 || len(pv.Sources) != 1 || pv.Sources[0] != (inbound.SourceCount{Source: "src_hook", Count: 1}) {
		t.Fatalf("preview: %+v", pv)
	}
	for name, c := range map[string]struct {
		path string
		want int
	}{
		"missing to":   {"/v1/source-events/restorable?from=" + e.now.Format(time.RFC3339), 400},
		"missing from": {"/v1/source-events/restorable?to=" + e.now.Format(time.RFC3339), 400},
		"equal":        {"/v1/source-events/restorable?from=" + e.now.Format(time.RFC3339) + "&to=" + e.now.Format(time.RFC3339), 400},
		"not a time":   {"/v1/source-events/restorable?from=yesterday&to=" + e.now.Format(time.RFC3339), 400},
		"unknown":      {"/v1/source-events/restorable?" + win + "&source=no-such-source", 404},
	} {
		if r := e.do(obs, "GET", c.path, ""); r.Code != c.want {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	run := e.runCredential()
	if r := e.do(run, "GET", "/v1/source-events/restorable?"+win, ""); r.Code != 200 || !strings.Contains(r.Body.String(), "matched") {
		t.Fatalf("run credential preview: %d %s", r.Code, r.Body)
	}
	dlg := e.token(auth.Delegate)
	for name, r := range map[string]resp{
		"observer":  e.do(obs, "POST", "/v1/source-events/restore", body),
		"no window": e.do(dlg, "POST", "/v1/source-events/restore", `{}`),
	} {
		if r.Code < 400 {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	if e.events(inbound.EvDisposed) != before {
		t.Fatal("a refused call wrote events")
	}

	var out struct{ Restored int }
	if r := e.do(dlg, "POST", "/v1/source-events/restore", body); r.Code != 200 {
		t.Fatalf("restore: %d %s", r.Code, r.Body)
	} else if r.into(&out); out.Restored != 1 || e.events(inbound.EvDisposed) != before+1 {
		t.Fatalf("restore: %+v", out)
	}
	e.do(obs, "GET", "/v1/sources/src_hook/events", "").into(&page)
	if d := page.Events[0]; d.Disposition != domain.DispositionUnjudged || d.UnjudgedReason != domain.UnjudgedRestored {
		t.Fatalf("restored event: %+v", d)
	}
	if d := page.Events[1]; d.Disposition != domain.DispositionIgnored {
		t.Fatalf("the owner's own ignore moved: %+v", d)
	}
	for range 2 {
		out.Restored = -1
		if r := e.do(dlg, "POST", "/v1/source-events/restore", body, IdempotencyHeader, "k1"); r.Code != 200 {
			t.Fatalf("again: %d %s", r.Code, r.Body)
		} else if r.into(&out); out.Restored != 0 {
			t.Fatalf("again: %+v", out)
		}
	}
	if e.events(inbound.EvDisposed) != before+1 {
		t.Fatal("a repeated restore wrote events")
	}
	if r := e.web("POST", "/v1/source-events/restore", body); r.Code != 200 {
		t.Fatalf("web: %d %s", r.Code, r.Body)
	}
}

// GET /source-events/{id}/outbound-preview：与来源事件列表同一读取口径（observer 可读，ext、运行凭据 403，
// 对话捕获的事件只给 Web）；返回 full、excerpt、meta 三档，与外发同源，不写 Event。
func TestOutboundPreviewRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	e.seedEvents("src_hook", [2]string{"a", "unjudged"})
	e.seedEvents("capture:prj_1", [2]string{"c1", "unjudged"})
	idOf := func(source string) string {
		var evs []domain.SourceEvent
		if err := e.st.View(context.Background(), func(tx *store.Tx) (err error) { evs, err = runner.Events(tx, source); return }); err != nil {
			t.Fatal(err)
		}
		return evs[0].ID
	}
	path := "/v1/source-events/" + idOf("src_hook") + "/outbound-preview"
	var before int64
	e.st.View(context.Background(), func(tx *store.Tx) (err error) { before, err = eventlog.Head(tx); return })
	var pv map[string]inbound.OutboundView
	r := e.do(e.token(auth.Observer), "GET", path, "")
	r.into(&pv)
	if r.Code != 200 || len(pv) != 3 {
		t.Fatalf("observer: %d %s", r.Code, r.Body)
	}
	if f, m := pv["full"], pv["meta"]; f.Material != "[摘要]\ns\n\n[链接]\nhttps://x.example/a" || pv["excerpt"].Material != "[摘要]\ns" || f.Link != "x.example" || m.Material != "" || m.Subject != "a" {
		t.Fatalf("preview: %+v", pv)
	}
	var after int64
	e.st.View(context.Background(), func(tx *store.Tx) (err error) { after, err = eventlog.Head(tx); return })
	if after != before {
		t.Fatalf("preview must not write events: %d -> %d", before, after)
	}
	if r := e.do(e.token(auth.Ext), "GET", path, ""); r.Code != 403 {
		t.Errorf("ext: %d", r.Code)
	}
	if r := e.do(e.runCredential(), "GET", path, ""); r.Code != 200 {
		t.Errorf("run credential: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Observer), "GET", "/v1/source-events/sev_nope/outbound-preview", ""); r.Code != 404 {
		t.Errorf("unknown event: %d", r.Code)
	}
	capPath := "/v1/source-events/" + idOf("capture:prj_1") + "/outbound-preview"
	if r := e.do(e.token(auth.Delegate), "GET", capPath, ""); r.Code != 200 {
		t.Errorf("capture event for an internal token: %d", r.Code)
	}
	if r := e.web("GET", capPath, ""); r.Code != 200 {
		t.Errorf("capture event for Web: %d %s", r.Code, r.Body)
	}
}

// 显示名（§9.1）：Web 与 CLI 的登记都经 POST /sources，三种情况：带名字、不带名字（内核起名并在响应里给出）、重名 409；
// PATCH name 改名记 source.renamed，空名改回内核起的名字；delegate 改名是 3a，档位未放开为 23。
// declared 是测试装配的接入层声明（§9.1）：附带的 fetch-feed 与 webhook 来源按实例声明名字，其他程序（如自定义脚本）没有声明。
func declared(s domain.Source) string {
	switch {
	case s.Command == "fetch-feed":
		return "订阅 " + s.ID
	case s.Type == domain.SourceWebhook:
		return "推送 " + s.ID
	}
	return ""
}

func TestSourceDisplayNameThroughRoutes(t *testing.T) {
	e := setup(t)
	dlg := e.token(auth.Delegate)
	var s struct{ Name string }
	r := e.web("POST", "/v1/sources", `{"id":"src_a","name":" 工作邮箱 ","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`)
	if r.Code != 201 {
		t.Fatalf("named: %d %s", r.Code, r.Body)
	}
	if r.into(&s); s.Name != "工作邮箱" {
		t.Fatalf("named: %q", s.Name)
	}
	r = e.web("POST", "/v1/sources", `{"id":"src_b","type":"webhook","source_type":"forge","config":{"scheme":"shared"}}`)
	if r.into(&s); r.Code != 201 || s.Name != "推送 src_b" {
		t.Fatalf("declared name stored and returned: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", `{"id":"src_s","type":"script","command":"/opt/x.sh","schedule":"1h","timeout":60}`); r.Code != 400 || !strings.Contains(r.Body.String(), "--name") {
		t.Fatalf("no name and no declaration: %d %s", r.Code, r.Body)
	}
	if r := e.web("POST", "/v1/sources", `{"id":"src_c","name":"工作邮箱","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`); r.Code != 409 {
		t.Fatalf("duplicate name: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_b", `{"name":"仓库推送"}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"name":"仓库推送"`) {
		t.Fatalf("rename: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_b", `{"name":"工作邮箱"}`); r.Code != 409 {
		t.Fatalf("rename onto a taken name: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", "/v1/sources/src_b", `{"name":""}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"name":"推送 src_b"`) {
		t.Fatalf("reset to the declared name: %d %s", r.Code, r.Body)
	}
	if r := e.do(dlg, "PATCH", "/v1/sources/src_b", `{"name":"别的名字"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate rename without rules tier: %d %s", r.Code, r.Body)
	}
	if n := e.events("source.renamed"); n != 2 {
		t.Fatalf("source.renamed events: %d", n)
	}
	if r := e.web("GET", "/v1/sources/src_a", ""); !strings.Contains(r.Body.String(), `"name":"工作邮箱"`) {
		t.Fatalf("read back: %s", r.Body)
	}
	// 新登记表单预填：接入层声明的名字（中英），没有声明时 name 为 null；config 不是 JSON 时 400。
	r = e.do(dlg, "GET", "/v1/sources/declared-name?type=script&command=apple-pim-source&source_type=calendar&config=%7B%22kind%22%3A%22calendar%22%7D", "")
	if r.Code != 200 || r.Body.String() != `{"name":{"en":"en","zh":"script|apple-pim-source|calendar|{\"kind\":\"calendar\"}"}}`+"\n" {
		t.Fatalf("declared-name: %d %s", r.Code, r.Body)
	}
	if r := e.web("GET", "/v1/sources/declared-name?type=script&command=", ""); r.Code != 200 || r.Body.String() != `{"name":null}`+"\n" {
		t.Fatalf("no declaration: %d %s", r.Code, r.Body)
	}
	if r := e.web("GET", "/v1/sources/declared-name?command=x&config=%7B", ""); r.Code != 400 {
		t.Fatalf("bad config: %d %s", r.Code, r.Body)
	}
}

// GET /sources 与 GET /sources/{id} 带发件人结论；self-sender 只对声明了 identity 的来源、只给 Web。
func TestSourceSenderAndSelfSenderRoutes(t *testing.T) {
	e := setup(t)
	for _, b := range []string{`{"id":"src_a","name":"a","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`,
		`{"id":"src_s","name":"s","type":"script","command":"/opt/x.sh","schedule":"1h","timeout":60}`} {
		if r := e.web("POST", "/v1/sources", b); r.Code != 201 {
			t.Fatalf("register: %d %s", r.Code, r.Body)
		}
	}
	var list struct {
		Sources []struct {
			ID     string
			Sender *Sender
		}
	}
	e.web("GET", "/v1/sources", "").into(&list)
	if len(list.Sources) != 2 || list.Sources[0].Sender == nil || list.Sources[0].Sender.Trust != "verified" || list.Sources[0].Sender.Hint.Zh != "用户名" ||
		list.Sources[1].Sender == nil || list.Sources[1].Sender.Trust != "unverified" || list.Sources[1].Sender.Hint != nil {
		t.Fatalf("list sender: %+v", list.Sources)
	}
	if r := e.web("GET", "/v1/sources/src_s", ""); !strings.Contains(r.Body.String(), `"sender":{"trust":"unverified"}`) {
		t.Fatalf("get sender: %s", r.Body)
	}
	if r := e.web("GET", "/v1/settings/sources/src_a/self-sender", ""); r.Code != 200 || r.Body.String() != `{"sender":"me-on-src_a"}`+"\n" {
		t.Fatalf("self-sender: %d %s", r.Code, r.Body)
	}
	if r := e.web("GET", "/v1/settings/sources/src_s/self-sender", ""); r.Code != 404 {
		t.Fatalf("self-sender without identity: %d %s", r.Code, r.Body)
	}
	if r := e.do(e.token(auth.Delegate), "GET", "/v1/settings/sources/src_a/self-sender", ""); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("self-sender for a token: %d %s", r.Code, r.Body)
	}
}

// T6：信任的发件人只改这个来源的键；需确认的来源只能清空；只给 Web。
func TestTrustedSendersReplaceOnlyThisSource(t *testing.T) {
	e := setup(t)
	for _, b := range []string{`{"id":"src_a","name":"a","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`,
		`{"id":"src_b","name":"b","type":"pull","command":"fetch-feed","schedule":"15m","timeout":60}`,
		`{"id":"src_s","name":"s","type":"script","command":"/opt/x.sh","schedule":"1h","timeout":60}`} {
		if r := e.web("POST", "/v1/sources", b); r.Code != 201 {
			t.Fatalf("register: %d %s", r.Code, r.Body)
		}
	}
	// 以前在需确认来源上填过的条目（旧版本的集中页能写进去）
	if err := e.st.Update(context.Background(), func(tx *store.Tx) error {
		_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "seed", func(p *policy.Policy) error {
			p.ForwardAllowlist = map[string][]string{"src_b": {"bob"}, "src_s": {"mallory"}}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	allow := func() map[string][]string {
		var out map[string][]string
		e.st.View(context.Background(), func(tx *store.Tx) error { _, p, err := policy.Stored(tx); out = p.ForwardAllowlist; return err })
		return out
	}
	if r := e.web("PUT", "/v1/settings/sources/src_a/trusted-senders", `{"senders":["me"]}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"senders":["me"]`) {
		t.Fatalf("put trusted: %d %s", r.Code, r.Body)
	}
	if got := allow(); len(got["src_a"]) != 1 || got["src_b"][0] != "bob" || got["src_s"][0] != "mallory" {
		t.Fatalf("other keys changed: %v", got)
	}
	if r := e.web("PUT", "/v1/settings/sources/src_s/trusted-senders", `{"senders":["me"]}`); r.Code != 400 || !strings.Contains(r.Body.String(), "sender_unverifiable") {
		t.Fatalf("unverified source must refuse a list: %d %s", r.Code, r.Body)
	}
	if r := e.web("PUT", "/v1/settings/sources/src_s/trusted-senders", `{"senders":[]}`); r.Code != 200 {
		t.Fatalf("clearing an unverified source: %d %s", r.Code, r.Body)
	}
	if got := allow(); got["src_s"] != nil || got["src_b"][0] != "bob" {
		t.Fatalf("clear: %v", got)
	}
	if e.events("allowlist.changed") != 3 {
		t.Fatalf("allowlist.changed = %d, want 3 (seed, set, clear)", e.events("allowlist.changed"))
	}
	if r := e.do(e.token(auth.Delegate), "PUT", "/v1/settings/sources/src_a/trusted-senders", `{"senders":["x"]}`); r.Code != 403 || r.code() != "tier_closed" { // 信任的发件人是 3a：没放开档位的 Agent 得 23
		t.Fatalf("token: %d %s", r.Code, r.Body)
	}
}

// 处理方式（§9.3）：默认常规处理；只有 Web 本人能改，没开权限组的钥匙得 tier_closed；取值只认两个。
func TestSourceHandlingModeRoute(t *testing.T) {
	e := setup(t)
	if r := e.web("POST", "/v1/sources", hook); r.Code != 201 || !strings.Contains(r.Body.String(), `"handling_mode":"normal"`) {
		t.Fatalf("register: %d %s", r.Code, r.Body)
	}
	const path = "/v1/sources/src_hook"
	if r := e.do(e.token(auth.Delegate), "PATCH", path, `{"handling_mode":"remind_only"}`); r.Code != 403 || r.code() != "tier_closed" {
		t.Fatalf("delegate: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", path, `{"handling_mode":"silent"}`); r.Code != 400 {
		t.Fatalf("bad mode: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", path, `{"handling_mode":"remind_only"}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"handling_mode":"remind_only"`) {
		t.Fatalf("web: %d %s", r.Code, r.Body)
	}
	if r := e.web("PATCH", path, `{"handling_mode":"daily_review"}`); r.Code != 400 {
		t.Fatalf("retired daily_review handling mode must be 400: %d %s", r.Code, r.Body)
	}
}
