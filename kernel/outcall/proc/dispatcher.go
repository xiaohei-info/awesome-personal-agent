package proc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// tailLimit：事件流以外的 stdout 与所有 stderr 交回调用模块的只是末段——任务型的结构化摘要与回执兜底在 stdout 末段（§8.4），
// 判定只需要末段。但末段不是全文：简报这类长正文任务的正文可能在前面，只留末段等于把正文丢掉，而且以前丢得不留痕。
// 所以有运行目录的运行，stdout 另按 segmentLimit 整份分段落盘（output.001.txt、output.002.txt……，按字节切，依次拼接即全文），
// 交回的末段带总字节与丢掉的字节数，由调用模块在给人看的那份里写明截断与全文位置。
const (
	tailLimit    = 64 << 10
	segmentLimit = 64 << 10
)

// SegmentName 是运行目录里 stdout 全文第 n 段（从 1 起）的文件名。
func SegmentName(n int) string { return fmt.Sprintf("output.%03d.txt", n) }

// envWhitelist 是子进程能从内核环境继承的全部变量（§7.7）：PATH、HOME 和 XDG 目录变量及基本区域设置。
var envWhitelist = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "LC_ALL": true, "TZ": true, "TMPDIR": true,
	"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "XDG_STATE_HOME": true,
	"XDG_RUNTIME_DIR": true, "XDG_CONFIG_DIRS": true, "XDG_DATA_DIRS": true,
}

// Result 是一次运行结束后交回调用模块的结果；本包不据此发任何通知或事件。
type Result struct {
	Run    domain.Run // 已落账的终态
	Stdout []byte     // 事件流类别（eventStream）是上限内的全部完整行；其余类别是末段
	Stderr []byte     // 末段
	Reason string     // 失败、超时、关停的原因；成功为空
	// Overflow 为真表示事件流类别的 stdout 超过单次总上限（max_source_output_mb），超出部分已丢弃。
	Overflow bool
	// StdoutDropped 是只留末段的 stdout 丢掉的开头字节数；StdoutTotal 是子进程写出的 stdout 总字节数（只留末段的类别才有）。
	StdoutDropped, StdoutTotal int64
	// StdoutFiles 是 stdout 全文在运行目录里的分段文件名（有丢掉的开头且有运行目录时才有）；StdoutSpoolErr 是落盘失败的原因。
	StdoutFiles    []string
	StdoutSpoolErr string
	// Replayed is true when Replay hands the result back after a restart: an earlier hand-back may have been recorded in
	// whole or in part (consumers skip what they already recorded), and Stdout and Stderr are only what the run dir kept
	// (empty for runs without one).
	Replayed bool
	// spooled are the run-dir copies of the output that stay only until the result is handed back (Deliver).
	spooled []string
}

// Options 是调度器的依赖与扩展点；零值字段取默认。
type Options struct {
	// CheckAgent 在执行拉起命令前复核运行快照（声明版本、停用、执行者、工具档）；CheckStarted 在执行续等命令前只复核授权
	// （执行者、工具档），不比声明版本：已拉起的运行用冻结在规格里的命令跑完（§13.6）。不通过时这次执行记失败。
	CheckAgent, CheckStarted func(*store.Tx, domain.Run) error
	// Environ 返回内核环境，默认 os.Environ；只有白名单变量会传给子进程。
	Environ func() []string
	// Limits 在每次选取时、同一事务里给出两个队列当前的额度（如取策略的 limits，§14.9），改了下一次选取即按新值；
	// nil 时用 config 的两个额度。调低不打断在跑的运行，只是在跑数降到额度以下之前不再拉起新的。
	Limits func(*store.Tx) (long, short int, err error)
	// OnResult 在终态提交后被调用（可并发），经 Deliver：返回后才记为已交回；没交回就崩溃的，重启后由 Replay 再交一次。
	OnResult func(Result)
	// OnStarted 在一次运行的进程拉起、进程组落账之后被调用（另起 goroutine，含重启后的续等）：调用模块据它递出排队时存下的话（§13.6）。
	OnStarted func(domain.Run)
	// Now 默认 clock.Now。
	Now func() time.Time
}

// Dispatcher 按两个队列的额度拉起子进程。占用从账本里 running 的 Run 数得出，
// 重启后仍存活的进程继续占额度；额度每次选取时取（Options.Limits）。
type Dispatcher struct {
	st          *store.Store
	limits      map[Queue]int   // Options.Limits 为 nil 时的额度
	maxOutput   int             // 事件流类别单次 stdout 的总上限（字节）
	backoff     []time.Duration // 执行者暂时连不上时的逐次退避（run_retry_backoff），表长即次数上限
	opt         Options
	customClock bool // 仅在测试注入时钟或 apa_testclock 构建为真，生产构建恒为假

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex // 串行化选取，保证不超额

	smu    sync.Mutex
	live   map[string]*watch // 本进程正在跑的运行：停止时通知它的 exec
	replay []Record          // Recover 找到的已落终态、未交回的运行，由 Replay 交回
}

// watch 是一次在跑运行的停止信号：stop 关闭即请求停下（why 是落账原因），done 在终态落账、交回调用模块之后关闭。
type watch struct {
	stop, done chan struct{}
	why        string
	once       sync.Once
}

