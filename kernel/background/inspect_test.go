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
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/why"
)

// 模型回读（§13.6、附录 A.2）：拉起后按声明的 headless.inspect 问执行者这次实际用的模型与思考档，记到运行上，出处"执行者回报"；
// 本机与不在本机的执行者都按执行者参数拼回读命令；回读不到时照旧显示拉起时的生效值（没有就是执行者自带）。
func TestInspectRecordsTheModelTheExecutorReports(t *testing.T) {
	old := inspectRetry
	inspectRetry = []time.Duration{0, 20 * time.Millisecond, 50 * time.Millisecond}
	t.Cleanup(func() { inspectRetry = old })

	for name, tc := range map[string]struct {
		executor, script, model, from string
		profile                       string
	}{
		"local":          {"px.quick", `printf '{"Model":"newapi/claude-opus-5-5","Thinking":"high"}'`, "newapi/claude-opus-5-5", domain.FromReported, "quick"},
		"remote":         {"px.far", `printf '{"Model":"newapi/claude-opus-5-5","Thinking":"high"}'`, "newapi/claude-opus-5-5", domain.FromReported, "deep"},
		"cannot read it": {"px.quick", `echo 'no agent labelled' >&2; exit 3`, "", "own", "quick"},
		"no model in it": {"px.quick", `printf '{"Status":"idle"}'`, "", "own", "quick"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, 0)
			e.svc.Attach(e.x)
			args, script := filepath.Join(e.dir, "inspect-args"), filepath.Join(e.dir, "inspect.sh")
			// 命令模板里不能有花括号（会被当成占位符），输出写在脚本里。
			if err := os.WriteFile(script, []byte(`printf '%s\n' "$@" > `+args+"\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			e.declareStartable(map[string]any{"inspect": map[string]any{
				"command":       []string{"sh", script, "{run_id}"},
				"executor_args": []string{"profile"}, "model": "$.Model", "thinking": "$.Thinking"}})
			parent := e.newItem("ship it", nil, nil)
			e.open(parent)
			var out struct{ ID string }
			_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": tc.executor, "start": true}).Value, &out)
			res := e.waitResult()
			snap := func() domain.AgentSnapshot {
				var rec proc.Record
				if err := e.st.View(bg, func(tx *store.Tx) (err error) { rec, err = proc.Get(tx, res.Run.ID); return }); err != nil {
					t.Fatal(err)
				}
				return *rec.Run.AgentSnapshot
			}
			e.waitFile(args)
			time.Sleep(150 * time.Millisecond) // 重试都跑完
			got, _ := os.ReadFile(args)
			if want := res.Run.ID + "\n--profile\n" + tc.profile; !strings.HasPrefix(string(got), want) {
				t.Fatalf("inspect argv %q, want run id and the executor's args %q", got, want)
			}
			ref := why.RefOf(domain.Run{ID: res.Run.ID, AgentSnapshot: ptr(snap())})
			if ref.Model != tc.model || ref.ModelFrom != tc.from {
				t.Fatalf("model %q from %q, want %q from %q", ref.Model, ref.ModelFrom, tc.model, tc.from)
			}
			if tc.model != "" && (ref.Thinking != "high" || ref.ThinkingFrom != domain.FromReported) {
				t.Fatalf("thinking %q from %q", ref.Thinking, ref.ThinkingFrom)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
