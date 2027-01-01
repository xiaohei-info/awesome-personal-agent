package flows_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// --base goes to the body as given; without it the body carries none.
func TestStartBaseFlag(t *testing.T) {
	if code, body := apa(t, "itm_1", "--playbook", "change-delivery", "--base", "feature/x"); code != 0 || body["base"] != "feature/x" {
		t.Fatalf("exit %d, body %v", code, body)
	}
	if _, body := apa(t, "itm_1", "--playbook", "change-delivery"); body["base"] != nil || body["bases"] != nil {
		t.Fatalf("no --base: body %v", body)
	}
	code, body := apa(t, "itm_1", "--playbook", "change-delivery", "--base", "o/server=feature/x", "--base", "git@h:o/web.git=temp/a=b")
	if bases, _ := body["bases"].(map[string]any); code != 0 || len(bases) != 2 || bases["o/server"] != "feature/x" || bases["git@h:o/web.git"] != "temp/a=b" || body["base"] != nil {
		t.Fatalf("by repository: exit %d, body %v", code, body)
	}
	for _, bad := range [][]string{{"--base", "x", "--base", "y"}, {"--base", "o/r=x", "--base", "y"}, {"--base", "o/r=x", "--base", "o/r=y"}, {"--base", "=x"}} {
		if code, _ := apa(t, append([]string{"itm_1", "--playbook", "change-delivery"}, bad...)...); code != 2 {
			t.Fatalf("%v: exit %d, want 2", bad, code)
		}
	}
}

// --role is repeatable and accepts comma-separated executor pools; without it the body carries none.
func TestStartRoleFlagBuildsRoleExecutor(t *testing.T) {
	code, body := apa(t, "itm_1", "--playbook", "change-delivery", "--role", "implementer=team-a@host1", "--role", " reviewer = team-b ")
	roles, _ := body["role_executor"].(map[string]any)
	if code != 0 || len(roles) != 2 || roles["implementer"] != "team-a@host1" || roles["reviewer"] != "team-b" {
		t.Fatalf("exit %d, body %v", code, body)
	}
	// Comma-separated and repeated flags for the same role merge into an ordered executor pool.
	code, body = apa(t, "itm_1", "--playbook", "doc-plan",
		"--role", "implementer=team-a@h1, team-b@h2",
		"--role", "implementer=team-c@h3",
		"--role", "reviewer=rev-a,rev-b")
	roles, _ = body["role_executor"].(map[string]any)
	implPool, _ := roles["implementer"].([]any)
	revPool, _ := roles["reviewer"].([]any)
	if code != 0 || len(implPool) != 3 || implPool[0] != "team-a@h1" || implPool[1] != "team-b@h2" || implPool[2] != "team-c@h3" ||
		len(revPool) != 2 || revPool[0] != "rev-a" || revPool[1] != "rev-b" {
		t.Fatalf("pool exit %d, body %v", code, body)
	}
	if code, body := apa(t, "itm_1", "--playbook", "change-delivery"); code != 0 || body["role_executor"] != nil {
		t.Fatalf("no --role: exit %d, body %v", code, body)
	}
}

