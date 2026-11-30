package proc

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// probeTimeout 是核对命令的时限：它只问一次执行者那边某个会话还在不在跑。
const probeTimeout = 30 * time.Second

// Probe 跑一条已从确认过的声明拼好的核对命令（headless.check，§6.17、附录 A.2），返回退出码。
// 只外呼、不落账，结果交回调用模块（kernel/delegation 的对账）；命令没能拉起或超时为错误。
func (d *Dispatcher) Probe(ctx context.Context, argv []string) (int, error) {
	if len(argv) == 0 {
		return 0, errors.New("probe: empty command")
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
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
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case ctx.Err() != nil:
		return 0, errors.New(withStderr("probe: timed out", errb))
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return ee.ExitCode(), nil
	}
	return 0, errors.New(withStderr("probe: "+err.Error(), errb))
}
