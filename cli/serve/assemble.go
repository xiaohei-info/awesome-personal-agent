package serve

import (
	"context"
	"encoding/json"
	"errors"
	srcdecl "github.com/xiaohei-info/awesome-personal-agent/sources"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apiagentsmd "github.com/xiaohei-info/awesome-personal-agent/api/agentsmd"
	apichannel "github.com/xiaohei-info/awesome-personal-agent/api/channel"
	apiconnections "github.com/xiaohei-info/awesome-personal-agent/api/connections"
	apicontext "github.com/xiaohei-info/awesome-personal-agent/api/context"
	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apidecisions "github.com/xiaohei-info/awesome-personal-agent/api/decisions"
	apidelegation "github.com/xiaohei-info/awesome-personal-agent/api/delegation"
	apideliveries "github.com/xiaohei-info/awesome-personal-agent/api/deliveries"
	apievents "github.com/xiaohei-info/awesome-personal-agent/api/events"
	apiflows "github.com/xiaohei-info/awesome-personal-agent/api/flows"
	apifollowmsg "github.com/xiaohei-info/awesome-personal-agent/api/followmsg"
	apihealth "github.com/xiaohei-info/awesome-personal-agent/api/health"
	apiingest "github.com/xiaohei-info/awesome-personal-agent/api/ingest"
	apiitems "github.com/xiaohei-info/awesome-personal-agent/api/items"
	apijudgments "github.com/xiaohei-info/awesome-personal-agent/api/judgments"
	apimaterials "github.com/xiaohei-info/awesome-personal-agent/api/materials"
	apipacks "github.com/xiaohei-info/awesome-personal-agent/api/packs"
	apiprojects "github.com/xiaohei-info/awesome-personal-agent/api/projects"
	apiruns "github.com/xiaohei-info/awesome-personal-agent/api/runs"
	apisearch "github.com/xiaohei-info/awesome-personal-agent/api/search"
	"github.com/xiaohei-info/awesome-personal-agent/api/settings/credentials"
	apiexec "github.com/xiaohei-info/awesome-personal-agent/api/settings/exec"
	apioutbound "github.com/xiaohei-info/awesome-personal-agent/api/settings/outbound"
	apipolicy "github.com/xiaohei-info/awesome-personal-agent/api/settings/policy"
	apipurge "github.com/xiaohei-info/awesome-personal-agent/api/settings/purge"
	apiretention "github.com/xiaohei-info/awesome-personal-agent/api/settings/retention"
	apisources "github.com/xiaohei-info/awesome-personal-agent/api/sources"
	apiusage "github.com/xiaohei-info/awesome-personal-agent/api/usage"
	apiversion "github.com/xiaohei-info/awesome-personal-agent/api/version"
	apiwhy "github.com/xiaohei-info/awesome-personal-agent/api/why"
	"github.com/xiaohei-info/awesome-personal-agent/connectors/bark"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct/rulejudge"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/task"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	kchannel "github.com/xiaohei-info/awesome-personal-agent/kernel/channel"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	kconnections "github.com/xiaohei-info/awesome-personal-agent/kernel/connections"
	kdecisions "github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	kdoctor "github.com/xiaohei-info/awesome-personal-agent/kernel/doctor"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	khealth "github.com/xiaohei-info/awesome-personal-agent/kernel/health"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/hosted"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/judgment/spotcheck"
	kmaterials "github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/metrics"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/conn"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	kpolicy "github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/followup"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/guideline"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/stale"
	kprojects "github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	kpurge "github.com/xiaohei-info/awesome-personal-agent/kernel/purge"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/resume"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/retention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/secrets"
	sregistry "github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	kusage "github.com/xiaohei-info/awesome-personal-agent/kernel/usage"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/wake"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/webhook"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
	"github.com/xiaohei-info/awesome-personal-agent/web"
)

const (
	clockInterval = time.Second
	// packReloadInterval 是能力包热加载的检查间隔（§7.7），由时钟循环驱动；内容没变时只读文件算 hash，不写账本。
	packReloadInterval = 5 * time.Second
	// maintainInterval 是后台补做的间隔：重试判断失败的待跟进和未处理的入站记录、清过期 payload、补派发。
	maintainInterval = time.Minute
	owner            = "owner"
	// 每天清理运行数据的时刻（本地时间）：避开整点与半点，也避开已知的重启窗口。
	sweepHour, sweepMinute = 4, 10
)

// bundledPull 是随发行附带的拉取程序（设计 §9.1 定时拉取：GitHub、RSS/Atom、订阅的日历（ICS）、飞书群聊、本地目录监视、通用 HTTP JSON），delegate 可以登记。
// 邮件、日历适配器按 §9.7 与自定义脚本同级，只在 Web 或主机配置文件登记（§14.12）；托管型读取器不是来源，都不在其中。
// 新增 sources/*/cmd/* 程序必须在这里登记，或在 serve_test.go:notBundled 里写明不登记的理由，否则测试失败。
var bundledPull = []string{"http-json", "dir-watch", "github-source", "rss-source", "ics-source", "feishu-source"}

// sourceDecls 是仓库自带来源程序的接入声明（sources/*/source.yaml，嵌入主程序，§9.1）；不合法是构建缺陷，由 sources 的测试守住。
var sourceDecls = func() []srcdecl.Declaration {
	ds, err := srcdecl.Load()
	if err != nil {
		panic(err)
	}
	return ds
}()

// declaredName 是接入层为登记 s 声明的名字（lang 为 zh 或 en）；没有声明返回空串。
func declaredName(s domain.Source, lang string) string {
	d, ok := srcdecl.Find(sourceDecls, string(s.Type), s.Command, s.SourceKind)
	if !ok {
		return ""
	}
	return d.NameFor(s.Config, lang)
}

// ownerIDs are the owner's accounts and names on a registration, taken only from the config fields its declaration
// lists. They go into prompts; the account identity mode reports does not (ownerAccounts).
func ownerIDs(s domain.Source) []string {
	d, ok := srcdecl.Find(sourceDecls, string(s.Type), s.Command, s.SourceKind)
	if !ok {
		return nil
	}
	return d.OwnerIDs(s.Config)
}

