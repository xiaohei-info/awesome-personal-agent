// Package background 是后台运行触发（设计 §13.6、§14.11、附录 C.6）：规则动作 start_background_run 的处理器。
// 命中后依次做前置校验——该事项已有在途运行则跳过并记 Event；链路深度超限只记录不派发；
// 按当前策略复核（规则仍是 auto，本人“现在开工”时不看这一项；权限档位不超过 Web 设置的上限且声明已提供、task 运行者的执行者在项目名单内）
// 不通过则转 needs_input——通过后在同一事务写 Run 和 Event（策略版本、规则 id），再按声明的拉起方式启动：
// 无头运行经外呼调用器拉起（Run 为 queued）；main_session 的拉起方式取规则覆盖 ?? Agent 设置 ?? 声明初始值 ?? 无头（launchOf），
// 为唤醒时 Run 写为外部运行（running，不占额度、不起进程），同一事务交唤醒模块产出 class=wake 投递，由网关插件领取。
// 运行结束仍 open、失败或超时，事项转 needs_input，不重试。
//
// 运行参数（runner、harness、access、cwd、executor）只来自规则动作、提示词模板和 Web 设置，不来自触发事件的内容（§14.10）。
// 本包不起子进程也不发网络请求（经 kernel/outcall/proc 入队），不直写其他模块的数据：
// 子事项的委派与阶段转移走命令模型，只写自己的运行关联表，并向 Event 日志追加审计记录。
// 续接（kernel-bg-resume）不在本包；唤醒投递、凭据租约与回执收尾在 kernel/wake。
package background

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
	"sync/atomic"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/wake"
)

// Action 是本模块处理的规则动作名；装配处以 rules.Options.Handlers[Action] = svc.Handler() 登记。
const Action = "start_background_run"

// 本模块追加的审计记录类型。它们是内部记录，不在对外稳定的事件类型表里（`apa why` 可见）。
const (
	EvLaunched = "background.launched" // 写了 Run 并交给外呼调用器
	EvSkipped  = "background.skipped"  // 该事项已有在途运行，不重复拉起
	EvRefused  = "background.refused"  // 当前策略复核不通过，不拉起
)

// Module 是本模块在存储层登记的迁移：一次运行对应的触发事项、目标事项与会话 id（续接用，§13.6），真理源仍是账本。
// 触发事项与目标事项不同时（runner=task 的目标是子事项）才需要这张表来判断"同一事项只有一个运行"。
var Module = store.Module{Name: "background", Migrations: []store.Migration{{
	Version: 1, Name: "create-run-link",
	SQL: `CREATE TABLE background_run (
	run_id TEXT PRIMARY KEY,
	item TEXT NOT NULL,
	target TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX background_run_item ON background_run(item);`,
}}}

// PackSource 取已加载的能力包（packs.Loader 满足它）。
type PackSource interface {
	Get(name string) (*packs.Pack, bool)
}

// Queue 是外呼调用器的调度入口（*proc.Dispatcher 满足它）。
type Queue interface {
	Dispatch(ctx context.Context) error
}

// Options 配置 Service。Store、Exec、Packs、Queue、RunsDir 必须给出。
type Options struct {
	Store *store.Store
	Exec  *command.Executor
	Packs PackSource
	Queue Queue
	// RunsDir 是运行目录的父目录（$APA_HOME/runs），每次运行一个子目录。
	RunsDir string
	// Owner 是本人的标识，作为内核代为转 needs_input 时的 on_behalf_of。
	Owner string
	// Host 是 APA 主机名，用来判断项目在本机有没有检出；空时取 os.Hostname()，取不到按没有本机检出拒绝。
	Host string
	Now  func() time.Time
	// MaxChainDepth 是链路深度阈值，默认与命令管线一致（§14.9）。
	MaxChainDepth int
	// Wake 产出唤醒投递；为空时选了唤醒的 main_session 运行不拉起，转 needs_input。
	Wake *wake.Service
	// Stop 是外呼调用器的中途停止：事项结束时停下其上在途的运行（ended.go）；为空时只记 run.stopped 不停。
	Stop Stopper
	// Steer 是外呼调用器的递话（§13.6）；为空时递话一律按没送达记。
	Steer Steerer
	// Inspect 是外呼调用器的回读（§13.6）：拉起后问执行者这次实际用的模型与思考档；为空时不回读。
	Inspect Inspector
	// OnError 接收 Settle 里无法交给调用方的错误（落账失败等）；可为空。
	OnError func(runID string, err error)
	// RerunInterrupted 为真时，委派子事项的运行被中断后由内核重跑一次：讨论里的那条说明 @ 同一个执行者，与本人在讨论里重跑同一条路；
	// 自动重跑出来的那次再被中断不再重跑（运行配置 rerun_interrupted，默认关）。
	RerunInterrupted bool
}

// Service 是后台运行入口，可并发使用。
type Service struct {
	o      Options
	queued atomic.Bool // 委派即开工在命令事务里入队了运行，提交后要调度
}

