package inbound

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// chatWindow 落一条按会话聚合的聊天事件（不带关联键，会话名在 subject）。disposition 为 reminded 时记一条 Agent 写的处置理由。
func chatWindow(t *testing.T, e *env, id, subject, level string, at time.Time, reminded string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		disp, queue := "pending", ""
		if reminded != "" {
			disp, queue = "reminded", runner.QueueDone
		}
		if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition, queue_state) VALUES ('src_chat', ?, ?, 'src_chat', 'r', 'chat.window', ?, 'n new messages', 'SECRET-CHAT-TEXT', '', ?, '[]', ?, 0, ?, ?, ?)`,
			id, id, subject, at.UnixNano(), subject, at.UnixNano(), disp, queue); err != nil {
			return err
		}
		if reminded != "" {
			_, err := eventlog.Append(tx, domain.Event{Type: EvDisposed, Object: id, Reason: reminded, At: at, Payload: []byte(`{"disposition":"reminded"}`),
				Actor: domain.Actor{Type: domain.ActorAgent, Principal: "run:run_old", Via: domain.ViaCLI}})
			return err
		}
		return runner.Enqueue(tx, id, level)
	}); err != nil {
		t.Fatal(err)
	}
}

// 同一会话分几批进来（§9.3）：第三批到达时，前面只口头提醒过的两批作为前文交给 Agent，同会话还在排队的一批并进本批，
// 别的会话不受影响；Agent 能把整段对话一并升为建议，也能把只提醒过的一批挂到已有事项。
func TestBatchCarriesSameConversation(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, nil, "", "")
	fm, err := followmsg.New(followmsg.Options{Store: e.st, Exec: e.x, Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fm.Register(e.x); err != nil {
		t.Fatal(err)
	}
	e.must(registry.CmdRegisterExec, map[string]any{"id": "src_chat", "type": "script", "source_type": "chat", "command": "/bin/true", "schedule": "1m", "timeout": 30})
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{UrgentImmediate: true, MaxBatch: 1, ThreadWindowMinutes: 240})

	chatWindow(t, e, "ev_old", "Alice", "", e.now.Add(-5*time.Hour), "outside the window") // 超出回看时长
	chatWindow(t, e, "ev_1", "Alice", "", e.now.Add(-2*time.Hour), "asked who builds the installer")
	chatWindow(t, e, "ev_2", "Alice", "", e.now.Add(-90*time.Minute), "asked for the download link")
	chatWindow(t, e, "ev_q", "Alice", runner.LevelNormal, e.now.Add(-time.Hour), "")
	chatWindow(t, e, "ev_bob", "Bob", runner.LevelNormal, e.now.Add(-time.Hour), "")
	chatWindow(t, e, "ev_3", "Alice", runner.LevelUrgent, e.now, "")
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	run := latestBatchRun(t, e)
	raw, err := os.ReadFile(filepath.Join(runsDir, run.Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(raw)
	for _, want := range []string{"id=ev_3", "id=ev_q", "更早一批 id=ev_1", "asked who builds the installer", "更早一批 id=ev_2", "asked for the download link", "本批里的 ev_q"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt misses %q:\n%s", want, prompt)
		}
	}
	for _, absent := range []string{"ev_old", "ev_bob", "SECRET-CHAT-TEXT"} {
		if strings.Contains(prompt, absent) {
			t.Fatalf("prompt must not carry %q:\n%s", absent, prompt)
		}
	}
	state := func(id string) (ev domain.SourceEvent) {
		_ = e.st.View(bg, func(tx *store.Tx) (err error) { ev, err = runner.Event(tx, id); return })
		return
	}
	if ev := state("ev_q"); ev.Queue != runner.QueueRunning {
		t.Fatalf("a queued batch of the same conversation must join this run: %+v", ev)
	}
	if ev := state("ev_bob"); ev.Queue != runner.QueueQueued {
		t.Fatalf("another conversation must stay queued: %+v", ev)
	}

	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "run:" + run.Run.ID, Via: domain.ViaCLI}, Level: authz.LevelDelegate, Unattended: true}
	p, err := e.svc.ProposeInto(bg, agent, "ev_3", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ev_q", "ev_1"} {
		if ev, err := e.svc.ProposeInto(bg, agent, id, p.Item); err != nil || ev.Item != p.Item {
			t.Fatalf("merge %s into the proposal: %+v %v", id, ev, err)
		}
	}
	// 只口头提醒过的一批也能挂到已有事项。
	var open string
	if err := e.st.View(bg, func(tx *store.Tx) error {
		l, err := items.List(tx, items.Filter{})
		if len(l) > 0 {
			open = l[0].ID
		}
		return err
	}); err != nil || open == "" {
		t.Fatalf("no item: %v", err)
	}
	e.must(followmsg.CmdAttachEvent, map[string]any{"event": "ev_2", "item": open})
	if ev := state("ev_2"); ev.Disposition != domain.DispositionAttached {
		t.Fatalf("a mentioned batch must be attachable: %+v", ev)
	}
}

// Agent 忽略或只口头提醒来源事件必须写自己的理由，理由原样落账；本人不写理由时仍用默认句子。
func TestAgentSettleNeedsOwnReason(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, nil, "", "")
	registerBatchAgent(t, e, policy.SourcePipeline{UrgentImmediate: true})
	for _, id := range []string{"ev_a", "ev_b", "ev_c"} {
		chatWindow(t, e, id, "chat "+id, runner.LevelUrgent, e.now, "")
	}
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "run:r", Via: domain.ViaCLI}, Level: authz.LevelDelegate, Unattended: true}
	for _, cmd := range []string{CmdIgnoreUnjudged, CmdRemind} {
		if _, err := e.do(agent, cmd, "", map[string]any{"event": "ev_a"}); err == nil || !strings.Contains(err.Error(), "reason is required") {
			t.Fatalf("%s without a reason must be refused for an agent: %v", cmd, err)
		}
	}
	if _, err := e.do(agent, CmdIgnoreUnjudged, "", map[string]any{"event": "ev_a", "reason": "a sticker, nothing to do"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(owner, CmdIgnoreUnjudged, "", map[string]any{"event": "ev_b"}); err != nil {
		t.Fatal(err)
	}
	reason := func(id string) (r string) {
		_ = e.st.View(bg, func(tx *store.Tx) (err error) { r, err = lastDisposedReason(tx, id); return })
		return
	}
	if r := reason("ev_a"); r != "a sticker, nothing to do" {
		t.Fatalf("agent reason: %q", r)
	}
	if r := reason("ev_b"); r != "ignored by the owner from the source page" {
		t.Fatalf("owner default reason: %q", r)
	}
}
