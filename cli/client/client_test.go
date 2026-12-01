package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// fake 是内核 HTTP 的测试替身：按 token 判认证，/v1/fail/{code} 按附录 B.3 返回错误体。
type fake struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string // 收到的 Authorization
}

func newFake(t *testing.T, goodTokens ...string) *fake {
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Header.Get("Authorization"))
		f.mu.Unlock()
		ok := false
		for _, g := range goodTokens {
			ok = ok || r.Header.Get("Authorization") == "Bearer "+g
		}
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(domain.NewError(domain.CodeUnauthenticated, "credential is missing, unknown, revoked or expired", "obtain a valid credential in Web"))
			return
		}
		if rest, found := strings.CutPrefix(r.URL.Path, "/v1/fail/"); found {
			code := domain.Code(rest)
			e := domain.NewError(code, "mechanism only", "do the next thing")
			if code == domain.CodeExecutorNotAllowed {
				e.Allowed = []string{"work-host.codex"}
			}
			w.WriteHeader(code.HTTPStatus())
			_ = json.NewEncoder(w).Encode(e)
			return
		}
		switch r.URL.Path {
		case "/v1/items":
			_, _ = w.Write([]byte(`{"items":[{"id":"i1","title":"T"}]}`))
		case "/v1/html":
			w.WriteHeader(502)
			_, _ = w.Write([]byte(`<html>secret ledger text</html>`))
		default:
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(domain.NewError(domain.CodeNotFound, "no such route", "check the path"))
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) tokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

type run struct {
	code        int
	out, errOut string
}

func apa(t *testing.T, env map[string]string, home string, stdin string, args ...string) run {
	t.Helper()
	var out, errb bytes.Buffer
	if home != "" {
		env["APA_HOME"] = home
	}
	e := Env{Getenv: func(k string) string { return env[k] }, UserHome: t.TempDir(),
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}
	code := Main(args, e)
	return run{code, out.String(), errb.String()}
}

func init() {
	Register("fail", "", func(c *Ctx, a []string) error { return c.Do(context.Background(), "GET", "/fail/"+a[0], nil, nil) })
	Register("items", "", func(c *Ctx, a []string) error {
		var v map[string]any
		if err := c.Do(context.Background(), "GET", "/items", nil, &v); err != nil {
			return err
		}
		return c.Print(v)
	})
	Register("html", "", func(c *Ctx, a []string) error { return c.Do(context.Background(), "GET", "/html", nil, nil) })
}

func TestLoginSavesCredentialsThenCommandsUseThem(t *testing.T) {
	f := newFake(t, "good")
	home := t.TempDir()
	r := apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "good")
	if r.code != 0 || !strings.Contains(r.out, `"ok":true`) || strings.Contains(r.out, "good") {
		t.Fatalf("login: %+v", r)
	}
	st, err := os.Stat(filepath.Join(home, "credentials.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("credential file: %v %v", st, err)
	}
	r = apa(t, map[string]string{}, home, "", "items")
	if r.code != 0 || r.out != `{"items":[{"id":"i1","title":"T"}]}`+"\n" {
		t.Fatalf("default output must be compact JSON: %+v", r)
	}
	r = apa(t, map[string]string{}, home, "", "items", "--pretty")
	if !strings.Contains(r.out, "\n  \"items\": [") {
		t.Fatalf("--pretty must indent: %q", r.out)
	}
}

func TestLoginRejectsBadTokenWithoutSaving(t *testing.T) {
	f := newFake(t, "good")
	home := t.TempDir()
	r := apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "bad")
	if r.code != 3 {
		t.Fatalf("want exit 3, got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, "credentials.json")); err == nil {
		t.Fatal("bad token must not be saved")
	}
}

func TestLoginTokenFromStdinAndEnvURL(t *testing.T) {
	f := newFake(t, "good")
	home := t.TempDir()
	r := apa(t, map[string]string{"APA_URL": f.URL}, home, "good\n", "login", "--token", "-")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestLoginUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"login"}, {"login", "--url", "ftp://x", "--token", "t"}, {"login", "--url", "http://h", "--bogus"},
		{"login", "--url", "http://h"}, {"login", "--url", "http://h", "--token", "t", "extra"},
	} {
		if r := apa(t, map[string]string{}, t.TempDir(), "", args...); r.code != 2 {
			t.Errorf("%v: want 2 got %+v", args, r)
		}
	}
}

