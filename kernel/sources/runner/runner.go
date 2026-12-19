// Package runner 是 Source 的调度与执行契约（设计 §9.2、§7.7）：
// 时钟到期时经外呼调用器拉起来源，解析标准事件 JSONL 与末行游标；事件在同一事务里先落盘、游标后推进，
// 按 (去重域, 事件 id) 去重；退出码 0..3 各有处置；同一来源已有排队或运行中的 Run 时不重复入队。
//
// 本包不做规则与判断（来源事件落盘后 disposition 为 pending，由入站流水线接手）。
// 游标与统计存在登记表的 cursor/stats 列，经 registry.SetRunState 写入；事项、停用、投递都经命令模型或对方的入口。
package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CmdRunResult 是把一次拉取的结果记入账本的内部命令；每个 Run 只生效一次（幂等键是 run id）。
const CmdRunResult = "source.run_result"

const (
	timerPrefix   = "srcpull_"
	systemPrinc   = "kernel:sources-runner"
	maxBackoff    = time.Hour
	dispatchError = "dispatch"
)

var system = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: systemPrinc, Via: domain.ViaSource}, Level: authz.LevelWorker}

// Module 是本模块在存储层登记的迁移：来源事件与未入账的输出行。
var Module = store.Module{Name: "sources_runner", Migrations: []store.Migration{{
	Version: 1, Name: "create-event-and-reject",
	SQL: `CREATE TABLE sources_runner_event (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	dedupe_domain TEXT NOT NULL,
	event_id TEXT NOT NULL,
	id TEXT NOT NULL UNIQUE,
	source_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	type TEXT NOT NULL,
	subject TEXT NOT NULL,
	summary TEXT NOT NULL,
	detail TEXT NOT NULL,
	link TEXT NOT NULL,
	occurred_at INTEGER NOT NULL,
	correlation_keys TEXT NOT NULL,
	sender TEXT NOT NULL,
	sender_verified INTEGER NOT NULL,
	disposition TEXT NOT NULL DEFAULT 'pending',
	item TEXT NOT NULL DEFAULT '',
	attach_state TEXT NOT NULL DEFAULT '',
	UNIQUE (dedupe_domain, event_id)
);
CREATE INDEX sources_runner_event_source ON sources_runner_event(source_id, seq);
CREATE TABLE sources_runner_reject (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	source_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	line INTEGER NOT NULL,
	reason TEXT NOT NULL,
	raw TEXT NOT NULL,
	at INTEGER NOT NULL
);
CREATE INDEX sources_runner_reject_source ON sources_runner_reject(source_id, seq);`,
}, {
	// 未判定的原因与自动重判次数（§9.3）：模型恢复后只重判因模型不可用而未判定的事件；次数进处置的幂等键，重判不撞上次的结果。
	Version: 2, Name: "add-event-unjudged-reason",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN unjudged_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN rejudges INTEGER NOT NULL DEFAULT 0;
CREATE INDEX sources_runner_event_disposition ON sources_runner_event(disposition, seq);`,
}, {
	// 账本结构版本 3（§6.10）：来源事件的指标、合并键、多事项、最近一次判断记录 id；
	// 来源指标取值（按来源、关联键、指标名保存上一次取值，条件规则比较“变了、上穿、下穿”用）。
	Version: 3, Ledger: 3, Name: "ledger-v3-event-metrics-merge-judgment",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN metrics TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN merge_key TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN items TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN judgment TEXT NOT NULL DEFAULT '';
CREATE INDEX sources_runner_event_merge_key ON sources_runner_event(merge_key, seq) WHERE merge_key <> '';
CREATE TABLE sources_runner_metric (
	source_id TEXT NOT NULL,
	correlation_key TEXT NOT NULL,
	name TEXT NOT NULL,
	value REAL NOT NULL,
	at INTEGER NOT NULL,
	PRIMARY KEY (source_id, correlation_key, name)
) WITHOUT ROWID;`,
}, {
	// 标准事件 v2 的 items[]（聚合消息）：账本结构版本 3 的 items 列存的是事项 id，消息另存一列，供 extract 出口抽取（§9.2）。
	Version: 4, Ledger: 3, Name: "event-messages",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN messages TEXT NOT NULL DEFAULT '';`,
}, {
	// 入账时同序列上一次的取值（JSON：指标名到数值），变化类条件与 apa why 据此回放（§9.2、§9.3）。
	Version: 5, Ledger: 3, Name: "event-prev-metrics",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN prev_metrics TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 8（§6.10、§16.5，变更清单 WB-01、WB-02）：来源原文表（每行是一条事件的一个部分）；事件行加原文总字节数与完整程度。
	// 只增不改：已有事件的正文仍在 detail 列，字节数留空（NULL，存储页按原列现算），完整程度取默认 legacy（升级前落盘）。
	Version: 6, Ledger: 8, Name: "ledger-v8-source-content",
	SQL: `CREATE TABLE sources_runner_event_part (
	event_id TEXT NOT NULL,
	part TEXT NOT NULL CHECK (part IN ('body', 'original', 'headers', 'attachments', 'messages')),
	media_type TEXT NOT NULL,
	bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	content BLOB NOT NULL,
	PRIMARY KEY (event_id, part)
) WITHOUT ROWID;
ALTER TABLE sources_runner_event ADD COLUMN content_bytes INTEGER;
ALTER TABLE sources_runner_event ADD COLUMN content_state TEXT NOT NULL DEFAULT 'legacy' CHECK (content_state IN ('full', 'partial', 'legacy', 'purged'));`,
}, {
	// 账本结构版本 8（§6.10，GT-389）：来源程序自报 partial 时缺哪一部分与原因（JSON 数组 [{part, reason}]）。
	// 上一步的清单只有完整程度，放不下 content.missing；空串即没有自报缺失。只增列，已有事件为空串。
	Version: 7, Ledger: 8, Name: "ledger-v8-content-missing",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN content_missing TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 8（§6.15，GT-395）：保留期按落盘时刻算，事件行此前只有来源自报的发生时刻（NULL 的旧行按发生时刻算）；
	// 物理删除来源事件后保留去重键，同一事件再被带来时不重新入账（墓碑）。只增列、增表。
	Version: 8, Ledger: 8, Name: "ledger-v8-ingested-at-tombstone",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN ingested_at INTEGER;
CREATE TABLE sources_runner_tombstone (
	dedupe_domain TEXT NOT NULL,
	event_id TEXT NOT NULL,
	PRIMARY KEY (dedupe_domain, event_id)
) WITHOUT ROWID;`,
}, {
	// 账本结构版本 10（§9.2）：统一时间字段（due_at、starts_at、ends_at、all_day）。只增列，已有事件为空。
	Version: 9, Ledger: 10, Name: "ledger-v10-event-times",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN due_at TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN starts_at TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN ends_at TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN all_day INTEGER NOT NULL DEFAULT 0;`,
}, {
	// 账本结构版本 11（§9.3）：来源处理线的队列状态。只增列，已有事件不在队列里（全为空）。
	Version: 10, Ledger: 11, Name: "ledger-v11-event-queue",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN queue_state TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN queue_level TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN queue_run TEXT NOT NULL DEFAULT '';
ALTER TABLE sources_runner_event ADD COLUMN queue_tries INTEGER NOT NULL DEFAULT 0;
CREATE INDEX sources_runner_event_queue ON sources_runner_event(queue_state, seq) WHERE queue_state <> '';`,
}, targetsMigration}}

