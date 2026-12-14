package proc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// inspectTimeout is the time limit for model/thinking readback after launch.
const inspectTimeout = 30 * time.Second

// livenessTimeout is the time limit for an on-demand liveness probe on a read path.
const livenessTimeout = 10 * time.Second

// maxActionRunes is the maximum length of the clipped last_action summary.
const maxActionRunes = 120

// inspectLimit 是回读命令 stdout 的上限：只是一个小 JSON 对象。
const inspectLimit = 64 << 10

// ErrNoInspect 表示这次运行的声明没有回读命令（headless.inspect），无从回读。
var ErrNoInspect = errors.New("the run's declaration has no headless.inspect")

// ErrNoProbe indicates the run's declaration has no headless.inspect.last_activity_at path.
var ErrNoProbe = errors.New("the run's declaration has no headless.inspect.last_activity_at")

// LivenessResult is the raw activity reported by a single headless.inspect invocation.
type LivenessResult struct {
	ActivityAt *time.Time
	Action     string
}

// Inspect 跑运行 id 规格里的回读命令（§13.6、附录 A.2），按声明的字段路径从 stdout 的 JSON 对象取出实际模型与思考档。
// 只外呼、不落账，结果交回调用模块（kernel/background 经 SetReported 记到运行上）；取不到的一项为空，两项都取不到为错误。
func (d *Dispatcher) Inspect(ctx context.Context, id string) (model, thinking string, err error) {
	in, err := d.inspectSpec(ctx, id)
	if err != nil {
		return "", "", err
	}
	if in == nil || len(in.Command) == 0 || (in.Model == "" && in.Thinking == "") {
		return "", "", ErrNoInspect
	}
	obj, err := d.runInspect(ctx, in, inspectTimeout)
	if err != nil {
		return "", "", err
	}
	model, thinking = pathString(obj, in.Model), pathString(obj, in.Thinking)
	if model == "" && thinking == "" {
		return "", "", errors.New("inspect: neither model nor thinking found in the output")
	}
	return model, thinking, nil
}

// ProbeLiveness runs the run's headless.inspect command with a short read-path timeout (10s) and extracts
// last_activity_at (RFC 3339, unparseable treated as absent) and last_action (control chars stripped, clipped to 120 runes).
// Outcall only: writes nothing to the ledger and sends no notifications.
func (d *Dispatcher) ProbeLiveness(ctx context.Context, id string) (LivenessResult, error) {
	in, err := d.inspectSpec(ctx, id)
	if err != nil {
		return LivenessResult{}, err
	}
	if in == nil || len(in.Command) == 0 || in.LastActivityAt == "" {
		return LivenessResult{}, ErrNoProbe
	}
	obj, err := d.runInspect(ctx, in, livenessTimeout)
	if err != nil {
		return LivenessResult{}, err
	}
	var out LivenessResult
	if raw := pathString(obj, in.LastActivityAt); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			u := t.UTC()
			out.ActivityAt = &u
		}
	}
	if in.LastAction != "" {
		out.Action = cleanAction(pathString(obj, in.LastAction))
	}
	return out, nil
}

func (d *Dispatcher) inspectSpec(ctx context.Context, id string) (*domain.RunInspect, error) {
	var rec Record
	if err := d.st.View(ctx, func(tx *store.Tx) (err error) {
		rec, err = Get(tx, id)
		return err
	}); err != nil {
		return nil, err
	}
	return rec.Spec.Inspect, nil
}

func (d *Dispatcher) runInspect(ctx context.Context, in *domain.RunInspect, timeout time.Duration) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.Command[0], in.Command[1:]...)
	for _, kv := range d.opt.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && envWhitelist[k] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	out, errb := &tail{limit: inspectLimit}, &tail{limit: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, errb
	if err := cmd.Run(); err != nil {
		return nil, errors.New(withStderr("inspect: "+err.Error(), errb))
	}
	var obj map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.bytes()), &obj); err != nil {
		return nil, fmt.Errorf("inspect: stdout is not a JSON object: %w", err)
	}
	return obj, nil
}

// cleanAction strips control characters (turning line breaks/tabs into spaces) and clips to maxActionRunes runes.
func cleanAction(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	runes := []rune(cleaned)
	if len(runes) > maxActionRunes {
		return string(runes[:maxActionRunes])
	}
	return cleaned
}

// pathString 取 $.a.b 路径上的字符串值；路径为空、不存在或不是字符串时为空。
func pathString(obj map[string]any, path string) string {
	if !strings.HasPrefix(path, "$.") {
		return ""
	}
	var cur any = obj
	for _, seg := range strings.Split(path[2:], ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[seg]
	}
	s, _ := cur.(string)
	return strings.TrimSpace(s)
}

// SetReported 把回读到的实际模型与思考档记到运行快照上（出处"执行者回报"）；空值不覆盖已有的。运行没有快照时不记。
func SetReported(tx *store.Tx, id, model, thinking string) error {
	rec, err := Get(tx, id)
	if err != nil {
		return err
	}
	a := rec.Spec.Agent
	if a == nil {
		return nil
	}
	if model != "" {
		a.ReportedModel = model
	}
	if thinking != "" {
		a.ReportedThinking = thinking
	}
	b, err := json.Marshal(rec.Spec)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE outcall_run SET spec = ? WHERE id = ?", string(b), id)
	return err
}
