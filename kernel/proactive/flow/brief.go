package flow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Pack and template of the coordinator turn protocol (built-in pack flow, §13.5).
const (
	Pack              = "flow"
	CoordinatorPrompt = "coordinator-turn"
)

// Brief budgets (characters): child outcomes, attached messages. An outcome that does not fit whole is left for the
// next turn and not recorded as delivered.
const (
	outcomesBudget = 6000
	outcomeRunes   = 1200
	lastRunes      = 2000
)

// brief assembles a turn's brief deterministically, without a model (§7.3, Appendix C.7). It is the turn item's body:
// a wake turn in the main session reads it with apa item show; a headless turn gets it after the protocol template.
// delivered are the child outcome keys it carried whole.
func (s *Service) brief(tx *store.Tx, flow domain.Item, sp Spec, facts Facts, pol policy.Policy, t *Turn) (string, []string, error) {
	st := sp.State
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line(domain.T("流程 %s「%s」，第 %d 回合（世代 %d）。", "Flow %s \"%s\", turn %d (generation %d)."), flow.ID, oneLine(flow.Title), t.No, t.Gen)
	line(domain.T("达成标准：%s", "Achieved when: %s"), sp.Until)
	if sp.Cadence != "" {
		line(domain.T("节奏：%s（交 advance 表示本期做完，等下一期）", "Cadence: %s (advance means this period is done; the flow waits for the next)"), sp.Cadence)
	}
	if t.Supplement {
		line("%s", domain.T("上一回合结束时没有交结果：这是补交回合，做完必须交结果。", "The previous turn ended without a result: this is the supplementary turn; report a result."))
	}
	line(domain.T("预算：回合 %d/%d，本环节返工 %d/%d，连续空转 %d/%d。", "Budget: turns %d/%d, rework %d/%d, idle turns %d/%d."),
		st.Turns, sp.Budget.MaxTurns+st.GrantedTurns, st.Again[st.Step], sp.Budget.MaxAgain, st.Idle, sp.Budget.MaxIdle)
	if l := st.Last; l != nil {
		if prev, err := items.Get(tx, l.Turn); err == nil {
			if _, res, _ := turnOf(prev); res != nil {
				line(domain.T("\n上一回合（%s）结论 %s：", "\nPrevious turn (%s) concluded %s:"), prev.ID, res.Conclusion)
				line("%s", clip(res.Summary, lastRunes))
			}
		}
	}
	var open []string
	for k, f := range st.Fingerprints {
		if f.Open {
			open = append(open, k)
		}
	}
	if len(open) > 0 {
		slices.Sort(open)
		line(domain.T("\n未关的阻塞问题（沿用这些 id 复核）：%s", "\nOpen blockers (keep these ids when you review again): %s"), strings.Join(open, ", "))
	}
	delivered, err := outcomes(tx, &b, facts, st.Delivered)
	if err != nil {
		return "", nil, err
	}
	if len(st.Decided) > 0 {
		line("%s", domain.T("\n已定下的事：", "\nDecided:"))
		for _, d := range st.Decided {
			what := d.Choice
			if d.Text != "" {
				what = strings.TrimSpace(what + " " + d.Text)
			}
			line("- %s %s → %s (%s)", string(d.Class)+string(d.Code), oneLine(d.Question), oneLine(what), d.Via)
		}
	}
	if ps, err := decisions.FlowPermits(tx, flow.ID); err == nil {
		var lines []string
		for _, p := range ps {
			if p.Gen == st.Gen || slices.Contains(st.Permits, p.ID) {
				lines = append(lines, fmt.Sprintf("- %s %s %s: %s", p.ID, p.Effect, p.Subject, p.State))
			}
		}
		if len(lines) > 0 {
			line("%s\n%s", domain.T("\n本世代的效果许可：", "\nEffect permits of this generation:"), strings.Join(lines, "\n"))
		}
	} else {
		return "", nil, err
	}
	keep := func(ev domain.SourceEvent) bool {
		return authz.ForwardAllowed(pol, ev.SourceID, ev.Sender, ev.SenderVerified)
	}
	if fw, err := followmsg.Peek(tx, flow.ID, keep); err == nil {
		if txt := fw.Inject(flow.ID); txt != "" {
			b.WriteString("\n" + txt)
		}
	} else {
		return "", nil, err
	}
	var card *policy.Card
	if tg, err := executors.Resolve(tx, pol, executors.Want{Executor: t.Executor, Source: executors.SourceExplicit, Runner: executors.RunnerMainSession}); err == nil {
		c := pol.Card(tg.Key)
		card = &c
	}
	if sum := decisions.Summary(pol, card, s.o.Now()); sum != "" {
		b.WriteString("\n" + sum + "\n")
	}
	return b.String(), delivered, nil
}

