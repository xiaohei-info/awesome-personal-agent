package proc

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// steerTimeout 是递话命令的时限：它只把一段话交给执行者那边的会话，不等对方答复。
const steerTimeout = 30 * time.Second

// steerText 是 Spec.Steer 里正文的占位符（与 executors.SteerText 同值；本包不依赖执行者模块）。
const steerText = "{text}"

// 递话没送达的类别码（run.steer_delivered 的 fault，§13.6）。
const (
	SteerUndeclared = "steer_undeclared" // 拉起这次运行的声明没有递话命令
	SteerEnded      = "steer_run_ended"  // 运行已经结束
	SteerQueued     = "steer_run_queued" // 运行还在排队，没有可递的会话
	SteerFailed     = "steer_failed"     // 递话命令没能拉起、非零退出或超时
)

// SteerError 是一次递话没送达：Code 是上面的类别码，Detail 是给诊断看的原因（命令的错误与 stderr 末段）。
type SteerError struct{ Code, Detail string }

func (e *SteerError) Error() string { return e.Code + ": " + e.Detail }

// Steer 把 text 递给在跑的运行 id（§13.6）：跑这次运行规格里的递话命令（{text} 换成正文，作为一个参数原样交出），以零退出为送达。
// 只外呼、不落账，结果交回调用模块；运行不在 running、没有递话命令时不外呼，返回带类别码的 SteerError。
func (d *Dispatcher) Steer(ctx context.Context, id, text string) error {
	var rec Record
	if err := d.st.View(ctx, func(tx *store.Tx) (err error) {
		rec, err = Get(tx, id)
		return err
	}); err != nil {
		return err
	}
	switch {
	case len(rec.Spec.Steer) == 0:
		return &SteerError{Code: SteerUndeclared, Detail: "the run's declaration has no headless.steer"}
	case rec.Run.State == domain.RunQueued:
		return &SteerError{Code: SteerQueued, Detail: "run is still queued"}
	case rec.Run.State != domain.RunRunning:
		return &SteerError{Code: SteerEnded, Detail: "run already ended as " + string(rec.Run.State)}
	}
	argv := make([]string, len(rec.Spec.Steer))
	for i, a := range rec.Spec.Steer {
		argv[i] = strings.ReplaceAll(a, steerText, text)
	}
	ctx, cancel := context.WithTimeout(ctx, steerTimeout)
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
		return &SteerError{Code: SteerFailed, Detail: withStderr("steer: "+err.Error(), errb)}
	}
	return nil
}
