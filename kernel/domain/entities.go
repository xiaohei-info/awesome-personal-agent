package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ---- Project（§6.5） ----

type ProjectStatus string

const (
	ProjectActive   ProjectStatus = "active"
	ProjectPaused   ProjectStatus = "paused"
	ProjectArchived ProjectStatus = "archived"

	// ProjectRoleInbox 标识内置收件箱项目（§6.5）：所有未归属事项与主会话捕获的统一兜底。
	ProjectRoleInbox = "inbox"
)

// Checkout 是 repo 的一个本地检出；Host 必须等于该机主机名。
type Checkout struct {
	Host string `json:"host"`
	Path string `json:"path"`
}

// Repo 是项目的普通列表项，不是独立实体。
type Repo struct {
	Remote string `json:"remote"`
	// Base is the branch flows of the project start from and merge into in this repository (§6.5, §7.3) unless the start
	// names another; empty is the repository's default branch.
	Base      string     `json:"base,omitempty"`
	Checkouts []Checkout `json:"checkouts,omitempty"`
}

type Project struct {
	ID     string        `json:"id"`
	Name   string        `json:"name"`
	Intro  string        `json:"intro,omitempty"`
	Tags   []string      `json:"tags,omitempty"`
	Status ProjectStatus `json:"status"`
	Repos  []Repo        `json:"repos,omitempty"`
	// nil 不限制；空切片只能指派给本人（§14.7）。只在 Web 设置。
	AllowedExecutors []string `json:"allowed_executors"`
	// AllowedExecutorMatch 是旧的按维度匹配规则，只读保留：不再参与判定，切换时展开成 AllowedExecutors 后清空。
	AllowedExecutorMatch []ExecutorMatch `json:"allowed_executor_match,omitempty"`
	// SystemRole 是内核维护的系统角色标记（目前仅 "inbox"）；外部不可写入（§6.5）。
	SystemRole string `json:"system_role,omitempty"`
	// Autonomy is the project layer of the autonomy policy (§6.5, §7.2): row → auto or owner, set only by the owner on the
	// Web (project.automation). Stored in the project's automation column.
	Autonomy map[string]string `json:"autonomy,omitempty"`
	// RoleExecutor, SmallChange and ReleaseTrain are the rest of the project's automatic-progression settings (§6.5,
	// W29): playbook role → its executor pool (overrides the global mapping), the small-change rule of the gate
	// small_change and the release train parameters. Set only by the owner on the Web (project.automation), stored in the
	// automation column.
	RoleExecutor map[string]ExecutorPool `json:"role_executor,omitempty"`
	SmallChange  *SmallChange            `json:"small_change,omitempty"`
	ReleaseTrain *ReleaseTrain           `json:"release_train,omitempty"`
	// AutomationDraft is the pending proposal of the whole automatic-progression settings (§6.5): written by
	// project.automation.propose, it changes nothing in effect until the owner confirms it on the Web through
	// project.automation; a newer proposal replaces it. Stored in the automation column under draft.
	AutomationDraft *AutomationDraft `json:"automation_draft,omitempty"`
	// NotifySession is the conversation that gets this project's wake notices instead of the main one (§6.5, §7.4); empty
	// is the main conversation. Set by project.notify_session.set, stored in the automation column under notify_session.
	NotifySession string `json:"notify_session,omitempty"`
}

// AutomationDraft is a proposal of a project's automatic-progression settings as a whole (§6.5), with who proposed it,
// when and why. ID changes with every proposal, so the owner confirms or discards exactly the draft they saw.
type AutomationDraft struct {
	ID           string                  `json:"id"`
	Autonomy     map[string]string       `json:"autonomy,omitempty"`
	RoleExecutor map[string]ExecutorPool `json:"role_executor,omitempty"`
	SmallChange  *SmallChange            `json:"small_change,omitempty"`
	ReleaseTrain *ReleaseTrain           `json:"release_train,omitempty"`
	Reason       string                  `json:"reason"`
	By           string                  `json:"by"`              // the proposer's principal
	Agent        string                  `json:"agent,omitempty"` // the proposer's declaration, when an Agent proposed it
	At           time.Time               `json:"at"`
}