// New 返回 Service。
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Exec == nil || o.Packs == nil || o.Queue == nil || o.RunsDir == "" {
		return nil, errors.New("background: Store, Exec, Packs, Queue and RunsDir are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.MaxChainDepth <= 0 {
		o.MaxChainDepth = command.DefaultMaxChainDepth
	}
	if o.Owner == "" {
		o.Owner = "owner"
	}
	if o.Host == "" {
		o.Host, _ = os.Hostname()
	}
	return &Service{o: o}, nil
}

const systemPrincipal = "kernel:background"

// system 是内核在运行结束后替后台运行转 needs_input 的内部身份：目标事项不一定指派给它（main_session 的目标是规则选中的事项本身），
// 所以用 delegate 级并写明代表本人，授权依据与规则动作一致。
var system = domain.Actor{Type: domain.ActorSystem, Principal: systemPrincipal, Via: domain.ViaClock}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the rule or the prompt template")
}

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

// spec 是一次拉起的全部参数：来自规则动作、提示词模板和 Web 设置，没有任何一项来自事件内容。
// spec 是规则动作的参数。工具档位不在这里：一律取所属 Agent 权限卡上的值（§14.5），规则与模板里的 access 已取消。
// executor 是规则动作里写明的执行者；没写时按 事项 > 安排 > 规则 > 分工 选（executors.Pick）。
type spec struct {
	runner, cwd, executor string
	prompt                packs.Prompt
}

func (s *Service) parse(c rules.Call) (spec, error) {
	pack, _, _ := strings.Cut(c.Rule, "/")
	tmpl := str(c.Action, "prompt")
	pk, ok := s.o.Packs.Get(pack)
	if !ok {
		return spec{}, invalid("pack " + pack + " is not loaded")
	}
	pr, ok := pk.Prompts[tmpl]
	if !ok {
		return spec{}, invalid("prompt " + pack + "/" + tmpl + " does not exist")
	}
	sp := spec{runner: str(c.Action, "runner"), cwd: str(c.Action, "cwd"), executor: str(c.Action, "executor"), prompt: pr}
	switch {
	case sp.runner == "task" && pr.Meta.Agent != "task":
		return sp, invalid("runner task needs a prompt with agent: task, got " + pack + "/" + tmpl)
	case sp.runner == "main_session" && pr.Meta.RunAs != "main_session":
		return sp, invalid("runner main_session needs a prompt with run_as: main_session, got " + pack + "/" + tmpl)
	case sp.runner != "task" && sp.runner != "main_session":
		return sp, invalid("start_background_run runner must be task or main_session")
	}
	if sp.cwd == "" {
		sp.cwd = pr.Meta.Cwd
	}
	return sp, nil
}

// facts 是拉起前一次性读出的账本事实。
type facts struct {
	target   executors.Target // 选中的执行者及其声明（Reason 非空表示拉不起）
	pv       int
	pol      policy.Policy
	mode     string
	item     domain.Item
	busy     bool
	project  *domain.Project
	executor domain.ExecutorRef // runner=task 的执行者在名录里的登记（名单按它判定）
	depth    int                // 本次拉起的链路深度：触发事件的深度加一（规则拉起新运行，§14.9）
}

func (s *Service) read(ctx context.Context, c rules.Call, sp spec) (f facts, err error) {
	err = s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if f.pv, f.pol, err = policy.Current(tx); err != nil {
			return err
		}
		sts, err := rules.List(tx)
		if err != nil {
			return err
		}
		for _, st := range sts {
			if st.Key == c.Rule {
				f.mode = st.Mode
			}
		}
		if f.item, err = items.Get(tx, c.Item.ID); err != nil {
			return err
		}
		if f.busy, err = InFlight(tx, f.item.ID); err != nil {
			return err
		}
		if f.item.Project != "" {
			p, err := projects.Get(tx, f.item.Project)
			if err != nil {
				return err
			}
			f.project = &p
		}
		sel := executors.Selection{Item: f.item.PreferredExecutor, Rule: c.Rule, Runner: sp.runner}
		if c.Instance != nil {
			var params struct {
				Executor string `json:"executor"`
			}
			if err := json.Unmarshal(c.Instance.Params, &params); err != nil {
				return err
			}
			sel.Schedule = params.Executor
		}
		id, source := sp.executor, executors.SourceExplicit
		if id == "" {
			id, source = executors.Pick(f.pol, sel)
		}
		if f.executor, err = executors.Ref(tx, id); err != nil {
			return err
		}
		// 规则的运行用规则自己的提示词模板、要用 APA 主机上的 apa 回执，所以执行者要在 APA 主机上（跨机只经委派即开工，§13.6）。
		f.target, err = executors.Resolve(tx, f.pol, executors.Want{Executor: id, Source: source, Runner: sp.runner, Host: s.o.Host})
		return err
	})
	return f, err
}

// InFlight：事项自己或由它启动的运行目标（task 运行者的子事项）有排队或运行中的 Run（排队中的算在途，§7.7）。
// 拉起前的"同一事项只有一个运行"与 `apa context` 的在途运行提示用同一口径。
func InFlight(tx *store.Tx, item string) (bool, error) {
	if b, err := proc.InFlight(tx, item); err != nil || b {
		return b, err
	}
	r, err := tx.Query(`SELECT target FROM background_run WHERE item = ?`, item)
	if err != nil {
		return false, err
	}
	var targets []string
	for r.Next() {
		var t string
		if err := r.Scan(&t); err != nil {
			r.Close()
			return false, err
		}
		targets = append(targets, t)
	}
	if err := r.Close(); err != nil {
		return false, err
	}
	for _, t := range targets {
		if b, err := proc.InFlight(tx, t); err != nil || b {
			return b, err
		}
	}
	return false, nil
}

