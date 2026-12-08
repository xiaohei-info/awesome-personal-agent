package serve

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 自定义判据的清理：去掉旧版内置判据的偏置句与对话增量条目，错乱的编号按出现顺序重排；干净的判据原样返回。
func TestCleanJudgePrompt(t *testing.T) {
	in := "判断标准：\n1. 需要处理的判「是」。宁可少漏真正要办的事，拿不准时不强行判「否」。\n3. 仅回答是否。\n\n" +
		"### 一、判「是」\n- 别人托办的事。\n\n### 二、判「否」\n- 广告。\n\n### 五、明确不用处理\n- 验证码。\n" +
		"- 主会话对话捕获（`conversation.delta`）中已当场拍板的事。\n- 群里点名他人的讨论。"
	want := "判断标准：\n1. 需要处理的判「是」。\n2. 仅回答是否。\n\n" +
		"### 一、判「是」\n- 别人托办的事。\n\n### 二、判「否」\n- 广告。\n\n### 三、明确不用处理\n- 验证码。\n- 群里点名他人的讨论。"
	if got := cleanJudgePrompt(in); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if again := cleanJudgePrompt(want); again != want {
		t.Fatalf("a clean prompt changed:\n%s", again)
	}
	en := "Standard: answer yes for real work. Better not to miss something that really needs doing: when unsure, do not force a \"no\".\n\n### 1. Yes\n- a\n\n### 3. No\n- b"
	if got := cleanJudgePrompt(en); got != "Standard: answer yes for real work.\n\n### 1. Yes\n- a\n\n### 2. No\n- b" {
		t.Fatalf("en: %q", got)
	}
	if cleanJudgePrompt("") != "" {
		t.Fatal("an empty prompt stays empty")
	}
}

