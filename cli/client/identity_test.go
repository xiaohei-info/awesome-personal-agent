package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// recorder answers every request with {} and remembers the headers it got.
type recorder struct {
	*httptest.Server
	mu  sync.Mutex
	got []http.Header
}

func newRecorder(t *testing.T, body string) *recorder {
	rc := &recorder{}
	rc.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.mu.Lock()
		rc.got = append(rc.got, r.Header.Clone())
		rc.mu.Unlock()
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(rc.Close)
	return rc
}

func (rc *recorder) headers() []http.Header {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]http.Header(nil), rc.got...)
}

func writeKey(t *testing.T, home, name, url, token string) {
	t.Helper()
	if err := WriteKeyFile(KeyPath(home, name), Credentials{URL: url, Token: token}); err != nil {
		t.Fatal(err)
	}
}

var seenArgs struct {
	as, session string
	args        []string
}

func init() {
	Register("echoargs", "", func(c *Ctx, a []string) error {
		seenArgs.as, seenArgs.session, seenArgs.args = c.as, c.Session, a
		return nil
	})
}

// APA_URL / APA_TOKEN are refused before any command runs: exit 2, nothing sent, even when a key is saved.
func TestAddressOrTokenInEnvironmentIsRefused(t *testing.T) {
	rc := newRecorder(t, `{}`)
	home := keyed(t, rc.URL, "t")
	for _, env := range []map[string]string{{"APA_URL": rc.URL}, {"APA_TOKEN": "t"}, {"APA_URL": rc.URL, "APA_TOKEN": "t"}} {
		r := apa(t, env, home, "", "items")
		if r.code != 2 || !strings.Contains(r.errOut, "APA_") || !strings.Contains(r.errOut, "apa login") {
			t.Errorf("%v: %+v", env, r)
		}
		if r := apa(t, env, home, "", "login", "--url", rc.URL, "--token", "t"); r.code != 2 {
			t.Errorf("login with %v: %+v", env, r)
		}
	}
	if n := len(rc.headers()); n != 0 {
		t.Fatalf("refused invocations sent %d requests", n)
	}
}

// One source per invocation: --as, then APA_AGENT, then the default login. A missing selected key is exit 3 with no request
// and no fallback to another file.
func TestKeySelectionHasOneSourceAndNoFallback(t *testing.T) {
	f := newFake(t, "d", "h", "a")
	home := t.TempDir()
	writeKey(t, home, "", f.URL, "d")
	writeKey(t, home, "hermes", f.URL, "h")
	writeKey(t, home, "alma", f.URL, "a")
	last := func() string { s := f.tokens(); return s[len(s)-1] }

	cases := []struct {
		env  map[string]string
		args []string
		want string
	}{
		{map[string]string{}, []string{"items"}, "Bearer d"},
		{map[string]string{"APA_AGENT": "hermes"}, []string{"items"}, "Bearer h"},
		{map[string]string{"APA_AGENT": "hermes"}, []string{"--as", "alma", "items"}, "Bearer a"},
		{map[string]string{}, []string{"--as=alma", "items"}, "Bearer a"},
	}
	for _, c := range cases {
		if r := apa(t, c.env, home, "", c.args...); r.code != 0 || last() != c.want {
			t.Errorf("%v %v: %+v sent %s", c.env, c.args, r, last())
		}
	}
	n := len(f.tokens())
	for _, c := range []struct {
		env  map[string]string
		args []string
	}{
		{map[string]string{}, []string{"--as", "ghost", "items"}},
		{map[string]string{"APA_AGENT": "ghost"}, []string{"items"}},
	} {
		r := apa(t, c.env, home, "", c.args...)
		if r.code != 3 || !strings.Contains(r.errOut, "apa login --as ghost") || !strings.Contains(r.errOut, "ghost") {
			t.Errorf("%v %v: %+v", c.env, c.args, r)
		}
	}
	if r := apa(t, map[string]string{}, home, "", "--as", "../x", "items"); r.code != 2 {
		t.Errorf("bad key name: %+v", r)
	}
	if len(f.tokens()) != n {
		t.Fatalf("a missing or invalid key sent requests: %v", f.tokens()[n:])
	}
}

