package serve

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
)

// The flow plan routes are wired to the flow engine's read models and flow.amend: an id that is not a flow or a turn is
// the engine's 404, a bad page parameter is 400, and an amend body that names the flow is refused before the command.
func TestFlowPlanRoutesReachTheFlowEngine(t *testing.T) {
	k := assembled(t)
	key := issue(t, k, auth.Spec{Kind: auth.Delegate, Audience: auth.AudienceInternal})
	for _, c := range []struct {
		method, path, body string
		code               int
		why                string
	}{
		{"GET", "/v1/flows/itm_none/plan", "", 404, "itm_none"},
		{"GET", "/v1/flows/itm_none/plan?limit=0", "", 400, "limit"},
		{"GET", "/v1/flows/itm_none/plan/units/u1", "", 404, "itm_none"},
		{"GET", "/v1/flows/itm_none/plan/revisions?cursor=x", "", 400, "cursor"},
		{"GET", "/v1/turns/itm_none/obligations", "", 404, "itm_none"},
		{"POST", "/v1/flows/itm_none/amend", `{"id":"itm_x","base_rev":1,"ops":[]}`, 400, "comes from the URL"},
		{"POST", "/v1/flows/itm_none/amend", `{"base_rev":1,"ops":[{"op":"hold_unit","unit":"u1","held":true}]}`, 404, "itm_none"},
		{"POST", "/v1/flows/itm_none/roles", `{"role_override":{"implementer":{"thinking":"low"}}}`, 404, "itm_none"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		k.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.why) {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

// Ext and webhook credentials serve other purposes and cannot read flows, plans, revisions or obligations.
func TestFlowReadRoutesRefuseExtAndWebhookCredentials(t *testing.T) {
	k := assembled(t)
	for name, spec := range map[string]auth.Spec{
		"ext":     {Kind: auth.Ext, Scope: "export"},
		"webhook": {Kind: auth.Webhook, Scope: "src_x"},
	} {
		key := issue(t, k, spec)
		for _, path := range []string{"/v1/flows", "/v1/flows/itm_none", "/v1/flows/itm_none/plan",
			"/v1/flows/itm_none/plan/units/u1", "/v1/flows/itm_none/plan/revisions", "/v1/turns/itm_none/obligations"} {
			if code, body := getAs(k, key, path); code != 403 || !strings.Contains(body, "permission_denied") {
				t.Errorf("%s GET %s: %d %s", name, path, code, body)
			}
		}
	}
}

// The base branch of POST /flows is looked up by the reader before the flow starts: a missing branch refuses the start,
// the default branch is the same as none, any other is kept in spec.flow.base. A start with unmapped roles is a 409
// that names them.
func TestFlowStartChecksTheBaseBranch(t *testing.T) {
	for _, c := range []struct {
		name, reader string
		exit, code   int
		want         string
	}{
		{"missing", `{"error":{"code":"branch_not_found","message":"gone"}}`, 3, 409, "does not exist"},
		{"default", `{"commit":"abc","branch":"feature/x","default":true}`, 0, 201, ""},
		{"other", `{"commit":"abc","branch":"feature/x"}`, 0, 201, "feature/x"},
		{"unreadable", `{"error":{"code":"unreadable","message":"could not resolve host"}}`, 1, 201, "feature/x"}, // the executor checks it
		{"bad config", `{"error":{"code":"bad_config","message":"config.repo"}}`, 2, 409, "config.repo"},
		{"project default", `{"error":{"code":"branch_not_found","message":"gone"}}`, 3, 409, "does not exist"},
		{"unmapped", `{"commit":"abc","branch":"feature/x"}`, 0, 409, "no executor is configured for: implementer, reviewer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stdinLog := fakeReader(t, c.reader, c.exit)
			k := agentsKernel(t)
			key := issue(t, k, auth.Spec{Kind: auth.Delegate, Audience: auth.AudienceInternal})
			var ps struct{ Projects []struct{ ID, Name string } }
			_, list := getAs(k, key, "/v1/projects")
			_ = json.Unmarshal([]byte(list), &ps)
			i := slices.IndexFunc(ps.Projects, func(p struct{ ID, Name string }) bool { return p.Name == "widgets" })
			if i < 0 {
				t.Fatalf("no project: %s", list)
			}
			if c.name != "unmapped" { // every role of the playbook needs an executor that can run
				k.do(t, command.Chain{}, "executor.register", map[string]any{"harness": "hx", "headless": map[string]any{
					"command": []string{"true", "{prompt}"}, "session": map[string]any{"extract": "$.session_id"}, "access": map[string]any{"read": []string{}}},
					"executors": []map[string]any{{"id": "hx.a", "kind": "external-cli"}}})
				k.do(t, command.Chain{}, "project.automation", map[string]any{"id": ps.Projects[i].ID,
					"role_executor": map[string]string{"implementer": "hx.a", "reviewer": "hx.a"}})
			}
			var it struct{ ID string }
			_ = json.Unmarshal(k.do(t, command.Chain{}, "item.create", map[string]any{"kind": "task", "title": "t", "phase": "open", "project": ps.Projects[i].ID}), &it)
			base := `,"base":"feature/x"`
			if c.name == "project default" { // the start names none: the repository's own is looked up the same way
				k.do(t, command.Chain{}, "project.repo.update", map[string]any{"id": ps.Projects[i].ID, "remote": agmRepo, "base": "feature/x"})
				base = ""
			}
			req := httptest.NewRequest("POST", "/v1/flows", strings.NewReader(`{"item":"`+it.ID+`","playbook":"change-delivery"`+base+`}`))
			req.Header.Set("Authorization", "Bearer "+key)
			rec := httptest.NewRecorder()
			k.srv.Handler().ServeHTTP(rec, req)
			var out struct{ Flow struct{ Base string } }
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			if rec.Code != c.code || c.code == 201 && out.Flow.Base != c.want || c.code != 201 && !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if in, _ := os.ReadFile(stdinLog); !strings.Contains(string(in), `"branch":"feature/x"`) || !strings.Contains(string(in), agmRepo) {
				t.Fatalf("reader input: %s", in)
			}
		})
	}
}