// SmallChange is a project's small-change rule (Appendix C.6a gate small_change): touching any core path means review;
// touching only low-risk paths, or at most MaxFiles files and MaxLines added plus deleted lines, is small. Paths match with
// ** wildcards, case-sensitive. Zero limits take the defaults.
type SmallChange struct {
	CorePaths    []string `json:"core_paths,omitempty"`
	LowRiskPaths []string `json:"low_risk_paths,omitempty"`
	MaxFiles     int      `json:"max_files,omitempty"`
	MaxLines     int      `json:"max_lines,omitempty"`
}

// ReleaseTrain are a project's release train parameters (§7.3): departure after QuietMin minutes without a delivery flow
// in flight, or MaxWaitHours after the first member boarded, or at once when a member touches a runtime path; the release
// runs the playbook Playbook. Zero values take the defaults.
type ReleaseTrain struct {
	QuietMin     int      `json:"quiet_min,omitempty"`
	MaxWaitHours int      `json:"max_wait_hours,omitempty"`
	RuntimePaths []string `json:"runtime_paths,omitempty"`
	Playbook     string   `json:"playbook,omitempty"`
}

// Defaults of the small-change rule and the release train (§6.5).
const (
	DefaultSmallMaxFiles = 10
	DefaultSmallMaxLines = 300
	DefaultTrainQuietMin = 30
	DefaultTrainMaxWaitH = 24
	DefaultTrainPlaybook = "release"
	MaxAutomationPaths   = 100
	MaxTrainQuietMin     = 7 * 24 * 60
	MaxTrainMaxWaitHours = 30 * 24
	MaxSmallChangeFiles  = 10000
	MaxSmallChangeLines  = 1000000
)

// Effective is the rule with its defaults filled in.
func (s *SmallChange) Effective() SmallChange {
	var r SmallChange
	if s != nil {
		r = *s
	}
	if r.MaxFiles == 0 {
		r.MaxFiles = DefaultSmallMaxFiles
	}
	if r.MaxLines == 0 {
		r.MaxLines = DefaultSmallMaxLines
	}
	return r
}

// Effective is the train with its defaults filled in.
func (t *ReleaseTrain) Effective() ReleaseTrain {
	var r ReleaseTrain
	if t != nil {
		r = *t
	}
	if r.QuietMin == 0 {
		r.QuietMin = DefaultTrainQuietMin
	}
	if r.MaxWaitHours == 0 {
		r.MaxWaitHours = DefaultTrainMaxWaitH
	}
	if r.Playbook == "" {
		r.Playbook = DefaultTrainPlaybook
	}
	return r
}

// IsInbox 报告该项目是否为内置 Inbox。
func (p Project) IsInbox() bool { return p.SystemRole == ProjectRoleInbox }

// LocalCheckout 返回项目在 host 上的第一个检出（§12.6：Host 等于该机主机名才算本机有检出）；没有时返回 nil。
func (p Project) LocalCheckout(host string) *Checkout {
	for _, r := range p.Repos {
		for i := range r.Checkouts {
			if r.Checkouts[i].Host == host {
				return &r.Checkouts[i]
			}
		}
	}
	return nil
}

// ExecutorMatch 是项目名单的一条维度规则：非空字段都等于执行者登记的值才算命中。
type ExecutorMatch struct {
	Host    string `json:"host,omitempty"`
	Harness string `json:"harness,omitempty"`
}

// ExecutorRef 是名单判定用到的执行者信息：id，以及名录登记的机器与 harness（没有名录条目时为空）。
type ExecutorRef struct {
	ID, Host, Harness string
}

// Restricted 报告项目是否设了允许的执行者。
func (p Project) Restricted() bool {
	return p.AllowedExecutors != nil || len(p.AllowedExecutorMatch) > 0
}

// ExecutorAllowed 按 §6.14 第 5 条判断指派是否在项目允许范围内：本人或名单里的 id。
// 按机器、harness 维度匹配已取消（2026-11-20，§14.7）：自报的登记信息不参与判定；旧的匹配规则在切换时展开成 id 名单。
func (p Project) ExecutorAllowed(e ExecutorRef, self string) bool {
	if !p.Restricted() || e.ID == self {
		return true
	}
	for _, id := range p.AllowedExecutors {
		if id == e.ID {
			return true
		}
	}
	return false
}

// ---- Timer（§6.8） ----

type TimerKind string

