// Package command 是所有写入的统一路径（设计 §7.0）：认证 → 授权 → 校验 → 事务 → 提交后。
// 本包只提供管线与登记表，不含任何业务命令；业务模块登记 Spec，经 Do 执行，不直写对方的数据。
//
// 管线保证：每条命令登记一组（§14.3），授权只在这里判一次；乐观版本与幂等键、链路深度由内核继承（调用方只能指明
// "继承自哪个对象"，写不了数值，输入里出现内核维护字段直接拒绝）；被拒绝的命令在独立事务里留痕。
package command

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// DefaultMaxChainDepth 是链路深度阈值没设过时的初值（§14.9）；生效值取策略的 limits.chain_depth。
const DefaultMaxChainDepth = 8

// Module 是本模块在存储层登记的迁移：对象乐观版本与幂等结果。
var Module = store.Module{Name: "command", Migrations: []store.Migration{{
	Version: 1, Name: "create-version-and-idempotency",
	SQL: `CREATE TABLE command_version (
	object TEXT PRIMARY KEY,
	version INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE command_idem (
	principal TEXT NOT NULL,
	command TEXT NOT NULL,
	key TEXT NOT NULL,
	input_hash TEXT NOT NULL,
	result TEXT NOT NULL,
	version INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (principal, command, key)
) WITHOUT ROWID;`,
}}}

// ---- 第 1 步：认证 ----

// Caller 是认证的结果：操作者与信任级。
type Caller struct {
	Actor domain.Actor
	Level authz.Level
	Kind  auth.Kind // 仅凭据入口有值
	// Credential 是凭据 id，仅凭据入口有值（Actor.Principal 在绑定执行者时是执行者 id）。
	Credential string
	// CredentialAgentID 是凭据绑定的另一份声明（同一程序隔离另写的那份，§14.5），仅凭据入口有值；空表示就是所属程序的声明。
	CredentialAgentID string
	// CredentialHarness 是凭据所属程序；没有绑定另一份声明的凭据按它取权限卡（不改投递路由）。
	CredentialHarness string
	// Unattended 为真表示按后台口径判（§14.6、§14.9，决定 108）：钥匙所属的 Agent 此刻有 APA 拉起的在途运行。
	// 由认证层按账本里的运行记录判定（executors.MainSessionFallback），调用方不能自报。
	Unattended bool
	// RunDepth 只在 Unattended 时有意义：该 Agent 在途运行里最大的链路深度，这段时间发出的命令据它继承（§14.9）。
	RunDepth int
	// Runs 只在 Unattended 时有值：该 Agent 此刻在途的运行（读取不指明事项时默认读它们的目标事项，§11.6）。
	Runs []domain.Run
	// Fresh 只有 Web 本人有值：会话刚再输过一次口令，后果较大的组与只有本人的事要求它（§14.3）。
	Fresh bool
	// Internal 与 SourceScopes 只有凭据入口有值（§14.2、§14.14）：内部钥匙读来源内容不受档位限制；
	// 外部钥匙只读 SourceScopes 里列出的来源（来源 id → full/excerpt/meta），不在表里即不给。
	Internal     bool
	SourceScopes map[string]string
}

// External 报告调用者是否按外部钥匙读来源内容：只有凭据入口（token、ext、webhook）而且钥匙不是内部的才是。
// Web 本人与内核自己的入口没有 Kind，一律按内部。
func (c Caller) External() bool { return c.Kind != "" && !c.Internal }

// Agent 是调用者所属的 Agent（声明，权限卡的键）：凭据绑定的声明，没有绑定取凭据所属程序；都没有为空（默认卡）。
func (c Caller) Agent() string {
	if c.CredentialAgentID == "" {
		return c.CredentialHarness
	}
	return c.CredentialAgentID
}

// Identity 在事务内把请求携带的凭据确定为 Caller。
type Identity interface {
	Authenticate(tx *store.Tx) (Caller, error)
}

// Bearer 是长期凭据入口（token、ext 密钥、webhook 密钥）。
type Bearer struct {
	Auth   *auth.Auth
	Secret string
	Origin auth.Origin
}

func (b Bearer) Authenticate(tx *store.Tx) (Caller, error) {
	c, err := b.Auth.Resolve(tx, b.Secret)
	if err != nil {
		return Caller{}, err
	}
	return CallerOf(c, b.Origin), nil
}

// CallerOf 是长期凭据 c 认证出的 Caller：操作者主语（绑定执行者的 worker 为执行者 id，其余为凭据 id）、
// 信任级与所属 Agent 的依据都只在这里定；权限卡切换预演按同一函数把旧事件的操作者归到 Agent。
func CallerOf(c auth.Credential, o auth.Origin) Caller {
	l := authz.LevelWorker
	switch c.Kind {
	case auth.Observer:
		l = authz.LevelObserver
	case auth.Delegate:
		l = authz.LevelDelegate
	}
	return Caller{Actor: c.Actor(o), Level: l, Kind: c.Kind, Credential: c.ID, CredentialAgentID: c.AgentID, CredentialHarness: c.Harness,
		Internal: c.Audience == auth.AudienceInternal, SourceScopes: c.SourceScopes}
}

// Trusted 是内核内部与已由其他模块核实的入口：Web 本人会话、时钟、规则。
// 构造者负责先完成它自己的校验；本包只拒绝没有操作者的情况。
type Trusted Caller

