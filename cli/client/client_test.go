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
		case "/v1/whoami": // 令牌形如 <agent>-key 的属于该 Agent，其余不属于任何 Agent
			agent, _ := strings.CutSuffix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-key")
			if !strings.HasSuffix(r.Header.Get("Authorization"), "-key") {
				agent = ""
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"agent": agent})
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

// keyed is a fresh APA_HOME whose default login is url + token.
func keyed(t *testing.T, url, token string) string {
	t.Helper()
	home := t.TempDir()
	if err := WriteKeyFile(KeyPath(home, ""), Credentials{URL: url, Token: token}); err != nil {
		t.Fatal(err)
	}
	return home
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
	home := keyed(t, f.URL, "tok")
	want := map[domain.Code]int{
		domain.CodeInternal: 1, domain.CodeInvalidRequest: 2, domain.CodeUnauthenticated: 3,
		domain.CodePermissionDenied: 4, domain.CodeNotFound: 5, domain.CodeConflict: 6,
		domain.CodeWebOnly: 20, domain.CodeReauthRequired: 20, domain.CodeExecutorNotAllowed: 21, domain.CodeTierClosed: 23,
	}
	for code, exit := range want {
		r := apa(t, map[string]string{}, home, "", "fail", string(code))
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
	r := apa(t, map[string]string{}, keyed(t, url, "tok"), "", "items")
	if r.code != 7 || !strings.Contains(r.errOut, `"code":"unreachable"`) {
		t.Fatalf("%+v", r)
	}
}

func TestNonStandardErrorBodyIsNotEchoed(t *testing.T) {
	f := newFake(t, "tok")
	r := apa(t, map[string]string{}, keyed(t, f.URL, "tok"), "", "html")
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
	r := apa(t, map[string]string{}, keyed(t, srv.URL, "t"), "", "items")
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

// 旧的全局 --evidence、--grant 在任意位置、两种写法下都被剥掉且不传给子命令（旧提示词不至于失败），也不发任何头：
// 本人原话与授权单不再是依据（§14.3）。
func TestOldEvidenceAndGrantFlagsAreDropped(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-APA-Evidence")+r.Header.Get("X-APA-Grant"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	home := keyed(t, srv.URL, "t")
	for _, args := range [][]string{{"--evidence", "owner: ok", "items"}, {"items", "--evidence=owner: ok"}, {"--grant", "grt_1", "items"}, {"items", "--grant=grt_2"}} {
		if r := apa(t, map[string]string{}, home, "", args...); r.code != 0 {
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
	r := apa(t, map[string]string{}, keyed(t, srv.URL, "t"), "", "items")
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
