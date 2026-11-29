package proc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var ctx = context.Background()

func openStore(t *testing.T, home string) *store.Store {
	t.Helper()
	reg := store.NewRegistry()
	if err := reg.Register(Module); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(home, reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type harness struct {
	t       *testing.T
	st      *store.Store
	d       *Dispatcher
	results chan Result
}

func newHarness(t *testing.T, long, short int, opt Options) *harness {
	t.Helper()
	h := &harness{t: t, st: openStore(t, t.TempDir()), results: make(chan Result, 64)}
	h.d = h.dispatcher(h.st, long, short, opt)
	return h
}

func (h *harness) dispatcher(st *store.Store, long, short int, opt Options) *Dispatcher {
	opt.OnResult = func(r Result) { h.results <- r }
	cfg := config.Default()
	cfg.MaxSubprocesses, cfg.MaxShortSubprocesses = long, short
	d := New(st, cfg, opt)
	h.t.Cleanup(d.Close)
	return d
}

func (h *harness) enqueue(cat domain.RunCategory, target string, explicit bool, script string, args ...string) domain.Run {
	h.t.Helper()
	var r domain.Run
	err := h.st.Update(ctx, func(tx *store.Tx) error {
		var err error
		r, err = Enqueue(tx, Request{
			Run:      domain.Run{Category: cat, Target: target, TimeoutSec: 30},
			Spec:     Spec{Command: append([]string{"/bin/sh", "-c", script, "sh"}, args...)},
			Explicit: explicit,
		}, time.Now())
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) next() Result {
	h.t.Helper()
	select {
	case r := <-h.results:
		return r
	case <-time.After(20 * time.Second):
		h.t.Fatal("timed out waiting for a run result")
		return Result{}
	}
}

func (h *harness) get(id string) Record {
	h.t.Helper()
	var rec Record
	if err := h.st.View(ctx, func(tx *store.Tx) (err error) { rec, err = Get(tx, id); return }); err != nil {
		h.t.Fatal(err)
	}
	return rec
}

func (h *harness) states() map[string]domain.RunState {
	h.t.Helper()
	m := map[string]domain.RunState{}
	h.st.View(ctx, func(tx *store.Tx) error {
		recs, err := List(tx)
		for _, r := range recs {
			m[r.Run.ID] = r.Run.State
		}
		return err
	})
	return m
}

func (h *harness) dispatch() {
	h.t.Helper()
	if err := h.d.Dispatch(ctx); err != nil {
		h.t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// gated 的脚本：读完 stdin 后等 $1 文件出现才退出，用来把运行钉在 running。
const gated = `cat >/dev/null; echo started >> "$1.started"; while [ ! -e "$1" ]; do sleep 0.02; done; echo done-$2`

func release(t *testing.T, gate string) {
	t.Helper()
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func pidAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	return !strings.HasPrefix(s[strings.LastIndexByte(s, ')')+2:], "Z") // 僵尸视为已死
}

// 子进程契约：命令 + stdin JSON → 退出码 + stdout。
func TestSubprocessContractStdinJSONToExitCodeAndStdout(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	var ok domain.Run
	h.st.Update(ctx, func(tx *store.Tx) (err error) {
		ok, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunSource, Target: "src1", TimeoutSec: 30},
			Spec: Spec{Command: []string{"/bin/sh", "-c", "cat; echo; echo out-line"}, Stdin: json.RawMessage(`{"cursor":"c1"}`)}}, time.Now())
		return
	})
	_ = ok
	h.dispatch()
	r := h.next()
	if r.Run.State != domain.RunSucceeded || r.Run.ExitCode == nil || *r.Run.ExitCode != 0 {
		t.Fatalf("%+v", r.Run)
	}
	if !strings.Contains(string(r.Stdout), `{"cursor":"c1"}`) || !strings.Contains(string(r.Stdout), "out-line") {
		t.Fatalf("stdout %q", r.Stdout)
	}
	if r.Run.StartedAt == nil || r.Run.FinishedAt == nil {
		t.Fatal("stats not recorded")
	}
	bad := h.enqueue(domain.RunTransform, "t1", false, `echo oops >&2; exit 7`)
	h.dispatch()
	r = h.next()
	if r.Run.ID != bad.ID || r.Run.State != domain.RunFailed || *r.Run.ExitCode != 7 || !strings.Contains(string(r.Stderr), "oops") {
		t.Fatalf("%+v %q", r.Run, r.Stderr)
	}
	// 最近成功时间
	h.st.View(ctx, func(tx *store.Tx) error {
		if _, found, err := LastSuccess(tx, domain.RunSource, "src1"); err != nil || !found {
			t.Fatalf("last success: %v %v", found, err)
		}
		if _, found, _ := LastSuccess(tx, domain.RunTransform, "t1"); found {
			t.Fatal("failed run counted as success")
		}
		return nil
	})
}

func TestStartFailureIsFailedRunWithReason(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	var r domain.Run
	h.st.Update(ctx, func(tx *store.Tx) (err error) {
		r, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunReader, TimeoutSec: 5},
			Spec: Spec{Command: []string{"/nonexistent/binary"}}}, time.Now())
		return
	})
	h.dispatch()
	res := h.next()
	if res.Run.ID != r.ID || res.Run.State != domain.RunFailed || res.Run.ExitCode != nil || !strings.HasPrefix(res.Reason, "start:") {
		t.Fatalf("%+v %q", res.Run, res.Reason)
	}
}

