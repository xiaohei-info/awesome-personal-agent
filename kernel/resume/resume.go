// Package resume 是后台会话续接（设计 §13.6、§11.5、§14.7、§14.11）：后台运行带 resume_note 提了决策请求并结束后，
// 本人回答，内核按当前策略和名单复核，通过则拉起续接运行：
//   - harness 声明了续接且会话 id 仍可用：用同一会话 id 续接；
//   - 没声明续接、harness 已更换或会话已失效：用新会话加事项上下文（问题、回答、resume_note、白名单内的挂靠消息）；
//   - 复核不通过（规则不再是 auto、档位超限或未声明、task 运行者的执行者已不在项目名单）：不拉起，事项转 needs_input，
//     在途工作不撤销，转 needs_input 即是通知。
//
// 真理源是账本，harness 会话只是可丢失的优化。续接运行是普通后台运行（kernel/background 的运行凭据与收尾照常适用，
// 每次续接重新签发凭据）。会话失效的识别：续接运行失败，退出码在无头声明 exit_codes["session_missing"] 里，
// 且声明了 exit_output["session_missing"] 时 stdout 或 stderr 含其中任一片段（executors.Headless.Means）。
//
// 本包不起子进程也不发网络请求（经 kernel/outcall/proc 入队）。续接 Run 与回答在同一事务写入：Attach 把复核与入队挂在
// 命令的同事务回调上，不依赖 decisions 的具体实现；复核不通过时同事务经 items.Revise 转 needs_input，
// 其余只写自己的关联表并向 Event 日志追加审计记录。进程在提交之后才拉起。回答之外的决定（到期默认值）在时钟事务里调
// ResumeIn，或事后调 Resume。
package resume

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/allowlist"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 本模块追加的审计记录类型（内部记录，`apa why` 可见）。
const (
	EvResumed     = "resume.launched"     // 写了续接 Run
	EvRefused     = "resume.refused"      // 当前策略或名单复核不通过
	EvSessionLost = "resume.session_lost" // 会话失效，改用新会话
)

// SessionMissing 是无头声明 exit_codes 里表示"会话不存在"的键。
const SessionMissing = "session_missing"

// Outcome 是一次 Resume 的结果。
type Outcome string

const (
	Resumed Outcome = "resumed" // 同一会话 id 续接
	Fresh   Outcome = "fresh"   // 新会话加事项上下文
	Refused Outcome = "refused" // 复核不通过：记拒绝与告警，事项不挂问题
	Skipped Outcome = "skipped" // 无需续接：不是等待续接的已回答决策、已有在途运行、同一回答已处理或超过链路深度
)

// Module 是本模块在存储层登记的迁移：每次续接运行一行。answer_at 标识它响应的那次回答（幂等），
// base_run 是续接基于的后台运行（判断会话 id 哪个更新），session_id 在运行结束时按 stdout 末段摘要刷新。
var Module = store.Module{Name: "resume", Migrations: []store.Migration{{
	Version: 1, Name: "create-resume-run",
	SQL: `CREATE TABLE resume_run (
	run_id TEXT PRIMARY KEY,
	item TEXT NOT NULL,
	base_run TEXT NOT NULL,
	answer_at INTEGER NOT NULL,
	mode TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX resume_run_item ON resume_run(item);`,
}}}

// PackSource 取已加载的能力包（packs.Loader 满足它）。
type PackSource interface {
	Get(name string) (*packs.Pack, bool)
}

// Queue 是外呼调用器的调度入口（*proc.Dispatcher 满足它）。
type Queue interface {
	Dispatch(ctx context.Context) error
}

// Options 配置 Service。Store、Packs、Queue、RunsDir 必须给出。
type Options struct {
	Store   *store.Store
	Packs   PackSource
	Queue   Queue
	RunsDir string // 运行目录的父目录，与 background 一致
	Owner   string // 本人标识，内核代为转 needs_input 时的 on_behalf_of
	Now     func() time.Time
	// MaxChainDepth 是链路深度阈值，默认与命令管线一致（§14.9）。
	MaxChainDepth int
	// OnError 接收 Settle 里无法交给调用方的错误；可为空。
	OnError func(runID string, err error)
	// Host 是 APA 主机名（判执行者在不在本机）。
	Host string
}

// Service 是续接入口，可并发使用。
type Service struct {
	o      Options
	queued atomic.Bool // 有入队未调度的续接运行
}