// A malformed --role (missing '=', empty executor, or duplicate executor in one role) is a usage error (exit 2).
func TestStartRoleFlagRejectsBadForms(t *testing.T) {
	for _, role := range []string{"implementer", "=team-a", "implementer=", " = ", "a=x,", "a=,x", "a=x,,y", "a=x,x"} {
		if code, body := apa(t, "itm_1", "--playbook", "p", "--role", role); code != 2 || body != nil {
			t.Errorf("--role %q: exit %d, sent %v", role, code, body)
		}
	}
	if code, body := apa(t, "itm_1", "--playbook", "p", "--role", "a=x", "--role", "a=x"); code != 2 || body != nil {
		t.Errorf("duplicate executor across flags: exit %d, sent %v", code, body)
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

// run runs `apa flow <args>` against a fake API and returns the exit code, the request line (with the query) and body.
func run(t *testing.T, args ...string) (code int, req string, body map[string]any) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req = r.Method + " " + r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	vars := map[string]string{"APA_HOME": clienttest.Home(t, ts.URL, "tok")}
	var out, errb bytes.Buffer
	env := client.Env{Getenv: func(s string) string { return vars[s] }, UserHome: t.TempDir(),
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}
	return client.Main(append([]string{"--session", "s1", "flow"}, args...), env), req, body
}

func file(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.json")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// flow units, obligations: reads of the plan and a turn's obligations.
func TestUnitsAndObligationsRead(t *testing.T) {
	if code, req, _ := run(t, "units", "itm_1", "--state", "pending", "--repo", "r", "--limit", "50", "--cursor", "1.2"); code != 0 ||
		req != "GET /v1/flows/itm_1/plan?cursor=1.2&limit=50&repo=r&state=pending" {
		t.Fatalf("units: exit %d, %s", code, req)
	}
	for _, n := range []string{"0", "-1"} {
		if code, req, _ := run(t, "units", "itm_1", "--limit", n); code != 2 || req != "" {
			t.Errorf("--limit %s: exit %d, sent %s", n, code, req)
		}
	}
	if code, req, _ := run(t, "obligations", "itm_t1"); code != 0 || req != "GET /v1/turns/itm_t1/obligations" {
		t.Fatalf("obligations: exit %d, %s", code, req)
	}
}

// flow amend: the ops of --ops first, then the shortcut flags in the order given, as one batch.
func TestAmendBuildsOneBatch(t *testing.T) {
	ops := file(t, `[{"op":"add_unit","id":"u9","title":"t","purpose":"scope"}]`)
	code, req, body := run(t, "amend", "itm_1", "--base-rev", "3", "--ops", ops, "--hold", "u2", "--add-dep", "u1:u3", "--abandon", "u4", "--release", "u5", "--complexity", "u6=light", "--reason", "r")
	got, _ := json.Marshal(body["ops"])
	want := `[{"id":"u9","op":"add_unit","purpose":"scope","title":"t"},{"held":true,"op":"hold_unit","unit":"u2"},{"from":"u1","op":"add_dep","to":"u3"},` +
		`{"op":"abandon_unit","unit":"u4"},{"held":false,"op":"hold_unit","unit":"u5"},{"complexity":"light","op":"set_complexity","unit":"u6"}]`
	if code != 0 || req != "POST /v1/flows/itm_1/amend" || body["base_rev"] != float64(3) || body["reason"] != "r" || string(got) != want {
		t.Fatalf("exit %d, %s %v", code, req, body)
	}
	for _, args := range [][]string{{"--hold", "u2"}, {"--base-rev", "1"}, {"--base-rev", "1", "--add-dep", "u1"}, {"--base-rev", "1", "--ops", file(t, `{}`)}} {
		if code, req, _ := run(t, append([]string{"amend", "itm_1"}, args...)...); code != 2 || req != "" {
			t.Errorf("%v: exit %d, sent %s", args, code, req)
		}
	}
}

// flow report: --plan, --plan-delta, --obligations, --artifact and --artifact-rev go into the result; a field the result
// file already has is a usage error.
func TestReportMergesAttachments(t *testing.T) {
	res := file(t, `{"conclusion":"advance","summary":"s"}`)
	code, req, body := run(t, "report", "itm_t1", "--file", res, "--plan", file(t, `{"units":[{"id":"u1","title":"a"}]}`),
		"--plan-delta", file(t, `{"base_rev":1,"ops":[]}`), "--obligations", file(t, `[{"id":"a:1","status":"pass","locator":"file:x"}]`),
		"--artifact", "design_doc="+file(t, "# design"), "--artifact-rev", "acceptance=rev_1")
	arts, _ := json.Marshal(body["artifacts"])
	if code != 0 || req != "POST /v1/turns/itm_t1/result" || body["plan"] == nil || body["plan_delta"] == nil || body["obligations"] == nil ||
		string(arts) != `[{"content":"# design","kind":"design_doc"},{"kind":"acceptance","revision":"rev_1"}]` {
		t.Fatalf("exit %d, %s %v", code, req, body)
	}
	withPlan := file(t, `{"conclusion":"advance","summary":"s","plan":{"units":[]}}`)
	for _, args := range [][]string{{"--file", withPlan, "--plan", file(t, `{}`)}, {"--file", res, "--artifact", "x"}, {"--file", res, "--plan", "-", "--obligations", "-"}} {
		if code, req, _ := run(t, append([]string{"report", "itm_t1"}, args...)...); code != 2 || req != "" {
			t.Errorf("%v: exit %d, sent %s", args, code, req)
		}
	}
	// Only the file part of --artifact is checked for -: a result file whose path ends in =- is a plain file.
	odd := filepath.Join(t.TempDir(), "r=-")
	if err := os.WriteFile(odd, []byte(`{"conclusion":"advance","summary":"s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, body := run(t, "report", "itm_t1", "--file", odd, "--artifact", "notes=-"); code != 0 || body["artifacts"] == nil {
		t.Fatalf("file ending in =- with an artifact from stdin: exit %d, %v", code, body)
	}
}

// flow budget: each given addition is a key of the body; none is a usage error.
func TestBudgetAdditions(t *testing.T) {
	if code, req, body := run(t, "budget", "itm_1", "--add-fixes", "2", "--add-fixes-per-unit", "1"); code != 0 || req != "POST /v1/flows/itm_1/budget" ||
		len(body) != 2 || body["add_fixes"] != float64(2) || body["add_fixes_per_unit"] != float64(1) {
		t.Fatalf("exit %d, %s %v", code, req, body)
	}
	if code, _, body := run(t, "budget", "itm_1", "--add-turns", "3"); code != 0 || len(body) != 1 || body["add_turns"] != float64(3) {
		t.Fatalf("add-turns: exit %d, %v", code, body)
	}
	if code, req, _ := run(t, "budget", "itm_1"); code != 2 || req != "" {
		t.Fatalf("no addition: exit %d, sent %s", code, req)
	}
	for _, args := range [][]string{{"--add-fixes", "0"}, {"--add-turns", "3", "--add-fixes-per-unit", "0"}, {"--add-turns", "-1"}} {
		if code, req, _ := run(t, append([]string{"budget", "itm_1"}, args...)...); code != 2 || req != "" {
			t.Errorf("%v: exit %d, sent %s", args, code, req)
		}
	}
}

// flow roles (and flow start) turn --role, --model and --thinking into role_executor and role_override; an empty value
// removes a setting in flow roles and is a usage error in flow start.
func TestRoleSettingsFlags(t *testing.T) {
	code, req, body := run(t, "roles", "itm_1", "--role", "implementer@light=a@h1,b", "--model", "implementer=m1", "--thinking", "implementer=low", "--thinking", "reviewer=", "--role", "verifier=", "--reason", "r")
	got, _ := json.Marshal(body)
	want := `{"reason":"r","role_executor":{"implementer@light":["a@h1","b"],"verifier":""},"role_override":{"implementer":{"model":"m1","thinking":"low"},"reviewer":{"thinking":""}}}`
	if code != 0 || req != "POST /v1/flows/itm_1/roles" || string(got) != want {
		t.Fatalf("exit %d, %s %s", code, req, got)
	}
	if code, body := apa(t, "itm_1", "--playbook", "p", "--thinking", "implementer=low"); code != 0 || body["role_override"] == nil || body["role_executor"] != nil {
		t.Fatalf("start: exit %d, %v", code, body)
	}
	for _, args := range [][]string{{"roles", "itm_1"}, {"roles", "itm_1", "--model", "m1"}, {"roles", "itm_1", "--role", "a=,x"}, {"roles", "itm_1", "--role", "a=x", "--role", "a="},
		{"roles", "itm_1", "--thinking", "a=x", "--thinking", "a=y"}, {"start", "itm_1", "--playbook", "p", "--model", "a="}} {
		if code, req, _ := run(t, args...); code != 2 || req != "" {
			t.Errorf("%v: exit %d, sent %s", args, code, req)
		}
	}
}