// ACT-OUT-01：长时运行超限时排队，不丢、不超额，依次执行，健康统计可见排队数与等待。
func TestLongRunsBeyondQuotaQueueAndRunInOrder(t *testing.T) {
	h := newHarness(t, 1, 2, Options{})
	dir := t.TempDir()
	var runs []domain.Run
	for i, tgt := range []string{"item-a", "item-b", "item-c"} {
		runs = append(runs, h.enqueue(domain.RunTask, tgt, false, gated, filepath.Join(dir, "g"+strconv.Itoa(i)), tgt))
	}
	h.dispatch()
	waitFor(t, "first run started", func() bool { return h.get(runs[0].ID).Run.State == domain.RunRunning })

	st := h.states()
	if st[runs[0].ID] != domain.RunRunning || st[runs[1].ID] != domain.RunQueued || st[runs[2].ID] != domain.RunQueued {
		t.Fatalf("want 1 running 2 queued: %v", st)
	}
	h.st.View(ctx, func(tx *store.Tx) error {
		s, err := Stats(tx, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if l := s[QueueLong]; l.Running != 1 || l.Queued != 2 || l.LongestWait < time.Minute {
			t.Fatalf("long stat %+v", l)
		}
		return nil
	})
	// 额度没有被别的方式绕过：再次调度也不会起第二个。
	h.dispatch()
	time.Sleep(100 * time.Millisecond)
	if b, _ := os.ReadFile(filepath.Join(dir, "g1.started")); len(b) != 0 {
		t.Fatal("queued run started beyond the quota")
	}

	for i, run := range runs {
		release(t, filepath.Join(dir, "g"+strconv.Itoa(i)))
		res := h.next()
		if res.Run.ID != run.ID || res.Run.State != domain.RunSucceeded {
			t.Fatalf("step %d: got %s %s, want %s succeeded", i, res.Run.ID, res.Run.State, run.ID)
		}
		if !strings.Contains(string(res.Stdout), "done-"+run.Target) {
			t.Fatalf("stdout %q", res.Stdout)
		}
	}
	for id, s := range h.states() {
		if s != domain.RunSucceeded {
			t.Fatalf("run %s ended %s: a run was lost", id, s)
		}
	}
}

// 长时与短任务各有额度，互不挤占（ACT-OUT-02 的内核侧）；本人显式触发的在短队列内先于定时拉取（ACT-OUT-03）。
func TestQueuesAreIndependentAndExplicitRunsGoFirst(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	dir := t.TempDir()
	long := h.enqueue(domain.RunTask, "item-a", false, gated, filepath.Join(dir, "long"), "x")
	s1 := h.enqueue(domain.RunSource, "s1", false, gated, filepath.Join(dir, "s1"), "s1")
	s2 := h.enqueue(domain.RunSource, "s2", false, gated, filepath.Join(dir, "s2"), "s2")
	h.dispatch()
	waitFor(t, "both queues running", func() bool {
		st := h.states()
		return st[long.ID] == domain.RunRunning && st[s1.ID] == domain.RunRunning
	})
	// 本人在 s2 之后才触发重放，仍排在 s2 之前。
	replay := h.enqueue(domain.RunReader, "replay", true, gated, filepath.Join(dir, "replay"), "replay")
	h.dispatch()
	if st := h.states(); st[s2.ID] != domain.RunQueued || st[replay.ID] != domain.RunQueued {
		t.Fatalf("short queue exceeded quota: %v", st)
	}
	release(t, filepath.Join(dir, "s1"))
	if r := h.next(); r.Run.ID != s1.ID {
		t.Fatalf("got %s", r.Run.ID)
	}
	waitFor(t, "explicit replay to start", func() bool { return h.get(replay.ID).Run.State == domain.RunRunning })
	if h.get(s2.ID).Run.State != domain.RunQueued {
		t.Fatal("scheduled pull ran before the explicit replay")
	}
	release(t, filepath.Join(dir, "replay"))
	release(t, filepath.Join(dir, "s2"))
	release(t, filepath.Join(dir, "long"))
	for i := 0; i < 3; i++ {
		h.next()
	}
}

func TestSameTargetInFlightIsRejectedAndQueuedCountsAsInFlight(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	dir := t.TempDir()
	h.enqueue(domain.RunTask, "item-a", false, gated, filepath.Join(dir, "a"), "a")
	// 不 dispatch：queued 也算在途。
	err := h.st.Update(ctx, func(tx *store.Tx) error {
		_, err := Enqueue(tx, Request{Run: domain.Run{Category: domain.RunBackground, Target: "item-a", TimeoutSec: 5},
			Spec: Spec{Command: []string{"/bin/true"}}}, time.Now())
		return err
	})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("want conflict, got %v", err)
	}
	h.enqueue(domain.RunSource, "src-1", false, `true`)
	err = h.st.Update(ctx, func(tx *store.Tx) error {
		_, err := Enqueue(tx, Request{Run: domain.Run{Category: domain.RunSource, Target: "src-1", TimeoutSec: 5},
			Spec: Spec{Command: []string{"/bin/true"}}}, time.Now())
		return err
	})
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("source pull must not double-queue, got %v", err)
	}
}

func TestEnqueueRollsBackWithCallerTransaction(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	boom := errors.New("boom")
	err := h.st.Update(ctx, func(tx *store.Tx) error {
		if _, err := Enqueue(tx, Request{Run: domain.Run{ID: "r1", Category: domain.RunTask, Target: "i", TimeoutSec: 5},
			Spec: Spec{Command: []string{"/bin/true"}}}, time.Now()); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if len(h.states()) != 0 {
		t.Fatal("run survived the caller's rollback")
	}
}

func TestEnqueueValidation(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	cases := map[string]Request{
		"http category":  {Run: domain.Run{Category: domain.RunJudge, TimeoutSec: 5}, Spec: Spec{Command: []string{"x"}}},
		"no command":     {Run: domain.Run{Category: domain.RunTask, TimeoutSec: 5}},
		"no timeout":     {Run: domain.Run{Category: domain.RunTask}, Spec: Spec{Command: []string{"x"}}},
		"bad stdin":      {Run: domain.Run{Category: domain.RunTask, TimeoutSec: 5}, Spec: Spec{Command: []string{"x"}, Stdin: json.RawMessage("{")}},
		"negative depth": {Run: domain.Run{Category: domain.RunTask, TimeoutSec: 5, ChainDepth: -1}, Spec: Spec{Command: []string{"x"}}},
	}
	for name, req := range cases {
		err := h.st.Update(ctx, func(tx *store.Tx) error { _, err := Enqueue(tx, req, time.Now()); return err })
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != domain.CodeInvalidRequest {
			t.Errorf("%s: want invalid_request, got %v", name, err)
		}
	}
	if len(h.states()) != 0 {
		t.Fatal("invalid request left a run behind")
	}
}

// ACT-OUT-05：子进程不继承内核环境，只拿白名单变量加注入变量。
func TestSubprocessEnvironmentIsWhitelisted(t *testing.T) {
	h := newHarness(t, 1, 1, Options{
		Environ: func() []string {
			return []string{"ACC_SECRET=leak", "MODEL_API_KEY=k", "PATH=" + os.Getenv("PATH"), "HOME=/home/x", "XDG_CONFIG_HOME=/xdg/c", "XDG_DATA_HOME=/xdg/d"}
		},
		Env: func(r domain.Run) map[string]string {
			return map[string]string{"APA_URL": "http://127.0.0.1:1", "APA_TOKEN": "tok-" + r.ID, "APA_PROJECT": "proj-" + r.Target}
		},
	})
	run := h.enqueue(domain.RunTask, "proj", false, `env`)
	h.dispatch()
	res := h.next()
	got := map[string]string{}
	for _, l := range strings.Split(string(res.Stdout), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		}
	}
	for _, banned := range []string{"ACC_SECRET", "MODEL_API_KEY"} {
		if _, leaked := got[banned]; leaked {
			t.Fatalf("%s leaked into the subprocess", banned)
		}
	}
	for k, want := range map[string]string{"HOME": "/home/x", "XDG_CONFIG_HOME": "/xdg/c", "XDG_DATA_HOME": "/xdg/d",
		"APA_URL": "http://127.0.0.1:1", "APA_TOKEN": "tok-" + run.ID, "APA_RUN": run.ID, "APA_PROJECT": "proj-proj"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	if got["PATH"] == "" {
		t.Error("PATH missing")
	}
	// 运行凭据不落账本。
	h.st.View(ctx, func(tx *store.Tx) error {
		rows, _ := tx.Query("SELECT spec FROM outcall_run")
		defer rows.Close()
		for rows.Next() {
			var s string
			rows.Scan(&s)
			if strings.Contains(s, "tok-") {
				t.Error("credential persisted in ledger")
			}
		}
		return nil
	})
}

// ACT-OUT-06：超时杀整个进程组（含孙进程），Run 记为 timeout。
func TestTimeoutKillsWholeProcessGroup(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	pidfile := filepath.Join(t.TempDir(), "child.pid")
	var run domain.Run
	h.st.Update(ctx, func(tx *store.Tx) (err error) {
		run, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunTask, Target: "item", TimeoutSec: 1},
			Spec: Spec{Command: []string{"/bin/sh", "-c", `sleep 300 & echo $! > "$1"; wait`, "sh", pidfile}}}, time.Now())
		return
	})
	start := time.Now()
	h.dispatch()
	res := h.next()
	if res.Run.ID != run.ID || res.Run.State != domain.RunTimeout {
		t.Fatalf("%+v", res.Run)
	}
	if el := time.Since(start); el < time.Second || el > 10*time.Second {
		t.Fatalf("timed out after %v", el)
	}
	b, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	waitFor(t, "grandchild to die", func() bool { return !pidAlive(child) })
	if rec := h.get(run.ID); rec.Run.State != domain.RunTimeout || rec.Reason == "" || rec.PGID != 0 {
		t.Fatalf("%+v", rec)
	}
}