// New 返回 Service。
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Packs == nil || o.Queue == nil || o.RunsDir == "" {
		return nil, errors.New("resume: Store, Packs, Queue and RunsDir are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.Owner == "" {
		o.Owner = "owner"
	}
	if o.MaxChainDepth <= 0 {
		o.MaxChainDepth = command.DefaultMaxChainDepth
	}
	if o.Host == "" {
		o.Host, _ = os.Hostname()
	}
	return &Service{o: o}, nil
}

var system = domain.Actor{Type: domain.ActorSystem, Principal: "kernel:resume", Via: domain.ViaClock}

// facts 是续接前一次性读出的账本事实。
type facts struct {
	target   executors.Target // 原运行的执行者（续接锁定它）
	it       domain.Item
	base     proc.Record
	link     background.Link
	pv       int
	pol      policy.Policy
	mode     string
	project  *domain.Project
	executor domain.ExecutorRef // 事项 assignee 在名录里的登记（runner=task 的名单按它判定）
	session  string
	msgs     []allowlist.Attached
	depth    int  // 事项当前的链路深度（最近一条事件）：续接经提问而来，沿用不加（§14.9）
	handled  bool // 同一回答已经续接过
	ready    bool // 是等待续接的已回答决策，且无需跳过
}

func waiting(it domain.Item) bool {
	a := it.Ask
	return a != nil && a.Resolution != nil && a.ResumeNote != "" && !it.Phase.Terminal() && it.Phase != domain.PhaseNeedsInput
}

func (s *Service) read(tx *store.Tx, itemID string, retry bool) (f facts, err error) {
	if f.it, err = items.Get(tx, itemID); err != nil {
		return f, err
	}
	if !waiting(f.it) {
		return f, nil
	}
	if f.depth, err = items.ChainDepth(tx, itemID); err != nil {
		return f, err
	}
	var linked bool
	if f.link, linked, err = background.LastLink(tx, itemID); err != nil || !linked {
		return f, err
	}
	if f.base, err = proc.Get(tx, f.link.RunID); err != nil {
		return f, err
	}
	if f.base.Run.Target != itemID || f.base.Run.Basis == nil {
		return f, nil
	}
	if busy, err := proc.InFlight(tx, itemID); err != nil || busy {
		return f, err
	}
	if f.session, err = s.session(tx, itemID, f.link); err != nil {
		return f, err
	}
	at := f.it.Ask.Resolution.ResolvedAt.UnixNano()
	r, err := tx.Query(`SELECT 1 FROM resume_run WHERE item = ? AND answer_at = ? LIMIT 1`, itemID, at)
	if err != nil {
		return f, err
	}
	f.handled = r.Next()
	if err := r.Close(); err != nil {
		return f, err
	}
	if !f.handled { // 同一回答已被复核拒绝过也算处理过：拒绝不挂新问题，不能让同一回答每次复核都再拒一次、再告警一次
		if f.handled, err = refusedSince(tx, itemID, f.it.Ask.Resolution.ResolvedAt); err != nil {
			return f, err
		}
	}
	if f.handled && !retry {
		return f, nil
	}
	if f.pv, f.pol, err = policy.Current(tx); err != nil {
		return f, err
	}
	sts, err := rules.List(tx)
	if err != nil {
		return f, err
	}
	for _, st := range sts {
		if st.Key == f.base.Run.Basis.RuleID {
			f.mode = st.Mode
		}
	}
	if f.it.Project != "" {
		p, err := projects.Get(tx, f.it.Project)
		if err != nil {
			return f, err
		}
		f.project = &p
		if f.executor, err = executors.Ref(tx, f.it.Assignee); err != nil {
			return f, err
		}
	}
	// 续接锁定原运行的执行者；执行者统一切换前入队的运行快照里没有执行者，按它的声明找（§16.5）。
	var id string
	if original := f.base.Run.AgentSnapshot; original != nil {
		if id = original.Executor; id == "" {
			if id, err = executors.ForDeclaration(tx, original.AgentID); err != nil {
				return f, err
			}
		}
	}
	if f.target, err = executors.Resolve(tx, f.pol, executors.Want{Executor: id, Source: executors.SourceResume, Runner: f.base.Run.Runner, Host: s.o.Host}); err != nil {
		return f, err
	}
	// 挂靠消息按运行身份过滤：只有白名单内的发送者进入新会话的上下文。
	for _, id := range slices.Compact([]string{itemID, f.link.Item}) {
		ms, err := allowlist.Messages(tx, id, allowlist.Reader{Level: authz.LevelDelegate, Unattended: true, Agent: f.target.Key})
		if err != nil {
			return f, err
		}
		f.msgs = append(f.msgs, ms...)
	}
	f.ready = true
	return f, nil
}

