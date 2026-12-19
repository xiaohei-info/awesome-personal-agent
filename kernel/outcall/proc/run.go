// Package proc 是外呼调用器的子进程部分（设计 §7.7、§6.11）：
// Run 的写入接口（在调用方事务内入队）、长时/短任务两个队列的额度与优先级、
// 白名单环境、超时杀进程组，以及重启恢复。
// 本包不发通知也不发事件，结果只交回调用模块（Options.OnResult）。
package proc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Queue 是子进程额度的两个互不挤占的队列（§7.7）。
type Queue string

const (
	QueueLong  Queue = "long"  // task、background，受 max_subprocesses 限制
	QueueShort Queue = "short" // source、transform、reader，受 max_short_subprocesses 限制
	// QueueExternal 是进程不在本机的 Run（唤醒真实主会话，§13.6）：不占额度、调度器不拉起，写入即 running；
	// 由调用模块按回执 Settle，到期由调度器按超时落账，重启恢复不判失败。
	QueueExternal Queue = "external"
)

// QueueOf 返回类别所属队列；judge、generate 走 HTTP，不起子进程，ok 为 false。
func QueueOf(c domain.RunCategory) (q Queue, ok bool) {
	switch c {
	case domain.RunTask, domain.RunBackground, domain.RunSourceBatch:
		return QueueLong, true
	case domain.RunSource, domain.RunTransform, domain.RunReader:
		return QueueShort, true
	}
	return "", false
}

// Module 是本模块在存储层登记的迁移。命令规格随 Run 落账本，重启后 queued 的 Run 才能原样重新执行；
// 运行凭据等秘密不入账本，由 Options.Env 在启动时注入。
var Module = store.Module{Name: "outcall_proc", Migrations: []store.Migration{{
	Version: 1, Name: "create-run",
	SQL: `CREATE TABLE outcall_run (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT NOT NULL UNIQUE,
	queue TEXT NOT NULL,
	category TEXT NOT NULL,
	runner TEXT NOT NULL,
	launch TEXT NOT NULL,
	target TEXT NOT NULL,
	harness TEXT NOT NULL,
	session_id TEXT NOT NULL,
	access TEXT NOT NULL,
	basis TEXT NOT NULL,
	chain_depth INTEGER NOT NULL,
	state TEXT NOT NULL,
	exit_code INTEGER,
	started_at INTEGER NOT NULL DEFAULT 0,
	finished_at INTEGER NOT NULL DEFAULT 0,
	timeout INTEGER NOT NULL,
	fingerprint TEXT NOT NULL,
	spec TEXT NOT NULL,
	explicit INTEGER NOT NULL,
	enqueued_at INTEGER NOT NULL,
	pgid INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX outcall_run_state ON outcall_run(queue, state, explicit, seq);
CREATE INDEX outcall_run_target ON outcall_run(target, state);`,
}, {
	// 账本结构版本 3：判断记录（§6.16）。不含资料正文；levels 是逐级结果的 JSON；
	// review 为空表示未抽检，否则 should_see 或 correct。物理删除来源事件或事项时按 subject 一并删除。
	Version: 2, Ledger: 3, Name: "ledger-v3-judgment",
	SQL: `CREATE TABLE outcall_judgment (
	id TEXT PRIMARY KEY,
	use TEXT NOT NULL,
	template TEXT NOT NULL,
	subject TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT '',
	fingerprint TEXT NOT NULL,
	band TEXT NOT NULL,
	levels TEXT NOT NULL,
	decided_by TEXT NOT NULL,
	answer TEXT NOT NULL,
	low_confidence INTEGER NOT NULL DEFAULT 0,
	shadow INTEGER NOT NULL DEFAULT 0,
	review TEXT NOT NULL DEFAULT '',
	reviewed_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX outcall_judgment_subject ON outcall_judgment(subject);
CREATE INDEX outcall_judgment_use ON outcall_judgment(use, created_at);
CREATE INDEX outcall_judgment_source ON outcall_judgment(source, created_at) WHERE source <> '';`,
}, {
	// Ledger structure version 20 (performance): indexes only, no data change. Runs still queued or running by
	// category (what is running now), a target's runs newest first (an item's last run), and runs of a category
	// in order (the runs list, health, retention of source fetches).
	Version: 3, Ledger: 20, Name: "ledger-v20-run-indexes",
	SQL: `CREATE INDEX outcall_run_active ON outcall_run(category, state, seq) WHERE state IN ('queued', 'running');
CREATE INDEX outcall_run_target_seq ON outcall_run(target, seq DESC);
CREATE INDEX outcall_run_category ON outcall_run(category, seq);`,
}, {
	// Ledger structure version 21 (daily review, §9.3): the harness session of each run, looked up when a conversation
	// window arrives so that APA's own sessions are left out. Index only; sessions are filled in as runs settle.
	Version: 4, Ledger: 21, Name: "ledger-v21-run-session",
	SQL: `CREATE INDEX outcall_run_session ON outcall_run(session_id) WHERE session_id <> '';`,
}, {
	// Ledger structure version 27 (crash safety, §13.6): acked = 0 marks a terminal run whose result has not been handed
	// back to the calling modules yet. Settle clears it in the settling transaction, Dispatcher.Deliver sets it once
	// OnResult has returned, and Recover hands the runs still at 0 back again after a restart. Existing rows read as
	// handed back, so an upgrade replays no history.
	Version: 5, Ledger: 27, Name: "ledger-v27-run-acked",
	SQL: `ALTER TABLE outcall_run ADD COLUMN acked INTEGER NOT NULL DEFAULT 1;
CREATE INDEX outcall_run_unacked ON outcall_run(seq) WHERE acked = 0;`,
}}}

