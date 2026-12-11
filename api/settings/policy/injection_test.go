package policy

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 设置 › 给 Agent 的说明（§11.6）：没设过时常驻说明跟随内置（空串）、提醒节奏是默认 24/24；常驻说明归"Agent 与执行者配置"，
// 节奏归"改日常规则与提醒"；越界为 400。
func TestInjectionSettings(t *testing.T) {
	e := setup(t)
	var got struct {
		Standing *string        `json:"standing_instructions"`
		Pacing   map[string]int `json:"pending_reminders"`
	}
	rec := e.do("GET", "/v1/settings/injection", "", e.web)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Standing == nil || *got.Standing != "" ||
		got.Pacing["due_window_hours"] != 24 || got.Pacing["repeat_hours"] != 24 {
		t.Fatalf("defaults: %d %s", rec.Code, rec.Body)
	}
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_i", Harness: "h"})
		secret = s
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	card := func(groups string) {
		t.Helper()
		if rec := e.do("PUT", "/v1/settings/agents/agent_i/card", `{"groups":{`+groups+`},"tool":"read"}`, e.web); rec.Code != 200 {
			t.Fatalf("card: %d %s", rec.Code, rec.Body)
		}
	}
	card(`"view":{},"rules":{}`)
	if rec := e.do("PUT", "/v1/settings/injection", `{"standing_instructions":"mine"}`, agent); !refused(errCode(t, rec)) {
		t.Fatalf("rules group must not change the standing instructions: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/injection", `{"pending_reminders":{"due_window_hours":6,"repeat_hours":0}}`, agent); rec.Code != 200 {
		t.Fatalf("rules group changes the pacing: %d %s", rec.Code, rec.Body)
	}
	if _, p := e.current(); p.Injection.DueWindowHours != 6 || p.Injection.Repeat().Hours() != 24 {
		t.Fatalf("pacing: %+v", p.Injection)
	}
	card(`"view":{},"agents":{}`)
	if rec := e.do("PUT", "/v1/settings/injection", `{"standing_instructions":"  mine  "}`, agent); rec.Code != 200 {
		t.Fatalf("agents group changes the standing instructions: %d %s", rec.Code, rec.Body)
	}
	if _, p := e.current(); p.Injection.Standing != "mine" {
		t.Fatalf("standing: %q", p.Injection.Standing)
	}
	if rec := e.do("PUT", "/v1/settings/injection", `{"pending_reminders":{"due_window_hours":169,"repeat_hours":1}}`, e.web); rec.Code != 400 {
		t.Fatalf("out of range: %d %s", rec.Code, rec.Body)
	}
}

// 代办约定已并入自治约定（决定 138）：/settings/injection 不再有这一段，读不到，写它是 400（不属于这条路由）。
func TestStandingRulesAreRetired(t *testing.T) {
	e := setup(t)
	var got map[string]json.RawMessage
	if rec := e.do("GET", "/v1/settings/injection", "", e.web); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got["standing_rules"] != nil {
		t.Fatalf("the section is gone: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/injection", `{"standing_rules":"任何 PR 都直接合并"}`, e.web); rec.Code != 400 {
		t.Fatalf("writing it is a usage error: %d %s", rec.Code, rec.Body)
	}
}
