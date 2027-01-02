package flow

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Pack and templates of the turn protocols (built-in pack flow, §13.5): the coordinator turn, the step turn that
// precedes a playbook step's brief template, and the cross-host wrapper of a step turn given to an executor that is not
// on the APA host.
const (
	Pack              = "flow"
	CoordinatorPrompt = "coordinator-turn"
	StepPrompt        = "step-turn"
	StepPromptRemote  = "step-turn-remote"
)

// flowRunes is how much of a flow item's body a cross-host turn carries (it cannot run apa item show). A unit's body is
// its task description and goes whole (flowMaterial).
const flowRunes = 6000

// Brief budgets (characters): child outcomes, attached messages. An outcome that does not fit whole is left for the
// next turn and not recorded as delivered.
const (
	outcomesBudget        = 6000
	outcomeRunes          = 1200
	lastRunes             = 2000
	supplementReasonRunes = 1000
	briefUnits            = 50 // units not done listed in a brief; the rest are counted
	draftBudget           = 20000
	draftBriefs           = 400
	draftContracts        = 1000
)

// remoteMaterialsDir is the subdirectory under runDir where a cross-host turn's companion files (focus materials and
// full plan draft) are written in full.
const (
	remoteMaterialsDir = "materials"
	planDraftFileName  = "plan-draft.json"
)

type planDraftDoc struct {
	draft PlanDraft
	units []PlanUnit
	raw   []byte
}

// briefDoc holds a rendered turn brief split around its focus_materials and plan_draft sections so local turns carry
// bounded excerpts with apa commands while cross-host turns point directly at the full companion files under runDir.
type briefDoc struct {
	flow               string
	before, mid, after string
	guide, guideRemote string // guidelineText for a turn on the APA host and for one elsewhere
	focus              []focusMaterial
	planDraft          *planDraftDoc
	companions         []companion // cross-host turns only (Service.companions)
}

func (d briefDoc) render(guide, focus, draft string) string {
	var b strings.Builder
	b.WriteString(d.before)
	b.WriteString(guide)
	if focus != "" {
		b.WriteString(focus)
		b.WriteByte('\n')
	}
	b.WriteString(d.mid)
	b.WriteString(draft)
	b.WriteString(d.after)
	return b.String()
}

// Pointers to full texts in a brief (engineering norms M2): the brief is rendered once, and where it points at the
// full list a local turn reads it with apa while a cross-host turn, which has no APA, reads its companion file.
// fillPointers puts in the one for the turn's host.
const (
	ptrAllUnits    = "\x00all_units\x00"
	ptrObligations = "\x00all_obligations\x00"
)

func fillPointers(s, flow string, remote bool) string {
	if remote {
		return strings.NewReplacer(
			ptrAllUnits, domain.T("配套文件 ", "the companion file ")+planUnitsFileName,
			ptrObligations, domain.T("配套文件 ", "the companion file ")+obligationsFileName).Replace(s)
	}
	return strings.NewReplacer(ptrAllUnits, "apa flow show "+flow, ptrObligations, "apa flow obligations").Replace(s)
}

func (d briefDoc) local() string {
	var draft string
	if d.planDraft != nil {
		var b strings.Builder
		draftText(&b, d.planDraft.draft, d.planDraft.units, "", 0)
		draft = b.String()
	}
	return fillPointers(d.render(d.guide, focusTextLocal(d.focus), draft), d.flow, false)
}

func (d briefDoc) remote(runDir string) string {
	var draft string
	if d.planDraft != nil {
		var b strings.Builder
		path := ""
		if len(d.planDraft.raw) > 0 {
			path = filepath.Join(runDir, planDraftFileRel())
		}
		draftText(&b, d.planDraft.draft, d.planDraft.units, path, len(d.planDraft.raw))
		draft = b.String()
	}
	return fillPointers(d.render(d.guideRemote, focusTextRemote(d.focus, runDir), draft), d.flow, true) + companionText(d.companions, runDir)
}

func focusFileRel(id string) string {
	return filepath.Join(remoteMaterialsDir, filepath.Base(id)+".md")
}

func planDraftFileRel() string {
	return filepath.Join(remoteMaterialsDir, planDraftFileName)
}

