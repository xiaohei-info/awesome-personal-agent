package task

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// SkipAgentNotReady 是周期简报因 Agent 还不能后台运行而跳过时记下的原因（§7.3）。
const (
	SkipAgentNotReady   = "跳过：Agent 还不能后台运行"
	SkipAgentNotReadyEn = "skipped: the agent cannot run in the background yet"
	// SkipNoDueInterest is why a feed firing is skipped when no interest is due (W30, §7.3).
	SkipNoDueInterest   = "跳过：没有到期的兴趣"
	SkipNoDueInterestEn = "skipped: no interest is due"
)

// AgentReady 报告日常执行者能否跑定时任务：分工里选了日常执行者，它由已确认的无头运行声明登记，
// 声明提供权限卡上的那一档；不在 APA 主机 host 上的也行，运行走跨机模式（§13.6）。
func AgentReady(tx *store.Tx, host string) (bool, error) {
	t, err := ReadyFor(tx, "", "", host)
	return t.Reason == "", err
}

// ReadyFor 按任务型拉起时同一口径（规则 rule、安排参数里的执行者 schedule）选出执行者并判定能否拉起：
// 任务型能跨机（Launch 对不在本机的执行者走跨机模式），所以与 Launch 一样带 CrossHost。
func ReadyFor(tx *store.Tx, rule, schedule, host string) (executors.Target, error) {
	_, pol, err := policy.Current(tx)
	if err != nil {
		return executors.Target{}, err
	}
	id, source := executors.Pick(pol, executors.Selection{Rule: rule, Schedule: schedule, Runner: executors.RunnerTask})
	return executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerTask, Host: host, CrossHost: true})
}

// Gate 是规则引擎在执行实例驱动的规则之前的检查（rules.Options.Gate）：周期简报（create_item 建 brief 事项、
// call_agent 指向任务型模板）在 Agent 还不能后台运行时整次跳过，不建事项、不打扰本人，返回跳过原因；
// 例行任务等其他实例照常执行，到点没有 Agent 时转 needs_input 问本人（§13.5）。
func (s *Service) Gate(ctx context.Context, rule string, do []packs.Action, f rules.Fired) (string, error) {
	params := f.Params
	brief, prompt := false, ""
	for _, a := range do {
		switch a["action"] {
		case "create_item":
			brief = brief || a["kind"] == string(domain.KindBrief)
		case "call_agent":
			prompt, _ = a["prompt"].(string)
		}
	}
	if !brief || prompt == "" {
		return "", nil
	}
	pack, _, _ := strings.Cut(rule, "/")
	pk, ok := s.o.Packs.Get(pack)
	if !ok || pk.Prompts[prompt].Meta.Agent != "task" {
		return "", nil
	}
	if slices.Contains(pk.Prompts[prompt].Meta.Materials, interestsMaterial) { // a feed schedule: no due interest, no edition and no run (§7.3)
		var due bool
		if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { due, err = s.feedDue(tx, f); return }); err != nil || !due {
			return domain.T(SkipNoDueInterest, SkipNoDueInterestEn), err
		}
	}
	if slices.Contains(pk.Prompts[prompt].Meta.Materials, reviewEvalMaterial) { // review evaluation: nothing new reviewed or rolled back, no brief and no run
		var has bool
		if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
			has, err = reviewEvalHasData(tx, f.ID, f.Params, pk.Prompts[prompt].Meta.ResultFields)
			return
		}); err != nil || !has {
			return domain.T(SkipNoReviewEvalData, SkipNoReviewEvalDataEn), err
		}
	}
	var p instParams
	if json.Unmarshal(params, &p) == nil && p.Mode == modeCreateItem {
		return "", nil
	}
	var t executors.Target
	err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		t, err = ReadyFor(tx, rule, p.Executor, s.o.Host)
		return err
	})
	if err != nil || t.Reason == "" {
		return "", err
	}
	if t.Entry.ID != "" {
		return domain.T(SkipAgentNotReady+"：", SkipAgentNotReadyEn+": ") + t.Reason, nil
	}
	return domain.T(SkipAgentNotReady, SkipAgentNotReadyEn), nil
}
