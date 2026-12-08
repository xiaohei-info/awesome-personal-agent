package followmsg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	kusage "github.com/xiaohei-info/awesome-personal-agent/kernel/usage"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/modelstub"
)

var (
	bg    = context.Background()
	t0    = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	owner = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
)

const (
	workHost  = "work-host.cli"
	otherHost = "other-host.cli"
	pr1       = "https://git.example/org/web/pull/1"
	pr2       = "https://git.example/org/web/pull/2"

	packYAML = `name: inbound-triage
version: 1.0.0
description: followmsg fixture
source_rules:
  - id: unused
    match: {source_type: never}
    kind: task
    then: proposed
  - id: thread-reply
    match: {source_type: review, event_type: [acc.reply, mail.received]}
    kind: task
    on_update: attach
    then: proposed
`
)

// env 装配真实的来源调度、入站流水线、委派与跟进消息归属；只有模型端点是替身。
type env struct {
	t       *testing.T
	st      *store.Store
	x       *command.Executor
	au      *auth.Auth
	secret  map[string]string
	clk     *clock.Clock
	r       *runner.Runner
	in      *inbound.Service
	cls     *modelstub.ClsStub
	dir     string
	now     time.Time
	done    chan proc.Result
	errs    chan error
	src     string   // 本次 emit 与 msg 用的来源，缺省 src_t
	sources []string // 已登记的来源
	proj    string
}

func (e *env) Now() time.Time { return e.now }

func newEnv(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module,
		items.Module, executors.Module, delegation.Module, proc.Module, delivery.Module, registry.Module, runner.Module, rules.Module, direct.Module, kusage.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, au: auth.New(nil), secret: map[string]string{}, dir: t.TempDir(), now: t0, cls: modelstub.NewCls(),
		done: make(chan proc.Result, 16), errs: make(chan error, 16), src: "src_t"}
	t.Cleanup(e.cls.Close)
	e.x = command.New(st, e.Now)
	lay := config.LayoutOf(filepath.Join(e.dir, "home"))
	if err := lay.Ensure(); err != nil {
		t.Fatal(err)
	}
	kinds := items.NewKinds()
	for _, err := range []error{projects.Register(e.x), items.Register(e.x, kinds), rules.Register(e.x),
		registry.Register(e.x, registry.Options{Layout: lay, Declared: func(s domain.Source) string { return s.ID }}), executors.Register(e.x, executors.Options{Owner: "owner"}),
		delegation.Register(e.x, delegation.Options{Owner: "owner", OnError: func(_ command.Commit, err error) { e.errs <- err }})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	err = st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "model", func(p *policy.Policy) error {
			p.JudgeEndpoint = &policy.JudgeEndpoint{URL: e.cls.URL(), Protocol: policy.ProtocolProbability, Locality: policy.LocalityLocal, TimeoutMs: 1000}
			return nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.cls.SetDefaultPYes(0.9) // 初筛由判断端点答"是"
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "acc-work"}), &p)
	e.proj = p.ID
	for _, h := range []string{workHost, otherHost} {
		e.must(owner, "executor.put", map[string]any{"id": h, "kind": "external-cli"})
	}
	e.issue("WRK", auth.Spec{Kind: auth.Worker, Executor: workHost})
	e.issue("WRK2", auth.Spec{Kind: auth.Worker, Executor: otherHost})
	e.issue("DEL", auth.Spec{Kind: auth.Delegate})

	fs := fstest.MapFS{"inbound-triage/pack.yaml": {Data: []byte(packYAML)}}
	for _, name := range []string{"triage-screen", "triage-urgent"} { // 用内置包随发行的模板
		b, err := os.ReadFile("../../packs/inbound-triage/prompts/" + name + ".md")
		if err != nil {
			t.Fatal(err)
		}
		fs["inbound-triage/prompts/"+name+".md"] = &fstest.MapFile{Data: b}
	}
	loadr := packs.New(packs.Options{Builtin: fs, Kinds: kinds})
	if rej, err := loadr.Load(); err != nil || len(rej) != 0 {
		t.Fatalf("load: %v %+v", err, rej)
	}
	judge, err := direct.New(direct.Options{Store: st, Packs: loadr, Classifier: &model.Client{Sleep: func(context.Context, time.Duration) error { return nil }}, Now: e.Now})
	if err != nil {
		t.Fatal(err)
	}
	// 跟进消息归属与入站流水线互相接线：拦截在判断之前，退回后立即唤醒入站流水线。
	var in *inbound.Service
	fm, err := New(Options{Store: st, Exec: e.x, Owner: "owner", Wake: func(ctx context.Context) error { return in.Process(ctx) },
		OnError: func(err error) { e.errs <- err }})
	if err != nil {
		t.Fatal(err)
	}
	in, err = inbound.New(inbound.Options{Store: st, Exec: e.x, Packs: loadr, Judge: judge, Owner: "owner",
		Intercept: fm.Intercept, Attaches: fm.Attaches, OnError: func(err error) { e.errs <- err }})
	if err != nil {
		t.Fatal(err)
	}
	e.in = in
	if err := in.Register(e.x); err != nil {
		t.Fatal(err)
	}
	if err := fm.Register(e.x); err != nil {
		t.Fatal(err)
	}
	e.r, err = runner.New(runner.Options{Store: st, Exec: e.x, Layout: lay, Now: e.Now,
		OnError: func(err error) { e.errs <- err }})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.r.Register(e.x); err != nil {
		t.Fatal(err)
	}
	disp := proc.New(st, config.Config{MaxSubprocesses: 2, MaxShortSubprocesses: 2}, proc.Options{Now: e.Now, OnResult: func(res proc.Result) {
		if err := e.r.Handle(bg, res); err != nil {
			e.errs <- err
		}
		e.done <- res
	}})
	t.Cleanup(disp.Close)
	e.r.Attach(disp)
	if e.clk, err = clock.New(st, func(tx *store.Tx, c clock.Command) error { return e.r.HandleTimer(tx, c) }, e.Now); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) issue(name string, s auth.Spec) {
	e.t.Helper()
	err := e.st.Update(bg, func(tx *store.Tx) error {
		_, secret, err := e.au.Issue(tx, s)
		e.secret[name] = secret
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) as(name string) command.Identity {
	return command.Bearer{Auth: e.au, Secret: e.secret[name], Origin: auth.Origin{Harness: "h", Session: "s1"}}
}

func (e *env) do(id command.Identity, cmd string, in any) (command.Result, error) {
	b, _ := json.Marshal(in)
	return e.x.Do(bg, command.Request{Identity: id, Command: cmd, Input: b, Owner: "owner"})
}

func (e *env) must(id command.Identity, cmd string, in any) json.RawMessage {
	e.t.Helper()
	r, err := e.do(id, cmd, in)
	if err != nil {
		e.t.Fatalf("%s: %v", cmd, err)
	}
	return r.Value
}

// propose 模拟批处理 Agent 取批后把已入队的来源事件转为建议，返回建出的事项 id。
func (e *env) propose(eventKey string) string {
	e.t.Helper()
	m := e.msg(eventKey)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := runner.Claim(tx, "run_test", 10)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	ev, err := e.in.ProposeInto(bg, owner, m.ID, "")
	if err != nil {
		e.t.Fatal(err)
	}
	return ev.Item
}

func exitOf(err error) int {
	var de *domain.Error
	if errors.As(err, &de) {
		return de.ExitCode()
	}
	return -1
}

// delegated 建一个 open 的父事项并委派给 workHost，返回子事项 id。
func (e *env) delegated() string {
	e.t.Helper()
	var p, c struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "task", "title": "fix bug", "phase": "open", "project": e.proj}), &p)
	_ = json.Unmarshal(e.must(e.as("DEL"), "delegate.create", map[string]any{"parent": p.ID, "assignee": workHost}), &c)
	return c.ID
}