const (
	TimerDue       TimerKind = "due"
	TimerRemind    TimerKind = "remind"
	TimerFollowUp  TimerKind = "follow_up"
	TimerWaitUntil TimerKind = "wait_until"
	TimerRecur     TimerKind = "recur"
)

type Timer struct {
	ID         string    `json:"id"`
	Target     string    `json:"target"` // 事项或能力包实例
	Kind       TimerKind `json:"kind"`
	At         time.Time `json:"at"`
	Recurrence string    `json:"recurrence,omitempty"`
}

// ---- Delivery（§6.9） ----

type DeliveryClass string

const (
	DeliveryDecision DeliveryClass = "decision"
	DeliveryBrief    DeliveryClass = "brief"
	DeliveryReminder DeliveryClass = "reminder"
	DeliveryHealth   DeliveryClass = "health"
	DeliveryWake     DeliveryClass = "wake"
)

type DeliveryState string

const (
	DeliveryPending      DeliveryState = "pending"
	DeliveryClaimed      DeliveryState = "claimed"
	DeliveryDelivered    DeliveryState = "delivered"
	DeliveryAcknowledged DeliveryState = "acknowledged"
	DeliveryFallbackWeb  DeliveryState = "fallback_web"
	DeliverySuperseded   DeliveryState = "superseded"
)

var deliveryNext = map[DeliveryState][]DeliveryState{
	DeliveryPending:   {DeliveryClaimed, DeliveryFallbackWeb, DeliverySuperseded},
	DeliveryClaimed:   {DeliveryDelivered, DeliveryPending, DeliveryFallbackWeb, DeliverySuperseded}, // 回 pending：租约到期重试
	DeliveryDelivered: {DeliveryAcknowledged, DeliverySuperseded},
	// 退回 Web 只是渠道没送到，不挡本人确认
	DeliveryFallbackWeb: {DeliveryAcknowledged, DeliverySuperseded},
}

// CanTransition 判断投递状态能否由 s 转到 to；acknowledged、superseded 为终态；fallback_web 只剩确认或作废。
func (s DeliveryState) CanTransition(to DeliveryState) bool {
	for _, n := range deliveryNext[s] {
		if n == to {
			return true
		}
	}
	return false
}

// DeliveryContent 不含来源正文全文。
type DeliveryContent struct {
	Title     string   `json:"title"`
	Summary   string   `json:"summary,omitempty"`
	Options   []string `json:"options,omitempty"`
	Recommend string   `json:"recommend,omitempty"`
	WebURL    string   `json:"web_url,omitempty"`
	FormURL   string   `json:"form_url,omitempty"` // 旧模型的一次性表单链接；已取消，恒空，字段为 ext 协议保留
	// WebOnly 由触达在写入决策投递时按事项现状填写，只读。为真时本内容不含 options、recommend、form_url，
	// 只给标题、摘要与 Web 链接，渠道不得渲染可点选项（§14.4）。
	WebOnly bool `json:"web_only,omitempty"`
	// Entries 只在来源处理结论（source_result）上：这一批建出的建议与口头提醒的来源事件，由内核按账本推出，不解析正文（§9.3）。
	Entries []DeliveryEntry `json:"entries,omitempty"`
}

// 来源处理结论条目的种类与处理状态（§9.3）。
const (
	EntryDecide = "decide" // 要你定：这一批建出或并入的建议
	EntryNotice = "notice" // 知道一下：口头提醒的来源事件

	EntryPending   = "pending"   // 还没处理
	EntryAccepted  = "accepted"  // 建议已接受
	EntryDropped   = "dropped"   // 建议已忽略或并入别处
	EntryConverted = "converted" // 口头提醒已转成建议（Item 是那条建议）
)

// DeliveryEntry 是来源处理结论里的一条：要你定指向建议（Item），知道一下指向来源事件（Event）。
// 投递时只记种类、对象、标题与建议所在项目；State 在读取时按对象现状现算，不落账。
type DeliveryEntry struct {
	Kind  string `json:"kind"`
	Item  string `json:"item,omitempty"`
	Event string `json:"event,omitempty"`
	Title string `json:"title"`
	// Project 是建议在投递时所在的项目 id（推送给 Agent 的备查里带上，决定 137）；没有项目或早先的结论为空。
	Project string `json:"project,omitempty"`
	State   string `json:"state,omitempty"`
}

