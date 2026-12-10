package task

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/allowlist"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/judgment/spotcheck"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/goal"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// AgentOptions 配置 call_agent 动作的处理器。
type AgentOptions struct {
	// Judge 处理判断型模板（如委派核验）；为空时判断型模板按未登记处理器失败。
	Judge rules.Handler
}

// CallAgent 返回规则 call_agent 动作的处理器：按模板声明的类别分派（附录 C.7）。
//   - task：拉起任务型。对象是本次规则执行里 create_item 建的事项（实例到期，C.13）时，就在这个事项上运行，
//     先把它指派给内核身份，回执与失败才属于"改自己的事项"；否则按 §8.4 另建目标事项。
//   - judge：交给 Judge。
//
// 能力包取规则键的包名；执行者按 事项 > 安排 > 规则 > 分工 选（§13.6）。
func (s *Service) CallAgent(o AgentOptions) rules.Handler {
	return func(ctx context.Context, c rules.Call) error {
		pack, _, _ := strings.Cut(c.Rule, "/")
		tmpl, _ := c.Action["prompt"].(string)
		pk, ok := s.o.Packs.Get(pack)
		if !ok {
			return invalid("pack " + pack + " is not loaded")
		}
		pr, ok := pk.Prompts[tmpl]
		if !ok {
			return invalid("prompt " + pack + "/" + tmpl + " does not exist")
		}
		if instanceParams(c).Mode == modeCreateItem {
			return nil // 只建事项：不调任何模型，也不需要宿主（§13.5）
		}
		switch pr.Meta.Agent {
		case "task":
			return s.callTask(ctx, c, pack, tmpl)
		case "judge":
			if o.Judge != nil {
				return o.Judge(ctx, c)
			}
		}
		return invalid("call_agent has no handler for " + pr.Meta.Agent + " template " + pack + "/" + tmpl)
	}
}

// modeCreateItem 是实例参数 mode 的取值之一：实例到期只建事项，call_agent 不执行（§13.5）。
const modeCreateItem = "create_item"

// outputItemAndMaterial is a value of the instance parameter output: the result goes into the item and is also saved as a
// material (routines, §13.5).
const outputItemAndMaterial = "item_and_material"

// goalPromptWatch and goalPromptDrive are the task templates of the built-in goal pack.
const (
	goalPromptWatch = "run-goal-round"
	goalPromptDrive = "drive-goal-round"
)

// instParams 是实例参数里内核认的几个：executor、mode、instruction（本人写的任务说明）、output（结果写到哪）。其余参数只作资料。
type instParams struct {
	Executor    string `json:"executor"`
	Mode        string `json:"mode"`
	Instruction string `json:"instruction"`
	Output      string `json:"output"`
}

func instanceParams(c rules.Call) (p instParams) {
	if c.Instance != nil {
		_ = json.Unmarshal(c.Instance.Params, &p) // 参数已按包的 instance_params 校验；类型不符的字段取空
	}
	return p
}