// session 返回可用于续接的最近会话 id：本模块的续接运行基于最近一次后台运行时，以它的为准，否则用后台运行记下的。
func (s *Service) session(tx *store.Tx, itemID string, link background.Link) (sid string, err error) {
	r, err := tx.Query(`SELECT session_id FROM resume_run WHERE item = ? AND base_run = ? AND session_id != '' ORDER BY rowid DESC LIMIT 1`, itemID, link.RunID)
	if err != nil {
		return "", err
	}
	defer r.Close()
	if r.Next() {
		err = r.Scan(&sid)
		return sid, err
	}
	return link.SessionID, r.Err()
}

// Attach 把续接接到命令模型上：任何命令只要在事务里落了 decision.resolved（Web、CLI、渠道、表单回答都经 decisions.Answer），
// 续接就在同一事务里复核并写入队记录（续接 Run、关联行、审计），复核不通过则同事务转 needs_input；
// 命令提交后再拉起进程（§6.14 第 7 条、§13.6）。要登记在事件规则的提交消费者之前，
// 这样随后命中的规则看到的是已在途的续接。同事务回调出错会让回答整体回滚。
func (s *Service) Attach(x *command.Executor) {
	x.InTx(func(c *command.Ctx) error {
		for _, e := range c.Events() {
			if e.Type == domain.EvDecisionResolved {
				if _, err := s.ResumeIn(c.Tx, e.Object); err != nil {
					return err
				}
			}
		}
		return nil
	})
	x.OnCommit(func(command.Commit) {
		if err := s.flush(context.Background()); err != nil && s.o.OnError != nil {
			s.o.OnError("", err)
		}
	})
}

// Resume 在回答之外的决定（如到期按默认值）之后调用：自开事务复核并入队，提交后拉起。幂等：同一次回答只续接一次。
func (s *Service) Resume(ctx context.Context, itemID string) (Outcome, error) {
	return s.resume(ctx, itemID, false)
}

func (s *Service) resume(ctx context.Context, itemID string, sessionLost bool) (out Outcome, err error) {
	if err = s.o.Store.Update(ctx, func(tx *store.Tx) (err error) {
		out, err = s.decide(tx, itemID, sessionLost)
		return err
	}); err != nil {
		return Skipped, err
	}
	return out, s.flush(ctx)
}

// ResumeIn 在调用方已有的写事务里复核并入队续接；真正拉起进程在调用方提交之后（Attach 的提交消费者或 Resume 的 flush）。
func (s *Service) ResumeIn(tx *store.Tx, itemID string) (Outcome, error) {
	return s.decide(tx, itemID, false)
}

// flush 拉起已入队的续接运行；没有新入队的不调度。
func (s *Service) flush(ctx context.Context) error {
	if s.queued.Swap(false) {
		return s.o.Queue.Dispatch(ctx)
	}
	return nil
}