// Stats 是登记表 stats 列的内容（来源页读取）。
type Stats struct {
	Runs                int       `json:"runs"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	Timeouts            int       `json:"timeouts"`
	LastSuccessAt       time.Time `json:"last_success_at,omitzero"`
	LastFailureAt       time.Time `json:"last_failure_at,omitzero"`
	LastError           string    `json:"last_error,omitempty"`
	NextAttemptAt       time.Time `json:"next_attempt_at,omitzero"` // 退避：此前到期的定时拉取被跳过
	// NeedsInputItem 是升级前认证失败时建的 needs_input 事项（现在认证失败只记事件与健康信号，不再建事项）；
	// 保留引用，来源恢复时照旧由内核收尾。
	NeedsInputItem string `json:"needs_input_item,omitempty"`
	// LastFailureKind 是最近一次失败的稳定类别：transient、auth_or_config、permanent；成功后清空。健康视图据它说人话。
	LastFailureKind string `json:"last_failure_kind,omitempty"`
	TimerPeriod     string `json:"timer_period,omitempty"` // 当前登记的定时节拍；与 schedule 不同说明要重建
}

// StatsOf 取来源的统计；还没跑过为零值。
func StatsOf(s domain.Source) (st Stats, err error) {
	if len(s.Stats) > 0 {
		err = json.Unmarshal(s.Stats, &st)
	}
	return st, err
}

func encode(st Stats) json.RawMessage {
	b, err := json.Marshal(st)
	if err != nil {
		panic(err) // 固定结构
	}
	return b
}

// Dispatcher 是外呼调用器的调度入口（*proc.Dispatcher 满足它）。
type Dispatcher interface {
	Dispatch(ctx context.Context) error
}

// Options 是调度所需的外部事实。
type Options struct {
	Store *store.Store
	Exec  *command.Executor
	// Layout 非零时，来源子进程的工作目录是该来源自己的目录（§9.1）。
	Layout config.Layout
	Now    func() time.Time
	// OnError 接收无处可返回的后台错误（提交后同步时间轮的失败）。
	OnError func(error)
	// SenderCeiling 是来源接入声明给这类事件的发件人上限（§9.1），由装配方按声明给出；nil 表示不封顶。
	SenderCeiling func(src domain.Source, eventType string) SenderCeiling
	// MaxEvent 是单条来源事件原文的上限（字节，max_source_event_mb）；0 取默认 16 MB。
	MaxEvent int
	// Owner 是本人的 principal：来源恢复时以本人登记该来源为依据，代本人结束 runner 自己建的 needs_input 事项。
	Owner string
	// ICSAllowCIDRs 是主机配置 ics_allow_cidrs：非空时随包的订阅日历拉取程序经 APA_ICS_ALLOW_CIDRS 收到这些放行网段（附录 D.9）。
	ICSAllowCIDRs []netip.Prefix
	// ExcludeField names a source's own exclusion field for its targets (from its access declaration, §9.2); nil or
	// empty means the source cannot exclude a target.
	ExcludeField ExcludeField
}

// SenderCeiling 是发件人上限：verified 时保留事件自报的 sender_verified，unverified 时一律未核实，none 时清空发件人。
type SenderCeiling string

const (
	CeilingVerified   SenderCeiling = "verified"
	CeilingUnverified SenderCeiling = "unverified"
	CeilingNone       SenderCeiling = "none"
)

// IdentityPrefix 是来源 identity 模式那次运行的 Target 前缀（§9.2）：结果由发起方同步取走，不是拉取结果。
const IdentityPrefix = "identity:"

// capSender 在落盘前按接入声明给发件人封顶：来源程序自报的核实结论不能超过声明。
func (r *Runner) capSender(src domain.Source, ev parsedEvent) parsedEvent {
	if r.o.SenderCeiling == nil {
		return ev
	}
	switch r.o.SenderCeiling(src, ev.Type) {
	case CeilingVerified:
	case CeilingNone:
		ev.Sender, ev.SenderVerified = "", false
	default:
		ev.SenderVerified = false
	}
	return ev
}

// Runner 持有无状态的调度逻辑；状态全在账本里。
type Runner struct {
	o     Options
	disp  Dispatcher
	dirty atomic.Bool // 本轮时钟有新入队的 Run，等 Tick 后派发
}

// New 创建 Runner。
func New(o Options) (*Runner, error) {
	if o.Store == nil || o.Exec == nil {
		return nil, errors.New("runner: Store and Exec are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	return &Runner{o: o}, nil
}

func (r *Runner) maxEvent() int {
	if r.o.MaxEvent > 0 {
		return r.o.MaxEvent
	}
	return DefaultMaxEvent
}

// excludeField is the source's own exclusion field for its targets; empty when it declares none.
func (r *Runner) excludeField(s domain.Source) string {
	if r.o.ExcludeField == nil {
		return ""
	}
	return r.o.ExcludeField(s)
}

// Attach 接上外呼调用器（它的 OnResult 又要指向 Handle，所以不能在 New 里给）。
func (r *Runner) Attach(d Dispatcher) { r.disp = d }

func (r *Runner) fail(err error) {
	if r.o.OnError != nil {
		r.o.OnError(err)
	}
}

// Register 登记内部命令，并让来源登记的变更（登记、改周期、启停）提交后同步时间轮。
func (r *Runner) Register(x *command.Executor) error {
	err := x.Register(command.Spec{Name: CmdRunResult, Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, Object: objectOf,
		Apply: r.applyResult})
	if err != nil {
		return err
	}
	if err := x.Register(command.Spec{Name: CmdIngest, Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, Object: objectOf, Apply: r.applyIngest}); err != nil {
		return err
	}
	if err := x.Register(pullSpec(r)); err != nil {
		return err
	}
	for _, sp := range targetSpecs(func(src domain.Source) string { return r.excludeField(src) }) {
		if err := x.Register(sp); err != nil {
			return err
		}
	}
	x.OnCommit(func(c command.Commit) {
		if strings.HasPrefix(c.Command, "source.") && c.Command != CmdRunResult && c.Command != CmdIngest && c.Command != CmdPull {
			if err := r.Sync(context.Background()); err != nil {
				r.fail(fmt.Errorf("runner: sync timers: %w", err))
			}
		}
	})
	return nil
}

func objectOf(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
	var h struct {
		SourceID string `json:"source_id"`
	}
	if err := json.Unmarshal(in, &h); err != nil {
		return authz.Object{}, domain.NewError(domain.CodeInvalidRequest, "bad input: "+err.Error(), "fix the request and retry")
	}
	// 内核自己维护调度状态：来源的"执行者"记为内核身份，使这些写入属于"改自己的对象"。
	return authz.Object{ID: h.SourceID, Assignee: systemPrinc}, nil
}

func timerID(source string) string { return timerPrefix + source }

func isNotFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}

// Sync 让每个启用的 pull/script 来源在时钟里有且只有一个与 schedule 一致的周期 Timer，
// 停用或改过周期的随之撤掉或重建。幂等；启动时调用一次，之后由登记变更触发。
func (r *Runner) Sync(ctx context.Context) error {
	return r.o.Store.Update(ctx, func(tx *store.Tx) error {
		srcs, err := registry.List(tx)
		if err != nil {
			return err
		}
		for _, s := range srcs {
			st, err := StatsOf(s)
			if err != nil {
				return fmt.Errorf("source %s: bad stats: %w", s.ID, err)
			}
			want := ""
			if s.Enabled && s.Type != domain.SourceWebhook {
				want = s.Schedule
			}
			if st.TimerPeriod == want {
				continue
			}
			if st.TimerPeriod != "" {
				if err := clock.Cancel(tx, timerID(s.ID)); err != nil && !isNotFound(err) {
					return err
				}
			}
			if want != "" {
				if _, err := clock.Add(tx, domain.Timer{ID: timerID(s.ID), Target: s.ID, Kind: domain.TimerRecur,
					At: r.o.Now(), Recurrence: want}); err != nil {
					return err
				}
			}
			st.TimerPeriod = want
			if err := registry.SetRunState(tx, s.ID, s.Cursor, encode(st)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Tick 扫描一次时钟，并把到期入队的来源 Run 派发出去。
func (r *Runner) Tick(ctx context.Context, c *clock.Clock) error {
	_, tickErr := c.Tick(ctx)
	if r.dirty.Swap(false) && r.disp != nil {
		if err := r.disp.Dispatch(ctx); err != nil {
			return errors.Join(tickErr, fmt.Errorf("runner: %s: %w", dispatchError, err))
		}
	}
	return tickErr
}

// Owns 判断时钟交来的命令是否归本模块；组装处据它在处理器间分派。
func (r *Runner) Owns(c clock.Command) bool {
	return c.Kind == domain.TimerRecur && strings.HasPrefix(c.TimerID, timerPrefix)
}

// HandleTimer 处理来源的定时到期：在时钟的事务里把拉取入队。时钟只有一个处理器，
// 装配处把它放在处理器链里；不是来源节拍的命令原样忽略。
func (r *Runner) HandleTimer(tx *store.Tx, c clock.Command) error {
	if c.Kind != domain.TimerRecur || !strings.HasPrefix(c.TimerID, timerPrefix) {
		return nil
	}
	src, err := registry.Get(tx, c.Target)
	if err != nil && !isNotFound(err) {
		return err
	}
	if err != nil || !src.Enabled {
		return cancelTimer(tx, c.TimerID) // 来源已删除或停用：节拍自行撤掉
	}
	st, err := StatsOf(src)
	if err != nil {
		return err
	}
	now := r.o.Now()
	if now.Before(st.NextAttemptAt) {
		return nil // 退避中
	}
	run, spec, err := r.pullPlan(tx, src, st, now)
	if err != nil {
		return err
	}
	_, err = proc.Enqueue(tx, proc.Request{Run: run, Spec: spec}, now)
	var de *domain.Error
	if errors.As(err, &de) && de.Code == domain.CodeConflict {
		return nil // 同一来源已有排队或运行中的 Run：不重复入队，游标未动，下次不漏
	}
	if err == nil {
		r.dirty.Store(true)
	}
	return err
}

func cancelTimer(tx *store.Tx, id string) error {
	if err := clock.Cancel(tx, id); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

type stdinWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type stdinDoc struct {
	SourceID        string          `json:"source_id"`
	Config          json.RawMessage `json:"config"`
	Cursor          string          `json:"cursor"`
	Window          stdinWindow     `json:"window"`
	RunID           string          `json:"run_id"`
	CredentialsPath string          `json:"credentials_path,omitempty"` // 只传路径，内核不读内容
	// SkipTargets are the source's quarantined targets to leave out, ProbeTargets those of them to try once (§9.2).
	SkipTargets  []string `json:"skip_targets,omitempty"`
	ProbeTargets []string `json:"probe_targets,omitempty"`
}

// pullPlan is plan for a pull: stdin also names the quarantined targets to skip and those due for a probe (§9.2).
func (r *Runner) pullPlan(tx *store.Tx, s domain.Source, st Stats, now time.Time) (domain.Run, proc.Spec, error) {
	skip, probe, err := skipAndProbe(tx, s.ID, now)
	if err != nil {
		return domain.Run{}, proc.Spec{}, err
	}
	return r.plan(s, st, now, skip, probe)
}

// plan 组装来源 Run 与它的 "命令 + stdin JSON"（§9.2）。
// shortcut: 命令按空白切分，不支持带引号的参数；需要复杂参数时写进来源的 config。
func (r *Runner) plan(s domain.Source, st Stats, now time.Time, skip, probe []string) (domain.Run, proc.Spec, error) {
	argv := strings.Fields(s.Command)
	if len(argv) == 0 {
		return domain.Run{}, proc.Spec{}, domain.NewError(domain.CodeInvalidRequest, "source "+s.ID+" has no command", "fix the registration")
	}
	id, err := newRunID()
	if err != nil {
		return domain.Run{}, proc.Spec{}, err
	}
	doc := stdinDoc{SourceID: s.ID, Config: s.Config, Cursor: s.Cursor, RunID: id, CredentialsPath: s.CredentialsPath,
		Window: stdinWindow{To: now.UTC().Format(time.RFC3339)}, SkipTargets: skip, ProbeTargets: probe}
	if len(doc.Config) == 0 {
		doc.Config = json.RawMessage(`{}`)
	}
	if !st.LastSuccessAt.IsZero() {
		doc.Window.From = st.LastSuccessAt.UTC().Format(time.RFC3339)
	}
	in, err := json.Marshal(doc)
	if err != nil {
		return domain.Run{}, proc.Spec{}, err
	}
	spec := proc.Spec{Command: argv, Stdin: in}
	if len(r.o.ICSAllowCIDRs) > 0 && filepath.Base(argv[0]) == "ics-source" {
		cidrs := make([]string, len(r.o.ICSAllowCIDRs))
		for i, p := range r.o.ICSAllowCIDRs {
			cidrs[i] = p.String()
		}
		spec.OptionEnv = map[string]string{"APA_ICS_ALLOW_CIDRS": strings.Join(cidrs, ",")}
	}
	if r.o.Layout.Sources != "" {
		spec.Dir = r.o.Layout.SourceDir(s.ID)
		if err := os.MkdirAll(spec.Dir, 0o700); err != nil {
			return domain.Run{}, proc.Spec{}, err
		}
	}
	return domain.Run{ID: id, Category: domain.RunSource, Target: s.ID, TimeoutSec: s.Timeout}, spec, nil
}

func newRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}

// ---- 结果处置 ----

type class string

const (
	clsOK         class = "ok"
	clsTransient  class = "transient"   // 退出码 1、超时、拉不起来、其他退出码
	clsNeedsHuman class = "needs_input" // 退出码 2
	clsPermanent  class = "permanent"   // 退出码 3
)

// resultIn 是内部命令的输入：解析后的结果，不含原始 stdout。
type resultIn struct {
	SourceID   string        `json:"source_id"`
	RunID      string        `json:"run_id"`
	Class      class         `json:"class"`
	Timeout    bool          `json:"timeout,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	FinishedAt time.Time     `json:"finished_at"`
	Events     []parsedEvent `json:"events,omitempty"`
	Rejects    []Reject      `json:"rejects,omitempty"`
	Cursor     string        `json:"cursor,omitempty"`
	Targets    []Target      `json:"targets,omitempty"` // the targets reported beside a valid cursor (§9.2)
	// ChancePeriod 是失败退出时来源声明的"这次没拿到的内容多久才有一次机会"（§9.2）；没声明为空，按拉取周期算。
	ChancePeriod string `json:"chance_period,omitempty"`
}