// ACT-OUT-07：重启后无存活进程的 Agent 运行记被中断（不是失败），queued 重新执行，存活进程继续占额度。
func TestRestartRecoveryFailsDeadRunningAndReexecutesQueued(t *testing.T) {
	home := t.TempDir()
	st1 := openStore(t, home)
	h1 := &harness{t: t, st: st1, results: make(chan Result, 16)}
	h1.d = h1.dispatcher(st1, 1, 1, Options{})
	dir := t.TempDir()
	dead := h1.enqueue(domain.RunTask, "item-dead", false, gated, filepath.Join(dir, "x"), "x")
	queued := h1.enqueue(domain.RunTask, "item-queued", false, `cat >/dev/null; echo reran`)
	// 内核崩溃的现场：第一条已是 running，进程组已不存在（被 kill -9）。
	corpse := exec.Command("/bin/sh", "-c", "exit 0")
	corpse.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := corpse.Run(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := h1.d.claim(ctx, QueueLong); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	st1.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE outcall_run SET pgid = ? WHERE id = ?", int64(corpse.Process.Pid), dead.ID)
		return err
	})
	h1.d.cancel()
	st1.Close()

	st2 := openStore(t, home)
	h2 := &harness{t: t, st: st2, results: make(chan Result, 16)}
	h2.d = h2.dispatcher(st2, 1, 1, Options{})
	failed, alive, err := h2.d.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].ID != dead.ID || failed[0].State != domain.RunInterrupted ||
		failed[0].Fault == nil || failed[0].Fault.Code != domain.FaultInterrupted || len(alive) != 0 {
		t.Fatalf("failed=%+v alive=%+v", failed, alive)
	}
	if h2.get(dead.ID).Reason == "" {
		t.Fatal("recovery reason missing")
	}
	h2.dispatch()
	res := h2.next()
	if res.Run.ID != queued.ID || res.Run.State != domain.RunSucceeded || !strings.Contains(string(res.Stdout), "reran") {
		t.Fatalf("%+v %q", res.Run, res.Stdout)
	}
}

func TestRecoverKeepsLiveProcessRunningAndCountingAgainstQuota(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	live := exec.Command("/bin/sleep", "60")
	live.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-live.Process.Pid, syscall.SIGKILL); live.Wait() })
	orphan := h.enqueue(domain.RunTask, "item-live", false, `true`)
	next := h.enqueue(domain.RunTask, "item-next", false, `true`)
	if _, ok, _ := h.d.claim(ctx, QueueLong); !ok {
		t.Fatal("claim")
	}
	h.st.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE outcall_run SET pgid = ? WHERE id = ?", int64(live.Process.Pid), orphan.ID)
		return err
	})
	failed, alive, err := h.d.Recover(ctx)
	if err != nil || len(failed) != 0 || len(alive) != 1 || alive[0].ID != orphan.ID {
		t.Fatalf("%v %v %v", failed, alive, err)
	}
	h.dispatch()
	time.Sleep(100 * time.Millisecond)
	if h.get(next.ID).Run.State != domain.RunQueued {
		t.Fatal("orphan did not hold its quota slot")
	}
	// 接管的进程组结束后记被中断（输出已无人读，结果不可知），额度随之释放。
	syscall.Kill(-live.Process.Pid, syscall.SIGKILL)
	live.Wait()
	if r := h.next(); r.Run.ID != orphan.ID || r.Run.State != domain.RunInterrupted {
		t.Fatalf("adopted run: %+v", r.Run)
	}
	if r := h.next(); r.Run.ID != next.ID || r.Run.State != domain.RunSucceeded {
		t.Fatalf("next run: %+v", r.Run)
	}
}

func TestSettleRejectsIllegalTransition(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	r := h.enqueue(domain.RunTask, "i", false, `true`)
	err := h.st.Update(ctx, func(tx *store.Tx) error {
		return Settle(tx, r.ID, domain.RunSucceeded, nil, "", time.Now()) // queued 不能直接成功
	})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("%v", err)
	}
	err = h.st.Update(ctx, func(tx *store.Tx) error { return Settle(tx, "nope", domain.RunFailed, nil, "", time.Now()) })
	if !errors.As(err, &de) || de.Code != domain.CodeNotFound {
		t.Fatalf("%v", err)
	}
}

func TestCloseKillsRunningAndLeavesQueued(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	dir := t.TempDir()
	a := h.enqueue(domain.RunTask, "a", false, gated, filepath.Join(dir, "a"), "a")
	b := h.enqueue(domain.RunTask, "b", false, gated, filepath.Join(dir, "b"), "b")
	h.dispatch()
	waitFor(t, "a running", func() bool { return h.get(a.ID).Run.State == domain.RunRunning })
	h.d.Close()
	if r := h.get(a.ID); r.Run.State != domain.RunInterrupted || r.Reason != "shutdown" {
		t.Fatalf("%+v", r)
	}
	if h.get(b.ID).Run.State != domain.RunQueued {
		t.Fatal("queued run must survive shutdown for re-execution")
	}
}

func TestOutputKeepsOnlyTail(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	h.enqueue(domain.RunReader, "r", false, `head -c 200000 /dev/zero | tr '\0' a; echo END`)
	h.dispatch()
	res := h.next()
	if len(res.Stdout) != tailLimit || !strings.HasSuffix(string(res.Stdout), "END\n") || res.StdoutTotal != 200004 ||
		res.StdoutDropped != 200004-tailLimit || res.StdoutFiles != nil {
		t.Fatalf("len=%d total=%d dropped=%d files=%v", len(res.Stdout), res.StdoutTotal, res.StdoutDropped, res.StdoutFiles)
	}
}

