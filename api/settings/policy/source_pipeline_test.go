package policy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func TestSourcePipelineEndpoint(t *testing.T) {
	e := setup(t)
	// 默认读取成功。
	if rec := e.do("GET", "/v1/settings/source-pipeline", "", e.web); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"source_pipeline"`) {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	// 合法更新保存并去空白。
	body := `{"source_pipeline":{"executor":"main","batch_size":5,"wait_minutes":15,"urgent_immediate":true,"max_batch":12,"max_retries":3,"daily_batch_limit":20,"judge_prompt":"  重要邮件优先  ","urgent_prompt":"  直接点名我的都算急  ","batch_prompt":"  保持简洁  "}}`
	if rec := e.do("PUT", "/v1/settings/source-pipeline", body, e.web); rec.Code != 200 {
		t.Fatalf("PUT valid = %d %s", rec.Code, rec.Body)
	}
	rec := e.do("GET", "/v1/settings/source-pipeline", "", e.web)
	for _, want := range []string{`"executor":"main"`, `"batch_size":5`, `"wait_minutes":15`, `"urgent_immediate":true`, `"max_batch":12`, `"max_retries":3`, `"daily_batch_limit":20`, `"judge_prompt":"重要邮件优先"`, `"urgent_prompt":"直接点名我的都算急"`, `"batch_prompt":"保持简洁"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET missing %s: %s", want, rec.Body)
		}
	}
	// 越界参数返回 400。
	if rec := e.do("PUT", "/v1/settings/source-pipeline", `{"source_pipeline":{"batch_size":999}}`, e.web); rec.Code != 400 {
		t.Fatalf("out of range batch_size = %d %s", rec.Code, rec.Body)
	}
	// 急件判据超长返回 400；存空串即跟随内置，GET 不再带这个键。
	if rec := e.do("PUT", "/v1/settings/source-pipeline", `{"source_pipeline":{"urgent_prompt":"`+strings.Repeat("急", 12001)+`"}}`, e.web); rec.Code != 400 {
		t.Fatalf("too long urgent_prompt = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/source-pipeline", `{"source_pipeline":{"urgent_prompt":"   "}}`, e.web); rec.Code != 200 {
		t.Fatalf("PUT blank urgent_prompt = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/settings/source-pipeline", "", e.web); strings.Contains(rec.Body.String(), "urgent_prompt") {
		t.Fatalf("blank urgent_prompt follows the built-in: %s", rec.Body)
	}
	// 未知字段返回 400。
	if rec := e.do("PUT", "/v1/settings/source-pipeline", `{"source_pipeline":{"unknown_field":1}}`, e.web); rec.Code != 400 {
		t.Fatalf("unknown field = %d %s", rec.Code, rec.Body)
	}
	// 旧的 /v1/settings/merge 路由已删除，返回 404。
	if rec := e.do("GET", "/v1/settings/merge", "", e.web); rec.Code != 404 {
		t.Fatalf("old /settings/merge = %d, want 404", rec.Code)
	}
	// daily_review 已独立到 /settings/daily-review，不再挂在 /settings/source-pipeline 下。
	if rec := e.do("GET", "/v1/settings/source-pipeline", "", e.web); strings.Contains(rec.Body.String(), `"daily_review"`) {
		t.Fatalf("source-pipeline must not carry daily_review: %s", rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/source-pipeline", `{"daily_review":{"at":"06:00"}}`, e.web); rec.Code != 400 {
		t.Fatalf("daily_review on source-pipeline = %d, want 400", rec.Code)
	}
}

func TestDailyReviewSettingsEndpoint(t *testing.T) {
	e := setup(t)
	if rec := e.do("GET", "/v1/settings/daily-review", "", e.web); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"daily_review"`) {
		t.Fatalf("GET /settings/daily-review = %d %s", rec.Code, rec.Body)
	}
	body := `{"daily_review":{"executor":"ops","at":"06:30","paused":true,"prompt":"  Focus on promises  "}}`
	if rec := e.do("PUT", "/v1/settings/daily-review", body, e.web); rec.Code != 200 {
		t.Fatalf("PUT valid = %d %s", rec.Code, rec.Body)
	}
	rec := e.do("GET", "/v1/settings/daily-review", "", e.web)
	for _, want := range []string{`"executor":"ops"`, `"at":"06:30"`, `"paused":true`, `"prompt":"Focus on promises"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET missing %s: %s", want, rec.Body)
		}
	}
	// Retired max_batch field is rejected on PUT.
	if rec := e.do("PUT", "/v1/settings/daily-review", `{"daily_review":{"max_batch":20}}`, e.web); rec.Code != 400 {
		t.Fatalf("PUT max_batch = %d, want 400", rec.Code)
	}
	// Empty prompt restores default (omitted in JSON).
	if rec := e.do("PUT", "/v1/settings/daily-review", `{"daily_review":{"prompt":"   "}}`, e.web); rec.Code != 200 {
		t.Fatalf("PUT blank prompt = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/settings/daily-review", "", e.web); strings.Contains(rec.Body.String(), `"prompt"`) {
		t.Fatalf("blank prompt must restore default: %s", rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/daily-review", `{"daily_review":{"at":"25:00"}}`, e.web); rec.Code != 400 {
		t.Fatalf("invalid at = %d, want 400", rec.Code)
	}
}

// 来源处理段决定谁来跑批处理、用什么指令，归"Agent 与执行者配置"：只开规则组的 Agent 改不了，开了 Agent 组的可以。
func TestSourcePipelineNeedsAgentsGroup(t *testing.T) {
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
	card := func(groups string) {
		t.Helper()
		if rec := e.do("PUT", "/v1/settings/agents/agent_a/card", `{"groups":{`+groups+`},"tool":"read"}`, e.web); rec.Code != http.StatusOK {
			t.Fatalf("set card: %d %s", rec.Code, rec.Body)
		}
	}
	body := `{"source_pipeline":{"batch_prompt":"x"}}`
	card(`"view":{},"rules":{}`)
	if rec := e.do("PUT", "/v1/settings/source-pipeline", body, agent); !refused(errCode(t, rec)) {
		t.Fatalf("rules group must not change source_pipeline: %d %s", rec.Code, rec.Body)
	}
	card(`"view":{},"agents":{}`)
	if rec := e.do("PUT", "/v1/settings/source-pipeline", body, agent); rec.Code != http.StatusOK {
		t.Fatalf("agents group may change source_pipeline: %d %s", rec.Code, rec.Body)
	}
}