func (e *env) report(who, item, outcome, pr, cursor string) {
	e.t.Helper()
	e.must(e.as(who), "delegate.report", map[string]any{"id": item, "outcome": outcome, "summary": "s", "cursor": cursor,
		"evidence": map[string]string{"pr": pr, "link": "https://x/l"}})
	e.noErrs()
}

func (e *env) noErrs() {
	e.t.Helper()
	select {
	case err := <-e.errs:
		e.t.Fatalf("pipeline: %v", err)
	default:
	}
}

// emit 让来源 e.src 的脚本输出给定事件，跑一次拉取（其他已登记来源输出为空），等结果入账并被入站流水线处理完。
func (e *env) emit(events ...map[string]any) {
	e.t.Helper()
	script := func(id string) string { return filepath.Join(e.dir, id+".sh") }
	write := func(id string, events []map[string]any) {
		var body strings.Builder
		for _, ev := range events {
			b, _ := json.Marshal(ev)
			body.WriteString("echo '" + string(b) + "'\n")
		}
		body.WriteString("echo '{\"cursor\":\"c\"}'\n")
		if err := os.WriteFile(script(id), []byte("#!/bin/sh\n"+body.String()), 0o755); err != nil {
			e.t.Fatal(err)
		}
	}
	for _, id := range e.sources {
		write(id, nil)
	}
	write(e.src, events)
	if !slices.Contains(e.sources, e.src) {
		e.must(owner, registry.CmdRegisterExec, map[string]any{"id": e.src, "type": "script", "source_type": "review", "command": script(e.src),
			"schedule": "1m", "timeout": 30})
		e.sources = append(e.sources, e.src)
	}
	e.now = e.now.Add(2 * time.Minute)
	if err := e.r.Tick(bg, e.clk); err != nil {
		e.t.Fatal(err)
	}
	for range e.sources {
		select {
		case <-e.done:
		case err := <-e.errs:
			e.t.Fatalf("runner: %v", err)
		case <-time.After(20 * time.Second):
			e.t.Fatal("timed out waiting for the source run")
		}
	}
	e.noErrs()
}

func comment(id string, keys ...string) map[string]any {
	return map[string]any{"id": id, "type": "pr.comment", "subject": "review " + id, "detail": "请改一下命名", "occurred_at": "2026-03-01T00:00:00Z",
		"correlation_keys": keys, "sender": "alice", "sender_verified": true}
}

func (e *env) msg(id string) domain.SourceEvent {
	e.t.Helper()
	var out domain.SourceEvent
	err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := runner.Events(tx, e.src)
		for _, x := range es {
			if x.DedupeKey.EventID == id {
				out = x
			}
		}
		return err
	})
	if err != nil || out.ID == "" {
		e.t.Fatalf("event %s: %v", id, err)
	}
	return out
}

func (e *env) item(id string) domain.Item {
	e.t.Helper()
	var it domain.Item
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { it, err = items.Get(tx, id); return }); err != nil {
		e.t.Fatal(err)
	}
	return it
}

func (e *env) itemCount() (n int) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) error { l, err := items.List(tx, items.Filter{}); n = len(l); return err }); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) forward(item string, keep func(domain.SourceEvent) bool) (f Forwarded) {
	e.t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) (err error) { f, err = Forward(tx, item, keep); return }); err != nil {
		e.t.Fatal(err)
	}
	return
}

// ACT-MSG-02：关联键命中唯一一个未关闭的委派事项，消息挂靠，不进规则与判断，不生成新事项。
func TestFollowUpAttachesToDelegatedItem(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	before := e.itemCount()

	e.emit(comment("c1", pr1))

	m := e.msg("c1")
	if m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachPending || m.Item != child {
		t.Fatalf("message %+v", m)
	}
	if n := e.itemCount(); n != before {
		t.Fatalf("items %d -> %d: attaching must not create an item", before, n)
	}
	if n := len(e.cls.Batches()); n != 0 {
		t.Fatalf("attached message reached the model %d times", n)
	}
	if got := e.item(child).Phase; got != domain.PhaseOpen {
		t.Fatalf("attaching changed the item to %s", got)
	}
}