// classify 把 Run 的终态映射成处置类别（§9.2 的退出码表）。
func classify(run domain.Run, reason string) (class, string) {
	switch {
	case run.State == domain.RunSucceeded:
		return clsOK, ""
	case run.State == domain.RunTimeout:
		return clsTransient, "timeout"
	case run.ExitCode == nil:
		return clsTransient, orElse(reason, "run failed without exit code")
	}
	// reason 形如 "exit status N: <stderr 末行>"（外呼调用器附上）；失败原因只在这里留得下来，不能丢。
	tail := ""
	if _, t, ok := strings.Cut(reason, ": "); ok {
		tail = ": " + t
	}
	switch *run.ExitCode {
	case 1:
		return clsTransient, "exit status 1" + tail
	case 2:
		return clsNeedsHuman, "exit status 2 (auth or config failure)" + tail
	case 3:
		return clsPermanent, "exit status 3 (permanent failure)" + tail
	}
	return clsTransient, fmt.Sprintf("unexpected exit status %d%s", *run.ExitCode, tail)
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Handle 处置一次来源 Run 的终态，作为外呼调用器的 OnResult（启动恢复判为失败的 Run 也交给它）。
// 非来源类别的 Run 原样忽略。
func (r *Runner) Handle(ctx context.Context, res proc.Result) error {
	run := res.Run
	if run.Category != domain.RunSource || strings.HasPrefix(run.Target, IdentityPrefix) || strings.HasPrefix(run.Target, FetchPrefix) {
		return nil
	}
	if res.Replayed { // handed back again after a restart: the output is gone, so a result already recorded stays as it is
		var done bool
		if err := r.o.Store.View(ctx, func(tx *store.Tx) (err error) {
			done, err = command.Recorded(tx, system.Actor.Principal, CmdRunResult, run.ID)
			return err
		}); err != nil || done {
			return err
		}
	}
	in := resultIn{SourceID: run.Target, RunID: run.ID, FinishedAt: r.o.Now()}
	if run.FinishedAt != nil {
		in.FinishedAt = *run.FinishedAt
	}
	in.Class, in.Reason = classify(run, res.Reason)
	in.Timeout = run.State == domain.RunTimeout
	if in.Class == clsTransient && !res.Overflow {
		in.ChancePeriod = chancePeriod(res.Stdout)
	}
	if in.Class == clsOK {
		p := parse(res.Stdout, r.maxEvent())
		in.Events, in.Rejects = p.events, p.rejects
		switch {
		case res.Replayed: // 重启后再交回的结果没有输出：游标不动，下次照常再拉
			in.Class, in.Reason = clsTransient, "output lost in a restart; cursor held"
		case res.Overflow: // 末行不是真正的末行，哪怕它长得像游标也不认
			in.Class, in.Reason = clsTransient, "output exceeds max_source_output_mb; events before the limit were kept, cursor held"
		case !p.cursorOK:
			in.Class, in.Reason = clsTransient, "last line is not a valid cursor"
		default:
			in.Cursor, in.Targets = p.cursor, p.targets
		}
	}
	if in.Class == clsOK {
		if err := r.recovered(ctx, in); err != nil {
			return err
		}
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = r.o.Exec.Do(ctx, command.Request{Identity: system, Command: CmdRunResult, Input: body, IdemKey: run.ID})
	return err
}

// recovered：认证或配置失败之后这次拉取成功，runner 当初（升级前）建的、仍在 needs_input 的事项按"来源已恢复"转 done。
// 这个事项的问题是 runner 自己提的（执行者是内核身份），拉取成功就是答案，所以以本人登记该来源为依据、代本人结束它
// （同 followmsg 的回音唤醒）；理由与这次运行写在阶段变更的 Event 里。命令被拒（如本人把这类事项设为 web_only）时只记日志，
// 事项留给本人处理，统计里的引用也保留，下次认证失败复用它而不是另建。
func (r *Runner) recovered(ctx context.Context, in resultIn) error {
	var item string
	if err := r.o.Store.View(ctx, func(tx *store.Tx) error {
		s, err := registry.Get(tx, in.SourceID)
		if err != nil {
			return err
		}
		st, err := StatsOf(s)
		if err != nil || st.NeedsInputItem == "" {
			return err
		}
		it, err := items.Get(tx, st.NeedsInputItem)
		if err == nil && it.Phase == domain.PhaseNeedsInput && it.Assignee == systemPrinc {
			item = it.ID
		} else if err != nil && !isNotFound(err) {
			return err
		}
		return nil
	}); err != nil || item == "" {
		return err
	}
	owner := orElse(r.o.Owner, "owner")
	body, _ := json.Marshal(map[string]any{"id": item, "to": domain.PhaseDone, "reason": domain.T("来源已恢复：拉取 "+in.RunID+" 成功", "source recovered: pull "+in.RunID+" succeeded")})
	_, err := r.o.Exec.Do(ctx, command.Request{
		Identity: command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: systemPrinc, Via: domain.ViaSource, OnBehalfOf: owner}, Level: authz.LevelDelegate},
		Command:  "item.transition", Input: body, IdemKey: "runner:recovered:" + in.RunID, Owner: owner,
	})
	var de *domain.Error
	if errors.As(err, &de) {
		r.fail(fmt.Errorf("runner: close needs_input item %s after source %s recovered: %w", item, in.SourceID, err))
		return nil
	}
	return err
}