// storedName 是登记没给名字时存下的声明名：账本里只存一种语言的名字（本人改名后也只有一种），
// 取部署语言，与通知、简报、卡片的语言一致；Web 新登记表单按界面语言预填，提交的就是本人看到的那一个。
func storedName(s domain.Source) string { return declaredName(s, domain.Lang()) }

// sourceKindNames 只用于升级补名：没有接入层声明的旧来源按 source_type 起的兜底名（§16.5）；产品名不进内核，在这里给出。
// 没列的 source_type 由内核按来源类型起名。
var sourceKindNames = map[string]string{"mail": "邮件", "calendar": "日历", "reminder": "提醒事项", "github": "GitHub"}

// builtinConnectors 是随主程序编译的连接插件（connectors/<类型>/，§3）；内核不 import 它们，由这里交给外呼调用器。
var builtinConnectors = func() []conn.Plugin { return []conn.Plugin{bark.Plugin()} }

// senderInterval 是渠道发送器领取投递的间隔。
const senderInterval = 2 * time.Second

// hostedReader 是只读读取器的 argv；托管文档与 AGENTS.md 触发共用。
var hostedReader = readerArgv()

// readerArgv 找随主程序发行的读取器（附录 D）：主程序同目录，再发布包里的 ../sources/（bin/apa 与 sources/hosted-reader 同包），
// 都没有时按名字从 PATH 找。只按 PATH 找时，只装了主程序的部署读不到 AGENTS.md 与托管文档。
func readerArgv() []string {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return []string{"hosted-reader"}
	}
	return readerNear(exe)
}

func readerNear(exe string) []string {
	dir := filepath.Dir(exe)
	for _, p := range []string{filepath.Join(dir, "hosted-reader"), filepath.Join(dir, "..", "sources", "hosted-reader")} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return []string{filepath.Clean(p)}
		}
	}
	return []string{"hosted-reader"}
}

// hostOwner 是启动流程读主机配置文件时的身份：本人在主机上写的配置，与 Web 上的本人同级（§14.12）。
// 声明文件与 `apa declare` 同一条路径进待确认，本人在 Web 确认后才生效（executors.DeclareHostFile）。
// shortcut: 来源文件（sources.json）里的脚本来源仍在启动时直接登记；来源有了待确认流程再一并改。
var hostOwner = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: owner, Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}

// kernel 是装配好的内核：assemble 只构造和登记，不写账本、不起进程，这些都在 start 与 runLoops。
type kernel struct {
	st     *store.Store
	x      *command.Executor
	layout config.Layout
	srv    *core.Server
	clk    *clock.Clock
	disp   *proc.Dispatcher
	dsr    *delegation.Reconciler // 在跟派活的对账（§6.17）
	result func(proc.Result)      // 运行终态的分派，与调度器的 OnResult 同一条路
	rn     *runner.Runner
	wh     *webhook.Service
	ret    *retention.Service
	in     *inbound.Service
	eng    *rules.Engine
	fu     *followup.Service
	stale  *stale.Service
	att    *attention.Attention
	push   *khealth.Pusher
	hn     *khealth.Notifier
	rs     *resume.Service
	packs  *kpacks.Loader
	agm    *agentsmd.Service
	agmWG  sync.WaitGroup  // 事件触发的 AGENTS.md 检测；测试收尾时等它们结束
	ids    identityFetcher // 来源 identity 模式（§9.2）
	owners ownerAccounts   // the owner's account per source from identity mode, for telling the owner's own acts apart
	wk     *wake.Service
	flow   *flow.Service
	send   *kchannel.Sender // 渠道发送器：内置渠道连接领取投递并经外呼调用器发送（§2.2）

	resumeMu  sync.Mutex
	resumeDue []string // 决策到期按默认值决定的事项：时钟事务提交后再续接

	drainDue  atomic.Bool   // 本轮时钟排了规则或跟进的待办
	drain     chan struct{} // 唤醒后台循环：待办要调模型，不能占着时钟循环
	failed    []domain.Run  // 上次进程遗留、已按失败落账的运行，由后台循环交给各模块
	policyVer int           // 时钟循环上次看到的策略版本（policyChanged）
}

func logErr(what string) func(error) {
	return func(err error) { slog.Error(what, "err", err) }
}