// 有运行目录的运行输出 200KB：交回的是末尾 64KB 并带总量与丢掉的量，运行目录里分段文件按序拼接即全文；没超出时不留分段文件。
func TestOutputOverTailIsSpooledWhole(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	dir := t.TempDir()
	h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", `i=0; while [ $i -lt 2000 ]; do printf '%05d:%093d\n' $i 0; i=$((i+1)); done`}, RunDir: dir})
	h.dispatch()
	res := h.next()
	var full []byte
	for _, n := range res.StdoutFiles {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		full = append(full, b...)
	}
	if res.StdoutTotal != 200000 || len(full) != 200000 || !strings.HasPrefix(string(full), "00000:") || !strings.HasSuffix(string(full), "\n") ||
		len(res.StdoutFiles) != 4 || res.StdoutFiles[0] != "output.001.txt" || len(res.Stdout) != tailLimit ||
		res.StdoutDropped != 200000-tailLimit || !strings.HasSuffix(string(full), string(res.Stdout)) || res.StdoutSpoolErr != "" {
		t.Fatalf("total=%d spooled=%d files=%v kept=%d dropped=%d err=%q", res.StdoutTotal, len(full), res.StdoutFiles, len(res.Stdout), res.StdoutDropped, res.StdoutSpoolErr)
	}
	for i := 0; i < 2000; i++ { // 每一行都在，顺序不乱
		if want := fmt.Sprintf("%05d:%093d\n", i, 0); string(full[i*100:(i+1)*100]) != want {
			t.Fatalf("line %d: %q", i, full[i*100:(i+1)*100])
		}
	}
	small := t.TempDir()
	h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", "echo hi"}, RunDir: small})
	h.dispatch()
	if res := h.next(); string(res.Stdout) != "hi\n" || res.StdoutFiles != nil {
		t.Fatalf("%+v", res)
	}
	if ents, _ := os.ReadDir(small); len(ents) != 0 {
		t.Fatalf("a short output leaves no segment files: %v", ents)
	}
}

// 来源与转换脚本的 stdout 是事件流：超过末段大小也全部交回。
func TestEventStreamKeepsWholeOutput(t *testing.T) {
	h := newHarness(t, 1, 2, Options{})
	script := `echo FIRST; head -c 200000 /dev/zero | tr '\0' a; echo; echo END`
	h.enqueue(domain.RunSource, "s", false, script)
	h.enqueue(domain.RunTransform, "t", false, script)
	h.dispatch()
	for range 2 {
		res := h.next()
		if res.Overflow || !strings.HasPrefix(string(res.Stdout), "FIRST\n") || !strings.HasSuffix(string(res.Stdout), "END\n") {
			t.Fatalf("%s overflow=%v len=%d", res.Run.Category, res.Overflow, len(res.Stdout))
		}
	}
}

// 超过总上限：只交回上限内的完整行并标明 overflow；后面的输出照常读走，子进程能正常退出。
func TestEventStreamOverLimitKeepsCompleteLinesAndDrains(t *testing.T) {
	h := &harness{t: t, st: openStore(t, t.TempDir()), results: make(chan Result, 64)}
	cfg := config.Default()
	cfg.MaxSourceOutput = 100
	h.d = New(h.st, cfg, Options{OnResult: func(r Result) { h.results <- r }})
	t.Cleanup(h.d.Close)
	h.enqueue(domain.RunSource, "s", false, `i=0; while [ $i -lt 20 ]; do echo "line-$i-xxxxxxxxxx"; i=$((i+1)); done; head -c 200000 /dev/zero | tr '\0' a`)
	h.dispatch()
	res := h.next()
	got := string(res.Stdout)
	if !res.Overflow || res.Run.State != domain.RunSucceeded || len(got) > 100 || !strings.HasPrefix(got, "line-0-") || !strings.HasSuffix(got, "\n") {
		t.Fatalf("overflow=%v state=%s stdout=%q", res.Overflow, res.Run.State, got)
	}
}