// Spec 是子进程的统一契约："命令 + stdin JSON → 退出码 + stdout"。
type Spec struct {
	Agent     *domain.AgentSnapshot `json:"agent,omitempty"`
	OptionEnv map[string]string     `json:"option_env,omitempty"`
	Command   []string              `json:"command"` // argv，Command[0] 是可执行文件
	Stdin     json.RawMessage       `json:"stdin"`   // 必须是合法 JSON；空则传 {}
	Dir       string                `json:"dir"`     // 工作目录：运行目录，或模板声明的项目检出（projects.WorkDir）
	// RunDir 是 agent 运行的运行目录。
	RunDir string `json:"run_dir,omitempty"`
	// StdoutLimit 大于 0 表示 stdout 是不透明的字节（来源程序 fetch 模式取回的附件，§9.2）：整段保留到该字节数，
	// 不按行切、不裁末尾；超过即 Result.Overflow，超出部分丢弃。
	StdoutLimit int `json:"stdout_limit,omitempty"`
	// Cancel 是运行没有成功结束（失败、超时、关停、重启后没了进程）时调一次的取消命令（声明的 headless.cancel，已展开）：
	// 内核杀掉的只是本机进程，执行者在别处起的会话靠它停。输出不入账，只把失败记进运行附注。
	Cancel []string `json:"cancel,omitempty"`
	// Await 是续等命令（声明的 headless.await，已展开）：执行者那边的会话不随本机进程结束时才有。有它的运行在内核关停时
	// 只杀本机进程，Run 留在 running、不调 Cancel；重启后 Recover 在同一个 Run 上改跑它，时限从首次拉起算。
	Await []string `json:"await,omitempty"`
	// Steer 是递话命令（声明的 headless.steer，已展开，正文占位 {text} 留到递话时替换）：没有它的运行不能递话（Dispatcher.Steer）。
	Steer []string `json:"steer,omitempty"`
	// Inspect 是回读实际模型与思考档的命令（声明的 headless.inspect，已展开）：拉起后由调用模块经 Dispatcher.Inspect 调用。
	Inspect *domain.RunInspect `json:"inspect,omitempty"`
	// Exits 是声明里与重试、中断有关的退出码语义（headless.exit_codes 的 unreachable、gone、not_started）：
	// 暂时连不上不判失败、不调 Cancel，按 retry 退避再试；见 Dispatcher.run。
	Exits domain.RunExits `json:"exits,omitzero"`
}

// Request 是入队请求。Run.ID 为空时自动生成；State 总是被置为 queued。
type Request struct {
	Run      domain.Run
	Spec     Spec
	Explicit bool // 本人显式触发：在所在队列内优先
	External bool // 进程不在本机（QueueExternal）：不需要 Spec.Command
}

// Record 是账本里的一条 Run 及其执行附注。
type Record struct {
	Seq      int64 // enqueue order
	Run      domain.Run
	Queue    Queue
	Spec     Spec
	Explicit bool
	Reason   string // 失败、超时、恢复的原因；成功为空
	PGID     int    // 运行中子进程的进程组，0 表示尚未拉起
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the run request")
}