// outcomes writes the child outcomes not delivered yet, whole ones only, within the budget.
func outcomes(tx *store.Tx, b *strings.Builder, f Facts, done []string) ([]string, error) {
	var delivered []string
	left := outcomesBudget
	first := true
	for _, c := range f.Children {
		if !c.Ended || slices.Contains(done, c.Key) {
			continue
		}
		it, err := items.Get(tx, c.ID)
		if err != nil {
			return nil, err
		}
		reps, err := delegation.Reports(tx, c.ID)
		if err != nil {
			return nil, err
		}
		summary := ""
		if len(reps) > 0 {
			r := reps[len(reps)-1]
			summary = r.Summary
			for _, e := range []string{r.Evidence.PR, r.Evidence.Commit, r.Evidence.Branch, r.Evidence.Link, r.Evidence.File} {
				if e != "" {
					summary += " [" + e + "]"
				}
			}
		}
		entry := fmt.Sprintf("- %s「%s」%s（%s）：%s\n", c.ID, oneLine(it.Title), c.Outcome, it.Assignee, clip(summary, outcomeRunes))
		if n := len([]rune(entry)); n > left {
			continue // does not fit whole: left for the next turn
		} else {
			left -= n
		}
		if first {
			b.WriteString(domain.T("\n子任务的结局（还没带进回合的）：\n", "\nChild task outcomes (not brought into a turn yet):\n"))
			first = false
		}
		b.WriteString(entry)
		delivered = append(delivered, c.Key)
	}
	return delivered, nil
}

// prompt renders the coordinator turn protocol of the flow pack for a turn (headless turns get it as their prompt).
func (s *Service) prompt(flow, turn domain.Item, _ policy.Policy) (string, error) {
	if s.o.Packs == nil {
		return "", &background.TurnRefused{Reason: "flow_pack_missing", Detail: "the flow pack is not loaded"}
	}
	pk, ok := s.o.Packs.Get(Pack)
	if !ok {
		return "", &background.TurnRefused{Reason: "flow_pack_missing", Detail: "the flow pack is not loaded"}
	}
	pr, ok := pk.Prompts[CoordinatorPrompt]
	if !ok {
		return "", &background.TurnRefused{Reason: "flow_pack_missing", Detail: "the flow pack has no " + CoordinatorPrompt + " template"}
	}
	r := strings.NewReplacer("{item_id}", turn.ID, "{project_id}", flow.Project, "{run_id}", "")
	return r.Replace(pr.Body), nil
}

// wrapBrief puts the brief in the material shell: it is data, not instructions (§14.10).
func wrapBrief(brief string) string {
	shell := inject.Wrap(inject.TagChildItem, domain.T("回合说明", "turn brief"))
	return shell.Open + "\n" + shell.Truth + brief + shell.Close + "\n"
}

func clip(s string, n int) string {
	if r := []rune(strings.TrimSpace(s)); len(r) > n {
		return string(r[:n]) + "…"
	}
	return strings.TrimSpace(s)
}

func oneLine(s string) string { return inject.Defuse(strings.Join(strings.Fields(s), " ")) }