// Injection 记录注入到哪个会话；注入不等于送达。
type Injection struct {
	Session string    `json:"injected_to_session"`
	At      time.Time `json:"at"`
}

type Delivery struct {
	ID            string          `json:"id"` // 发送方以此为幂等键
	Item          string          `json:"item"`
	Run           string          `json:"run,omitempty"` // 唤醒类投递的运行 id；不带凭据明文（§13.6）
	Class         DeliveryClass   `json:"class"`
	Route         string          `json:"route"`
	Content       DeliveryContent `json:"content"`
	Version       int64           `json:"version"` // 事项变化后旧版本作废
	State         DeliveryState   `json:"state"`
	Attempts      int             `json:"attempts"`
	NextAttemptAt *time.Time      `json:"next_attempt_at,omitempty"`
	ExternalRef   string          `json:"external_ref,omitempty"`
	Injections    []Injection     `json:"injections,omitempty"`
	// Suppressed 记被日上限（daily_cap）或静音（muted）压成"只留 Web 未读"的原因；为空表示没被压。
	Suppressed string `json:"suppressed,omitempty"`
	// Origin 只在没有事项（Item 为空）时出现：规则 alert 出口的提醒记触发它的来源事件与规则（§6.9）。
	Origin *DeliveryOrigin `json:"origin,omitempty"`
	// OriginSession is the conversation a wake-routed Agent-layer delivery goes to when it is not the main one: the
	// originating conversation (matrix rows with session: "origin") or the project's notify session (§6.9, §7.4).
	OriginSession string    `json:"origin_session,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// DeliveryOrigin 是没有事项的提醒的出处：来源事件 id、规则 id（包/组/id）与来源 id（静音按来源对照）。
type DeliveryOrigin struct {
	SourceEvent string `json:"source_event"`
	Rule        string `json:"rule"`
	Source      string `json:"source,omitempty"`
	Item        string `json:"item,omitempty"` // 紧急建议提醒（notify_urgent）：触发它的那条建议；提醒本身仍不带事项
}

// ---- Run（§6.11） ----

type RunCategory string

const (
	RunJudge       RunCategory = "judge"
	RunGenerate    RunCategory = "generate" // 只见于历史：生成端点取消前的生成型调用记录，按类别筛选、回放照常可读
	RunTask        RunCategory = "task"
	RunBackground  RunCategory = "background"
	RunSourceBatch RunCategory = "source_batch"
	RunSource      RunCategory = "source"
	RunTransform   RunCategory = "transform"
	RunReader      RunCategory = "reader"
)

type RunState string

const (
	RunQueued    RunState = "queued"
	RunRunning   RunState = "running"
	RunSucceeded RunState = "succeeded"
	RunFailed    RunState = "failed"
	RunTimeout   RunState = "timeout"
	// RunStopped 是有人中途停下了这次运行（§13.6）：排队中的直接出队，运行中的结束它自己的进程组并调声明的取消命令。
	RunStopped RunState = "stopped"
	// RunInterrupted 是运行被中断（§6.11、§13.6）：执行者的进程没了，或执行者那边一直连不上。不是做失败了：
	// 事项不动、不代记"卡住"回执，发起方收到一条"被中断"，可重跑、改派或放弃。只由运行中转入。
	RunInterrupted RunState = "interrupted"
)

// Terminal 为运行终态。
func (s RunState) Terminal() bool {
	return s == RunSucceeded || s == RunFailed || s == RunTimeout || s == RunStopped || s == RunInterrupted
}

// CanTransition：queued → running → 终态；排队中被取消或拉起失败直接 failed，被停下为 stopped；interrupted 只从 running 来。
func (s RunState) CanTransition(to RunState) bool {
	switch s {
	case RunQueued:
		return to == RunRunning || to == RunFailed || to == RunStopped
	case RunRunning:
		return to == RunSucceeded || to == RunFailed || to == RunTimeout || to == RunStopped || to == RunInterrupted
	}
	return false
}

// CanReattach reports whether a run in state s can be reattached to its external session
// (already running without a live watcher, or ended as failed/interrupted/timeout).
func (s RunState) CanReattach() bool {
	return s == RunRunning || s == RunFailed || s == RunInterrupted || s == RunTimeout
}

// RunExits 是声明里与重试、中断有关的退出码语义（headless.exit_codes，附录 A.2），随运行规格落账，外呼调用器据它判定，
// 不认识声明。Unreachable：执行者那边暂时连不上（守护进程不可达、超时、空输出），不判失败、不调取消，按退避重试；
// Gone：续等命令确认这次运行起的会话已不在（进程没了），记 interrupted；NotStarted：续等命令找不到这次运行起的会话，改回拉起命令重试。
type RunExits struct {
	Unreachable []int `json:"unreachable,omitempty"`
	Gone        []int `json:"gone,omitempty"`
	NotStarted  []int `json:"not_started,omitempty"`
}

// RunInspect is the command to inspect a running run (declared headless.inspect, expanded): stdout is a JSON object,
// and Model, Thinking, LastActivityAt, LastAction are $.field paths in it (Appendix A.2).
type RunInspect struct {
	Command        []string `json:"command"`
	Model          string   `json:"model,omitempty"`
	Thinking       string   `json:"thinking,omitempty"`
	LastActivityAt string   `json:"last_activity_at,omitempty"`
	LastAction     string   `json:"last_action,omitempty"`
}

type Run struct {
	*AgentSnapshot
	ID          string      `json:"id"`
	Category    RunCategory `json:"category"`
	Runner      string      `json:"runner,omitempty"` // 后台运行：task 或 main_session
	Launch      string      `json:"launch,omitempty"` // 后台运行：headless 或 wake
	Target      string      `json:"target"`           // 事项 id；来源拉取记来源 id
	Harness     string      `json:"harness,omitempty"`
	SessionID   string      `json:"session_id,omitempty"`
	Access      string      `json:"access,omitempty"`
	Basis       *Basis      `json:"basis,omitempty"`
	ChainDepth  int         `json:"chain_depth"`
	State       RunState    `json:"state"`
	ExitCode    *int        `json:"exit_code,omitempty"`
	StartedAt   *time.Time  `json:"started_at,omitempty"`
	FinishedAt  *time.Time  `json:"finished_at,omitempty"`
	TimeoutSec  int         `json:"timeout,omitempty"`
	Fingerprint string      `json:"fingerprint,omitempty"` // 判断型与生成型的输入指纹
	// Fault 是失败与超时的类别码（读取时由外呼调用器按终态、退出码与失败附注归类，不另存）；成功与未结束为空。
	Fault *Fault `json:"fault,omitempty"`
	// Steerable 为真表示这次运行还没结束、且拉起它的声明有递话命令，可以给它追加要求（§13.6，读取时由外呼调用器按运行规格得出，不另存）。
	Steerable bool `json:"steerable,omitempty"`
}

// InstanceID 是唤醒路由与网关钥匙绑定用的 Agent：运行所属声明是隔离另写的（声明键不是程序名）时为声明键，
// 否则为空（钥匙不绑声明，裸路由 wake）。执行者统一切换前的兼容卡 legacy:<程序> 按 <程序> 认（§16.5）。
func (r Run) InstanceID() string {
	if r.AgentSnapshot == nil {
		return ""
	}
	if id := strings.TrimPrefix(r.AgentID, "legacy:"); id != r.Harness {
		return id
	}
	return ""
}

// AgentSnapshot 是拉起时定下的执行者与所属 Agent（声明）：AgentID 是声明（权限卡的键），Executor 是执行者条目，
// AgentName 是执行者的显示名。ConfigRev 是旧 Agent 卡的修订，已取消（2026-11-28），只读、不再写。
type AgentSnapshot struct {
	AgentID         string `json:"agent_id"`
	AgentName       string `json:"agent_name"`
	Executor        string `json:"executor,omitempty"`
	DeclarationRev  int64  `json:"declaration_rev"`
	ConfigRev       int64  `json:"config_rev,omitempty"`
	SelectionSource string `json:"selection_source"`
	PermissionCap   string `json:"permission_cap"`
	ConfiguredModel string `json:"configured_model,omitempty"`
	// ConfiguredThinking 是这次运行生效的思考档（附录 A.2）：可覆盖参数的值，或执行者没有思考档覆盖时追加的设置值；都没有为空，由执行者自带的默认决定。
	ConfiguredThinking string `json:"configured_thinking,omitempty"`
	// ModelFrom、ThinkingFrom 是上面两个值的出处：once（单次委派）、executor（执行者默认）、settings（设置里的后台思考档，只用于思考档），
	// own 表示什么都没传、沿用执行者自带的默认（值为空）。这两个字段之前入队的运行没有出处，读取时按"未记下"显示。
	ModelFrom    string `json:"model_from,omitempty"`
	ThinkingFrom string `json:"thinking_from,omitempty"`
	// ReportedModel、ReportedThinking 是拉起后经声明的 headless.inspect 从执行者那边回读到的实际值（出处"执行者回报"）；
	// 回读不到或声明没有回读命令时为空，界面退回上面两个生效值或"执行者自带"。
	ReportedModel    string `json:"reported_model,omitempty"`
	ReportedThinking string `json:"reported_thinking,omitempty"`
	// Remote is true when the executor was not on the APA host at launch (§13.6): the run got no key and hands back
	// through the report structure on its stdout, which the kernel writes back.
	Remote bool `json:"remote,omitempty"`
	// Report is the declaration's headless.report mode frozen at launch (e.g. "stdout", §11.5). Empty for ordinary runs.
	Report string `json:"report,omitempty"`
}

// Model 是这次运行的模型与出处：执行者回报的实际值优先，其次是拉起时的生效值。
func (a AgentSnapshot) Model() (string, string) {
	if a.ReportedModel != "" {
		return a.ReportedModel, FromReported
	}
	return a.ConfiguredModel, a.ModelFrom
}

// Thinking 是这次运行的思考档与出处，取法同 Model。
func (a AgentSnapshot) Thinking() (string, string) {
	if a.ReportedThinking != "" {
		return a.ReportedThinking, FromReported
	}
	return a.ConfiguredThinking, a.ThinkingFrom
}

// FromReported 是模型与思考档的出处"执行者回报"（headless.inspect 回读到的实际值）。
const FromReported = "reported"

// ---- Source 登记、来源事件（§6.10） ----

type SourceType string

const (
	SourcePull    SourceType = "pull"
	SourceScript  SourceType = "script"
	SourceWebhook SourceType = "webhook"
	// SourceCapture is the internal source of the retired chat capture (§9.3): its rows stay in the registry only so
	// that history reads the same; nothing creates them any more.
	SourceCapture SourceType = "capture"
)

// IsCaptureSource reports whether a source id is a retired chat-capture source ("capture:<project>"). History only:
// its events are the owner's conversations, readable by the owner alone, and are not grouped by conversation (§9.3).
func IsCaptureSource(id string) bool {
	p, ok := strings.CutPrefix(id, "capture:")
	return ok && p != ""
}

// Source 是来源登记。SourceKind 是能力包规则匹配用的语义类型，内核只当字符串比较。
type Source struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"` // 显示名（§9.1）：登记时给定或由内核按 source_type 生成，实例内不重名
	Type            SourceType `json:"type"`
	SourceKind      string     `json:"source_type,omitempty"`
	Command         string     `json:"command,omitempty"`
	Schedule        string     `json:"schedule,omitempty"`
	Timeout         int        `json:"timeout,omitempty"`
	CredentialsPath string     `json:"credentials_path,omitempty"`
	DedupeDomain    string     `json:"dedupe_domain,omitempty"`
	DefaultProject  string     `json:"default_project"`
	Outbound        Outbound   `json:"outbound"`
	// ContentRetentionDays 是来源原文保留天数；nil 不清理（默认），只在 Web 设（§6.15）。
	ContentRetentionDays *int `json:"content_retention_days,omitempty"`
	// HandlingMode 是本人给来源设的处理方式（§9.3）：HandlingNormal、HandlingRemindOnly、HandlingCreateItem 或 HandlingCalendarOnly。
	HandlingMode string          `json:"handling_mode,omitempty"`
	Config       json.RawMessage `json:"config,omitempty"`
	Cursor       string          `json:"cursor,omitempty"`
	Enabled      bool            `json:"enabled"`
	Stats        json.RawMessage `json:"stats,omitempty"`
}