// New 用 config 里的两个额度创建调度器。
func New(st *store.Store, cfg config.Config, opt Options) *Dispatcher {
	customClock := opt.Now != nil || clock.TestClockBuild
	if opt.Environ == nil {
		opt.Environ = os.Environ
	}
	if opt.Now == nil {
		opt.Now = clock.Now
	}
	if cfg.MaxSourceOutput == 0 {
		cfg.MaxSourceOutput = config.Default().MaxSourceOutput
	}
	ctx, cancel := context.WithCancel(context.Background())
	if cfg.RunRetryBackoff == nil {
		cfg.RunRetryBackoff = config.Default().RunRetryBackoff
	}
	return &Dispatcher{st: st, opt: opt, customClock: customClock, ctx: ctx, cancel: cancel, maxOutput: cfg.MaxSourceOutput, live: map[string]*watch{},
		backoff: cfg.RunRetryBackoff,
		limits:  map[Queue]int{QueueLong: cfg.MaxSubprocesses, QueueShort: cfg.MaxShortSubprocesses}}
}

// Recover 在启动时调用一次，把账本里 running 的运行逐个对账（§13.6）：
//   - 带续等命令（Spec.Await）的：没到时限的在同一个 Run 上改跑续等命令（上次没正常关停留下的本机进程先杀掉，它的输出已无人读），
//     由续等命令向执行者查真实状态——还在跑的接着等结果与用量，已经结束的收回结果，会话已不在的记 interrupted（见 run）；
//     几条续等错开 resumeStagger 依次开始，不在机器刚启动时一齐打到执行者那边。已过时限的按超时落账、调取消命令，随 failed 返回。
//   - 没有续等命令、进程组已不存在的：Agent 运行（长时队列）记 interrupted，其余按失败（lost），都随 failed 返回。
//   - 没有续等命令、进程组仍存活的：保持 running 并返回 alive，由本调度器接管——它的输出已无人读，等进程组结束后记 interrupted，
//     期间运行者用运行凭据的回执照常有效；它继续占额度。
//
// queued 的 Run 不动，随后 Dispatch 会重新执行。外部 Run 的进程不在本机，内核重启与它无关，不在此判定。
// 已落终态而结果没交回的运行（上次在落账与交回之间崩溃，以及这里刚落账的）记下，由 Replay 交回。
func (d *Dispatcher) Recover(ctx context.Context) (failed []domain.Run, alive []domain.Run, err error) {
	var gone, resume, adopt, replay []Record
	err = d.st.Update(ctx, func(tx *store.Tx) error {
		failed, alive, gone, resume, adopt = nil, nil, nil, nil, nil
		recs, err := query(tx, "WHERE state = 'running' AND queue != ? ORDER BY seq", string(QueueExternal))
		if err != nil {
			return err
		}
		now := d.opt.Now()
		for _, rec := range recs {
			awaitable := len(rec.Spec.Await) > 0 && rec.Run.StartedAt != nil
			if rec.PGID > 0 && groupAlive(rec.PGID) {
				if !awaitable {
					alive, adopt = append(alive, rec.Run), append(adopt, rec)
					continue
				}
				syscall.Kill(-rec.PGID, syscall.SIGKILL)
			}
			if awaitable {
				state, why := domain.RunState(""), ""
				if !now.Before(rec.Run.StartedAt.Add(time.Duration(rec.Run.TimeoutSec) * time.Second)) {
					state, why = domain.RunTimeout, fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
				}
				if state == "" {
					if _, err := tx.Exec("UPDATE outcall_run SET pgid = 0 WHERE id = ?", rec.Run.ID); err != nil {
						return err
					}
					resume = append(resume, rec)
					continue
				}
				if err := Settle(tx, rec.Run.ID, state, nil, why, now); err != nil {
					return err
				}
				got, err := Get(tx, rec.Run.ID)
				if err != nil {
					return err
				}
				failed, gone = append(failed, got.Run), append(gone, rec)
				continue
			}
			state := domain.RunFailed
			if rec.Queue == QueueLong { // Agent 运行：进程没了不是它做失败了（§13.6）
				state = domain.RunInterrupted
			}
			if err := Settle(tx, rec.Run.ID, state, nil, reasonRestarted, d.opt.Now()); err != nil {
				return err
			}
			got, err := Get(tx, rec.Run.ID)
			if err != nil {
				return err
			}
			failed = append(failed, got.Run)
			gone = append(gone, rec)
		}
		replay, err = query(tx, "WHERE acked = 0 ORDER BY seq")
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	d.smu.Lock()
	d.replay = replay
	d.smu.Unlock()
	for _, rec := range gone {
		d.cancelRemote(rec) // 进程没了，执行者在别处起的会话可能还在
	}
	for i, rec := range resume {
		d.wg.Add(1)
		go d.run(rec, true, false, d.watch(rec.Run.ID), time.Duration(i)*resumeStagger)
	}
	for _, rec := range adopt {
		d.wg.Add(1)
		go d.adopt(rec)
	}
	return failed, alive, nil
}

// Replay hands back, once, the results Recover found settled but not handed back, with Result.Replayed set and the
// output read back from the run dir. Call it after Recover, once the calling modules are ready.
func (d *Dispatcher) Replay() {
	d.smu.Lock()
	recs := d.replay
	d.replay = nil
	d.smu.Unlock()
	for _, rec := range recs {
		res := readBack(rec.Spec.RunDir)
		res.Run, res.Reason, res.Replayed = rec.Run, rec.Reason, true
		d.Deliver(res)
	}
}

// Deliver hands a result to OnResult and, for a settled run, then marks it handed back and removes its run-dir output
// copies. Whoever settles a run (Settle) hands its result back through here, so a crash in between is replayed.
func (d *Dispatcher) Deliver(res Result) {
	if d.opt.OnResult != nil {
		d.opt.OnResult(res)
	}
	if !res.Run.State.Terminal() { // the notice of a run that could not be settled or was detached
		return
	}
	// A failed ack only hands the result back once more after the next restart; consumers skip what they recorded.
	if d.st.Update(context.Background(), func(tx *store.Tx) error { return ack(tx, res.Run.ID) }) != nil {
		return
	}
	for _, p := range res.spooled {
		os.Remove(p)
	}
}

// stderrSpool is the run-dir copy of a run's stderr tail, kept until the result is handed back (Deliver).
const stderrSpool = "stderr.tail.txt"

// readBack reads a run's output back from its run dir for Replay: the stdout segments (the tail, and the full-text
// files when the head was dropped) and the stderr tail. The run dir is writable by the Agent, so only regular files
// are read and links are not followed.
func readBack(dir string) (res Result) {
	if dir == "" {
		return res
	}
	open := func(name string) *os.File {
		path := filepath.Join(dir, name)
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		f, _ := os.Open(path)
		return f
	}
	out := &tail{limit: tailLimit}
	var segs []string
	for n := 1; ; n++ {
		f := open(SegmentName(n))
		if f == nil {
			break
		}
		io.Copy(out, f)
		f.Close()
		segs = append(segs, SegmentName(n))
	}
	res.Stdout, res.StdoutTotal, res.StdoutDropped = out.bytes(), out.total, out.dropped
	if out.dropped > 0 {
		res.StdoutFiles = segs
	} else {
		for _, s := range segs {
			res.spooled = append(res.spooled, filepath.Join(dir, s))
		}
	}
	if f := open(stderrSpool); f != nil {
		errb := &tail{limit: tailLimit}
		io.Copy(errb, f)
		f.Close()
		res.Stderr, res.spooled = errb.bytes(), append(res.spooled, filepath.Join(dir, stderrSpool))
	}
	return res
}

// resumeStagger 是重启后几条续等依次开始的间隔；adoptPoll 是接管的本机进程组多久看一次还在不在。
const (
	resumeStagger = 2 * time.Second
	adoptPoll     = 5 * time.Second
)

// adopt 等重启后接管的本机进程组结束，再记 interrupted 并交回调用模块（结果不可知，见 Recover）。
// 期间被停下的（Stop 按记录的进程组结束并落账）这里落账冲突，原样放过。
func (d *Dispatcher) adopt(rec Record) {
	defer d.wg.Done()
	tk := time.NewTicker(adoptPoll)
	defer tk.Stop()
	for groupAlive(rec.PGID) {
		select {
		case <-d.ctx.Done():
			return
		case <-tk.C:
		}
	}
	var res Result
	if err := d.st.Update(context.Background(), func(tx *store.Tx) error {
		if err := Settle(tx, rec.Run.ID, domain.RunInterrupted, nil, reasonRestarted, d.opt.Now()); err != nil {
			return err
		}
		got, err := Get(tx, rec.Run.ID)
		res = Result{Run: got.Run, Reason: reasonRestarted}
		return err
	}); err != nil {
		return
	}
	d.Deliver(res)
	if d.ctx.Err() == nil {
		d.Dispatch(context.Background())
	}
}

// cancelTimeout 是取消命令的时限：它只是通知执行者停下，不等对方收尾。
const cancelTimeout = 30 * time.Second

// cancelRemote 调一次声明的取消命令（Spec.Cancel），返回失败原因；没有取消命令或成功为空。
// 只给白名单环境，不带运行凭据：取消命令按会话或运行 id 找对方，不需要 APA 身份。
func (d *Dispatcher) cancelRemote(rec Record) string {
	argv := rec.Spec.Cancel
	if len(argv) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), cancelTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	for _, kv := range d.opt.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && envWhitelist[k] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	errb := &tail{limit: 4 << 10}
	cmd.Stderr = errb
	if err := cmd.Run(); err != nil {
		return withStderr("cancel: "+err.Error(), errb)
	}
	return ""
}

func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Dispatch 在额度内把 queued 的 Run 拉起：本人显式触发的先于其他，同级按入队顺序。
// 入队事务提交后、以及每个运行结束后都要调用（结束时调度器自己会调用）。
// 顺带把到期的外部 Run 按超时落账。
func (d *Dispatcher) Dispatch(ctx context.Context) error {
	if err := d.expire(ctx); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, q := range []Queue{QueueLong, QueueShort} {
		for d.ctx.Err() == nil {
			rec, ok, err := d.claim(ctx, q)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			d.wg.Add(1)
			go d.run(rec, false, false, d.watch(rec.Run.ID), 0)
		}
	}
	return nil
}

// expire 把超过运行超时的外部 Run 按超时落账并交回调用模块；没有进程可杀。在锁外调用 OnResult，
// 调用模块收尾时可以再入队、再 Dispatch。
// shortcut: 只在 Dispatch 时检查，落账最多晚一个维护间隔；租约与运行凭据的到期自己按时判定，不受影响。
func (d *Dispatcher) expire(ctx context.Context) error {
	var done []Result
	err := d.st.Update(ctx, func(tx *store.Tx) error {
		done = nil
		now := d.opt.Now()
		recs, err := query(tx, "WHERE queue = ? AND state = 'running' AND started_at + timeout * 1000000000 <= ? ORDER BY seq",
			string(QueueExternal), now.UnixNano())
		if err != nil {
			return err
		}
		for _, rec := range recs {
			why := fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
			if err := Settle(tx, rec.Run.ID, domain.RunTimeout, nil, why, now); err != nil {
				return err
			}
			got, err := Get(tx, rec.Run.ID)
			if err != nil {
				return err
			}
			done = append(done, Result{Run: got.Run, Reason: why})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, res := range done {
		d.Deliver(res)
	}
	return nil
}

// claim 在一个事务内检查额度并把下一条 queued 置为 running。
func (d *Dispatcher) claim(ctx context.Context, q Queue) (rec Record, ok bool, err error) {
	err = d.st.Update(ctx, func(tx *store.Tx) error {
		ok = false
		limit := d.limits[q]
		if d.opt.Limits != nil {
			long, short, err := d.opt.Limits(tx)
			if err != nil {
				return err
			}
			limit = map[Queue]int{QueueLong: long, QueueShort: short}[q]
		}
		running, err := query(tx, "WHERE queue = ? AND state = 'running'", string(q))
		if err != nil || len(running) >= limit {
			return err
		}
		next, err := query(tx, "WHERE queue = ? AND state = 'queued' ORDER BY explicit DESC, seq LIMIT 1", string(q))
		if err != nil || len(next) == 0 {
			return err
		}
		rec = next[0]
		now := d.opt.Now()
		if _, err := tx.Exec("UPDATE outcall_run SET state = 'running', started_at = ? WHERE id = ?",
			now.UnixNano(), rec.Run.ID); err != nil {
			return err
		}
		rec.Run.StartedAt = &now
		ok = true
		return nil
	})
	return rec, ok, err
}

// Close 关停：杀掉所有运行中的进程组并落账（原因 shutdown；Agent 运行记 interrupted，其余按失败），等待它们结束。
// queued 的 Run 保持原样。带续等命令的运行只杀本机进程：Run 留在 running，不调取消命令，重启后由 Recover 续等。
func (d *Dispatcher) Close() {
	d.cancel()
	d.wg.Wait()
}

// environ 是子进程的环境：内核环境里白名单内的变量、内核自己的 APA_HOME（部署位置，不是身份）与声明选项的变量。
// 内核不向子进程放任何身份、地址、运行或会话变量（§7.7、§14.2）：运行里的 CLI 用所属 Agent 自己的钥匙。
func (d *Dispatcher) environ(rec Record) []string {
	var env []string
	for _, kv := range d.opt.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && (envWhitelist[k] || k == "APA_HOME") {
			env = append(env, kv)
		}
	}
	for key, value := range rec.Spec.OptionEnv {
		env = append(env, key+"="+value)
	}
	return env
}

// healthyExecWindow is how long an exec attempt must stay alive before a subsequent transient
// disconnect resets the consecutive retry counter (while total run time stays bounded by deadline).
const healthyExecWindow = time.Minute

// run 执行一条已置为 running 的 Run 并落账终态。resumed 为真时是重启或重新接管后的续等：先跑 Spec.Await（delay 后开始）；
// noRelaunch 为真时，续等报告找不到会话（NotStarted）不再重新拉起 Spec.Command，避免重复建会话。
// 时限总是从首次拉起算。w 在拉起之前（持 d.mu 时）登记，Stop 与 Reattach 才不会错过刚被选中的运行。
//
// 执行者暂时连不上（退出码在 Spec.Exits.Unreachable）不是失败：不落账、不调取消命令，按 d.backoff 退避后再试——声明了续等命令的
// 改跑续等（拉起命令可能已在对方那边起了会话，再拉一次会重复），续等报告找不到这次运行的会话（NotStarted）时改回拉起命令；
// 续等报告会话已不在（Gone），或连续退避用完仍连不上，记 interrupted，也不调取消命令（§7.7、§13.6）。
// 拉起命令非零退出（且不在 Unreachable）但声明了续等与 NotStarted 时，先以续等命令核验一次外部会话是否仍在运行，避免中途递话或流断开误判失败。
func (d *Dispatcher) run(rec Record, resumed, noRelaunch bool, w *watch, delay time.Duration) {
	defer d.wg.Done()
	defer d.unwatch(rec.Run.ID, w)
	deadline := rec.Run.StartedAt.Add(time.Duration(rec.Run.TimeoutSec) * time.Second)
	var (
		state      domain.RunState
		exit       *int
		reason     string
		out        stdoutSink
		errb       *tail
		verifying  bool
		origExit   *int
		origReason string
		origOut    stdoutSink
		origErr    *tail
	)
	if delay > 0 {
		state, reason = d.pause(rec, delay, deadline, w)
	}
	for attempt, consecutive, await := 0, 0, resumed; state == ""; attempt++ {
		argv := rec.Spec.Command
		if await {
			argv = rec.Spec.Await
		}
		out, errb = d.sink(rec), &tail{limit: tailLimit}
		timeout := time.Duration(rec.Run.TimeoutSec) * time.Second // 首次拉起按完整时限的真实计时；续等与重试只剩到时限的那段
		if await || attempt > 0 {
			timeout = deadline.Sub(d.opt.Now())
		}
		execStart := d.opt.Now()
		state, exit, reason = d.exec(rec, argv, await, deadline, timeout, out, errb, w)
		retry, next, to := classify(rec.Spec, await, state, exit)
		if to != state {
			state, reason = to, reasonGone+": "+reason
		}
		if !retry {
			if !await && state == domain.RunFailed && exit != nil && len(rec.Spec.Await) > 0 && len(rec.Spec.Exits.NotStarted) > 0 {
				verifying, noRelaunch = true, true
				origExit, origReason, origOut, origErr = exit, reason, out, errb
				state, exit, await = "", nil, true
				continue
			}
			break
		}
		if await && !next {
			if verifying {
				state, exit, reason, out, errb = domain.RunFailed, origExit, origReason, origOut, origErr
				break
			}
			if noRelaunch {
				state, reason = domain.RunInterrupted, reasonGone+": "+reason
				break
			}
		}
		if d.opt.Now().Sub(execStart) >= healthyExecWindow {
			consecutive = 0
		}
		if consecutive >= len(d.backoff) {
			state, reason = domain.RunInterrupted, fmt.Sprintf("%s after %d attempts: %s", reasonUnreachable, consecutive+1, reason)
			break
		}
		// shortcut: 附注落账失败只少一条过程记录，不影响重试与终态。
		_ = d.st.Update(context.Background(), func(tx *store.Tx) error {
			return note(tx, rec.Run.ID, fmt.Sprintf("%s, retry %d/%d: %s", reasonUnreachable, consecutive+1, len(d.backoff), reason))
		})
		state, reason = d.pause(rec, jitter(d.backoff[consecutive]), deadline, w)
		consecutive++
		exit, await = nil, next
	}
	if state == detached { // 关停时脱开：执行者那边的会话还在跑，运行上下文留给它，重启后续等
		if err := d.st.Update(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec("UPDATE outcall_run SET pgid = 0 WHERE id = ?", rec.Run.ID)
			return err
		}); err != nil {
			d.Deliver(Result{Run: rec.Run, Reason: fmt.Sprintf("detach run: %v", err)})
		}
		return
	}
	if state != domain.RunSucceeded && state != domain.RunInterrupted { // 中断：会话已不在，或根本连不上，取消命令无从送达
		if why := d.cancelRemote(rec); why != "" {
			reason += "; " + why
		}
	}
	res := Result{Reason: reason}
	if out != nil { // 退避等待中被停下或到时限时，最后一次执行的输出已交过判定，不再交回
		res.Stdout, res.Overflow = out.result()
		res.Stderr = errb.bytes()
		if t, ok := out.(*tail); ok {
			res.StdoutTotal, res.StdoutDropped, res.StdoutFiles, res.spooled, res.StdoutSpoolErr = t.finish()
		}
		// shortcut: a failed write only leaves a replay after a crash without the stderr tail.
		if p := filepath.Join(rec.Spec.RunDir, stderrSpool); rec.Spec.RunDir != "" && len(res.Stderr) > 0 && os.WriteFile(p, res.Stderr, 0o600) == nil {
			res.spooled = append(res.spooled, p)
		}
	}
	// 落账不能被关停取消，否则 Run 会卡在 running。
	err := d.st.Update(context.Background(), func(tx *store.Tx) error {
		if err := Settle(tx, rec.Run.ID, state, exit, reason, d.opt.Now()); err != nil {
			return err
		}
		got, err := Get(tx, rec.Run.ID)
		res.Run = got.Run
		return err
	})
	if err != nil {
		res.Run, res.Reason = rec.Run, fmt.Sprintf("settle run: %v", err)
	}
	d.Deliver(res)
	if d.ctx.Err() == nil {
		d.Dispatch(context.Background()) // 额度释放，补位；失败时下次入队或恢复会再试
	}
}

// sink 是这次执行收 stdout 的方式：按类别整份、只留末段（有运行目录时全文分段落盘）或不透明字节。
func (d *Dispatcher) sink(rec Record) stdoutSink {
	switch {
	case rec.Spec.StdoutLimit > 0:
		return &rawBytes{limit: rec.Spec.StdoutLimit}
	case eventStream(rec.Run.Category):
		return &whole{limit: d.maxOutput}
	}
	return &tail{limit: tailLimit, dir: rec.Spec.RunDir}
}

// classify 按声明的退出码语义归类一次执行的结果：retry 表示暂时性的、要退避再试，next 是下一次跑续等（真）还是拉起命令；
// to 是改写后的状态（续等确认会话已不在时为 interrupted，其余不变）。只看失败且有退出码的执行。
func classify(spec Spec, await bool, state domain.RunState, exit *int) (retry, next bool, to domain.RunState) {
	if state != domain.RunFailed || exit == nil {
		return false, false, state
	}
	x := spec.Exits
	switch {
	case slices.Contains(x.Unreachable, *exit):
		return true, len(spec.Await) > 0, state
	case await && slices.Contains(x.NotStarted, *exit):
		return true, false, state
	case await && slices.Contains(x.Gone, *exit):
		return false, false, domain.RunInterrupted
	}
	return false, false, state
}

// jitter 在退避上加减至多 20%：同一时刻一起连不上的几条运行（守护进程一断全断）不在同一时刻一起重试。
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*0.4-0.2)*float64(d))
}