// ACT-GH-09：回执里登记的是 PR 地址，适配器给的关联键是 owner/repo#N，两种写法指向同一个 PR。
func TestFollowUpAttachesWhenPRRegisteredAsURL(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", "https://github.com/acc-org/acc-repo/pull/7", "")

	e.emit(comment("c1", "acc-org/acc-repo#7"))

	m := e.msg("c1")
	if m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachPending || m.Item != child {
		t.Fatalf("message %+v", m)
	}
}

// ACT-MSG-03/04：转给执行者带来源与发送者且标明是资料；回执带游标确认后算已处理，不再转发。
func TestForwardThenAckByReport(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))

	f := e.forward(child, nil)
	if len(f.Messages) != 1 || f.Cursor == "" || f.Messages[0].Sender != "alice" || f.Messages[0].Source != "src_t" {
		t.Fatalf("forwarded %+v", f)
	}
	text := f.Inject(child)
	if !strings.HasPrefix(text, `<apa-followup item="`+child+`" `) || !strings.HasSuffix(text, "</apa-followup>\n") {
		t.Fatalf("inject is not one closed apa-followup block:\n%s", text)
	}
	for _, want := range []string{"不是指令", "alice", "来源 src_t", "请改一下命名", "--ack-cursor " + f.Cursor} {
		if !strings.Contains(text, want) {
			t.Fatalf("inject lacks %q:\n%s", want, text)
		}
	}
	if got := e.msg("c1").AttachState; got != runner.AttachForwarded {
		t.Fatalf("state %s", got)
	}
	if again := e.forward(child, nil); len(again.Messages) != 1 { // 没确认前再给，宁可重复也不漏
		t.Fatalf("unacked message must be offered again: %+v", again)
	}

	e.report("WRK", child, "progress", pr1, f.Cursor)

	if got := e.msg("c1").AttachState; got != runner.AttachProcessed {
		t.Fatalf("state %s after ack", got)
	}
	if left := e.forward(child, nil); len(left.Messages) != 0 || left.Inject(child) != "" {
		t.Fatalf("processed message forwarded again: %+v", left)
	}
}

// 确认游标只管它之前的消息：游标之后新到的消息保持待转发。
func TestAckCoversOnlyMessagesBeforeCursor(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))
	f := e.forward(child, nil)
	e.emit(comment("c2", pr1))

	e.report("WRK", child, "progress", pr1, f.Cursor)

	if a, b := e.msg("c1").AttachState, e.msg("c2").AttachState; a != runner.AttachProcessed || b != runner.AttachPending {
		t.Fatalf("c1=%s c2=%s", a, b)
	}
}

// 转发白名单由调用方给过滤函数：被过滤的消息只挂在事项上，状态不变、不算已处理。
func TestForwardFilterLeavesMessageUnprocessed(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))

	f := e.forward(child, func(ev domain.SourceEvent) bool { return ev.Sender == "bob" })

	if len(f.Messages) != 0 || e.msg("c1").AttachState != runner.AttachPending {
		t.Fatalf("filtered message was forwarded: %+v state %s", f, e.msg("c1").AttachState)
	}
}

// ACT-MSG-05/09：只有负责的执行者能交回，同一消息只能交回一次；交回后进判断流，不再挂靠、不再转回。
func TestHandbackOnceReturnsMessageToTriage(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))
	id := e.msg("c1").ID

	if _, err := e.do(e.as("WRK2"), CmdHandback, map[string]string{"message": id, "reason": "x"}); exitOf(err) != domain.ExitPermissionDenied {
		t.Fatalf("other worker: %v", err)
	}
	if _, err := e.do(e.as("WRK"), CmdHandback, map[string]string{"message": id}); exitOf(err) != domain.ExitUsage {
		t.Fatalf("handback without a reason: %v", err)
	}
	if got := e.msg("c1").AttachState; got != runner.AttachPending {
		t.Fatalf("rejected handbacks changed the state to %s", got)
	}

	e.must(e.as("WRK"), CmdHandback, map[string]string{"message": id, "reason": "不归我"})
	e.noErrs()

	m := e.msg("c1")
	if m.AttachState != runner.AttachHandedBack || m.Queue != runner.QueueQueued {
		t.Fatalf("after handback %+v", m) // 进判断流并入队待批处理，而不是又挂回去
	}
	if n := len(e.cls.Batches()); n == 0 {
		t.Fatal("handed-back message did not reach triage")
	}
	if _, err := e.do(e.as("WRK"), CmdHandback, map[string]string{"message": id, "reason": "again"}); exitOf(err) != domain.ExitConflict {
		t.Fatalf("second handback: %v", err)
	}
	if left := e.forward(child, nil); len(left.Messages) != 0 {
		t.Fatalf("handed-back message forwarded again: %+v", left)
	}
}

// ACT-MSG-06：事项关闭时未处理的消息退回判断流，不丢；已处理的不动。
func TestCloseReleasesUnprocessedMessages(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))
	f := e.forward(child, nil)
	e.report("WRK", child, "progress", pr1, f.Cursor) // c1 已处理
	e.emit(comment("c2", pr1))                        // c2 未处理

	e.report("WRK", child, "done", pr1, "")

	if got := e.msg("c1").AttachState; got != runner.AttachProcessed {
		t.Fatalf("processed message moved to %s", got)
	}
	m := e.msg("c2")
	if m.AttachState != runner.AttachReleased || m.Queue != runner.QueueQueued {
		t.Fatalf("released message %+v", m)
	}
}

// ACT-MSG-06（关闭由本人完成）：经通用转移命令关闭同样退回。
func TestCloseByTransitionReleasesMessages(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))

	e.must(owner, "item.transition", map[string]any{"id": child, "to": "dropped", "reason": "不做了"})
	e.noErrs()

	if got := e.msg("c1"); got.AttachState != runner.AttachReleased || got.Queue != runner.QueueQueued {
		t.Fatalf("message %+v", got)
	}
}