func (t Trusted) Authenticate(*store.Tx) (Caller, error) {
	if t.Actor.Principal == "" {
		return Caller{}, domain.NewError(domain.CodeUnauthenticated, "caller has no principal", "authenticate and retry")
	}
	return Caller(t), nil
}

// ---- 链路深度（§14.9） ----

// ChainMode 说明本命令如何得到链路深度。
type ChainMode int

const (
	ChainAuto    ChainMode = iota // 零值：调用方未指明，由管线按调用者与命令推定（resolveDepth）
	ChainInherit                  // 规则动作：继承来源对象并加一
	ChainKeep                     // 提问、定时、挂靠消息：继承不加
)

// Chain 指明深度来源对象；深度数值只由内核从账本里该对象最近一条事件读取。
// 对外入口不填它，深度由 resolveDepth 按调用者与命令推定。
type Chain struct {
	Mode ChainMode
	From string
}

// ---- 请求与登记 ----

// Request 是一次命令调用。Input 是调用方可写的 JSON；Chain 只给进程内的调用方（规则、时钟、回执处理），
// 对外传输层不应把它暴露给请求体。
type Request struct {
	Identity      Identity
	Command       string
	Input         json.RawMessage
	IdemKey       string // 空表示不要求幂等
	ExpectVersion *int64 // 空表示不检查
	Chain         Chain
	RuleID        string // 自动动作（规则）的授权依据
	Owner         string
	WebURL        string
	// Preflight 为真时只跑到校验为止：认证、授权与 Validate 通过则返回空结果，不写账本（授权被拒的留痕照常）。
	// 给"先做一件耗时的事、再提交命令"的调用方用，让没有权限的调用者触发不了那件事（取回附件，§7.6）。
	Preflight bool
}

// Ctx 是 Apply 的上下文。
type Ctx struct {
	Tx         *store.Tx
	Caller     Caller
	Input      json.RawMessage
	Object     authz.Object
	ChainDepth int
	Basis      *domain.Basis
	// Group 是本次实际适用的组（按状态变化归组的命令由 GroupFor 给出）。
	Group  authz.Group
	now    func() time.Time
	seqs   []int64
	events []domain.Event
}

// Now 返回本次命令的时刻，业务写入的时间戳取它；一条命令内恒定，所以与 Emit 缺省的事件时间相同。
func (c *Ctx) Now() time.Time { return c.now() }

// Events 返回本次命令到目前为止追加的事件（含序号），供同事务回调识别发生了什么。
func (c *Ctx) Events() []domain.Event { return c.events }

// Emit 在同一事务内追加事件。Actor、ChainDepth、Basis（谁、凭什么）一律由内核覆盖，调用方写不了。
func (c *Ctx) Emit(e domain.Event) (int64, error) {
	e.Actor, e.ChainDepth, e.Basis = c.Caller.Actor, c.ChainDepth, c.Basis
	return c.append(e)
}

// EmitAs 在同一事务内以内核自己的名义追加事件：actor 与 basis 由调用的内核模块给定（内置规则的自动动作，
// 如回执里库内链接的自动登记，操作者是 system，§7.5），不是命令的调用者。链路深度照旧由内核维护。
func (c *Ctx) EmitAs(actor domain.Actor, basis *domain.Basis, e domain.Event) (int64, error) {
	e.Actor, e.ChainDepth, e.Basis = actor, c.ChainDepth, basis
	return c.append(e)
}

func (c *Ctx) append(e domain.Event) (int64, error) {
	if e.At.IsZero() {
		e.At = c.now()
	}
	seq, err := eventlog.Append(c.Tx, e)
	if err == nil {
		e.Seq = seq
		c.seqs = append(c.seqs, seq)
		c.events = append(c.events, e)
	}
	return seq, err
}

