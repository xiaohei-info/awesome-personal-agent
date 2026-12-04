package inbound

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const (
	// BatchTarget 是来源批处理运行的固定目标标识：外呼调度器按它保证同一时刻最多只跑一批（§9.3、§13.6）。
	BatchTarget = "source_batch"
	// BatchTemplate 是内置能力包 inbound-triage 里的批处理任务型模板名。
	BatchTemplate = "source-batch"
	// EmptyBatchOutputNotice 是批处理成功但未产生文字输出时的固定知会句（§2.3、B4）。
	EmptyBatchOutputNotice   = "本批来源已处理完成，未输出文字说明。"
	EmptyBatchOutputNoticeEn = "This batch of sources was processed; no written summary was produced."

	pendingNotifyFile = "notify.pending.json"
)

type pendingNotification struct {
	Run     domain.Run `json:"run"`
	Summary string     `json:"summary"`
}

// BatchQueue 是外呼调用器的调度入口（*proc.Dispatcher 满足它）。
type BatchQueue interface {
	Dispatch(ctx context.Context) error
}

// BatchOptions 配置来源处理线的队列调度与批处理运行（§9.3、§13.6）。
type BatchOptions struct {
	RunsDir string
	Queue   BatchQueue
	// Host 是 APA 主机名（判执行者在不在本机）。
	Host string
	// Notify 在批处理成功结束后把最终输出交给触达（投递矩阵 source_result 行，B4）。可为空。
	Notify func(ctx context.Context, run domain.Run, summary string) error
}

// AttachBatch 在装配方建好外呼调度器后挂接批处理运行选项。
func (s *Service) AttachBatch(o BatchOptions) {
	s.batching.Lock()
	defer s.batching.Unlock()
	if o.Host == "" {
		o.Host, _ = os.Hostname()
	}
	s.o.Batch = o
}

func newBatchRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}

func (s *Service) batchPromptTemplate() (packs.Prompt, bool) {
	if s.o.Packs == nil {
		return packs.Prompt{}, false
	}
	for _, pk := range s.o.Packs.List() {
		if pk.Name == DefaultPack {
			pr, ok := pk.Prompts[BatchTemplate]
			return pr, ok
		}
	}
	return packs.Prompt{}, false
}