// applyResult 在一个事务里落事件、推进游标、更新统计；游标只在事件落盘之后、且末行合法时前进。
func (r *Runner) applyResult(c *command.Ctx) (any, error) {
	var in resultIn
	if err := json.Unmarshal(c.Input, &in); err != nil {
		return nil, domain.NewError(domain.CodeInvalidRequest, "bad input: "+err.Error(), "fix the request and retry")
	}
	tx := c.Tx
	src, err := registry.Get(tx, in.SourceID)
	if err != nil {
		return nil, err
	}
	st, err := StatsOf(src)
	if err != nil {
		return nil, err
	}
	if err := writeRejects(tx, in.SourceID, in.RunID, in.FinishedAt, in.Rejects); err != nil {
		return nil, err
	}
	for _, ev := range in.Events {
		if err := insertEvent(tx, src, in.RunID, r.capSender(src, ev), c.Now()); err != nil {
			return nil, err
		}
	}
	cursor := src.Cursor
	st.Runs++
	if in.Class == clsOK {
		if err := settleTargets(c, src.ID, in.Targets, in.FinishedAt); err != nil {
			return nil, err
		}
		cursor = in.Cursor
		st.ConsecutiveFailures, st.LastError, st.LastFailureKind, st.NextAttemptAt = 0, "", "", time.Time{}
		st.LastSuccessAt = in.FinishedAt
		if st.NeedsInputItem != "" { // 事项已结束（含刚由 recovered 结束的）就不再引用；仍待本人处理的保留，下次失败复用
			it, err := items.Get(tx, st.NeedsInputItem)
			if err != nil && !isNotFound(err) {
				return nil, err
			}
			if err != nil || it.Phase != domain.PhaseNeedsInput {
				st.NeedsInputItem = ""
			}
		}
	} else {
		st.ConsecutiveFailures++
		st.LastFailureAt, st.LastError = in.FinishedAt, in.Reason
		if in.Timeout {
			st.Timeouts++
		}
		st.NextAttemptAt = time.Time{}
		switch in.Class {
		case clsTransient:
			st.LastFailureKind = "transient"
			st.NextAttemptAt = nextAttempt(in.FinishedAt, src.Schedule, st.ConsecutiveFailures)
			if AlertNow(st.ConsecutiveFailures, src.Schedule, in.ChancePeriod) { // 到了提醒线记一条，推送"来源连续失败"按它产出（§7.4）
				if err := r.failed(c, src, in, "streak"); err != nil {
					return nil, err
				}
			}
		case clsNeedsHuman:
			// 认证或配置失败是故障不是问题：记 source.failed，健康视图的来源失败信号带"去来源页修"，不建 needs_input 事项（§6.14 第 20 条、§9.2）。
			st.LastFailureKind = "auth_or_config"
			if err := r.failed(c, src, in, "auth_or_config"); err != nil {
				return nil, err
			}
		case clsPermanent:
			st.LastFailureKind = "permanent"
			st.TimerPeriod = ""
			if err := cancelTimer(tx, timerID(src.ID)); err != nil {
				return nil, err
			}
			if _, err := registry.SetEnabled(c, src.ID, false); err != nil { // 停用与记账同一事务
				return nil, err
			}
			if err := r.failed(c, src, in, "permanent"); err != nil {
				return nil, err
			}
			if err := r.healthAlert(c, src, in); err != nil {
				return nil, err
			}
		}
	}
	if err := registry.SetRunState(tx, src.ID, cursor, encode(st)); err != nil {
		return nil, err
	}
	if err := dropCursor(tx, in.RunID); err != nil {
		return nil, err
	}
	// The result (kept as the idempotent reply) names the outcome only: the cursor is in the source registration.
	return map[string]any{"id": src.ID, "class": in.Class}, nil
}

// dropCursor clears the cursor from the stdin recorded for a finished fetch: the source registration holds the
// current one, and a cursor per fetch was most of the size of these records (§6.15).
func dropCursor(tx *store.Tx, runID string) error {
	rec, err := proc.Get(tx, runID)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(rec.Spec.Stdin, &doc) != nil || len(doc["cursor"]) == 0 || string(doc["cursor"]) == `""` {
		return nil
	}
	doc["cursor"] = json.RawMessage(`""`)
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return proc.SetStdin(tx, runID, b)
}

// StreakFailures 是高频来源记 source.failed（kind: streak）的连续临时失败次数：拉取周期不超过重试封顶（maxBackoff）的来源，
// 这几次重试都落在封顶之内，偶发的网络或本机工具抖动多在其间自愈，连续到这一次才算真读不到。
const StreakFailures = 3

// LowFrequencyOver 是低频的界线，取重试封顶 maxBackoff：机会周期（来源声明的 chance_period，没声明时取拉取周期）超过它的，
// 下一次机会已在封顶之外，等满 StreakFailures 次就是丢掉几个整周期（每天一次的内容就是三天），所以失败一次就提醒（§7.4）。
const LowFrequencyOver = maxBackoff

// AlertAfter 是机会周期为 period 时，连续临时失败到第几次提醒：超过 LowFrequencyOver 为 1，否则 StreakFailures。
func AlertAfter(period time.Duration) int {
	if period > LowFrequencyOver {
		return 1
	}
	return StreakFailures
}

// AlertNow 报告这一次临时失败（这串的第 n 次）是否记 source.failed（kind: streak）：高频到第 StreakFailures 次记一次；
// 低频（声明或拉取周期超过 LowFrequencyOver）每次都记，每次都是一次丢掉的机会；同一串的推送由投递 id 去重，只推一次。
func AlertNow(n int, schedule, chance string) bool {
	if n == StreakFailures {
		return true
	}
	return AlertAfter(chanceOf(schedule, chance)) == 1
}

// chanceOf 是一次失败的机会周期：来源声明了就用它，否则取拉取周期；都不合法时为 0（按高频）。
func chanceOf(schedule, chance string) time.Duration {
	if d, err := time.ParseDuration(chance); err == nil && d > 0 {
		return d
	}
	d, _ := time.ParseDuration(schedule)
	return d
}

// chancePeriod 读失败退出时 stdout 的末行 {"chance_period": "<时长>"}（§9.2）；不是这一形状或时长不合法时为空。
func chancePeriod(stdout []byte) string {
	lines := bytes.Split(bytes.TrimSpace(stdout), []byte("\n"))
	var m map[string]string
	if json.Unmarshal(bytes.TrimSpace(lines[len(lines)-1]), &m) != nil || len(m) != 1 {
		return ""
	}
	if d, err := time.ParseDuration(m["chance_period"]); err != nil || d <= 0 {
		return ""
	}
	return m["chance_period"]
}

// IdentityTimeout 是 identity 模式一次运行的超时（秒）。
const IdentityTimeout = 10

// IdentityPlan 是来源 s 的 identity 模式（§9.2）：同一份 stdin、同一工作目录，命令是程序名加 identity；
// 走短任务队列，本人发起所以排在前面。结果不落事件、不动游标，由发起方按 Target 取走。
func (r *Runner) IdentityPlan(s domain.Source, now time.Time) (proc.Request, error) {
	run, spec, err := r.plan(s, Stats{}, now, nil, nil)
	if err != nil {
		return proc.Request{}, err
	}
	spec.Command = []string{spec.Command[0], "identity"}
	run.Target, run.TimeoutSec = IdentityPrefix+s.ID, IdentityTimeout
	return proc.Request{Run: run, Spec: spec, Explicit: true}, nil
}

// nextAttempt：第 1 次连续失败下个节拍照常重试；之后每次翻倍，封顶一小时（至少一个周期）。
// shortcut: 只在节拍上跳过，不是独立的重试定时器；需要比周期更密的重试时再加。
func nextAttempt(at time.Time, schedule string, failures int) time.Time {
	p, err := time.ParseDuration(schedule)
	if err != nil || failures < 2 {
		return time.Time{}
	}
	shift := min(failures-1, 20)
	d := p<<shift - p/2
	return at.Add(min(d, max(maxBackoff, p)))
}

// AppendInternal 把内核自己产生的来源事件（不经拉取，如对话增量捕获）落盘为 pending；
// 按 src 的去重键幂等，重复提交不产生第二条。事件 id 取 ev.ID，处置字段由入站流水线维护。
func AppendInternal(tx *store.Tx, src domain.Source, ev domain.SourceEvent) error {
	return insertEvent(tx, src, "", parsedEvent{ID: ev.ID, Type: ev.Type, Subject: ev.Subject, Summary: ev.Summary,
		Detail: ev.Detail, Link: ev.Link, OccurredAt: ev.OccurredAt, CorrelationKeys: ev.CorrelationKeys,
		Sender: ev.Sender, SenderVerified: ev.SenderVerified, DueAt: ev.DueAt, StartsAt: ev.StartsAt, EndsAt: ev.EndsAt, AllDay: ev.AllDay, Version: ev.Version}, ev.OccurredAt) // 内核自产事件的发生时刻就是落盘时刻
}