func TestExitCodeMapping(t *testing.T) {
	f := newFake(t, "tok")
	env := map[string]string{"APA_URL": f.URL, "APA_TOKEN": "tok"}
	want := map[domain.Code]int{
		domain.CodeInternal: 1, domain.CodeInvalidRequest: 2, domain.CodeUnauthenticated: 3,
		domain.CodePermissionDenied: 4, domain.CodeNotFound: 5, domain.CodeConflict: 6,
		domain.CodeWebOnly: 20, domain.CodeReauthRequired: 20, domain.CodeExecutorNotAllowed: 21, domain.CodeTierClosed: 23,
	}
	for code, exit := range want {
		r := apa(t, env, t.TempDir(), "", "fail", string(code))
		if r.code != exit {
			t.Errorf("%s: want %d got %d", code, exit, r.code)
		}
		var e domain.Error
		if err := json.Unmarshal([]byte(r.errOut), &e); err != nil || e.Code != code || e.Why == "" || e.Next == "" {
			t.Errorf("%s: error body on stderr must carry code/why/next: %q", code, r.errOut)
		}
		if r.out != "" {
			t.Errorf("%s: stdout must stay empty on error", code)
		}
	}
}

func TestUnreachableIs7(t *testing.T) {
	f := newFake(t, "tok")
	url := f.URL
	f.Close()
	r := apa(t, map[string]string{"APA_URL": url, "APA_TOKEN": "tok"}, t.TempDir(), "", "items")
	if r.code != 7 || !strings.Contains(r.errOut, `"code":"unreachable"`) {
		t.Fatalf("%+v", r)
	}
}

func TestNonStandardErrorBodyIsNotEchoed(t *testing.T) {
	f := newFake(t, "tok")
	r := apa(t, map[string]string{"APA_URL": f.URL, "APA_TOKEN": "tok"}, t.TempDir(), "", "html")
	if r.code != 1 || strings.Contains(r.errOut, "secret ledger text") {
		t.Fatalf("%+v", r)
	}
}