// buildBatchPrompt 组装批处理提示词：正文取本人在设置页自定义的说明或内置模板正文，后面只附本批事件的元信息
// （事件 id、来源、类型、时间、等级），绝不打包事件正文或原文（§9.3、§13.6）。
// session lists, under the first event of each conversation, the conversation's in-flight items (§9.3).
func buildBatchPrompt(base string, evs []domain.SourceEvent, modes map[string]string, turn, thread, session map[string][]string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	b.WriteString(domain.T("\n\n## 本批待处理来源事件（仅元信息，请用 `apa source event <id>` 读原文）\n", "\n\n## Source events in this batch (metadata only; read the original with `apa source event <id>`)\n"))
	has := func(mode string) bool {
		for _, m := range modes {
			if m == mode {
				return true
			}
		}
		return false
	}
	// 以下由内核附加：本人改过批处理说明也一样看得到。
	b.WriteString(domain.T("挂靠只收已有事项本身的进展：新到的对象自己要人或 Agent 动作时（别人新开的 PR、新的评审或审批请求等），即使在延续已有事项，"+
		"也用 `apa source propose <id> --related <事项 id>` 建新建议并保留关联，写进「要你定」，不挂靠。\n",
		"Attach only progress of an existing item: when a new object itself asks someone to act (a PR someone else opened, a new review or approval request, and so on), "+
			"even if it continues an existing item, create a new proposal with `apa source propose <id> --related <item id>` to keep the link and list it under \"For you to decide\"; do not attach it.\n"))
	if has(domain.HandlingRemindOnly) {
		b.WriteString(domain.T("标 mode=remind_only 的事件来自本人设为\"只口头提醒\"的来源：不得建建议（内核会拒绝）。在最后结论里口头带上它的要点，并用 `apa source remind <id> --reason <理由>` 落账；"+
			"确属已有事项的后续用 `apa source attach <id> --to <事项 id>`；纯噪声可以忽略。\n",
			"Events marked mode=remind_only come from sources the user set to \"remind only\": do not create proposals (the kernel refuses). Mention their gist in your final result and record it with `apa source remind <id> --reason <why>`; "+
				"a follow-up of an existing item goes in with `apa source attach <id> --to <item id>`; pure noise can be ignored.\n"))
	}
	if has(domain.HandlingCreateItem) {
		b.WriteString(domain.T("标 mode=create_item 的事件来自本人设为\"直接立项\"的来源：`apa source propose` 建出的直接是进行中的事项；"+
			"确属已有事项的后续用 `apa source attach <id> --to <事项 id> --reason <这次推进了什么>`，说明会同时记成那件事的一条进展。\n",
			"Events marked mode=create_item come from sources the user set to \"create items directly\": `apa source propose` creates an open item right away; "+
				"a follow-up of an existing item goes in with `apa source attach <id> --to <item id> --reason <what moved this time>`, and the reason is also recorded as progress on that item.\n"))
	}
	if len(turn) > 0 {
		b.WriteString(domain.T("带\"本回合已写\"的对话增量：列出的是主会话在这一回合里已经建过或写过的事项。主会话在场、上下文全，以它为准："+
			"同一件事只挂到这些事项上（`apa source attach`），不另建；与它们无关的才按上面的规矩处理。\n",
			"Conversation deltas marked \"written this turn\" list the items the main session already created or wrote in that turn. The main session was there with full context, so go by it: "+
				"attach the same matter only to those items (`apa source attach`), do not create another; handle the unrelated ones by the rules above.\n"))
	}
	if len(thread) > 0 {
		b.WriteString(domain.T("带\"同一会话\"的事件与列出的其他批次是同一段对话：对方前面提的请求在后一批里仍然有效，先用 `apa source event <id>` 读前几批，再把整段对话当一件事处理，"+
			"不要只凭最后一批的字面内容忽略。值得跟进时用 `apa source propose <其中一批 id>` 建建议，再用 `apa source propose <其他批 id> --into <建议 id>` 并进去；"+
			"属于已有事项时用 `apa source attach <id> --to <事项 id>` 逐批挂上（只口头提醒过的也能挂）。\n",
			"Events marked \"same conversation\" belong to one conversation with the other batches listed: a request the other side made earlier still stands in a later batch. Read the earlier batches with `apa source event <id>` first and handle the whole conversation as one matter; "+
				"do not ignore it on the wording of the last batch alone. When it is worth following up, create a proposal with `apa source propose <one batch id>`, then merge the others with `apa source propose <other batch id> --into <proposal id>`; "+
				"when it belongs to an existing item, attach each batch with `apa source attach <id> --to <item id>` (batches that were only mentioned can be attached too).\n"))
	}
	if len(session) > 0 {
		b.WriteString(domain.T("带\"同会话在途\"的事件：同一会话里已有还在等本人定的建议或等待中的事项，先用 `apa item show <id>` 看原事，再判断这批消息是不是在回应它。"+
			"原建议该答复的人已在消息里明确答复或办了：用 `apa source ignore` 忽略这批，再用 `apa dismiss <建议 id> --reason \"<引用原话>\"` 替本人忽略那条建议，在结论的「替你处理了」写一行；"+
			"是等待中事项的回音就挂上去。旁人顺口一句不算新需求：不另建建议，也不并入原建议。\n",
			"Events marked \"in flight in this conversation\" belong to a conversation that already has a proposal the user has not decided or a waiting item. Read it first with `apa item show <id>`, then decide whether this batch answers it. "+
				"When the person the proposal waits on has clearly answered or done it in the messages, ignore the batch with `apa source ignore`, dismiss the proposal for the user with `apa dismiss <proposal id> --reason \"<quote the message>\"`, and add a line under \"Handled for you\"; "+
				"an echo of a waiting item gets attached to it. A bystander's passing remark is not a new request: do not create another proposal and do not merge it into the old one.\n"))
	}
	for i, ev := range evs {
		at := ev.OccurredAt.UTC().Format(time.RFC3339)
		level := ev.QueueLevel
		if level == "" {
			level = runner.LevelNormal
		}
		mode := ""
		if m := modes[ev.SourceID]; m == domain.HandlingRemindOnly || m == domain.HandlingCreateItem {
			mode = " | mode=" + m
		}
		fmt.Fprintf(&b, "%d. id=%s | source=%s | type=%s | time=%s | level=%s%s\n",
			i+1, ev.ID, ev.SourceID, ev.Type, at, level, mode)
		for _, l := range turn[ev.ID] {
			b.WriteString(domain.T("   本回合已写：", "   written this turn: ") + l + "\n")
		}
		for _, l := range thread[ev.ID] {
			b.WriteString(domain.T("   同一会话：", "   same conversation: ") + l + "\n")
		}
		for _, l := range session[ev.ID] {
			b.WriteString(domain.T("   同会话在途：", "   in flight in this conversation: ") + l + "\n")
		}
	}
	return b.String()
}

