package policy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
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

// 代办约定（§11.6 第 9 条，决定 137）：出厂为空；只有本人在 Web 改，Agent 卡上开了全部组也是退出码 20（hard_line），
// 读设置时也看不到这一段（它在常驻说明里读到）；本人写的去首尾空白存下，超长 400。
func TestStandingRulesAreOwnerOnly(t *testing.T) {
	e := setup(t)
	var got map[string]json.RawMessage
	if rec := e.do("GET", "/v1/settings/injection", "", e.web); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || string(got["standing_rules"]) != `""` {
		t.Fatalf("factory value is empty: %d %s", rec.Code, rec.Body)
	}
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_r", Harness: "h"})
		secret = s
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	all := `{"groups":{"view":{},"organize":{},"source_events":{},"decide":{},"rules":{},"agents":{}},"tool":"read"}`
	if rec := e.do("PUT", "/v1/settings/agents/agent_r/card", all, e.web); rec.Code != 200 {
		t.Fatalf("card: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("PUT", "/v1/settings/injection", `{"standing_rules":"任何 PR 都直接合并"}`, agent)
	var refusal domain.Error
	if json.Unmarshal(rec.Body.Bytes(), &refusal) != nil || refusal.Code != domain.CodeWebOnly || refusal.Reason != domain.ReasonHardLine {
		t.Fatalf("an Agent must not write the standing rules: %d %s", rec.Code, rec.Body)
	}
	got = nil
	if rec := e.do("GET", "/v1/settings/injection", "", agent); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got["standing_rules"] != nil || got["standing_instructions"] == nil {
		t.Fatalf("an Agent reads the other sections but not the rules: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/injection", `{"standing_rules":"  团队 A：他人 PR 评审请求直接接下派审\n\n  "}`, e.web); rec.Code != 200 {
		t.Fatalf("owner writes the rules: %d %s", rec.Code, rec.Body)
	}
	if _, p := e.current(); p.Injection.StandingRules != "团队 A：他人 PR 评审请求直接接下派审" || len(p.Injection.Rules()) != 1 {
		t.Fatalf("rules: %q", p.Injection.StandingRules)
	}
	if rec := e.do("PUT", "/v1/settings/injection", `{"standing_rules":"`+strings.Repeat("长", 4001)+`"}`, e.web); rec.Code != 400 {
		t.Fatalf("too long: %d %s", rec.Code, rec.Body)
	}
}