// ledgerSnapshot 是按项目分组的事项摘要（id、标题、阶段、更新时间）：未归档项目及其事项，另含不属于任何项目的事项。
// 只含摘要字段，不含挂靠消息与正文，所以转发白名单（§14.6）无可过滤之物；初筛未返回的待决事项与账本读取一样不带（§14.4）。
// shortcut: 全量快照不分页不截断，事项量大到撑爆资料文件时再按更新时间截断。
func (s *Service) ledgerSnapshot(ctx context.Context) (string, error) {
	type itemSummary struct {
		ID        string       `json:"id"`
		Kind      domain.Kind  `json:"kind"`
		Title     string       `json:"title"`
		Phase     domain.Phase `json:"phase"`
		UpdatedAt time.Time    `json:"updated_at"`
	}
	type projectSection struct {
		ID    string        `json:"id"`
		Name  string        `json:"name,omitempty"`
		Items []itemSummary `json:"items"`
	}
	var out []projectSection
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		ps, err := projects.List(tx)
		if err != nil {
			return err
		}
		secs := []projectSection{{}} // 第一节是无项目事项（id 为空）
		at := map[string]int{}
		for _, p := range ps {
			if p.Status != domain.ProjectArchived {
				at[p.ID] = len(secs)
				secs = append(secs, projectSection{ID: p.ID, Name: p.Name})
			}
		}
		all, err := items.List(tx, items.Filter{})
		if err != nil {
			return err
		}
		for _, it := range all {
			i, ok := at[it.Project]
			if it.Project != "" && !ok {
				continue
			}
			secs[i].Items = append(secs[i].Items, itemSummary{it.ID, it.Kind, it.Title, it.Phase, it.UpdatedAt})
		}
		for _, sec := range secs {
			if sec.ID != "" || len(sec.Items) > 0 {
				if sec.Items == nil {
					sec.Items = []itemSummary{}
				}
				out = append(out, sec)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if out == nil {
		out = []projectSection{}
	}
	b, err := json.Marshal(map[string]any{"projects": out})
	return string(b), err
}

// spotCheckMaterial 是简报的抽检条目：只含 id、来源与标题和 Web 入口，结论只能在 Web 提交。
func (s *Service) spotCheckMaterial(ctx context.Context) (Material, error) {
	var es []spotcheck.Entry
	err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) { es, err = spotcheck.ForBrief(tx, s.o.Now()); return })
	if err != nil {
		return Material{}, err
	}
	b, err := json.Marshal(map[string]any{"spot_check": es})
	return Material{Name: "spot_check", Body: string(b)}, err
}

// goalDispatch captures drive-mode routing options resolved from the bound goal before launching a round.
type goalDispatch struct {
	drive          bool
	cwdMode        string
	preferCheckout bool
	resume         *ResumeCandidate
}

// resolveGoalDispatch inspects the bound goal of a round item: in drive mode it routes the prompt to
// drive-goal-round, resolves cwd_mode, and looks up the previous round's resumable session candidate.
func (s *Service) resolveGoalDispatch(ctx context.Context, it domain.Item, pack, tmpl string) (string, goalDispatch, error) {
	var gd goalDispatch
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		r, ok, err := goal.RoundOf(tx, it)
		if err != nil || !ok {
			return err
		}
		var known goal.Spec
		_ = json.Unmarshal(r.Goal.Spec, &known)
		if !known.IsDrive() {
			return nil
		}
		gd.drive = true
		if pack == "goal" && tmpl == goalPromptWatch {
			if pk, ok := s.o.Packs.Get(pack); ok {
				if _, has := pk.Prompts[goalPromptDrive]; has {
					tmpl = goalPromptDrive
				}
			}
		}
		gd.cwdMode = known.EffectiveCwdMode()
		if gd.cwdMode == "" {
			gd.preferCheckout = true
		}
		if known.ShouldReuseSession() {
			cand, err := s.driveResumeCandidate(tx, r, known)
			if err != nil {
				return err
			}
			gd.resume = cand
		}
		return nil
	})
	return tmpl, gd, err
}