// threadLimit 是一段会话最多附带几批只口头提醒过的前序批次（取最近的）。
const threadLimit = 10

// threadKey 是同一段会话的标识（与 runner.Thread 同一口径）；不成会话的事件为空。
// 对话捕获不算：它的标题是固定占位、不分会话，同一回合写过什么另由"本回合已写"给出。
func threadKey(ev domain.SourceEvent) string {
	if len(ev.CorrelationKeys) > 0 || ev.Subject == "" || IsCaptureSource(ev.SourceID) {
		return ""
	}
	return ev.SourceID + "\x00" + ev.Subject + "\x00" + ev.Sender
}

// claimThreads 把同一会话的批次合在一起交给这次运行（§9.3）：本批事件的会话里、since 之后还在排队的一并取进本批；
// 只口头提醒过、没落成事项的作为前文附在同会话的第一条下面（id、时间、处置与当时的理由，不带正文）；本批里同会话的各条互相标明。
// 返回合并后的本批与每条事件下要附的行。
func claimThreads(tx *store.Tx, run string, evs []domain.SourceEvent, since time.Time) ([]domain.SourceEvent, map[string][]string, error) {
	in := map[string]bool{}
	for _, e := range evs {
		in[e.ID] = true
	}
	lines := map[string][]string{}
	shown := map[string]bool{}
	for i := 0; i < len(evs); i++ { // 并进来的批次追加在末尾，也照样找它的同会话批次
		e := evs[i]
		if threadKey(e) == "" {
			continue
		}
		peers, err := runner.Thread(tx, e, since)
		if err != nil {
			return nil, nil, err
		}
		var prior []domain.SourceEvent
		for _, p := range peers {
			if in[p.ID] || shown[p.ID] {
				continue
			}
			if p.Disposition == domain.DispositionReminded {
				prior = append(prior, p)
				continue
			}
			if p.Queue != runner.QueueQueued {
				continue
			}
			ok, err := runner.ClaimQueued(tx, run, p.ID)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				p.Queue = runner.QueueRunning
				evs = append(evs, p)
				in[p.ID] = true
			}
		}
		if len(prior) > threadLimit {
			prior = prior[len(prior)-threadLimit:]
		}
		for _, p := range prior {
			shown[p.ID] = true
			reason, err := lastDisposedReason(tx, p.ID)
			if err != nil {
				return nil, nil, err
			}
			lines[e.ID] = append(lines[e.ID], fmt.Sprintf(domain.T("更早一批 id=%s | time=%s | 已只口头提醒 | 当时的理由：%s", "earlier batch id=%s | time=%s | mentioned only | reason then: %s"),
				p.ID, p.OccurredAt.UTC().Format(time.RFC3339), orElse(strings.Join(strings.Fields(reason), " "), "-")))
		}
	}
	groups := map[string][]string{}
	for _, e := range evs {
		if k := threadKey(e); k != "" {
			groups[k] = append(groups[k], e.ID)
		}
	}
	for _, e := range evs {
		var others []string
		for _, id := range groups[threadKey(e)] {
			if id != e.ID {
				others = append(others, id)
			}
		}
		if len(others) > 0 {
			lines[e.ID] = append(lines[e.ID], domain.T("本批里的 ", "also in this batch: ")+strings.Join(others, ", "))
		}
	}
	return evs, lines, nil
}

// lastDisposedReason 取一条来源事件最近一次处置写下的理由。
func lastDisposedReason(tx *store.Tx, id string) (string, error) {
	es, err := eventlog.ReadObject(tx, id)
	if err != nil {
		return "", err
	}
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Event.Type == EvDisposed {
			return es[i].Event.Reason, nil
		}
	}
	return "", nil
}

// turnLimit 是一段对话增量最多附带几条"本回合已写"。
const turnLimit = 10