// 外部运行（唤醒，§13.6）：不需要命令，写入即 running，不占额度、调度器不拉起，重启恢复不判失败；
// 到运行超时由 Dispatch 按超时落账并交回调用模块，只交一次。
func TestExternalRunIsNeverStartedAndTimesOutOnDispatch(t *testing.T) {
	now := time.Now()
	h := newHarness(t, 1, 1, Options{Now: func() time.Time { return now }})
	var ext domain.Run
	if err := h.st.Update(ctx, func(tx *store.Tx) (err error) {
		ext, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunBackground, Launch: "wake", Target: "item_w", TimeoutSec: 60}, External: true}, now)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if rec := h.get(ext.ID); rec.Run.State != domain.RunRunning || rec.Queue != QueueExternal || rec.Run.StartedAt == nil {
		t.Fatalf("external run: %+v", rec)
	}
	if err := h.st.Update(ctx, func(tx *store.Tx) error {
		_, err := Enqueue(tx, Request{Run: domain.Run{Category: domain.RunBackground, Target: "item_w", TimeoutSec: 60}, External: true}, now)
		if de := (*domain.Error)(nil); !errors.As(err, &de) || de.Code != domain.CodeConflict {
			t.Fatalf("same target in flight: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.enqueue(domain.RunTask, "item_t", false, "exit 0") // 唯一的长时额度仍可用
	if err := h.d.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if r := h.next(); r.Run.Target != "item_t" || r.Run.State != domain.RunSucceeded {
		t.Fatalf("long run: %+v", r.Run)
	}
	if failed, _, err := h.d.Recover(ctx); err != nil || len(failed) != 0 {
		t.Fatalf("recover must leave external runs alone: %v %+v", err, failed)
	}

	now = now.Add(61 * time.Second)
	if err := h.d.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if r := h.next(); r.Run.ID != ext.ID || r.Run.State != domain.RunTimeout || r.Reason == "" {
		t.Fatalf("timeout result: %+v", r)
	}
	if err := h.d.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.results:
		t.Fatalf("settled twice: %+v", r)
	default:
	}
}

// enqueueSpec 写一条带规格的 agent 运行。
func (h *harness) enqueueSpec(spec Spec) domain.Run {
	h.t.Helper()
	var r domain.Run
	err := h.st.Update(ctx, func(tx *store.Tx) error {
		var err error
		r, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunTask, Target: "it", TimeoutSec: 30}, Spec: spec}, time.Now())
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func agentEnv(domain.Run) map[string]string {
	return map[string]string{"APA_URL": "http://k", "APA_TOKEN": "secret", "APA_PROJECT": "p1"}
}

// 运行上下文文件（§7.7）：只有本次运行能看到路径，0600，内容来自入队时定下的目录，运行结束即删；
// 指定文件名时用它（续接同一会话沿用原路径）。
func TestRunContextFileLivesAsLongAsTheRun(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	h := newHarness(t, 1, 1, Options{ContextDir: dir, Env: agentEnv, Environ: func() []string { return []string{"PATH=/usr/bin:/bin"} }})
	script := `stat -f %Lp "$APA_RUN_CONTEXT" > "$1/mode" 2>/dev/null || stat -c %a "$APA_RUN_CONTEXT" > "$1/mode"; printf '%s' "$APA_RUN_CONTEXT" > "$1/path"; printf '%s' "$PATH" > "$1/searchpath"; cat "$APA_RUN_CONTEXT" > "$1/body"`
	run := func(name string) (domain.Run, string) {
		r := h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", script, "sh", out}, Dir: out, RunDir: "/runs/x", ContextName: name})
		h.dispatch()
		if res := h.next(); res.Run.State != domain.RunSucceeded {
			t.Fatalf("%+v", res)
		}
		b, _ := os.ReadFile(filepath.Join(out, "path"))
		return r, string(b)
	}

	r, path := run("")
	if want := filepath.Join(dir, r.ID); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if mode, _ := os.ReadFile(filepath.Join(out, "mode")); strings.TrimSpace(string(mode)) != "600" {
		t.Fatalf("mode = %q", mode)
	}
	// 运行标记在 PATH 末尾，不抢命令查找；目录不存在。
	if got, _ := os.ReadFile(filepath.Join(out, "searchpath")); string(got) != "/usr/bin:/bin:"+filepath.Join(dir, RunMark) {
		t.Fatalf("PATH = %q", got)
	}
	var got runContext
	body, _ := os.ReadFile(filepath.Join(out, "body"))
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := runContext{Run: r.ID, URL: "http://k", Token: "secret", Project: "p1", RunDir: "/runs/x", WorkDir: out}
	if got != want {
		t.Fatalf("context = %+v, want %+v", got, want)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	if r, path = run("run_first"); path != filepath.Join(dir, "run_first") {
		t.Fatalf("named context path = %q", path)
	}
	body, _ = os.ReadFile(filepath.Join(out, "body"))
	if err := json.Unmarshal(body, &got); err != nil || got.Run != r.ID {
		t.Fatalf("named context holds the current run: %+v %v", got, err)
	}
}

// 不是 agent 运行、没签出凭据、没配置目录：都不写文件，也不给路径。
func TestRunContextOnlyForAgentRunsWithACredential(t *testing.T) {
	check := func(name string, opt Options, runDir string) {
		t.Helper()
		out := t.TempDir()
		h := newHarness(t, 1, 1, opt)
		h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", `printf '%s' "$APA_RUN_CONTEXT$PATH" > "$1/path"`, "sh", out}, Dir: out, RunDir: runDir})
		h.dispatch()
		if res := h.next(); res.Run.State != domain.RunSucceeded {
			t.Fatalf("%s: %+v", name, res)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "path")); string(b) != "/usr/bin" {
			t.Fatalf("%s: context path or run marker leaked: %q", name, b)
		}
		if opt.ContextDir != "" {
			if left, _ := os.ReadDir(opt.ContextDir); len(left) != 0 {
				t.Fatalf("%s: wrote %v", name, left)
			}
		}
	}
	environ := func() []string { return []string{"PATH=/usr/bin"} }
	check("not an agent run", Options{ContextDir: t.TempDir(), Env: agentEnv, Environ: environ}, "")
	check("no credential issued", Options{ContextDir: t.TempDir(), Environ: environ}, "/runs/x")
	check("no directory configured", Options{Env: agentEnv, Environ: environ}, "/runs/x")
}

// 写不出上下文文件时不拉起：工具侧取不到身份，起了也做不成事，原因要落在 Run 上。
func TestRunContextWriteFailureFailsTheRun(t *testing.T) {
	out := t.TempDir()
	h := newHarness(t, 1, 1, Options{ContextDir: filepath.Join(out, "missing"), Env: agentEnv})
	h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", `touch "$1/ran"`, "sh", out}, Dir: out, RunDir: "/runs/x"})
	h.dispatch()
	res := h.next()
	if res.Run.State != domain.RunFailed || !strings.Contains(res.Reason, "run context") {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(filepath.Join(out, "ran")); !os.IsNotExist(err) {
		t.Fatal("the process started anyway")
	}
}

// 重启时进程已不在的运行：按失败落账时一并清掉它留下的文件（里面的凭据已随之失效）。
func TestRecoverRemovesTheContextFileOfADeadRun(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	h := newHarness(t, 1, 1, Options{ContextDir: dir, Env: agentEnv})
	r := h.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", "exit 0"}, Dir: out, RunDir: "/runs/x"})
	if err := h.st.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE outcall_run SET state = 'running', started_at = 1 WHERE id = ?", r.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(dir, r.ID)
	if err := os.WriteFile(left, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if failed, _, err := h.d.Recover(ctx); err != nil || len(failed) != 1 {
		t.Fatalf("failed=%v err=%v", failed, err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("context file survived recovery: %v", err)
	}
}

// StdoutLimit 模式（来源程序 fetch 取回附件）：stdout 是不透明字节，原样整段交回（含 NUL、无换行结尾）；
// 超限时标明 overflow 并只留限内的字节，不按行裁。
func TestRawStdoutKeepsBinaryAndFlagsOverflow(t *testing.T) {
	h := newHarness(t, 1, 2, Options{})
	enqueueRaw := func(target string, limit int, script string) Result {
		err := h.st.Update(ctx, func(tx *store.Tx) error {
			_, err := Enqueue(tx, Request{
				Run:  domain.Run{Category: domain.RunSource, Target: target, TimeoutSec: 30},
				Spec: Spec{Command: []string{"/bin/sh", "-c", script}, StdoutLimit: limit},
			}, time.Now())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		h.dispatch()
		return h.next()
	}
	res := enqueueRaw("ok", 64, `printf 'a\0b\nc'`)
	if res.Overflow || string(res.Stdout) != "a\x00b\nc" {
		t.Fatalf("overflow=%v stdout=%q", res.Overflow, res.Stdout)
	}
	res = enqueueRaw("big", 10, `head -c 1000 /dev/zero | tr '\0' 'x'`)
	if !res.Overflow || res.Run.State != domain.RunSucceeded || string(res.Stdout) != "xxxxxxxxxx" {
		t.Fatalf("overflow=%v state=%s stdout=%q", res.Overflow, res.Run.State, res.Stdout)
	}
}

// 运行故障的类别码（§6.11）：只按终态、退出码与本包写下的失败附注前缀归类，不解析程序输出。
func TestFaultOf(t *testing.T) {
	n := func(i int) *int { return &i }
	for _, tc := range []struct {
		state  domain.RunState
		exit   *int
		reason string
		want   domain.RunFaultCode
	}{
		{domain.RunSucceeded, n(0), "", ""},
		{domain.RunTimeout, n(-1), "timeout after 900s", domain.FaultTimeout},
		{domain.RunFailed, nil, "start: work dir: missing", domain.FaultStartFailed},
		{domain.RunFailed, n(126), "exit status 126: sh: Operation not permitted", domain.FaultExecDenied},
		{domain.RunFailed, n(127), "exit status 127", domain.FaultExecNotFound},
		{domain.RunFailed, n(1), "exit status 1", domain.FaultExitNonzero},
		{domain.RunFailed, n(-1), "wait: boom", domain.FaultKilled},
		{domain.RunFailed, n(-1), "shutdown", domain.FaultLost},
		{domain.RunFailed, nil, "no live process after restart", domain.FaultLost},
	} {
		f := FaultOf(tc.state, tc.exit, tc.reason, 900)
		if (f == nil) != (tc.want == "") || (f != nil && f.Code != tc.want) {
			t.Errorf("%s %v %q: got %+v, want %s", tc.state, tc.exit, tc.reason, f, tc.want)
		}
	}
	if f := FaultOf(domain.RunFailed, n(1), "exit status 1: secret token xyz", 0); f.Params["exit"] != "1" || len(f.Params) != 1 {
		t.Errorf("params must carry only mechanism values: %+v", f.Params)
	}
}

// 非 0 退出的失败附注接上 stderr 最后一个非空行（最多 300 字节），"为什么没跑起来"才有据可查。
func TestWithStderrKeepsLastLine(t *testing.T) {
	errb := tail{limit: tailLimit}
	errb.Write([]byte("warming up\n/usr/bin/agent-cli: line 4: /x/agent-cli: Operation not permitted\n\n"))
	if got := withStderr("exit status 126", &errb); got != "exit status 126: /usr/bin/agent-cli: line 4: /x/agent-cli: Operation not permitted" {
		t.Fatalf("got %q", got)
	}
	if got := withStderr("exit status 1", &tail{}); got != "exit status 1" {
		t.Fatalf("empty stderr: %q", got)
	}
}

// 只留末段时记下总共写了多少、丢了多少，调用模块据此写明截断，不静默。
func TestTailCountsDroppedHead(t *testing.T) {
	tl := tail{limit: 4}
	tl.Write([]byte("abc"))
	tl.Write([]byte("defg"))
	if total, dropped, files, _ := tl.finish(); string(tl.bytes()) != "defg" || total != 7 || dropped != 3 || files != nil {
		t.Fatalf("%q %d %d %v", tl.bytes(), total, dropped, files)
	}
}

// 续等（§13.6）：带续等命令的运行在关停时只杀本机进程，Run 留在 running、不调取消命令；重启后在同一个 Run 上改跑续等命令，
// 时限从首次拉起算。对方已不在（续等非零退出）按失败落账；重启时已过时限的按超时落账并调取消命令。
func TestShutdownDetachesAwaitableRunAndRestartAwaitsIt(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	st1 := openStore(t, home)
	h1 := &harness{t: t, st: st1, results: make(chan Result, 16)}
	h1.d = h1.dispatcher(st1, 3, 1, Options{})
	add := func(target, await string, timeout int) domain.Run {
		var r domain.Run
		if err := st1.Update(ctx, func(tx *store.Tx) (err error) {
			r, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunTask, Target: target, TimeoutSec: timeout},
				Spec: Spec{Command: []string{"/bin/sleep", "60"}, Await: []string{"/bin/sh", "-c", await},
					Cancel: []string{"/bin/sh", "-c", "echo cancelled > " + filepath.Join(dir, target)}}}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	ok := add("ok", `echo '{"agentId":"a1","outcome":"done","summary":"s"}'`, 30)
	gone := add("gone", `echo 'agent not found' >&2; exit 1`, 30)
	late := add("late", `echo never`, 3)
	h1.dispatch()
	for _, r := range []domain.Run{ok, gone, late} {
		waitFor(t, r.Target+" started", func() bool { return h1.get(r.ID).PGID > 0 })
	}
	started := *h1.get(ok.ID).Run.StartedAt
	h1.d.Close()
	for _, r := range []domain.Run{ok, gone, late} {
		if rec := h1.get(r.ID); rec.Run.State != domain.RunRunning || rec.PGID != 0 {
			t.Fatalf("shutdown must leave %s running without a process: %+v", r.Target, rec)
		}
	}
	if len(h1.results) != 0 {
		t.Fatal("a detached run reports no result")
	}
	if _, err := os.Stat(filepath.Join(dir, "ok")); err == nil {
		t.Fatal("shutdown must not cancel the executor's session")
	}
	time.Sleep(3100 * time.Millisecond) // late 的时限从首次拉起算，重启时已过
	st1.Close()

	st2 := openStore(t, home)
	h2 := &harness{t: t, st: st2, results: make(chan Result, 16)}
	h2.d = h2.dispatcher(st2, 3, 1, Options{})
	failed, alive, err := h2.d.Recover(ctx)
	if err != nil || len(alive) != 0 || len(failed) != 1 || failed[0].ID != late.ID || failed[0].State != domain.RunTimeout {
		t.Fatalf("failed=%+v alive=%+v err=%v", failed, alive, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "late")); !strings.Contains(string(b), "cancelled") {
		t.Fatal("a run past its deadline is cancelled at the executor")
	}
	got := map[string]Result{}
	for range 2 {
		r := h2.next()
		got[r.Run.ID] = r
	}
	if r := got[ok.ID]; r.Run.State != domain.RunSucceeded || !strings.Contains(string(r.Stdout), `"agentId":"a1"`) || !r.Run.StartedAt.Equal(started) {
		t.Fatalf("the same run awaited to its end: %+v %q", r.Run, r.Stdout)
	}
	if r := got[gone.ID]; r.Run.State != domain.RunFailed || !strings.Contains(r.Reason, "agent not found") {
		t.Fatalf("a session that is gone fails the run: %+v %q", r.Run, r.Reason)
	}
}

// 额度每次选取时取（Options.Limits）：4→8 后再调度，排队的立刻补位；8→2 时在跑的不被打断，
// 新的排着，直到在跑数降到 2 以下才再拉起。
func TestLimitsChangeTakesEffectOnNextDispatch(t *testing.T) {
	var long atomic.Int32
	long.Store(4)
	h := newHarness(t, 1, 1, Options{Limits: func(*store.Tx) (int, int, error) { return int(long.Load()), 1, nil }})
	dir := t.TempDir()
	gate := func(i int) string { return filepath.Join(dir, "g"+strconv.Itoa(i)) }
	var runs []domain.Run
	for i := range 10 {
		runs = append(runs, h.enqueue(domain.RunTask, "item-"+strconv.Itoa(i), false, gated, gate(i), strconv.Itoa(i)))
	}
	count := func(want domain.RunState) (n int) {
		for _, s := range h.states() {
			if s == want {
				n++
			}
		}
		return n
	}
	h.dispatch()
	if r, q := count(domain.RunRunning), count(domain.RunQueued); r != 4 || q != 6 {
		t.Fatalf("limit 4: running %d queued %d", r, q)
	}
	long.Store(8)
	h.dispatch()
	if r, q := count(domain.RunRunning), count(domain.RunQueued); r != 8 || q != 2 {
		t.Fatalf("raised to 8: running %d queued %d", r, q)
	}
	for i := range 8 {
		waitFor(t, "run started", func() bool { b, _ := os.ReadFile(gate(i) + ".started"); return len(b) > 0 })
	}
	long.Store(2)
	h.dispatch()
	if r, q := count(domain.RunRunning), count(domain.RunQueued); r != 8 || q != 2 {
		t.Fatalf("lowered to 2 must not stop running runs: running %d queued %d", r, q)
	}
	for i := range 6 { // 在跑数 8 → 2，仍不低于额度：结束时的调度不拉起新的
		release(t, gate(i))
		if res := h.next(); res.Run.State != domain.RunSucceeded {
			t.Fatalf("run %s ended %s", res.Run.ID, res.Run.State)
		}
	}
	if r, q := count(domain.RunRunning), count(domain.RunQueued); r != 2 || q != 2 {
		t.Fatalf("at the new limit: running %d queued %d", r, q)
	}
	release(t, gate(6)) // 降到 1：补上一个
	h.next()
	waitFor(t, "one queued run started", func() bool { return h.get(runs[8].ID).Run.State == domain.RunRunning })
	if s := h.get(runs[9].ID).Run.State; s != domain.RunQueued {
		t.Fatalf("second queued run %s beyond the new limit", s)
	}
	for i := 7; i < 10; i++ {
		release(t, gate(i))
	}
	for range 3 {
		h.next()
	}
}

// 中途停止（§13.6）：本机在跑的只结束它自己的进程组、照超时那条路调取消命令；排队的直接出队；外部运行只调取消命令；
// 重复停止原样返回、不再交回第二次；别的终态不能再停。
func TestStopRunningQueuedExternalAndIdempotent(t *testing.T) {
	h := newHarness(t, 1, 1, Options{})
	dir := t.TempDir()
	pidfile, other := filepath.Join(dir, "child.pid"), filepath.Join(dir, "other.pid")
	// 一个不属于任何运行的进程：停止不得碰它。
	bystander := exec.Command("/bin/sh", "-c", "sleep 300")
	bystander.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bystander.Process.Kill(); bystander.Wait() })
	_ = os.WriteFile(other, []byte(strconv.Itoa(bystander.Process.Pid)), 0o600)

	var run, queued domain.Run
	h.st.Update(ctx, func(tx *store.Tx) (err error) {
		run, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunTask, Target: "item_a", TimeoutSec: 300},
			Spec: Spec{Command: []string{"/bin/sh", "-c", `sleep 300 & echo $! > "$1"; wait`, "sh", pidfile},
				Cancel: []string{"/bin/sh", "-c", "echo cancelled > " + filepath.Join(dir, "cancel-a")}}}, time.Now())
		if err != nil {
			return err
		}
		queued, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunTask, Target: "item_b", TimeoutSec: 300},
			Spec: Spec{Command: []string{"/bin/sh", "-c", "exit 0"}}}, time.Now())
		return
	})
	h.dispatch()
	waitFor(t, "child pid", func() bool { _, err := os.Stat(pidfile); return err == nil })

	// 排队中的：直接出队，交回一次。
	got, err := h.d.Stop(ctx, queued.ID, "stopped by owner")
	if err != nil || got.State != domain.RunStopped {
		t.Fatalf("stop queued: %v %+v", err, got)
	}
	if r := h.next(); r.Run.ID != queued.ID || r.Run.State != domain.RunStopped {
		t.Fatalf("queued result: %+v", r.Run)
	}
	// 在跑的：结束进程组，调取消命令，落账 stopped。
	got, err = h.d.Stop(ctx, run.ID, "stopped by owner")
	if err != nil || got.State != domain.RunStopped {
		t.Fatalf("stop running: %v %+v", err, got)
	}
	if r := h.next(); r.Run.ID != run.ID || r.Run.State != domain.RunStopped || !strings.Contains(r.Reason, "stopped by owner") {
		t.Fatalf("running result: %+v", r)
	}
	b, _ := os.ReadFile(pidfile)
	child, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	waitFor(t, "grandchild to die", func() bool { return !pidAlive(child) })
	if _, err := os.Stat(filepath.Join(dir, "cancel-a")); err != nil {
		t.Fatal("the declared cancel command must run on stop")
	}
	if syscall.Kill(bystander.Process.Pid, 0) != nil {
		t.Fatal("stop must not touch processes outside the run's own group")
	}
	if rec := h.get(run.ID); rec.PGID != 0 || rec.Run.State != domain.RunStopped {
		t.Fatalf("%+v", rec)
	}
	// 重复停止：原样返回，不再交回。
	if got, err := h.d.Stop(ctx, run.ID, "again"); err != nil || got.State != domain.RunStopped {
		t.Fatalf("repeat stop: %v %+v", err, got)
	}
	select {
	case r := <-h.results:
		t.Fatalf("stopped twice: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}

	// 外部运行（跨机、唤醒）：没有本机进程，调声明的取消命令（替身）后落账。
	var ext domain.Run
	h.st.Update(ctx, func(tx *store.Tx) (err error) {
		ext, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunBackground, Launch: "wake", Target: "item_w", TimeoutSec: 60}, External: true,
			Spec: Spec{Cancel: []string{"/bin/sh", "-c", "echo cancelled > " + filepath.Join(dir, "cancel-w")}}}, time.Now())
		return
	})
	if got, err := h.d.Stop(ctx, ext.ID, "stopped by owner"); err != nil || got.State != domain.RunStopped {
		t.Fatalf("stop external: %v %+v", err, got)
	}
	if r := h.next(); r.Run.ID != ext.ID || r.Run.State != domain.RunStopped {
		t.Fatalf("external result: %+v", r.Run)
	}
	if _, err := os.Stat(filepath.Join(dir, "cancel-w")); err != nil {
		t.Fatal("an external run is stopped through its cancel command")
	}

	// 已有别的终态的不能再停。
	done := h.enqueue(domain.RunTask, "item_c", false, "exit 0")
	h.dispatch()
	if r := h.next(); r.Run.ID != done.ID {
		t.Fatalf("%+v", r.Run)
	}
	if _, err := h.d.Stop(ctx, done.ID, "late"); err == nil {
		t.Fatal("a finished run cannot be stopped")
	}
}

