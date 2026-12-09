package background

import (
	"encoding/json"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Register 登记本模块的命令：run.stop、run.steer、run.reattach。
func Register(x *command.Executor) error {
	if err := x.Register(stopSpec()); err != nil {
		return err
	}
	if err := x.Register(steerSpec()); err != nil {
		return err
	}
	return x.Register(reattachSpec())
}

type stopIn struct {
	Run string `json:"run"`
}

// StopResult 是 run.stop 的结果。Already 为真表示这次运行已经停过（或正在停），命令没有再记一条。
type StopResult struct {
	Run     string `json:"run"`
	Item    string `json:"item"`
	Already bool   `json:"already,omitempty"`
}

// stopSpec 是 run.stop（POST /runs/{id}/stop、apa run stop）：中途停下一次 Agent 后台运行（§13.6）。
// 命令只判权限并在运行的目标事项上记一条 run.stopped（谁停的、何时、停之前的状态），不改事项。
// 结束进程、调声明的取消命令与落账由外呼调用器做（proc.Dispatcher.Stop），调用方在命令提交后调用；同一运行只记一次。
func stopSpec() command.Spec {
	parse := func(tx *store.Tx, in json.RawMessage) (stopIn, proc.Record, error) {
		var v stopIn
		if err := json.Unmarshal(in, &v); err != nil || v.Run == "" {
			return v, proc.Record{}, domain.NewError(domain.CodeInvalidRequest, "run is required", "send the run id")
		}
		rec, err := proc.Get(tx, v.Run)
		if err != nil {
			return v, rec, err
		}
		if c := rec.Run.Category; c != domain.RunBackground && c != domain.RunTask {
			return v, rec, domain.NewError(domain.CodeInvalidRequest, "only Agent background runs can be stopped", "pick a background or task run")
		}
		return v, rec, nil
	}
	return command.Spec{Name: "run.stop", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/running", KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			_, rec, err := parse(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			it, err := items.Get(tx, rec.Run.Target)
			if err != nil {
				return authz.Object{}, err
			}
			return authz.Object{ID: it.ID, Assignee: it.Assignee, Kind: string(it.Kind), Project: it.Project}, nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, rec, err := parse(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			out := StopResult{Run: v.Run, Item: rec.Run.Target}
			stopped, err := Stopped(c.Tx, rec.Run.Target, v.Run)
			if err != nil {
				return nil, err
			}
			switch {
			case stopped || rec.Run.State == domain.RunStopped:
				out.Already = true
				return out, nil
			case rec.Run.State.Terminal():
				return nil, domain.NewError(domain.CodeConflict, "run already ended as "+string(rec.Run.State), "nothing to stop")
			}
			b, _ := json.Marshal(map[string]any{"run_id": v.Run, "category": rec.Run.Category, "from": rec.Run.State})
			_, err = c.Emit(domain.Event{Type: domain.EvRunStopped, Object: rec.Run.Target, Reason: "stop run " + v.Run, Payload: b})
			return out, err
		}}
}

// Stopped 报告 item 上是否已经记过停下 run 的 run.stopped。
func Stopped(tx *store.Tx, item, run string) (bool, error) {
	es, err := eventlog.Query(tx, eventlog.Filter{Object: item, Type: domain.EvRunStopped, Run: run}, 0, 1)
	return len(es) > 0, err
}
