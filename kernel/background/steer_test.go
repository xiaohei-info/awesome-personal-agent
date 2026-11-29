package background

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/why"
)

// steerRunScript 是在跑的执行者替身：等运行目录里出现 release 才交回结果，好让递话发生在它跑着的时候。
const steerRunScript = `d="$2"
i=0; while [ ! -f "$d/release" ] && [ $i -lt 400 ]; do sleep 0.05; i=$((i+1)); done
printf '{"agentId":"agt-s","outcome":"done","summary":"ok"}\n'
`

// steerScript 是递话命令的替身：把收到的参数逐行追加到 <dir>/steer-<run>；<dir>/steer-fail 存在时以 1 退出（执行者那边没接收）。
const steerScript = `dir="$1"; r="$2"; shift 2
if [ -f "$dir/steer-fail" ]; then echo "no agent labelled apa_run=$r" >&2; exit 1; fi
printf '%s\n' "$@" >> "$dir/steer-$r"
`

// declareSteerable 登记一份带递话命令的声明：本机与别的机器上各一个执行者，跨机的递话带 --host（executor_args）。
func (e *env) declareSteerable(steer bool) {
	e.t.Helper()
	run, st := filepath.Join(e.dir, "run.sh"), filepath.Join(e.dir, "steer.sh")
	for p, body := range map[string]string{run: steerRunScript, st: steerScript} {
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			e.t.Fatal(err)
		}
	}
	hl := map[string]any{"command": []string{"sh", run, "{prompt}", "{run_dir}"},
		"session": map[string]any{"extract": "$.agentId"}, "access": map[string]any{"read": []string{}, "edit": []string{}},
		"remote_args": []string{"--schema", "{report_schema}"}}
	if steer {
		hl["steer"] = map[string]any{"command": []string{"sh", st, e.dir, "{run_id}", "--prompt", "{text}"}, "executor_args": []string{"host"}}
	}
	e.must(owner, "executor.register", map[string]any{"harness": "ps",
		"executor_args": map[string]any{"profile": []string{"--profile", "{profile}"}, "host": []string{"--host", "{host}"}},
		"headless":      hl,
		"executors": []map[string]any{
			{"id": "ps.quick", "kind": "external-cli", "handle": map[string]string{"profile": "quick"}},
			{"id": "ps.far", "kind": "remote-agent", "host": "far", "handle": map[string]string{"profile": "deep", "host": "far:6767"}}}})
}

type steered struct {
	Run, Target, Item, Comment string
	Queued                     bool
}

func (e *env) steer(run, text string) (steered, error) {
	var out steered
	r, err := e.do(owner, "run.steer", map[string]any{"run": run, "text": text}, command.Chain{})
	if err == nil {
		_ = json.Unmarshal(r.Value, &out)
	}
	return out, err
}

func (e *env) runOf(item string) proc.Record {
	e.t.Helper()
	for _, r := range e.runList() {
		if r.Run.Target == item {
			return r
		}
	}
	e.t.Fatalf("no run for %s", item)
	return proc.Record{}
}

// deliveries 读运行 run 上的 run.steer_delivered 载荷，按先后。
func (e *env) deliveries(run string) []deliveredPayload {
	e.t.Helper()
	var out []deliveredPayload
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvRunSteerDelivered, Run: run}, 0, 100)
		for _, en := range es {
			var p deliveredPayload
			_ = json.Unmarshal(en.Event.Payload, &p)
			out = append(out, p)
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) waitDeliveries(run string, n int) []deliveredPayload {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ds := e.deliveries(run); len(ds) >= n {
			return ds
		}
	}
	e.t.Fatalf("run %s: fewer than %d steer results: %+v", run, n, e.deliveries(run))
	return nil
}

func (e *env) state(run string) domain.RunState {
	e.t.Helper()
	var rec proc.Record
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, run); return }); err != nil {
		e.t.Fatal(err)
	}
	return rec.Run.State
}

func (e *env) waitState(run string, want domain.RunState) {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if e.state(run) == want {
			return
		}
	}
	e.t.Fatalf("run %s never became %s (is %s)", run, want, e.state(run))
}