// --as / --session are global only before the command; after it they belong to the subcommand.
func TestGlobalFlagsOnlyBeforeTheCommand(t *testing.T) {
	home := t.TempDir()
	if r := apa(t, map[string]string{}, home, "", "--as", "alma", "--pretty", "--session=s9", "echoargs", "use", "x", "--as", "default", "--session", "s1"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if seenArgs.as != "alma" || seenArgs.session != "s9" || strings.Join(seenArgs.args, " ") != "use x --as default --session s1" {
		t.Fatalf("global/sub flags mixed up: %+v", seenArgs)
	}
	for _, args := range [][]string{{"--as"}, {"--session"}} {
		if r := apa(t, map[string]string{}, home, "", args...); r.code != 2 || !strings.Contains(r.errOut, "needs a value") {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

// X-APA-Session comes only from --session; X-APA-Harness is never sent (the harness is the one bound to the key).
func TestSessionHeaderOnlyFromFlag(t *testing.T) {
	rc := newRecorder(t, `{}`)
	home := keyed(t, rc.URL, "t")
	if r := apa(t, map[string]string{}, home, "", "items"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if r := apa(t, map[string]string{}, home, "", "--session", "s2", "items"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	h := rc.headers()
	if len(h) != 2 || h[0].Get("X-APA-Session") != "" || h[1].Get("X-APA-Session") != "s2" {
		t.Fatalf("session headers: %v", h)
	}
	for _, x := range h {
		if x.Get("X-APA-Harness") != "" || x.Get("Authorization") != "Bearer t" {
			t.Fatalf("unexpected headers: %v", x)
		}
	}
}

// login --as writes keys/<name>.json (0600) and leaves the default login alone; the global form is the same.
func TestLoginAsWritesNamedKey(t *testing.T) {
	f := newFake(t, "good")
	home := t.TempDir()
	r := apa(t, map[string]string{}, home, "", "login", "--as", "reviewer.box", "--url", f.URL, "--token", "good")
	if r.code != 0 || !strings.Contains(r.out, `"as":"reviewer.box"`) {
		t.Fatalf("%+v", r)
	}
	st, err := os.Stat(filepath.Join(home, "keys", "reviewer.box.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("named key file: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(home, "credentials.json")); err == nil {
		t.Fatal("login --as must not write the default login")
	}
	if r := apa(t, map[string]string{}, home, "good\n", "--as", "hermes", "login", "--url", f.URL, "--token", "-"); r.code != 0 {
		t.Fatalf("global --as login: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, "keys", "hermes.json")); err != nil {
		t.Fatal(err)
	}
	if r := apa(t, map[string]string{}, home, "", "--as", "a", "login", "--as", "b", "--url", f.URL, "--token", "good"); r.code != 2 {
		t.Fatalf("conflicting names: %+v", r)
	}
	n := len(f.tokens())
	if r := apa(t, map[string]string{}, home, "", "login", "--as", "../x", "--url", f.URL, "--token", "good"); r.code != 2 || len(f.tokens()) != n {
		t.Fatalf("invalid name must be refused before any request: %+v", r)
	}
	if r := apa(t, map[string]string{"APA_AGENT": "reviewer.box"}, home, "", "items"); r.code != 0 {
		t.Fatalf("saved named key unusable: %+v", r)
	}
}

// whoami merges the local choice (source, name, file, url) with what the kernel says about the key.
func TestWhoamiReportsKeyFileAndKernelIdentity(t *testing.T) {
	rc := newRecorder(t, `{"credential":"cred_1","kind":"worker","agent":"hermes","harness":"hermes","session":"s7","unattended":false}`)
	home := t.TempDir()
	writeKey(t, home, "hermes", rc.URL, "h")
	r := apa(t, map[string]string{}, home, "", "--as", "hermes", "--session", "s7", "whoami")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.out), &out); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"source": "--as", "name": "hermes", "file": filepath.Join(home, "keys", "hermes.json"), "url": rc.URL,
		"credential": "cred_1", "kind": "worker", "agent": "hermes", "session": "s7"}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %v, want %v (%s)", k, out[k], v, r.out)
		}
	}
	if strings.Contains(r.out, `"h"`) {
		t.Fatalf("whoami must not print the token: %s", r.out)
	}
	if h := rc.headers(); len(h) != 1 || h[0].Get("X-APA-Session") != "s7" {
		t.Fatalf("whoami request: %v", h)
	}
	if r := apa(t, map[string]string{"APA_AGENT": "ghost"}, home, "", "whoami"); r.code != 3 || !strings.Contains(r.errOut, "APA_AGENT") {
		t.Fatalf("missing key: %+v", r)
	}
}