// turnWrites 是对话增量所属会话在这一回合（上一次捕获之后到这次捕获）写过的事项：事项 id、标题、阶段与写入的事件类型。
// 只给对话捕获的事件；会话身份来自捕获请求本身（§9.3、§7.6），不参与授权。
func turnWrites(tx *store.Tx, ev domain.SourceEvent) ([]string, error) {
	if !IsCaptureSource(ev.SourceID) {
		return nil, nil
	}
	es, err := eventlog.ReadObject(tx, ev.ID)
	if err != nil {
		return nil, err
	}
	var session string
	var at int64
	for _, e := range es {
		if e.Event.Type == EvCaptured {
			session, at = e.Event.Actor.Session, e.Event.Seq
		}
	}
	if session == "" {
		return nil, nil
	}
	from, err := eventlog.PrevOfType(tx, session, EvCaptured, at)
	if err != nil {
		return nil, err
	}
	ts, err := eventlog.SessionTouches(tx, session, from, at, turnLimit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range ts {
		it, err := items.Get(tx, t.Object)
		if err != nil {
			continue // 已物理删除
		}
		out = append(out, fmt.Sprintf(domain.T("%s「%s」（阶段 %s；%s）", "%s “%s” (phase %s; %s)"), it.ID, strings.Join(strings.Fields(it.Title), " "), it.Phase, strings.Join(t.Types, ", ")))
	}
	return out, nil
}

func expandArgs(in []string, pairs ...string) []string {
	r := strings.NewReplacer(pairs...)
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = r.Replace(a)
	}
	return out
}

func startOfLocalDay(now time.Time) time.Time {
	loc := now.In(time.Local)
	return time.Date(loc.Year(), loc.Month(), loc.Day(), 0, 0, 0, 0, time.Local)
}

// TickQueue 是来源处理线唯一的定时驱动（§9.3）：先补投上次失败留下的批处理结论通知，
// 再检查队列条件（立即开关+急件、满 N 条、最早一条等够 T 分钟），满足时在同一事务里取批并把 source_batch 运行入队，同一时刻只跑一批。
func (s *Service) TickQueue(ctx context.Context) error {
	if s.o.Batch.Queue == nil || s.o.Batch.RunsDir == "" {
		return nil
	}
	s.batching.Lock()
	defer s.batching.Unlock()

	notifyErr := s.flushPendingNotifications(ctx)
	tickErr := s.tickQueueLocked(ctx)
	return errors.Join(notifyErr, tickErr)
}