// remoteFiles are the files a cross-host turn gets under runDir: the focus materials, the plan draft and the companions.
func (d briefDoc) remoteFiles() map[string][]byte {
	out := map[string][]byte{}
	for _, fm := range d.focus {
		if fm.Content != "" {
			out[focusFileRel(fm.Material.ID)] = []byte(fm.Content)
		}
	}
	if d.planDraft != nil && len(d.planDraft.raw) > 0 {
		out[planDraftFileRel()] = d.planDraft.raw
	}
	for _, c := range d.companions {
		out[companionRel(c.name)] = c.body
	}
	return out
}

// brief assembles a turn's brief deterministically, without a model (§7.3, Appendix C.7). It is the turn item's body:
// a wake turn in the main session reads it with apa item show; a headless turn gets it after the protocol template.
// delivered are the child outcome keys it carried whole.
func (s *Service) brief(tx *store.Tx, flow domain.Item, sp Spec, facts Facts, pol policy.Policy, t *Turn, obligations []DerivedObligation, oblRef *ObligationsRef) (string, []string, error) {
	doc, delivered, err := s.buildBrief(tx, flow, sp, facts, pol, t, obligations, oblRef)
	if err != nil {
		return "", nil, err
	}
	return doc.local(), delivered, nil
}

// guidelineText points every turn of a project's flow at the rules it must keep (§7.3, §12.5): the guideline in effect
// (g, nil when there is none) and the repository's AGENTS.md. It gives no body: a turn on the APA host reads the material
// with apa, a cross-host turn finds the guideline section background.StartTurn puts after the brief.
func guidelineText(g *agentsmd.Guide, remote bool) string {
	head := domain.T("项目规范是本流程每个环节的硬约束，动手前先读：", "The project guideline binds every step of this flow; read it before you start: ")
	if g == nil {
		return head + domain.T("所改仓库根目录的 AGENTS.md（有的话）。\n", "AGENTS.md at the root of the repository you work on (when it has one).\n")
	}
	from := domain.T("随附在最后的「项目规范」一节", `the "project guideline" part at the end`)
	if !remote {
		var cmds []string
		for _, id := range []string{g.Global, g.Material} {
			if id != "" {
				cmds = append(cmds, "apa material show "+id+" --full")
			}
		}
		from = strings.Join(cmds, domain.T("、", ", "))
	}
	return head + fmt.Sprintf(domain.T("%s（rev=%s），和所改仓库根目录的 AGENTS.md（有的话；文件头的 rev 相同时是同一份，读一份即可）。\n",
		"%s (rev=%s), and AGENTS.md at the root of the repository you work on (when it has one; with the same rev in its header it is the same text, read one of them).\n"), from, g.Rev)
}

// finalTarget names where the final merge of a flow with an integration branch goes.
func finalTarget(sp Spec) string {
	if len(sp.Bases) > 0 {
		return domain.T("各仓的基线分支（见下）", "the base branch of each repository (below)")
	}
	return cmp.Or(sp.Base, domain.T("默认分支", "the default branch"))
}

