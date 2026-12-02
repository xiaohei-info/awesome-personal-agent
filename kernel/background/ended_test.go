package background

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// startHanging 让 px 执行者一直跑，委派一个子事项并等它的运行真正跑起来，返回子事项与运行 id。
func (e *env) startHanging(parent, title string) (child, run string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "px.sh"), []byte("sleep 30\n"), 0o700); err != nil {
		e.t.Fatal(err)
	}
	var out struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.quick", "title": title, "start": true}).Value, &out)
	deadline := time.Now().Add(10 * time.Second)
	for run == "" && time.Now().Before(deadline) {
		if r, ok := e.runOn(out.ID); ok && r.Run.State == domain.RunRunning && r.PGID > 0 {
			run = r.Run.ID
		}
		time.Sleep(20 * time.Millisecond)
	}
	if run == "" {
		e.t.Fatal("the run never started")
	}
	return out.ID, run
}

func (e *env) runOn(target string) (proc.Record, bool) {
	for _, r := range e.runList() {
		if r.Run.Target == target {
			return r, true
		}
	}
	return proc.Record{}, false
}

func (e *env) stopsOn(item string) []domain.Event {
	e.t.Helper()
	var out []domain.Event
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Object: item, Type: domain.EvRunStopped}, 0, 100)
		for _, en := range es {
			out = append(out, en.Event)
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// 事项结束即停运行（§13.6）：所属事项被放弃时，子事项上在跑的运行被停下、排队的被取消，各在自己的事项经过里留一条
// run.stopped（谁结束的、哪个事项、什么阶段）；子事项阶段不变。
func TestEndingAnItemStopsRunsUnderIt(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareStartable()
	parent := e.newItem("ship it", nil, nil)
	e.open(parent)
	running, run := e.startHanging(parent, "first")

	e.gate.paused.Store(true) // 第二个留在排队
	var queued struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.far", "title": "second", "start": true}).Value, &queued)
	q, ok := e.runOn(queued.ID)
	if !ok || q.Run.State != domain.RunQueued {
		t.Fatalf("second run should be queued: %+v", q.Run)
	}
	kidBefore := e.item(running)

	e.must(owner, "item.transition", map[string]any{"id": parent, "to": domain.PhaseDropped, "reason": "redone elsewhere"})
	got := map[string]domain.RunState{}
	for range 2 {
		r := e.waitResult()
		got[r.Run.ID] = r.Run.State
	}
	if got[run] != domain.RunStopped || got[q.Run.ID] != domain.RunStopped {
		t.Fatalf("both runs under the dropped item are stopped: %v", got)
	}
	for child, r := range map[string]string{running: run, queued.ID: q.Run.ID} {
		es := e.stopsOn(child)
		if len(es) != 1 {
			t.Fatalf("one run.stopped on %s, got %d", child, len(es))
		}
		var pl map[string]string
		_ = json.Unmarshal(es[0].Payload, &pl)
		if pl["run_id"] != r || pl["cause"] != CauseItemEnded || pl["item"] != parent || pl["phase"] != string(domain.PhaseDropped) ||
			es[0].Actor.Principal != "owner" {
			t.Fatalf("the record says who ended which item: %s by %+v", es[0].Payload, es[0].Actor)
		}
	}
	if c := e.item(running); c.Phase != kidBefore.Phase {
		t.Fatalf("the child keeps its phase: %s -> %s", kidBefore.Phase, c.Phase)
	}
	// 已终态的事项再收到命令不再记。
	e.must(owner, "item.update", map[string]any{"id": parent, "title": "ship it later"})
	if n := len(e.stopsOn(running)); n != 1 {
		t.Fatalf("no second record: %d", n)
	}
}

// 让事项结束的那次运行（回执 done 的运行者）不停：它正在收尾。
func TestTheRunThatEndsItsItemIsNotStopped(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareStartable()
	parent := e.newItem("ship it", nil, nil)
	e.open(parent)
	child, run := e.startHanging(parent, "first")

	a := system
	a.OnBehalfOf, a.Run = "owner", run
	runner := command.Trusted{Actor: a, Level: authz.LevelDelegate, Unattended: true, Runs: []domain.Run{{ID: run}}} // 运行所属 Agent 的钥匙
	e.must(runner, "delegate.report", map[string]any{"id": child, "outcome": "done", "summary": "did it"})
	if c := e.item(child); c.Phase != domain.PhaseDone {
		t.Fatalf("child should be done: %s", c.Phase)
	}
	if r, _ := e.runOn(child); r.Run.State != domain.RunRunning || len(e.stopsOn(child)) != 0 {
		t.Fatalf("the reporting run keeps running: %s, %d stops", r.Run.State, len(e.stopsOn(child)))
	}
	if _, err := e.disp.Stop(bg, run, "test cleanup"); err != nil {
		t.Fatal(err)
	}
	e.waitResult()
}

// 事项已结束（§13.6）：讨论里 @ 执行者被拒绝（不建子事项、不拉起运行，类别码 item_phase），只发言照常。
func TestMentionOnAnEndedItemWakesNoOne(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareStartable()
	parent := e.newItem("ship it", nil, nil)
	e.open(parent)
	e.must(owner, "item.transition", map[string]any{"id": parent, "to": domain.PhaseDone, "reason": "shipped"})
	_, err := e.mention(owner, map[string]any{"id": parent, "text": "one more thing", "mentions": []string{"px.quick"}})
	if err == nil || !strings.Contains(err.Error(), delegation.BlockItemPhase) {
		t.Fatalf("mentioning an executor on an ended item is refused: %v", err)
	}
	if n := len(e.runList()); n != 0 {
		t.Fatalf("no run after the refused mention: %d", n)
	}
	e.must(owner, "item.progress", map[string]any{"id": parent, "text": "a note is fine"})
}
