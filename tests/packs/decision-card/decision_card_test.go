package decisioncard

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	kp "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

func loadPack(t *testing.T) *kp.Pack {
	t.Helper()
	l := kp.New(kp.Options{Builtin: rootpacks.FS, Kinds: items.NewKinds()})
	rej, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rej {
		if r.Pack == "decision-card" {
			t.Fatalf("decision-card rejected by loader: %s", r.Reason)
		}
	}
	p, ok := l.Get("decision-card")
	if !ok {
		t.Fatal("decision-card is not an active builtin pack")
	}
	return p
}

// 内核不调生成模型（§8.1）：卡片文案、一句话摘要与修订摘要三个生成型提示词不再随包，包里只剩判断型。
func TestNoGenerativePrompts(t *testing.T) {
	p := loadPack(t)
	for _, gone := range []string{"decision-card-copy", "one-line-summary", "revision-summary"} {
		if _, ok := p.Prompts[gone]; ok {
			t.Errorf("%s must be removed", gone)
		}
	}
	for name, pr := range p.Prompts {
		if pr.Meta.Agent != "judge" {
			t.Errorf("%s is %s, want judge", name, pr.Meta.Agent)
		}
	}
}

// flow-screening：web_only 初筛是判断型，不声明 event_stats（C.7、§8.4）；投递阈值（v0.1 delivery-threshold）与
// 投递推迟判定（delivery-defer，已取消 2026-11-23）都不再随包。
func TestJudgePromptsAndScreeningHasNoEventStats(t *testing.T) {
	p := loadPack(t)
	for _, gone := range []string{"delivery-threshold", "delivery-defer"} {
		if _, old := p.Prompts[gone]; old {
			t.Errorf("%s must be removed", gone)
		}
	}
	sc, ok := p.Prompts["web-only-screening"]
	if !ok {
		t.Fatal("missing web-only-screening prompt")
	}
	if sc.Meta.Agent != "judge" || sc.Meta.QuestionType != "yes_no" || !sc.Meta.SingleShot || sc.Meta.OnUndecided != "yes" || sc.Meta.Band == nil ||
		len(sc.Meta.AnswerBy) != 1 || sc.Meta.AnswerBy[0] != "classifier" {
		t.Fatalf("web-only-screening must be a single_shot yes_no judge with on_undecided yes: %+v", sc.Meta)
	}
	if sc.Meta.EventStats != "" {
		t.Errorf("web-only-screening must not declare event_stats, got %q", sc.Meta.EventStats)
	}
}

// 包内不含 harness 名、不声明 auto、无规则（纯提示词包）。
func TestPackIsDeclarativeAndHarnessNeutral(t *testing.T) {
	p := loadPack(t)
	if len(p.ClockRules)+len(p.EventRules)+len(p.SourceRules) != 0 {
		t.Error("decision-card declares prompts only, no rules")
	}
	for name, pr := range p.Prompts {
		for _, h := range []string{"claude", "codex", "hermes", "openclaw", "himalaya"} {
			if strings.Contains(strings.ToLower(pr.Body), h) {
				t.Errorf("prompt %s mentions harness/tool name %q", name, h)
			}
		}
		if pr.Meta.RunAs != "" {
			t.Errorf("prompt %s must not be a main_session prompt", name)
		}
	}
}