// Spec 登记一个命令。
type Spec struct {
	Name   string
	Action authz.Action
	// Actions 非空时取代 Action：依调用者与对象给出需要逐一通过的授权动作（如"改自己的事项"加"校验执行者"）；
	// 第一个被拒绝的动作决定结果。
	Actions func(tx *store.Tx, c Caller, o authz.Object, in json.RawMessage) []authz.Action
	// Object 在事务内据账本解析授权对象；对象的所有字段来自账本，不来自 Input。
	Object func(tx *store.Tx, in json.RawMessage) (authz.Object, error)
	// Refine 非空时在 Object 之后、授权之前调用，补上只有调用者才能确定的对象字段
	// （如随委派新登记的执行者的 harness 取调用方报告的值）；字段仍只来自账本与凭据。
	Refine func(tx *store.Tx, c Caller, o *authz.Object, in json.RawMessage) error
	// Validate 校验 kind 的 spec schema、阶段进入约束等；可为空。
	Validate func(tx *store.Tx, o authz.Object, in json.RawMessage) error
	// Apply 更新投影并经 Emit 追加事件；返回值序列化为结果，幂等重放时原样返回。
	Apply func(c *Ctx) (any, error)
	// ChannelAnswer 非空时（ActionChannelAnswer），管线用返回的渠道与回答人填授权请求以查回答人名单；
	// 渠道与回答人只能据账本与凭据得出，不来自对象之外的声明。
	ChannelAnswer func(tx *store.Tx, c Caller, in json.RawMessage) (channel, sender, webURL string, err error)
	// Group 是命令所属的组（§14.3、附录 B.1），必填。判定只在管线一处，命令体内不重复。
	Group authz.Group
	// GroupFor 非空时取代 Group：按状态变化归组（如离开"建议"是替我拍板）；只据账本与输入得出。
	GroupFor func(tx *store.Tx, c Caller, o authz.Object, in json.RawMessage) (authz.Group, error)
	// NoWebReauth exempts a routine GroupAgents command from the Web 10-minute password re-entry gate (§14.3);
	// Agent permission cards and non-GroupAgents groups are unaffected.
	NoWebReauth bool
	// Page 是这个动作所在的 Web 页面（如 /settings/agents），被拒时作为本人直接做这件事的链接返回。
	Page string
	// PageFor 非空时取代 Page：按输入或对象给出所在的 Web 页面；只据账本与输入得出。
	PageFor func(tx *store.Tx, o authz.Object, in json.RawMessage) string
	// Receipt 标记回执与捕获类命令（§14.5 失败可见）：它们多由插件异步发起、对模型不可见，
	// 内核可达但拒绝（退出码 2、4、23）时，管线在独立事务里另记 health.alert。
	Receipt bool
	// Unbounded 为真时不受链路深度阈值限制（§14.9）：回报与随它收尾父事项只是把已做完的结果写回，拦下只会让结果丢失，
	// 止不住连锁；连锁的下一步（规则、再派）各自照常判阈值。深度照样记。
	Unbounded bool
	// KeepVersion 为真时不改授权对象的版本：命令写的是挂在对象名下的附属记录（如委派记录），对象本身不变，
	// 事项的版本仍等于它的事项事件条数（投影可由事件折叠重建）。
	KeepVersion bool
	// RequireVersion 为真时必须带 ExpectVersion。
	RequireVersion bool
	// Kinds 是允许调用的 ext/webhook 凭据种类；默认这两类凭据不能调用。
	Kinds []auth.Kind
}

// Result 是命令结果。
type Result struct {
	Value    json.RawMessage
	Version  int64 // 对象写入后的版本；无对象为 0
	Seqs     []int64
	Replayed bool // 幂等键命中，返回首次结果，未重复写入
}

// Commit 在提交后交给内部消费者（事件规则、触达、订阅等待方）。
type Commit struct {
	Command string
	Actor   domain.Actor
	Object  string
	Seqs    []int64
	Input   json.RawMessage // 命令输入与结果：没有对象 id 的命令（新建、按仓库检查）靠它定位
	Value   json.RawMessage
}

// ReceiptKind 是回执与捕获被拒绝的 health.alert 的 payload.kind。
const ReceiptKind = "receipt"

// Rejection 是一次被拒绝的命令，交给 OnReject 回调在记 command.rejected 的同一事务里处理。
type Rejection struct {
	Command string
	Actor   domain.Actor
	Object  string // 授权对象的 id；新建类命令没有对象为空
	Exit    int
	Why     string
	At      time.Time
}

// Executor 持有登记表与存储。
type Executor struct {
	st            *store.Store
	now           func() time.Time
	MaxChainDepth int

	mu    sync.RWMutex
	specs map[string]Spec
	subs  []func(Commit)
	inTx  []func(*Ctx) error
	onRej []func(*store.Tx, Rejection) error
}

// New 返回 Executor；now 为 nil 时用系统时钟。
func New(st *store.Store, now func() time.Time) *Executor {
	if now == nil {
		now = clock.Now
	}
	return &Executor{st: st, now: now, MaxChainDepth: DefaultMaxChainDepth, specs: map[string]Spec{}}
}

// Now 是命令落账用的时钟（事件的 at 取它）：要与事件时刻比较的调用方（如撤销窗口）用同一个时钟。
func (x *Executor) Now() time.Time { return x.now() }

