package serve

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var judgeSwitchActor = domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock}

// switchJudgeOnly 是内核只留判断端点后的一次性策略迁移（§16.5），启动时在执行者切换之后运行，幂等、单事务：
// 最新一版策略还带着已取消的端点段（generate_endpoint 或 v0.1 的 model_endpoint；旧版本程序写的每一版都带），
// 或本人在来源处理设置里自定义的"要不要处理"判据还带着旧版内置判据的偏置句、对话增量条目时，写一个新版本：
// 去掉旧端点段（连同其中的密钥），并清理判据（cleanJudgePrompt）。两个条件分开看：同一次启动里执行者切换已经重写过策略
// （旧段随之落掉）的账本，判据照样清理。写入之后两个条件都不再成立，所以只做一次；新装的账本什么也不做。
// 改动经策略版本落账并记 policy.changed。
func switchJudgeOnly(ctx context.Context, st *store.Store) error {
	return st.Update(ctx, func(tx *store.Tx) error {
		raw, err := policy.StoredRaw(tx, policy.RetiredKeys...)
		if err != nil {
			return err
		}
		_, cur, err := policy.Stored(tx)
		if err != nil || len(raw) == 0 && !legacyJudgePrompt(cur.SourcePipeline.JudgePrompt) {
			return err
		}
		cleaned := false
		v, err := policy.Update(tx, judgeSwitchActor, "defaults: the kernel keeps only the judge endpoint; retired endpoint sections dropped", func(np *policy.Policy) error {
			p := cleanJudgePrompt(np.SourcePipeline.JudgePrompt)
			cleaned = p != np.SourcePipeline.JudgePrompt
			np.SourcePipeline.JudgePrompt = p
			return nil
		})
		if err == nil {
			slog.Info("switched to the judge endpoint only", "policy_version", v, "judge_prompt_cleaned", cleaned)
		}
		return err
	})
}

var (
	// 旧版内置判据里诱导分类器往"是"偏的一句（自定义判据多由它复制而来）：不对称召回已由不确定带的下限与 on_undecided: yes 保障。
	biasedSentences = []string{"宁可少漏真正要办的事，拿不准时不强行判「否」。", "拿不准时不强行判「否」。",
		`Better not to miss something that really needs doing: when unsure, do not force a "no".`}
	numberedLine = regexp.MustCompile(`^(\d+)\. `)
	numberedHead = regexp.MustCompile(`^(#+\s*)(\d+)\. `)
	cnHead       = regexp.MustCompile(`^(#+\s*)([一二三四五六七八九十]+)、`)
	cnNumerals   = []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}
)

// legacyJudgePrompt：判据里还有旧版内置判据的偏置句或对话增量条目（迁移只认这两样，不因编号习惯反复改写本人的判据）。
func legacyJudgePrompt(s string) bool {
	if strings.Contains(s, "conversation.delta") {
		return true
	}
	for _, b := range biasedSentences {
		if strings.Contains(s, b) {
			return true
		}
	}
	return false
}

// cleanJudgePrompt 清理自定义的"要不要处理"判据：去掉旧版内置判据的偏置句与针对对话增量（conversation.delta）的条目
// （对话不再逐段实时判断），再把删改后错乱的编号按出现顺序重排：标题的中文序号与数字序号、标题下的 "1. " 列表（每个标题下重新计数）。
// 不含旧版内置判据痕迹（legacyJudgePrompt）的判据原样返回，不按编号习惯改写本人的判据，所以重复执行不再改动。
func cleanJudgePrompt(s string) string {
	if !legacyJudgePrompt(s) {
		return s
	}
	for _, b := range biasedSentences {
		s = strings.ReplaceAll(s, b, "")
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	heads, cnHeads, items := 0, 0, 0
	for _, l := range lines {
		if strings.Contains(l, "conversation.delta") {
			continue
		}
		switch {
		case cnHead.MatchString(l) && cnHeads < len(cnNumerals):
			m := cnHead.FindStringSubmatch(l)
			l = m[1] + cnNumerals[cnHeads] + "、" + l[len(m[0]):]
			cnHeads, items = cnHeads+1, 0
		case numberedHead.MatchString(l):
			m := numberedHead.FindStringSubmatch(l)
			heads++
			l = m[1] + strconv.Itoa(heads) + ". " + l[len(m[0]):]
			items = 0
		case strings.HasPrefix(l, "#"):
			items = 0
		case numberedLine.MatchString(l):
			m := numberedLine.FindStringSubmatch(l)
			items++
			l = strconv.Itoa(items) + ". " + l[len(m[0]):]
		}
		out = append(out, strings.TrimRight(l, " \t"))
	}
	return strings.Join(out, "\n")
}