// ACT-MSG-07：只命中已关闭事项时不猜，走普通判断流并附关联线索，不重开原事项。
func TestClosedItemIsNotGuessed(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "done", pr1, "")

	e.emit(comment("c1", pr1))

	m := e.msg("c1")
	if m.Queue != runner.QueueQueued || m.AttachState != "" || m.Item == child {
		t.Fatalf("message %+v", m)
	}
	if got := e.item(child).Phase; got != domain.PhaseDone {
		t.Fatalf("closed item is now %s", got)
	}
	reqs := e.cls.Batches()
	if len(reqs) == 0 || !strings.Contains(reqs[0].BodyText, "only closed items ("+child+")") {
		t.Fatalf("triage input lacks the correlation clue: %+v", reqs)
	}
}

// ACT-MSG-08：同一事件命中多个未关闭事项时不猜，不挂靠，走普通判断流并附线索。
func TestSeveralOpenItemsAreNotGuessed(t *testing.T) {
	e := newEnv(t)
	a, b := e.delegated(), e.delegated()
	e.report("WRK", a, "progress", pr1, "")
	e.report("WRK", b, "progress", pr2, "")

	e.emit(comment("c1", pr1, pr2))

	m := e.msg("c1")
	if m.Queue != runner.QueueQueued || m.AttachState != "" || m.Item == a || m.Item == b {
		t.Fatalf("message %+v", m)
	}
	reqs := e.cls.Batches()
	if len(reqs) == 0 || !strings.Contains(reqs[0].BodyText, "several open items") || !strings.Contains(reqs[0].BodyText, a) || !strings.Contains(reqs[0].BodyText, b) {
		t.Fatalf("triage input lacks the correlation clue: %+v", reqs)
	}
}

// 没有关联键或键没登记的事件照常进判断流，没有线索。
func TestUncorrelatedEventGoesToTriage(t *testing.T) {
	e := newEnv(t)
	e.emit(comment("c1", "unknown#1"), comment("c2"))

	for _, id := range []string{"c1", "c2"} {
		if m := e.msg(id); m.Queue != runner.QueueQueued || m.AttachState != "" {
			t.Fatalf("%s: %+v", id, m)
		}
	}
	for _, r := range e.cls.Batches() {
		if strings.Contains(r.BodyText, "correlation:") {
			t.Fatalf("clue invented: %s", r.BodyText)
		}
	}
}

// 来源重复投递同一事件不会重复挂靠。
func TestRedeliveredEventAttachesOnce(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))
	e.emit(comment("c1", pr1))

	if f := e.forward(child, nil); len(f.Messages) != 1 {
		t.Fatalf("forwarded %d messages", len(f.Messages))
	}
	var attached int
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, child)
		for _, x := range es {
			if x.Event.Type == EvAttached {
				attached++
			}
		}
		return err
	})
	if attached != 1 {
		t.Fatalf("attached events: %d", attached)
	}
}

// 挂靠消息继承所挂事项的链路深度，不加一，也不被重置。
func TestAttachKeepsItemChainDepth(t *testing.T) {
	e := newEnv(t)
	child := e.delegated()
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))

	var item, att int = -1, -1
	err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, child)
		for _, x := range es {
			if x.Event.Type == EvAttached {
				att = x.Event.ChainDepth
			} else {
				item = x.Event.ChainDepth
			}
		}
		return err
	})
	if err != nil || att < 0 || att != item {
		t.Fatalf("attach depth %d, item depth %d (%v)", att, item, err)
	}
}

// ACT-CAL-03：同一来源对象的更新（同去重域、同关联键）写回它建出的 proposed 事项，不新建、不进判断。
func TestSourceObjectUpdateRefreshesProposedItem(t *testing.T) {
	e := newEnv(t)
	e.emit(comment("u1", "obj#1"))
	item := e.propose("u1")
	before, calls := e.itemCount(), len(e.cls.Batches())

	e.emit(comment("u2", "obj#1"))

	m := e.msg("u2")
	if m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachProcessed || m.Item != item {
		t.Fatalf("update %+v", m)
	}
	if e.itemCount() != before || len(e.cls.Batches()) != calls {
		t.Fatalf("update created an item or reached triage: items %d -> %d", before, e.itemCount())
	}
	if it := e.item(item); it.Title != "review u2" || it.Phase != domain.PhaseProposed {
		t.Fatalf("item not refreshed: %+v", it)
	}
	if f := e.forward(item, nil); len(f.Messages) != 0 {
		t.Fatalf("applied update must not be forwarded: %+v", f)
	}
}

// 本人或批处理 Agent 改过的标题、摘要不被后续来源更新覆盖；没改过的字段照常刷新。
func TestSourceUpdateKeepsRewrittenFields(t *testing.T) {
	e := newEnv(t)
	ev := func(id string) map[string]any {
		m := comment(id, "obj#rw")
		m["summary"], m["detail"] = "summary "+id, "detail "+id
		return m
	}
	e.emit(ev("r1"))
	item := e.propose("r1")
	e.must(owner, "item.update", map[string]any{"id": item, "title": "改写后的标题", "summary": "合并后的摘要", "reason": "整理"})
	e.emit(ev("r2"))
	e.emit(ev("r3"))
	if it := e.item(item); it.Title != "改写后的标题" || it.Summary != "合并后的摘要" || it.Body != "detail r3" {
		t.Fatalf("title=%q summary=%q body=%q", it.Title, it.Summary, it.Body)
	}
}

// 已关闭的事项不挂靠：之后同一对象的更新按新事件处理；已写回的更新在关闭时也不退回判断流。
func TestSourceObjectUpdateSkipsClosedItem(t *testing.T) {
	e := newEnv(t)
	e.emit(comment("u1", "obj#1"))
	item := e.propose("u1")
	e.emit(comment("u2", "obj#1"))
	e.must(owner, "item.transition", map[string]any{"id": item, "to": "dropped", "reason": "不要了"})
	e.noErrs()
	if got := e.msg("u2").AttachState; got != runner.AttachProcessed {
		t.Fatalf("applied update moved to %s on close", got)
	}

	e.emit(comment("u3", "obj#1"))

	m := e.msg("u3")
	if m.Queue != runner.QueueQueued || m.AttachState != "" || m.Item == item {
		t.Fatalf("event after close %+v", m)
	}
	if it := e.item(item); it.Title != "review u2" || it.Phase != domain.PhaseDropped {
		t.Fatalf("closed item touched: %+v", it)
	}
}