// assemble 构造全部内核服务、登记命令并挂载路由与 Web。apiURL 是本人打开 Web 的地址缺省值。
func assemble(st *store.Store, l config.Layout, cfg config.Config, apiURL string) (*kernel, error) {
	domain.SetLang(cfg.Language) // 部署语言：内核给人与给 Agent 的文字、内置包都按它取（§16.2）
	x := command.New(st, nil)
	x.MaxChainDepth = cfg.ChainDepthThreshold // 后台运行与续接沿用同一阈值（下方传入）
	kinds := kitems.NewKinds()
	ld := kpacks.New(kpacks.Options{Builtin: rootpacks.For(cfg.Language), DataDir: l.Packs, Kinds: kinds,
		OnReject: func(r kpacks.Rejection) {
			slog.Warn("pack rejected", "pack", r.Pack, "reason", r.Reason)
			if err := st.Update(context.Background(), func(tx *store.Tx) error { return khealth.PackRejected(tx, r) }); err != nil {
				slog.Error("pack rejection alert", "err", err)
			}
		}})
	if _, err := ld.Load(); err != nil {
		return nil, err
	}
	judge, err := direct.New(direct.Options{Store: st, Packs: ld, Classifier: &model.Client{}})
	if err != nil {
		return nil, err
	}

	// 连接（§1.5）：凭据保管库的主密钥缺失时生成新的，照常启动，旧凭据显示要重新填写（§5.5）。
	vault, created, err := secrets.Open(context.Background(), st, l.Home)
	if err != nil {
		return nil, err
	}
	if created {
		slog.Info("generated a new master key for connection credentials", "file", secrets.KeyFile)
	}
	caller, err := conn.New(conn.Options{Store: st, Vault: vault, Plugins: builtinConnectors()})
	if err != nil {
		return nil, err
	}
	conns := kconnections.New(vault, caller.Decl)
	q := delivery.New(delivery.Options{UnclaimedAfter: cfg.DeliveryUnclaimedAfter, Backoff: cfg.DeliveryBackoff, Deliverable: kconnections.Deliverable})
	base := cfg.PublicURL
	if base == "" {
		base = apiURL
	}
	// 投递里的事项链接用绝对地址：注入主会话的消息只有文字，相对路径点不开。
	att := attention.New(attention.Options{Queue: q, WebURL: func(id string) string { return strings.TrimRight(base, "/") + "/items/" + id }})
	k := &kernel{st: st, x: x, layout: l, att: att, hn: khealth.NewNotifier(att), push: khealth.NewPusher(att), packs: ld,
		send:  &kchannel.Sender{Store: st, Queue: q, Conns: conns, Call: caller, Base: base},
		drain: make(chan struct{}, 1)}

	// 跟进消息归属与入站流水线互相接线：拦截在判断之前，退回后立即唤醒入站流水线。
	fm, err := followmsg.New(followmsg.Options{Store: st, Exec: x, Owner: owner,
		Wake: func(ctx context.Context) error { return k.in.ProcessAndTick(ctx) }, OnError: logErr("follow-up message")})
	if err != nil {
		return nil, err
	}
	rejudge := inbound.DefaultRejudge
	rejudge.Window = cfg.UnjudgedRejudgeWindow
	if k.in, err = inbound.New(inbound.Options{Store: st, Exec: x, Packs: ld, Judge: judge, Owner: owner, OwnerIDs: ownerIDs, SelfIDs: k.owners.selfIDs,
		StartFlow: func(ctx context.Context, ev domain.SourceEvent, project, rule string, p kpacks.FlowParams) (string, error) {
			return k.flow.StartForEvent(ctx, ev, project, rule, p)
		},
		Intercept: fm.Intercept, Attaches: fm.Attaches, OnError: logErr("inbound"), Rejudge: rejudge, BacklogReleasePerDay: cfg.BacklogReleasePerDay,
		Series: metrics.Series{}, Alert: &metrics.Alerter{Attention: att}}); err != nil {
		return nil, err
	}
	if k.rn, err = runner.New(runner.Options{Store: st, Exec: x, Layout: l, MaxEvent: cfg.MaxSourceEvent, OnError: logErr("source runner"), SenderCeiling: senderCeiling, Owner: owner, ICSAllowCIDRs: cfg.ICSAllowCIDRs,
		ExcludeField: excludeField}); err != nil {
		return nil, err
	}
	a := auth.New(nil)
	if k.wh, err = webhook.New(webhook.Options{Store: st, Exec: x, Packs: ld, Auth: a, Secrets: webhook.KeyFiles{Dir: l.WebhookKeys, Auth: a},
		MaxBody: cfg.MaxWebhookBody, MaxEvent: cfg.MaxSourceEvent, Retention: cfg.IngestRetention, ScriptRoot: l.Sources, OnError: logErr("webhook")}); err != nil {
		return nil, err
	}
	if k.ret, err = retention.New(retention.Options{Store: st, Ingest: k.wh, Layout: l, Exec: x, RunRetention: cfg.RunRetention, IngestRetention: cfg.IngestRetention, JudgmentRetention: cfg.JudgmentRetention, KeepJudgments: cfg.JudgmentRetention == 0}); err != nil {
		return nil, err
	}
	// 判断型：规则里的判断型模板只写判断记录。
	judgeAgent := rulejudge.Handler(judge)
	// call_agent 按模板类别分派：任务型与生成型由任务型服务处理，判断型见上。任务型服务要等调度器建好，闭包里再取。
	var tk *task.Service
	var hs *hosted.Service           // 托管型读取器的运行结果回到它；调度器建好后再赋值
	var draftGuideline rules.Handler // 缺规范检测（§12.6）：guideline-draft 包的 call_agent 交给它；任务型服务建好后再赋值
	callAgent := func(ctx context.Context, c rules.Call) error {
		if pack, _, _ := strings.Cut(c.Rule, "/"); pack == "guideline-draft" {
			return draftGuideline(ctx, c)
		}
		return tk.CallAgent(task.AgentOptions{Judge: judgeAgent})(ctx, c)
	}
	var bg *background.Service // start_background_run 的处理器；调度器建好后再赋值
	startBackground := func(ctx context.Context, c rules.Call) error { return bg.Handler()(ctx, c) }
	startFlow := func(ctx context.Context, c rules.Call) error { return k.flow.Handler()(ctx, c) } // 推进器在后台运行之后建好
	if k.eng, err = rules.New(rules.Options{Store: st, Exec: x, Packs: ld, Owner: owner,
		Handlers: map[string]rules.Handler{"call_agent": callAgent, background.Action: startBackground, flow.RuleAction: startFlow}, Reminder: att, OnError: logErr("rules"),
		Gate: func(ctx context.Context, rule string, do []kpacks.Action, f rules.Fired) (string, error) {
			return tk.Gate(ctx, rule, do, f)
		}}); err != nil {
		return nil, err
	}
	// 间隔、轮数与模式取自 follow-up 包的 follow_up 时钟规则，跟进服务每次使用时从加载器读。
	if k.fu, err = followup.New(followup.Options{Store: st, Exec: x, Reminder: att, Packs: ld, Owner: owner,
		Pack: "follow-up"}); err != nil {
		return nil, err
	}
	// 久未推进检查：阈值、周期与模式取自 follow-up 包的 stale 规则；"今天"取材用同一个阈值。
	if k.stale, err = stale.New(stale.Options{Packs: ld, Pack: "follow-up", Reminder: att}); err != nil {
		return nil, err
	}

	// 调度器的结果要回到 runner、webhook、task，而它们又要调度器：先建调度器，闭包里再取。
	var agmFetch agentsFetcher
	k.result = func(res proc.Result) {
		if agmFetch.deliver(res) || k.ids.deliver(res) { // AGENTS.md 读取与 identity 模式的结果交给等待者，不属于其他模块
			return
		}
		ctx := context.Background() // 关停时也要把终态落账
		if err := kusage.AddRun(ctx, st, l.Runs, res, clock.Now()); err != nil {
			slog.Error("record run usage", "run", res.Run.ID, "err", err)
		}
		if err := errors.Join(k.rn.Handle(ctx, res), k.wh.Handle(ctx, res)); err != nil {
			slog.Error("run result", "run", res.Run.ID, "err", err)
		}
		tk.Settle(ctx, res)
		if !k.rs.Settle(ctx, res) { // 续接因会话失效已改用新会话重新拉起时，不再按失败收尾
			bg.Settle(ctx, res)
		}
		if k.flow != nil { // 回合运行的结算不经命令落账：唤醒推进器读它
			k.flow.Nudge()
		}
		k.in.SettleBatch(ctx, res)
		hs.OnResult(res)
		if res.Run.Launch == kpolicy.LaunchWake { // 超时、失败等不经命令提交的终态：立即释放租约
			if err := k.wk.Settle(ctx, st, k.result); err != nil {
				slog.Error("wake lease release", "run", res.Run.ID, "err", err)
			}
		}
	}
	// 同时运行数取策略的 limits（§14.9），没设过取 config.yaml 的初值；调度器每次选取时读当前策略，改了即生效。
	limits := func(tx *store.Tx) (int, int, error) {
		_, pol, err := kpolicy.Current(tx)
		return pol.Limits.Long(cfg.MaxSubprocesses), pol.Limits.Short(cfg.MaxShortSubprocesses), err
	}
	k.disp = proc.New(st, cfg, proc.Options{CheckAgent: executors.CheckRun, CheckStarted: executors.CheckStarted, Limits: limits, OnResult: k.result,
		OnStarted: func(r domain.Run) { bg.Started(r) }}) // bg 在调度器之后建好，运行在 Recover 或 Dispatch 之后才会拉起
	k.dsr = &delegation.Reconciler{Store: st, Probe: k.disp.Probe, Every: cfg.DispatchCheckInterval, Now: clock.Now}
	agmFetch.st, agmFetch.disp, agmFetch.reader = st, k.disp, hostedReader
	k.ids.st, k.ids.disp, k.ids.rn = st, k.disp, k.rn
	k.owners.st, k.owners.fetch = st, k.ids.Fetch
	x.OnCommit(k.owners.onCommit) // a registration changed or enabled: ask its program again before the next pull
	host, herr := os.Hostname()
	if herr != nil {
		host = "localhost"
	}
	// 读取器随发行附带（readerArgv）；它是只读的子进程，凭据由 git 自身配置持有。
	if hs, err = hosted.New(x, hosted.Options{Reader: hostedReader, Host: host, Owner: owner,
		Kick: func() {
			if err := k.disp.Dispatch(context.Background()); err != nil {
				slog.Error("hosted reader dispatch", "err", err)
			}
		},
		OnError: func(material string, err error) { slog.Error("hosted material", "material", material, "err", err) }}); err != nil {
		return nil, err
	}
	k.rn.Attach(k.disp)
	k.wh.Attach(k.disp)
	k.in.AttachBatch(inbound.BatchOptions{RunsDir: l.Runs, Queue: k.disp, Host: host,
		Notify: func(ctx context.Context, run domain.Run, summary string) error {
			return st.Update(ctx, func(tx *store.Tx) error {
				entries, err := inbound.BatchEntries(tx, run.ID)
				if err != nil {
					return err
				}
				return att.SourceResult(tx, run.ID, summary, entries)
			})
		}})
	if tk, err = task.New(task.Options{Store: st, Exec: x, Packs: ld, Queue: k.disp, RunsDir: l.Runs, WebBase: base, Host: host, OwnerIDs: ownerIDs,
		OnError: func(run string, err error) { slog.Error("task run", "run", run, "err", err) }}); err != nil {
		return nil, err
	}
	if draftGuideline, err = guideline.Handler(guideline.Options{Store: st, Drafter: tk, Host: host, Executor: cfg.GuidelineDraftExecutor}); err != nil {
		return nil, err
	}
	// 唤醒（§13.6）：后台运行落到声明了 launch: wake 的 harness 时产出唤醒投递；领取投递时记租约（只观测）；回执后收尾，与调度器结果同一条路。
	if k.wk, err = wake.New(wake.Options{Delivery: q}); err != nil {
		return nil, err
	}
	wk := k.wk
	wk.Attach(x, k.result, logErr("wake receipt"))
	if bg, err = background.New(background.Options{Store: st, Exec: x, Packs: ld, Queue: k.disp, RunsDir: l.Runs, Owner: owner, Host: host,
		Wake: wk, Stop: k.disp, Steer: k.disp, Inspect: k.disp, MaxChainDepth: x.MaxChainDepth, RerunInterrupted: cfg.RerunInterrupted,
		OnError: func(run string, err error) { slog.Error("background run", "run", run, "err", err) }}); err != nil {
		return nil, err
	}
	if k.rs, err = resume.New(resume.Options{Store: st, Packs: ld, Queue: k.disp, RunsDir: l.Runs, Owner: owner, Host: host,
		MaxChainDepth: x.MaxChainDepth, OnError: func(run string, err error) { slog.Error("resume run", "run", run, "err", err) }}); err != nil {
		return nil, err
	}
	k.rs.Attach(x) // 回答与续接 Run 入队同一事务（§13.6）；事件规则随后命中时看到在途运行而跳过
	bg.Attach(x)   // 委派即开工（apa delegate --start）：建子事项与 Run 入队同一事务（§7.5）
	// 流程推进器（§7.3，W29）：回合经后台运行的同一启动拼装入队；提交后只唤醒它的工作协程，由它逐流程推进。
	if k.flow, err = flow.New(flow.Options{Store: st, Exec: x, Starter: bg, Packs: ld, Owner: owner, OwnerOf: k.owners.ownerAct, Blobs: l.Blobs,
		OnError: func(err error) { slog.Error("flow engine", "err", err) }}); err != nil {
		return nil, err
	}
	k.flow.Attach()
	kitems.RegisterClosures(x, runner.SubjectVersions) // closure fingerprints read the subject versions of the source events an item holds (§9.3)

	if err := errors.Join(
		kitems.RegisterWith(x, kinds, kitems.Options{Evidence: inbound.Evidence}), // discovery candidates' evidence is read the way discovery reads the sources (§9.3)
		background.Register(x),
		kdecisions.Register(x),
		kchannel.Register(x, kchannel.Options{Queue: q}),
		attention.RegisterRead(x, q),
		conns.Register(x),
		kprojects.Register(x),
		executors.Register(x, executors.Options{Owner: owner, Project: kprojects.Get, Host: host}),
		delegation.Register(x, delegation.Options{Owner: owner, Host: host, OnError: func(c command.Commit, err error) {
			slog.Error("delegation settle", "object", c.Object, "err", err)
		}}),
		sregistry.Register(x, sregistry.Options{Bundled: bundledPull, Layout: l, Declared: storedName}),
		k.rn.Register(x),
		k.in.Register(x),
		spotcheck.Register(x),
		fm.Register(x),
		rules.RegisterWith(x, ld),
		k.flow.Register(),
		instances.Register(x, ld),
		blobs.Register(x, l.Blobs),
		kmaterials.RegisterWith(x, ld), // 能力包声明的 material_kinds 与默认写入策略，提交时从加载器读
		kpurge.Register(x, l.Blobs),
		retention.Register(x, l.Blobs, retention.Defaults(cfg.RunRetention, cfg.IngestRetention, cfg.JudgmentRetention)),
		hosted.RegisterWith(x, ld),
		k.fu.Register(),
	); err != nil {
		return nil, err
	}
	att.Attach(x, st, logErr("attention"))
	k.hn.Attach(x, st, logErr("health delivery"))
	x.OnCommit(func(c command.Commit) { // Confirmed Agent declarations with conversation_export get daily review enabled by default (§9.3).
		if c.Command != "executor.confirm" && c.Command != "executor.register" {
			return
		}
		n, err := sregistry.EnsureExporters(context.Background(), st, clock.Now())
		if err != nil {
			slog.Error("auto-enable conversation exporters", "err", err)
			return
		}
		if n > 0 {
			if err := k.rn.Sync(context.Background()); err != nil {
				slog.Error("sync source timers after enabling conversation exporters", "err", err)
			}
		}
	})
	x.OnCommit(func(command.Commit) { // 推送哪些事（§7.4）：命令提交后立即追赶；不经命令写下的事件由维护循环追赶
		if err := k.push.Sync(context.Background(), st); err != nil {
			slog.Error("push", "err", err)
		}
	})
	k.fu.Attach(logErr("follow-up"))

	if p, ok := ld.Get(inject.Pack); ok { // 数据目录的同名包可整体覆盖内置的给 harness 的文字（§7.7）
		inject.Use(p.Templates)
	}
	agm, ok := ld.Get("agents-md")
	if !ok || agm.Templates["agents"] == "" {
		return nil, errors.New("serve: agents-md pack has no render template")
	}
	agmSvc, err := agentsmd.New(x, agentsmd.Options{Template: agm.Templates["agents"], Fetch: agmFetch.Fetch, OnError: logErr("agents-md render")})
	if err != nil {
		return nil, err
	}

	k.agm = agmSvc
	x.OnCommit(triggerAgentsMD(agmSvc, &k.agmWG)) // 来源报告默认分支 AGENTS.md 变化 → 同一检测（§12.5）

	creds, err := credentials.Mount(x, a)
	if err != nil {
		return nil, err
	}
	sources, err := apisources.Mount(st, x, a, k.wh, k.in, apisources.Declared{
		Name: func(s domain.Source) (string, string, bool) {
			zh := declaredName(s, "zh")
			return zh, declaredName(s, "en"), zh != ""
		},
		Sender:     senderInfo(ld),
		SelfSender: k.owners.selfSender,
		CanFetch: func(s domain.Source) bool {
			d, ok := srcdecl.Find(sourceDecls, string(s.Type), s.Command, s.SourceKind)
			return ok && d.FetchesAttachments()
		},
		FetchAttachment: k.ids.FetchAttachment,
		BlobsDir:        l.Blobs,
	})
	if err != nil {
		return nil, err
	}
	ledger, err := schemaLedger()
	if err != nil {
		return nil, err
	}
	liveness := background.NewLiveness(background.LivenessOptions{Store: st, Prober: k.disp, FallbackSilentAfter: cfg.RunSilentAfter})
	if k.srv, err = core.New(core.Deps{Store: st, Auth: a, Web: web.Handler(), Groups: []core.RouteGroup{
		apiitems.Routes(x, st, k.stale.After), apidecisions.Routes(x, ""), apiprojects.Routes(st, x, ld), apipolicy.Routes(st, a, cfg.RunSilentAfter), apipolicy.ProbeRoutes(st, kdoctor.Env{Model: &model.Client{}, Packs: ld}), apipolicy.OverviewRoutes(st, ld, k.stale.After), creds,
		apicontext.Routes(st, x, ld, k.agm), apidelegation.Routes(x), apideliveries.Routes(st, q, x, 0), apichannel.Routes(x, st, nil), apichannel.IdentifyRoutes(kchannel.NewIdentifier(nil)), apiconnections.Routes(st, x, conns, caller, k.send),
		apifollowmsg.Routes(x), apiflows.Routes(st, x, k.flow), apiingest.Routes(k.wh, int64(cfg.MaxWebhookBody)), apipacks.Routes(st, x, ld, host, tk), apiruns.Routes(st, x, k.disp, bg, liveness), apievents.Routes(st, 0),
		apiexec.Routes(st, x), apiexec.LimitsRoutes(st, apiexec.Fallback{Long: cfg.MaxSubprocesses, Short: cfg.MaxShortSubprocesses, Chain: x.MaxChainDepth}), apioutbound.Routes(st, x), apipurge.Routes(x), apiretention.Routes(x, st, retention.Defaults(cfg.RunRetention, cfg.IngestRetention, cfg.JudgmentRetention)), sources, apiwhy.Routes(st), apiwhy.RuleChangeRoutes(st, x), apijudgments.Routes(st, &spotcheck.Service{Store: st, Exec: x, Proposer: k.in, Clock: clock.Now}), apihealth.Routes(st, q, ld, cfg.DelegationStallAfter, cfg.UnjudgedRejudgeWindow), apihealth.DoctorRoutes(st, kdoctor.Env{Model: &model.Client{}, Packs: ld, Conns: conns, KeyFile: vault.Path()}), apimaterials.Routes(st, x, hs), apisearch.Routes(st), apiagentsmd.Routes(x, k.agm), apiusage.Routes(st), apiversion.Routes(ledger)}}); err != nil {
		return nil, err
	}
	k.clk, err = clock.New(st, k.handleTimer, nil)
	return k, err
}