func (s *Service) decide(tx *store.Tx, itemID string, sessionLost bool) (Outcome, error) {
	f, err := s.read(tx, itemID, sessionLost)
	if err != nil || !f.ready {
		return Skipped, err
	}
	if limit := f.pol.Limits.Chain(s.o.MaxChainDepth); f.depth > limit { // 与命令管线同一口径：超过阈值只记录不派发（§14.9）
		return Skipped, s.audit(tx, f, domain.EvHealthAlert, "chain depth exceeded",
			map[string]any{"chain_depth": f.depth, "threshold": limit})
	}
	t, runner := f.target, f.base.Run.Runner // 续接是新进程：工具档位取权限卡现在的值（§14.5）
	var reason string
	switch {
	case f.base.Run.Basis.RuleID != "" && f.mode != rules.ModeAuto: // 委派即开工与 @ 拉起的运行不经规则，不看规则模式（§13.6）
		reason = domain.T("规则已不是 auto", "the rule is no longer auto")
	case f.base.Run.AgentSnapshot == nil:
		reason = domain.T("原运行没有记下执行者，请重新开会话", "the original run recorded no executor; start a new session")
	case t.Reason != "":
		reason = t.Reason
	case t.Record.Rev != f.base.Run.DeclarationRev:
		reason = domain.T("原执行者的声明已变更，请重新开会话", "the original executor's declaration changed; start a new session")
	case f.base.Run.Launch == policy.LaunchWake: // 续接只接无头运行；唤醒回合的会话在真实主会话里（§13.6）
		reason = domain.T("原运行是在对话里接着做的（唤醒 "+t.Name()+"），不是无头运行", "the original run continued in a conversation (woke "+t.Name()+"), not a headless run")
	case runner == "task" && f.project != nil && !f.project.ExecutorAllowed(f.executor, s.o.Owner):
		reason = domain.T("执行者 "+f.it.Assignee+" 不在项目允许的执行者名单内", "executor "+f.it.Assignee+" is not in the project's allowed executors")
	}
	if reason != "" {
		return Refused, s.refuse(tx, f, reason)
	}
	return s.launch(tx, f, sessionLost)
}

// refusedSince 报告这件事在本人这次回答之后有没有续接拒绝记录。
func refusedSince(tx *store.Tx, itemID string, answered time.Time) (bool, error) {
	es, err := eventlog.ReadObject(tx, itemID)
	if err != nil {
		return false, err
	}
	for _, en := range es {
		if en.Event.Type == EvRefused && !en.Event.At.Before(answered) {
			return true, nil
		}
	}
	return false, nil
}

func expand(in []string, pairs ...string) []string {
	r := strings.NewReplacer(pairs...)
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = r.Replace(a)
	}
	return out
}

func answerText(a *domain.Ask) string {
	r := a.Resolution
	if r.Choice == "" {
		return r.Text
	}
	out := r.Choice
	for _, o := range a.Options {
		if o.ID == r.Choice {
			out = r.Choice + domain.T("（"+o.Label+"）", " ("+o.Label+")")
		}
	}
	if r.Text != "" { // a choice with the owner's note
		out += domain.T("：", ": ") + r.Text
	}
	return out
}