// jsonOrEmpty 把可选字段存成 JSON；没有时存空串，与迁移的列缺省一致。
func jsonOrEmpty(v any, empty bool) (string, error) {
	if empty {
		return "", nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func insertEvent(tx *store.Tx, src domain.Source, runID string, ev parsedEvent, at time.Time) error {
	if ev.Type == domain.ConversationWindow {
		had := len(ev.Items) > 0 || ev.Summary != "" || ev.Detail != ""
		if ev = stripWindow(ev); had && len(ev.Items) == 0 && ev.Summary == "" && ev.Detail == "" {
			return nil // the window was only APA's own blocks: nothing to record or review (§9.3)
		}
	}
	key := src.DedupeKeyFor(ev.ID)
	if gone, err := tombstoned(tx, key); err != nil || gone { // 本人物理删除过的事件不重新入账，也不算被拒收（§6.15）
		return err
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	keys, err := json.Marshal(append([]string{}, ev.CorrelationKeys...))
	if err != nil {
		return err
	}
	verified := 0
	if ev.SenderVerified {
		verified = 1
	}
	metrics, err := jsonOrEmpty(ev.Metrics, len(ev.Metrics) == 0)
	if err != nil {
		return err
	}
	series := ""
	if len(ev.CorrelationKeys) > 0 {
		series = ev.CorrelationKeys[0]
	}
	prev, err := previousMetrics(tx, src.ID, series, ev.Metrics)
	if err != nil {
		return err
	}
	// 原文各部分与事件行同一事务落盘；行里的 detail 只是正文的预览，messages 列不再写（新事件的消息在原文表，读取先看原文表）。
	id := "sev_" + hex.EncodeToString(rnd[:])
	allDay := 0
	if ev.AllDay {
		allDay = 1
	}
	n, err := tx.Exec(`INSERT OR IGNORE INTO sources_runner_event
		(dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link, occurred_at, correlation_keys, sender, sender_verified,
		 metrics, merge_key, prev_metrics, content_state, ingested_at, due_at, starts_at, ends_at, all_day, version)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		key.Domain, key.EventID, id, src.ID, runID, ev.Type, ev.Subject, ev.Summary, previewOf(ev.Detail),
		ev.Link, ev.OccurredAt.UnixNano(), string(keys), ev.Sender, verified, metrics, ev.MergeKey, prev, StateFull, at.UnixNano(),
		ev.DueAt, ev.StartsAt, ev.EndsAt, allDay, ev.Version)
	if err != nil || n == 0 { // 重复事件被忽略：它不是这个序列的新样本，不动上一次取值，也不改写已存的原文
		return err
	}
	size, state, missing, err := storeParts(tx, id, ev)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE sources_runner_event SET content_bytes = ?, content_state = ?, content_missing = ? WHERE id = ?`, size, state, missing, id); err != nil {
		return err
	}
	for name, v := range ev.Metrics {
		if _, err := tx.Exec(`INSERT INTO sources_runner_metric (source_id, correlation_key, name, value, at) VALUES (?,?,?,?,?)
			ON CONFLICT (source_id, correlation_key, name) DO UPDATE SET value = excluded.value, at = excluded.at`,
			src.ID, series, name, v, ev.OccurredAt.UnixNano()); err != nil {
			return err
		}
	}
	return nil
}

// previousMetrics 读同一序列（来源，第一个关联键，指标名）上一次的取值，序列第一次出现的指标不在其中；
// 取值随来源事件一起落账（prev_metrics），事件入账顺序就是比较顺序。没有指标返回空串，与迁移的列缺省一致。
func previousMetrics(tx *store.Tx, source, series string, cur map[string]float64) (string, error) {
	prev := map[string]float64{}
	for name := range cur {
		r, err := tx.Query(`SELECT value FROM sources_runner_metric WHERE source_id = ? AND correlation_key = ? AND name = ?`, source, series, name)
		if err != nil {
			return "", err
		}
		if r.Next() {
			var v float64
			if err := r.Scan(&v); err != nil {
				r.Close()
				return "", err
			}
			prev[name] = v
		}
		err = r.Err()
		r.Close()
		if err != nil {
			return "", err
		}
	}
	return jsonOrEmpty(prev, len(prev) == 0)
}

func writeRejects(tx *store.Tx, source, run string, at time.Time, rejects []Reject) error {
	for i, rj := range rejects {
		if _, err := tx.Exec(`INSERT INTO sources_runner_reject (source_id, run_id, line, reason, raw, at) VALUES (?,?,?,?,?,?)`,
			source, run, rj.Line, rj.Reason, rj.Raw, at.UnixNano()); err != nil {
			return fmt.Errorf("reject %d: %w", i, err)
		}
	}
	return nil
}

func (r *Runner) failed(c *command.Ctx, src domain.Source, in resultIn, kind string) error {
	body := map[string]any{"source_id": src.ID, "run_id": in.RunID, "kind": kind, "reason": in.Reason}
	if in.ChancePeriod != "" {
		body["chance_period"] = in.ChancePeriod
	}
	payload, _ := json.Marshal(body)
	_, err := c.Emit(domain.Event{Type: domain.EvSourceFailed, Object: src.ID, Payload: payload})
	return err
}

// healthAlert 记永久失败的 health.alert；健康类投递由 kernel/health 统一产出。
func (r *Runner) healthAlert(c *command.Ctx, src domain.Source, in resultIn) error {
	payload, _ := json.Marshal(map[string]any{"kind": "source", "source_id": src.ID, "run_id": in.RunID, "reason": in.Reason})
	_, err := c.Emit(domain.Event{Type: domain.EvHealthAlert, Object: src.ID,
		Reason: "source " + src.ID + " disabled after permanent failure (exit 3): " + in.Reason, Payload: payload})
	return err
}

// ---- 读取（来源页与入站流水线使用；只读） ----

// 正文与聚合消息先读原文表、没有再回退旧列（升级前落盘的事件），所以内核内部读到的 Detail 是全文，事件行里的预览不外露。
const eventCols = `id, source_id, dedupe_domain, event_id, type, subject, summary,
	COALESCE((SELECT CAST(content AS TEXT) FROM sources_runner_event_part p WHERE p.event_id = sources_runner_event.id AND p.part = 'body'), detail),
	link, occurred_at,
	correlation_keys, sender, sender_verified, disposition, item, attach_state, unjudged_reason, rejudges,
	metrics, merge_key, items, judgment,
	COALESCE((SELECT CAST(content AS TEXT) FROM sources_runner_event_part p WHERE p.event_id = sources_runner_event.id AND p.part = 'messages'), messages),
	prev_metrics, due_at, starts_at, ends_at, all_day, queue_state, queue_level, version`

// Events 按落盘顺序返回某来源的来源事件。
func Events(tx *store.Tx, sourceID string) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE source_id = ?`, sourceID)
}

// Pending 按落盘顺序返回所有还没有处置、也不在队列里的来源事件（disposition 为 pending），供入站流水线接手。
func Pending(tx *store.Tx) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE disposition = ? AND queue_state = ''`, string(domain.DispositionPending))
}

// ByDisposition 按落盘顺序返回所有处于某处置的来源事件（简报的"知会"取 digest）。
func ByDisposition(tx *store.Tx, d domain.Disposition) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE disposition = ?`, string(d))
}

// Later 按落盘顺序返回同一来源里排在 id 之后、与它共用任一关联键的来源事件（简报资料的"后续"，§7.3）。
// 只认来源程序给出的对象关联键，不按链接或标题推测；没有关联键的事件没有后续。
// shortcut: 关联键存在 JSON 列里，按来源扫描；单个来源事件上十万时再加关联键索引。
func Later(tx *store.Tx, id string) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE source_id = (SELECT source_id FROM sources_runner_event WHERE id = ?1)
		AND seq > (SELECT seq FROM sources_runner_event WHERE id = ?1)
		AND EXISTS (SELECT 1 FROM json_each(CASE WHEN correlation_keys = '' THEN '[]' ELSE correlation_keys END) a,
			json_each((SELECT CASE WHEN correlation_keys = '' THEN '[]' ELSE correlation_keys END FROM sources_runner_event WHERE id = ?1)) b
			WHERE a.value = b.value)`, id)
}

// RelatedEvent returns the source event that ev continues (§9.3 "Replied-to message"): the first event recorded
// before ev in the same source that shares one of ev's correlation keys, that is, where the object ev refers to
// begins (the message a quoted reply answers, the root of a thread). ok is false when ev carries no correlation key or
// no earlier event shares one. Read only.
func RelatedEvent(tx *store.Tx, ev domain.SourceEvent) (domain.SourceEvent, bool, error) {
	if len(ev.CorrelationKeys) == 0 {
		return domain.SourceEvent{}, false, nil
	}
	keys, err := json.Marshal(ev.CorrelationKeys)
	if err != nil {
		return domain.SourceEvent{}, false, err
	}
	evs, err := queryEvents(tx, `WHERE id = (SELECT id FROM sources_runner_event WHERE source_id = ?1 AND id <> ?2
		AND seq < COALESCE((SELECT seq FROM sources_runner_event WHERE id = ?2), 9223372036854775807)
		AND EXISTS (SELECT 1 FROM json_each(CASE WHEN correlation_keys = '' THEN '[]' ELSE correlation_keys END) a, json_each(?3) b
			WHERE a.value = b.value)
		ORDER BY seq LIMIT 1)`, ev.SourceID, ev.ID, string(keys))
	if err != nil || len(evs) == 0 {
		return domain.SourceEvent{}, false, err
	}
	return evs[0], true, nil
}