// pause 在两次尝试之间等 wait；期间被停下、关停或到了时限时返回要落的终态（关停且有续等命令时为 detached），否则返回空。
func (d *Dispatcher) pause(rec Record, wait time.Duration, deadline time.Time, w *watch) (domain.RunState, string) {
	timeoutWhy := fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
	left := deadline.Sub(d.opt.Now())
	if left <= 0 {
		return domain.RunTimeout, timeoutWhy
	}
	t := time.NewTimer(min(wait, left))
	defer t.Stop()
	select {
	case <-t.C:
		if !d.opt.Now().Before(deadline) {
			return domain.RunTimeout, timeoutWhy
		}
		return "", ""
	case <-w.stop:
		return domain.RunStopped, w.why
	case <-d.ctx.Done():
		return shutdown(rec)
	}
}

// exec 跑 argv（await 为真时是续等命令）；关停时带续等命令的运行杀掉本机进程后返回 detached（脱开，不落账）。
// deadline 是这次运行的时限（从首次拉起算），测试时钟下的任务型与后台运行按它判到期；timeout 是这次执行的真实计时。
func (d *Dispatcher) exec(rec Record, argv []string, await bool, deadline time.Time, timeout time.Duration, stdout, stderr io.Writer, w *watch) (domain.RunState, *int, string) {
	check := d.opt.CheckAgent
	if await {
		check = d.opt.CheckStarted
	}
	if check != nil && rec.Run.AgentSnapshot != nil {
		if err := d.st.View(d.ctx, func(tx *store.Tx) error { return check(tx, rec.Run) }); err != nil {
			return domain.RunFailed, nil, err.Error()
		}
	}
	spec := rec.Spec
	if spec.Dir != "" { // 工作目录不存在时 Start 只报命令 no such file，原因要指向目录
		if _, err := os.Stat(spec.Dir); err != nil {
			return domain.RunFailed, nil, "start: work dir: " + err.Error()
		}
	}
	env := d.environ(rec)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(spec.Stdin)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 自成进程组，超时才能连子孙一起杀
	cmd.WaitDelay = 2 * time.Second                       // 孙进程继承管道时不让 Wait 无限挂住
	if err := cmd.Start(); err != nil {
		if await { // 冻结的续等命令已不能执行（如旧包装脚本被换掉）：问不到那边的会话，记中断、不调取消命令
			return domain.RunInterrupted, nil, reasonGone + ": await: " + err.Error()
		}
		return domain.RunFailed, nil, "start: " + err.Error()
	}
	pgid := cmd.Process.Pid
	if err := d.st.Update(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE outcall_run SET pgid = ? WHERE id = ?", int64(pgid), rec.Run.ID)
		return err
	}); err != nil {
		syscall.Kill(-pgid, syscall.SIGKILL)
		cmd.Wait()
		return domain.RunFailed, nil, "record process group: " + err.Error()
	}
	if d.opt.OnStarted != nil {
		go d.opt.OnStarted(rec.Run)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var killed domain.RunState // 非空表示是我们杀的
	var why string
	var werr error
	// 任务型与后台运行共用同一个时限（§13.6），测试时钟下也按同一个口径判到期；其余类别按真实计时。
	if !d.customClock || (rec.Run.Category != domain.RunBackground && rec.Run.Category != domain.RunTask && rec.Run.Category != domain.RunSourceBatch) {
		select {
		case werr = <-done:
		case <-timer.C:
			killed, why = domain.RunTimeout, fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
		case <-w.stop:
			killed, why = domain.RunStopped, w.why
		case <-d.ctx.Done():
			killed, why = shutdown(rec)
		}
	} else {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			if !d.opt.Now().Before(deadline) {
				killed, why = domain.RunTimeout, fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
				goto waited
			}
			select {
			case werr = <-done:
				goto waited
			case <-timer.C:
				killed, why = domain.RunTimeout, fmt.Sprintf("timeout after %ds", rec.Run.TimeoutSec)
				goto waited
			case <-tick.C:
			case <-w.stop:
				killed, why = domain.RunStopped, w.why
				goto waited
			case <-d.ctx.Done():
				killed, why = shutdown(rec)
				goto waited
			}
		}
	}