// Handler 返回 start_background_run 动作的处理器。
func (s *Service) Handler() rules.Handler { return s.start }

func (s *Service) start(ctx context.Context, c rules.Call) error {
	if c.Item == nil {
		return invalid("start_background_run needs a triggering item, but this rule has none")
	}
	sp, err := s.parse(c)
	if err != nil {
		return err
	}
	f, err := s.read(ctx, c, sp)
	if err != nil {
		return err
	}
	f.depth = chain.Next(c.Depth)
	if f.busy {
		return s.audit(ctx, c, f, EvSkipped, f.item.ID, domain.T("该事项已有在途运行，不重复拉起", "the item already has a run in flight; not launching another"), nil)
	}
	if limit := f.pol.Limits.Chain(s.o.MaxChainDepth); f.depth > limit { // 与命令管线同一口径：超过阈值只记录不派发，健康类投递由 kernel/health 据该事件统一产出
		return chain.Record(ctx, s.o.Store, s.o.Now(), c.Rule, f.item.ID, f.depth, limit)
	}
	t := f.target
	var ms executors.MainSession
	if m := t.Record.Declaration.MainSession; m != nil {
		ms = *m
	}
	workDir, noCheckout := projects.WorkDir(sp.cwd, f.project, "", s.o.Host)
	var how launchChoice
	if sp.runner == "main_session" {
		how = launchOf(f.pol, c.Rule, t.Key, &ms)
	}
	wakes := how.launch == policy.LaunchWake
	var reason string
	switch {
	case f.mode != rules.ModeAuto:
		reason = domain.T("规则已不是 auto", "the rule is no longer auto")
	case t.Reason != "":
		reason = t.Reason
	case wakes && s.o.Wake == nil:
		reason = domain.T("选了在对话里接着做（唤醒 "+t.Name()+"），但内核没有接入唤醒", "continuing in a conversation was chosen (wake "+t.Name()+"), but the kernel has no wake connected")
	case sp.runner == "task" && (f.project != nil && !f.project.ExecutorAllowed(f.executor, s.o.Owner)):
		reason = domain.T("执行者 "+t.Entry.ID+" 不在项目允许的执行者名单内", "executor "+t.Entry.ID+" is not in the project's allowed executors")
	case noCheckout != "":
		reason = noCheckout
	}
	if reason != "" {
		return s.refuse(ctx, c, f, reason)
	}
	target := f.item.ID
	if sp.runner == "task" { // 内核先把子事项委派给执行者，运行目标是它（§13.6）
		if target, err = s.createChild(c, f.item, t.Entry.ID); err != nil {
			return err
		}
	}
	return s.launch(ctx, c, f, sp, how, target, workDir)
}

// 拉起方式来自哪一级（§13.6），写进 background.launched 的载荷供处理经过与 `apa why` 展示。
const (
	FromRule        = "rule"        // 规则上的覆盖
	FromAgent       = "agent"       // 该 Agent 的设置
	FromDeclaration = "declaration" // 旧声明 launch: wake 留下的初始值
	FromDefault     = "default"     // 都没有，无头运行
)

// launchChoice 是 main_session 这次的拉起方式；fallback 为真表示选了唤醒但声明不支持，改按无头运行。task 运行者为零值。
type launchChoice struct {
	launch, from string
	fallback     bool
}

// launchOf：规则覆盖 ?? Agent 设置 ?? 声明初始值 ?? 无头（§13.6）。选了唤醒而声明不支持时不拒绝，按无头运行并留下原因。
func launchOf(pol policy.Policy, rule, harness string, ms *executors.MainSession) launchChoice {
	ch := launchChoice{launch: policy.LaunchHeadless, from: FromDefault}
	switch {
	case pol.MainSessionLaunch.ByRule[rule] != "":
		ch = launchChoice{launch: pol.MainSessionLaunch.ByRule[rule], from: FromRule}
	case pol.MainSessionLaunch.ByHarness[harness] != "":
		ch = launchChoice{launch: pol.MainSessionLaunch.ByHarness[harness], from: FromAgent}
	case ms.Initial() != "":
		ch = launchChoice{launch: ms.Initial(), from: FromDeclaration}
	}
	if ch.launch == policy.LaunchWake && !ms.CanWake() {
		ch.launch, ch.fallback = policy.LaunchHeadless, true
	}
	return ch
}

// createChild 经 delegate.create 建委派子事项（与 `apa delegate` 同一路径：项目名单校验、父事项转 waiting），
// 运行者因此能按委派回执写回它。运行用规则的提示词模板，拉起与委派即开工同一套拼装（executors.Target.Build）。
func (s *Service) createChild(c rules.Call, parent domain.Item, executor string) (string, error) {
	res, err := c.Do("delegate.create", map[string]any{"parent": parent.ID, "assignee": executor,
		"reason": "rule " + c.Rule + ": background task runner"})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Value, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("background: delegate.create returned no id: %v", err)
	}
	return out.ID, nil
}

func newRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}

func expand(in []string, pairs ...string) []string {
	r := strings.NewReplacer(pairs...)
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = r.Replace(a)
	}
	return out
}

// renderPrompt 只代入内核给出的 id 与目录（C.7 的固定占位符），事件内容无从进入。
func renderPrompt(body, item, run, project string) string {
	pairs := []string{}
	for k, v := range map[string]string{"item_id": item, "run_id": run, "project_id": project} {
		pairs = append(pairs, "{"+k+"}", v, "{ "+k+" }", v)
	}
	return strings.NewReplacer(pairs...).Replace(body)
}

// launch 拉起运行（目标 target：main_session 是事项本身，task 是委派子事项）：唤醒时写外部运行交唤醒模块，
// 否则按执行者的声明拼命令（executors.Target.Build，与所有后台运行同一套）。
func (s *Service) launch(ctx context.Context, c rules.Call, f facts, sp spec, how launchChoice, target, workDir string) error {
	t := f.target
	runID, err := newRunID()
	if err != nil {
		return err
	}
	basis := &domain.Basis{PolicyVersion: f.pv, RuleID: c.Rule}
	run := domain.Run{ID: runID, Category: domain.RunBackground, Runner: sp.runner, Launch: "headless", Target: target,
		Harness: t.Program(), Access: t.Access, Basis: basis, ChainDepth: f.depth, TimeoutSec: int(f.pol.BackgroundRunTimeout() / time.Second)}
	runDir := filepath.Join(s.o.RunsDir, runID)
	prompt := renderPrompt(sp.prompt.Body, target, runID, f.item.Project)
	built, err := t.Build(f.pol, executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt})
	if err != nil {
		return err
	}
	run.AgentSnapshot = &built.Snapshot
	if how.launch == policy.LaunchWake { // 进程在真实主会话所在处：不写运行目录与命令，网关插件领取唤醒投递后开回合（§13.6）
		run.Launch = wake.LaunchWake
		return s.enqueue(ctx, c, f, how, proc.Request{Run: run, External: true}, func(tx *store.Tx) error {
			_, err := s.o.Wake.Open(tx, runID)
			return err
		})
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runDir, "prompt.md"), []byte(prompt), 0o600); err != nil {
		return err
	}
	dir := runDir
	if workDir != "" {
		dir = workDir
	}
	run.SessionID = built.SessionID
	return s.enqueue(ctx, c, f, how, proc.Request{Run: run, Spec: proc.Spec{Command: built.Command, Dir: dir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Steer: built.Steer, Inspect: built.Inspect, Exits: built.Exits}}, nil)
}