// materials 是新会话要带的事项上下文与提示词：续接提示句在 injection 包的 resume 模板，问题、回答与上下文包在资料外壳里（§14.10）。
func materials(f facts, runDir string) (prompt, file string) {
	a := f.it.Ask
	shell := inject.Wrap(inject.TagResume, domain.T("续接资料", "resume material"))
	head := inject.ResumeText(f.it.ID, inject.Defuse(strings.Join(strings.FieldsFunc(f.it.Title, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " "))) + "\n" + shell.Open + "\n" + shell.Truth + "\n"
	body := inject.Defuse(fmt.Sprintf(domain.T("问题：%s\n回答：%s\n续接备注（resume_note）：%s\n", "Question: %s\nAnswer: %s\nResume note (resume_note): %s\n"), a.Question, answerText(a), a.ResumeNote))
	prompt = head + body + domain.T("完整上下文见 ", "Full context: ") + filepath.Join(runDir, "context.md") + domain.T("。\n", ".\n") + shell.Close + "\n"
	var b strings.Builder
	heading := domain.T("\n## 挂靠消息\n", "\n## Attached messages\n")
	if allowlist.RunsFiltered(f.pol, f.target.Key) {
		heading = domain.T("\n## 挂靠消息（仅白名单内的发送者）\n", "\n## Attached messages (allowlisted senders only)\n")
	}
	b.WriteString(head + body + heading)
	if len(f.msgs) == 0 {
		b.WriteString(domain.T("（无）\n", "(none)\n"))
	}
	for _, m := range f.msgs { // 已按权限卡过滤（allowlist.Messages）
		b.WriteString(inject.Defuse(fmt.Sprintf(domain.T("- 来源 %s 发送者 %s：%s %s\n", "- source %s sender %s: %s %s\n"), m.Source, m.Sender, m.Subject, m.Summary)))
	}
	b.WriteString(shell.Close + "\n")
	return prompt, b.String()
}

func (s *Service) launch(tx *store.Tx, f facts, sessionLost bool) (Outcome, error) {
	base, t := f.base, f.target
	harness := t.Program()
	runID, err := newRunID()
	if err != nil {
		return Skipped, err
	}
	runDir := filepath.Join(s.o.RunsDir, runID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return Skipped, err
	}
	prompt, file := materials(f, runDir)
	if err := os.WriteFile(filepath.Join(runDir, "prompt.md"), []byte(prompt), 0o600); err != nil {
		return Skipped, err
	}
	if err := os.WriteFile(filepath.Join(runDir, "context.md"), []byte(file), 0o600); err != nil {
		return Skipped, err
	}
	dir := runDir
	if base.Spec.Dir != "" && base.Spec.Dir != filepath.Join(s.o.RunsDir, base.Run.ID) { // 原运行在项目检出目录：续接回到同一目录
		dir = base.Spec.Dir
	}
	spec := executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt}
	if !sessionLost && f.session != "" && base.Run.Harness == harness {
		spec.Resume = f.session
	}
	built, err := t.Build(f.pol, spec)
	if err != nil {
		return Skipped, err
	}
	mode, sid := string(Fresh), built.SessionID
	if built.Resumed {
		mode = string(Resumed)
	}
	timeout := int(f.pol.BackgroundRunTimeout() / time.Second)
	basis := &domain.Basis{PolicyVersion: f.pv, RuleID: base.Run.Basis.RuleID}
	snapshot := built.Snapshot
	run := domain.Run{AgentSnapshot: &snapshot, ID: runID, Category: domain.RunBackground, Runner: base.Run.Runner, Launch: "headless", Target: f.it.ID,
		Harness: harness, SessionID: sid, Access: t.Access, Basis: basis, ChainDepth: f.depth, TimeoutSec: timeout}
	if _, err := proc.Enqueue(tx, proc.Request{Run: run, Spec: proc.Spec{Command: built.Command, Dir: dir, RunDir: runDir,
		Cancel: built.Cancel, Await: built.Await, Steer: built.Steer, Inspect: built.Inspect, Exits: built.Exits}}, s.o.Now()); err != nil {
		return Skipped, err
	}
	if _, err := tx.Exec(`INSERT INTO resume_run (run_id, item, base_run, answer_at, mode, session_id) VALUES (?,?,?,?,?,?)`,
		runID, f.it.ID, f.link.RunID, f.it.Ask.Resolution.ResolvedAt.UnixNano(), mode, sid); err != nil {
		return Skipped, err
	}
	body, _ := json.Marshal(map[string]any{"run_id": runID, "rule": basis.RuleID, "mode": mode, "session_id": sid, "harness": harness})
	if _, err := eventlog.Append(tx, domain.Event{Type: EvResumed, Object: f.it.ID, Actor: actorOf(basis.RuleID), Basis: basis,
		Reason: "resume after answer", Payload: body, ChainDepth: f.depth, At: s.o.Now()}); err != nil {
		return Skipped, err
	}
	s.queued.Store(true)
	return Outcome(mode), nil
}

// actorOf 是续接记录的操作者：规则拉起的原运行记在该规则名下；委派即开工与 @ 拉起的没有规则，记内核自己。
func actorOf(rule string) domain.Actor {
	if rule == "" {
		return system
	}
	return domain.Actor{Type: domain.ActorAgent, Principal: "rule:" + rule, Via: domain.ViaRule}
}

func (s *Service) audit(tx *store.Tx, f facts, typ, reason string, extra map[string]any) error {
	rule := f.base.Run.Basis.RuleID
	p := map[string]any{"rule": rule, "reason": reason}
	for k, v := range extra {
		p[k] = v
	}
	body, _ := json.Marshal(p)
	_, err := eventlog.Append(tx, domain.Event{Type: typ, Object: f.it.ID, Actor: actorOf(rule),
		Basis: &domain.Basis{PolicyVersion: f.pv, RuleID: rule}, Reason: reason, Payload: body, ChainDepth: f.depth, At: s.o.Now()})
	return err
}

// refuse 记拒绝记录与一条带类别码的 health.alert：续接没通过复核是故障不是问题，事项停在本人回答后的阶段、不挂问题，
// 诊断页据告警给出这件事与原因；本人之后处理过这件事（或它终结）告警即清除（§6.14 第 20 条、§13.6、§14.7）。
// 在调用方的事务里写入（同回答一起提交）。
func (s *Service) refuse(tx *store.Tx, f facts, reason string) error {
	if err := s.audit(tx, f, EvRefused, reason, nil); err != nil {
		return err
	}
	return s.audit(tx, f, domain.EvHealthAlert, "resume refused: "+reason, map[string]any{
		"code": domain.NoticeResumeRefused, "params": map[string]string{"detail": reason}, "item": f.it.ID})
}