// Counts 返回某来源在 (since, until] 内落盘的来源事件数，以及当前在积压里（unjudged、expired）没有进入初筛结果的数目。
func Counts(tx *store.Tx, sourceID string, since, until time.Time) (ingested, backlog int, err error) {
	var in, bl int64 // store 只扫描 int64
	r, err := tx.Query(`SELECT
		COALESCE(SUM(CASE WHEN ingested_at > ? AND ingested_at <= ? THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN disposition IN (?, ?) THEN 1 ELSE 0 END), 0)
		FROM sources_runner_event WHERE source_id = ?`, since.UnixNano(), until.UnixNano(),
		string(domain.DispositionUnjudged), string(domain.DispositionExpired), sourceID)
	if err != nil {
		return 0, 0, err
	}
	defer r.Close()
	if r.Next() {
		err = r.Scan(&in, &bl)
	}
	ingested, backlog = int(in), int(bl)
	if err == nil {
		err = r.Err()
	}
	return
}

// SetDisposition 在调用方事务内给一条还是 pending 的来源事件写处置结果与（若有）建出的事项；
// d 为 unjudged 时 reason 是未判定的原因（domain.Unjudged*），其余处置忽略 reason。
// 这些列只由入站流水线经本函数与下面的积压函数维护；不记事件，调用方自己负责留痕。
func SetDisposition(tx *store.Tx, id string, d domain.Disposition, item, reason string) error {
	switch d {
	case domain.DispositionAttached, domain.DispositionProposed, domain.DispositionIgnored, domain.DispositionUnjudged,
		domain.DispositionDigest, domain.DispositionAlerted:
	default:
		return domain.NewError(domain.CodeInvalidRequest, "disposition "+string(d)+" cannot be set", "use attached, proposed, ignored, digest, alerted or unjudged")
	}
	if d != domain.DispositionUnjudged {
		reason = ""
	}
	n, err := tx.Exec(`UPDATE sources_runner_event SET disposition = ?, item = ?, unjudged_reason = ? WHERE id = ? AND disposition = ?`,
		string(d), item, reason, id, string(domain.DispositionPending))
	if err == nil && n == 0 {
		return domain.NewError(domain.CodeConflict, "source event "+id+" is not pending", "re-read the source event")
	}
	return err
}

// ---- 未判定积压（§9.3）：unjudged 与 expired 合称积压，expired 不再自动重判 ----

// rejudgeable 是自动重判的对象：因模型不可用或暂停而未判定的；原因为空是迁移前留下的，同样按模型不可用对待。
// 空原因与 undecided 是 v0.1 留下的，按 model_unavailable 对待（§6.10、§16.5）。
const rejudgeable = `disposition = 'unjudged' AND unjudged_reason IN ('', 'model_unavailable', 'undecided', 'models_paused')`

// Requeue 在调用方事务内把一条可重判的 unjudged 事件放回 pending，重判次数加一并返回新次数。不记事件。
func Requeue(tx *store.Tx, id string) (int, error) { return requeue(tx, id, rejudgeable) }

// RequeueBacklog 同 Requeue，对象是整个积压：unjudged（任何原因，含旧原因与 restored）与 expired。积压放开用（§9.3）。
func RequeueBacklog(tx *store.Tx, id string) (int, error) {
	return requeue(tx, id, `disposition IN ('unjudged', 'expired')`)
}

// RequeueOutbound 同 Requeue，对象是因外发范围未选择而未判定的事件；调用方先确认范围已选定（§14.14）。
func RequeueOutbound(tx *store.Tx, id string) (int, error) {
	return requeue(tx, id, `disposition = 'unjudged' AND unjudged_reason = 'outbound_unset'`)
}

func requeue(tx *store.Tx, id, where string) (int, error) {
	n, err := tx.Exec(`UPDATE sources_runner_event SET disposition = 'pending', unjudged_reason = '', rejudges = rejudges + 1
		WHERE id = ? AND `+where, id)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, domain.NewError(domain.CodeConflict, "source event "+id+" is not unjudged for lack of a model", "re-read the source event")
	}
	ev, err := Event(tx, id)
	return ev.Rejudges, err
}

// SetMergeKey 记下内核算出的合并键（§9.3）；来源自带键时写入的是同一个值。不记事件，调用方自己负责留痕。
func SetMergeKey(tx *store.Tx, id, key string) error {
	_, err := tx.Exec(`UPDATE sources_runner_event SET merge_key = ? WHERE id = ?`, key, id)
	return err
}

// Repoint 把来源事件指向的事项从 from 改成 to（拆分建议时，§9.3）；事件没指向 from 时不动。
func Repoint(tx *store.Tx, id, from, to string) error {
	_, err := tx.Exec(`UPDATE sources_runner_event SET item = ? WHERE id = ? AND item = ?`, to, id, from)
	return err
}

// Resolve 在调用方事务内结清一条积压事件：to 为 expired 时只接受 unjudged；为 proposed、ignored、digest 时接受 unjudged 与 expired
// （本人处理、只跑规则），proposed 同时关联事项，并且也接受 digest（简报"知会"条目转为建议，§3.12）与 reminded（口头提醒后补建）。
// ignored 与 reminded 还接受队列处理中的事件。不记事件，调用方自己负责留痕。
func Resolve(tx *store.Tx, id string, to domain.Disposition, item string) error {
	from := `disposition IN ('unjudged', 'expired')`
	switch to {
	case domain.DispositionExpired:
		from = `disposition = 'unjudged'`
	case domain.DispositionProposed:
		from = `(disposition IN ('unjudged', 'expired', 'digest', 'reminded') OR (disposition = 'pending' AND queue_state = 'running'))`
	case domain.DispositionIgnored, domain.DispositionReminded:
		from = `(disposition IN ('unjudged', 'expired') OR (disposition = 'pending' AND queue_state = 'running'))`
	case domain.DispositionDigest:
	default:
		return domain.NewError(domain.CodeInvalidRequest, "disposition "+string(to)+" cannot settle the backlog", "use proposed, ignored, reminded, digest or expired")
	}
	n, err := tx.Exec(`UPDATE sources_runner_event SET disposition = ?, item = ?,
		queue_state = CASE WHEN queue_state <> '' THEN 'done' ELSE queue_state END WHERE id = ? AND `+from, string(to), item, id)
	if err == nil && n == 0 {
		return domain.NewError(domain.CodeConflict, "source event "+id+" is not in the unjudged backlog or running in queue", "re-read the source event")
	}
	return err
}

// ProposeIgnored 在调用方事务内把一条被忽略的来源事件改为 proposed 并关联事项（抽检"该看"，§8.10）。
// 只接受 ignored；不记事件，调用方自己负责留痕。
func ProposeIgnored(tx *store.Tx, id, item string) error {
	n, err := tx.Exec(`UPDATE sources_runner_event SET disposition = ?, item = ? WHERE id = ? AND disposition = ?`,
		string(domain.DispositionProposed), item, id, string(domain.DispositionIgnored))
	if err == nil && n == 0 {
		return domain.NewError(domain.CodeConflict, "source event "+id+" is not ignored", "re-read the source event")
	}
	return err
}

// Reattach 在调用方事务内把建议 from 的来源事件（disposition=proposed）改挂到事项 to，记为 attached，挂靠状态取 state
// （补到自己的事项用 AttachProcessed；补到委派事项用 AttachPending 让它被转发，§9.4）。返回被改挂的事件，按落盘顺序。
// 不记事件，调用方自己负责留痕。
func Reattach(tx *store.Tx, from, to, state string) ([]domain.SourceEvent, error) {
	if state != AttachProcessed && state != AttachPending {
		return nil, domain.NewError(domain.CodeInvalidRequest, "attach state "+state+" cannot be set on reattach", "use pending or processed")
	}
	as, err := querySeq(tx, `WHERE disposition = ? AND item = ? ORDER BY seq`, string(domain.DispositionProposed), from)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		if _, err := tx.Exec(`UPDATE sources_runner_event SET disposition = ?, item = ?, attach_state = ? WHERE id = ?`,
			string(domain.DispositionAttached), to, state, a.ID); err != nil {
			return nil, err
		}
		out[i] = a.SourceEvent
	}
	return out, nil
}

// RejudgeCandidates 返回 since 之后发生、可自动重判的 unjudged 事件，至多 limit 条；重判次数少的在前，同次数按落盘顺序，
// 一条总是失败的事件不会一直挡在队首。
func RejudgeCandidates(tx *store.Tx, since time.Time, limit int) ([]domain.SourceEvent, error) {
	as, err := querySeq(tx, `WHERE `+rejudgeable+` AND occurred_at >= ? ORDER BY rejudges, seq LIMIT ?`, since.UnixNano(), limit)
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		out[i] = a.SourceEvent
	}
	return out, err
}

