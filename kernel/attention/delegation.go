package attention

// 委派结果通知（§7.4 投递矩阵 delegation_result 行、§13.6）：由 APA 拉起的委派（委派记录带运行 id）收到"完成"或"卡住"回执时，
// 告诉发起这次委派的一方。Agent 的会话发起的走矩阵的 Agent 层（发起的是主 Agent 才唤醒主会话，否则按该行的 Else），
// 本人发起的走本人层，后台运行发起的不推（回执已作为进展写回它所在的父事项）。外部 harness 自己派出的（委派记录没有运行 id）
// 由 harness 自己通知，这里不重复推。一次回执一条：id 由子事项与回执事件序号决定，重启或重复追赶都不会再入队。
// 受活跃流程管辖的（子事项自己或父链上有未结束的流程，W29）一律不推，停止与中断通知同样不推：结局由推进器单路带进下一回合。

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// DelegationResultID 是一次委派回执的通知 id。
func DelegationResultID(child string, seq int64) string {
	return fmt.Sprintf("%s%s:%d", delivery.ResultPrefix, child, seq)
}

// 发起方的一层（row.from）。
const (
	fromUser  = "user"
	fromAgent = "agent"
)

// summaryRunes 是通知正文里回执摘要的上限；全文在事项页。
const summaryRunes = 500