// 递话（§13.6，决定 106）：排队时递的先存着、拉起后递到；在跑时当场递；递话写成父事项讨论里对发起发言的回复，并记 run.steered；
// 没送达只记结果、不判运行失败；正在跑、讨论流与 @ 状态都看得到；运行结束后不能再递。
func TestSteerHandsTextToTheRunningExecutor(t *testing.T) {
	steerRetry = []time.Duration{0, 50 * time.Millisecond, 100 * time.Millisecond}
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareSteerable(true)
	parent := e.newItem("dedupe design", nil, nil)
	e.open(parent)

	e.gate.paused.Store(true) // 先留在队列里
	m, err := e.mention(owner, map[string]any{"id": parent, "text": "看一下并发", "mentions": []string{"ps.quick"}})
	if err != nil {
		t.Fatal(err)
	}
	run := e.runOf(m.Items[0]).Run.ID
	if !e.runOf(m.Items[0]).Run.Steerable {
		t.Fatal("a queued run from a declaration with headless.steer is steerable")
	}
	s, err := e.steer(run, "也看看重试")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Queued || s.Item != parent || s.Target != m.Items[0] {
		t.Fatalf("a queued run keeps the text; it is written in the parent discussion: %+v", s)
	}
	ps := e.progress(parent)
	if last := ps[len(ps)-1]; last.ID != s.Comment || last.ReplyTo != m.Comment || last.Text != "也看看重试" || last.Actor != "owner" {
		t.Fatalf("the steer is a reply to the comment that started the run: %+v", last)
	}
	if d, err := e.svc.SteerNow(bg, run, s.Comment, s.Queued); err != nil || !d.Queued || d.Delivered {
		t.Fatalf("still queued, nothing handed over yet: %+v %v", d, err)
	}

	e.gate.paused.Store(false)
	if err := e.gate.Dispatch(bg); err != nil {
		t.Fatal(err)
	}
	ds := e.waitDeliveries(run, 1)
	if !ds[0].Delivered || !ds[0].Deferred || ds[0].Comment != s.Comment || ds[0].By.Principal != "owner" {
		t.Fatalf("handed over once the run started: %+v", ds[0])
	}
	got, _ := os.ReadFile(filepath.Join(e.dir, "steer-"+run))
	if string(got) != "--prompt\n也看看重试\n" {
		t.Fatalf("the steer command gets the text as one argument and no host args for a local executor: %q", got)
	}

	// 在跑：当场递，交回送达。
	s2, err := e.steer(run, "顺便补测试")
	if err != nil || s2.Queued {
		t.Fatalf("steer a running run: %+v %v", s2, err)
	}
	if d, err := e.svc.SteerNow(bg, run, s2.Comment, s2.Queued); err != nil || !d.Delivered {
		t.Fatalf("delivered on the spot: %+v %v", d, err)
	}

	// 执行者那边没接收：记没送达，运行照常在跑。
	if err := os.WriteFile(filepath.Join(e.dir, "steer-fail"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, err := e.steer(run, "这条递不到")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := e.svc.SteerNow(bg, run, s3.Comment, false); err != nil || d.Delivered || d.Fault != proc.SteerFailed {
		t.Fatalf("not delivered is a result, not an error: %+v %v", d, err)
	}
	if st := e.state(run); st != domain.RunRunning {
		t.Fatalf("a failed steer does not fail the run: %s", st)
	}

	// 正在跑列出三条与各自的结果；讨论流里 @ 的状态写明能递；父事项的经过里有递话的几行。
	if err := e.st.View(bg, func(tx *store.Tx) error {
		as, err := why.ActiveOf(tx, why.Request{Actor: owner.Actor, Level: authz.LevelWeb})
		if err != nil {
			return err
		}
		var states []string
		for _, a := range as {
			if a.Run != nil && a.Run.ID == run {
				for _, st := range a.Steers {
					states = append(states, st.State)
				}
			}
		}
		if strings.Join(states, ",") != "delivered,delivered,failed" {
			t.Errorf("steers in the running view: %v", states)
		}
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		th, err := why.ItemThread(tx, pol, why.Request{ID: parent, Actor: owner.Actor, Level: authz.LevelWeb}, why.Page{Limit: 100})
		steerRows, steerable := 0, false
		for _, en := range th.Entries {
			if en.Kind == why.KRun && en.Args["state"] == "steered" {
				steerRows++
			}
			if en.Kind == why.KProgress && en.Args["id"] == m.Comment {
				steerable = en.Args["mentions"].([]why.Mention)[0].Steerable
			}
		}
		if steerRows != 3 || !steerable {
			t.Errorf("parent discussion: %d steer rows, mention steerable %v", steerRows, steerable)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(e.runOf(m.Items[0]).Spec.RunDir, "release"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.waitResult()
	if _, err := e.steer(run, "太晚了"); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("a finished run takes no more text: %v", err)
	}
}

// 跨机执行者（替身）：递话命令带上执行者参数里的 --host；排队时递而拉起后没送达的，给本人发一条通知，只发一次。
func TestSteerRemoteExecutorAndDeferredFailureNotice(t *testing.T) {
	steerRetry = []time.Duration{0, 20 * time.Millisecond}
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareSteerable(true)
	parent := e.newItem("far work", nil, nil)
	e.open(parent)

	e.gate.paused.Store(true)
	m, err := e.mention(owner, map[string]any{"id": parent, "text": "远端看看", "mentions": []string{"ps.far"}})
	if err != nil {
		t.Fatal(err)
	}
	run := e.runOf(m.Items[0]).Run.ID
	if _, err := e.steer(run, "第一句"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "steer-fail"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.gate.paused.Store(false)
	if err := e.gate.Dispatch(bg); err != nil {
		t.Fatal(err)
	}
	ds := e.waitDeliveries(run, 1)
	if ds[0].Delivered || !ds[0].Deferred || ds[0].Fault != proc.SteerFailed {
		t.Fatalf("deferred and not delivered: %+v", ds[0])
	}
	notices := func() (n int) {
		a := attention.New(attention.Options{Queue: delivery.New(delivery.Options{Now: e.clock}), Now: e.clock})
		if err := e.st.Update(bg, a.Sync); err != nil {
			t.Fatal(err)
		}
		if err := e.st.View(bg, func(tx *store.Tx) error {
			all, err := delivery.Since(tx, t0.Add(-time.Hour))
			for _, s := range all {
				if strings.Contains(s.ID, ":steer:") {
					n++
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := notices(); n != 1 {
		t.Fatalf("one notice for the deferred failure: %d", n)
	}
	if n := notices(); n != 1 {
		t.Fatalf("catching up again must not notify twice: %d", n)
	}

	_ = os.Remove(filepath.Join(e.dir, "steer-fail"))
	s, err := e.steer(run, "第二句")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := e.svc.SteerNow(bg, run, s.Comment, false); err != nil || !d.Delivered {
		t.Fatalf("remote steer: %+v %v", d, err)
	}
	got, _ := os.ReadFile(filepath.Join(e.dir, "steer-"+run))
	if string(got) != "--prompt\n第二句\n--host\nfar:6767\n" {
		t.Fatalf("a remote executor's steer goes to its host: %q", got)
	}
	_ = os.WriteFile(filepath.Join(e.runOf(m.Items[0]).Spec.RunDir, "release"), []byte("x"), 0o600)
	e.waitResult()
}

// 声明没有递话命令：运行不可递，命令拒绝并写明原因（不写发言、不记 run.steered）。
func TestSteerNeedsTheDeclaredCommand(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareSteerable(false)
	parent := e.newItem("plain", nil, nil)
	e.open(parent)
	e.gate.paused.Store(true)
	m, err := e.mention(owner, map[string]any{"id": parent, "text": "做一下", "mentions": []string{"ps.quick"}})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.runOf(m.Items[0])
	if rec.Run.Steerable {
		t.Fatal("no headless.steer, not steerable")
	}
	before := len(e.progress(parent))
	_, err = e.steer(rec.Run.ID, "补一句")
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeInvalidRequest || !strings.Contains(de.Why, "headless.steer") {
		t.Fatalf("refused with the reason: %v", err)
	}
	if len(e.progress(parent)) != before || len(e.ofType(domain.EvRunSteered)) != 0 {
		t.Fatal("a refused steer writes nothing")
	}
}