// OutboundUnset 返回 since 之后发生、因外发范围未选择而未判定的事件（选定后由入站模块放回重判），按落盘顺序。
func OutboundUnset(tx *store.Tx, since time.Time) ([]domain.SourceEvent, error) {
	as, err := querySeq(tx, `WHERE disposition = 'unjudged' AND unjudged_reason = 'outbound_unset' AND occurred_at >= ? ORDER BY seq`, since.UnixNano())
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		out[i] = a.SourceEvent
	}
	return out, err
}

// StaleUnjudged 返回 before 之前发生、仍是 unjudged 的事件 id（到期转 expired）。本人放回的（restored）除外：它们只经积压放开重判，不到期。
func StaleUnjudged(tx *store.Tx, before time.Time) ([]string, error) {
	return ids(tx, `WHERE disposition = 'unjudged' AND unjudged_reason <> 'restored' AND occurred_at < ? ORDER BY seq`, before.UnixNano())
}

// RestoreIgnored 在调用方事务内把一条 ignored 的来源事件放回积压：unjudged，原因 restored。不记事件，调用方自己负责留痕。
func RestoreIgnored(tx *store.Tx, id string) error {
	n, err := tx.Exec(`UPDATE sources_runner_event SET disposition = ?, unjudged_reason = ? WHERE id = ? AND disposition = ?`,
		string(domain.DispositionUnjudged), domain.UnjudgedRestored, id, string(domain.DispositionIgnored))
	if err == nil && n == 0 {
		return domain.NewError(domain.CodeConflict, "source event "+id+" is not ignored", "re-read the source event")
	}
	return err
}

// Backlog 返回积压事件（unjudged 与 expired）的 id；source 非空时只看该来源。
func Backlog(tx *store.Tx, source string) ([]string, error) {
	if source == "" {
		return ids(tx, `WHERE disposition IN ('unjudged', 'expired') ORDER BY seq`)
	}
	return ids(tx, `WHERE disposition IN ('unjudged', 'expired') AND source_id = ? ORDER BY seq`, source)
}

// CountExpired 返回已过期的积压事件数（健康视图只给计数）。
func CountExpired(tx *store.Tx) (int, error) {
	r, err := tx.Query(`SELECT COUNT(*) FROM sources_runner_event WHERE disposition = 'expired'`)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var n int64
	if r.Next() {
		err = r.Scan(&n)
	}
	return int(n), errors.Join(err, r.Err())
}