waited:
	if killed == detached {
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		return detached, nil, ""
	}
	if killed != "" {
		syscall.Kill(-pgid, syscall.SIGKILL)
		werr = <-done
		code := exitCode(werr)
		return killed, &code, why
	}
	code := exitCode(werr)
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return domain.RunSucceeded, &code, ""
	case errors.As(werr, &ee):
		// stderr 的最后一行随失败附注落账（不进事件载荷与 /runs），否则"为什么没跑起来"只剩一个退出码。
		return domain.RunFailed, &code, withStderr(fmt.Sprintf("exit status %d", code), stderr)
	default: // 管道错误或 WaitDelay 到期等
		return domain.RunFailed, &code, "wait: " + werr.Error()
	}
}

func (d *Dispatcher) watch(id string) *watch {
	w := &watch{stop: make(chan struct{}), done: make(chan struct{})}
	d.smu.Lock()
	d.live[id] = w
	d.smu.Unlock()
	return w
}

func (d *Dispatcher) unwatch(id string, w *watch) {
	d.smu.Lock()
	if d.live[id] == w {
		delete(d.live, id)
	}
	d.smu.Unlock()
	close(w.done)
}

// StopWait 是 Stop 等在跑运行收尾的上限：结束进程组是即时的，余下是声明的取消命令（cancelTimeout）。
const StopWait = cancelTimeout + 10*time.Second

