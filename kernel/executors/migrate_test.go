package executors

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func withModel(d Declaration) Declaration {
	d.Overrides = map[string]Override{"model": {Label: Label{"模型", "Model"}, Args: []string{"--model", "{model}"}, Choices: []string{"m1"}, Role: RoleModel}}
	return d
}

func (e *env) plan(t *testing.T, id command.Identity, in migrateIn) Migration {
	t.Helper()
	var m Migration
	if err := json.Unmarshal(e.must(t, id, "executor.migrate_preview", in).Value, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// 声明接管（§6.17）：确认 to 时被 from 占着的 id 暂不登记；停用 from 后迁移，条目除 harness 外逐字段不变；
// 反向再跑一次迁回，往返后与原条目一致。
func TestMigrateKeepsEntriesAndRoundTrips(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	build := Executor{ID: "acme.build", Kind: KindExternalCLI, Scenarios: []string{"code"}, Host: "work-host", Label: "Build", Handle: json.RawMessage(`{"profile":"p1"}`)}
	e.must(t, owner, "executor.register", withModel(decl("old", build, chat)))
	e.must(t, owner, "executor.override", map[string]any{"id": "acme.build", "values": map[string]string{"model": "m1"}})
	before := e.list(t)

	// 新声明列出同 id（显示名与句柄不同）：提交与确认都不因被 old 占着而失败，这两个 id 暂不登记。
	nb := build
	nb.Label, nb.Handle = "New build", json.RawMessage(`{"pane":"x"}`)
	e.must(t, worker, "executor.declare", decl("new", nb, chat))
	var res confirmed
	_ = json.Unmarshal(e.must(t, owner, "executor.confirm", ref{"new", 1}).Value, &res)
	if !slices.Equal(res.Held, []string{"acme.build", "acme.chat"}) {
		t.Fatalf("held %+v", res)
	}
	if !reflect.DeepEqual(e.list(t), before) {
		t.Fatalf("confirming new must not touch old's entries: %+v", e.list(t))
	}

	// old 仍生效：整体拒绝，什么都不改。
	in := migrateIn{From: "old", To: "new"}
	if m := e.plan(t, owner, in); !slices.Equal(m.Blockers, []string{BlockFromActive}) || len(m.Executors) != 2 {
		t.Fatalf("plan %+v", m)
	}
	if _, err := e.do(owner, "executor.migrate", in); exit(err) != domain.ExitConflict || !strings.Contains(err.Error(), BlockFromActive) {
		t.Fatalf("migrate while old is active: %v", err)
	}

	e.must(t, owner, "executor.disable", harnessIn{"old"})
	if m := e.plan(t, owner, in); len(m.blocked()) != 0 {
		t.Fatalf("plan %+v", m)
	}
	e.must(t, owner, "executor.migrate", in)
	after := e.list(t)
	for i := range after {
		if after[i].Harness != "new" {
			t.Fatalf("not migrated: %+v", after[i])
		}
		moved := after[i]
		moved.Harness = "old"
		if !reflect.DeepEqual(moved, before[i]) {
			t.Fatalf("entry changed beyond harness:\n%+v\n%+v", after[i], before[i])
		}
	}
	// 项目名单按 id，迁移后照旧允许。
	if b, _ := json.Marshal(e.must(t, owner, "executor.list", map[string]string{"project": "restricted"}).Value); !strings.Contains(string(b), `"id":"acme.build"`) ||
		!strings.Contains(string(b), `"allowed":true`) {
		t.Fatalf("list %s", b)
	}
	if n := strings.Count(strings.Join(e.eventTypes(t), ","), EvMigrated); n != 2 {
		t.Fatalf("want one %s per executor, got %d", EvMigrated, n)
	}

	// 迁回：条件对称（new 停用、old 重新确认生效）。old 重新确认时这两个 id 被 new 占着，同样暂不登记。
	e.must(t, owner, "executor.disable", harnessIn{"new"})
	e.must(t, owner, "executor.enable", harnessIn{"old"})
	_ = json.Unmarshal(e.must(t, owner, "executor.confirm", ref{"old", 1}).Value, &res)
	if len(res.Held) != 2 {
		t.Fatalf("held on reconfirm %+v", res)
	}
	e.must(t, owner, "executor.migrate", migrateIn{From: "new", To: "old"})
	if got := e.list(t); !reflect.DeepEqual(got, before) {
		t.Fatalf("round trip differs:\n%+v\n%+v", got, before)
	}
}

// 前置条件逐条：任一不满足时整体拒绝，预览列出原因。
func TestMigrateBlockers(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	observer := e.bearer(t, auth.Spec{Kind: auth.Observer})
	delegate := e.bearer(t, auth.Spec{Kind: auth.Delegate})
	far := Executor{ID: "acme.far", Kind: KindRemoteAgent, Host: "h1"}
	e.must(t, owner, "executor.register", decl("old", build, chat, far))
	e.must(t, owner, "executor.disable", harnessIn{"old"})
	e.must(t, owner, "executor.register", decl("other", Executor{ID: "o.1", Kind: KindHuman}))

	in := migrateIn{From: "old", To: "new"}
	if m := e.plan(t, observer, in); !slices.Equal(m.Blockers, []string{BlockToMissing}) || len(m.Executors) != 3 {
		t.Fatalf("observer preview, to missing: %+v", m)
	}
	e.must(t, worker, "executor.declare", decl("new", build, Executor{ID: "acme.far", Kind: KindRemoteAgent, Host: "h2"}))
	if m := e.plan(t, owner, in); !slices.Equal(m.Blockers, []string{BlockToNotActive}) {
		t.Fatalf("to pending: %+v", m)
	}
	e.must(t, owner, "executor.confirm", ref{"new", 1})

	// 排队中的运行挡住它的执行者。
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: "itm_1", TimeoutSec: 60,
			AgentSnapshot: &domain.AgentSnapshot{AgentID: "old", Executor: "acme.build"}}, Spec: proc.Spec{Command: []string{"acme"}}}, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	in.Executors = []string{"acme.build", "acme.chat", "acme.far", "o.1", "ghost"}
	m := e.plan(t, owner, in)
	got := map[string][]string{}
	for _, r := range m.Executors {
		got[r.ID] = r.Blockers
	}
	want := map[string][]string{
		"acme.build": {BlockRunInFlight}, "acme.chat": {BlockNotInTo}, "acme.far": {BlockKindHost},
		"o.1": {BlockNotFrom, BlockNotInTo}, "ghost": {BlockNotFound},
	}
	if len(m.Blockers) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("blockers %+v %v", m.Blockers, got)
	}
	before := e.list(t)
	if _, err := e.do(owner, "executor.migrate", in); exit(err) != domain.ExitConflict {
		t.Fatalf("blocked migrate: %v", err)
	}
	if _, err := e.do(delegate, "executor.migrate", in); exit(err) != domain.ExitTierClosed {
		t.Fatalf("delegate without the agents group: %v", err)
	}
	if _, err := e.do(owner, "executor.migrate", migrateIn{From: "old", To: "old"}); exit(err) != domain.ExitUsage {
		t.Fatalf("same declaration: %v", err)
	}
	if !reflect.DeepEqual(e.list(t), before) {
		t.Fatal("a refused migration must change nothing")
	}
}