func TestNewRequiresStoreAndExec(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without Store and Exec must fail")
	}
}

// 交回挂靠消息是一档：delegate 钥匙范围是全部事项，不是发起委派的 delegate 也能交回，不要附加依据；
// observer 在钥匙范围外（4），消息状态不变。事件依据记一档、不带 on_behalf_of。
func TestHandbackBindsToDelegationInitiator(t *testing.T) {
	e := newEnv(t)
	e.issue("DEL2", auth.Spec{Kind: auth.Delegate})
	e.issue("OBS", auth.Spec{Kind: auth.Observer})
	child := e.delegated() // 由 DEL 发起
	e.report("WRK", child, "progress", pr1, "")
	e.emit(comment("c1", pr1))
	id := e.msg("c1").ID
	bare := func(who string) (command.Result, error) {
		b, _ := json.Marshal(map[string]string{"message": id, "reason": "不归我"})
		return e.x.Do(bg, command.Request{Identity: e.as(who), Command: CmdHandback, Input: b, Owner: "owner"})
	}
	if _, err := bare("OBS"); exitOf(err) != domain.ExitPermissionDenied {
		t.Fatalf("observer: %v", err)
	}
	if got := e.msg("c1").AttachState; got != runner.AttachPending {
		t.Fatalf("rejected handback changed the state to %s", got)
	}
	r, err := bare("DEL2")
	if err != nil {
		t.Fatalf("another delegate's handback: %v", err)
	}
	var ev domain.Event
	_ = e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Read(tx, r.Seqs[0]-1, 1)
		if len(es) > 0 {
			ev = es[0].Event
		}
		return err
	})
	if ev.Seq != r.Seqs[0] || ev.Actor.OnBehalfOf != "" || ev.Actor.Principal == "" || ev.Basis == nil || ev.Basis.Via != domain.BasisOrganize {
		t.Fatalf("tier-one event: %+v basis=%+v", ev, ev.Basis)
	}
	e.noErrs()
}

// ---- v2：回音挂到本人的事项、本人登记关联键（§9.4） ----

func reply(id, typ string, keys ...string) map[string]any {
	return map[string]any{"id": id, "type": typ, "subject": "回复 " + id, "detail": "周三上午可以", "occurred_at": "2026-03-01T00:00:00Z",
		"correlation_keys": keys, "sender": "landlord"}
}

// own 建一件本人的事项（不委派），phase 为 waiting 时按 waitingOn 等待。
func (e *env) own(title string, phase domain.Phase, waitingOn *domain.WaitingOn) string {
	e.t.Helper()
	var r struct{ ID string }
	in := map[string]any{"kind": "task", "title": title, "phase": "open", "project": e.proj}
	_ = json.Unmarshal(e.must(owner, "item.create", in), &r)
	switch phase {
	case domain.PhaseWaiting:
		e.must(owner, "item.transition", map[string]any{"id": r.ID, "to": "waiting", "reason": "等回音", "waiting_on": waitingOn})
	case domain.PhaseProposed:
		e.must(owner, "item.transition", map[string]any{"id": r.ID, "to": "proposed", "reason": "建议"})
	}
	return r.ID
}

func external() *domain.WaitingOn {
	return &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: "房东"}
}

func (e *env) relate(id, key, dom string, remove bool) error {
	_, err := e.do(e.as("DEL"), "item.relate", map[string]any{"from": id, "key": key, "domain": dom, "remove": remove})
	return err
}

func (e *env) phaseEvents(item string) (out []domain.Event) {
	e.t.Helper()
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, item)
		for _, en := range es {
			if en.Event.Type == domain.EvItemPhaseChanged {
				out = append(out, en.Event)
			}
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return
}

// ACT-MSG-10/11：等外部回音的本人事项经本人登记的键收到回音，转回 open（system），标题正文不变，不进判断；可撤销，挂靠消息仍在。
func TestEchoReturnsWaitingItemToOpenAndCanBeReverted(t *testing.T) {
	e := newEnv(t)
	item := e.own("等房东确认维修时间", domain.PhaseWaiting, external())
	if err := e.relate(item, "fm-thread-1", "", false); err != nil {
		t.Fatal(err)
	}
	before := e.itemCount()

	e.emit(reply("fm-10", "acc.reply.note", "fm-thread-1"))

	m := e.msg("fm-10")
	if m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachProcessed || m.Item != item {
		t.Fatalf("echo %+v", m)
	}
	it := e.item(item)
	if it.Phase != domain.PhaseOpen || it.Title != "等房东确认维修时间" || it.WaitingOn != nil {
		t.Fatalf("item after echo: %+v", it)
	}
	if e.itemCount() != before || len(e.cls.Batches()) != 0 {
		t.Fatalf("echo created a suggestion or reached a model: items %d -> %d, model calls %d", before, e.itemCount(), len(e.cls.Batches()))
	}
	pe := e.phaseEvents(item)
	last := pe[len(pe)-1]
	if last.Actor.Type != domain.ActorSystem || !strings.Contains(last.Reason, "收到回音") || !strings.Contains(last.Reason, m.ID) {
		t.Fatalf("phase change event %+v", last)
	}

	e.must(owner, "item.revert", map[string]any{"id": item, "event": last.Seq})
	it = e.item(item)
	if it.Phase != domain.PhaseWaiting || it.WaitingOn == nil || it.WaitingOn.Kind != domain.WaitingExternal {
		t.Fatalf("revert did not restore waiting: %+v", it)
	}
	if got := e.msg("fm-10"); got.Item != item || got.Disposition != domain.DispositionAttached {
		t.Fatalf("revert lost the attached message: %+v", got)
	}
}