// defaultSchedules 是开箱默认安排（§7.3）：简报工作日 08:30、复盘每周五 17:30；cron 不带时区，按本机时区解释。
var defaultSchedules = []instances.Default{
	{Pack: "brief", Params: json.RawMessage(`{"schedule":"30 8 * * 1-5"}`)},
	{Pack: "review", Params: json.RawMessage(`{"schedule":"30 17 * * 5"}`)},
	// Review evaluation: visible out of the box, off until the owner enables it; twice a month (1st and 15th, 10:00).
	{Pack: "review-eval", Params: json.RawMessage(`{"schedule":"0 10 1,15 * *"}`), Disabled: true},
}

// handleTimer 把到期 Timer 分派给所属模块；规则与跟进只在事务里排待办，执行要调模型，由后台循环做。
func (k *kernel) handleTimer(tx *store.Tx, c clock.Command) error {
	if err := khealth.RecordClockLag(tx, c, clock.Now()); err != nil { // 迟到只报不修，照常触发
		return err
	}
	switch {
	case k.att.Owns(c):
		return k.att.HandleTimer(tx, c)
	case kdecisions.Owns(c): // 旧模型留下的超时 Timer：只清掉，不代答
		return kdecisions.HandleTimer(tx, c)
	case k.rn.Owns(c):
		return k.rn.HandleTimer(tx, c)
	case instances.Owns(c):
		k.drainDue.Store(true) // instance.fired 由规则执行消费
		return instances.HandleTimer(tx, c)
	case flow.Owns(c):
		return flow.HandleTimer(tx, c)
	case k.stale.Owns(c):
		return k.stale.HandleTimer(tx, c)
	case k.fu.Owns(c):
		k.drainDue.Store(true)
		return k.fu.HandleTimer(tx, c)
	case rules.Owns(c):
		k.drainDue.Store(true)
		return k.eng.HandleTimer(tx, c)
	}
	return kitems.HandleTimer(tx, c)
}