// Settle 在运行结束后调用（先于 background.Settle，供 proc.Options.OnResult 链式使用）。
// 记下续接运行结束时的会话 id；续接运行因会话失效而失败时，改用新会话重新拉起并返回 true，
// 此时调用方不再调 background.Settle（那会把事项转 needs_input）。其余情况返回 false。
func (s *Service) Settle(ctx context.Context, res proc.Result) (handled bool) {
	run := res.Run
	if run.Category != domain.RunBackground {
		return false
	}
	handled, err := s.settle(ctx, res)
	if err != nil && s.o.OnError != nil {
		s.o.OnError(run.ID, err)
	}
	return handled
}

func (s *Service) settle(ctx context.Context, res proc.Result) (bool, error) {
	run := res.Run
	var item, mode string
	var lost bool
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT item, mode FROM resume_run WHERE run_id = ?`, run.ID)
		if err != nil {
			return err
		}
		if r.Next() {
			if err = r.Scan(&item, &mode); err != nil {
				r.Close()
				return err
			}
		}
		if err := r.Close(); err != nil || item == "" {
			return err
		}
		recs, err := executors.Records(tx, executors.StateActive)
		if err != nil {
			return err
		}
		for _, rc := range recs {
			if rc.Harness == run.Harness && rc.Declaration.Headless != nil && run.ExitCode != nil && run.State == domain.RunFailed {
				lost = rc.Declaration.Headless.Means(SessionMissing, *run.ExitCode, res.Stdout, res.Stderr)
			}
		}
		return nil
	}); err != nil || item == "" {
		return false, err
	}
	if sid := sessionOf(res.Stdout); sid != "" {
		if err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE resume_run SET session_id = ? WHERE run_id = ?`, sid, run.ID); err != nil {
				return err
			}
			return proc.SetSession(tx, run.ID, sid)
		}); err != nil {
			return false, err
		}
	}
	if !lost || mode != string(Resumed) {
		return false, nil
	}
	relaunched := false
	body, _ := json.Marshal(map[string]any{"run_id": run.ID, "session_id": run.SessionID})
	if err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if res.Replayed { // handed back again after a restart: neither the event nor the new session twice
			noted, err := eventlog.RunRecorded(tx, item, EvSessionLost, run.ID)
			if err != nil {
				return err
			}
			if noted {
				relaunched, err = resumedAfter(tx, item, run.ID)
				return err
			}
		}
		_, err := eventlog.Append(tx, domain.Event{Type: EvSessionLost, Object: item, Actor: system, Basis: run.Basis,
			Reason: "session is gone, continue in a new session", Payload: body, ChainDepth: run.ChainDepth, At: s.o.Now()})
		return err
	}); err != nil || relaunched {
		return true, err
	}
	_, err := s.resume(ctx, item, true)
	return true, err
}

// resumedAfter reports whether item has a resume run started after run.
func resumedAfter(tx *store.Tx, item, run string) (bool, error) {
	r, err := tx.Query(`SELECT 1 FROM resume_run WHERE item = ? AND rowid > (SELECT rowid FROM resume_run WHERE run_id = ?) LIMIT 1`, item, run)
	if err != nil {
		return false, err
	}
	defer r.Close()
	return r.Next(), r.Err()
}

func newRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("run_%x", b), nil
}

// sessionOf 取 stdout 末段结构化摘要里的会话 id；没有摘要返回空。
func sessionOf(stdout []byte) string {
	lines := strings.Split(strings.TrimRight(string(stdout), "\r\n \t"), "\n")
	var sm struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &sm) != nil {
		return ""
	}
	return sm.SessionID
}

// RunSessions maps each resume run that recorded a harness session to that session (the backfill of §16.5): a fresh
// resume ran in a session of its own, which the run record did not keep before.
func RunSessions(tx *store.Tx) (map[string]string, error) {
	r, err := tx.Query(`SELECT run_id, session_id FROM resume_run WHERE session_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]string{}
	for r.Next() {
		var run, sid string
		if err := r.Scan(&run, &sid); err != nil {
			return nil, err
		}
		out[run] = sid
	}
	return out, r.Err()
}