// Outbound 是来源内容可以送给模型端点的范围，按端点位置分别设置（§6.10、§14.14）。
// 取值 full、excerpt、meta、none；External 为 nil 表示未选择（外部范围没有缺省值）。
type Outbound struct {
	Local    string  `json:"local"`
	External *string `json:"external"`
}

// ValidOutboundScope 报告 s 是否是外发范围的合法取值（full、excerpt、meta、none）。
func ValidOutboundScope(s string) bool {
	switch s {
	case "full", "excerpt", "meta", "none":
		return true
	}
	return false
}

// 来源的处理方式（§9.3）。
const (
	HandlingNormal     = "normal"
	HandlingRemindOnly = "remind_only" // 只口头提醒：进队列但不建建议
	// HandlingCreateItem 是直接立项：处理它的 Agent 提出的建议直接成为进行中的事项，挂到已有事项时同时写一条进展。
	// 只有处理来源的 Agent 的权限卡开了"替我拍板"才能选（§9.3、§14.5）。
	HandlingCreateItem = "create_item"
	// HandlingCalendarOnly 是只上日历：事件只入账并显示在日历页，不经规则、判断与队列，不建建议、不提醒（§9.3）。
	// 只用于语义类型为 calendar 的来源，如订阅的日历。
	HandlingCalendarOnly = "calendar_only"
)