// retryHarness 的调度器用很短的退避表（run_retry_backoff），不用等真实的分钟级退避。
func retryHarness(t *testing.T, home string, backoff ...time.Duration) *harness {
	t.Helper()
	h := &harness{t: t, st: openStore(t, home), results: make(chan Result, 16)}
	cfg := config.Default()
	cfg.RunRetryBackoff = backoff
	h.d = New(h.st, cfg, Options{OnResult: func(r Result) { h.results <- r }})
	t.Cleanup(h.d.Close)
	return h
}

// counted 是一段 sh：每跑一次往 $1 追加一行，第 n 次（从 1 起）按 cases 里的第 n 项执行，超出的按最后一项。
func counted(file string, cases ...string) []string {
	script := `echo x >> "$1"; n=$(wc -l < "$1" | tr -d ' '); case $n in `
	for i, c := range cases[:len(cases)-1] {
		script += fmt.Sprintf("%d) %s;; ", i+1, c)
	}
	return []string{"/bin/sh", "-c", script + "*) " + cases[len(cases)-1] + ";; esac", "sh", file}
}

func lines(t *testing.T, file string) int {
	t.Helper()
	b, _ := os.ReadFile(file)
	return strings.Count(string(b), "\n")
}

// 守护进程超时不判失败（§7.7、§13.6）：拉起命令报"连不上"后不落账、不调取消命令，退避后改跑续等（对方可能已起了会话，
// 不再拉第二次）；续等也连不上就再等再试，接上后像原命令一样交回结果。
func TestUnreachableRetriesAwaitWithoutFailingOrCancelling(t *testing.T) {
	dir := t.TempDir()
	h := retryHarness(t, t.TempDir(), 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	launches, awaits, cancelled := filepath.Join(dir, "launch"), filepath.Join(dir, "await"), filepath.Join(dir, "cancel")
	r := h.enqueueSpec(Spec{
		Command: counted(launches, "exit 75"),
		Await:   counted(awaits, "exit 75", `echo '{"agentId":"a1"}'`),
		Cancel:  []string{"/bin/sh", "-c", "echo x > " + cancelled},
		Exits:   domain.RunExits{Unreachable: []int{75}, Gone: []int{4}, NotStarted: []int{3}},
	})
	h.dispatch()
	res := h.next()
	if res.Run.ID != r.ID || res.Run.State != domain.RunSucceeded || !strings.Contains(string(res.Stdout), `"agentId":"a1"`) {
		t.Fatalf("%+v %q %q", res.Run, res.Stdout, res.Reason)
	}
	if lines(t, launches) != 1 || lines(t, awaits) != 2 {
		t.Fatalf("launch %d await %d: an unreachable launch is followed by awaits, never a second launch", lines(t, launches), lines(t, awaits))
	}
	if _, err := os.Stat(cancelled); err == nil {
		t.Fatal("an unreachable executor must not be cancelled")
	}
}

// 续等找不到这次运行的会话（没起来）：改回拉起命令重试；没有续等命令的声明，连不上时直接再拉一次。
func TestNotStartedRelaunches(t *testing.T) {
	dir := t.TempDir()
	h := retryHarness(t, t.TempDir(), 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	launches, awaits := filepath.Join(dir, "launch"), filepath.Join(dir, "await")
	h.enqueueSpec(Spec{
		Command: counted(launches, "exit 75", "echo launched"),
		Await:   counted(awaits, "exit 3"),
		Exits:   domain.RunExits{Unreachable: []int{75}, NotStarted: []int{3}},
	})
	h.dispatch()
	if res := h.next(); res.Run.State != domain.RunSucceeded || !strings.Contains(string(res.Stdout), "launched") {
		t.Fatalf("%+v %q", res.Run, res.Stdout)
	}
	if lines(t, launches) != 2 || lines(t, awaits) != 1 {
		t.Fatalf("launch %d await %d", lines(t, launches), lines(t, awaits))
	}
}

// 高负载下不放大问题：重试次数以退避表长为上限、每次之间至少等退避的八成；用完仍连不上记被中断（不是失败）、不调取消命令。
func TestUnreachableBackoffIsBoundedThenInterrupted(t *testing.T) {
	dir := t.TempDir()
	h := retryHarness(t, t.TempDir(), 100*time.Millisecond, 200*time.Millisecond)
	launches, cancelled := filepath.Join(dir, "launch"), filepath.Join(dir, "cancel")
	h.enqueueSpec(Spec{
		Command: counted(launches, "exit 75"),
		Cancel:  []string{"/bin/sh", "-c", "echo x > " + cancelled},
		Exits:   domain.RunExits{Unreachable: []int{75}},
	})
	start := time.Now()
	h.dispatch()
	res := h.next()
	if res.Run.State != domain.RunInterrupted || res.Run.Fault == nil || res.Run.Fault.Code != domain.FaultUnreachable {
		t.Fatalf("%+v %v", res.Run, res.Run.Fault)
	}
	if n := lines(t, launches); n != 3 {
		t.Fatalf("attempts = %d, want 1 + len(backoff)", n)
	}
	if took := time.Since(start); took < 240*time.Millisecond {
		t.Fatalf("retries did not wait out the backoff: %v", took)
	}
	if _, err := os.Stat(cancelled); err == nil {
		t.Fatal("an unreachable executor must not be cancelled")
	}
	// 重试期间可以照常停下：停在退避等待里也立即结束。
	h2 := retryHarness(t, t.TempDir(), time.Hour)
	r := h2.enqueueSpec(Spec{Command: []string{"/bin/sh", "-c", "exit 75"}, Exits: domain.RunExits{Unreachable: []int{75}}})
	h2.dispatch()
	waitFor(t, "retry note", func() bool { return strings.HasPrefix(h2.get(r.ID).Reason, reasonUnreachable) })
	if got, err := h2.d.Stop(ctx, r.ID, "stopped by owner"); err != nil || got.State != domain.RunStopped {
		t.Fatalf("stop during backoff: %v %+v", err, got)
	}
}

// APA 重启后接回在跑运行（§13.6）：重启时还在的会话续等到结束、交回结果；续等报告会话已不在的记被中断，不调取消命令。
func TestRestartReattachesLiveAndInterruptsGone(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	h1 := retryHarness(t, home, 10*time.Millisecond)
	add := func(target, await string) domain.Run {
		var r domain.Run
		if err := h1.st.Update(ctx, func(tx *store.Tx) (err error) {
			r, err = Enqueue(tx, Request{Run: domain.Run{Category: domain.RunBackground, Target: target, TimeoutSec: 30},
				Spec: Spec{Command: []string{"/bin/sleep", "60"}, Await: []string{"/bin/sh", "-c", await},
					Cancel: []string{"/bin/sh", "-c", "echo x > " + filepath.Join(dir, target)},
					Exits:  domain.RunExits{Unreachable: []int{75}, Gone: []int{4}}}}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	live := add("live", `echo '{"agentId":"a1","outcome":"done","summary":"s"}'`)
	gone := add("gone", `echo 'agent closed' >&2; exit 4`)
	h1.dispatch()
	for _, r := range []domain.Run{live, gone} {
		waitFor(t, r.Target+" started", func() bool { return h1.get(r.ID).PGID > 0 })
	}
	h1.d.Close()
	h1.st.Close()

	h2 := retryHarness(t, home, 10*time.Millisecond)
	if failed, alive, err := h2.d.Recover(ctx); err != nil || len(failed)+len(alive) != 0 {
		t.Fatalf("%v %v %v", failed, alive, err)
	}
	got := map[string]Result{}
	for range 2 {
		r := h2.next()
		got[r.Run.ID] = r
	}
	if r := got[live.ID]; r.Run.State != domain.RunSucceeded || !strings.Contains(string(r.Stdout), `"agentId":"a1"`) {
		t.Fatalf("live: %+v %q", r.Run, r.Stdout)
	}
	if r := got[gone.ID]; r.Run.State != domain.RunInterrupted || r.Run.Fault == nil || r.Run.Fault.Code != domain.FaultInterrupted {
		t.Fatalf("gone: %+v %q", r.Run, r.Reason)
	}
	if _, err := os.Stat(filepath.Join(dir, "gone")); err == nil {
		t.Fatal("an interrupted run is not cancelled")
	}
	select {
	case r := <-h2.results:
		t.Fatalf("one result per run: %+v", r.Run)
	case <-time.After(200 * time.Millisecond):
	}
}
