package policy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	kpolicy "github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 策略段按组判（§14.3）：Agent 的权限卡开放"改日常规则与提醒"才能改这一组的段，没开是 23；
// 只有本人的段（权限卡、渠道回答人）对任何 Agent 都是 20，不读权限卡。权限卡本身只有 Web 本人能设。
func TestSettingsSectionsFollowPermissionCard(t *testing.T) {
	e := setup(t)
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_a", Harness: "h"})
		secret = s
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }

	change := `{"background_run_timeout_sec":1800}`
	rules := `{"groups":{"view":{},"organize":{},"source_events":{},"rules":{}},"tool":"read"}`
	if rec := e.do("PUT", "/v1/settings/policy", change, agent); rec.Code != http.StatusForbidden || errCode(t, rec) != domain.CodeTierClosed {
		t.Fatalf("rules while closed: want 23 tier_closed, got %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/agents/agent_a/card", rules, agent); errCode(t, rec) != domain.CodeWebOnly {
		t.Fatalf("an Agent must not set its own card: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/agents/agent_a/card", rules, e.web); rec.Code != http.StatusOK {
		t.Fatalf("owner sets the card: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/policy", change, agent); rec.Code != http.StatusOK {
		t.Fatalf("rules once opened: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/access-limits", `{"agent_cards":{}}`, agent); errCode(t, rec) != domain.CodeWebOnly {
		t.Fatalf("the cards stay owner-only even with every group open: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/agents/agent_a/card", `{"groups":{"purge":{}}}`, e.web); rec.Code != http.StatusBadRequest {
		t.Fatalf("purge without an expiry is refused: %d %s", rec.Code, rec.Body)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		_, p, err := kpolicy.Stored(tx)
		if p.BackgroundRunTimeoutSec != 1800 {
			t.Fatalf("change not saved: %d", p.BackgroundRunTimeoutSec)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// refused：设置路由对没放开档位的钥匙的三种拒绝口径之一。
func refused(c domain.Code) bool {
	return c == domain.CodeWebOnly || c == domain.CodeTierClosed || c == domain.CodePermissionDenied
}

// TestWebReauthDecoupledFromGroupAgents verifies Plan A:
// (a) Web non-Fresh (> 10 min) can update routine GroupAgents settings without reauth;
// (b) Web non-Fresh still gets CodeReauthRequired on high-risk GroupAgents sections and all grave/owner-only groups;
// (c) An Agent without GroupAgents is still rejected with CodeTierClosed (agents) on those routine settings.
func TestWebReauthDecoupledFromGroupAgents(t *testing.T) {
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, kpolicy.Module, command.Module, core.Module, items.Module, executors.Module, instances.Module, proc.Module, projects.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := auth.New(nil)
	if err := st.Update(bg, func(tx *store.Tx) error { return core.SetOwnerPassword(tx, ownerPW) }); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	srv, err := core.New(core.Deps{Store: st, Auth: a, Now: func() time.Time { return now }, Groups: []core.RouteGroup{Routes(st, a)}})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:5000"
		if mod != nil {
			mod(req)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Log in as Web owner, then advance past the 10-minute reauth window so Fresh == false.
	loginRec := do("POST", "/v1/auth/login", `{"password":"`+ownerPW+`"}`, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body)
	}
	var loginOut struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginOut)
	var sessCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == core.SessionCookie {
			sessCookie = c
		}
	}
	web := func(r *http.Request) {
		r.AddCookie(sessCookie)
		r.Header.Set(core.CSRFHeader, loginOut.CSRF)
	}
	now = now.Add(core.ReauthWindow + time.Minute)

	// (a) Routine GroupAgents settings succeed for non-Fresh Web owner.
	routine := []struct {
		name string
		path string
		body string
	}{
		{"default_executor", "/v1/settings/policy", `{"default_executor":"exec_a"}`},
		{"main_executor", "/v1/settings/policy", `{"main_executor":"exec_main"}`},
		{"rule_executor", "/v1/settings/policy", `{"rule_executor":{"r1":"exec_a"}}`},
		{"role_executor", "/v1/settings/policy", `{"role_executor":{"reviewer":["exec_a"]}}`},
		{"main_session_id", "/v1/settings/policy", `{"main_session_id":"sess_1"}`},
		{"thinking", "/v1/settings/policy", `{"thinking":{"background":"medium"}}`},
		{"background_persona", "/v1/settings/policy", `{"background_persona":true}`},
		{"daily_review", "/v1/settings/daily-review", `{"daily_review":{"executor":"exec_a","at":"23:00"}}`},
		{"source_pipeline", "/v1/settings/source-pipeline", `{"source_pipeline":{"executor":"exec_a"}}`},
	}
	for _, tc := range routine {
		if rec := do("PUT", tc.path, tc.body, web); rec.Code != http.StatusOK {
			t.Fatalf("stale web PUT %s (%s): want 200, got %d %s", tc.path, tc.name, rec.Code, rec.Body)
		}
	}

	// (b) High-risk GroupAgents sections, mixed routine+high-risk PUT, and all other grave/owner-only groups still require reauth.
	highRisk := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"standing_instructions", "PUT", "/v1/settings/injection", `{"standing_instructions":"custom"}`},
		{"main_session_launch", "PUT", "/v1/settings/policy", `{"main_session_launch":{"by_harness":{"h":"cmd"}}}`},
		{"mixed_routine_and_main_session_launch", "PUT", "/v1/settings/policy", `{"default_executor":"exec_b","main_session_launch":{"by_harness":{"h":"cmd"}}}`},
		{"channel_answerers_owner", "PUT", "/v1/settings/allowlists", `{"channel_answerers":{"tg":["u1"]}}`},
		{"agent_card_owner", "PUT", "/v1/settings/agents/agent_a/card", `{"groups":{"view":{}},"tool":"read"}`},
		{"autonomy_owner", "PUT", "/v1/settings/autonomy", `{"preset":"routine"}`},
		{"vaults_outbound", "PUT", "/v1/settings/note-vaults", `{"vaults":[]}`},
		{"judge_endpoint_outbound", "PUT", "/v1/settings/model-endpoints", `{"judge_endpoint":null}`},
		{"delete_channel_channels", "DELETE", "/v1/settings/channels/foo", ``},
	}
	for _, tc := range highRisk {
		rec := do(tc.method, tc.path, tc.body, web)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != domain.CodeReauthRequired {
			t.Fatalf("stale web %s %s (%s): want 403 reauth_required, got %d %s", tc.method, tc.path, tc.name, rec.Code, rec.Body)
		}
	}

	// (c) Agent without GroupAgents (even with GroupRules open) is still rejected with tier_closed (agents).
	var secret string
	if err := st.Update(bg, func(tx *store.Tx) error {
		_, s, err := a.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_a", Harness: "h"})
		secret = s
		if err != nil {
			return err
		}
		_, err = kpolicy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *kpolicy.Policy) error {
			p.AgentCards["agent_a"] = kpolicy.DefaultCard().With(kpolicy.GroupRules)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	for _, tc := range routine {
		rec := do("PUT", tc.path, tc.body, agent)
		var b struct {
			Code  domain.Code `json:"code"`
			Group string      `json:"group"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		if rec.Code != http.StatusForbidden || b.Code != domain.CodeTierClosed || b.Group != string(authz.GroupAgents) {
			t.Fatalf("agent without GroupAgents PUT %s (%s): want 403 tier_closed (agents), got %d %s", tc.path, tc.name, rec.Code, rec.Body)
		}
	}

	// Opening GroupAgents allows the Agent to update the routine settings.
	if err := st.Update(bg, func(tx *store.Tx) error {
		_, err := kpolicy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *kpolicy.Policy) error {
			p.AgentCards["agent_a"] = kpolicy.DefaultCard().With(kpolicy.GroupRules, kpolicy.GroupAgents)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range routine {
		if rec := do("PUT", tc.path, tc.body, agent); rec.Code != http.StatusOK {
			t.Fatalf("agent with GroupAgents PUT %s (%s): want 200, got %d %s", tc.path, tc.name, rec.Code, rec.Body)
		}
	}
}