// enqueue 在一个事务里写 Run、运行关联与 launched 审计记录（与 also 一起提交），再交调度器。
func (s *Service) enqueue(ctx context.Context, c rules.Call, f facts, how launchChoice, req proc.Request, also func(*store.Tx) error) error {
	run := req.Run
	err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if err := executors.CheckRun(tx, run); err != nil {
			return err
		}
		if _, err := proc.Enqueue(tx, req, s.o.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO background_run (run_id, item, target) VALUES (?, ?, ?)`, run.ID, f.item.ID, run.Target); err != nil {
			return err
		}
		if also != nil {
			if err := also(tx); err != nil {
				return err
			}
		}
		p := map[string]any{"agent": run.AgentSnapshot, "run_id": run.ID, "rule": c.Rule, "runner": run.Runner, "launch": run.Launch,
			"harness": run.Harness, "access": run.Access, "target": run.Target}
		if c.Instance != nil { // 定时安排拉起的：正在跑与运行轨迹据它写"定时"（§15.3）
			p["instance"] = c.Instance.ID
		}
		reason := "rule " + c.Rule + ": background run"
		if how.from != "" {
			p["launch_from"] = how.from
			reason += ", launch " + run.Launch + " from " + how.from + " setting"
		}
		if how.fallback {
			p["launch_fallback"] = true
			reason += " (wake was chosen but the declaration has no wake support, ran headless)"
		}
		body, _ := json.Marshal(p)
		_, err := eventlog.Append(tx, domain.Event{Type: EvLaunched, Object: f.item.ID, Actor: ruleActor(c.Rule), Basis: run.Basis,
			Reason: reason, Payload: body, ChainDepth: f.depth, At: s.o.Now()})
		return err
	})
	if err != nil {
		var de *domain.Error
		if errors.As(err, &de) && de.Code == domain.CodeConflict { // 并发下别处刚入队：按在途跳过
			return s.audit(ctx, c, f, EvSkipped, f.item.ID, domain.T("该事项已有在途运行，不重复拉起", "the item already has a run in flight; not launching another"), nil)
		}
		return err
	}
	return s.o.Queue.Dispatch(ctx)
}

func ruleActor(rule string) domain.Actor {
	return domain.Actor{Type: domain.ActorAgent, Principal: "rule:" + rule, Via: domain.ViaRule}
}

// audit 追加一条带策略版本和规则 id 的审计记录。
func (s *Service) audit(ctx context.Context, c rules.Call, f facts, typ, object, reason string, extra map[string]any) error {
	p := map[string]any{"rule": c.Rule, "reason": reason}
	for k, v := range extra {
		p[k] = v
	}
	body, _ := json.Marshal(p)
	return s.o.Store.Update(ctx, func(tx *store.Tx) error {
		_, err := eventlog.Append(tx, domain.Event{Type: typ, Object: object, Actor: ruleActor(c.Rule),
			Basis: &domain.Basis{PolicyVersion: f.pv, RuleID: c.Rule}, Reason: reason, Payload: body,
			ChainDepth: f.depth, At: s.o.Now()})
		return err
	})
}

// refuse 记拒绝记录，交回带类别码的错误：没拉起是故障不是问题，事项阶段不变、不挂问题，由规则引擎记告警，
// 诊断页据它给出这件事与下一步（§6.14 第 20 条、§8.3、§13.6）。规则自己建的事项由规则引擎收掉。
func (s *Service) refuse(ctx context.Context, c rules.Call, f facts, reason string) error {
	if err := s.audit(ctx, c, f, EvRefused, f.item.ID, reason, nil); err != nil {
		return err
	}
	return &domain.NotStarted{Code: domain.NoticeBackgroundRefused, Detail: reason, Item: f.item.ID}
}

func askFor(code domain.AskCode, reason string) map[string]any {
	return map[string]any{"question": domain.T("后台运行未完成：", "Background run did not finish: ") + reason, "code": code, "params": map[string]string{"detail": reason}, "options": domain.HandleOrDrop()}
}

func (s *Service) fail(runID string, err error) {
	if s.o.OnError != nil {
		s.o.OnError(runID, err)
	}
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

// Settle 在运行结束后收尾（供 proc.Options.OnResult 调用；非后台运行忽略）。
// 运行故障（失败、超时、重启时中断）是事件不是问题：记 run.finished（带故障类别码）并进健康视图，不重试也不转 needs_input，事项阶段不变（§6.14 第 20 条）。
// “跑完了却没交回”（运行结束时目标事项仍是 open）才转 needs_input；运行者自己提了问题则保留它的问题。
func (s *Service) Settle(ctx context.Context, res proc.Result) {
	run := res.Run
	if run.Category != domain.RunBackground {
		return
	}
	if err := s.settle(ctx, res); err != nil {
		s.fail(run.ID, err)
	}
}

func (s *Service) settle(ctx context.Context, res proc.Result) error {
	run := res.Run
	var (
		it       domain.Item
		started  bool // 委派即开工的运行（有委派记录）
		reported bool // 运行窗口里有过回执（不看是谁写的）
		resulted bool // 这次运行期间有过"完成"或"卡住"的回执
		progress bool // 这次运行期间交过"进展"回执：事项保持 open 是它自己的选择，不是没交回
		hl       executors.Headless
		capHL    executors.Headless // only for settleFault; non-delegation runs keep hl empty so session extraction is unchanged
	)
	read := func(tx *store.Tx) (err error) {
		reported, resulted, progress = false, false, false
		if it, err = items.Get(tx, run.Target); err != nil {
			return err
		}
		if capHL, _, err = executors.RunHeadless(tx, run); err != nil {
			return err
		}
		if _, started, err = delegation.ByRun(tx, run.ID); err != nil || !started {
			return err
		}
		reps, err := delegation.Reports(tx, it.ID)
		for _, r := range reps {
			mine := r.Actor.Run == run.ID || run.StartedAt != nil && !r.At.Before(*run.StartedAt) // 运行窗口里的回执，不看是谁写的
			// A synthetic blocked report written earlier by unreported() (before reattach) must not
			// suppress collecting the real stdout report when the reattached run finishes, but it
			// still counts toward resulted so a second non-reporting failure does not re-issue
			// unreported() with the same idempotency key.
			synthetic := r.Actor.Principal == systemPrincipal && r.Outcome == delegation.OutcomeBlocked
			reported = reported || (mine && !synthetic)
			progress = progress || (mine && r.Outcome == delegation.OutcomeProgress)
			resulted = resulted || (mine && (r.Outcome == delegation.OutcomeDone || r.Outcome == delegation.OutcomeBlocked))
		}
		if err == nil {
			hl = capHL
		}
		return err
	}
	if err := s.o.Store.View(ctx, read); err != nil {
		return err
	}
	if res.Replayed { // handed back again after a restart: the steps before run.finished are guarded by the item's state and reports
		var done bool
		if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
			done, err = eventlog.RunRecorded(tx, it.ID, domain.EvRunFinished, run.ID)
			return err
		}); err != nil {
			return err
		}
		if done && run.State == domain.RunInterrupted {
			return s.interruptedNote(ctx, run, it) // once per run (its idempotency key)
		}
		if done {
			return nil
		}
	}
	// 回报的兜底：运行窗口里没有回执（执行者不在本机、没有钥匙）时，按回报结构从 stdout 取一次（§13.6）。
	if started && run.State == domain.RunSucceeded && !reported && (it.Phase == domain.PhaseOpen || it.Phase == domain.PhaseWaiting) {
		if r, ok := fallbackReport(res.Stdout); ok {
			if err := s.fallback(ctx, run, it.ID, r); err != nil {
				s.fail(run.ID, err)
			} else {
				if err := s.o.Store.View(ctx, read); err != nil {
					return err
				}
			}
		}
	}
	// A cross-host flow turn or one whose declaration reports on stdout hands its turn result back on stdout (§7.3, §11.5).
	stdoutReport := run.AgentSnapshot != nil && run.AgentSnapshot.Report == executors.ReportStdout
	turnFailure := ""
	if it.Kind == domain.KindFlowTurn && run.AgentSnapshot != nil && (run.Remote || stdoutReport) && run.State == domain.RunSucceeded && it.Phase == domain.PhaseOpen {
		if turnFailure = s.turnResult(ctx, run, res); turnFailure == "" {
			if err := s.o.Store.View(ctx, read); err != nil {
				return err
			}
		} else if stdoutReport {
			run.Fault = &domain.Fault{Code: domain.FaultNoResult}
		}
	}
	failure := ""
	faulted := run.State != domain.RunSucceeded
	switch {
	case faulted:
		failure = domain.T("运行"+string(run.State)+"：", "run "+string(run.State)+": ") + res.Reason
	case turnFailure != "":
		failure = turnFailure
	case it.Phase == domain.PhaseOpen && !progress:
		failure = domain.T("运行结束，事项仍是 open，没有回执", "the run ended, the item is still open, and there is no report")
	}
	switch {
	case run.State == domain.RunStopped: // 有人停下的：事项不动、不代记回执；发起方只收到停止那一条通知（run.stopped，§13.6）
	case run.State == domain.RunInterrupted: // 被中断：事项不动、不代记"卡住"回执；讨论里的说明在委派记录结束后记（下面），发起方经 run.finished 只收到一条（§13.6）
	case started: // 委派即开工：结局只经委派结果通知告诉发起方（delegation.Started），不另问本人
		if failure != "" && !resulted && (it.Phase == domain.PhaseOpen || it.Phase == domain.PhaseWaiting) {
			if err := s.unreported(ctx, run, it.ID, failure); err != nil {
				return err
			}
		}
	// 运行故障是事件不是问题：记 run.finished（带类别码）并进健康视图，事项阶段不变；跑完了却没交回才问本人（§6.14 第 20 条）。
	case it.Kind == domain.KindFlowTurn: // a flow turn's ending is the flow engine's signal (run.finished below); the turn keeps its phase (§7.3)
	case failure != "" && !faulted && it.Phase != domain.PhaseNeedsInput && !it.Phase.Terminal(): // 运行者自己提了问题就保留它的问题
		if err := s.needsInput(ctx, it.ID, failure); err != nil {
			return err
		}
	}
	sid := sessionOf(res.Stdout)
	if sid == "" {
		sid = executors.ExtractSession(hl.Session.Extract, res.Stdout)
	}
	fault := settleFault(run, capHL, res.Stdout, res.Stderr, s.o.Now())
	if err := s.record(ctx, run, it.ID, sid, failure, fault, started && len(hl.Resume) > 0); err != nil {
		return err
	}
	if run.State == domain.RunInterrupted {
		return s.interruptedNote(ctx, run, it)
	}
	return nil
}

// interruptedNote 在事项讨论里以内核身份记一条"运行被中断"：委派子事项记在所属事项的讨论里（由 @ 建出的回复发起那条发言），
// 其余记在事项自己的讨论里；所属事项已结束时记在子事项上。同一次运行只记一次（幂等键带运行 id）。
// 设置了 rerun_interrupted 时，委派子事项的这条说明同时 @ 原来的执行者（delegate.mention），即重跑一次；
// 被中断的这次本身是自动重跑出来的（发起它的发言是内核记的）就不再重跑，留给本人。
func (s *Service) interruptedNote(ctx context.Context, run domain.Run, it domain.Item) error {
	where, reply, rerun := it.ID, "", false
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		parent, ok, err := items.ParentOf(tx, it.ID)
		if err != nil || !ok || it.Kind != domain.KindDelegation {
			return err
		}
		p, err := items.Get(tx, parent)
		if err != nil || p.Phase.Terminal() {
			return err
		}
		where, rerun = parent, s.o.RerunInterrupted && it.Assignee != "" && it.Assignee != s.o.Owner
		if it.Origin == nil || it.Origin.Source != delegation.OriginMention {
			return nil
		}
		reply = it.Origin.Ref
		ps, err := items.Progress(tx, parent)
		for _, pr := range ps {
			if pr.ID == reply && pr.Actor == systemPrincipal { // 自动重跑出来的
				rerun = false
			}
		}
		return err
	}); err != nil {
		return err
	}
	why := domain.T("执行者的进程没了（主机或 APA 重启，或执行者那边的会话已关闭）", "the executor's process is gone (the host or APA restarted, or the executor's session closed)")
	if f := faultOf(run); f != nil && f.Code == domain.FaultUnreachable {
		why = domain.T("执行者那边一直连不上，重试已用完", "the executor stayed unreachable and the retries are used up")
	}
	text := domain.T("「"+it.Title+"」的运行 "+run.ID+" 被中断："+why+"。事项保持原样，可在讨论里再 @ 执行者重跑、改派，或放弃；已做的部分以执行者那边为准。",
		"Run "+run.ID+" of “"+it.Title+"” was interrupted: "+why+". The item is unchanged; @ the executor in the discussion to rerun, reassign, or drop it; what was already done is as the executor left it.")
	in := map[string]any{"id": where, "text": text}
	if reply != "" {
		in["reply_to"] = reply
	}
	cmd := "item.progress"
	if rerun {
		cmd, in["mentions"] = "delegate.mention", []string{it.Assignee}
		in["text"] = domain.T("「"+it.Title+"」的运行 "+run.ID+" 被中断："+why+"。按设置自动重跑一次（@"+it.Assignee+"）；原来那件保持原样，已做的部分以执行者那边为准。",
			"Run "+run.ID+" of “"+it.Title+"” was interrupted: "+why+". Rerunning once automatically as configured (@"+it.Assignee+"); the original is unchanged, and what was already done is as the executor left it.")
	}
	b, _ := json.Marshal(in)
	a := system
	a.OnBehalfOf = s.o.Owner
	if !rerun { // @ 时不带运行：带上会被认成这次运行的执行者自己 @ 自己
		a.Run = run.ID
	}
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: command.Trusted{Actor: a, Level: authz.LevelDelegate}, Command: cmd,
		Input: b, Owner: s.o.Owner, IdemKey: "background:interrupted:" + run.ID})
	return err
}

// fallback 以内核身份把 stdout 里的回报结构写成回执：没有证据时摘要就是完成依据（§6.14 第 3 条），内核不替执行者补证据。
func (s *Service) fallback(ctx context.Context, run domain.Run, item string, r map[string]string) error {
	ev := map[string]string{}
	for _, k := range []string{"pr", "commit", "branch", "link", "file"} {
		if r[k] != "" {
			ev[k] = r[k]
		}
	}
	b, _ := json.Marshal(map[string]any{"id": item, "outcome": r["outcome"], "summary": r["summary"], "evidence": ev,
		"reason": "run " + run.ID + " returned its report on stdout"})
	a := system
	a.OnBehalfOf, a.Run = s.o.Owner, run.ID
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: command.Trusted{Actor: a, Level: authz.LevelDelegate}, Command: "delegate.report",
		Input: b, Owner: s.o.Owner, IdemKey: "background:fallback:" + run.ID})
	return err
}

// turnResult reports the turn result a cross-host or stdout-reporting flow turn returned on stdout
// (executors.OutputObject with conclusion and summary), in the kernel's identity with the run's id, through
// flow.report: the turn result contract is checked there as for any turn. It returns why nothing was reported (no
// result in the output, or one the kernel refused).
func (s *Service) turnResult(ctx context.Context, run domain.Run, res proc.Result) string {
	raw, missing := executors.OutputObject(res, s.o.RunsDir, "conclusion", "summary")
	if missing != "" {
		return missing
	}
	b, _ := json.Marshal(map[string]any{"id": run.Target, "result": raw, "reason": "turn run " + run.ID + " returned its result on stdout"})
	a := system
	a.OnBehalfOf, a.Run = s.o.Owner, run.ID
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: command.Trusted{Actor: a, Level: authz.LevelDelegate}, Command: "flow.report",
		Input: b, Owner: s.o.Owner, IdemKey: "background:turn-result:" + run.ID})
	var de *domain.Error
	if errors.As(err, &de) {
		return domain.T("内核拒收了回合的结果（", "the kernel refused the turn result (") + de.Error() + domain.T("）", ")")
	}
	if err != nil {
		s.fail(run.ID, err)
		return domain.T("回合的结果没写进账本：", "the turn result was not written: ") + err.Error()
	}
	return ""
}

// unreported 以内核身份给没交回结果的委派运行记一条"卡住"回执：发起方经委派结果通知只收到这一条（§7.4）。
func (s *Service) unreported(ctx context.Context, run domain.Run, item, failure string) error {
	b, _ := json.Marshal(map[string]any{"id": item, "outcome": delegation.OutcomeBlocked, "summary": failure,
		"reason": "run " + run.ID + " ended without a result"})
	a := system
	a.OnBehalfOf, a.Run = s.o.Owner, run.ID
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: command.Trusted{Actor: a, Level: authz.LevelDelegate}, Command: "delegate.report",
		Input: b, Owner: s.o.Owner, IdemKey: "background:unreported:" + run.ID})
	return err
}

func (s *Service) needsInput(ctx context.Context, itemID, reason string) error {
	for _, step := range []struct {
		cmd string
		in  map[string]any
	}{
		{"item.update", map[string]any{"id": itemID, "ask": askFor(domain.AskBackgroundIncomplete, reason), "reason": "background run failed"}},
		{"item.transition", map[string]any{"id": itemID, "to": domain.PhaseNeedsInput, "reason": "background run: " + reason}},
	} {
		b, _ := json.Marshal(step.in)
		a := system
		a.OnBehalfOf = s.o.Owner
		_, err := s.o.Exec.Do(ctx, command.Request{Identity: command.Trusted{Actor: a, Level: authz.LevelDelegate},
			Command: step.cmd, Input: b, Owner: s.o.Owner})
		if err != nil {
			return err
		}
	}
	return nil
}

// record 记会话 id（续接用），并追加一条 actor=agent 的 Event。
// faultOf 取运行故障的类别码；恢复时落账的运行由调用方给出终态，这里补算。
func faultOf(r domain.Run) *domain.Fault {
	if r.Fault != nil {
		return r.Fault
	}
	return proc.FaultOf(r.State, r.ExitCode, "", r.TimeoutSec)
}

// settleFault classifies a settled background run's fault: when exit_codes.capacity (and optional exit_output.capacity)
// matches a non-zero exit, it records FaultCapacity (with optional retry_after from headless.capacity_reset) in place of
// exit_nonzero without changing kernel/outcall/proc (§7.3 G5).
func settleFault(run domain.Run, hl executors.Headless, stdout, stderr []byte, now time.Time) *domain.Fault {
	f := faultOf(run)
	if f != nil && f.Code == domain.FaultExitNonzero && run.ExitCode != nil &&
		!hl.Means(executors.ExitSessionMissing, *run.ExitCode, stdout, stderr) &&
		hl.Means(executors.ExitCapacity, *run.ExitCode, stdout, stderr) {
		out := &domain.Fault{Code: domain.FaultCapacity}
		if until, ok := hl.RetryAfter(stdout, stderr, now); ok {
			out.Params = map[string]string{"retry_after": until.UTC().Format(time.RFC3339)}
		}
		return out
	}
	return f
}

func (s *Service) record(ctx context.Context, run domain.Run, itemID, sessionID, failure string, fault *domain.Fault, resumable bool) error {
	if sessionID == "" {
		sessionID = run.SessionID
	}
	state := "succeeded"
	if failure != "" {
		state = "failed"
	}
	if run.State == domain.RunTimeout || run.State == domain.RunStopped || run.State == domain.RunInterrupted { // 超时、停止与中断是独立终态，写进载荷；推送与健康视图按它说“到点停止”“已停止”“被中断”而不是“失败”（§15.2）
		state = string(run.State)
	}
	body, err := json.Marshal(map[string]any{"run_id": run.ID, "category": "background", "runner": run.Runner, "state": state,
		"session_id": sessionID, "error": failure, "recorded": failure == "", "fault": fault})
	if err != nil {
		return err
	}
	return s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE background_run SET session_id = ? WHERE run_id = ?`, sessionID, run.ID); err != nil {
			return err
		}
		if err := proc.SetSession(tx, run.ID, sessionID); err != nil {
			return err
		}
		depth, err := items.ChainDepth(tx, itemID) // 沿用事项当前深度：运行者的写入已在运行深度上加一，结束记录不能把它拉回去
		if err != nil {
			return err
		}
		actor := domain.Actor{Type: domain.ActorAgent, Principal: "agent:background", Via: domain.ViaClock, Run: run.ID, Harness: run.Harness}
		if err := delegation.FinishRun(tx, run.ID, sessionID, resumable, s.o.Now(), actor, depth); err != nil {
			return err
		}
		_, err = eventlog.Append(tx, domain.Event{Type: domain.EvRunFinished, Object: itemID,
			Actor:  domain.Actor{Type: domain.ActorAgent, Principal: "agent:background", Via: domain.ViaClock, Run: run.ID, Harness: run.Harness},
			Reason: "background " + state, Payload: body, ChainDepth: depth, Basis: run.Basis, At: s.o.Now()})
		return err
	})
}