// Stop 中途停下一次运行（§13.6），why 是落账原因（谁停的）。排队中的直接出队；本进程在跑的通知它的 exec 结束自己的进程组，
// 再照超时那条路调声明的取消命令并落账；不在本进程手里的（外部运行、重启后接管的）按记录的进程组结束、调取消命令、落账。
// 落账后照常交回 OnResult，由调用模块收尾。已停止的原样返回（幂等）；已有别的终态返回 conflict。返回此刻的运行记录。
func (d *Dispatcher) Stop(ctx context.Context, id, why string) (domain.Run, error) {
	d.mu.Lock() // 与选取互斥：选中即登记 watch，下面要么看到它，要么运行还在排队
	d.smu.Lock()
	w := d.live[id]
	d.smu.Unlock()
	if w != nil {
		d.mu.Unlock()
		w.once.Do(func() { w.why = why; close(w.stop) })
		select {
		case <-w.done:
		case <-time.After(StopWait):
		case <-ctx.Done():
		}
		var run domain.Run
		err := d.st.View(context.Background(), func(tx *store.Tx) error {
			rec, err := Get(tx, id)
			run = rec.Run
			return err
		})
		if err == nil && run.State.Terminal() && run.State != domain.RunStopped { // 停止送到之前它自己结束了
			err = domain.NewError(domain.CodeConflict, "run already ended as "+string(run.State), "nothing to stop")
		}
		return run, err
	}
	var (
		res  *Result
		rec  Record
		orig domain.RunState
	)
	err := d.st.Update(context.Background(), func(tx *store.Tx) error {
		res = nil
		var err error
		if rec, err = Get(tx, id); err != nil {
			return err
		}
		orig = rec.Run.State
		switch {
		case orig == domain.RunStopped:
			return nil
		case orig.Terminal():
			return domain.NewError(domain.CodeConflict, "run already ended as "+string(orig), "nothing to stop")
		}
		if orig == domain.RunRunning && rec.PGID > 0 {
			syscall.Kill(-rec.PGID, syscall.SIGKILL) // 只结束这次运行自己的进程组（拉起时 Setpgid）
		}
		if err := Settle(tx, id, domain.RunStopped, nil, why, d.opt.Now()); err != nil {
			return err
		}
		got, err := Get(tx, id)
		res = &Result{Run: got.Run, Reason: why}
		return err
	})
	d.mu.Unlock()
	if err != nil {
		return domain.Run{}, err
	}
	if res == nil {
		return rec.Run, nil
	}
	if orig == domain.RunRunning {
		if msg := d.cancelRemote(rec); msg != "" {
			res.Reason += "; " + msg
		}
	}
	d.Deliver(*res)
	if d.ctx.Err() == nil {
		d.Dispatch(context.Background()) // 额度释放，补位
	}
	return res.Run, nil
}