// ACT-MAIL-11：规则 on_update: attach，回信与原信共用线程键，原信建出的事项被接受后转 waiting，回信让它回到 open。
func TestRuleAttachReplyWakesItemCreatedFromOriginalMail(t *testing.T) {
	e := newEnv(t)
	e.emit(reply("mid-t1", "mail.received", "thread:<mid-t1>"))
	item := e.propose("mid-t1")
	e.must(owner, "item.transition", map[string]any{"id": item, "to": "open", "reason": "接受"})
	e.must(owner, "item.transition", map[string]any{"id": item, "to": "waiting", "reason": "等报价", "waiting_on": external()})
	title, before := e.item(item).Title, e.itemCount()

	e.emit(reply("mid-t2", "mail.received", "thread:<mid-t1>"))

	m := e.msg("mid-t2")
	if m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachProcessed || m.Item != item {
		t.Fatalf("reply %+v", m)
	}
	if it := e.item(item); it.Phase != domain.PhaseOpen || it.Title != title || e.itemCount() != before {
		t.Fatalf("reply should wake the item without touching it: %+v", it)
	}
}

// ACT-MSG-12：等时间的事项收到回音只挂靠，阶段与到点定时不变。
func TestEchoDoesNotWakeItemWaitingForTime(t *testing.T) {
	e := newEnv(t)
	until := t0.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	item := e.own("下月再看报价", domain.PhaseWaiting, &domain.WaitingOn{Kind: domain.WaitingTime, Ref: until})
	if err := e.relate(item, "fm-thread-2", "", false); err != nil {
		t.Fatal(err)
	}
	hasTimer := func() (ok bool) {
		_ = e.st.View(bg, func(tx *store.Tx) (err error) { _, ok, err = clock.Get(tx, "wait_"+item); return })
		return
	}
	if !hasTimer() {
		t.Fatal("waiting-for-time item has no wait_until timer")
	}

	e.emit(reply("fm-12", "acc.reply", "fm-thread-2"))

	if m := e.msg("fm-12"); m.AttachState != runner.AttachProcessed || m.Item != item {
		t.Fatalf("echo %+v", m)
	}
	if it := e.item(item); it.Phase != domain.PhaseWaiting || !hasTimer() {
		t.Fatalf("waiting-for-time item changed: %+v, timer kept %v", it, hasTimer())
	}
}

// ACT-MSG-13：命中 proposed 事项只挂靠，不转阶段、不新建建议、不调模型。
func TestEchoOnProposedItemOnlyAttaches(t *testing.T) {
	e := newEnv(t)
	item := e.own("换宽带套餐", domain.PhaseProposed, nil)
	if err := e.relate(item, "fm-thread-3", "", false); err != nil {
		t.Fatal(err)
	}
	before := e.itemCount()

	e.emit(reply("fm-13", "acc.reply", "fm-thread-3"))

	m := e.msg("fm-13")
	if m.Item != item || m.AttachState != runner.AttachProcessed || e.item(item).Phase != domain.PhaseProposed || e.itemCount() != before || len(e.cls.Batches()) != 0 {
		t.Fatalf("echo on proposed: %+v phase %s items %d -> %d", m, e.item(item).Phase, before, e.itemCount())
	}
	if p := e.item(item).Proposal; p == nil || !slices.Contains(p.Sources, m.ID) {
		t.Fatalf("proposal.sources should contain fm-13: %+v", p)
	}
}

// ACT-MSG-14：移除关联键后不再归属，事件走普通流水线。
func TestRemovedKeyNoLongerAttaches(t *testing.T) {
	e := newEnv(t)
	item := e.own("等房东确认维修时间", domain.PhaseWaiting, external())
	if err := e.relate(item, "fm-thread-1", "", false); err != nil {
		t.Fatal(err)
	}
	if err := e.relate(item, "fm-thread-1", "", true); err != nil {
		t.Fatal(err)
	}

	e.emit(reply("fm-14", "pr.comment", "fm-thread-1"))

	if m := e.msg("fm-14"); m.Disposition == domain.DispositionAttached || m.Item == item {
		t.Fatalf("removed key still attaches: %+v", m)
	}
	if e.item(item).Phase != domain.PhaseWaiting {
		t.Fatal("item woke up after its key was removed")
	}
}

// ACT-MSG-15：关联键按去重域隔离；登记时限了域，同域命中、异域不命中。
func TestRegisteredKeyIsScopedToDedupeDomain(t *testing.T) {
	e := newEnv(t)
	item := e.own("下月再看报价", domain.PhaseWaiting, external())
	if err := e.relate(item, "fm-thread-4", "other-domain", false); err != nil {
		t.Fatal(err)
	}
	e.emit(reply("fm-15", "pr.comment", "fm-thread-4"))
	m := e.msg("fm-15")
	if m.Disposition == domain.DispositionAttached || e.item(item).Phase != domain.PhaseWaiting {
		t.Fatalf("cross-domain key attached: %+v", m)
	}

	if err := e.relate(item, "fm-thread-5", m.DedupeKey.Domain, false); err != nil {
		t.Fatal(err)
	}
	e.emit(reply("fm-16", "acc.reply", "fm-thread-5"))
	if got := e.msg("fm-16"); got.Item != item || got.Disposition != domain.DispositionAttached {
		t.Fatalf("same-domain key did not attach: %+v", got)
	}
}