// delegationResult 处理一条 delegation.reported 事件。
func (a *Attention) delegationResult(tx *store.Tx, pol policy.Policy, e domain.Event) error {
	var p struct {
		Report delegation.Report `json:"report"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.Report.Outcome != delegation.OutcomeDone && p.Report.Outcome != delegation.OutcomeBlocked {
		return nil
	}
	if started, err := delegation.Started(tx, e.Object); err != nil || !started {
		return err
	}
	if governed, err := governed(tx, e.Object); err != nil || governed {
		return err // the flow engine brings the outcome into one next turn (§6.14 item 27)
	}
	from, _, _, err := originOf(tx, e.Object)
	if err != nil || from == "" {
		return err
	}
	id := DelegationResultID(e.Object, e.Seq)
	if known, err := a.known(tx, id); err != nil || known {
		return err
	}
	it, err := items.Get(tx, e.Object)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	title := domain.T("委派完成：", "Delegation done: ") + it.Title
	if p.Report.Outcome == delegation.OutcomeBlocked {
		title = domain.T("委派卡住了：", "Delegation blocked: ") + it.Title
	}
	summary := strings.TrimSpace(p.Report.Summary)
	if r := []rune(summary); len(r) > summaryRunes {
		summary = string(r[:summaryRunes]) + "…"
	}
	return a.offer(tx, pol, held{id: id, item: it.ID, class: domain.DeliveryReminder, priority: it.Priority, version: 1,
		content: domain.DeliveryContent{Title: title, Summary: summary, WebURL: a.o.WebURL(it.ID)}})
}

// withdrawStuck：子事项已结束时，还没送出的"卡住了"通知不再送（结局已定，§7.4）；"完成"通知照送。
// 已领取或已送达的不动，退回 Web 而还没读的一并撤回。
func (a *Attention) withdrawStuck(tx *store.Tx, child string) error {
	reps, err := delegation.Reports(tx, child)
	if err != nil {
		return err
	}
	var seqs []int64
	for _, r := range reps {
		if r.Outcome == delegation.OutcomeBlocked {
			seqs = append(seqs, r.Seq)
		}
	}
	// "被中断"也一样：结局已定，还没送出的不再送（§13.6）。
	es, err := eventlog.Query(tx, eventlog.Filter{Object: child, Type: domain.EvRunFinished}, 0, 500)
	if err != nil {
		return err
	}
	for _, en := range es {
		if interrupted(en.Event) {
			seqs = append(seqs, en.Event.Seq)
		}
	}
	for _, seq := range seqs {
		for _, id := range []string{DelegationResultID(child, seq), DelegationResultID(child, seq) + AgentSuffix} {
			if _, err := tx.Exec(`DELETE FROM attention_held WHERE id = ?`, id); err != nil {
				return err
			}
			if _, err := a.o.Queue.Withdraw(tx, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// conversationSession strips the "~<uint64>" cursor suffix plugins append after compaction or restart,
// matching kernel/context so the returned id names the originating conversation itself.
func conversationSession(session string) string {
	s := strings.TrimSpace(session)
	if i := strings.LastIndexByte(s, '~'); i > 0 {
		if _, err := strconv.ParseUint(s[i+1:], 10, 64); err == nil {
			return s[:i]
		}
	}
	return s
}

// originOf 认出委派子事项的发起方与发起会话：建它的那条 delegation.created 的操作者。后台运行发起的返回空（不推）：
// 内核代写的带 Actor.Run；Agent 用自己的钥匙在它的无头运行里建的，子事项快照带 origin_run（委派模块建子事项时按父链判定）。
func originOf(tx *store.Tx, child string) (from, agent, session string, err error) {
	es, err := eventlog.Query(tx, eventlog.Filter{Object: child, Type: domain.EvDelegationCreated}, 0, 1)
	if err != nil || len(es) == 0 {
		return "", "", "", err
	}
	ev := es[0].Event
	var snap struct {
		Item struct {
			OriginRun string `json:"origin_run"`
		} `json:"item"`
	}
	_ = json.Unmarshal(ev.Payload, &snap) // a snapshot without origin_run (older items) leaves it empty
	switch {
	case ev.Actor.Run != "" || snap.Item.OriginRun != "":
		return "", "", "", nil
	case ev.Actor.Type == domain.ActorHuman:
		return fromUser, "", "", nil
	}
	if ev.Basis != nil {
		agent = ev.Basis.Agent
	}
	return fromAgent, agent, conversationSession(ev.Actor.Session), nil
}

// governed reports whether item is governed by an active flow: it or an item up its parent chain is an active flow
// (items.ActiveFlowAncestor). The check is structural; it reads no identity.
func governed(tx *store.Tx, item string) (bool, error) {
	_, ok, err := items.ActiveFlowAncestor(tx, item)
	return ok, err
}

// delegationRow 是委派结果所在的行：只用发起方那一层，那一层不推时留 Web 未读。
func delegationRow(tx *store.Tx, child string) (row, error) {
	from, agent, session, err := originOf(tx, child)
	return row{keys: []string{policy.RowDelegationResult}, floor: true, from: from, fromAgent: agent, fromSession: session}, err
}

// steerFailed 处理一条 run.steer_delivered（§13.6）：排队时存下、拉起后才递而没送达的，给发起递话的本人发一条通知，同一次递话只发一次。
// 当场递的结果已经在发起人的请求里交回，Agent 发起的看自己的命令结果与运行轨迹，都不另推。
func (a *Attention) steerFailed(tx *store.Tx, pol policy.Policy, e domain.Event) error {
	var p struct {
		Comment   string       `json:"comment"`
		Delivered bool         `json:"delivered"`
		Deferred  bool         `json:"deferred"`
		By        domain.Actor `json:"by"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.Delivered || !p.Deferred || p.By.Type != domain.ActorHuman {
		return nil
	}
	it, err := items.Get(tx, e.Object)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.offer(tx, pol, held{id: "push:run:" + it.ID + ":steer:" + p.Comment, item: it.ID, class: domain.DeliveryReminder, priority: it.Priority, version: 1,
		content: domain.DeliveryContent{Title: domain.T("没递到：", "Not delivered: ") + it.Title, Summary: domain.T("你在讨论里追加的话没能递给正在跑的执行者，已记在讨论里；运行照常进行。", "What you added in the discussion could not reach the running executor; it is kept in the discussion and the run goes on."), WebURL: a.o.WebURL(it.ID)}})
}

// interrupted 报告一条 run.finished 是不是"被中断"（Agent 后台运行与任务型运行的载荷 state）。
func interrupted(e domain.Event) bool {
	var p struct{ State string }
	return e.Type == domain.EvRunFinished && json.Unmarshal(e.Payload, &p) == nil && p.State == string(domain.RunInterrupted)
}

// runStopped 处理一条 run.stopped（§13.6）：同一次停止只给发起方一条通知。由 APA 拉起的委派走委派结果那一行（发起方那一层，
// 后台运行发起的不推）；其余运行走"Agent 运行"那一行。不另推失败、不问本人：事项保持原样，可重跑或改派。
func (a *Attention) runStopped(tx *store.Tx, pol policy.Policy, e domain.Event) error {
	who := "Agent"
	if e.Actor.Type == domain.ActorHuman {
		who = domain.T("你", "You")
	}
	return a.runNotice(tx, pol, e, "stopped", domain.T("已停止：", "Stopped: "), who+domain.T("停下了这次运行，事项保持原样 —— 可重跑或改派。", " stopped this run; the item is unchanged — rerun or reassign it."))
}

// runInterrupted 处理一条 state 为 interrupted 的 run.finished（§13.6）：执行者的进程没了或一直连不上。同一次中断只给发起方一条，
// 行与 runStopped 相同；不推"卡住了"、不问本人，事项保持原样。同一运行的 run.finished 只认第一条。
func (a *Attention) runInterrupted(tx *store.Tx, pol policy.Policy, e domain.Event) error {
	if e.Actor.Run != "" { // 同一次运行的结束重复记了（收尾被重放）：只认第一条
		first, err := eventlog.Query(tx, eventlog.Filter{Object: e.Object, Type: domain.EvRunFinished, Run: e.Actor.Run}, 0, 1)
		if err != nil || len(first) > 0 && first[0].Event.Seq != e.Seq {
			return err
		}
	}
	return a.runNotice(tx, pol, e, "interrupted", domain.T("被中断：", "Interrupted: "), domain.T("执行者的进程没了或一直连不上（如主机重启），事项保持原样 —— 可重跑、改派或放弃。", "The executor's process is gone or stayed unreachable (for example after a host restart); the item is unchanged — rerun, reassign or drop it."))
}

// runNotice 是停止与中断共用的一条通知：由 APA 拉起的委派走委派结果那一行（发起方那一层，后台运行发起的不推），其余走"Agent 运行"那一行。
func (a *Attention) runNotice(tx *store.Tx, pol policy.Policy, e domain.Event, kind, prefix, summary string) error {
	it, err := items.Get(tx, e.Object)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if governed, err := governed(tx, it.ID); err != nil || governed {
		return err // a turn or a child of an active flow: the flow engine retries, supplements or hands back (§6.14 item 27)
	}
	started, err := delegation.Started(tx, it.ID)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("push:run:%s:%s:%d", it.ID, kind, e.Seq)
	if started {
		from, _, _, err := originOf(tx, it.ID)
		if err != nil || from == "" {
			return err
		}
		id = DelegationResultID(it.ID, e.Seq)
	}
	return a.offer(tx, pol, held{id: id, item: it.ID, class: domain.DeliveryReminder, priority: it.Priority, version: 1,
		content: domain.DeliveryContent{Title: prefix + it.Title, Summary: summary, WebURL: a.o.WebURL(it.ID)}})
}