// Reattach attaches a live await watcher to an external run that is running without a local watcher
// (or was just reopened from failed/interrupted/timeout by run.reattach). Idempotent: if this
// dispatcher is already watching the run, returns already=true without starting a duplicate watcher.
// Never relaunches Spec.Command (NotStarted settles as interrupted).
func (d *Dispatcher) Reattach(ctx context.Context, id string) (domain.Run, bool, error) {
	d.mu.Lock()
	d.smu.Lock()
	watched := d.live[id] != nil
	d.smu.Unlock()
	if watched {
		d.mu.Unlock()
		var run domain.Run
		err := d.st.View(ctx, func(tx *store.Tx) error {
			rec, err := Get(tx, id)
			run = rec.Run
			return err
		})
		return run, true, err
	}
	var rec Record
	err := d.st.Update(ctx, func(tx *store.Tx) error {
		var err error
		if rec, err = Get(tx, id); err != nil {
			return err
		}
		if len(rec.Spec.Await) == 0 {
			return domain.NewError(domain.CodeInvalidRequest, "this run cannot be reattached because its declaration has no headless.await", "declare headless.await")
		}
		if rec.Run.State != domain.RunRunning {
			return domain.NewError(domain.CodeConflict, "run is "+string(rec.Run.State)+", not running", "reopen the run before reattaching")
		}
		if rec.Run.StartedAt == nil {
			return domain.NewError(domain.CodeConflict, "run has no start time; cannot reattach", "start a new run instead")
		}
		if d.opt.CheckStarted != nil && rec.Run.AgentSnapshot != nil {
			if err := d.opt.CheckStarted(tx, rec.Run); err != nil {
				return err
			}
		}
		if rec.PGID > 0 {
			if groupAlive(rec.PGID) {
				syscall.Kill(-rec.PGID, syscall.SIGKILL)
			}
			if _, err := tx.Exec("UPDATE outcall_run SET pgid = 0 WHERE id = ?", id); err != nil {
				return err
			}
			rec.PGID = 0
		}
		return nil
	})
	if err != nil {
		d.mu.Unlock()
		return domain.Run{}, false, err
	}
	w := d.watch(rec.Run.ID)
	d.wg.Add(1)
	d.mu.Unlock()
	go d.run(rec, true, true, w, 0)
	return rec.Run, false, nil
}