// ConversationWindow is the event type of a conversation window: the messages of one harness session over a
// stretch of time, carried in `items` (§9.2). Every harness exporter emits this one type.
const ConversationWindow = "conversation.window"

// HeaderSessionID is the header a conversation window names its harness session in (§9.2): the kernel leaves out
// windows of sessions that APA itself started (§9.3).
const HeaderSessionID = "Session-Id"

type Disposition string

const (
	DispositionPending  Disposition = "pending"
	DispositionAttached Disposition = "attached"
	DispositionProposed Disposition = "proposed"
	DispositionIgnored  Disposition = "ignored"
	DispositionUnjudged Disposition = "unjudged"
	// DispositionExpired 是超出自动重判时限的未判定事件：不再自动重判、不计入积压，本人仍可转建议或忽略（§9.3）。
	DispositionExpired Disposition = "expired"
	// DispositionDigest 汇入简报的"知会"一节，不建事项、不提醒；DispositionAlerted 已直接提醒本人（§6.10、§9.3）。
	DispositionDigest  Disposition = "digest"
	DispositionAlerted Disposition = "alerted"
	// DispositionReminded 是已在批处理结论里口头提醒过，不建事项；之后仍可补建建议（§9.3）。
	DispositionReminded Disposition = "reminded"
)

