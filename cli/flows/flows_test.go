package flows_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client/clienttest"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/flows"
)

// apa runs the CLI against a fake API that records the body of the last POST /flows.
func apa(t *testing.T, args ...string) (code int, body map[string]any) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = map[string]any{}
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	vars := map[string]string{"APA_HOME": clienttest.Home(t, ts.URL, "tok")}
	var out, errb bytes.Buffer
	env := client.Env{Getenv: func(s string) string { return vars[s] }, UserHome: t.TempDir(),
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}
	return client.Main(append([]string{"--session", "s1", "flow", "start"}, args...), env), body
}

// --role is repeatable and becomes role_executor of POST /flows; without it the body carries none.
func TestStartRoleFlagBuildsRoleExecutor(t *testing.T) {
	code, body := apa(t, "itm_1", "--playbook", "change-delivery", "--role", "implementer=team-a@host1", "--role", " reviewer = team-b ")
	roles, _ := body["role_executor"].(map[string]any)
	if code != 0 || len(roles) != 2 || roles["implementer"] != "team-a@host1" || roles["reviewer"] != "team-b" {
		t.Fatalf("exit %d, body %v", code, body)
	}
	if code, body := apa(t, "itm_1", "--playbook", "change-delivery"); code != 0 || body["role_executor"] != nil {
		t.Fatalf("no --role: exit %d, body %v", code, body)
	}
}

// A malformed --role is a usage error (exit 2) and nothing is sent.
func TestStartRoleFlagRejectsBadForms(t *testing.T) {
	for _, role := range []string{"implementer", "=team-a", "implementer=", " = "} {
		if code, body := apa(t, "itm_1", "--playbook", "p", "--role", role); code != 2 || body != nil {
			t.Errorf("--role %q: exit %d, sent %v", role, code, body)
		}
	}
	if code, body := apa(t, "itm_1", "--playbook", "p", "--role", "a=x", "--role", "a=y"); code != 2 || body != nil {
		t.Errorf("duplicate role: exit %d, sent %v", code, body)
	}
}

// flow failover posts to /flows/{id}/failover with the optional turn and reason.
func TestFailoverPostsTurn(t *testing.T) {
	var path string
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		body = map[string]any{}
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	vars := map[string]string{"APA_HOME": clienttest.Home(t, ts.URL, "tok")}
	var out, errb bytes.Buffer
	env := client.Env{Getenv: func(s string) string { return vars[s] }, UserHome: t.TempDir(),
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}
	code := client.Main([]string{"--session", "s1", "flow", "failover", "itm_1", "--turn", "itm_t1"}, env)
	if code != 0 || path != "POST /v1/flows/itm_1/failover" || body["turn"] != "itm_t1" || len(body) != 1 {
		t.Fatalf("exit %d, %s %v (%s)", code, path, body, errb.String())
	}
}