// driveResumeCandidate picks the previous succeeded round's session info for a drive goal: first from
// goal.spec.state, falling back to the latest completed round's recorded task run.
func (s *Service) driveResumeCandidate(tx *store.Tx, r goal.Round, known goal.Spec) (*ResumeCandidate, error) {
	if known.State != nil && known.State.SessionID != "" && known.State.SessionHarness != "" {
		return &ResumeCandidate{
			SessionID: known.State.SessionID,
			Harness:   known.State.SessionHarness,
			Executor:  known.State.SessionExecutor,
		}, nil
	}
	rs, err := goal.Rounds(tx, r.Goal.ID, r.Instance)
	if err != nil {
		return nil, err
	}
	for i := len(rs) - 1; i >= 0; i-- {
		prev := rs[i]
		if prev.ID == r.Item.ID || prev.Phase != domain.PhaseDone {
			continue
		}
		recs, err := proc.Query(tx, proc.Filter{Target: prev.ID, Categories: []domain.RunCategory{domain.RunTask}, Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 || recs[0].Run.State != domain.RunSucceeded {
			continue
		}
		run := recs[0].Run
		sid := run.SessionID
		if sid == "" {
			if s, ok, err := SessionOf(tx, prev.ID); err == nil && ok {
				sid = s
			}
		}
		if sid == "" || run.Harness == "" {
			continue
		}
		execID := ""
		if run.AgentSnapshot != nil {
			execID = run.AgentSnapshot.Executor
		}
		return &ResumeCandidate{SessionID: sid, Harness: run.Harness, Executor: execID}, nil
	}
	return nil, nil
}

// callTask 拉起任务型。资料按模板的 materials 组装（附录 C.7）：没声明的段不查询；简报选取的 digest 条目记在本次运行上，运行成功才汇入。
func (s *Service) callTask(ctx context.Context, c rules.Call, pack, tmpl string) error {
	depth, over, err := s.launchDepth(ctx, c)
	if err != nil || over {
		return err
	}
	ip := instanceParams(c)
	sel := executors.Selection{Rule: c.Rule, Schedule: ip.Executor, Runner: executors.RunnerTask}
	if c.Item != nil && c.Item.PreferredExecutor != "" {
		sel.Item = c.Item.PreferredExecutor
	}
	var gd goalDispatch
	if c.Bound && c.Item != nil {
		tmpl, gd, err = s.resolveGoalDispatch(ctx, *c.Item, pack, tmpl)
		if err != nil {
			return err
		}
	}
	var declared, fields []string
	if pk, ok := s.o.Packs.Get(pack); ok {
		declared, fields = pk.Prompts[tmpl].Meta.Materials, pk.Prompts[tmpl].Meta.ResultFields
	}
	want := wants(declared)
	var mats []Material
	if c.Instance != nil && want("instance_params") {
		mats = append(mats, Material{Name: "instance_params", Body: string(c.Instance.Params)})
	}
	if want("ledger_snapshot") {
		snap, err := s.ledgerSnapshot(ctx)
		if err != nil {
			return err
		}
		mats = append(mats, Material{Name: "ledger_snapshot", Body: snap})
	}
	if c.Bound && want("goal") {
		targetKey := s.targetAgentKey(ctx, sel)
		m, err := s.goalMaterial(ctx, *c.Item, targetKey)
		if err != nil {
			return err
		}
		mats = append(mats, m)
	}
	var digest []string
	var win *window
	var raw []RawFile
	if c.Item != nil && c.Item.Kind == domain.KindBrief {
		if want("spot_check") { // 每份简报带抽检条目（§8.10）
			sc, err := s.spotCheckMaterial(ctx)
			if err != nil {
				return err
			}
			mats = append(mats, sc)
		}
		// 各段与按实例的取材窗口；窗口写进简报事项的 spec.since/until，下一份成功的简报以它为起点（§7.3）。
		p := planFor(c, want, s.o.WebBase, s.o.Now())
		p.fields = fields
		b, err := s.briefLedger(ctx, c, p)
		if err != nil {
			return err
		}
		win = &b.w
		mats = append(mats, b.mats...)
		if want("digest") || want("proposals") {
			// digest 与 proposals 引用的来源事件各带一个按外发范围裁剪的原文文件（§7.3）。
			dm, files, err := s.briefRaw(ctx, b.digest, b.props, p.loc)
			if err != nil {
				return err
			}
			raw = files
			if want("digest") {
				mats = append(mats, dm)
			}
			if want("proposals") {
				mats = append(mats, b.props.material())
			}
		}
		for _, d := range b.digest {
			digest = append(digest, d.Event)
		}
		if c.Bound {
			if _, err := c.Do("item.update", map[string]any{"id": c.Item.ID, "spec": b.w, "reason": "rule " + c.Rule + ": brief window"}); err != nil {
				return err
			}
		}
	}
	t := Task{
		Selection:      sel,
		Pack:           pack,
		Template:       tmpl,
		Title:          c.Rule,
		Materials:      mats,
		Depth:          depth,
		Instruction:    ip.Instruction,
		Window:         win,
		Files:          raw,
		Digest:         digest,
		AlsoMaterial:   ip.Output == outputItemAndMaterial,
		Cwd:            gd.cwdMode,
		PreferCheckout: gd.preferCheckout,
		ResumeSession:  gd.resume,
		Actor:          domain.Actor{Type: domain.ActorAgent, Principal: "rule:" + c.Rule, Via: domain.ViaRule},
	}
	switch {
	case c.Bound:
		if c.Item.Assignee != systemPrincipal {
			if _, err := c.Do("item.update", map[string]any{"id": c.Item.ID, "assignee": systemPrincipal, "reason": "rule " + c.Rule + ": task agent runs on this item"}); err != nil {
				return err
			}
		}
		t.Target = c.Item.ID
	case c.Item != nil:
		t.Selection.Item = c.Item.PreferredExecutor
		t.Title, t.Project, t.From = c.Item.Title, c.Item.Project, c.Item.ID
	}
	_, err = s.Launch(ctx, t) // 没拉起时返回带类别码的错误，规则引擎记告警、收掉规则建的事项
	return err
}

// targetAgentKey resolves the permission-card key of the executor that will run sel, so allowlist filtering uses the
// exact card of that executor (empty falls back to the strictest default card: trusted senders only).
func (s *Service) targetAgentKey(ctx context.Context, sel executors.Selection) string {
	var key string
	_ = s.o.Store.View(ctx, func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		id, source := executors.Pick(pol, sel)
		t, err := executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerTask, Host: s.o.Host, CrossHost: true})
		if err == nil {
			key = t.Key
		}
		return nil
	})
	return key
}