// inFlightGuarded 为真的类别遵守"同一目标同时只有一个排队或运行中的 Run"：
// 事项的任务型/后台运行（不变量 7）与来源拉取（定时到期不重复入队）。
func inFlightGuarded(c domain.RunCategory) bool {
	return c == domain.RunTask || c == domain.RunBackground || c == domain.RunSource || c == domain.RunSourceBatch
}

// CountTargetSince 统计某个运行目标自 since（含）以来入队的次数（供来源处理线每日批数上限使用：只数来源批处理，不数每日回看）。
func CountTargetSince(tx *store.Tx, target string, since time.Time) (int, error) {
	r, err := tx.Query(`SELECT COUNT(*) FROM outcall_run WHERE target = ? AND enqueued_at >= ?`, target, since.UnixNano())
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var n int64
	if r.Next() {
		if err := r.Scan(&n); err != nil {
			return 0, err
		}
	}
	return int(n), r.Err()
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}

// Enqueue 在调用方事务内写入一条 queued 的 Run（与投影、Event 一起提交；提交后才会被执行）。
// 同一目标已有排队或运行中的 Run（带目标事项的排队运行算在途）时返回 conflict，事务内不写任何东西。
func Enqueue(tx *store.Tx, req Request, now time.Time) (domain.Run, error) {
	r := req.Run
	q, ok := QueueOf(r.Category)
	if req.External {
		q = QueueExternal
	}
	switch {
	case !ok:
		return domain.Run{}, invalid(fmt.Sprintf("category %q does not start a subprocess", r.Category))
	case !req.External && (len(req.Spec.Command) == 0 || req.Spec.Command[0] == ""):
		return domain.Run{}, invalid("command is empty")
	case r.TimeoutSec <= 0:
		return domain.Run{}, invalid("timeout must be positive")
	case r.ChainDepth < 0:
		return domain.Run{}, invalid("chain_depth < 0")
	case len(req.Spec.Stdin) > 0 && !json.Valid(req.Spec.Stdin):
		return domain.Run{}, invalid("stdin is not valid JSON")
	}
	if inFlightGuarded(r.Category) && r.Target != "" {
		busy, err := InFlight(tx, r.Target)
		if err != nil {
			return domain.Run{}, err
		}
		if busy {
			return domain.Run{}, domain.NewError(domain.CodeConflict, "target already has a queued or running run", "wait for the current run to finish")
		}
	}
	if r.ID == "" {
		id, err := newID()
		if err != nil {
			return domain.Run{}, err
		}
		r.ID = id
	}
	r.State, r.ExitCode, r.StartedAt, r.FinishedAt = domain.RunQueued, nil, nil, nil
	var started int64
	if req.External {
		r.State, r.StartedAt, started = domain.RunRunning, &now, now.UnixNano()
	}
	spec := req.Spec
	spec.Agent = r.AgentSnapshot
	if len(spec.Stdin) == 0 {
		spec.Stdin = json.RawMessage(`{}`)
	}
	specJSON, _ := json.Marshal(spec)
	basis, _ := json.Marshal(r.Basis)
	_, err := tx.Exec(`INSERT INTO outcall_run (id, queue, category, runner, launch, target, harness, session_id, access,
		basis, chain_depth, state, timeout, fingerprint, spec, explicit, enqueued_at, started_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, string(q), string(r.Category), r.Runner, r.Launch, r.Target, r.Harness, r.SessionID, r.Access,
		string(basis), int64(r.ChainDepth), string(r.State), int64(r.TimeoutSec), r.Fingerprint,
		string(specJSON), b2i(req.Explicit), now.UnixNano(), started)
	if err != nil {
		return domain.Run{}, err
	}
	return r, nil
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

const cols = `seq, id, queue, category, runner, launch, target, harness, session_id, access, basis, chain_depth, state,
	exit_code, started_at, finished_at, timeout, fingerprint, spec, explicit, pgid, reason`

func scan(rows *store.Rows) (Record, error) {
	var (
		rec                                 Record
		id, queue, cat, runner, launch, tgt string
		harness, sid, access, basis, state  string
		depth, started, finished, timeout   int64
		fp, spec, reason                    string
		explicit, pgid, seq                 int64
		exit                                any
	)
	if err := rows.Scan(&seq, &id, &queue, &cat, &runner, &launch, &tgt, &harness, &sid, &access, &basis, &depth, &state,
		&exit, &started, &finished, &timeout, &fp, &spec, &explicit, &pgid, &reason); err != nil {
		return rec, err
	}
	r := domain.Run{ID: id, Category: domain.RunCategory(cat), Runner: runner, Launch: launch, Target: tgt,
		Harness: harness, SessionID: sid, Access: access, ChainDepth: int(depth), State: domain.RunState(state),
		TimeoutSec: int(timeout), Fingerprint: fp}
	if err := json.Unmarshal([]byte(basis), &r.Basis); err != nil {
		return rec, fmt.Errorf("proc: run %s basis: %w", id, err)
	}
	if err := json.Unmarshal([]byte(spec), &rec.Spec); err != nil {
		return rec, fmt.Errorf("proc: run %s spec: %w", id, err)
	}
	r.AgentSnapshot = rec.Spec.Agent
	r.Steerable = len(rec.Spec.Steer) > 0 && !r.State.Terminal()
	if n, ok := exit.(int64); ok {
		c := int(n)
		r.ExitCode = &c
	}
	if started != 0 {
		t := time.Unix(0, started)
		r.StartedAt = &t
	}
	if finished != 0 {
		t := time.Unix(0, finished)
		r.FinishedAt = &t
	}
	r.Fault = FaultOf(r.State, r.ExitCode, reason, r.TimeoutSec)
	rec.Seq, rec.Run, rec.Queue, rec.Explicit, rec.PGID, rec.Reason = seq, r, Queue(queue), explicit != 0, int(pgid), reason
	return rec, nil
}

func query(tx *store.Tx, where string, args ...any) ([]Record, error) {
	rows, err := tx.Query("SELECT "+cols+" FROM outcall_run "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		rec, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Get 按 id 取 Run；不存在返回 not_found。
func Get(tx *store.Tx, id string) (Record, error) {
	recs, err := query(tx, "WHERE id = ?", id)
	if err != nil {
		return Record{}, err
	}
	if len(recs) == 0 {
		return Record{}, domain.NewError(domain.CodeNotFound, "run not found", "list runs to find the id")
	}
	return recs[0], nil
}

// List 按入队顺序返回全部 Run（`apa run list` 的依据）。
func List(tx *store.Tx) ([]Record, error) { return query(tx, "ORDER BY seq") }

// Filter selects runs for Query; empty fields do not restrict. Before is a run id: only runs enqueued before it.
// Match, when set, is applied in Go after the SQL conditions (fields kept in the run snapshot) and before Limit.
type Filter struct {
	States     []domain.RunState
	Categories []domain.RunCategory
	Target     string
	Before     string
	// FinishedSince keeps only runs not finished yet or finished at or after it.
	FinishedSince time.Time
	// Newest returns the newest runs first; otherwise runs come in enqueue order.
	Newest bool
	Limit  int // 0 is no limit
	Match  func(Record) bool
}

// ErrNoSuchRun is returned by Query when Filter.Before is not a run id.
var ErrNoSuchRun = errors.New("proc: no such run")

// Query returns the runs that match f, reading only them through the indexes instead of the whole table.
func Query(tx *store.Tx, f Filter) ([]Record, error) {
	where, args := []string{"1"}, []any{}
	if f.Before != "" {
		var seq int64
		r, err := tx.Query("SELECT seq FROM outcall_run WHERE id = ?", f.Before)
		if err != nil {
			return nil, err
		}
		found := r.Next()
		if found {
			err = r.Scan(&seq)
		}
		if cerr := r.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrNoSuchRun
		}
		where, args = append(where, "seq < ?"), append(args, seq)
	}
	if f.Target != "" {
		where, args = append(where, "target = ?"), append(args, f.Target)
	}
	if !f.FinishedSince.IsZero() {
		where, args = append(where, "(finished_at = 0 OR finished_at >= ?)"), append(args, f.FinishedSince.UnixNano())
	}
	if len(f.Categories) > 0 {
		where = append(where, "category IN (?"+strings.Repeat(", ?", len(f.Categories)-1)+")")
		for _, c := range f.Categories {
			args = append(args, string(c))
		}
	}
	if len(f.States) > 0 {
		// States are written as literals so that state IN ('queued', 'running') matches the partial index outcall_run_active.
		lits := make([]string, len(f.States))
		for i, s := range f.States {
			lits[i] = "'" + strings.ReplaceAll(string(s), "'", "''") + "'"
		}
		where = append(where, "state IN ("+strings.Join(lits, ", ")+")")
	}
	order := "seq"
	if f.Newest {
		order = "seq DESC"
	}
	q := "SELECT " + cols + " FROM outcall_run WHERE " + strings.Join(where, " AND ") + " ORDER BY " + order
	if f.Limit > 0 && f.Match == nil {
		q, args = q+" LIMIT ?", append(args, int64(f.Limit))
	}
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		rec, err := scan(rows)
		if err != nil {
			return nil, err
		}
		if f.Match != nil && !f.Match(rec) {
			continue
		}
		out = append(out, rec)
		if f.Limit > 0 && len(out) == f.Limit {
			break
		}
	}
	return out, rows.Err()
}

// Latest returns the id of the most recently enqueued run on target; empty when it has none.
func Latest(tx *store.Tx, target string) (string, error) {
	r, err := tx.Query("SELECT id FROM outcall_run WHERE target = ? ORDER BY seq DESC LIMIT 1", target)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var id string
	if r.Next() {
		err = r.Scan(&id)
	}
	if err == nil {
		err = r.Err()
	}
	return id, err
}

// LiveItemTargetsAfter returns the item targets (distinct) of runs enqueued after seq that succeeded or are still
// queued or running.
func LiveItemTargetsAfter(tx *store.Tx, seq int64) ([]string, error) {
	r, err := tx.Query(`SELECT DISTINCT target FROM outcall_run WHERE seq > ? AND state IN ('succeeded', 'running', 'queued')
		AND target LIKE 'itm\_%' ESCAPE '\'`, seq)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []string
	for r.Next() {
		var t string
		if err := r.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, r.Err()
}

// ExpireFinished deletes the runs of category that ended (any terminal state) before cut and returns how many.
// Retention uses it for source fetches only (§6.15): their outcome is kept in the source statistics and run.finished.
func ExpireFinished(tx *store.Tx, category domain.RunCategory, cut time.Time) (int64, error) {
	return tx.Exec(`DELETE FROM outcall_run WHERE category = ? AND state IN ('succeeded', 'failed', 'timeout', 'stopped', 'interrupted')
		AND finished_at > 0 AND finished_at < ?`, string(category), cut.UnixNano())
}

// SetStdin replaces the stdin recorded in the spec of a finished run (it is no longer read once the run ended); a run
// still queued or running is left as it is. The source runner uses it to drop the cursor a fetch was given.
func SetStdin(tx *store.Tx, id string, stdin json.RawMessage) error {
	rec, err := Get(tx, id)
	if err != nil || !rec.Run.State.Terminal() {
		return err
	}
	rec.Spec.Stdin = stdin
	b, err := json.Marshal(rec.Spec)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE outcall_run SET spec = ? WHERE id = ?", string(b), id)
	return err
}

// SetSession records the harness session a run ended up in (§9.3): the session its declaration assigned is stored at
// enqueue; the one taken from the output (headless.session.extract) is stored by the calling module when the run settles.
// An empty sid leaves the record as it is.
func SetSession(tx *store.Tx, id, sid string) error {
	if sid == "" {
		return nil
	}
	_, err := tx.Exec(`UPDATE outcall_run SET session_id = ? WHERE id = ? AND session_id <> ?`, sid, id, sid)
	return err
}

// FillSession records sid on a run that has no session yet (the one-time backfill of §16.5); it reports whether it did.
func FillSession(tx *store.Tx, id, sid string) (bool, error) {
	if sid == "" {
		return false, nil
	}
	n, err := tx.Exec(`UPDATE outcall_run SET session_id = ? WHERE id = ? AND session_id = ''`, sid, id)
	return n > 0, err
}

// runSessionSQL repeats the predicate of the partial index outcall_run_session so that SQLite can use it for a bound sid.
const runSessionSQL = `SELECT 1 FROM outcall_run WHERE session_id = ? AND session_id <> '' LIMIT 1`

// RunSession reports whether sid is the harness session of a run APA started (background, task, resume or batch
// runs alike): conversation windows of these sessions are not reviewed (§9.3).
func RunSession(tx *store.Tx, sid string) (bool, error) {
	if sid == "" {
		return false, nil
	}
	r, err := tx.Query(runSessionSQL, sid)
	if err != nil {
		return false, err
	}
	defer r.Close()
	return r.Next(), r.Err()
}

// InFlight 报告目标是否有排队或运行中的 Run；带目标事项的排队运行算在途。
func InFlight(tx *store.Tx, target string) (bool, error) {
	recs, err := query(tx, "WHERE target = ? AND state IN ('queued','running') LIMIT 1", target)
	return len(recs) > 0, err
}

// Unfinished 返回全部排队或运行中的 Run，按入队顺序（声明接管据它判断执行者有没有在途运行）。
func Unfinished(tx *store.Tx) ([]Record, error) {
	// Without statistics the planner scans the whole table for this; the partial index holds just these rows. Every
	// request of an Agent key reads it (executors.LiveRuns).
	return query(tx, "INDEXED BY outcall_run_active WHERE state IN ('queued', 'running') ORDER BY seq")
}

// Active 返回目标是 target 的排队或运行中的 Agent 运行（后台与任务型），按入队顺序。事项结束时据此停下它们（§13.6）。
func Active(tx *store.Tx, target string) ([]Record, error) {
	return query(tx, "WHERE target = ? AND state IN ('queued','running') AND category IN (?, ?) ORDER BY seq",
		target, string(domain.RunBackground), string(domain.RunTask))
}

// External 返回运行中的外部 Run（QueueExternal），供调用模块按回执收尾。
func External(tx *store.Tx) ([]Record, error) {
	return query(tx, "WHERE queue = ? AND state = 'running' ORDER BY seq", string(QueueExternal))
}

// HasRun 报告目标是否有过任何 Run（含已结束的）。
func HasRun(tx *store.Tx, target string) (bool, error) {
	recs, err := query(tx, "WHERE target = ? LIMIT 1", target)
	return len(recs) > 0, err
}

// LastSuccess 返回某类别、某目标最近一次成功的结束时间；没有则 ok 为 false。
func LastSuccess(tx *store.Tx, c domain.RunCategory, target string) (t time.Time, ok bool, err error) {
	recs, err := query(tx, "WHERE category = ? AND target = ? AND state = 'succeeded' ORDER BY finished_at DESC LIMIT 1", string(c), target)
	if err != nil || len(recs) == 0 || recs[0].Run.FinishedAt == nil {
		return time.Time{}, false, err
	}
	return *recs[0].Run.FinishedAt, true, nil
}

// QueueStat 是健康视图要的单个队列统计：运行数、排队数、排队中最长等待。
type QueueStat struct {
	Running, Queued int
	LongestWait     time.Duration
}

// Stats 汇总两个队列。
func Stats(tx *store.Tx, now time.Time) (map[Queue]QueueStat, error) {
	out := map[Queue]QueueStat{QueueLong: {}, QueueShort: {}}
	rows, err := tx.Query(`SELECT queue, state, COUNT(*), MIN(enqueued_at) FROM outcall_run
		WHERE state IN ('queued','running') GROUP BY queue, state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var q, st string
		var n, oldest int64
		if err := rows.Scan(&q, &st, &n, &oldest); err != nil {
			return nil, err
		}
		s := out[Queue(q)]
		if st == string(domain.RunRunning) {
			s.Running = int(n)
		} else {
			s.Queued, s.LongestWait = int(n), now.Sub(time.Unix(0, oldest))
		}
		out[Queue(q)] = s
	}
	return out, rows.Err()
}

// note 给运行中的 Run 记一条过程附注（如"连不上，第 n 次重试"），终态落账时被失败附注取代。
func note(tx *store.Tx, id, reason string) error {
	_, err := tx.Exec("UPDATE outcall_run SET reason = ? WHERE id = ? AND state = 'running'", reason, id)
	return err
}

// Settle 在调用方事务内把 Run 推进到终态，转移必须合法（queued→failed，running→终态）。
// exit 为 nil 表示没有退出码（拉起失败、恢复时进程已不在）。
func Settle(tx *store.Tx, id string, state domain.RunState, exit *int, reason string, now time.Time) error {
	rec, err := Get(tx, id)
	if err != nil {
		return err
	}
	if !state.Terminal() || !rec.Run.State.CanTransition(state) {
		return domain.NewError(domain.CodeConflict, fmt.Sprintf("run is %s, cannot become %s", rec.Run.State, state), "runs only move queued → running → terminal")
	}
	var ec any
	if exit != nil {
		ec = int64(*exit)
	}
	_, err = tx.Exec("UPDATE outcall_run SET state = ?, exit_code = ?, finished_at = ?, reason = ?, pgid = 0, acked = 0 WHERE id = ?",
		string(state), ec, now.UnixNano(), reason, id)
	return err
}

// ack marks a settled run's result as handed back (Dispatcher.Deliver); Recover no longer hands it back after a restart.
func ack(tx *store.Tx, id string) error {
	_, err := tx.Exec("UPDATE outcall_run SET acked = 1 WHERE id = ? AND acked = 0", id)
	return err
}

// Reopen moves a failed, interrupted, or timed-out run with an await command back to running
// so the dispatcher can reattach to its external session (§13.6). A run already in running is
// returned as is. If the original deadline already passed, timeout is extended by one timeout
// window from now without altering started_at.
func Reopen(tx *store.Tx, id string, now time.Time) (Record, error) {
	rec, err := Get(tx, id)
	if err != nil {
		return Record{}, err
	}
	if len(rec.Spec.Await) == 0 {
		return Record{}, domain.NewError(domain.CodeInvalidRequest, "this run cannot be reattached because its declaration has no headless.await", "wait for a new run or declare headless.await")
	}
	if rec.Run.StartedAt == nil {
		return Record{}, domain.NewError(domain.CodeConflict, "run never started; nothing to reattach to", "start a new run instead")
	}
	if !rec.Run.State.CanReattach() {
		return Record{}, domain.NewError(domain.CodeConflict, "run already ended as "+string(rec.Run.State)+"; cannot reattach", "only running, failed, interrupted or timeout runs can be reattached")
	}
	if rec.Run.State == domain.RunRunning {
		return rec, nil
	}
	timeout := rec.Run.TimeoutSec
	if timeout > 0 && !now.Before(rec.Run.StartedAt.Add(time.Duration(timeout)*time.Second)) {
		elapsed := int(now.Sub(*rec.Run.StartedAt).Seconds())
		if elapsed < 0 {
			elapsed = 0
		}
		timeout = elapsed + timeout
	}
	if _, err := tx.Exec("UPDATE outcall_run SET state = 'running', exit_code = NULL, finished_at = 0, reason = '', pgid = 0, acked = 1, timeout = ? WHERE id = ?",
		timeout, id); err != nil {
		return Record{}, err
	}
	return Get(tx, id)
}

// 失败附注里由本包写下的固定前缀（dispatcher.exec、Recover）；FaultOf 据它们归类，不解析程序输出。
const (
	reasonShutdown    = "shutdown"
	reasonRestarted   = "no live process after restart"
	reasonUnreachable = "executor unreachable"
	reasonGone        = "executor session gone"
)

// FaultOf 把终态、退出码与失败附注归成稳定的类别码（§6.11）：成功、未结束返回 nil。
// 参数只含退出码与时限；失败附注（可能带程序输出的末行）不进参数，只留在账本供 apa why 查看。
func FaultOf(state domain.RunState, exit *int, reason string, timeoutSec int) *domain.Fault {
	f := func(c domain.RunFaultCode, kv ...string) *domain.Fault {
		out := &domain.Fault{Code: c}
		for i := 0; i+1 < len(kv); i += 2 {
			if out.Params == nil {
				out.Params = map[string]string{}
			}
			out.Params[kv[i]] = kv[i+1]
		}
		return out
	}
	switch {
	case state == domain.RunTimeout:
		return f(domain.FaultTimeout, "timeout", strconv.Itoa(timeoutSec))
	case state == domain.RunInterrupted && strings.HasPrefix(reason, reasonUnreachable):
		return f(domain.FaultUnreachable)
	case state == domain.RunInterrupted:
		return f(domain.FaultInterrupted)
	case state != domain.RunFailed:
		return nil
	case reason == reasonShutdown || reason == reasonRestarted || strings.HasPrefix(reason, "record process group"):
		return f(domain.FaultLost)
	case exit == nil:
		return f(domain.FaultStartFailed)
	case *exit == 126:
		return f(domain.FaultExecDenied, "exit", "126")
	case *exit == 127:
		return f(domain.FaultExecNotFound, "exit", "127")
	case *exit < 0:
		return f(domain.FaultKilled)
	}
	return f(domain.FaultExitNonzero, "exit", strconv.Itoa(*exit))
}