// SessionOf 返回某事项最近一次后台运行记下的会话 id（触发事项或目标事项均可）；没有则 ok 为假。
func SessionOf(tx *store.Tx, itemID string) (sessionID string, ok bool, err error) {
	r, err := tx.Query(`SELECT session_id FROM background_run WHERE (item = ? OR target = ?) AND session_id != '' ORDER BY rowid DESC LIMIT 1`, itemID, itemID)
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	if !r.Next() {
		return "", false, r.Err()
	}
	if err := r.Scan(&sessionID); err != nil {
		return "", false, err
	}
	return sessionID, true, nil
}

// Link 是某事项最近一次后台运行的关联：哪次运行、由哪个事项触发、会话 id（续接模块读它，§13.6）。
type Link struct{ RunID, Item, SessionID string }

// LastLink 返回某事项（触发事项或目标事项均可）最近一次后台运行的关联；没有则 ok 为假。
func LastLink(tx *store.Tx, itemID string) (l Link, ok bool, err error) {
	r, err := tx.Query(`SELECT run_id, item, session_id FROM background_run WHERE item = ? OR target = ? ORDER BY rowid DESC LIMIT 1`, itemID, itemID)
	if err != nil {
		return Link{}, false, err
	}
	defer r.Close()
	if !r.Next() {
		return Link{}, false, r.Err()
	}
	if err := r.Scan(&l.RunID, &l.Item, &l.SessionID); err != nil {
		return Link{}, false, err
	}
	return l, true, nil
}

// RunSessions maps each background run that recorded a harness session to that session (the backfill of §16.5).
func RunSessions(tx *store.Tx) (map[string]string, error) {
	return runSessions(tx, `SELECT run_id, session_id FROM background_run WHERE session_id <> ''`)
}

func runSessions(tx *store.Tx, q string) (map[string]string, error) {
	r, err := tx.Query(q)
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