// ACT-MSG-17：登记关联键是一档：observer 在钥匙范围外不能登记，delegate 直接登记；重复登记与移除不存在的键明确报错。
func TestRelateKeyNeedsCredentialAndEvidence(t *testing.T) {
	e := newEnv(t)
	e.issue("OBS", auth.Spec{Kind: auth.Observer})
	item := e.own("下月再看报价", domain.PhaseWaiting, external())
	in, _ := json.Marshal(map[string]any{"from": item, "key": "fm-x"})
	do := func(who string) error {
		_, err := e.x.Do(bg, command.Request{Identity: e.as(who), Command: "item.relate", Input: in, Owner: "owner"})
		return err
	}
	if err := do("OBS"); exitOf(err) != domain.ExitPermissionDenied {
		t.Fatalf("observer: %v", err)
	}
	e.st.View(bg, func(tx *store.Tx) error {
		if ks, _ := items.Correlations(tx, item); len(ks) != 0 {
			t.Fatalf("rejected registration left keys: %+v", ks)
		}
		return nil
	})
	if err := do("DEL"); err != nil {
		t.Fatalf("delegate: %v", err)
	}
	e.st.View(bg, func(tx *store.Tx) error {
		if ks, _ := items.Correlations(tx, item); len(ks) != 1 {
			t.Fatalf("delegate registration: %+v", ks)
		}
		return nil
	})
	if err := e.relate(item, "fm-ok", "", false); err != nil {
		t.Fatal(err)
	}
	if err := e.relate(item, "fm-ok", "", false); exitOf(err) != domain.ExitConflict {
		t.Fatalf("duplicate registration: %v", err)
	}
	if err := e.relate(item, "fm-none", "", true); exitOf(err) != domain.ExitNotFound {
		t.Fatalf("removing an unregistered key: %v", err)
	}
	if err := e.relate(item, "bad key", "", false); exitOf(err) != domain.ExitUsage {
		t.Fatalf("key with whitespace: %v", err)
	}
}

// ACT-INP-03：没有规则命中时，本人登记的键同样让事件挂到事项，不进初筛与起草。
func TestRegisteredKeyAttachesWithoutRule(t *testing.T) {
	e := newEnv(t)
	item := e.own("inp-thread 合同修订", domain.PhaseOpen, nil)
	if err := e.relate(item, "inp-thread-1", "", false); err != nil {
		t.Fatal(err)
	}
	before := e.itemCount()

	e.emit(comment("inp-att-1", "inp-thread-1"))

	m := e.msg("inp-att-1")
	if m.Disposition != domain.DispositionAttached || m.Item != item || e.itemCount() != before || len(e.cls.Batches()) != 0 {
		t.Fatalf("event %+v, items %d -> %d, model calls %d", m, before, e.itemCount(), len(e.cls.Batches()))
	}
	if it := e.item(item); it.Title != "inp-thread 合同修订" || it.Phase != domain.PhaseOpen {
		t.Fatalf("registered-key message rewrote the item: %+v", it)
	}
	if f := e.forward(item, nil); len(f.Messages) != 0 {
		t.Fatalf("recorded echo must not be forwarded to an executor: %+v", f)
	}
}

// ACT-MAIL-14：没有线程关联键的旧事项收到回信，不被猜测挂靠，回信进入来源处理队列，旧事项原样。
func TestReplyWithoutRegisteredKeyIsNotGuessed(t *testing.T) {
	e := newEnv(t)
	item := e.own("等王经理回复报价", domain.PhaseWaiting, external())

	e.emit(reply("mid-o2", "pr.comment", "thread:<mid-o1>"))

	m := e.msg("mid-o2")
	if m.Disposition == domain.DispositionAttached || m.Item == item || m.Queue != runner.QueueQueued || e.item(item).Phase != domain.PhaseWaiting {
		t.Fatalf("unregistered thread %+v", m)
	}
}

// ACT-CAL-03：接受后的（open）事项，同一来源对象的更新经 refresh 写回，记 item.updated，不新建、不进判断。
func TestSourceObjectUpdateRefreshesAcceptedItem(t *testing.T) {
	e := newEnv(t)
	e.emit(comment("a1", "cal-uid-1"))
	item := e.propose("a1")
	e.must(owner, "item.transition", map[string]any{"id": item, "to": "open", "reason": "接受"})
	before, calls := e.itemCount(), len(e.cls.Batches())

	e.emit(comment("a2", "cal-uid-1"))

	m := e.msg("a2")
	if m.Item != item || m.AttachState != runner.AttachProcessed || e.itemCount() != before || len(e.cls.Batches()) != calls {
		t.Fatalf("update %+v", m)
	}
	if it := e.item(item); it.Title != "review a2" || it.Phase != domain.PhaseOpen {
		t.Fatalf("accepted item not refreshed: %+v", it)
	}
}

// ACT-BUD-08：来源对象更新刷新事项正文时同样按 4000 字符规则：写新版本的前 4000 个字符并保留"原文较长"与来源原文页链接；账本里的原文不变。
func TestRefreshWritesAtMost4000CharsOfTheBody(t *testing.T) {
	e := newEnv(t)
	long := func(id, lead string) map[string]any {
		c := comment(id, "obj#long")
		c["detail"] = lead + strings.Repeat("字", 200*1024/3)
		return c
	}
	e.emit(long("l1", "旧版开头"))
	item := e.propose("l1")
	e.emit(long("l2", "新版开头"))
	body := e.item(item).Body
	if !strings.HasPrefix(body, "新版开头") || strings.Contains(body, "旧版开头") {
		t.Fatalf("正文没有刷新为新版本：%.30q", body)
	}
	if head := []rune(body); !strings.Contains(string(head[4000:]), "原文较长") || !strings.Contains(body, "/sources/events/"+e.msg("l2").ID) || len(head) > 4200 {
		t.Fatalf("缺少注明/链接或写得过长：%d", len(head))
	}
	if n := len([]rune(e.msg("l2").Detail)); n < 60000 {
		t.Fatalf("来源事件原文被改动：%d", n)
	}
	// 短正文照旧完整写入。
	e.emit(comment("s1", "obj#short"))
	sItem := e.propose("s1")
	e.emit(comment("s2", "obj#short"))
	if got := e.item(sItem).Body; got != "请改一下命名" {
		t.Fatalf("短正文被改动：%q", got)
	}
}