// start 按序做启动时的一次性工作：对齐规则与能力包 → 读主机配置 → 对齐时间轮 → 恢复上次进程遗留的状态。
// 这里只做快操作；可能调模型的补处理放在后台循环，不挡服务启动。
func (k *kernel) start(ctx context.Context) error {
	// 代办约定转自治约定（§16.5，D1）：必须先于其他会写策略的切换——它们一写，新文档就带上默认的「先问我」，已升级的部署就认不出来了。
	if err := k.st.Update(ctx, func(tx *store.Tx) error {
		v, done, err := kpolicy.MigrateToAutonomy(tx, domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock})
		if done {
			slog.Info("standing rules moved into the autonomy policy", "policy_version", v)
		}
		return err
	}); err != nil {
		return err
	}
	if err := switchAuthz(ctx, k.st, clock.Now); err != nil { // 权限模型第二版的一次性切换，幂等（§16.5）
		return err
	}
	if err := switchExecutors(ctx, k.st, clock.Now); err != nil { // "谁来干活"统一为执行者的一次性切换，幂等（§16.5）
		return err
	}
	if err := switchJudgeOnly(ctx, k.st); err != nil { // 只留判断端点后的一次性策略迁移，幂等（§16.5）
		return err
	}
	// 无法落成 Timer 的 schedule 是某个包的问题，规则状态已登记，不挡启动。
	if err := k.eng.Reconcile(ctx); err != nil {
		slog.Error("rules reconcile", "err", err)
	}
	// 目标一次性迁成协调者流程（§16.5，幂等）：已有 spec.flow 的跳过，原安排停用、记录保留。
	if n, err := k.flow.Migrate(ctx); err != nil {
		slog.Error("migrate goals to flows", "err", err)
	} else if n > 0 {
		slog.Info("goals migrated to flows", "count", n)
	}
	// 活跃流程的列表形态计划一次性迁进计划账本（§16.5，幂等）：没有旧字段的跳过。
	if n, err := k.flow.MigratePlans(ctx); err != nil {
		slog.Error("migrate flow plans to the plan ledger", "err", err)
	} else if n > 0 {
		slog.Info("flow plans migrated to the plan ledger", "count", n)
	}
	if err := k.loadHostFiles(ctx); err != nil {
		return err
	}
	// 钥匙逐来源档位的一次性迁移，幂等（§16.5）：在主机配置里的来源登记对齐之后，按它们今天的外发范围换算。
	if err := migrateKeyScopes(ctx, k.st, clock.Now); err != nil {
		return err
	}
	// 升级前为被拒的代理写入挂的单选项问题降级为通知（§14.5、§16.5）；幂等，之后每次启动都找不到要撤的。
	if err := k.st.Update(ctx, func(tx *store.Tx) error {
		ids, err := kdecisions.WithdrawProxyRejectionAsks(tx, clock.Now())
		if len(ids) > 0 {
			slog.Info("withdrew proxy-rejection questions", "items", ids)
		}
		return err
	}); err != nil {
		return err
	}
	if err := instances.Seed(ctx, k.x, k.st, k.packs, owner, defaultSchedules); err != nil {
		return err
	}
	if _, err := kprojects.EnsureInbox(ctx, k.x, k.st, owner); err != nil { // 内置 Inbox：认领既有收件箱或新建 prj_inbox（§6.5、§16.5）
		return err
	}
	if n, err := kitems.BackfillInbox(ctx, k.x, k.st, owner); err != nil { // 存量未终结无项目事项一次性迁入 Inbox（§16.5）
		return err
	} else if n > 0 {
		slog.Info("backfilled unassigned active items to Inbox", "count", n)
	}
	if n, err := k.in.ReleasePending(ctx, k.x); err != nil { // 已取消的批量归类留下的"待归类"建议放回普通建议（§16.5）
		return err
	} else if n > 0 {
		slog.Info("released proposals left waiting for batch classification", "count", n)
	}
	if n, err := backfillRunSessions(ctx, k.st); err != nil { // 运行的会话汇到运行记录：每日回看据它略过 APA 自己的会话（§9.3、§16.5）
		return err
	} else if n > 0 {
		slog.Info("recorded the sessions of earlier runs", "count", n)
	}
	if err := k.st.Update(ctx, seedDelivery); err != nil { // 投递矩阵采用建议值：已有部署一次性写入（§16.5）
		return err
	}
	if n, err := sregistry.Backfill(ctx, k.st, storedName, sourceKindNames, clock.Now()); err != nil {
		return err
	} else if n > 0 {
		slog.Info("named sources registered before display names existed", "count", n)
	}
	if n, err := sregistry.ClearDailyReviewHandling(ctx, k.st); err != nil { // Retired handling_mode daily_review → normal (§9.3, §16.5)
		return err
	} else if n > 0 {
		slog.Info("reset retired daily_review handling_mode to normal", "count", n)
	}
	if n, err := sregistry.EnsureExporters(ctx, k.st, clock.Now()); err != nil { // Confirmed Agents with conversation_export get daily review enabled by default (§9.3)
		return err
	} else if n > 0 {
		slog.Info("auto-enabled conversation exporters for confirmed Agents", "count", n)
	}
	if err := k.st.Update(ctx, k.hn.Sync); err != nil { // 装配期的能力包拒绝与规则回退
		return err
	}
	if err := k.rn.Sync(ctx); err != nil {
		return err
	}
	if err := k.st.Update(ctx, k.att.Start); err != nil {
		return err
	}
	if err := k.st.Update(ctx, k.fu.Sync); err != nil {
		return err
	}
	if err := k.st.Update(ctx, k.stale.Sync); err != nil {
		return err
	}
	failed, alive, err := k.disp.Recover(ctx)
	if err != nil {
		return err
	}
	k.failed = failed
	for _, r := range alive { // 调度器接管：等进程组结束后记被中断（proc.Dispatcher.Recover）
		slog.Warn("run still alive after restart", "run", r.ID)
	}
	return nil
}

