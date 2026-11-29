package background

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
)

// 换声明与停用只拦新的拉起（§13.6、§14.12）：已拉起的运行用入队时冻结的命令续等、正常收回执；排队还没起进程的被拒。

// declareSwap 登记 px：拉起命令跑 launch，续等命令跑 await（输出回报结构），note 只为让每次登记成为新版本。
func (e *env) declareSwap(launch, await, note string) {
	e.t.Helper()
	e.must(owner, "executor.register", map[string]any{"harness": "px",
		"name": map[string]string{"zh": "PX " + note, "en": "PX " + note},
		"headless": map[string]any{"command": []string{"sh", launch, "{run_dir}"},
			"session": map[string]any{"extract": "$.agentId"}, "access": map[string]any{"read": []string{}, "edit": []string{}},
			"await":      map[string]any{"command": []string{"sh", await, "{run_id}"}},
			"exit_codes": map[string]any{"unreachable": []int{75}, "gone": []int{4}, "not_started": []int{3}}},
		"executors": []map[string]any{{"id": "px.quick", "kind": "external-cli"}}})
}

// swapScripts 写拉起与续等脚本：拉起写下 started 后等 go 文件出现（至多 10 秒），然后报暂时连不上（75），由续等收尾。
func (e *env) swapScripts() (launch, await, started, goFile string) {
	e.t.Helper()
	started, goFile = filepath.Join(e.dir, "started"), filepath.Join(e.dir, "go")
	launch, await = filepath.Join(e.dir, "launch.sh"), filepath.Join(e.dir, "await.sh")
	for p, body := range map[string]string{
		launch: "touch " + started + "\nfor i in $(seq 100); do [ -e " + goFile + " ] && exit 75; sleep 0.1; done\nexit 75\n",
		await:  `printf '{"agentId":"agt-1","outcome":"done","summary":"kept going"}\n'` + "\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			e.t.Fatal(err)
		}
	}
	return
}

func (e *env) waitFile(p string) {
	e.t.Helper()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("%s never appeared", p)
}

func (e *env) startSwap() string {
	e.t.Helper()
	parent := e.newItem("ship it", nil, nil)
	e.open(parent)
	var child struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.quick", "title": "README", "start": true}).Value, &child)
	return child.ID
}

func TestDeclarationSwapOrDisableKeepsStartedRunsGoing(t *testing.T) {
	for name, change := range map[string]func(e *env, launch, await string){
		"new version": func(e *env, launch, await string) { e.declareSwap(launch, await, "v2") },
		"disabled":    func(e *env, _, _ string) { e.must(owner, "executor.disable", map[string]any{"harness": "px"}) },
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, 0)
			e.svc.Attach(e.x)
			launch, await, started, goFile := e.swapScripts()
			e.declareSwap(launch, await, "v1")
			child := e.startSwap()
			e.waitFile(started)
			change(e, launch, await)
			if err := os.WriteFile(goFile, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			res := e.waitResult()
			if res.Run.State != domain.RunSucceeded {
				t.Fatalf("a started run keeps going after the declaration changed: %s %q", res.Run.State, res.Reason)
			}
			if c := e.item(child); c.Phase != domain.PhaseDone {
				t.Fatalf("its report comes back: %s", c.Phase)
			}
		})
	}
}

// 重启后对账：拉起后换了声明，新的调度器用冻结的续等命令接着等，正常收回执，不判失败、不取消。
func TestDeclarationSwapAcrossRestartKeepsTheRun(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	launch, await, started, _ := e.swapScripts()
	e.declareSwap(launch, await, "v1")
	child := e.startSwap()
	e.waitFile(started)
	e.disp.Close() // 关停：带续等命令的运行脱开，留在 running
	e.declareSwap(launch, await, "v2")
	d := proc.New(e.st, e.cfg(), e.opts)
	t.Cleanup(d.Close)
	if _, _, err := d.Recover(bg); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if res.Run.State != domain.RunSucceeded || strings.Contains(res.Reason, "换版") {
		t.Fatalf("after a restart the run is awaited with its frozen command: %s %q", res.Run.State, res.Reason)
	}
	if c := e.item(child); c.Phase != domain.PhaseDone {
		t.Fatalf("its report comes back: %s", c.Phase)
	}
}

// 排队还没起进程的运行：声明换了版就不再按旧命令拉起，说清是换了版、要重跑。
func TestQueuedRunRefusedAfterDeclarationSwap(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	launch, await, _, _ := e.swapScripts()
	e.declareSwap(launch, await, "v1")
	e.gate.paused.Store(true)
	e.startSwap()
	e.declareSwap(launch, await, "v2")
	e.gate.paused.Store(false)
	if err := e.gate.Dispatch(bg); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if res.Run.State != domain.RunFailed || !strings.Contains(res.Reason, "声明已换版，请重跑") {
		t.Fatalf("a queued run is refused with the swap as the reason: %s %q", res.Run.State, res.Reason)
	}
}