// Register 登记命令；名称重复、缺 Apply/Object 或没有登记组会被拒绝。
func (x *Executor) Register(s Spec) error {
	if s.Name == "" || s.Apply == nil || s.Object == nil {
		return fmt.Errorf("command: spec %q needs name, Object and Apply", s.Name)
	}
	if s.Group == "" {
		return fmt.Errorf("command: spec %q has no group", s.Name)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, ok := x.specs[s.Name]; ok {
		return fmt.Errorf("command: %q already registered", s.Name)
	}
	x.specs[s.Name] = s
	return nil
}

// Group 返回已登记命令的组（按状态变化归组的命令返回它的基础组），供对照测试与权限页使用。
func (x *Executor) Group(name string) (authz.Group, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	s, ok := x.specs[name]
	return s.Group, ok
}

// Groups 返回全部已登记命令的组，键是命令名。
func (x *Executor) Groups() map[string]authz.Group {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make(map[string]authz.Group, len(x.specs))
	for n, s := range x.specs {
		out[n] = s.Group
	}
	return out
}

// Allowed 在已有事务里判一次 caller 能不能对 input 执行命令 name（与管线第 2 步同一份判定：对象、按状态归组、权限卡），
// 不校验输入、不写账本、不留痕。注入里"这件能不能替办"用它，和真去做时的结论一致（§11.6）。
func (x *Executor) Allowed(tx *store.Tx, c Caller, name string, input json.RawMessage) error {
	x.mu.RLock()
	spec, ok := x.specs[name]
	x.mu.RUnlock()
	if !ok {
		return domain.NewError(domain.CodeNotFound, "command "+name+" is not registered", "report this as a kernel bug")
	}
	obj, err := spec.Object(tx, input)
	if err != nil {
		return err
	}
	if spec.Refine != nil {
		if err := spec.Refine(tx, c, &obj, input); err != nil {
			return err
		}
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	group := spec.Group
	if spec.GroupFor != nil {
		if group, err = spec.GroupFor(tx, c, obj, input); err != nil {
			return err
		}
	}
	actions := []authz.Action{spec.Action}
	if spec.Actions != nil {
		actions = spec.Actions(tx, c, obj, input)
	}
	agent := c.Agent()
	page := resolvePage(spec, tx, obj, input)
	for _, act := range actions {
		ar := authz.Request{Actor: c.Actor, Level: c.Level, Action: act, Group: group, Object: obj, Fresh: c.Fresh,
			NoWebReauth: spec.NoWebReauth,
			Agent:       agent, Card: pol.Card(agent), Now: x.now(), Page: page}
		if d := authz.Decide(pol, ar); d.Err != nil {
			return d.Err
		}
	}
	return nil
}

// Store 返回执行器所用的账本，供只持有执行器的路由读取。
func (x *Executor) Store() *store.Store { return x.st }

// OnCommit 登记提交后的消费者；按登记顺序同步调用，重放与被拒绝的命令不触发。
func (x *Executor) OnCommit(f func(Commit)) {
	x.mu.Lock()
	x.subs = append(x.subs, f)
	x.mu.Unlock()
}

// InTx 登记同事务回调：命令的 Apply 成功后、提交前，按登记顺序在同一写事务里调用；
// 返回错误则整个命令回滚。供需要与命令原子落账的模块使用（如回答与续接 Run 入队）；
// 链路超限只记录不派发的命令、重放与被拒绝的命令不触发。回调不得另开事务，也不得发起外呼。
func (x *Executor) InTx(f func(*Ctx) error) {
	x.mu.Lock()
	x.inTx = append(x.inTx, f)
	x.mu.Unlock()
}

// OnReject 登记拒绝回调：被拒绝的命令（只有本人 20、执行者 21、权限卡 23、范围外 4）在记 command.rejected 之后、
// 同一事务里按登记顺序调用，返回错误则拒绝留痕一并回滚。供事项转 needs_input 等"依据不足不静默"的处理（§14.5）。
// 回调不得另开事务，也不得发起外呼。
func (x *Executor) OnReject(f func(*store.Tx, Rejection) error) {
	x.mu.Lock()
	x.onRej = append(x.onRej, f)
	x.mu.Unlock()
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

// 内核维护字段：任何层级出现都拒绝。ext 与 spec 子树是用户数据，不扫描。
var kernelFields = []string{"chain_depth", "version", "seq", "unattended", "risk_class", "screening_pending", "basis"}

// foldIn 与 encoding/json 的键匹配一致（大小写不敏感，含 Kelvin 符号等 Unicode 折叠），否则变体键能绕过防写。
func foldIn(k string, set ...string) bool {
	for _, f := range set {
		if strings.EqualFold(k, f) {
			return true
		}
	}
	return false
}

func scanKernelFields(v any) string {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if foldIn(k, kernelFields...) {
				return k
			}
			if foldIn(k, "ext", "spec") {
				continue
			}
			if f := scanKernelFields(c); f != "" {
				return f
			}
		}
	case []any:
		for _, c := range t {
			if f := scanKernelFields(c); f != "" {
				return f
			}
		}
	}
	return ""
}

func checkInput(in json.RawMessage) error {
	if len(bytes.TrimSpace(in)) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(in, &v); err != nil {
		return invalid("input is not valid JSON")
	}
	if f := scanKernelFields(v); f != "" {
		return invalid("field " + f + " is maintained by the kernel and cannot be written")
	}
	return nil
}

// rejected 携带需要在独立事务里留痕的拒绝事件。
type rejected struct {
	err error
	ev  domain.Event
}

// trace 记下管线走到哪一步得到的操作者与对象，供失败后的留痕使用。
type trace struct {
	actor domain.Actor
	obj   string
}

func exitOf(err error) int {
	var de *domain.Error
	if errors.As(err, &de) {
		return de.ExitCode()
	}
	return domain.ExitUnclassified
}

// overDepth 是链路深度超过阈值：命令不生效、返回错误，健康告警在独立事务里记（§14.9）。
type overDepth struct {
	err error
	ev  domain.Event
}

func (o *overDepth) Error() string { return o.err.Error() }

// ChainLimit 是 p 下生效的链路深度阈值：策略的 limits.chain_depth，没设过取 MaxChainDepth。
func (x *Executor) ChainLimit(p policy.Policy) int { return p.Limits.Chain(x.MaxChainDepth) }

// ChainLimitNow 读当前策略给出生效的链路深度阈值；读不出时取 MaxChainDepth。
func (x *Executor) ChainLimitNow(ctx context.Context) int {
	limit := x.MaxChainDepth
	_ = x.st.View(ctx, func(tx *store.Tx) error {
		_, p, err := policy.Current(tx)
		if err == nil {
			limit = x.ChainLimit(p)
		}
		return err
	})
	return limit
}

func (r *rejected) Error() string { return r.err.Error() }
func (r *rejected) Unwrap() error { return r.err }

// Do 执行一次命令：五步在同一写事务里完成（提交后消费者除外）。失败整体回滚；
// 只有本人、执行者、权限卡、范围外的拒绝另开事务记 command.rejected。
func (x *Executor) Do(ctx context.Context, req Request) (Result, error) {
	x.mu.RLock()
	spec, ok := x.specs[req.Command]
	x.mu.RUnlock()
	if !ok {
		return Result{}, invalid("unknown command " + req.Command)
	}
	if req.Identity == nil {
		return Result{}, domain.NewError(domain.CodeUnauthenticated, "no credential", "authenticate and retry")
	}
	var (
		res    Result
		commit Commit
		tr     trace
	)
	ctx = store.WithCommand(ctx, req.Command)
	err := x.st.Update(ctx, func(tx *store.Tx) error {
		var err error
		res, commit, err = x.pipeline(tx, spec, req, &tr)
		return err
	})
	if err == errPreflight {
		return Result{}, nil
	}
	if od, ok := err.(*overDepth); ok {
		if rerr := x.st.Update(ctx, func(tx *store.Tx) error { _, err := eventlog.Append(tx, od.ev); return err }); rerr != nil {
			return Result{}, fmt.Errorf("command: record chain depth alert: %w (original: %v)", rerr, od.err)
		}
		return Result{}, od.err
	}
	if err != nil {
		rj, isRej := err.(*rejected)
		orig := err
		if isRej {
			orig = rj.err
		}
		code := exitOf(orig)
		alert := spec.Receipt && (code == domain.ExitUsage || code == domain.ExitPermissionDenied || code == domain.ExitBasisRequired)
		if !isRej && !alert {
			return Result{}, err
		}
		if rerr := x.st.Update(ctx, func(tx *store.Tx) error { return x.recordRejection(tx, spec, tr, rj, orig, alert) }); rerr != nil {
			return Result{}, fmt.Errorf("command: record rejection: %w (original: %v)", rerr, orig)
		}
		return Result{}, orig
	}
	if !res.Replayed {
		x.mu.RLock()
		subs := append([]func(Commit){}, x.subs...)
		x.mu.RUnlock()
		for _, f := range subs {
			f(commit)
		}
	}
	return res, nil
}

// recordRejection 在同一事务里写 command.rejected、跑拒绝回调、记回执与捕获的 health.alert（§14.5）。
func (x *Executor) recordRejection(tx *store.Tx, spec Spec, tr trace, rj *rejected, orig error, alert bool) error {
	why, reason, detail := orig.Error(), domain.Code(""), ""
	var de *domain.Error
	if errors.As(orig, &de) {
		why, reason, detail = de.Why, de.Code, de.Reason
	}
	code, at := exitOf(orig), x.now()
	if rj != nil {
		if _, err := eventlog.Append(tx, rj.ev); err != nil {
			return err
		}
		x.mu.RLock()
		hooks := append([]func(*store.Tx, Rejection) error{}, x.onRej...)
		x.mu.RUnlock()
		for _, f := range hooks {
			if err := f(tx, Rejection{Command: spec.Name, Actor: rj.ev.Actor, Object: tr.obj, Exit: code, Why: why, At: at}); err != nil {
				return err
			}
		}
	}
	if !alert {
		return nil
	}
	obj := tr.obj
	if obj == "" {
		obj = spec.Name
	}
	_, err := eventlog.Append(tx, domain.Event{Type: domain.EvHealthAlert, Object: obj, Actor: tr.actor, At: at,
		Reason:  spec.Name + " rejected: " + why,
		Payload: mustJSON(map[string]any{"kind": ReceiptKind, "command": spec.Name, "exit": code, "code": reason, "reason": detail, "why": why})})
	return err
}

func (x *Executor) pipeline(tx *store.Tx, spec Spec, req Request, tr *trace) (Result, Commit, error) {
	// 1 认证
	caller, err := req.Identity.Authenticate(tx)
	if err != nil {
		return Result{}, Commit{}, err
	}
	tr.actor = caller.Actor
	if (caller.Kind == auth.Ext || caller.Kind == auth.Webhook) && !kindAllowed(spec, caller.Kind) {
		return Result{}, Commit{}, domain.NewError(domain.CodePermissionDenied, "credential kind cannot call this command", "use an owner or agent credential")
	}
	// 2 授权
	if err := checkInput(req.Input); err != nil {
		return Result{}, Commit{}, err
	}
	obj, err := spec.Object(tx, req.Input)
	if err != nil {
		return Result{}, Commit{}, err
	}
	tr.obj = obj.ID
	if spec.Refine != nil {
		if err := spec.Refine(tx, caller, &obj, req.Input); err != nil {
			return Result{}, Commit{}, err
		}
	}
	pv, pol, err := policy.Current(tx)
	if err != nil {
		return Result{}, Commit{}, err
	}
	actions := []authz.Action{spec.Action}
	if spec.Actions != nil {
		actions = spec.Actions(tx, caller, obj, req.Input)
	}
	var channel, sender string
	webURL := req.WebURL
	if spec.ChannelAnswer != nil {
		var w string
		if channel, sender, w, err = spec.ChannelAnswer(tx, caller, req.Input); err != nil {
			return Result{}, Commit{}, err
		}
		if w != "" {
			webURL = w
		}
	}
	group := spec.Group
	if spec.GroupFor != nil {
		if group, err = spec.GroupFor(tx, caller, obj, req.Input); err != nil {
			return Result{}, Commit{}, err
		}
	}
	agent := caller.Agent()
	card := pol.Card(agent)
	now := x.now()
	page := resolvePage(spec, tx, obj, req.Input)
	for _, act := range actions {
		ar := authz.Request{Actor: caller.Actor, Level: caller.Level, Action: act, Group: group, Object: obj, Fresh: caller.Fresh,
			NoWebReauth: spec.NoWebReauth,
			Agent:       agent, Card: card, Now: now, Owner: req.Owner, WebURL: webURL, Page: page, Channel: channel, Sender: sender}
		d := authz.Decide(pol, ar)
		if d.Err == nil {
			continue
		}
		if ev, ok := authz.RejectionEvent(ar, d); ok {
			ev.At = x.now()
			if ev.Object == "" { // 新建类命令没有对象：拒绝事件记在命令名下
				ev.Object = spec.Name
			}
			if caller.Actor.Via == domain.ViaRule {
				ev.Basis = &domain.Basis{PolicyVersion: pv, RuleID: req.RuleID, Via: domain.BasisRule}
			}
			return Result{}, Commit{}, &rejected{err: d.Err, ev: ev}
		}
		return Result{}, Commit{}, d.Err
	}
	// 3 校验：幂等 → 乐观版本 → 命令自身约束
	hash := sha256.Sum256(req.Input)
	inHash := hex.EncodeToString(hash[:])
	if strings.HasPrefix(req.IdemKey, DefaultsKeyPrefix) && caller.Actor.Type != domain.ActorSystem {
		return Result{}, Commit{}, domain.NewError(domain.CodeInvalidRequest, "idempotency keys starting with "+DefaultsKeyPrefix+" are reserved for the kernel", "use another key")
	}
	if req.IdemKey != "" {
		if prev, ok, err := loadIdem(tx, caller.Actor.Principal, spec.Name, req.IdemKey); err != nil {
			return Result{}, Commit{}, err
		} else if ok {
			if prev.inputHash != inHash {
				return Result{}, Commit{}, domain.NewError(domain.CodeConflict, "idempotency key was used with different input", "use a new key for a different request")
			}
			return Result{Value: json.RawMessage(prev.result), Version: prev.version, Replayed: true}, Commit{}, nil
		}
	}
	var cur int64
	if obj.ID != "" {
		if cur, err = loadVersion(tx, obj.ID); err != nil {
			return Result{}, Commit{}, err
		}
	}
	if spec.RequireVersion && req.ExpectVersion == nil {
		return Result{}, Commit{}, invalid("expected version is required")
	}
	if req.ExpectVersion != nil {
		if obj.ID == "" {
			return Result{}, Commit{}, invalid("expected version needs an object")
		}
		if *req.ExpectVersion != cur {
			return Result{}, Commit{}, domain.NewError(domain.CodeConflict, fmt.Sprintf("object is at version %d, not %d", cur, *req.ExpectVersion), "re-read the object and retry")
		}
	}
	if spec.Validate != nil {
		if err := spec.Validate(tx, obj, req.Input); err != nil {
			return Result{}, Commit{}, err
		}
	}
	if req.Preflight {
		return Result{}, Commit{}, errPreflight
	}
	// 规则动作必须继承（§14.9）；只有本人显式发起才开新链路。
	if caller.Actor.Via == domain.ViaRule && req.Chain.Mode == ChainAuto {
		return Result{}, Commit{}, invalid("rule action must inherit chain depth from a source object")
	}
	depth, err := resolveDepth(tx, spec, caller, obj, req.Chain)
	if err != nil {
		return Result{}, Commit{}, err
	}
	if caller.Actor.Via == domain.ViaRule && req.RuleID == "" {
		return Result{}, Commit{}, invalid("rule action requires a rule id")
	}
	basis := &domain.Basis{PolicyVersion: pv, RuleID: req.RuleID, Via: basisVia(caller, spec, group), Command: spec.Name, Tier: string(group), Agent: caller.Agent()}
	at := x.now()
	c := &Ctx{Tx: tx, Caller: caller, Input: req.Input, Object: obj, ChainDepth: depth, Basis: basis, Group: group,
		now: func() time.Time { return at }}
	// 4 事务
	var out Result
	var value any
	// 超阈值：命令不生效，返回明确的错误，健康告警（健康类投递由 kernel/health 据它统一产出）在独立事务里记。
	// 本人在 Web 的操作照常生效：深度照样沿用，但本人就是熔断后的处理者，拦下他会让被熔断的事项既改不了也放弃不了。
	// 只读（查看组）与回报不受限：它们不延长连锁。
	if limit := x.ChainLimit(pol); depth > limit && caller.Level != authz.LevelWeb && group != authz.GroupView && !spec.Unbounded {
		e := domain.NewError(domain.CodeConflict, fmt.Sprintf("chain depth %d is over the limit %d; nothing was written", depth, limit),
			"stop and tell the owner; the limit is under Settings › Agent")
		e.Reason = domain.ReasonChainDepthExceeded
		return Result{}, Commit{}, &overDepth{err: e, ev: domain.Event{Type: domain.EvHealthAlert, Object: objectOrCommand(obj, spec), Actor: caller.Actor,
			Reason: "chain depth exceeded", ChainDepth: depth, At: at, Basis: basis,
			Payload: mustJSON(map[string]any{"command": spec.Name, "chain_depth": depth, "threshold": limit})}}
	}
	{
		if value, err = spec.Apply(c); err != nil {
			return Result{}, Commit{}, err
		}
		out.Version = cur
		if obj.ID != "" && !spec.KeepVersion {
			out.Version = cur + 1
			if _, err := tx.Exec(`INSERT INTO command_version (object, version) VALUES (?, ?)
				ON CONFLICT(object) DO UPDATE SET version = excluded.version`, obj.ID, out.Version); err != nil {
				return Result{}, Commit{}, err
			}
		}
		x.mu.RLock()
		hooks := append([]func(*Ctx) error{}, x.inTx...)
		x.mu.RUnlock()
		for _, f := range hooks {
			if err := f(c); err != nil {
				return Result{}, Commit{}, err
			}
		}
		if len(hooks) > 0 && obj.ID != "" { // 回调可能又改了对象（Bump），返回给调用方的版本取最新
			if out.Version, err = loadVersion(tx, obj.ID); err != nil {
				return Result{}, Commit{}, err
			}
		}
	}
	if out.Value, err = json.Marshal(value); err != nil {
		return Result{}, Commit{}, err
	}
	out.Seqs = c.seqs
	var live []int64 // 提交后回调只看"现场"事件：导入事件不进任何自动化（§6.7）
	for _, e := range c.events {
		if e.Imported == "" {
			live = append(live, e.Seq)
		}
	}
	if req.IdemKey != "" {
		if _, err := tx.Exec(`INSERT INTO command_idem (principal, command, key, input_hash, result, version, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			caller.Actor.Principal, spec.Name, req.IdemKey, inHash, string(out.Value), out.Version, x.now().UnixNano()); err != nil {
			return Result{}, Commit{}, err
		}
	}
	if spec.Receipt { // 每次成功都留一个"最近成功"标记，供回执与捕获告警清除（不依赖调用方带幂等键）
		if _, err := tx.Exec(`INSERT INTO command_idem (principal, command, key, input_hash, result, version, created_at) VALUES (?, ?, ?, '', '', 0, ?)
			ON CONFLICT(principal, command, key) DO UPDATE SET created_at = excluded.created_at`,
			caller.Actor.Principal, spec.Name, lastOKKey, x.now().UnixNano()); err != nil {
			return Result{}, Commit{}, err
		}
	}
	return out, Commit{Command: spec.Name, Actor: caller.Actor, Object: obj.ID, Seqs: live, Input: req.Input, Value: out.Value}, nil
}

// basisVia 是事件的"凭什么"（§14.3 审计）：Agent 做默认卡之外的组记为凭权限卡（allowance）。
func basisVia(c Caller, spec Spec, g authz.Group) string {
	switch {
	case c.Level == authz.LevelWeb:
		return domain.BasisOwnerWeb
	case spec.Action == authz.ActionChannelAnswer:
		return domain.BasisOwnerChannel
	case c.Actor.Via == domain.ViaRule:
		return domain.BasisRule
	case c.Actor.Type == domain.ActorSystem:
		return ""
	case g.OnCard() && g != authz.GroupView && g != authz.GroupOrganize && g != authz.GroupSourceEvents:
		return domain.BasisAllowance
	}
	return domain.BasisOrganize
}

// errPreflight 让预检在校验通过后回滚事务；Do 把它当作成功。
var errPreflight = errors.New("command: preflight passed")

// lastOKKey 是 Receipt 命令"最近成功"标记的键；含 NUL，HTTP 头与 CLI 参数都带不出来，不会与调用方的幂等键冲突。
const lastOKKey = "\x00last-ok"

func objectOrCommand(o authz.Object, s Spec) string {
	if o.ID != "" {
		return o.ID
	}
	return s.Name
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // 只用于固定结构，不会失败
	}
	return b
}

func kindAllowed(s Spec, k auth.Kind) bool {
	for _, a := range s.Kinds {
		if a == k {
			return true
		}
	}
	return false
}

type idemRow struct {
	inputHash, result string
	version           int64
}

// Recorded reports whether principal already ran command with the idempotency key key: a caller handed the same result
// again after a restart checks it when it can no longer rebuild the same input.
func Recorded(tx *store.Tx, principal, command, key string) (bool, error) {
	_, ok, err := loadIdem(tx, principal, command, key)
	return ok, err
}

func loadIdem(tx *store.Tx, principal, command, key string) (idemRow, bool, error) {
	r, err := tx.Query("SELECT input_hash, result, version FROM command_idem WHERE principal = ? AND command = ? AND key = ?", principal, command, key)
	if err != nil {
		return idemRow{}, false, err
	}
	defer r.Close()
	if !r.Next() {
		return idemRow{}, false, r.Err()
	}
	var row idemRow
	err = r.Scan(&row.inputHash, &row.result, &row.version)
	return row, err == nil, err
}

// SucceededSince 报告 principal 是否在 at 及之后成功执行过 command（Receipt 命令每次成功都更新一条标记，与调用方是否带幂等键无关；复用 command_idem，不新增存储）。
// 回执与捕获被拒绝的健康告警据此清除（§15.2）。
func SucceededSince(tx *store.Tx, principal, command string, at time.Time) (bool, error) {
	r, err := tx.Query("SELECT 1 FROM command_idem WHERE principal = ? AND command = ? AND created_at >= ? LIMIT 1", principal, command, at.UnixNano())
	if err != nil {
		return false, err
	}
	defer r.Close()
	ok := r.Next()
	return ok, r.Err()
}

// DefaultsKeyPrefix starts the idempotency keys of the kernel's one-off defaults (they are never purged, ExpireIdem).
// Only system callers may use it; any other caller's key with it is refused, so no outside key is kept for good.
const DefaultsKeyPrefix = "defaults:"

// ExpireIdem deletes idempotency records written before cut and returns how many: a retry of the same request
// within that window still gets the first result. Kept for good: the receipt success markers (lastOKKey, read by
// SucceededSince) and the kernel's one-off defaults (keys "defaults:…", which stop a startup default from being
// applied again after the owner changed it, §16.5).
func ExpireIdem(tx *store.Tx, cut time.Time) (int64, error) {
	return tx.Exec(`DELETE FROM command_idem WHERE created_at < ? AND key <> ? AND key NOT LIKE ?`, cut.UnixNano(), lastOKKey, DefaultsKeyPrefix+"%")
}

// Version 返回对象当前版本，没有写入过为 0。
func Version(tx *store.Tx, object string) (int64, error) { return loadVersion(tx, object) }

// Bump 把对象版本加一并返回新版本。命令管线之外在自己事务里改对象的内部入口（如时钟处理器）用它，
// 使乐观版本仍只有一个来源；命令内部不要调用，管线已经加过。
func Bump(tx *store.Tx, object string) (int64, error) {
	cur, err := loadVersion(tx, object)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO command_version (object, version) VALUES (?, ?)
		ON CONFLICT(object) DO UPDATE SET version = excluded.version`, object, cur+1); err != nil {
		return 0, err
	}
	return cur + 1, nil
}

func loadVersion(tx *store.Tx, object string) (int64, error) {
	r, err := tx.Query("SELECT version FROM command_version WHERE object = ?", object)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var v int64
	if r.Next() {
		err = r.Scan(&v)
	} else {
		err = r.Err()
	}
	return v, err
}

// resolveDepth 得出本命令的链路深度（§14.9）。继承规则只在这里：
//   - 按后台口径判的调用（Caller.Unattended：钥匙所属的 Agent 有 APA 拉起的在途运行）一律继承自在途运行并加一。
//     基数取运行记录的深度（拉起时已按规则加过一），不取目标事项最近一条事件，否则同一运行连写几次就把深度推高；
//   - 进程内调用方指明了来源（规则、时钟、挂靠消息）：按来源对象最近一条事件；
//   - 未指明（对外入口都如此）：本人发起的派活开始新链路——Web 上的本人，或持 delegate 钥匙的会话（本人直接对话的主会话）；
//     其余命令沿用对象当前深度，回执、提问与回答都不清零。新建的对象还没有事件，从 0 开始。
//
// 判据只看钥匙与账本里的运行记录，不看调用方自报的会话或提示词：规则带 ViaRule 且必须指明来源；delegate 钥匙只由本人
// 在 Web 签给在场的 Agent。
func resolveDepth(tx *store.Tx, spec Spec, caller Caller, obj authz.Object, c Chain) (int, error) {
	if caller.Unattended {
		return caller.RunDepth + 1, nil
	}
	if c.Mode == ChainAuto {
		owner := caller.Level == authz.LevelWeb || caller.Kind == auth.Delegate
		if obj.ID == "" || (spec.Action == authz.ActionDelegate && owner) {
			return 0, nil
		}
		c = Chain{Mode: ChainKeep, From: obj.ID}
	}
	return chainDepth(tx, c)
}

// chainDepth 从账本读取来源对象最近一条事件的深度（shortcut: 读全部事件取末条，事件量大时给 eventlog 加按对象取末条的接口）。
func chainDepth(tx *store.Tx, c Chain) (int, error) {
	if c.Mode != ChainInherit && c.Mode != ChainKeep {
		return 0, invalid("unknown chain mode")
	}
	if c.From == "" {
		return 0, invalid("chain source object is required")
	}
	es, err := eventlog.ReadObject(tx, c.From)
	if err != nil {
		return 0, err
	}
	// 拒绝事件不带来源深度（记为 0），不能让一次被拒绝的尝试把链路清零。
	d := 0
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Event.Type != domain.EvCommandRejected {
			d = es[i].Event.ChainDepth
			break
		}
	}
	if c.Mode == ChainInherit {
		d++
	}
	return d, nil
}

func resolvePage(spec Spec, tx *store.Tx, o authz.Object, in json.RawMessage) string {
	if spec.PageFor != nil {
		if p := spec.PageFor(tx, o, in); p != "" {
			return p
		}
	}
	return spec.Page
}
