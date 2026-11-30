package delegation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 对账（§6.17）的测试夹具：harness "h" 有确认过的声明，带核对命令（gone 4、unreachable 75）；核对的结果由 answer 给出。
type recon struct {
	*env
	r      *Reconciler
	now    time.Time
	answer int
	calls  [][]string
}

func reconSetup(t *testing.T, withCheck bool) *recon {
	t.Helper()
	e := setup(t)
	h := map[string]any{"command": []string{"h-run", "{prompt}"}, "session": map[string]any{"extract": "$.id"},
		"access": map[string]any{"read": []string{}}, "exit_codes": map[string]any{"gone": []int{4}, "unreachable": []int{75}}}
	if withCheck {
		h["check"] = map[string]any{"command": []string{"h-check", "{handle}", "{session_id}"}}
	}
	e.must(t, owner, "executor.register", map[string]any{"harness": "h", "headless": h})
	rc := &recon{env: e, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	rc.r = &Reconciler{Store: e.st, Every: 5 * time.Minute, Now: func() time.Time { return rc.now },
		Probe: func(_ context.Context, argv []string) (int, error) {
			rc.calls = append(rc.calls, argv)
			return rc.answer, nil
		}}
	return rc
}

// dispatch 记一条宿主自己派出、未挂事项的派活（插件捕获的形状）。
func (rc *recon) dispatch(t *testing.T, session string, handle map[string]any) Dispatch {
	t.Helper()
	in := map[string]any{"assignee": workHost, "session": session}
	if handle != nil {
		in["handle"] = handle
	}
	var d Dispatch
	_ = json.Unmarshal(rc.must(t, rc.as("DEL"), "delegate.dispatch", in).Value, &d)
	return d
}

func (rc *recon) round(t *testing.T, after time.Duration) {
	t.Helper()
	rc.now = rc.now.Add(after)
	if err := rc.r.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
}

func (rc *recon) state(t *testing.T, id string) Dispatch {
	t.Helper()
	var d Dispatch
	if err := rc.st.View(bg, func(tx *store.Tx) (err error) { d, err = GetDispatch(tx, id); return }); err != nil {
		t.Fatal(err)
	}
	return d
}

func (rc *recon) lastReason(t *testing.T) string {
	t.Helper()
	var es []eventlog.Entry
	_ = rc.st.View(bg, func(tx *store.Tx) (err error) {
		es, err = eventlog.Query(tx, eventlog.Filter{Types: []string{EvDispatchUpdated}}, 0, 100)
		return
	})
	if len(es) == 0 {
		return ""
	}
	return es[len(es)-1].Event.Reason
}

// 结束事件丢失：执行者在对方那边已结束，没有任何回执或 wait 被捕获；对账按句柄核对，对方说还在跑就留着，说已结束就收尾。
func TestReconcileEndsAHarnessDispatchWhoseEndWasMissed(t *testing.T) {
	rc := reconSetup(t, true)
	d := rc.dispatch(t, "agt_1", map[string]any{"mech": "remote", "host": "mini", "agent_id": "agt_1"})

	rc.round(t, time.Minute)
	if len(rc.calls) != 1 || rc.calls[0][0] != "h-check" || rc.calls[0][1] != string(d.Handle) || rc.calls[0][2] != "agt_1" {
		t.Fatalf("the check gets the stored handle and session as arguments: %q", rc.calls)
	}
	if rc.state(t, d.ID).State != DispatchRunning {
		t.Fatal("exit 0 means still running")
	}
	rc.round(t, time.Minute)
	if len(rc.calls) != 1 {
		t.Fatalf("checked again before the interval: %d calls", len(rc.calls))
	}
	rc.answer = 4
	rc.round(t, 5*time.Minute)
	if got := rc.state(t, d.ID); got.State != DispatchEnded || got.EndedAt == nil || rc.lastReason(t) != ReasonCheckGone {
		t.Fatalf("gone ends the record with its reason: %+v %q", got, rc.lastReason(t))
	}
}

// 执行者的守护进程重启：重启期间连不上（unreachable）不收尾；重启后会话已关闭（gone）收尾；一直连不上过了统一时限转 lost。
func TestReconcileAcrossADaemonRestart(t *testing.T) {
	rc := reconSetup(t, true)
	d := rc.dispatch(t, "agt_1", map[string]any{"mech": "remote", "agent_id": "agt_1"})
	stuck := rc.dispatch(t, "agt_2", map[string]any{"mech": "remote", "agent_id": "agt_2"})

	rc.answer = 75
	rc.round(t, time.Minute)
	if rc.state(t, d.ID).State != DispatchRunning || rc.state(t, stuck.ID).State != DispatchRunning {
		t.Fatal("unreachable within the time limit leaves the records running")
	}
	rc.answer = 4
	rc.r.Probe = func(_ context.Context, argv []string) (int, error) {
		if argv[2] == "agt_2" {
			return 75, nil
		}
		return rc.answer, nil
	}
	rc.round(t, 5*time.Minute)
	if rc.state(t, d.ID).State != DispatchEnded {
		t.Fatal("after the restart the closed session ends its record")
	}
	rc.round(t, 4*time.Hour) // 默认统一时限 4 小时（策略 background_run_timeout_sec）
	if got := rc.state(t, stuck.ID); got.State != DispatchLost || got.Resumable || rc.lastReason(t) != ReasonUnconfirmed {
		t.Fatalf("never confirmed within the limit: lost, %+v %q", got, rc.lastReason(t))
	}
}

// 没有句柄的旧记录（或宿主没声明核对命令）：不核对，开始后超过统一时限仍在跑的转 lost；还在时限内的不动。
func TestReconcileLosesRecordsWithoutAHandleAfterTheLimit(t *testing.T) {
	rc := reconSetup(t, false)
	old := rc.dispatch(t, "", nil)
	rc.round(t, 3*time.Hour)
	if rc.state(t, old.ID).State != DispatchRunning {
		t.Fatal("within the limit it stays")
	}
	young := Dispatch{ID: "dsp_young", Executor: workHost, Harness: "h", Session: "agt_9", State: DispatchRunning, StartedAt: rc.now}
	if err := rc.st.Update(bg, func(tx *store.Tx) error { return putDispatch(tx, young) }); err != nil {
		t.Fatal(err)
	}
	rc.round(t, 90*time.Minute)
	if len(rc.calls) != 0 {
		t.Fatalf("no check command declared, nothing probed: %q", rc.calls)
	}
	if rc.state(t, old.ID).State != DispatchLost || rc.state(t, young.ID).State != DispatchRunning {
		t.Fatalf("old %s, young %s", rc.state(t, old.ID).State, rc.state(t, young.ID).State)
	}
}

// APA 拉起的运行已终结、委派记录的收尾却没做（收尾前进程退出）：过了留给正常收尾的时间后由对账转 ended。
func TestReconcileEndsAnAPARunWhoseSettleWasMissed(t *testing.T) {
	rc := reconSetup(t, false)
	parent := rc.parent(t, rc.project(t, "p", []string{workHost}))
	child := rc.delegate(t, rc.as("DEL"), parent, workHost)
	var d Dispatch
	if err := rc.st.Update(bg, func(tx *store.Tx) error {
		run, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: child, TimeoutSec: 60}, External: true}, rc.now)
		if err != nil {
			return err
		}
		if err := proc.Settle(tx, run.ID, domain.RunSucceeded, nil, "", rc.now); err != nil {
			return err
		}
		d = Dispatch{ID: "dsp_a", Item: child, Executor: workHost, Harness: "h", State: DispatchRunning, StartedAt: rc.now, Run: run.ID}
		return putDispatch(tx, d)
	}); err != nil {
		t.Fatal(err)
	}
	rc.round(t, time.Minute)
	if rc.state(t, d.ID).State != DispatchRunning {
		t.Fatal("the normal settle still has time")
	}
	rc.round(t, 10*time.Minute)
	if rc.state(t, d.ID).State != DispatchEnded || rc.lastReason(t) != ReasonRunFinished {
		t.Fatalf("run finished, record ends: %+v %q", rc.state(t, d.ID), rc.lastReason(t))
	}
}