func (s *Service) tickQueueLocked(ctx context.Context) error {

	now := s.o.Now()
	var (
		pol      policy.Policy
		st       runner.QueueStat
		busy     bool
		todayCnt int
		target   executors.Target
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if _, pol, err = policy.Current(tx); err != nil {
			return err
		}
		if busy, err = proc.InFlight(tx, BatchTarget); err != nil || busy {
			return err
		}
		if st, err = runner.Queued(tx); err != nil || st.Urgent+st.Normal == 0 {
			return err
		}
		if pol.SourcePipeline.DailyBatchLimit > 0 {
			if todayCnt, err = proc.CountCategorySince(tx, domain.RunSourceBatch, startOfLocalDay(now)); err != nil {
				return err
			}
		}
		// 没指定处理的执行者时与其他后台运行同一口径：日常执行者（default_executor），不借主会话的身份与权限（§9.3）。
		id, source := executors.Pick(pol, executors.Selection{Runner: executors.RunnerSourceBatch}) // 与 apa executors --runner source_batch 的预览同一取值
		target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerSourceBatch, Host: s.o.Batch.Host})
		return err
	}); err != nil {
		return err
	}
	if busy || st.Urgent+st.Normal == 0 {
		return nil
	}
	sp := pol.SourcePipeline
	if sp.DailyBatchLimit > 0 && todayCnt >= sp.DailyBatchLimit {
		return nil
	}
	total := st.Urgent + st.Normal
	immediate := sp.UrgentImmediate && st.Urgent > 0
	byCount := total >= sp.Batch()
	byWait := !st.Oldest.IsZero() && now.Sub(st.Oldest) >= sp.Wait()
	if !immediate && !byCount && !byWait {
		return nil
	}
	pr, ok := s.batchPromptTemplate()
	if !ok {
		return fmt.Errorf("inbound: batch prompt template %s/%s not loaded", DefaultPack, BatchTemplate)
	}
	if why := target.Reason; why != "" {
		return s.alertBatchBlocked(ctx, why, now)
	}
	access := target.Access // 工具档位取执行者所属声明权限卡上的值（§14.5）
	runID, err := newBatchRunID()
	if err != nil {
		return err
	}
	runDir := filepath.Join(s.o.Batch.RunsDir, runID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	basePrompt := strings.TrimSpace(sp.BatchPrompt)
	if basePrompt == "" {
		basePrompt = pr.Body
	}

	var launched bool
	err = s.o.Store.Update(ctx, func(tx *store.Tx) error {
		inFlight, err := proc.InFlight(tx, BatchTarget)
		if err != nil || inFlight {
			return err
		}
		evs, err := runner.Claim(tx, runID, sp.MaxBatchSize())
		if err != nil || len(evs) == 0 {
			return err
		}
		evs, thread, err := claimThreads(tx, runID, evs, now.Add(-sp.ThreadWindow()))
		if err != nil {
			return err
		}
		modes, turn, session := map[string]string{}, map[string][]string{}, map[string][]string{}
		seen := map[string]bool{} // conversations whose in-flight items are already listed
		for _, e := range evs {
			kind, err := sourceKind(tx, e.SourceID)
			if err != nil {
				return err
			}
			if k := sessionKey(e, kind); k != "" && !seen[k] {
				seen[k] = true
				its, err := sessionItems(tx, e, kind)
				if err != nil {
					return err
				}
				if len(its) > 0 {
					session[e.ID] = sessionLines(its)
				}
			}
			mode, err := registry.HandlingMode(tx, e.SourceID)
			if err != nil {
				return err
			}
			modes[e.SourceID] = mode
			lines, err := turnWrites(tx, e)
			if err != nil {
				return err
			}
			if len(lines) > 0 {
				turn[e.ID] = lines
			}
		}
		prompt := buildBatchPrompt(basePrompt, evs, modes, turn, thread, session)
		if err := os.WriteFile(filepath.Join(runDir, "prompt.txt"), []byte(prompt), 0o600); err != nil {
			return err
		}
		built, err := target.Build(pol, executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt})
		if err != nil {
			return err
		}
		run := domain.Run{
			ID:            runID,
			Category:      domain.RunSourceBatch,
			Runner:        BatchTarget,
			Launch:        "headless",
			Target:        BatchTarget,
			Harness:       target.Program(),
			SessionID:     built.SessionID,
			Access:        access,
			TimeoutSec:    int(pol.BackgroundRunTimeout() / time.Second),
			AgentSnapshot: &built.Snapshot,
		}
		if err := executors.CheckRun(tx, run); err != nil {
			return err
		}
		if _, err := proc.Enqueue(tx, proc.Request{
			Run:  run,
			Spec: proc.Spec{Command: built.Command, Dir: runDir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Exits: built.Exits},
		}, now); err != nil {
			return err
		}
		body, _ := json.Marshal(run)
		if _, err := eventlog.Append(tx, domain.Event{
			Type: domain.EvAgentQueued, Object: BatchTarget, Actor: system.Actor, Payload: body, At: now,
		}); err != nil {
			return err
		}
		launched = true
		return nil
	})
	if err != nil {
		_ = os.RemoveAll(runDir)
		return err
	}
	if !launched {
		_ = os.RemoveAll(runDir)
		return nil
	}
	s.batchBlocked = ""
	return s.o.Batch.Queue.Dispatch(ctx)
}

// alertBatchBlocked 在队列该开批却拉不起处理 Agent 时记一条健康告警（事件否则静默堆积）；同一原因只记一次，
// 成功入队后重置，下次再卡会再报。告警在批处理入队事件（agent.queued）之后由健康视图清除。调用方持有 s.batching。
func (s *Service) alertBatchBlocked(ctx context.Context, why string, now time.Time) error {
	if why == s.batchBlocked {
		return nil
	}
	if err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		_, err := eventlog.Append(tx, domain.Event{Type: domain.EvHealthAlert, Object: BatchTarget, Actor: system.Actor, At: now, Payload: json.RawMessage(`{"kind":"source_batch_blocked"}`),
			Reason: domain.T("来源事件在排队，但处理 Agent 拉不起来：", "source events are queued but the processing agent cannot start: ") + why})
		return err
	}); err != nil {
		return err
	}
	s.batchBlocked = why
	return nil
}