// loadHostFiles 读本人在主机上写的登记（§14.12）：来源直接登记，声明进待确认；文件不存在就跳过；内容有误拒绝启动，不带着半份配置运行。
func (k *kernel) loadHostFiles(ctx context.Context) error {
	if err := sregistry.LoadFile(ctx, k.x, hostOwner, k.layout.HostSources); err != nil && !errors.Is(err, os.ErrNotExist) {
		return usage(err.Error(), "fix "+k.layout.HostSources)
	}
	files, err := filepath.Glob(filepath.Join(k.layout.HostDeclarations, "*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if _, err := executors.DeclareHostFile(ctx, k.x, hostOwner, f); err != nil {
			return usage(err.Error(), "fix "+f)
		}
	}
	return nil
}

// runLoops 启动时钟与后台循环，返回的函数在 ctx 取消后调用：等循环退出、关停子进程（终态落账）、等异步处理结束。
func (k *kernel) runLoops(ctx context.Context) (stopped func()) {
	report := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			slog.Error(what, "err", err)
		}
	}
	k.owners.run(ctx) // ask identity mode before the first pulls are handled
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tk := time.NewTicker(clockInterval)
		defer tk.Stop()
		var nextReload time.Time
		for {
			report("clock tick failed", k.rn.Tick(ctx, k.clk))
			k.flow.Nudge() // 流程定时器到点只追加 flow.timer_fired，推进由推进器读事件
			k.resumeMu.Lock()
			due := k.resumeDue
			k.resumeDue = nil
			k.resumeMu.Unlock()
			for _, id := range due {
				k.resume(id)
			}
			if now := clock.Now(); !now.Before(nextReload) {
				nextReload = now.Add(packReloadInterval)
				k.reloadPacks(ctx, report)
			}
			report("policy watch", k.policyChanged(ctx))
			nudge(k.drainDue.Swap(false), k.drain)
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			case <-clock.Changed(): // 测试构建：偏移前进后不等下一个 tick
			}
		}
	}()
	go func() {
		defer wg.Done()
		for _, r := range k.failed { // 重启对账时已落账的（被中断、超时）：照常收尾，发起方各收到一条
			k.result(proc.Result{Run: r, Reason: "no live process after restart"})
		}
		report("inbound batch recover", k.in.RecoverBatches(ctx))
		report("webhook recover", k.wh.Recover(ctx))
		// 清理单独计时：启动时一次，之后每天 04:10；出错只记日志，不影响下面的维护循环。
		wg.Add(1)
		go func() {
			defer wg.Done()
			k.ret.Run(ctx, sweepHour, sweepMinute, clock.Changed, func(r retention.Report, err error) {
				slog.Info("retention swept", "run_dirs", r.RunDirs, "run_dir_bytes", r.RunDirBytes, "ingest_bodies", r.IngestBodies,
					"judgments", r.Judgments, "skipped_in_flight", len(r.SkippedInFlight))
				if err != nil && ctx.Err() == nil { // 关停时被取消不算错
					slog.Error("retention", "err", err)
				}
			})
		}()
		maintain := func() {
			report("inbound", k.in.Process(ctx))
			report("inbound rejudge", k.in.Rejudge(ctx)) // 模型恢复后重判积压、到期的转 expired（§9.3）
			report("inbound queue", k.in.TickQueue(ctx)) // 来源处理线唯一的定时驱动：立即与攒批（§9.3）
			report("webhook", k.wh.Process(ctx))
			report("wake receipts", k.wk.Settle(ctx, k.st, k.result)) // 补上重启前漏掉的回执，先于调度器的超时判定
			report("dispatch", k.disp.Dispatch(ctx))
			report("dispatch reconcile", k.dsr.Reconcile(ctx)) // 启动时一次、之后每个维护间隔：在跟派活不靠结束事件收尾（§6.17）
			report("flow sync", k.flow.Sync(ctx))              // 不经命令写下的事件（定时器、运行结算）由维护循环追赶
			report("flow scan", k.flow.Scan(ctx))              // 唤醒保证：缺了的补上（§6.14 第 24 条）
			report("rules", k.eng.Drain(ctx))
			report("follow-up", k.fu.Drain(ctx))
			k.syncHealth(ctx, report)
			k.owners.warm() // expired or failed identity answers are asked again
		}
		maintain()
		tk := time.NewTicker(maintainInterval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-k.drain:
				report("rules", k.eng.Drain(ctx))
				report("follow-up", k.fu.Drain(ctx))
				k.syncHealth(ctx, report)
			case <-tk.C:
				maintain()
			}
		}
	}()
	wg.Add(1)
	go func() { // 流程推进器：提交后被唤醒，一次一批（§7.3）
		defer wg.Done()
		k.flow.Run(ctx)
	}()
	wg.Add(1)
	go func() { // 渠道发送器：发送走网络，单独一个循环，不占时钟与后台循环
		defer wg.Done()
		tk := time.NewTicker(senderInterval)
		defer tk.Stop()
		for {
			report("channel sender", k.send.Drain(ctx))
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
		}
	}()
	return func() {
		wg.Wait()
		k.owners.wait()
		k.disp.Close()
		k.wh.Wait()
	}
}