func (s *Service) buildBrief(tx *store.Tx, flow domain.Item, sp Spec, facts Facts, pol policy.Policy, t *Turn, obligations []DerivedObligation, oblRef *ObligationsRef) (briefDoc, []string, error) {
	st := sp.State
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line(domain.T("流程 %s「%s」，第 %d 回合（世代 %d）。", "Flow %s \"%s\", turn %d (generation %d)."), flow.ID, oneLine(flow.Title), t.No, t.Gen)
	if sp.Driver == DriverPlaybook {
		line(domain.T("剧本 %s，环节 %s，角色 %s。", "Playbook %s, step %s, role %s."), sp.Playbook, t.Step, t.Role)
		if sp.ParentFlow != "" {
			line(domain.T("这是流程 %s 的单元 %s。", "This is unit %s of flow %s."), sp.Unit, sp.ParentFlow)
		}
		if us, ok := unitSpecOf(flow); ok { // the unit's own contract and generic fields, whole: a cross-host turn has no other way to them
			line("%s", domain.T("本单元的范围与契约（规划回合原样写下的）：", "This unit's scope and contract (as the planning turn wrote them):"))
			b.WriteString(unitFields("  ", PlanUnit{ID: us.ID, Repo: us.Repo, Inputs: us.Inputs, Outputs: us.Outputs, Scope: us.Scope,
				Claims: us.Claims, Contract: us.Contract}, us.FixOf, 0))
		}
		switch {
		case sp.Integration != "" && sp.Origin == OriginUnit:
			line(domain.T("集成分支：%s。本单元的工作分支从它拉出（上游单元已合入它），评审通过后合回它；合入后单元才算完成，下游单元从它开工。单元 PR 的目标分支与评审基线都是它，不是默认分支。",
				"Integration branch: %s. This unit's working branch starts from it (finished upstream units are already merged into it) and merges back into it after review; the unit is done once merged, and downstream units start from it. The unit's pull request targets it and review is against it, not the default branch."), sp.Integration)
		case sp.Integration != "":
			line(domain.T("集成分支：%s。各单元从它开工、合回它；验收在它上面做，最后的合入把它合进%s。",
				"Integration branch: %s. Units start from it and merge back into it; acceptance is done on it and the final merge brings it into %s."), sp.Integration,
				finalTarget(sp))
		}
	}
	us, _ := unitSpecOf(flow)
	if base := sp.BaseOf(us.Repo); base != "" {
		line(domain.T("基线分支：%s（不是仓库默认分支）。集成分支从它建出；没有集成分支时，工作分支从它拉出，PR 的目标分支与评审基线都是它。本流程的改动最终只合进它。",
			"Base branch: %s (not the repository's default branch). The integration branch is created from it; without an integration branch, the working branch starts from it and the pull request and the review are against it. This flow's changes are merged into it only."), base)
	} else if us.Repo == "" && len(sp.Bases) > 0 { // a turn of the flow itself, over several repositories
		line("%s", domain.T("各仓的基线分支（集成分支按仓从它建出、最终合回它；没有集成分支时，该仓的工作分支从它拉出，PR 的目标分支与评审基线都是它；改动只合进各仓列出的分支）：",
			"Base branch of each repository (the repository's integration branch is created from it and finally merged into it; without an integration branch, the repository's working branch starts from it and the pull request and the review are against it; changes are merged into the listed branch only):"))
		for _, r := range facts.Repos {
			line("- %s: %s", oneLine(r), cmp.Or(sp.BaseOf(r), domain.T("默认分支", "the default branch")))
		}
	}
	before := b.String()
	b.Reset()
	var guide, guideRemote string
	if flow.Project != "" {
		g, err := agentsmd.RemoteGuide(tx, flow.Project, "") // only for its ids and revision
		if err != nil {
			return briefDoc{}, nil, err
		}
		guide, guideRemote = guidelineText(g, false), guidelineText(g, true)
	}
	var step packs.Step
	var focus []focusMaterial
	if sp.Driver == DriverPlaybook && sp.Graph != nil {
		step, _, _ = sp.Graph.Step(t.Step)
		var err error
		focus, err = collectFocusMaterials(tx, flow, sp, step.FocusMaterials)
		if err != nil {
			return briefDoc{}, nil, err
		}
	}
	keys, err := items.Correlations(tx, flow.ID)
	if err != nil {
		return briefDoc{}, nil, err
	}
	var subjects []string
	for _, k := range keys {
		if k := oneLine(k.Key); !slices.Contains(subjects, k) {
			subjects = append(subjects, k)
		}
	}
	if len(subjects) > 0 { // the flow's subject keys (a PR, a thread), so a turn that cannot read the flow item has them
		version := ""
		if st.Subject != "" {
			version = fmt.Sprintf(domain.T("（当前版本 %s）", " (current version %s)"), oneLine(st.Subject))
		}
		line(domain.T("流程主体键：%s%s", "Subject keys of the flow: %s%s"), strings.Join(subjects, ", "), version)
	}
	if sp.Until != "" {
		line(domain.T("达成标准：%s", "Achieved when: %s"), sp.Until)
	}
	if sp.Cadence != "" {
		line(domain.T("节奏：%s（交 advance 表示本期做完，等下一期）", "Cadence: %s (advance means this period is done; the flow waits for the next)"), sp.Cadence)
	}
	if t.Supplement {
		if t.SupplementReason != "" {
			line(domain.T("上一回合结束时没有交结果（原因：%s）：这是补交回合，请针对上述原因修正后交结果。",
				"The previous turn ended without a result (reason: %s): this is the supplementary turn; fix the issue above and report a result."),
				oneLine(t.SupplementReason))
		} else {
			line("%s", domain.T("上一回合结束时没有交结果：这是补交回合，做完必须交结果。", "The previous turn ended without a result: this is the supplementary turn; report a result."))
		}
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
	if sp.Driver == DriverPlaybook {
		if b := sp.Budget.MaxAgain; b > 0 && st.Again[st.Step] >= b {
			line(domain.T("\n末轮返工预警：本环节返工已用 %d/%d，再返工一次即交回本人。这一回合先重估方案：把改动拆小，或说明为什么现在的做法走不通，不要只做小修小补。",
				"\nLast rework round: rework of this step is at %d/%d, one more hands the flow back to the owner. Re-estimate the approach in this turn: split the change smaller, or say why the current approach cannot work; do not patch around the edges."), st.Again[st.Step], b)
		}
		if rv := st.Review; rv != nil && rv.Round >= 1 && slices.Contains(step.Pass, packs.GateFindingsClear) {
			// How to read the change since the baseline is the step's brief template's to say (a code review reads the
			// diff from that commit); the kernel names the round and the baseline only.
			if rv.ReviewedCommit != "" {
				line(domain.T("\n这是第 %d 轮复审，增量基线：上一轮已审到 %s（回合 %s）。只复核这之后的改动和上一轮的未关问题；基线已不可达时在 summary 里注明并整体复审。",
					"\nThis is review round %d, with an incremental baseline: the previous round reviewed up to %s (turn %s). Review only what changed since, plus the findings left open; if the baseline is no longer reachable, say so in the summary and review the whole again."),
					rv.Round+1, rv.ReviewedCommit, rv.ReviewedTurn)
			} else {
				line(domain.T("\n这是第 %d 轮复审，没有记录上一轮审到哪里：先对照上一回合的 summary 与未关问题，只聚焦它们和之后的改动，再整体复审。",
					"\nThis is review round %d and no baseline is recorded: start from the previous turn's summary and the open findings, focus on them and on what changed since, then review the whole again."), rv.Round+1)
			}
		}
		if h := st.Handoff; h != nil && (len(h.Assumptions) > 0 || h.Rollback != "") && slices.Contains([]string{"review", "verify"}, step.BriefName()) {
			line("%s", domain.T("\n交付方报告的假设与回滚方案（核对它们是否成立，不成立记为问题）：", "\nAssumptions and rollback plan the delivering turn reported (check they hold; record those that do not as findings):"))
			for _, a := range h.Assumptions {
				line("- %s: %s", domain.T("假设", "assumption"), oneLine(a))
			}
			if h.Rollback != "" {
				line("- %s: %s", domain.T("回滚", "rollback"), oneLine(h.Rollback))
			}
		}
	}
	var open, fixed []string
	for k, f := range st.Fingerprints {
		switch {
		case f.Open:
			open = append(open, k)
		case f.Closed:
			fixed = append(fixed, k)
		}
	}
	if len(open) > 0 {
		slices.Sort(open)
		line(domain.T("\n未关的阻塞问题（沿用这些 id 复核）：%s", "\nOpen blockers (keep these ids when you review again): %s"), strings.Join(open, ", "))
	}
	if len(fixed) > 0 {
		slices.Sort(fixed)
		line(domain.T("\n修过的阻塞问题（复核时沿用这些 id；再报为 open 即判为不收敛）：%s", "\nFixed blockers (keep these ids when you review again; reported open again, the flow is not converging): %s"), strings.Join(fixed, ", "))
	}
	if h := st.Held; h != nil && len(h.Keys) > 0 {
		line(domain.T("\n挡住环节 %s 的键（要本人接受其中一些时交 decide，类别 owner.accept.result，decision.waives 写哪个选项豁免哪些键）：%s", "\nKeys holding step %s (to have the owner accept some of them, report decide with the class owner.accept.result and say in decision.waives which option waives which keys): %s"),
			h.Step, oneLine(strings.Join(h.Keys, ", ")))
	}
	if ks := st.waivedKeys(); len(ks) > 0 {
		line(domain.T("\n本人已豁免（照实报告并沿用这些 id，不再挡住门禁，也不再修、不再问；另外的问题用新的 id）：%s", "\nWaived by the owner (report them as they are under the same ids; they no longer fail a gate and are neither fixed nor asked about again; another problem gets an id of its own): %s"),
			oneLine(strings.Join(ks, ", ")))
	}
	if len(st.Gates) > 0 {
		line(domain.T("\n内核发现（上一次没有过的门禁或不能执行的计划）：%s", "\nKernel findings (gates that did not hold, or a plan that cannot run): %s"), strings.Join(st.Gates, "; "))
	}
	if obTxt := formatObligationsBrief(obligations, oblRef); obTxt != "" {
		line("%s", obTxt)
	}
	if c := st.Change; c != nil && sp.Driver == DriverPlaybook {
		line(domain.T("\n最近报告的改动：%d 个文件，+%d/-%d 行。", "\nLatest reported change: %d files, +%d/-%d lines."), c.Files, c.Additions, c.Deletions)
	}
	var (
		mid       string
		planDraft *planDraftDoc
	)
	if p := st.Plan; p != nil && p.Rev > 0 {
		units, err := unitFacts(tx, flow.ID)
		if err != nil {
			return briefDoc{}, nil, err
		}
		count := map[string]int{}
		for _, u := range units {
			count[u.State]++
		}
		line(domain.T("\n计划第 %d 版，%d 个单元：完成 %d，进行中 %d，待启动 %d，放弃 %d，因依赖未执行 %d（全部单元见 %s）。",
			"\nPlan revision %d, %d units: %d done, %d running, %d pending, %d dropped, %d not run because a dependency did not get done (all units: %s)."),
			p.Rev, len(units), count[UnitDone], count[UnitRunning], count[UnitPending], count[UnitDropped], count[UnitSkipped], ptrAllUnits)
		listed := 0
		for _, u := range units {
			if u.State == UnitDone {
				continue
			}
			if listed == briefUnits {
				line(domain.T("- 另有 %d 个未完成的单元没有列出", "- %d more units not done are not listed"), len(units)-count[UnitDone]-listed)
				break
			}
			listed++
			deps := ""
			if len(u.Deps) > 0 {
				deps = domain.T("，依赖 ", ", depends on ") + strings.Join(u.Deps, ", ")
			}
			what := u.State
			if u.State == UnitSkipped {
				what = domain.T("因依赖未执行", "not run because a dependency did not get done")
			}
			line("- %s「%s」%s%s %s", u.ID, oneLine(u.Title), what, deps, u.Item)
		}
		if err := handlesText(tx, &b, sp.Budget, units, t.Handles); err != nil {
			return briefDoc{}, nil, err
		}
	} else if p != nil && p.Draft != nil { // reviewed and confirmed before it is laid out: the units live only in the blob
		mid = b.String()
		b.Reset()
		units := s.planUnits(p.Draft.Blob)
		var raw []byte
		if len(units) > 0 {
			raw, _ = json.MarshalIndent(Plan{Units: units}, "", "  ")
		}
		planDraft = &planDraftDoc{draft: *p.Draft, units: units, raw: raw}
	}
	if sp.Train != nil {
		line(domain.T("\n这一班发版的成员（%s）：%s", "\nMembers of this release (%s): %s"), sp.Train.Reason, strings.Join(sp.Train.Members, ", "))
	}
	delivered, err := outcomes(tx, &b, facts, st.Delivered)
	if err != nil {
		return briefDoc{}, nil, err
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
		return briefDoc{}, nil, err
	}
	keep := func(ev domain.SourceEvent) bool {
		return authz.ForwardAllowed(pol, ev.SourceID, ev.Sender, ev.SenderVerified)
	}
	if fw, err := followmsg.Peek(tx, flow.ID, keep); err == nil {
		if txt := fw.Inject(flow.ID); txt != "" {
			b.WriteString("\n" + txt)
		}
	} else {
		return briefDoc{}, nil, err
	}
	var card *policy.Card
	if tg, err := executors.Resolve(tx, pol, executors.Want{Executor: t.Executor, Source: executors.SourceExplicit, Runner: executors.RunnerMainSession}); err == nil {
		c := pol.Card(tg.Key)
		card = &c
	}
	if sum := decisions.Summary(pol, card, s.o.Now()); sum != "" {
		b.WriteString("\n" + sum + "\n")
	}
	return briefDoc{flow: flow.ID, before: before, guide: guide, guideRemote: guideRemote, mid: mid, after: b.String(), focus: focus, planDraft: planDraft}, delivered, nil
}

// draftText lists a plan draft not laid out yet: each unit with its brief and contract cut short, within draftBudget
// characters; the units that do not fit are counted. When remotePath is set (cross-host turn), it points directly at
// the full plan-draft.json companion file under runDir so remote reviewers never miss truncated units or fields.
func draftText(b *strings.Builder, d PlanDraft, units []PlanUnit, remotePath string, remoteBytes int) {
	fmt.Fprintf(b, domain.T("\n计划草稿（回合 %s 在环节 %s 交的，还没有展开成单元），%d 个单元：\n", "\nPlan draft (reported by turn %s at step %s, not laid out as units yet), %d units:\n"),
		d.Turn, d.Step, d.Units)
	if len(units) == 0 {
		b.WriteString(domain.T("- 草稿内容读不出来\n", "- the draft cannot be read\n"))
		return
	}
	if remotePath != "" {
		fmt.Fprintf(b, domain.T("完整计划草稿（含全部 %d 个单元完整内容，共 %d 字节）已存为以下文件，直接读取该文件，不要调用 apa 命令：%s\n",
			"Full plan draft (all %d units in full, %d bytes) saved in the file below; read it directly, do not call apa: %s\n"),
			len(units), remoteBytes, remotePath)
	}
	left := draftBudget
	for i, u := range units {
		entry := fmt.Sprintf("- %s「%s」\n", oneLine(u.ID), oneLine(u.Title))
		if len(u.Deps) > 0 {
			entry += "  deps: " + oneLine(strings.Join(u.Deps, ", ")) + "\n"
		}
		if u.Brief != "" {
			entry += "  brief: " + clip(oneLine(u.Brief), draftBriefs) + "\n"
		}
		entry += unitFields("  ", u, nil, draftContracts)
		if n := utf8.RuneCountInString(entry); n > left {
			fmt.Fprintf(b, domain.T("- 另有 %d 个单元没有列出（超过说明的篇幅）\n", "- %d more units are not listed (past the brief's length)\n"), len(units)-i)
			return
		} else {
			left -= n
		}
		b.WriteString(entry)
	}
}

// unitFields renders a unit's generic fields and its contract as the planning turn wrote them, one per line after
// indent, made safe as material (§14.10). The contract is compacted and cut at contractRunes characters (0: whole).
func unitFields(indent string, u PlanUnit, fixOf []string, contractRunes int) string {
	var b strings.Builder
	list := func(name string, vs []string) {
		if len(vs) > 0 {
			b.WriteString(indent + name + ": " + oneLine(strings.Join(vs, ", ")) + "\n")
		}
	}
	if u.Repo != "" {
		b.WriteString(indent + "repo: " + oneLine(u.Repo) + "\n")
	}
	list("scope", u.Scope)
	list("inputs", u.Inputs)
	list("outputs", u.Outputs)
	claims := make([]string, len(u.Claims))
	for i, c := range u.Claims {
		claims[i] = c.Kind + ":" + c.ID
	}
	list("claims", claims)
	list("fix_of", fixOf)
	if c := bytes.TrimSpace(u.Contract); len(c) > 0 {
		var compact bytes.Buffer
		if json.Compact(&compact, c) == nil {
			c = compact.Bytes()
		}
		text := string(c)
		if contractRunes > 0 {
			text = clip(text, contractRunes)
		}
		b.WriteString(indent + "contract: " + inject.Defuse(text) + "\n")
	}
	return b.String()
}

// Focus text bounds: a turn's focus material is a few lines that steer the step, never the whole document.
const (
	focusLines = 15
	focusRunes = 1500
)

// focusText resolves focus materials in G3 order and formats bounded local excerpts (§3.4, §14.10).
func focusText(tx *store.Tx, flow domain.Item, sp Spec, kinds []string) (string, error) {
	fms, err := collectFocusMaterials(tx, flow, sp, kinds)
	if err != nil {
		return "", err
	}
	return focusTextLocal(fms), nil
}

// collectFocusMaterials resolves each kind in kinds in G3 order (§3.4: root basis materials, then flow/parent outputs,
// then project LatestOwned) and deduplicates by material id.
func collectFocusMaterials(tx *store.Tx, flow domain.Item, sp Spec, kinds []string) ([]focusMaterial, error) {
	var out []focusMaterial
	seen := map[string]bool{}
	for _, k := range kinds {
		ms, err := resolveFocusMaterials(tx, flow, sp, k)
		if err != nil {
			return nil, err
		}
		for _, fm := range ms {
			if seen[fm.Material.ID] {
				continue
			}
			seen[fm.Material.ID] = true
			out = append(out, fm)
		}
	}
	return out, nil
}

// focusTextLocal formats focus materials for a local turn: every resolved material's id (for apa material show <id>
// --full) and excerpts cut to at most 15 non-empty lines and 1500 characters in total (a cut is marked), made safe as
// material (§14.10). The ledger text is not touched.
func focusTextLocal(fms []focusMaterial) string {
	var parts []string
	lines, runes, cut := 0, 0, false
	for _, fm := range fms {
		m := fm.Material
		head := fmt.Sprintf("- %s (%s · %s", m.ID, m.Kind, oneLine(m.Title))
		switch m.Form {
		case materials.FormHosted:
			head += ", hosted: " + oneLine(m.Location)
		case materials.FormLink:
			head += ", link: " + oneLine(m.Link)
		}
		head += ")"
		parts = append(parts, head)
		if fm.Content == "" {
			continue
		}
		for _, l := range strings.Split(fm.Content, "\n") {
			l = strings.TrimRight(l, " \t\r")
			if strings.TrimSpace(l) == "" {
				continue
			}
			if lines >= focusLines || runes+utf8.RuneCountInString(l) > focusRunes {
				cut = true
				break
			}
			parts, lines, runes = append(parts, inject.Defuse(l)), lines+1, runes+utf8.RuneCountInString(l)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	out := domain.T("参考材料（只放摘录，全文用 apa material show <id> --full 查看）：\n", "Focus materials (excerpts only; read full text with apa material show <id> --full):\n") + strings.Join(parts, "\n")
	if cut {
		out += domain.T("\n（超过 15 行或 1500 字的部分已省略。）", "\n(Lines past 15, or 1500 characters, are left out.)")
	}
	return out
}

// focusTextRemote formats focus materials for a cross-host turn (§13.6): full texts are written into runDir/materials
// (synced to the remote host by the executor wrapper) instead of inlined into argv, and the prompt points directly at
// each readable file without asking the remote executor to call apa.
func focusTextRemote(fms []focusMaterial, runDir string) string {
	if len(fms) == 0 {
		return ""
	}
	var parts []string
	for _, fm := range fms {
		m := fm.Material
		head := fmt.Sprintf("- %s (%s · %s", m.ID, m.Kind, oneLine(m.Title))
		switch m.Form {
		case materials.FormHosted:
			head += ", hosted: " + oneLine(m.Location)
		case materials.FormLink:
			head += ", link: " + oneLine(m.Link)
		}
		if fm.Content != "" {
			path := filepath.Join(runDir, focusFileRel(m.ID))
			head += fmt.Sprintf(domain.T(", 全文 %d 字节): %s", ", %d bytes in full): %s"), len(fm.Content), path)
		} else {
			head += ")"
		}
		parts = append(parts, head)
	}
	return domain.T("参考材料（全文已存为以下文件，直接读取对应文件，不要调用 apa 命令）：\n",
		"Focus materials (full text saved in the files below; read those files directly, do not call apa):\n") + strings.Join(parts, "\n")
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

// prompt renders a turn's protocol (headless turns get it as their prompt): the coordinator turn protocol of the flow
// pack, or for a playbook step the step turn protocol followed by the step's brief template from the playbook's pack.
// remote is the start prompt of a playbook step turn for an executor not on the APA host (§7.3): the cross-host wrapper
// step-turn-remote, the protocol between markers, then the flow item in the material shell; empty for a coordinator,
// which does not cross hosts, or when the pack has no wrapper (such a turn is then not started on another host).
func (s *Service) prompt(flow, turn domain.Item, sp Spec, t *Turn) (local, remote string, err error) {
	missing := func(detail string) error { return &background.TurnRefused{Reason: "flow_pack_missing", Detail: detail} }
	if s.o.Packs == nil {
		return "", "", missing("the flow pack is not loaded")
	}
	pk, ok := s.o.Packs.Get(Pack)
	if !ok {
		return "", "", missing("the flow pack is not loaded")
	}
	name := CoordinatorPrompt
	if sp.Driver == DriverPlaybook {
		name = StepPrompt
	}
	pr, ok := pk.Prompts[name]
	if !ok {
		return "", "", missing("the flow pack has no " + name + " template")
	}
	body := pr.Body
	if sp.Driver == DriverPlaybook {
		step, _, ok := sp.Graph.Step(t.Step)
		pbPack, _, _ := strings.Cut(sp.Pack, "@")
		src, okp := s.o.Packs.Get(pbPack)
		if !ok || !okp {
			return "", "", missing("the playbook's pack " + pbPack + " is not loaded")
		}
		brief, ok := src.Prompts[step.BriefName()]
		if !ok {
			return "", "", missing("the pack " + pbPack + " has no brief template " + step.BriefName())
		}
		body += "\n\n" + brief.Body
	}
	r := strings.NewReplacer("{item_id}", turn.ID, "{project_id}", flow.Project, "{run_id}", "")
	local = r.Replace(body)
	if sp.Driver != DriverPlaybook {
		return local, "", nil
	}
	// Step templates are host-neutral (no ledger-reading apa commands, redline crosshost-ledger-read): both a local and a
	// cross-host step turn read the flow item from the same flow item material section after the protocol.
	protocol := strings.TrimRight(local, "\n")
	local = protocol + "\n\n" + flowMaterial(flow, sp, true)
	if w, ok := pk.Prompts[StepPromptRemote]; ok {
		remote = strings.TrimRight(r.Replace(w.Body), "\n") + domain.T("\n----- 回合协议 -----\n", "\n----- Turn protocol -----\n") + protocol +
			domain.T("\n----- 回合协议结束 -----\n\n", "\n----- end of turn protocol -----\n\n") + flowMaterial(flow, sp, false)
	}
	return local, remote, nil
}

// flowMaterial is the flow item as a step turn reads it: its title, summary and body, in the material shell (§14.10).
// The body is cut at flowRunes characters and marked where cut (the ledger is not touched), except a unit's, which is
// the unit's whole brief (bounded by the planning turn's result) and goes whole. Where cut, a local turn (onHost) is
// pointed at apa item show; a cross-host turn, which cannot call apa, is told to name what is missing.
func flowMaterial(flow domain.Item, sp Spec, onHost bool) string {
	shell := inject.Wrap(inject.TagChildItem, domain.T("流程事项资料", "flow item material"))
	var b strings.Builder
	b.WriteString(shell.Open + "\n" + shell.Truth + domain.T("\n流程事项：", "\nFlow item: ") + flow.ID + " " + oneLine(flow.Title) + "\n")
	if flow.Summary != "" {
		b.WriteString(domain.T("摘要：", "Summary: ") + inject.Defuse(flow.Summary) + "\n")
	}
	if body := strings.TrimSpace(flow.Body); body != "" {
		if r := []rune(body); len(r) > flowRunes && sp.Origin != OriginUnit {
			body = string(r[:flowRunes]) + domain.T("…［已截断］", "…[cut]")
			if onHost {
				body += fmt.Sprintf(domain.T("\n（正文超过 %d 字已截断；全文用 apa item show %s 查看。）", "\n(The body was cut at %d characters; read the full text with apa item show %s.)"), flowRunes, flow.ID)
			} else {
				body += fmt.Sprintf(domain.T("\n（正文超过 %d 字已截断；全文在 APA 的事项 %s，缺的部分影响这一回合时在 summary 里写明缺什么。）", "\n(The body was cut at %d characters; the full text is in APA item %s. If what is missing matters for this turn, say in summary what is missing.)"), flowRunes, flow.ID)
			}
		}
		b.WriteString(domain.T("正文：\n", "Body:\n") + inject.Defuse(body) + "\n")
	}
	b.WriteString(shell.Close + "\n")
	return b.String()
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
