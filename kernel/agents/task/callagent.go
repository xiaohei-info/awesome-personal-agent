package task

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/judgment/spotcheck"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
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
		all, err := items.List(tx, items.Filter{Browse: true})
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
	var digest []string
	var win *window
	var raw []RawFile
	var feed *feedDecl
	switch {
	case want(interestsMaterial): // a feed edition (§7.3, W30): the batch and its interests, nothing else of the ledger
		if c.Instance == nil || !c.Bound || c.Item.Kind != domain.KindBrief {
			return invalid("the interests material is only for an edition created by a feed schedule")
		}
		m, fd, err := s.feedBatch(ctx, c)
		if err != nil || fd == nil {
			return err
		}
		mats, feed = append(mats, m), fd
	case c.Item != nil && c.Item.Kind == domain.KindBrief:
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
		if want(reviewEvalMaterial) && c.Instance != nil { // the aggregate since the previous valid brief; its cursor goes into this brief's spec
			var d reviewEvalData
			if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
				cur, err := reviewEvalCursor(tx, c.Instance.ID, fields)
				if err != nil {
					return err
				}
				d, err = reviewEvalScan(tx, cur, reviewEvalScope(c.Instance.Params))
				return err
			}); err != nil {
				return err
			}
			body, err := json.Marshal(d)
			if err != nil {
				return err
			}
			mats = append(mats, Material{Name: reviewEvalMaterial, Body: string(body)})
			win.LastSeq = d.LastSeq
		}
		if want(feedBriefMaterial) { // titles and links of feed articles completed in this window (§7.3)
			fm, err := s.feedSection(ctx, b.w, p)
			if err != nil {
				return err
			}
			mats = append(mats, fm)
		}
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
			if _, err := c.Do("item.update", map[string]any{"id": c.Item.ID, "spec": win, "reason": "rule " + c.Rule + ": brief window"}); err != nil {
				return err
			}
		}
	}
	t := Task{
		Selection:    sel,
		Pack:         pack,
		Template:     tmpl,
		Title:        c.Rule,
		Materials:    mats,
		Depth:        depth,
		Instruction:  ip.Instruction,
		Window:       win,
		Files:        raw,
		Digest:       digest,
		AlsoMaterial: ip.Output == outputItemAndMaterial,
		Feed:         feed,
		Actor:        domain.Actor{Type: domain.ActorAgent, Principal: "rule:" + c.Rule, Via: domain.ViaRule},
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

func executorOf(run domain.Run) string {
	if run.AgentSnapshot == nil {
		return ""
	}
	return cmp.Or(run.AgentSnapshot.Executor, "")
}