// SettleBatch 在 source_batch 运行结束后收尾队列状态：成功转 done 并把输出作为知会发给主会话；
// 失败或超时时未处置的事件放回 queued 并计次，超上限转 unjudged（process_failed）。
func (s *Service) SettleBatch(ctx context.Context, res proc.Result) {
	if res.Run.Category != domain.RunSourceBatch {
		return
	}
	ok := res.Run.State == domain.RunSucceeded
	var (
		fin         runner.Finished
		hl          executors.Headless
		hasHL       bool
		summary     string
		pendingPath string
	)
	if err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		fin, err = runner.Finish(tx, res.Run.ID, ok, pol.SourcePipeline.Retries())
		if err != nil {
			return err
		}
		hl, hasHL, _ = executors.RunHeadless(tx, res.Run)
		payload, _ := json.Marshal(map[string]any{
			"run":      res.Run.ID,
			"category": res.Run.Category,
			"state":    res.Run.State,
			"done":     len(fin.Done),
			"requeued": len(fin.Requeued),
			"dropped":  len(fin.Dropped),
			"reason":   res.Reason,
		})
		if _, err = eventlog.Append(tx, domain.Event{
			Type: domain.EvRunFinished, Object: BatchTarget, Actor: system.Actor, Payload: payload, At: s.o.Now(),
		}); err != nil {
			return err
		}
		if ok && s.o.Batch.Notify != nil {
			summary = strings.TrimSpace(extractBatchSummary(hl, hasHL, res.Stdout))
			if summary == "" {
				summary = domain.T(EmptyBatchOutputNotice, EmptyBatchOutputNoticeEn)
			}
			p, werr := s.writePendingNotify(res.Run, summary)
			if werr != nil {
				return werr
			}
			pendingPath = p
		}
		return nil
	}); err != nil {
		if pendingPath != "" {
			_ = os.Remove(pendingPath)
		}
		if s.o.OnError != nil {
			s.o.OnError(fmt.Errorf("inbound: settle batch %s: %w", res.Run.ID, err))
		}
		return
	}
	if ok && s.o.Batch.Notify != nil {
		if err := s.deliverBatchNotification(ctx, res.Run, summary, pendingPath); err != nil && s.o.OnError != nil {
			s.o.OnError(fmt.Errorf("inbound: notify batch %s: %w", res.Run.ID, err))
		}
	}
}

func (s *Service) writePendingNotify(run domain.Run, summary string) (string, error) {
	if s.o.Batch.RunsDir == "" || run.ID == "" || filepath.Base(run.ID) != run.ID || run.ID == "." || run.ID == ".." {
		return "", nil
	}
	dir := filepath.Join(s.o.Batch.RunsDir, run.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(pendingNotification{Run: run, Summary: summary})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, pendingNotifyFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

func (s *Service) deliverBatchNotification(ctx context.Context, run domain.Run, summary, pendingPath string) error {
	s.notifying.Lock()
	defer s.notifying.Unlock()
	if pendingPath != "" {
		if _, err := os.Stat(pendingPath); os.IsNotExist(err) {
			return nil
		}
	}
	if err := s.o.Batch.Notify(ctx, run, summary); err != nil {
		return err
	}
	if pendingPath != "" {
		if err := os.Remove(pendingPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *Service) flushPendingNotifications(ctx context.Context) error {
	if s.o.Batch.Notify == nil || s.o.Batch.RunsDir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.o.Batch.RunsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(s.o.Batch.RunsDir, entry.Name(), pendingNotifyFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			errs = append(errs, fmt.Errorf("inbound: read pending notify %s: %w", entry.Name(), err))
			continue
		}
		var p pendingNotification
		if err := json.Unmarshal(raw, &p); err != nil {
			errs = append(errs, fmt.Errorf("inbound: decode pending notify %s: %w", entry.Name(), err))
			continue
		}
		if err := s.deliverBatchNotification(ctx, p.Run, p.Summary, path); err != nil {
			errs = append(errs, fmt.Errorf("inbound: retry notify batch %s: %w", p.Run.ID, err))
		}
	}
	return errors.Join(errs...)
}

func extractBatchSummary(hl executors.Headless, hasHL bool, stdout []byte) string {
	if !hasHL {
		hl = executors.Headless{}
	}
	return hl.ExtractFinalText(stdout)
}

// RecoverBatches 在内核启动时检查仍停在 running 的事件：对应运行已不在队列或已结束（没有存活进程）的，
// 按失败收尾放回待处理并计次，防止重启后事件永久卡在"处理中"（§9.3）；同时补投上次未写成的批处理结论通知。
func (s *Service) RecoverBatches(ctx context.Context) error {
	recErr := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		runs, err := runner.RunningRuns(tx)
		if err != nil {
			return err
		}
		retries := pol.SourcePipeline.Retries()
		for _, runID := range runs {
			rec, err := proc.Get(tx, runID)
			alive := err == nil && (rec.Run.State == domain.RunQueued || rec.Run.State == domain.RunRunning)
			if alive {
				continue
			}
			if _, err := runner.Finish(tx, runID, false, retries); err != nil {
				return err
			}
		}
		return nil
	})
	notifyErr := s.flushPendingNotifications(ctx)
	return errors.Join(recErr, notifyErr)
}