// policyChanged 是策略变更的唯一订阅处（§14.9）：各组件在判定时读当前策略，改了下一次判定就按新值，不在启动时存副本。
// 这里只唤醒自己不会马上再判定的组件：版本号变了就让调度器选取一次，调高的额度立即从队列补位。
// 按版本号轮询而不挂在某个写入口上：设置路由、规矩撤回与启动切换都经 kernel/policy.UpdateWith 写，漏不掉。
func (k *kernel) policyChanged(ctx context.Context) error {
	var v int
	if err := k.st.View(ctx, func(tx *store.Tx) (err error) { v, err = kpolicy.Version(tx); return }); err != nil || v == k.policyVer {
		return err
	}
	k.policyVer = v
	return k.disp.Dispatch(ctx)
}

// reloadPacks 是能力包热加载（§7.7）：重新扫描内置与数据目录，加载器按内容 hash 只重装变化的包。
// 生效的包有变化时，把持有包内容的下游对齐到新版本：规则状态（内容变了的规则回到 observe 并产出健康告警，由 rules.Reconcile 负责）、agents-md 渲染模板；
// 其余模块每次使用时从加载器取包，不需要通知。新的拒绝已由 OnReject 记账，这里把它们追赶成健康类投递。
func (k *kernel) reloadPacks(ctx context.Context, report func(string, error)) {
	before := k.packSig()
	fresh, err := k.packs.Load()
	report("pack reload", err)
	if err != nil {
		return
	}
	if k.packSig() != before {
		report("rules reconcile", k.eng.Reconcile(ctx))
		report("stale check", k.st.Update(ctx, k.stale.Sync))
		if p, ok := k.packs.Get("agents-md"); ok {
			report("agents-md template", k.agm.SetTemplate(p.Templates["agents"]))
		}
		if p, ok := k.packs.Get(inject.Pack); ok {
			inject.Use(p.Templates)
		}
	}
	if len(fresh) > 0 || k.packSig() != before {
		k.syncHealth(ctx, report)
	}
}