func ids(tx *store.Tx, tail string, args ...any) ([]string, error) {
	rows, err := tx.Query(`SELECT id FROM sources_runner_event `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// 挂靠消息状态（§9.4 attach_state）。
const (
	AttachPending    = "pending"
	AttachForwarded  = "forwarded"
	AttachProcessed  = "processed"
	AttachHandedBack = "handed_back"
	AttachReleased   = "released"
)

// attachFrom 是每个目标状态允许的前一状态；"" 表示尚未挂靠。
// "" → processed 是来源对象的更新：内容已直接写回事项，无需转发（§9.4）。
var attachFrom = map[string][]string{
	AttachPending:    {""},
	AttachForwarded:  {AttachPending},
	AttachProcessed:  {AttachForwarded, ""},
	AttachHandedBack: {AttachPending, AttachForwarded},
	AttachReleased:   {AttachPending, AttachForwarded},
}

// SetAttachState 在调用方事务内推进一条来源事件的挂靠状态，只允许 attachFrom 里的转移，否则是冲突。
// 从未挂靠（""）转入时同时把事项记为 disposition=attached；转入 handed_back、released 时把 disposition 放回 pending，
// 让事件重新进入判断流（item 保留，作关联线索）。item 只在从未挂靠转入时使用。
// 这两列只由跟进消息归属经本函数维护；不记事件，调用方自己负责留痕。
func SetAttachState(tx *store.Tx, id, to, item string) error {
	from, ok := attachFrom[to]
	if !ok {
		return domain.NewError(domain.CodeInvalidRequest, "attach state "+to+" cannot be set", "use pending, forwarded, processed, handed_back or released")
	}
	for _, f := range from {
		var (
			n   int64
			err error
		)
		switch {
		case f == "": // 首次挂靠
			// 积压事件（unjudged、expired）、digest、只口头提醒过的（reminded）与队列处理中的 pending 事件均可挂靠；原因随之清空，在队列里的标为 done。
			n, err = tx.Exec(`UPDATE sources_runner_event SET attach_state = ?, disposition = ?, item = ?, unjudged_reason = '',
				queue_state = CASE WHEN queue_state <> '' THEN 'done' ELSE queue_state END
				WHERE id = ? AND attach_state = ? AND disposition IN (?, 'unjudged', 'expired', 'digest', 'reminded')`,
				to, string(domain.DispositionAttached), item, id, f, string(domain.DispositionPending))
		case to == AttachHandedBack || to == AttachReleased:
			n, err = tx.Exec(`UPDATE sources_runner_event SET attach_state = ?, disposition = ?, queue_state = '', queue_level = '', queue_run = '', queue_tries = 0
				WHERE id = ? AND attach_state = ? AND disposition = ?`,
				to, string(domain.DispositionPending), id, f, string(domain.DispositionAttached))
		default: // forwarded、processed：处置不变
			n, err = tx.Exec(`UPDATE sources_runner_event SET attach_state = ? WHERE id = ? AND attach_state = ? AND disposition = ?`,
				to, id, f, string(domain.DispositionAttached))
		}
		if err != nil || n > 0 {
			return err
		}
	}
	return domain.NewError(domain.CodeConflict, "source event "+id+" cannot move to attach state "+to, "re-read the source event")
}

// Origins 返回去重域 dedupeDomain 里带关联键 key 的来源事件建出的事项（disposition=proposed），按 id 排序、不重复。
// dedupeDomain 为空表示不限去重域，只给全局唯一的对象键用（§9.4）；其他关联键只在同一去重域内比较。
func Origins(tx *store.Tx, dedupeDomain, key string) ([]string, error) {
	rows, err := tx.Query(`SELECT DISTINCT item FROM sources_runner_event
		WHERE (? = '' OR dedupe_domain = ?) AND disposition = ? AND item != ''
		AND EXISTS (SELECT 1 FROM json_each(correlation_keys) WHERE value = ?) ORDER BY item`,
		dedupeDomain, dedupeDomain, string(domain.DispositionProposed), key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ObjectKeys returns, sorted and without duplicates, the correlation keys of the upstream objects an item itself tracks:
// those of the source events that built it or were merged into it (disposition proposed), and those of the messages the
// kernel attached to it by correlation key as updates or echoes of the same object (attach_state processed). Messages
// attached by judgment (inbound.attach_event by any caller, still pending) do not count: attaching relates an event to an
// item, it does not make the event's object the item's own (§9.4). Keys from every dedupe domain count: the same object
// may reach the ledger through more than one source.
func ObjectKeys(tx *store.Tx, item string) ([]string, error) {
	rows, err := tx.Query(`SELECT DISTINCT k.value FROM sources_runner_event e, json_each(e.correlation_keys) k
		WHERE e.item = ? AND (e.disposition = ? OR (e.disposition = ? AND e.attach_state = ?)) ORDER BY k.value`,
		item, string(domain.DispositionProposed), string(domain.DispositionAttached), AttachProcessed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Attachment 是挂在某事项上的来源事件，Seq 是它的落盘顺序（跟进消息的确认游标）。
type Attachment struct {
	domain.SourceEvent
	Seq int64
}

// Attachments 按落盘顺序返回挂在事项上、仍是 attached 的来源事件。
func Attachments(tx *store.Tx, item string) ([]Attachment, error) {
	return querySeq(tx, `WHERE disposition = ? AND item = ? ORDER BY seq`, string(domain.DispositionAttached), item)
}

// heldWhere reads an item's events through the partial index sources_runner_event_item: item <> '' lets the planner
// use it (an empty item holds nothing), and the index's seq gives the order without a sort.
const heldWhere = `WHERE (item = ? AND item <> '' AND disposition IN (?, ?))`

// Held 按落盘顺序返回事项名下的全部来源事件：指向它的建议来源与挂靠消息，加上 also 里列出的（建议的 sources 可能含已不指向它的旧记录）。
func Held(tx *store.Tx, item string, also []string) ([]domain.SourceEvent, error) {
	where, args := heldWhere, []any{item, string(domain.DispositionProposed), string(domain.DispositionAttached)}
	if len(also) > 0 {
		where += ` OR id IN (?` + strings.Repeat(`,?`, len(also)-1) + `)`
		for _, id := range also {
			args = append(args, id)
		}
	}
	as, err := querySeq(tx, where+` ORDER BY seq`, args...)
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		out[i] = a.SourceEvent
	}
	return out, err
}

// EventPage 按落盘顺序返回这些来源（sources 为空时全部来源）after 之后的至多 limit 条事件，ds 非空时只看这些处置；还有下一页时 next 是下一次的 after，否则为 0。
func EventPage(tx *store.Tx, sources []string, ds []domain.Disposition, after int64, limit int) ([]domain.SourceEvent, int64, error) {
	where, args := `WHERE seq > ?`, []any{after}
	if len(sources) > 0 { // empty: every source, including the retired chat capture and sources no longer registered
		where = `WHERE source_id IN (?` + strings.Repeat(`,?`, len(sources)-1) + `) AND seq > ?`
		args = args[:0]
		for _, id := range sources {
			args = append(args, id)
		}
		args = append(args, after)
	}
	if len(ds) > 0 {
		where += ` AND disposition IN (?` + strings.Repeat(`,?`, len(ds)-1) + `)`
		for _, d := range ds {
			args = append(args, string(d))
		}
	}
	as, err := querySeq(tx, where+` ORDER BY seq LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(as) > limit {
		next, as = as[limit-1].Seq, as[:limit]
	}
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		out[i] = a.SourceEvent
	}
	return out, next, nil
}

// EventPageRecent 按落盘从新到旧返回一页；offset 是已返回的条数，next 为 0 表示没有下一页。
// shortcut: 偏移翻页，翻页期间有新事件落盘时会重复读到一条；需要严格翻页时再改按序号游标。
func EventPageRecent(tx *store.Tx, sourceID string, ds []domain.Disposition, offset int64, limit int) ([]domain.SourceEvent, int64, error) {
	where, args := `WHERE source_id = ?`, []any{sourceID}
	if len(ds) > 0 {
		where += ` AND disposition IN (?` + strings.Repeat(`,?`, len(ds)-1) + `)`
		for _, d := range ds {
			args = append(args, string(d))
		}
	}
	as, err := querySeq(tx, where+` ORDER BY seq DESC LIMIT ? OFFSET ?`, append(args, limit+1, offset)...)
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(as) > limit {
		next, as = offset+int64(limit), as[:limit]
	}
	out := make([]domain.SourceEvent, len(as))
	for i, a := range as {
		out[i] = a.SourceEvent
	}
	return out, next, nil
}

func querySeq(tx *store.Tx, tail string, args ...any) ([]Attachment, error) {
	rows, err := tx.Query(`SELECT seq, `+eventCols+` FROM sources_runner_event `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attachment
	for rows.Next() {
		var (
			a                      Attachment
			at, verified, rejudges int64
			allDay                 int64
			keys, disp             string
			x                      extraCols
		)
		e := &a.SourceEvent
		if err := rows.Scan(&a.Seq, &e.ID, &e.SourceID, &e.DedupeKey.Domain, &e.DedupeKey.EventID, &e.Type, &e.Subject, &e.Summary,
			&e.Detail, &e.Link, &at, &keys, &e.Sender, &verified, &disp, &e.Item, &e.AttachState, &e.UnjudgedReason, &rejudges, &x.metrics, &e.MergeKey, &x.items, &e.Judgment, &x.messages, &x.prev,
			&e.DueAt, &e.StartsAt, &e.EndsAt, &allDay, &e.Queue, &e.QueueLevel, &e.Version); err != nil {
			return nil, err
		}
		e.AllDay = allDay != 0
		if err := x.fill(e); err != nil {
			return nil, err
		}
		e.OccurredAt, e.SenderVerified, e.Disposition = time.Unix(0, at).UTC(), verified != 0, domain.Disposition(disp)
		e.Rejudges = int(rejudges)
		if err := json.Unmarshal([]byte(keys), &e.CorrelationKeys); err != nil {
			return nil, fmt.Errorf("runner: event %s correlation_keys: %w", e.ID, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// extraCols 是 v2 新增、需要解码的 JSON 列（空串表示没有）。
type extraCols struct{ metrics, items, messages, prev string }

func (x extraCols) fill(e *domain.SourceEvent) error {
	for _, c := range []struct {
		raw, name string
		dst       any
	}{{x.metrics, "metrics", &e.Metrics}, {x.items, "items", &e.Items}, {x.messages, "messages", &e.Messages}, {x.prev, "prev_metrics", &e.PrevMetrics}} {
		if c.raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(c.raw), c.dst); err != nil {
			return fmt.Errorf("runner: event %s %s: %w", e.ID, c.name, err)
		}
	}
	return nil
}

// Event 按 id 读一条来源事件。
func Event(tx *store.Tx, id string) (domain.SourceEvent, error) {
	es, err := queryEvents(tx, `WHERE id = ?`, id)
	if err != nil {
		return domain.SourceEvent{}, err
	}
	if len(es) == 0 {
		return domain.SourceEvent{}, domain.NewError(domain.CodeNotFound, "source event "+id+" not found", "list the source's events or the item's attached messages")
	}
	return es[0], nil
}

func queryEvents(tx *store.Tx, where string, args ...any) ([]domain.SourceEvent, error) {
	rows, err := tx.Query(`SELECT `+eventCols+` FROM sources_runner_event `+where+` ORDER BY seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.SourceEvent
	for rows.Next() {
		var (
			e                      domain.SourceEvent
			at, verified, rejudges int64
			allDay                 int64
			keys, disp             string
			x                      extraCols
		)
		if err := rows.Scan(&e.ID, &e.SourceID, &e.DedupeKey.Domain, &e.DedupeKey.EventID, &e.Type, &e.Subject, &e.Summary,
			&e.Detail, &e.Link, &at, &keys, &e.Sender, &verified, &disp, &e.Item, &e.AttachState, &e.UnjudgedReason, &rejudges, &x.metrics, &e.MergeKey, &x.items, &e.Judgment, &x.messages, &x.prev,
			&e.DueAt, &e.StartsAt, &e.EndsAt, &allDay, &e.Queue, &e.QueueLevel, &e.Version); err != nil {
			return nil, err
		}
		e.AllDay = allDay != 0
		if err := x.fill(&e); err != nil {
			return nil, err
		}
		e.OccurredAt, e.SenderVerified, e.Disposition = time.Unix(0, at).UTC(), verified != 0, domain.Disposition(disp)
		e.Rejudges = int(rejudges)
		if err := json.Unmarshal([]byte(keys), &e.CorrelationKeys); err != nil {
			return nil, fmt.Errorf("runner: event %s correlation_keys: %w", e.ID, err)
		}
		if len(e.CorrelationKeys) == 0 {
			e.CorrelationKeys = nil
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Rejects 按发生顺序返回某来源没有入账的输出行及原因。
func Rejects(tx *store.Tx, sourceID string) ([]Reject, error) {
	out, _, err := RejectPage(tx, sourceID, 0, math.MaxInt32)
	return out, err
}

// RejectPage 按发生顺序返回某来源 after 之后的至多 limit 条拒收记录；还有下一页时 next 是下一次的 after，否则为 0（与 EventPage 同一约定）。
func RejectPage(tx *store.Tx, sourceID string, after int64, limit int) ([]Reject, int64, error) {
	out, seqs, err := queryRejects(tx, `AND seq > ? ORDER BY seq LIMIT ?`, sourceID, after, limit+1)
	if err != nil || len(out) <= limit {
		return out, 0, err
	}
	return out[:limit], seqs[limit-1], nil
}

// RejectPageRecent 从新到旧返回拒收记录；与 EventPageRecent 同一约定：offset 是已返回的条数，还有下一页时 next 是下一次的 offset。
func RejectPageRecent(tx *store.Tx, sourceID string, offset int64, limit int) ([]Reject, int64, error) {
	out, _, err := queryRejects(tx, `ORDER BY seq DESC LIMIT ? OFFSET ?`, sourceID, limit+1, offset)
	if err != nil || len(out) <= limit {
		return out, 0, err
	}
	return out[:limit], offset + int64(limit), nil
}

func queryRejects(tx *store.Tx, tail, sourceID string, args ...any) ([]Reject, []int64, error) {
	rows, err := tx.Query(`SELECT seq, source_id, run_id, line, reason, raw, at FROM sources_runner_reject WHERE source_id = ? `+tail, append([]any{sourceID}, args...)...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var (
		out  []Reject
		seqs []int64
	)
	for rows.Next() {
		var (
			j             Reject
			seq, line, at int64
		)
		if err := rows.Scan(&seq, &j.SourceID, &j.RunID, &line, &j.Reason, &j.Raw, &at); err != nil {
			return nil, nil, err
		}
		j.Line, j.At = int(line), time.Unix(0, at).UTC()
		out, seqs = append(out, j), append(seqs, seq)
	}
	return out, seqs, rows.Err()
}

// Unjudged 按落盘顺序返回判断型初筛未能判定的来源事件（disposition 为 unjudged）；健康视图只读。
func Unjudged(tx *store.Tx) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE disposition = ?`, string(domain.DispositionUnjudged))
}

// stripWindow removes APA's own injected blocks from a conversation window before it is recorded (§9.3): the
// messages, the summary and the body. This is the one place it happens, for pulled and pushed windows alike; what
// each harness itself injects is left out by its exporter.
func stripWindow(ev parsedEvent) parsedEvent {
	ev.Summary, ev.Detail = inject.StripMaterial(ev.Summary), inject.StripMaterial(ev.Detail)
	items := make([]domain.EventMessage, 0, len(ev.Items))
	for _, m := range ev.Items {
		m.Text = inject.StripMaterial(m.Text)
		if m.Text == "" && len(m.Attachments) == 0 {
			continue // the message was only APA's own block
		}
		items = append(items, m)
	}
	ev.Items = items
	return ev
}