// 未判定的原因（§6.10 unjudged_reason）。
const (
	UnjudgedModelUnavailable = "model_unavailable" // 模型未配置或持续不可用：模型恢复后自动重判
	UnjudgedUndecided        = "undecided"         // 只存在于 v0.1 的数据里，新级联不再产生（各级未定留为建议）：读取时视同 model_unavailable，参与自动重判与到期
	UnjudgedOutboundUnset    = "outbound_unset"    // 来源未选外发范围而端点都在外部：选定后自动重判
	UnjudgedRestored         = "restored"          // 本人把旧级联忽略的事件放回积压：只经积压放开重判
	UnjudgedModelsPaused     = "models_paused"     // 本人暂停了模型：同 model_unavailable 参与自动重判与到期，恢复本身不触发重判
	UnjudgedProcessFailed    = "process_failed"    // 来源处理线的批处理重试到上限仍没处理完：只经积压放开重处理，或本人手动处理
)

// DedupeKey 是 (去重域, 事件 id)。
type DedupeKey struct {
	Domain  string `json:"domain"`
	EventID string `json:"event_id"`
}

// DedupeKeyFor 在 Source 未登记去重域时以 source id 作去重域。
func (s Source) DedupeKeyFor(eventID string) DedupeKey {
	d := s.DedupeDomain
	if d == "" {
		d = s.ID
	}
	return DedupeKey{Domain: d, EventID: eventID}
}