// packSig 是生效包的名字与内容 hash，用来判断热加载有没有换掉什么。
func (k *kernel) packSig() string {
	var b strings.Builder
	for _, p := range k.packs.List() {
		b.WriteString(p.Name + "@" + p.Hash + "\n")
	}
	return b.String()
}

// resume 在到期按默认值决定后收尾（§13.6）：续接已在时钟事务里入队，这里拉起进程；不是等待续接的事项由 Resume 跳过。
// 拒绝与链路超限写下的健康告警不经命令提交，这里追赶成健康类投递。
func (k *kernel) resume(item string) {
	ctx := context.Background()
	if _, err := k.rs.Resume(ctx, item); err != nil {
		slog.Error("resume", "item", item, "err", err)
	}
	if err := k.st.Update(ctx, k.hn.Sync); err != nil {
		slog.Error("health delivery", "err", err)
	}
}

// nudge 在 due 时非阻塞地唤醒一个循环；已有未处理的唤醒就合并。
func nudge(due bool, ch chan struct{}) {
	if !due {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// syncHealth 追赶不经命令提交写下的健康告警（规则动作失败、跟进失败等），命令提交的由 Attach 立即追赶。
func (k *kernel) syncHealth(ctx context.Context, report func(string, error)) {
	report("health delivery", k.st.Update(ctx, k.hn.Sync))
	report("push", k.push.Sync(ctx, k.st))
}

// localURL 是本机进程访问内核的地址；监听通配地址时走回环。
func localURL(a net.Addr) string {
	t := a.(*net.TCPAddr)
	host := t.IP.String()
	if t.IP.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(t.Port))
}

// seedDelivery 让已有部署一次性采用投递矩阵的建议值（kpolicy.SeedDelivery），操作者是 system（kernel:defaults）。
func seedDelivery(tx *store.Tx) error {
	list, err := instances.List(tx)
	if err != nil {
		return err
	}
	packs := make(map[string]string, len(list))
	for _, in := range list {
		packs[in.ID] = in.Pack
	}
	_, _, err = kpolicy.SeedDelivery(tx, domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock, OnBehalfOf: owner}, packs)
	return err
}