// detached 是 exec 内部的标记：关停时带续等命令的运行只杀本机进程、不落账。
const detached domain.RunState = "detached"

// shutdown 是关停时一次在跑运行的去向：带续等命令的脱开（重启后续等）；其余 Agent 运行（长时队列）的进程随关停结束，
// 不是它做失败了，记 interrupted；其他类别按失败（lost）。
func shutdown(rec Record) (domain.RunState, string) {
	switch {
	case len(rec.Spec.Await) > 0:
		return detached, ""
	case rec.Queue == QueueLong:
		return domain.RunInterrupted, reasonShutdown
	}
	return domain.RunFailed, reasonShutdown
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() // 被信号杀死时为 -1
	}
	if err != nil {
		return -1
	}
	return 0
}

// stdoutSink 按流接收子进程的 stdout，运行结束后交出调用模块要的内容。
type stdoutSink interface {
	io.Writer
	result() (out []byte, overflow bool)
}

// eventStream 报告该类别的 stdout 是否是逐行的标准事件（§9.2、§9.5）：每一行都要交回调用模块，不能只看末段。
func eventStream(c domain.RunCategory) bool {
	return c == domain.RunSource || c == domain.RunTransform
}

// whole 保留 limit 字节内的全部输出；超过后只丢不存，子进程不会因管道写满而阻塞，由超时兜底它的运行时长。
type whole struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	over  bool
}

func (w *whole) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	keep := p
	if room := w.limit - len(w.buf); len(p) > room {
		keep, w.over = p[:max(room, 0)], true
	}
	w.buf = append(w.buf, keep...)
	return len(p), nil
}