// 只留判断端点后的一次性策略迁移（§16.5）：带着已取消端点段的旧文档写成新版本，不再带 generate_endpoint、model_endpoint
// 与其中的密钥、思考强度的 judge/write 两项，自定义判据清理过；其余设置不变，旧版本不改写；再启动不再写；新装的账本什么也不写。
func TestSwitchJudgeOnly(t *testing.T) {
	reg, err := registry()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fresh, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if err := switchJudgeOnly(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if docs := policyDocs(t, fresh); len(docs) != 0 {
		t.Fatalf("a fresh ledger got a policy version: %v", docs)
	}

	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	doc, _ := policy.Sections(policy.Default())
	for k, v := range map[string]string{
		"judge_endpoint":    `{"url":"http://judge.example/v1","api_key":"sk-judge","protocol":"probability-judgment/1"}`,
		"generate_endpoint": `{"url":"http://gen.example/v1","model":"g","api_key":"sk-gen","max_material_tokens":16000}`,
		"thinking":          `{"judge":"low","write":"high","background":"low"}`,
		"source_pipeline":   `{"judge_prompt":"1. 要做的判是。拿不准时不强行判「否」。\n3. 只答是否。\n- 对话捕获（conversation.delta）里已办结的不算。","owner_identity":"阿江"}`,
	} {
		doc[k] = json.RawMessage(v)
	}
	old, _ := json.Marshal(doc)
	if err := st.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO policy_version (version, doc, at) VALUES (1, ?, 1)`, string(old))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := switchJudgeOnly(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	docs := policyDocs(t, st)
	if len(docs) != 2 || docs[0] != string(old) {
		t.Fatalf("want the old version kept and exactly one new version, got %d", len(docs))
	}
	for _, gone := range []string{"generate_endpoint", "sk-gen", `"write"`, `"judge":"low"`, "拿不准", "conversation.delta"} {
		if strings.Contains(docs[1], gone) {
			t.Errorf("new version still has %q: %s", gone, docs[1])
		}
	}
	var p policy.Policy
	if err := st.View(ctx, func(tx *store.Tx) (err error) { _, p, err = policy.Stored(tx); return }); err != nil {
		t.Fatal(err)
	}
	if p.JudgeEndpoint == nil || p.JudgeEndpoint.APIKey != "sk-judge" || p.Thinking.Background != "low" ||
		p.SourcePipeline.JudgePrompt != "1. 要做的判是。\n2. 只答是否。" || p.SourcePipeline.OwnerIdentity != "阿江" {
		t.Fatalf("policy after the switch: %+v %+v", p.JudgeEndpoint, p.SourcePipeline)
	}
}

// 执行者切换已在同一次启动里重写过策略（旧端点段已落掉）的账本：判据里的旧条目照样清理一次，之后不再改动。
func TestSwitchJudgeOnlyCleansPromptWithoutRetiredKeys(t *testing.T) {
	reg, err := registry()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	put := func(prompt string) {
		t.Helper()
		if err := st.Update(ctx, func(tx *store.Tx) error {
			_, err := policy.Update(tx, judgeSwitchActor, "seed", func(p *policy.Policy) error { p.SourcePipeline.JudgePrompt = prompt; return nil })
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("1. 要做的判是。拿不准时不强行判「否」。\n2. 对话增量（conversation.delta）不算。\n3. 只答是否。")
	for range 2 {
		if err := switchJudgeOnly(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	if docs := policyDocs(t, st); len(docs) != 2 {
		t.Fatalf("want the seed and exactly one cleaned version, got %d", len(docs))
	}
	var p policy.Policy
	if err := st.View(ctx, func(tx *store.Tx) (err error) { _, p, err = policy.Stored(tx); return }); err != nil {
		t.Fatal(err)
	}
	if p.SourcePipeline.JudgePrompt != "1. 要做的判是。\n2. 只答是否。" {
		t.Fatalf("judge prompt after the switch: %q", p.SourcePipeline.JudgePrompt)
	}
	// 本人之后写的判据即使编号不连续，也不再被迁移改动。
	put("2. 本人自己的编号。")
	if err := switchJudgeOnly(ctx, st); err != nil {
		t.Fatal(err)
	}
	if docs := policyDocs(t, st); len(docs) != 3 {
		t.Fatalf("the owner's later prompt was rewritten: %d versions", len(docs))
	}
}

func policyDocs(t *testing.T, st *store.Store) (docs []string) {
	t.Helper()
	if err := st.View(context.Background(), func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT doc FROM policy_version ORDER BY version`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var d string
			if err := r.Scan(&d); err != nil {
				return err
			}
			docs = append(docs, d)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return docs
}

// 带着已取消端点段、但自定义判据里没有旧版偏置句与对话增量条目的旧文档：端点段落掉，判据原样保留，不按编号习惯重排。
func TestSwitchJudgeOnlyKeepsCleanCustomPrompt(t *testing.T) {
	reg, err := registry()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prompt := "## 3. 判「是」\n2. 别人托办的事。\n5. 有截止时间的。\n\n### 五、判「否」\n1. 广告。"
	doc, _ := policy.Sections(policy.Default())
	doc["model_endpoint"] = json.RawMessage(`{"url":"http://gen.example/v1","model":"g","api_key":"sk-gen"}`)
	sp, _ := json.Marshal(map[string]string{"judge_prompt": prompt})
	doc["source_pipeline"] = sp
	old, _ := json.Marshal(doc)
	if err := st.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO policy_version (version, doc, at) VALUES (1, ?, 1)`, string(old))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := switchJudgeOnly(ctx, st); err != nil {
		t.Fatal(err)
	}
	docs := policyDocs(t, st)
	if len(docs) != 2 || strings.Contains(docs[1], "model_endpoint") {
		t.Fatalf("want one new version without model_endpoint, got %d: %v", len(docs), docs)
	}
	var p policy.Policy
	if err := st.View(ctx, func(tx *store.Tx) (err error) { _, p, err = policy.Stored(tx); return }); err != nil {
		t.Fatal(err)
	}
	if p.SourcePipeline.JudgePrompt != prompt {
		t.Fatalf("a clean custom prompt was rewritten: %q", p.SourcePipeline.JudgePrompt)
	}
}
