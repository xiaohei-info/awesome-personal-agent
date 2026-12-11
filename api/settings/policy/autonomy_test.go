package policy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	kpolicy "github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 自治约定（§7.2、§14.3，决定 138）：新安装是「先问我」；只有本人在 Web 改，Agent 卡上开了全部组读写都是 20（hard_line）；
// 表格按行给预设值、生效值与来源，权限卡没开「替我拍板」的 Agent 列在自动的行上；补充说明去首尾空白存下，超长与未知行键 400。
func TestAutonomyIsOwnerOnly(t *testing.T) {
	e := setup(t)
	type view struct {
		Preset        string            `json:"preset"`
		Rows          map[string]string `json:"rows"`
		Supplement    string            `json:"supplement"`
		PolicyVersion int               `json:"policy_version"`
		Table         []autonomyRow     `json:"table"`
		Presets       map[string]map[string]string
	}
	read := func() view {
		t.Helper()
		var v view
		if rec := e.do("GET", "/v1/settings/autonomy", "", e.web); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("read: %d %s", rec.Code, rec.Body)
		}
		return v
	}
	if v := read(); v.Preset != kpolicy.PresetAskMe || len(v.Table) != 16 || v.Table[0].Value != kpolicy.AutonomyOwner ||
		v.Presets[kpolicy.PresetRoutine]["merge_own"] != kpolicy.AutonomyAuto || v.Presets[kpolicy.PresetRoutine]["merge_external"] != kpolicy.AutonomyOwner {
		t.Fatalf("a new install asks first: %+v", v)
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
	for _, m := range []string{"GET", "PUT"} {
		rec := e.do(m, "/v1/settings/autonomy", `{"preset":"full"}`, agent)
		var refusal domain.Error
		if json.Unmarshal(rec.Body.Bytes(), &refusal) != nil || refusal.Code != domain.CodeWebOnly || refusal.Reason != domain.ReasonHardLine {
			t.Fatalf("%s by an Agent with every group open must be 20: %d %s", m, rec.Code, rec.Body)
		}
	}

	if rec := e.do("PUT", "/v1/settings/autonomy", `{"preset":"routine","rows":{"merge_own":"owner"},"supplement":"  评审任务书必读 AGENTS.md \n"}`, e.web); rec.Code != 200 {
		t.Fatalf("owner writes: %d %s", rec.Code, rec.Body)
	}
	v := read()
	if v.Preset != kpolicy.PresetRoutine || v.Supplement != "评审任务书必读 AGENTS.md" || v.Rows["merge_own"] != kpolicy.AutonomyOwner {
		t.Fatalf("saved: %+v", v)
	}
	rows := map[domain.AskClass]autonomyRow{}
	for _, r := range v.Table {
		rows[r.Row] = r
	}
	if r := rows[domain.ClassMergeOwn]; r.PresetValue != kpolicy.AutonomyAuto || r.Value != kpolicy.AutonomyOwner || r.Source != "override" || len(r.CardClosedAgents) != 0 {
		t.Fatalf("override row: %+v", r)
	}
	if r := rows[domain.ClassAcceptReview]; r.Value != kpolicy.AutonomyAuto || r.Source != "preset" || r.Group != "decision" {
		t.Fatalf("preset row: %+v", r)
	}

	// 卡上没开「替我拍板」的 Agent：自动的行对它是本人定，页面列出它。
	none := `{"groups":{"view":{},"organize":{}},"tool":"read"}`
	if rec := e.do("PUT", "/v1/settings/agents/agent_n/card", none, e.web); rec.Code != 200 {
		t.Fatalf("card: %d %s", rec.Code, rec.Body)
	}
	if r := read().Table[0]; strings.Join(r.CardClosedAgents, ",") != "agent_n" {
		t.Fatalf("card-closed agents: %+v", r)
	}
	// 「替我拍板」只对部分项目开放的卡不算关掉：在那些项目里自动的行照样自动定。顶层列表给页面草稿态用（改成自动的行也能提示）。
	limited := `{"groups":{"view":{},"organize":{},"decide":{}},"decide_projects":["prj_a"],"tool":"read"}`
	if rec := e.do("PUT", "/v1/settings/agents/agent_p/card", limited, e.web); rec.Code != 200 {
		t.Fatalf("card: %d %s", rec.Code, rec.Body)
	}
	var top struct {
		CardClosedAgents []string `json:"card_closed_agents"`
	}
	if rec := e.do("GET", "/v1/settings/autonomy", "", e.web); json.Unmarshal(rec.Body.Bytes(), &top) != nil || strings.Join(top.CardClosedAgents, ",") != "agent_n" {
		t.Fatalf("top-level card-closed agents: %s", rec.Body)
	}
	if r := read().Table[0]; strings.Join(r.CardClosedAgents, ",") != "agent_n" {
		t.Fatalf("a project-limited card is not closed: %+v", r)
	}

	for _, bad := range []string{`{"rows":{"merge":"auto"}}`, `{"rows":{"merge_own":"yes"}}`, `{"preset":"wild"}`,
		`{"supplement":"` + strings.Repeat("长", kpolicy.MaxSupplementRunes+1) + `"}`, `{}`} {
		if rec := e.do("PUT", "/v1/settings/autonomy", bad, e.web); rec.Code != 400 {
			t.Fatalf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
}