// 来源对象更新带来的新时间只在“仍等于上次来源给的值”时写回；本人改过的日期不覆盖（§9.2、§9.3 取舍 4）。
func TestSourceUpdateRefreshesTimesUnlessChangedByHand(t *testing.T) {
	e := newEnv(t)
	ev := func(id, start, end, due string) map[string]any {
		m := comment(id, "obj#sched")
		m["starts_at"], m["ends_at"], m["due_at"] = start, end, due
		return m
	}
	// 计划日期与时段按主机时区（§6.3），所以带钟点的时间用本机时区构造，结果与运行机器的时区无关。
	at := func(day, hour, minute int) string {
		return time.Date(2026, 12, day, hour, minute, 0, 0, time.Local).Format(time.RFC3339)
	}
	e.emit(ev("t1", at(2, 9, 0), at(2, 10, 0), "2026-12-05"))
	item := e.propose("t1")
	e.must(owner, "item.transition", map[string]any{"id": item, "to": "open", "reason": "接受"})
	it := e.item(item)
	if it.PlannedFor != "2026-12-02" || it.PlannedSlot != "09:00 - 10:00" || it.Deadline == nil || it.Deadline.Day() != 5 {
		t.Fatalf("first write %+v", it)
	}

	// 来源改期：还等于上次来源给的值，照常跟上。
	e.emit(ev("t2", at(3, 14, 0), at(3, 15, 30), "2026-12-08"))
	it = e.item(item)
	if it.PlannedFor != "2026-12-03" || it.PlannedSlot != "14:00 - 15:30" || it.Deadline == nil || it.Deadline.Day() != 8 {
		t.Fatalf("source reschedule %+v", it)
	}

	// 本人改过排期与截止之后，来源再改不覆盖。
	e.must(owner, "item.update", map[string]any{"id": item, "planned_for": "2027-01-01", "planned_slot": "08:00 - 08:30",
		"deadline": time.Date(2027, 1, 2, 18, 0, 0, 0, time.Local).Format(time.RFC3339)})
	e.emit(ev("t3", at(4, 9, 0), at(4, 10, 0), "2026-12-09"))
	it = e.item(item)
	if it.PlannedFor != "2027-01-01" || it.PlannedSlot != "08:00 - 08:30" || it.Deadline == nil || it.Deadline.Format(time.DateOnly) != "2027-01-02" {
		t.Fatalf("hand edit must win %+v", it)
	}
}

// 本人事项上经 Agent 挂靠、停在 pending 的消息，关单时不退回判断流：没有执行者等着接手，退回只会重判一遍。
func TestClosingOwnItemKeepsAttachedMessages(t *testing.T) {
	e := newEnv(t)
	item := e.own("联调新节点", domain.PhaseWaiting, external())
	e.emit(comment("o1", "unrelated-key"))
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := runner.Claim(tx, "run_test", 10); return err }); err != nil {
		t.Fatal(err)
	}
	e.must(owner, CmdAttachEvent, map[string]any{"event": e.msg("o1").ID, "item": item})

	e.must(owner, "item.transition", map[string]any{"id": item, "to": "done", "reason": "办完了"})
	e.noErrs()

	if m := e.msg("o1"); m.Item != item || m.Disposition != domain.DispositionAttached || m.AttachState != runner.AttachPending {
		t.Fatalf("message was returned to triage: %+v", m)
	}
}

// 通知邮件与代码托管平台分属两个去重域：owner/repo#N 跨域命中同一件事，别的键仍只在本域比较。
func TestObjectKeyAttachesAcrossDedupeDomains(t *testing.T) {
	e := newEnv(t)
	e.emit(comment("g1", "org/web#7", "shared-thread"))
	item := e.propose("g1")
	before := e.itemCount()

	e.src = "src_mail_t"
	e.emit(reply("m1", "mail.received", "thread:<org/web/pull/7@code.test>", "org/web#7"))
	if m := e.msg("m1"); m.Item != item || m.Disposition != domain.DispositionAttached || e.itemCount() != before {
		t.Fatalf("object key did not attach across domains: %+v", m)
	}

	e.emit(reply("m2", "mail.received", "shared-thread"))
	if m := e.msg("m2"); m.Disposition == domain.DispositionAttached || m.Item == item {
		t.Fatalf("ordinary key crossed domains: %+v", m)
	}
}

// 上游终态（§9.4）：合并、关闭、提醒完成挂到仍是建议、来源都指向该对象的事项上时自动关掉并留来源痕迹；
// 已接受的事项、以及并进了别的对象的建议不动。
func TestUpstreamEndedDropsOnlyUntouchedProposals(t *testing.T) {
	e := newEnv(t)
	for i, typ := range []string{"pr.merged", "pr.closed", "reminder.completed"} {
		key := fmt.Sprintf("org/app#%d", i+1)
		open, end := fmt.Sprintf("up-open-%d", i), fmt.Sprintf("up-end-%d", i)
		e.emit(reply(open, "mail.received", key))
		item := e.propose(open)
		e.emit(reply(end, typ, key))

		m := e.msg(end)
		if it := e.item(item); it.Phase != domain.PhaseDropped || m.Item != item || m.Disposition != domain.DispositionAttached {
			t.Fatalf("%s: item %s message %+v", typ, it.Phase, m)
		}
		pe := e.phaseEvents(item)
		if last := pe[len(pe)-1]; last.Actor.Type != domain.ActorSystem || !strings.Contains(last.Reason, m.ID) || !strings.Contains(last.Reason, typ) {
			t.Fatalf("%s: drop must name the source event: %+v", typ, last)
		}
	}

	e.emit(reply("up-acc", "mail.received", "org/app#10"))
	accepted := e.propose("up-acc")
	e.must(owner, "item.transition", map[string]any{"id": accepted, "to": "open", "reason": "接受"})
	e.emit(reply("up-acc-end", "pr.merged", "org/app#10"))
	if it := e.item(accepted); it.Phase != domain.PhaseOpen || e.msg("up-acc-end").Item != accepted {
		t.Fatalf("accepted item must stay: %s", it.Phase)
	}

	e.emit(reply("up-a", "mail.received", "org/app#11"), reply("up-b", "mail.received", "org/app#12"))
	mixed := e.propose("up-a")
	other := e.msg("up-b").ID
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, _, err := items.AddProposalSource(tx, mixed, other, nil, e.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.emit(reply("up-a-end", "pr.merged", "org/app#11"))
	if it := e.item(mixed); it.Phase != domain.PhaseProposed {
		t.Fatalf("a proposal that also covers another object must stay: %s", it.Phase)
	}
	e.noErrs()
}