// result 超限时切掉末尾的半行，调用模块拿到的都是完整行。
func (w *whole) result() ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.over {
		return append([]byte(nil), w.buf...), false
	}
	return append([]byte(nil), w.buf[:bytes.LastIndexByte(w.buf, '\n')+1]...), true
}

// rawBytes 保留 limit 字节内的全部输出，超过后只丢不存并标记溢出；不做任何行处理，二进制内容原样交回。
type rawBytes struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	over  bool
}

func (w *rawBytes) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	keep := p
	if room := w.limit - len(w.buf); len(p) > room {
		keep, w.over = p[:max(room, 0)], true
	}
	w.buf = append(w.buf, keep...)
	return len(p), nil
}

func (w *rawBytes) result() ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf...), w.over
}

// tail 只保留最后 limit 字节，并记下总共写了多少、丢了多少；dir 非空时另把全文按 segmentLimit 分段写进 dir。
// 落盘失败不阻塞子进程（管道照常读完），只记下原因、停止落盘。
type tail struct {
	mu             sync.Mutex
	buf            []byte
	limit          int
	total, dropped int64
	dir            string
	seg            *os.File
	segs           []string
	segBytes       int
	spoolErr       error
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.spool(p)
	t.buf = append(t.buf, p...)
	t.total += int64(len(p))
	if n := len(t.buf) - t.limit; n > 0 {
		t.buf = append([]byte(nil), t.buf[n:]...)
		t.dropped += int64(n)
	}
	return len(p), nil
}

func (t *tail) spool(p []byte) {
	for len(p) > 0 && t.dir != "" && t.spoolErr == nil {
		if t.seg == nil || t.segBytes == segmentLimit {
			if t.seg != nil {
				t.spoolErr = t.seg.Close()
			}
			name := SegmentName(len(t.segs) + 1)
			if t.seg, t.spoolErr = os.OpenFile(filepath.Join(t.dir, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); t.spoolErr != nil {
				t.seg = nil
				return
			}
			t.segs, t.segBytes = append(t.segs, name), 0
		}
		n := min(len(p), segmentLimit-t.segBytes)
		if _, t.spoolErr = t.seg.Write(p[:n]); t.spoolErr != nil {
			return
		}
		t.segBytes += n
		p = p[n:]
	}
}

// finish 关掉分段文件。没有丢掉开头时末段就是全文，分段文件作为 temp 交回，结果交回（Deliver）后删掉，运行目录里不留两份；
// 在那之前崩溃的，Replay 从它们读回 stdout。
func (t *tail) finish() (total, dropped int64, files, temp []string, spoolErr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seg != nil {
		if err := t.seg.Close(); err != nil && t.spoolErr == nil {
			t.spoolErr = err
		}
		t.seg = nil
	}
	if t.dropped == 0 {
		for _, n := range t.segs {
			temp = append(temp, filepath.Join(t.dir, n))
		}
		return t.total, 0, nil, temp, ""
	}
	if t.spoolErr != nil {
		spoolErr = t.spoolErr.Error()
	}
	return t.total, t.dropped, append([]string(nil), t.segs...), nil, spoolErr
}

func (t *tail) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.buf...)
}

func (t *tail) result() ([]byte, bool) { return t.bytes(), false }

// withStderr 在失败附注后接上 stderr 的最后一个非空行（若末尾为结构化 JSON 错误则提炼 code/message），最多 300 字节。
func withStderr(reason string, stderr io.Writer) string {
	t, ok := stderr.(*tail)
	if !ok {
		return reason
	}
	raw := strings.TrimSpace(string(t.bytes()))
	if raw == "" {
		return reason
	}
	last := jsonStderr(raw)
	if last == "" {
		lines := strings.Split(raw, "\n")
		last = strings.TrimSpace(lines[len(lines)-1])
	}
	if last == "" {
		return reason
	}
	if len(last) > 300 {
		last = last[len(last)-300:]
	}
	return reason + ": " + last
}

// jsonStderr extracts a one-line summary from a trailing JSON error object on stderr (e.g.
// {"error":{"code":"...","message":"..."}}), so multi-line CLI JSON errors do not reduce to "}".
func jsonStderr(raw string) string {
	if !strings.HasSuffix(raw, "}") {
		return ""
	}
	var starts []int
	if strings.HasPrefix(raw, "{") {
		starts = append(starts, 0)
	}
	for i := 0; i < len(raw)-1; i++ {
		if raw[i] == '\n' && raw[i+1] == '{' {
			starts = append(starts, i+1)
		}
	}
	for i := len(starts) - 1; i >= 0; i-- {
		var obj map[string]any
		if json.Unmarshal([]byte(raw[starts[i]:]), &obj) != nil {
			continue
		}
		if s := extractJSONError(obj); s != "" {
			return strings.Join(strings.Fields(s), " ")
		}
	}
	return ""
}

func extractJSONError(obj map[string]any) string {
	strField := func(m map[string]any, k string) string {
		s, _ := m[k].(string)
		return strings.TrimSpace(s)
	}
	format := func(m map[string]any) string {
		code, msg := strField(m, "code"), strField(m, "message")
		switch {
		case code != "" && msg != "":
			return code + ": " + msg
		case msg != "":
			return msg
		default:
			return code
		}
	}
	if inner, ok := obj["error"].(map[string]any); ok {
		if s := format(inner); s != "" {
			return s
		}
	}
	if s := strField(obj, "error"); s != "" {
		return s
	}
	return format(obj)
}