// launchDepth 是规则拉起任务型与直接调用的链路深度，规则与后台运行同一处（chain.Next）；超过阈值只记录不派发，over 为真。
func (s *Service) launchDepth(ctx context.Context, c rules.Call) (depth int, over bool, err error) {
	depth = chain.Next(c.Depth)
	if max := s.o.Exec.ChainLimitNow(ctx); depth > max {
		object := "rule:" + c.Rule
		if c.Item != nil {
			object = c.Item.ID
		}
		if err := chain.Record(ctx, s.o.Store, s.o.Now(), c.Rule, object, depth, max); err != nil || !c.Bound {
			return depth, true, err
		}
		return depth, true, &domain.NotStarted{Code: domain.NoticeChainTripped, Detail: fmt.Sprintf(domain.T("链路深度 %d 超过阈值 %d，规则没有派发运行", "chain depth %d exceeds the threshold %d; the rule launched no run"), depth, max)}
	}
	return depth, false, nil
}

// Bounds for enriched goal material so it stays readable and fits comfortably inside cross-host budgets.
const (
	goalRounds          = 5
	goalFinishedDeleg   = 10
	goalProgressEntries = 20
	goalTextMaxRunes    = 600
)

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// goalMaterial is the goal section for a round of a goal (§7.3, Appendix C.7): the goal's title, body (the original
// background), phase, deadline and spec, the results (and resolved questions) of its latest earlier rounds, its
// delegation children with latest reports, recent progress and discussion comments, and attached source messages
// filtered strictly by forward_allowlist. Empty when the item is not a round.
func (s *Service) goalMaterial(ctx context.Context, it domain.Item, targetKey string) (Material, error) {
	type roundAsk struct {
		Question string `json:"question"`
		Choice   string `json:"choice,omitempty"`
		Text     string `json:"text,omitempty"`
	}
	type round struct {
		ID        string          `json:"id"`
		Title     string          `json:"title"`
		Phase     domain.Phase    `json:"phase"`
		CreatedAt time.Time       `json:"created_at"`
		Result    json.RawMessage `json:"result,omitempty"`
		Ask       *roundAsk       `json:"ask,omitempty"`
	}
	type delegReport struct {
		Outcome string    `json:"outcome"`
		Summary string    `json:"summary"`
		PR      string    `json:"pr,omitempty"`
		Commit  string    `json:"commit,omitempty"`
		Branch  string    `json:"branch,omitempty"`
		Link    string    `json:"link,omitempty"`
		File    string    `json:"file,omitempty"`
		At      time.Time `json:"at"`
	}
	type delegView struct {
		ID          string       `json:"id"`
		Title       string       `json:"title"`
		Phase       domain.Phase `json:"phase"`
		Assignee    string       `json:"assignee,omitempty"`
		StatusLabel string       `json:"status_label,omitempty"`
		Summary     string       `json:"summary,omitempty"`
		UpdatedAt   time.Time    `json:"updated_at"`
		LastReport  *delegReport `json:"last_report,omitempty"`
	}
	type progressView struct {
		ID    string    `json:"id"`
		Text  string    `json:"text"`
		On    string    `json:"on,omitempty"`
		Actor string    `json:"actor,omitempty"`
		At    time.Time `json:"at"`
	}
	type discussionView struct {
		ID       string    `json:"id"`
		Text     string    `json:"text"`
		Actor    string    `json:"actor,omitempty"`
		At       time.Time `json:"at"`
		ReplyTo  string    `json:"reply_to,omitempty"`
		Mentions []string  `json:"mentions,omitempty"`
	}
	type msgView struct {
		ID         string    `json:"id"`
		Source     string    `json:"source"`
		Sender     string    `json:"sender,omitempty"`
		Subject    string    `json:"subject,omitempty"`
		Summary    string    `json:"summary,omitempty"`
		OccurredAt time.Time `json:"occurred_at"`
	}
	body := map[string]any{}
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		r, ok, err := goal.RoundOf(tx, it)
		if err != nil || !ok {
			return err
		}
		g := r.Goal
		body["goal"] = map[string]any{
			"id": g.ID, "title": g.Title, "body": g.Body, "project": g.Project,
			"phase": g.Phase, "deadline": g.Deadline, "spec": g.Spec,
		}
		rs, err := goal.Rounds(tx, g.ID, r.Instance)
		if err != nil {
			return err
		}
		rs = slices.DeleteFunc(rs, func(x domain.Item) bool { return x.ID == it.ID })
		if len(rs) > goalRounds {
			rs = rs[len(rs)-goalRounds:]
		}
		out := []round{}
		for _, x := range rs {
			rd := round{ID: x.ID, Title: x.Title, Phase: x.Phase, CreatedAt: x.CreatedAt, Result: x.Spec}
			if x.Ask != nil && x.Ask.Resolution != nil {
				rd.Ask = &roundAsk{Question: x.Ask.Question, Choice: x.Ask.Resolution.Choice, Text: x.Ask.Resolution.Text}
			}
			out = append(out, rd)
		}
		body["rounds"] = out

		// Delegations under the goal (all active + latest finished) with their latest report.
		kids, err := items.Children(tx, g.ID)
		if err != nil {
			return err
		}
		var activeDeleg, finishedDeleg []domain.Item
		for _, k := range kids {
			if k.Kind != domain.KindDelegation {
				continue
			}
			if k.Phase.Terminal() {
				finishedDeleg = append(finishedDeleg, k)
			} else {
				activeDeleg = append(activeDeleg, k)
			}
		}
		slices.SortStableFunc(activeDeleg, func(a, b domain.Item) int { return a.CreatedAt.Compare(b.CreatedAt) })
		slices.SortStableFunc(finishedDeleg, func(a, b domain.Item) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
		if len(finishedDeleg) > goalFinishedDeleg {
			finishedDeleg = finishedDeleg[len(finishedDeleg)-goalFinishedDeleg:]
		}
		delegOut := make([]delegView, 0, len(activeDeleg)+len(finishedDeleg))
		for _, k := range append(activeDeleg, finishedDeleg...) {
			dv := delegView{
				ID: k.ID, Title: k.Title, Phase: k.Phase, Assignee: k.Assignee,
				StatusLabel: trimRunes(k.StatusLabel, goalTextMaxRunes),
				Summary:     trimRunes(k.Summary, goalTextMaxRunes),
				UpdatedAt:   k.UpdatedAt,
			}
			if reps, err := delegation.Reports(tx, k.ID); err == nil && len(reps) > 0 {
				last := reps[len(reps)-1]
				dv.LastReport = &delegReport{
					Outcome: last.Outcome, Summary: trimRunes(last.Summary, goalTextMaxRunes),
					PR: last.Evidence.PR, Commit: last.Evidence.Commit, Branch: last.Evidence.Branch, Link: last.Evidence.Link, File: last.Evidence.File, At: last.At,
				}
			}
			delegOut = append(delegOut, dv)
		}
		body["delegations"] = delegOut

		// Progress and discussion comments on the goal.
		ps, err := items.Progress(tx, g.ID)
		if err != nil {
			return err
		}
		progOut := []progressView{}
		for _, p := range ps {
			if p.ReplyTo != "" {
				continue
			}
			progOut = append(progOut, progressView{ID: p.ID, Text: trimRunes(p.Text, goalTextMaxRunes), On: p.On, Actor: p.Actor, At: p.At})
		}
		if len(progOut) > goalProgressEntries {
			progOut = progOut[len(progOut)-goalProgressEntries:]
		}
		body["progress"] = progOut

		discSrc := ps
		if len(discSrc) > goalProgressEntries {
			discSrc = discSrc[len(discSrc)-goalProgressEntries:]
		}
		discOut := make([]discussionView, 0, len(discSrc))
		for _, p := range discSrc {
			discOut = append(discOut, discussionView{
				ID: p.ID, Text: trimRunes(p.Text, goalTextMaxRunes), Actor: p.Actor, At: p.At, ReplyTo: p.ReplyTo, Mentions: p.Mentions,
			})
		}
		body["discussion"] = discOut

		// Attached source messages on the goal, strictly filtered by forward_allowlist (§14.6).
		reader := allowlist.Reader{Level: authz.LevelDelegate, Unattended: true, Agent: targetKey}
		ms, err := allowlist.Messages(tx, g.ID, reader)
		if err != nil {
			return err
		}
		msgOut := make([]msgView, 0, len(ms))
		for _, m := range ms {
			msgOut = append(msgOut, msgView{
				ID: m.ID, Source: m.Source, Sender: m.Sender, Subject: trimRunes(m.Subject, goalTextMaxRunes),
				Summary: trimRunes(m.Summary, goalTextMaxRunes), OccurredAt: m.OccurredAt,
			})
		}
		body["messages"] = msgOut
		if _, pol, err := policy.Current(tx); err == nil {
			if keep := allowlist.Keep(pol, reader, g); keep != nil {
				if withheld, err := allowlist.Withheld(tx, g.ID, keep); err == nil && withheld > 0 {
					body["messages_withheld"] = withheld
				}
			}
		}
		return nil
	})
	if err != nil {
		return Material{}, err
	}
	b, err := json.Marshal(body)
	return Material{Name: "goal", Body: string(b)}, err
}

func executorOf(run domain.Run) string {
	if run.AgentSnapshot == nil {
		return ""
	}
	return cmp.Or(run.AgentSnapshot.Executor, "")
}
