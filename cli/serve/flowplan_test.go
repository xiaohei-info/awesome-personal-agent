package serve

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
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