func TestUnknownServerCodeCannotPickExitCode(t *testing.T) {
	// 服务端发来未登记的 code 时，退出码按 HTTP 状态归类。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"code":"made_up","why":"w","next":"n"}`))
	}))
	defer srv.Close()
	r := apa(t, map[string]string{"APA_URL": srv.URL, "APA_TOKEN": "t"}, t.TempDir(), "", "items")
	if r.code != 5 {
		t.Fatalf("%+v", r)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{{}, {"nope"}} {
		r := apa(t, map[string]string{}, t.TempDir(), "", args...)
		if r.code != 2 || !strings.Contains(r.errOut, `"next"`) {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

func TestNoCredentialIs3(t *testing.T) {
	r := apa(t, map[string]string{}, t.TempDir(), "", "items")
	if r.code != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestEnvOverridesSavedFile(t *testing.T) {
	f := newFake(t, "saved", "env")
	home := t.TempDir()
	apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "saved")
	apa(t, map[string]string{"APA_TOKEN": "env"}, home, "", "items")
	if got := f.tokens(); got[len(got)-1] != "Bearer env" {
		t.Fatalf("env token must win: %v", got)
	}
}

func TestRunModeNeverFallsBackToSavedCredentials(t *testing.T) {
	f := newFake(t, "saved", "run")
	home := t.TempDir()
	if r := apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "saved"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	n := len(f.tokens())

	// 没有运行凭据：退出 3，且不发出任何请求（更不会用 saved）。
	r := apa(t, map[string]string{"APA_RUN": "r1", "APA_URL": f.URL}, home, "", "items")
	if r.code != 3 || len(f.tokens()) != n {
		t.Fatalf("run mode must not use the saved file: %+v seen=%v", r, f.tokens())
	}
	// 运行凭据文件不可读：同样 3，不回退。
	r = apa(t, map[string]string{"APA_RUN": "r1", "APA_URL": f.URL, "APA_RUN_CREDENTIAL_FILE": filepath.Join(home, "missing")}, home, "", "items")
	if r.code != 3 || len(f.tokens()) != n {
		t.Fatalf("%+v", r)
	}
	// APA_TOKEN 作为运行凭据。
	r = apa(t, map[string]string{"APA_RUN": "r1", "APA_URL": f.URL, "APA_TOKEN": "run"}, home, "", "items")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	// 凭据文件作为运行凭据。
	cf := filepath.Join(t.TempDir(), "cred")
	_ = os.WriteFile(cf, []byte("run\n"), 0o600)
	r = apa(t, map[string]string{"APA_RUN": "r1", "APA_URL": f.URL, "APA_RUN_CREDENTIAL_FILE": cf}, home, "", "items")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	for _, s := range f.tokens()[n:] {
		if s != "Bearer run" {
			t.Fatalf("only the run credential may be sent, saw %q", s)
		}
	}
	// 运行身份下 APA_URL 也不从本机文件补。
	if r := apa(t, map[string]string{"APA_RUN": "r1", "APA_TOKEN": "run"}, home, "", "items"); r.code != 2 {
		t.Fatalf("%+v", r)
	}
	// 运行身份下不能 login。
	if r := apa(t, map[string]string{"APA_RUN": "r1"}, home, "", "login", "--url", f.URL, "--token", "x"); r.code != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestSessionHeaderAndProject(t *testing.T) {
	var gotSession, gotHarness string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSession = r.Header.Get("X-APA-Session")
		gotHarness = r.Header.Get("X-APA-Harness")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	apa(t, map[string]string{"APA_URL": srv.URL, "APA_TOKEN": "t", "APA_SESSION": "s1", "APA_HARNESS": "h1"}, t.TempDir(), "", "items")
	if gotSession != "s1" || gotHarness != "h1" {
		t.Fatalf("session/harness headers: %q %q", gotSession, gotHarness)
	}
	apa(t, map[string]string{"APA_URL": srv.URL, "APA_TOKEN": "t"}, t.TempDir(), "", "items")
	if gotHarness != "" {
		t.Fatalf("harness header sent without APA_HARNESS: %q", gotHarness)
	}
	// 会话类型不再参与判定：设了 APA_SESSION_KIND 也不发 X-APA-Session-Kind（§14.3）。
	var gotKind string
	kindSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKind = r.Header.Get("X-APA-Session-Kind")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer kindSrv.Close()
	apa(t, map[string]string{"APA_URL": kindSrv.URL, "APA_TOKEN": "t", "APA_SESSION_KIND": "direct"}, t.TempDir(), "", "items")
	if gotKind != "" {
		t.Fatalf("session kind header must not be sent: %q", gotKind)
	}
	if (&Ctx{Env: Env{Getenv: func(string) string { return "p" }}}).Project() != "p" {
		t.Fatal("project")
	}
}

// 旧的全局 --evidence、--grant 在任意位置、两种写法下都被剥掉且不传给子命令（旧提示词不至于失败），也不发任何头：
// 本人原话与授权单不再是依据（§14.3）。
func TestOldEvidenceAndGrantFlagsAreDropped(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-APA-Evidence")+r.Header.Get("X-APA-Grant"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	env := map[string]string{"APA_URL": srv.URL, "APA_TOKEN": "t"}
	for _, args := range [][]string{{"--evidence", "owner: ok", "items"}, {"items", "--evidence=owner: ok"}, {"--grant", "grt_1", "items"}, {"items", "--grant=grt_2"}} {
		if r := apa(t, env, t.TempDir(), "", args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	if len(got) != 4 || strings.Join(got, "") != "" {
		t.Fatalf("headers sent: %q", got)
	}
}

// 内核的 403 tier_closed（档位未放开）还原为退出码 23，why/next 原样交给 stderr。
func TestTierClosedIsExit23(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"code":"tier_closed","reason":"tier_closed","why":"this Agent may not decide this for the owner","next":"hand the Web link to the owner"}`))
	}))
	defer srv.Close()
	r := apa(t, map[string]string{"APA_URL": srv.URL, "APA_TOKEN": "t"}, t.TempDir(), "", "items")
	if r.code != 23 || !strings.Contains(r.errOut, "may not decide") {
		t.Fatalf("%+v", r)
	}
}

func TestCorruptSavedCredentialIs3(t *testing.T) {
	home := t.TempDir()
	_ = os.WriteFile(filepath.Join(home, "credentials.json"), []byte("{"), 0o600)
	if r := apa(t, map[string]string{}, home, "", "items"); r.code != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestDuplicateRegisterPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("want panic")
		}
	}()
	Register("login", "", login)
}

// 运行上下文文件盖过环境：工具在 harness 的常驻进程里执行时，环境是拉起那个进程的运行留下的（§7.7）。
func TestRunContextFileDecidesTheRunIdentity(t *testing.T) {
	f := newFake(t, "saved", "ctx-token", "stale-token")
	home := t.TempDir()
	if r := apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "saved"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	stale := map[string]string{"APA_RUN": "run_stale", "APA_TOKEN": "stale-token", "APA_URL": f.URL + "/"}
	with := func(path string) map[string]string {
		env := map[string]string{"APA_RUN_CONTEXT": path}
		for k, v := range stale {
			env[k] = v
		}
		return env
	}

	file := filepath.Join(t.TempDir(), "run_1")
	body := `{"run":"run_1","url":"` + f.URL + `","token":"ctx-token","run_dir":"/r","work_dir":"/w"}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := apa(t, with(file), home, "", "items"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	seen := f.tokens()
	if seen[len(seen)-1] != "Bearer ctx-token" {
		t.Fatalf("tokens = %v", seen)
	}

	// 运行已结束（文件已删）或文件损坏：退出 3，不发请求，既不用环境里的旧凭据，也不回退到本机凭据。
	n := len(seen)
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(home, "missing"), file} {
		r := apa(t, with(path), home, "", "items")
		if r.code != 3 || len(f.tokens()) != n || !strings.Contains(r.errOut, "run context") {
			t.Fatalf("%s: %+v seen=%v", path, r, f.tokens())
		}
	}
}

// 显式 APA_URL 指向另一个实例时拒绝执行（退出 2，不发请求，不打印凭据），不再被运行上下文静默盖过；一致或未设置时照常（§7.7）。
func TestExplicitURLConflictingWithRunContextIsRefused(t *testing.T) {
	f := newFake(t, "ctx-token")
	other := newFake(t, "tmp-token")
	file := filepath.Join(t.TempDir(), "run_1")
	if err := os.WriteFile(file, []byte(`{"run":"run_1","url":"`+f.URL+`","token":"ctx-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()

	r := apa(t, map[string]string{"APA_RUN_CONTEXT": file, "APA_URL": other.URL, "APA_TOKEN": "tmp-token"}, home, "", "items")
	if r.code != 2 || len(f.tokens()) != 0 || len(other.tokens()) != 0 ||
		!strings.Contains(r.errOut, other.URL) || !strings.Contains(r.errOut, f.URL) || !strings.Contains(r.errOut, "env -u APA_RUN_CONTEXT") ||
		strings.Contains(r.errOut, "ctx-token") || strings.Contains(r.errOut, "tmp-token") {
		t.Fatalf("conflict: %+v ctx=%v other=%v", r, f.tokens(), other.tokens())
	}

	for name, env := range map[string]map[string]string{
		"same url":  {"APA_RUN_CONTEXT": file, "APA_URL": f.URL, "APA_TOKEN": "tmp-token"},
		"url unset": {"APA_RUN_CONTEXT": file},
	} {
		if r := apa(t, env, home, "", "items"); r.code != 0 {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	if got := f.tokens(); len(got) != 2 || got[0] != "Bearer ctx-token" || got[1] != "Bearer ctx-token" {
		t.Fatalf("tokens = %v", got)
	}
}

// PATH 带运行标记、却没有 APA_RUN_CONTEXT：harness 没放行它。不能用环境或本机文件里的凭据（§7.7）。
func TestRunMarkWithoutContextIsRefused(t *testing.T) {
	f := newFake(t, "saved", "ctx-token", "gateway-token")
	home := t.TempDir()
	if r := apa(t, map[string]string{}, home, "", "login", "--url", f.URL, "--token", "saved"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	marked := "/usr/bin:/home/o/.apa/run-credentials/.apa-run"
	n := len(f.tokens())
	for name, env := range map[string]map[string]string{
		"saved file only": {"PATH": marked},
		"gateway token":   {"PATH": marked, "APA_URL": f.URL, "APA_TOKEN": "gateway-token"},
		"stale run":       {"PATH": marked, "APA_URL": f.URL, "APA_RUN": "run_stale", "APA_TOKEN": "gateway-token"},
	} {
		r := apa(t, env, home, "", "items")
		if r.code != 3 || len(f.tokens()) != n || !strings.Contains(r.errOut, "APA_RUN_CONTEXT did not reach") {
			t.Fatalf("%s: %+v seen=%v", name, r, f.tokens())
		}
	}

	// 反例：有上下文时照常；PATH 没有标记的普通会话照常（名字只是相近也不算）。
	file := filepath.Join(t.TempDir(), "run_1")
	if err := os.WriteFile(file, []byte(`{"run":"run_1","url":"`+f.URL+`","token":"ctx-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := apa(t, map[string]string{"PATH": marked, "APA_RUN_CONTEXT": file}, home, "", "items"); r.code != 0 {
		t.Fatalf("with context: %+v", r)
	}
	if r := apa(t, map[string]string{"PATH": "/usr/bin:/opt/not.apa-run"}, home, "", "items"); r.code != 0 {
		t.Fatalf("ordinary session: %+v", r)
	}
	seen := f.tokens()
	if got := seen[len(seen)-2:]; got[0] != "Bearer ctx-token" || got[1] != "Bearer saved" {
		t.Fatalf("tokens = %v", got)
	}
}