type SourceEvent struct {
	ID              string    `json:"id"`
	SourceID        string    `json:"source_id"`
	DedupeKey       DedupeKey `json:"dedupe_key"`
	Type            string    `json:"type"`
	Subject         string    `json:"subject,omitempty"`
	Summary         string    `json:"summary,omitempty"`
	Detail          string    `json:"detail,omitempty"`
	Link            string    `json:"link,omitempty"`
	OccurredAt      time.Time `json:"occurred_at"`
	CorrelationKeys []string  `json:"correlation_keys,omitempty"`
	Sender          string    `json:"sender,omitempty"`
	SenderVerified  bool      `json:"sender_verified"`
	// 统一时间字段（§9.2）：来源给出它自己的到期与起止时间，入站只按它们映射事项的截止与计划日期、时段。
	// 都可选，写法是 YYYY-MM-DD（只到日）或 RFC3339；occurred_at 仍是事件自身的发生时间，不兼任截止。
	DueAt          string      `json:"due_at,omitempty"`
	StartsAt       string      `json:"starts_at,omitempty"`
	EndsAt         string      `json:"ends_at,omitempty"`
	AllDay         bool        `json:"all_day,omitempty"`
	Disposition    Disposition `json:"disposition"`
	Item           string      `json:"item,omitempty"`
	AttachState    string      `json:"attach_state,omitempty"`
	UnjudgedReason string      `json:"unjudged_reason,omitempty"`
	Rejudges       int         `json:"rejudges,omitempty"`
	// v0.2.0：标准事件的可选字段与判断关联（§6.10）。Items 是挂靠或生成的事项 id；来源程序给的聚合消息在 Messages，不进 API。
	Metrics  map[string]float64 `json:"metrics,omitempty"`
	MergeKey string             `json:"merge_key,omitempty"`
	// Version is the version of the subject the event is about, such as a pull request's head commit (§9.2, W29). The
	// kernel only compares it (a flow's new generation, closure fingerprints, effect permits); empty means unknown.
	Version  string         `json:"version,omitempty"`
	Items    []string       `json:"items,omitempty"`
	Judgment string         `json:"judgment,omitempty"`
	Messages []EventMessage `json:"-"`
	// PrevMetrics 是入账那一刻同一序列（来源，第一个关联键，指标名）上一次的取值；序列第一次出现的指标没有条目。
	// 变化类字段条件（changed、crosses_*）据此判断，重启、重判和重放都得到同一结果（§9.2）。
	PrevMetrics map[string]float64 `json:"-"`
	// Queue 是来源处理线的队列状态（§9.3）：空（不在队列）、queued（待处理）、running（处理中）、done（已处理）；
	// QueueLevel 是进队列时的等级：urgent（立即）或 normal（攒批）。
	Queue      string `json:"queue,omitempty"`
	QueueLevel string `json:"queue_level,omitempty"`
}

// EventMessage 是聚合事件 items[] 里的一条消息（§9.2）。图片、文件、语音消息可以没有 Text，附件在 Attachments。
type EventMessage struct {
	Sender      string              `json:"sender"`
	Text        string              `json:"text"`
	At          time.Time           `json:"at"`
	Attachments []MessageAttachment `json:"attachments,omitempty"`
}

// MessageAttachment 是一条消息带的附件：只有元数据，没有内容；Ref 是来源程序自己认得的取回句柄或链接。
type MessageAttachment struct {
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Ref       string `json:"ref,omitempty"`
}

// Body 是这条消息送给模型的正文：文字之后逐个写明附件的类型、名字与媒体类型；不带 Ref，链接只按外发范围随正文走。
func (m EventMessage) Body() string {
	parts := make([]string, 0, 1+len(m.Attachments))
	if t := strings.TrimSpace(m.Text); t != "" {
		parts = append(parts, m.Text)
	}
	for _, a := range m.Attachments {
		desc := []string{"attachment kind=" + a.Kind}
		if a.Name != "" {
			desc = append(desc, fmt.Sprintf("name=%q", a.Name))
		}
		if a.MediaType != "" {
			desc = append(desc, "media_type="+a.MediaType)
		}
		if a.Size > 0 {
			desc = append(desc, fmt.Sprintf("size=%d", a.Size))
		}
		parts = append(parts, "["+strings.Join(desc, " ")+"]")
	}
	if len(parts) == 0 {
		return "[no text, no attachment]"
	}
	return strings.Join(parts, " ")
}

// TrustedSender：缺失或未核实按不在白名单处理（§6.10）。
func (e SourceEvent) TrustedSender() bool { return e.Sender != "" && e.SenderVerified }
