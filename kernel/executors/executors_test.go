package executors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var bg = context.Background()

// 选人只选执行者：事项 > 安排 > 规则 > 分工（主会话取主执行者）；所有运行同一套拼装（Build）。
func TestPickResolveAndBuildOneChain(t *testing.T) {
	e := setup(t)
	d := decl("host", Executor{ID: "host.a", Kind: KindExternalCLI, Handle: json.RawMessage(`{"profile":"p1"}`)},
		Executor{ID: "host.far", Kind: KindRemoteAgent, Host: "elsewhere"})
	d.MainSession = &MainSession{Args: []string{"--main"}}
	d.ExecutorArgs = map[string][]string{"profile": {"--profile", "{profile}"}}
	d.Overrides = map[string]Override{"model": {Label: Label{"模型", "Model"}, Args: []string{"--model", "{model}"}, Choices: []string{"m1", "m2"}, Role: RoleModel},
		"think": {Label: Label{"思考", "Thinking"}, Args: []string{"--t", "{think}"}, Choices: []string{"hi"}, Role: RoleThinking}}
	d.Headless.NoPersona, d.Headless.Effort = []string{"--bare"}, []string{"--effort", "{effort}"}
	d.Headless.Command = append(d.Headless.Command, "--rid", "{run_id}")
	e.must(t, owner, "executor.register", d)
	e.must(t, owner, "executor.override", map[string]any{"id": "host.a", "values": map[string]string{"model": "m1"}})

	pol := policy.Default()
	pol.DefaultExecutor, pol.MainExecutor = "host.a", "host.far"
	pol.RuleExecutor = map[string]string{"r": "host.far"}
	pol.AgentCards = map[string]policy.Card{"host": {Tool: "edit"}}
	for _, c := range []struct {
		sel        Selection
		id, source string
	}{
		{Selection{}, "host.a", SourceDefault}, {Selection{Runner: RunnerMainSession}, "host.far", SourceMain},
		{Selection{Rule: "r"}, "host.far", SourceRule}, {Selection{Rule: "r", Schedule: "x"}, "x", SourceSchedule},
		{Selection{Schedule: "x", Item: "y"}, "y", SourceItem},
	} {
		if id, source := Pick(pol, c.sel); id != c.id || source != c.source {
			t.Fatalf("%+v: got %s %s", c.sel, id, source)
		}
	}
	// 来源批处理：没选来源处理线时取日常执行者，选了取它；事项、规则不参与（与 inbound 拉起同一取值）。
	if id, source := Pick(pol, Selection{Runner: RunnerSourceBatch, Rule: "r"}); id != "host.a" || source != SourceDefault {
		t.Fatalf("source batch default: %s %s", id, source)
	}
	pp := pol
	pp.SourcePipeline.Executor = "host.far"
	if id, source := Pick(pp, Selection{Runner: RunnerSourceBatch, Item: "y"}); id != "host.far" || source != SourcePipeline {
		t.Fatalf("source batch pipeline: %s %s", id, source)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		resolve := func(w Want) Target {
			w.Host = "apa-host"
			got, err := Resolve(tx, pol, w)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		// 不在本机的执行者只用于能跨机的运行（委派、定时任务的任务型），其余运行给出原因，不悄悄剔除。
		if r := resolve(Want{Executor: "host.far", Runner: RunnerTask}).Reason; r == "" {
			t.Fatal("remote executor must not run a run that cannot cross hosts")
		}
		if r := resolve(Want{Executor: "host.far", Runner: RunnerTask, CrossHost: true}).Reason; r != "" {
			t.Fatal(r)
		}
		if r := resolve(Want{Executor: "nobody", Runner: RunnerTask}).Reason; r == "" {
			t.Fatal("unknown executor must not resolve")
		}
		tg := resolve(Want{Executor: "host.a", Source: SourceDefault, Runner: RunnerMainSession})
		if tg.Reason != "" || tg.Key != "host" || tg.Access != "edit" || tg.Program() != "host" {
			t.Fatalf("%+v", tg)
		}
		build := func(pol policy.Policy, s Spec) Built {
			b, err := tg.Build(pol, s)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		b := build(pol, Spec{RunID: "run_1", RunDir: "/runs/run_1", Prompt: "P"})
		want := []string{"acme", "run", "P", "--dir", "/runs/run_1", "--rid", "run_1", "--profile", "p1", "--model", "m1", "--bare", "--effort", "medium", "--main", "--rw"}
		if !slices.Equal(b.Command, want) || b.Snapshot.ConfiguredModel != "m1" || b.Snapshot.Executor != "host.a" || b.Snapshot.AgentID != "host" ||
			b.Snapshot.ModelFrom != FromExecutor || b.Snapshot.ConfiguredThinking != "medium" || b.Snapshot.ThinkingFrom != FromSettings {
			t.Fatalf("command %v snapshot %+v", b.Command, b.Snapshot)
		}
		// 单次覆盖先于执行者默认；执行者有生效的思考档覆盖时不再追加设置里的思考强度；本人开了人格就不加 no_persona。
		pol.BackgroundPersona = true
		b = build(pol, Spec{RunID: "run_2", Once: map[string]string{"model": "m2", "think": "hi"}})
		if !slices.Contains(b.Command, "m2") || slices.Contains(b.Command, "--effort") || slices.Contains(b.Command, "--bare") || b.Snapshot.ConfiguredThinking != "hi" ||
			b.Snapshot.ModelFrom != FromOnce || b.Snapshot.ThinkingFrom != FromOnce {
			t.Fatalf("overrides: %v", b.Command)
		}
		if _, err := tg.Build(pol, Spec{Once: map[string]string{"model": "m9"}}); err == nil {
			t.Fatal("a value outside choices must be refused")
		}
		// 续接接着原会话。
		b = build(pol, Spec{RunID: "run_3", Resume: "s1"})
		if !b.Resumed || b.SessionID != "s1" || !slices.Contains(b.Command, "s1") {
			t.Fatalf("resume: %+v", b)
		}
		pol.AgentCards = nil // 默认卡只读，声明有这一档
		if r := resolve(Want{Executor: "host.a", Runner: RunnerTask}); r.Reason != "" || r.Access != "read" {
			t.Fatalf("%+v", r)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// 能拉起的声明没列执行者时，确认后有一个与声明同名的执行者，选得到它。
func TestDeclarationWithoutExecutorsGetsOne(t *testing.T) {
	e := setup(t)
	e.must(t, owner, "executor.register", decl("solo"))
	if es := e.list(t); len(es) != 1 || es[0].ID != "solo" || es[0].Harness != "solo" {
		t.Fatalf("%+v", es)
	}
}

var owner = command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}

type env struct {
	st *store.Store
	x  *command.Executor
	au *auth.Auth
}

func setup(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, proc.Module, Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{st: st, au: auth.New(nil), x: command.New(st, nil)}
	projects := map[string]domain.Project{
		"restricted": {ID: "restricted", AllowedExecutors: []string{"acme.build"}},
		"open":       {ID: "open"},
		"selfonly":   {ID: "selfonly", AllowedExecutors: []string{}},
	}
	err = Register(e.x, Options{Owner: "me", Project: func(_ *store.Tx, id string) (domain.Project, error) {
		p, ok := projects[id]
		if !ok {
			return domain.Project{}, domain.NewError(domain.CodeNotFound, "project not found", "list projects")
		}
		return p, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) bearer(t *testing.T, s auth.Spec) command.Bearer {
	t.Helper()
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) (err error) { _, secret, err = e.au.Issue(tx, s); return }); err != nil {
		t.Fatal(err)
	}
	return command.Bearer{Auth: e.au, Secret: secret, Origin: auth.Origin{Session: "s1"}}
}

func (e *env) do(id command.Identity, cmd string, in any) (command.Result, error) {
	b, _ := json.Marshal(in)
	if s, ok := in.(string); ok {
		b = []byte(s)
	}
	return e.x.Do(bg, command.Request{Identity: id, Command: cmd, Input: b})
}

func (e *env) must(t *testing.T, id command.Identity, cmd string, in any) command.Result {
	t.Helper()
	r, err := e.do(id, cmd, in)
	if err != nil {
		t.Fatalf("%s: %v", cmd, err)
	}
	return r
}

func exit(err error) int {
	var de *domain.Error
	if errors.As(err, &de) {
		return de.ExitCode()
	}
	return -1
}

func (e *env) list(t *testing.T) []Entry {
	t.Helper()
	var es []Entry
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { es, err = List(tx); return }); err != nil {
		t.Fatal(err)
	}
	return es
}

func (e *env) headless(t *testing.T, harness string) (Headless, bool) {
	t.Helper()
	var h Headless
	var ok bool
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { h, ok, err = ActiveHeadless(tx, harness); return }); err != nil {
		t.Fatal(err)
	}
	return h, ok
}

func (e *env) eventTypes(t *testing.T) []string {
	t.Helper()
	var out []string
	if err := e.st.View(bg, func(tx *store.Tx) error {
		es, err := eventlog.Read(tx, 0, 1000)
		for _, en := range es {
			out = append(out, en.Event.Type)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func decl(harness string, execs ...Executor) Declaration {
	return Declaration{
		Harness: harness,
		Headless: &Headless{
			Command: []string{"acme", "run", "{prompt}", "--dir", "{run_dir}"},
			Session: Session{Extract: "$.session_id"},
			Resume:  []string{"--resume", "{session_id}"},
			Access:  map[string][]string{"read": {"--ro"}, "edit": {"--rw"}},
		},
		Executors: execs,
	}
}

var (
	build = Executor{ID: "acme.build", Kind: KindExternalCLI, Scenarios: []string{"code"}, Host: "work-host"}
	chat  = Executor{ID: "acme.chat", Kind: KindNativeSubagent}
)

// flow-command-registration: 插件提交的声明和执行者先进入待确认，确认前不生效；本人确认后才进入清单。
func TestDeclaredStaysPendingUntilOwnerConfirms(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker, Label: "plugin"})

	res := e.must(t, worker, "executor.declare", decl("acme", build, chat))
	if got := string(res.Value); got != `{"harness":"acme","rev":1}` {
		t.Fatalf("declare result %s", got)
	}
	if len(e.list(t)) != 0 {
		t.Fatalf("pending executors must not be in the list: %+v", e.list(t))
	}
	if _, ok := e.headless(t, "acme"); ok {
		t.Fatal("pending headless declaration must not take effect")
	}
	var pend struct{ Declarations []Record }
	_ = json.Unmarshal(e.must(t, worker, "executor.pending", "").Value, &pend)
	if len(pend.Declarations) != 1 || pend.Declarations[0].State != StatePending || len(pend.Declarations[0].Declaration.Executors) != 2 {
		t.Fatalf("pending view %+v", pend)
	}

	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	got := e.list(t)
	if len(got) != 2 || got[0].ID != "acme.build" || got[0].Host != "work-host" || got[0].Scenarios[0] != "code" || got[1].ID != "acme.chat" {
		t.Fatalf("list after confirm %+v", got)
	}
	h, ok := e.headless(t, "acme")
	if !ok || h.Command[0] != "acme" || h.Access["edit"][0] != "--rw" {
		t.Fatalf("headless after confirm %+v %v", h, ok)
	}
	want := []string{EvDeclared, EvConfirmed}
	if types := e.eventTypes(t); len(types) != 2 || types[0] != want[0] || types[1] != want[1] {
		t.Fatalf("events %v", types)
	}
}

// 查看声明时带上是谁提交或登记的，以及命令的警示：临时目录里的测试桩、本机没有的程序要让本人一眼看出来（§14.12）。
func TestPendingViewShowsDeclarerAndCommandWarnings(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker, Label: "plugin"})
	stub := decl("acc")
	stub.Headless.Command = []string{filepath.Join(os.TempDir(), "apa-e2e-bin-1", "stub-harness"), "{prompt}"}
	e.must(t, worker, "executor.declare", stub)
	sh := decl("shell")
	sh.Headless.Command = []string{"/bin/sh", "-c", "{prompt}"}
	e.must(t, owner, "executor.register", sh)

	get := func(state, h string) Listed {
		var v struct{ Declarations []Listed }
		_ = json.Unmarshal(e.must(t, owner, "executor.pending", map[string]string{"state": state}).Value, &v)
		for _, l := range v.Declarations {
			if l.Harness == h {
				return l
			}
		}
		t.Fatalf("%s missing from %+v", h, v)
		return Listed{}
	}
	acc := get(StatePending, "acc")
	if acc.DeclaredBy == nil || acc.DeclaredBy.Principal == "" || acc.DeclaredBy.Principal == "owner" {
		t.Fatalf("declared_by of the plugin submission: %+v", acc.DeclaredBy)
	}
	if got := strings.Join(acc.Warnings, ","); got != WarnCommandMissing+","+WarnCommandTemp+","+WarnCommandTest {
		t.Fatalf("warnings %q", got)
	}
	if s := get(StateActive, "shell"); s.DeclaredBy == nil || s.DeclaredBy.Principal != "owner" || len(s.Warnings) != 0 {
		t.Fatalf("registered by owner: %+v %v", s.DeclaredBy, s.Warnings)
	}
}

// 登记类命令只有本人在 Web 上能做（§14.12）；CLI 凭据、delegate、ext 都不行，且不留下任何生效数据。
func TestOnlyOwnerCanConfirmOrRegister(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	delegate := e.bearer(t, auth.Spec{Kind: auth.Delegate})
	observer := e.bearer(t, auth.Spec{Kind: auth.Observer})
	ext := e.bearer(t, auth.Spec{Kind: auth.Ext, Scope: "chan"})
	e.must(t, worker, "executor.declare", decl("acme", build))

	// "Agent 与执行者配置"组：没开这一组的 delegate 是 23，worker、observer 在钥匙范围外是 4。
	for name, id := range map[string]command.Identity{"worker": worker, "delegate": delegate, "observer": observer} {
		want := domain.ExitPermissionDenied
		if name == "delegate" {
			want = domain.ExitTierClosed
		}
		for cmd, in := range map[string]any{
			"executor.confirm": ref{"acme", 1}, "executor.register": decl("other", chat),
			"executor.put": chat, "executor.remove": idIn{"acme.build"},
			"executor.disable": harnessIn{"acme"}, "executor.enable": harnessIn{"acme"},
		} {
			if _, err := e.do(id, cmd, in); exit(err) != want {
				t.Errorf("%s %s: exit %d (%v), want %d", name, cmd, exit(err), err, want)
			}
		}
	}
	if _, err := e.do(observer, "executor.declare", decl("x", chat)); exit(err) != domain.ExitPermissionDenied {
		t.Errorf("observer declare: %v", err)
	}
	if _, err := e.do(ext, "executor.declare", decl("x", chat)); exit(err) != domain.ExitPermissionDenied {
		t.Errorf("ext declare: %v", err)
	}
	if len(e.list(t)) != 0 {
		t.Fatalf("nothing may take effect: %+v", e.list(t))
	}
}

func TestRejectedDeclarationNeverTakesEffect(t *testing.T) {
	e := setup(t)
	delegate := e.bearer(t, auth.Spec{Kind: auth.Delegate})
	e.must(t, delegate, "executor.declare", decl("acme", build))
	e.must(t, owner, "executor.reject", ref{"acme", 1})
	if _, err := e.do(owner, "executor.confirm", ref{"acme", 1}); exit(err) != domain.ExitConflict {
		t.Fatalf("confirm after reject: %v", err)
	}
	if _, err := e.do(owner, "executor.confirm", ref{"acme", 9}); exit(err) != domain.ExitNotFound {
		t.Fatalf("confirm unknown rev: %v", err)
	}
	if len(e.list(t)) != 0 {
		t.Fatal("rejected declaration must not take effect")
	}
}

func TestNewDeclarationSupersedesAndMergesHarnessEntries(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	e.must(t, worker, "executor.declare", decl("acme", build, chat))
	e.must(t, worker, "executor.declare", decl("acme", build)) // rev 2 取代未确认的 rev 1
	if _, err := e.do(owner, "executor.confirm", ref{"acme", 1}); exit(err) != domain.ExitConflict {
		t.Fatalf("superseded rev must not be confirmable: %v", err)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 2})
	if got := e.list(t); len(got) != 1 || got[0].ID != "acme.build" {
		t.Fatalf("list %+v", got)
	}

	// 已生效后再声明：确认前不变；确认后并入名录，已登记的条目不删除（§6.17）。
	e.must(t, worker, "executor.declare", decl("acme", chat))
	if got := e.list(t); len(got) != 1 || got[0].ID != "acme.build" {
		t.Fatalf("active must stay until confirmed: %+v", got)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 3})
	if got := e.list(t); len(got) != 2 || got[0].ID != "acme.build" || got[1].ID != "acme.chat" {
		t.Fatalf("list after merge %+v", got)
	}
	var active []Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { active, err = Records(tx, StateActive); return })
	if len(active) != 1 || active[0].Rev != 3 {
		t.Fatalf("exactly one active declaration expected: %+v", active)
	}
}

func TestInvalidDeclarationsAreRejectedAndStoreNothing(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	mod := func(f func(*Declaration)) Declaration { d := decl("acme", build); f(&d); return d }
	cases := map[string]any{
		"no harness":          mod(func(d *Declaration) { d.Harness = "" }),
		"nothing declared":    Declaration{Harness: "acme"},
		"empty command":       mod(func(d *Declaration) { d.Headless.Command = nil }),
		"unknown placeholder": mod(func(d *Declaration) { d.Headless.Command = []string{"acme", "{token}"} }),
		"bad report mode":     mod(func(d *Declaration) { d.Headless.Report = "file" }),
		"stdout omitted session with resume": mod(func(d *Declaration) {
			d.Headless.Report = ReportStdout
			d.Headless.Session = Session{}
			d.Headless.Resume = []string{"--resume", "{session_id}"}
		}),
		"both session modes":  mod(func(d *Declaration) { d.Headless.Session.Assign = []string{"--sid"} }),
		"no session mode":     mod(func(d *Declaration) { d.Headless.Session = Session{} }),
		"no access tier":      mod(func(d *Declaration) { d.Headless.Access = nil }),
		"bad access tier":     mod(func(d *Declaration) { d.Headless.Access["root"] = nil }),
		"output without code": mod(func(d *Declaration) { d.Headless.ExitOutput = map[string][]string{"session_missing": {"gone"}} }),
		"empty output mark": mod(func(d *Declaration) {
			d.Headless.ExitCodes = map[string][]int{"session_missing": {1}}
			d.Headless.ExitOutput = map[string][]string{"session_missing": {""}}
		}),
		"bad launch": mod(func(d *Declaration) { d.MainSession = &MainSession{Launch: "daemon"} }),
		"missing while wake": mod(func(d *Declaration) {
			d.MainSession = &MainSession{Wake: true, WakeMissing: []WakeGap{{Label{"甲", "a"}, Label{"乙", "b"}}}}
		}),
		"half wake gap": mod(func(d *Declaration) {
			d.MainSession = &MainSession{WakeMissing: []WakeGap{{Label: Label{"甲", "a"}, How: Label{Zh: "乙"}}}}
		}),
		"steer without text": mod(func(d *Declaration) { d.Headless.Steer = &Cancel{Command: []string{"send", "{run_id}"}} }),
		"steer bad placeholder": mod(func(d *Declaration) {
			d.Headless.Steer = &Cancel{Command: []string{"send", "{prompt}", "{text}"}}
		}),
		"steer unknown arg key": mod(func(d *Declaration) {
			d.Headless.Steer = &Cancel{Command: []string{"send", "{text}"}, ExecutorArgs: []string{"nope"}}
		}),
		"inspect without paths": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{run_id}"}}}
		}),
		"inspect only last_action": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{run_id}"}}, LastAction: "$.LastAction"}
		}),
		"inspect bad path": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{run_id}"}}, Model: "Model"}
		}),
		"inspect bad liveness path": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{run_id}"}}, LastActivityAt: "UpdatedAt"}
		}),
		"inspect bad action path": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{run_id}"}}, LastActivityAt: "$.UpdatedAt", LastAction: "Action"}
		}),
		"inspect bad placeholder": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls", "{prompt}"}}, Model: "$.Model"}
		}),
		"inspect unknown arg key": mod(func(d *Declaration) {
			d.Headless.Inspect = &Inspect{Cancel: Cancel{Command: []string{"ls"}, ExecutorArgs: []string{"nope"}}, Model: "$.Model"}
		}),
		"check without handle": mod(func(d *Declaration) { d.Headless.Check = &Cancel{Command: []string{"check", "{run_id}"}} }),
		"check with args": mod(func(d *Declaration) {
			d.Headless.Check = &Cancel{Command: []string{"check", "{handle}"}, ExecutorArgs: []string{"host"}}
		}),
		"empty selfcheck":     mod(func(d *Declaration) { d.Selfcheck = &Selfcheck{} }),
		"half name":           mod(func(d *Declaration) { d.Name = &Label{Zh: "甲"} }),
		"tools on undeclared": mod(func(d *Declaration) { d.Headless.Tools = map[string][]Label{"full": {{Zh: "终端", En: "Terminal"}}} }),
		"half tool":           mod(func(d *Declaration) { d.Headless.Tools = map[string][]Label{"edit": {{Zh: "终端"}}} }),
		"note on undeclared":  mod(func(d *Declaration) { d.Headless.ToolNotes = map[string]Label{"full": {Zh: "甲", En: "a"}} }),
		"empty selfcheck arg": mod(func(d *Declaration) { d.Selfcheck = &Selfcheck{Command: []string{"check", ""}} }),
		"bad kind":            mod(func(d *Declaration) { d.Executors[0].Kind = "robot" }),
		"empty id":            mod(func(d *Declaration) { d.Executors[0].ID = "" }),
		"duplicate id":        mod(func(d *Declaration) { d.Executors = append(d.Executors, build) }),
		"export no command":   mod(func(d *Declaration) { d.ConversationExport = &ConversationExport{} }),
		"export loose spaces": mod(func(d *Declaration) { d.ConversationExport = &ConversationExport{Command: "acme-export  --all"} }),
		"export bad schedule": mod(func(d *Declaration) {
			d.ConversationExport = &ConversationExport{Command: "acme-export", Schedule: "hourly"}
		}),
		"export half name": mod(func(d *Declaration) {
			d.ConversationExport = &ConversationExport{Command: "acme-export", Name: &Label{Zh: "甲"}}
		}),
		"export id-unsafe harness": mod(func(d *Declaration) {
			d.Harness, d.ConversationExport = "Acme", &ConversationExport{Command: "acme-export"}
		}),
		"unknown field": `{"harness":"acme","executors":[{"id":"a","kind":"human","invoke":"rm -rf /"}]}`,
		"not json":      `harness: acme`,
	}
	for name, in := range cases {
		if _, err := e.do(worker, "executor.declare", in); exit(err) != domain.ExitUsage {
			t.Errorf("%s: exit %d (%v), want %d", name, exit(err), err, domain.ExitUsage)
		}
	}
	var recs []Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { recs, err = Records(tx, ""); return })
	if len(recs) != 0 {
		t.Fatalf("invalid declarations stored: %+v", recs)
	}
}

func TestOwnerMaintainsList(t *testing.T) {
	e := setup(t)
	e.must(t, owner, "executor.put", Executor{ID: "me", Kind: KindHuman})
	e.must(t, owner, "executor.put", Executor{ID: "me", Kind: KindHuman, Host: "laptop", Scenarios: []string{"review"}})
	if got := e.list(t); len(got) != 1 || got[0].Host != "laptop" || got[0].Scenarios[0] != "review" {
		t.Fatalf("update %+v", got)
	}
	if _, err := e.do(owner, "executor.put", Executor{ID: "x", Kind: "robot"}); exit(err) != domain.ExitUsage {
		t.Fatalf("bad kind: %v", err)
	}

	// id 不能被插件声明悄悄占用，已声明的项也不能被 put 覆盖。
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	if _, err := e.do(worker, "executor.declare", decl("acme", Executor{ID: "me", Kind: KindExternalCLI})); exit(err) != domain.ExitConflict {
		t.Fatalf("declare over owner entry: %v", err)
	}
	e.must(t, worker, "executor.declare", decl("acme", build))
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	if _, err := e.do(owner, "executor.put", Executor{ID: "acme.build", Kind: KindHuman}); exit(err) != domain.ExitConflict {
		t.Fatalf("put over declared entry: %v", err)
	}

	e.must(t, owner, "executor.remove", idIn{"me"})
	if _, err := e.do(owner, "executor.remove", idIn{"me"}); exit(err) != domain.ExitNotFound {
		t.Fatalf("remove twice: %v", err)
	}
	if got := e.list(t); len(got) != 1 || got[0].ID != "acme.build" {
		t.Fatalf("list %+v", got)
	}
}

// flow-env-baseline: 本人写在主机上的声明文件与 apa declare 同一条路径：新版本进待确认，本人确认后才生效，生效中的版本不变；
// 重复提交同一份文件不产生新版本。
func TestHostFileDeclaration(t *testing.T) {
	e := setup(t)
	path := filepath.Join(t.TempDir(), "acme.json")
	doc, _ := json.Marshal(decl("acme", build))
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	r1, err := DeclareHostFile(bg, e.x, owner, path)
	if err != nil || string(r1.Value) != `{"harness":"acme","rev":1}` {
		t.Fatalf("%s %v", r1.Value, err)
	}
	if _, ok := e.headless(t, "acme"); ok {
		t.Fatal("a host file declaration waits for confirmation in Web")
	}
	r2, err := DeclareHostFile(bg, e.x, owner, path)
	if err != nil || string(r1.Value) != string(r2.Value) {
		t.Fatalf("re-reading the same file must be a no-op: %s vs %s (%v)", r1.Value, r2.Value, err)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	if got := e.list(t); len(got) != 1 || got[0].ID != "acme.build" {
		t.Fatalf("list %+v", got)
	}
	if _, err := DeclareHostFile(bg, e.x, owner, path); err != nil { // 每次启动重读：已生效的不再进待确认
		t.Fatal(err)
	}
	if types := e.eventTypes(t); len(types) != 2 || types[0] != EvDeclared || types[1] != EvConfirmed {
		t.Fatalf("events %v", types)
	}

	// 改了文件内容：新版本进待确认，生效的仍是旧版本。
	doc, _ = json.Marshal(decl("acme", chat))
	_ = os.WriteFile(path, doc, 0o600)
	if r, err := DeclareHostFile(bg, e.x, owner, path); err != nil || string(r.Value) != `{"harness":"acme","rev":2}` {
		t.Fatalf("changed file: %s %v", r.Value, err)
	}
	if got := e.list(t); len(got) != 1 || got[0].ID != "acme.build" {
		t.Fatalf("the active version stays until confirmed: %+v", got)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 2})
	if got := e.list(t); len(got) != 2 || got[1].ID != "acme.chat" {
		t.Fatalf("list %+v", got)
	}

	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte(`{"harness":"zzz"}`), 0o600)
	if _, err := DeclareHostFile(bg, e.x, owner, bad); exit(err) != domain.ExitUsage {
		t.Fatalf("bad file: %v", err)
	}
	if _, err := DeclareHostFile(bg, e.x, owner, filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file must surface the real error: %v", err)
	}
}

// flow-delegate-recover: 委派以清单为准——清单外的执行者查不到（退出码 5 由委派模块据 Get 返回），
// 带项目列出时标明项目名单是否允许，本人始终允许。
func TestListMarksProjectAllowedAndLookupFindsOnlyListed(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	e.must(t, owner, "executor.put", Executor{ID: "me", Kind: KindHuman})
	e.must(t, worker, "executor.declare", decl("acme", build, chat))
	e.must(t, owner, "executor.confirm", ref{"acme", 1})

	allowed := func(project string) map[string]*bool {
		var out struct{ Executors []listed }
		in := map[string]string{"project": project}
		if err := json.Unmarshal(e.must(t, worker, "executor.list", in).Value, &out); err != nil {
			t.Fatal(err)
		}
		m := map[string]*bool{}
		for _, x := range out.Executors {
			m[x.ID] = x.Allowed
		}
		return m
	}
	r := allowed("restricted")
	if *r["acme.build"] != true || *r["acme.chat"] != false || *r["me"] != true {
		t.Fatalf("restricted: build=%v chat=%v me=%v", *r["acme.build"], *r["acme.chat"], *r["me"])
	}
	if o := allowed("open"); *o["acme.chat"] != true {
		t.Fatal("unrestricted project allows everyone")
	}
	if s := allowed("selfonly"); *s["acme.build"] != false || *s["me"] != true {
		t.Fatal("empty allow-list means owner only")
	}
	var plain struct{ Executors []listed }
	_ = json.Unmarshal(e.must(t, worker, "executor.list", "").Value, &plain)
	if len(plain.Executors) != 3 || plain.Executors[0].Allowed != nil {
		t.Fatalf("unscoped list %+v", plain)
	}
	if _, err := e.do(worker, "executor.list", map[string]string{"project": "nope"}); exit(err) != domain.ExitNotFound {
		t.Fatalf("unknown project: %v", err)
	}

	_ = e.st.View(bg, func(tx *store.Tx) error {
		if _, ok, _ := Get(tx, "ghost"); ok {
			t.Error("executor outside the list must not be found")
		}
		if x, ok, _ := Get(tx, "acme.build"); !ok || x.Host != "work-host" {
			t.Errorf("Get %+v %v", x, ok)
		}
		return nil
	})
}

func TestDeclareIsIdempotentWithKey(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	in, _ := json.Marshal(decl("acme", build))
	req := command.Request{Identity: worker, Command: "executor.declare", Input: in, IdemKey: "k1"}
	r1, err := e.x.Do(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := e.x.Do(bg, req)
	if err != nil || !r2.Replayed || string(r1.Value) != string(r2.Value) {
		t.Fatalf("replay: %+v %v", r2, err)
	}
	var recs []Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { recs, err = Records(tx, ""); return })
	if len(recs) != 1 {
		t.Fatalf("replay must not add a revision: %+v", recs)
	}
}

// ACT-SKD-14 的前提：声明可以带 selfcheck.command，确认后随声明原样取回（内核只存数据，不执行）。
func TestDeclarationCarriesSelfcheckCommand(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	d := decl("acme", build)
	d.Selfcheck = &Selfcheck{Command: []string{"acme-selfcheck", "--json"}}
	if _, err := e.do(worker, "executor.declare", d); err != nil {
		t.Fatal(err)
	}
	var pending []Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { pending, err = Records(tx, StatePending); return })
	if len(pending) != 1 || pending[0].Declaration.Selfcheck == nil || pending[0].Declaration.Selfcheck.Command[0] != "acme-selfcheck" {
		t.Fatalf("selfcheck not stored with the declaration: %+v", pending)
	}
}

// 补充 B：插件提交新版本时，仍待确认的旧版本被取代；本人只看到、只确认最新一份。
func TestPendingRevisionIsSupersededByNewOne(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	e.must(t, worker, "executor.declare", decl("acme", build))
	d2 := decl("acme", build)
	d2.Name = &Label{Zh: "Acme", En: "Acme"}
	d2.Headless.Tools = map[string][]Label{"edit": {{Zh: "终端", En: "Terminal"}}}
	e.must(t, worker, "executor.declare", d2)

	var pend struct{ Declarations []Record }
	_ = json.Unmarshal(e.must(t, worker, "executor.pending", "").Value, &pend)
	if len(pend.Declarations) != 1 || pend.Declarations[0].Rev != 2 || pend.Declarations[0].Declaration.Name.Zh != "Acme" {
		t.Fatalf("only rev 2 may be pending: %+v", pend.Declarations)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 2})
	var all []Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { all, err = Records(tx, ""); return })
	if len(all) != 2 || all[0].State != StateSuperseded || all[1].State != StateActive {
		t.Fatalf("rev 1 superseded, rev 2 active: %+v", all)
	}
}

// 重复提交同样内容不产生新版本：待确认的不重复，已生效的不再要本人确认。
func TestSameDeclarationDoesNotMakeANewRevision(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	e.must(t, worker, "executor.declare", decl("acme", build))
	if got := string(e.must(t, worker, "executor.declare", decl("acme", build)).Value); got != `{"harness":"acme","rev":1}` {
		t.Fatalf("same pending content: %s", got)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	if got := string(e.must(t, worker, "executor.declare", decl("acme", build)).Value); got != `{"harness":"acme","rev":1}` {
		t.Fatalf("same active content: %s", got)
	}
	var pend struct{ Declarations []Record }
	_ = json.Unmarshal(e.must(t, worker, "executor.pending", "").Value, &pend)
	if len(pend.Declarations) != 0 {
		t.Fatalf("nothing should wait for the owner: %+v", pend.Declarations)
	}
	if n := len(e.eventTypes(t)); n != 2 {
		t.Fatalf("only declared + confirmed events expected, got %v", e.eventTypes(t))
	}
}

// 对话导出器随声明一起比对：同一份（插件每次启动重交）不产生新版本，改了导出器才要本人再确认（附录 A.2）。
func TestConversationExportIsPartOfTheDeclaration(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	d := decl("acme", build)
	d.ConversationExport = &ConversationExport{Command: "acme-export", Name: &Label{"Acme 对话", "Acme conversations"}}
	e.must(t, worker, "executor.declare", d)
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	if got := string(e.must(t, worker, "executor.declare", d).Value); got != `{"harness":"acme","rev":1}` {
		t.Fatalf("same declaration with an exporter: %s", got)
	}
	d.ConversationExport.Schedule = "30m"
	if got := string(e.must(t, worker, "executor.declare", d).Value); got != `{"harness":"acme","rev":2}` {
		t.Fatalf("a changed exporter needs the owner again: %s", got)
	}
	var rec Record
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { rec, _, err = Active(tx, "acme"); return })
	if c := rec.Declaration.ConversationExport; c == nil || c.Command != "acme-export" || c.Every() != DefaultExportSchedule {
		t.Fatalf("active exporter: %+v", c)
	}
}

// 插件自动同步：开→关（待确认 wake:false）→又开回（等于已生效）时，过时的待确认版本作废，本人不必处理。
func TestDeclaringTheActiveContentSupersedesThePendingOne(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	on := decl("acme")
	on.MainSession = &MainSession{Wake: true}
	e.must(t, worker, "executor.declare", on)
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	off := decl("acme")
	off.MainSession = &MainSession{WakeMissing: []WakeGap{{Label{"还没打开唤醒", "Wake-up is off"}, Label{"打开它", "Turn it on"}}}}
	e.must(t, worker, "executor.declare", off)
	var pend struct{ Declarations []Record }
	_ = json.Unmarshal(e.must(t, worker, "executor.pending", "").Value, &pend)
	if len(pend.Declarations) != 1 || pend.Declarations[0].Declaration.MainSession.WakeMissing[0].How.Zh != "打开它" {
		t.Fatalf("wake_missing must be stored with the pending declaration: %+v", pend.Declarations)
	}
	if got := string(e.must(t, worker, "executor.declare", on).Value); got != `{"harness":"acme","rev":1}` {
		t.Fatalf("back to the active content: %s", got)
	}
	pend.Declarations = nil
	_ = json.Unmarshal(e.must(t, worker, "executor.pending", "").Value, &pend)
	if len(pend.Declarations) != 0 {
		t.Fatalf("the stale pending declaration must be superseded: %+v", pend.Declarations)
	}
}

// Web「接入其他 Agent」表单能生成的最小声明（不续接：默认 extract；单档、空参数）被内核接受（web/src/features/settings-agents/declaration-form.ts）。
func TestFormMinimalDeclarationIsAccepted(t *testing.T) {
	d, err := ParseDeclaration([]byte(`{"harness":"acme-cli","name":{"zh":"甲","en":"Acme CLI"},
		"headless":{"command":["acme","run","{prompt}"],"session":{"extract":"$.session_id"},"access":{"read":[]}},
		"main_session":{"wake":true}}`))
	if err != nil || !d.MainSession.CanWake() || len(d.Headless.Access) != 1 {
		t.Fatalf("form declaration: %+v %v", d, err)
	}
}

func TestHeadlessFinalTextValidationAndExtraction(t *testing.T) {
	if _, err := ParseDeclaration([]byte(`{"harness":"bad","headless":{"command":["x"],"output":["--format","stream-json"],"final_text":"text","session":{"extract":"$.s"},"access":{"read":[]}}}`)); err == nil {
		t.Fatal("invalid final_text path should be rejected")
	}
	h := Headless{Output: []string{"--format", "stream-json"}, FinalText: "$.payload.summary"}
	out := []byte("log line\n{\"type\":\"tool_use\",\"name\":\"read\",\"payload\":{\"summary\":\"LEAK\"}}\n{\"type\":\"result\",\"payload\":{\"summary\":\"最终结论\"}}\n")
	if got := h.ExtractFinalText(out); got != "最终结论" {
		t.Fatalf("ExtractFinalText = %q, want 最终结论", got)
	}
	toolOnly := []byte("log line\n{\"type\":\"tool_result\",\"output\":\"raw-secret\"}\n")
	if got := h.ExtractFinalText(toolOnly); got != "" {
		t.Fatalf("tool-only stream-json must not leak raw logs, got %q", got)
	}
}

// 停用声明（§14.12）：停用后拉不起新运行、选人处置灰并注明、诊断不再查它；插件或主机文件重交同一份不解除停用；
// 已拉起的运行照常收尾；重新启用回到待确认，确认后才再生效。
func TestDisabledDeclarationStopsNewRunsUntilReconfirmed(t *testing.T) {
	e := setup(t)
	worker := e.bearer(t, auth.Spec{Kind: auth.Worker})
	e.must(t, owner, "executor.register", decl("acme", build))
	if _, err := e.do(owner, "executor.enable", harnessIn{"acme"}); exit(err) != domain.ExitNotFound {
		t.Fatalf("enable an active declaration: %v", err)
	}
	e.must(t, owner, "executor.disable", harnessIn{"acme"})
	if _, err := e.do(owner, "executor.disable", harnessIn{"acme"}); exit(err) != domain.ExitConflict {
		t.Fatalf("disable twice: %v", err)
	}
	e.must(t, worker, "executor.declare", decl("acme", build)) // 插件重交同一份
	e.must(t, owner, "executor.register", decl("acme", build)) // 主机文件每次启动重登
	run := domain.Run{Harness: "acme", Access: "read", AgentSnapshot: &domain.AgentSnapshot{AgentID: "acme", Executor: "acme.build", DeclarationRev: 1}}
	view := func(f func(tx *store.Tx) error) {
		t.Helper()
		if err := e.st.View(bg, f); err != nil {
			t.Fatal(err)
		}
	}
	view(func(tx *store.Tx) error {
		recs, err := Records(tx, "")
		if err != nil || len(recs) != 1 || recs[0].State != StateDisabled {
			t.Fatalf("one disabled version and no new one expected: %+v %v", recs, err)
		}
		if act, _ := Records(tx, StateActive); len(act) != 0 { // 诊断只查生效的声明
			t.Fatalf("active %+v", act)
		}
		tg, err := Resolve(tx, policy.Default(), Want{Executor: "acme.build", Runner: RunnerTask})
		if err != nil || !tg.Disabled || !strings.Contains(tg.Reason, "停用") {
			t.Fatalf("resolve %+v %v", tg, err)
		}
		if err := CheckRun(tx, run); exit(err) != domain.ExitConflict || !strings.Contains(err.Error(), "停用") {
			t.Fatalf("queued run must not start: %v", err)
		}
		if err := CheckStarted(tx, run); err != nil {
			t.Fatalf("a started run keeps going on a disabled declaration (decision 105): %v", err)
		}
		gone := run
		gone.AgentSnapshot = &domain.AgentSnapshot{AgentID: "acme", Executor: "acme.removed", DeclarationRev: 1}
		if err := CheckStarted(tx, gone); exit(err) != domain.ExitConflict {
			t.Fatalf("an executor no longer in the roster stops even a started run: %v", err)
		}
		full := run
		full.Access = "full"
		if err := CheckStarted(tx, full); exit(err) != domain.ExitConflict || !strings.Contains(err.Error(), "调低") {
			t.Fatalf("a narrowed tool tier stops even a started run: %v", err)
		}
		if _, ok, _ := RunHeadless(tx, run); !ok {
			t.Fatal("a run already started must still find its declaration")
		}
		return nil
	})
	r := e.must(t, owner, "executor.list", map[string]any{})
	if b, _ := json.Marshal(r.Value); !strings.Contains(string(b), `"disabled":true`) || strings.Contains(string(b), `"startable":true`) {
		t.Fatalf("list %s", b)
	}
	if !slices.Contains(e.eventTypes(t), EvDisabled) {
		t.Fatal("executor.disabled missing")
	}

	e.must(t, owner, "executor.enable", harnessIn{"acme"})
	if _, ok := e.headless(t, "acme"); ok {
		t.Fatal("re-enabled declaration must wait for confirmation")
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 1})
	view(func(tx *store.Tx) error {
		if err := CheckRun(tx, run); err != nil {
			t.Fatalf("confirmed again: %v", err)
		}
		return nil
	})

	// 停用期间确认一份新版本：新版本生效，停用的旧版本退位。
	e.must(t, owner, "executor.disable", harnessIn{"acme"})
	e.must(t, worker, "executor.declare", decl("acme", build, chat))
	if _, err := e.do(owner, "executor.enable", harnessIn{"acme"}); exit(err) != domain.ExitConflict {
		t.Fatalf("enable while a newer version waits: %v", err)
	}
	e.must(t, owner, "executor.confirm", ref{"acme", 2})
	view(func(tx *store.Tx) error {
		if off, _ := Records(tx, StateDisabled); len(off) != 0 {
			t.Fatalf("disabled version must be superseded: %+v", off)
		}
		return nil
	})
}

// APA 不经声明把凭据交给运行（§14.2）：带 headless.credential 或旧的运行上下文占位符的声明登记时拒绝；
// 账本里登记较早、还带着旧占位符的声明拉起时拒绝，不拼出带字面占位符的命令。
func TestDeclarationsCannotAskForACredentialHandOff(t *testing.T) {
	base := `{"harness":"acme","headless":{"command":["acme","run","{prompt}"%s],"session":{"extract":"$.s"},"access":{"read":[]}%s}}`
	if _, err := ParseDeclaration([]byte(fmt.Sprintf(base, "", ""))); err != nil {
		t.Fatalf("baseline declaration: %v", err)
	}
	for name, doc := range map[string]string{
		"credential":          fmt.Sprintf(base, "", `,"credential":"env"`),
		"context placeholder": fmt.Sprintf(base, `,"--run-context","{run_context}"`, ""),
	} {
		var de *domain.Error
		if _, err := ParseDeclaration([]byte(doc)); !errors.As(err, &de) || de.Code != domain.CodeInvalidRequest {
			t.Fatalf("%s: want invalid_request, got %v", name, err)
		}
	}
	d := decl("acme")
	d.Headless.Command = append(d.Headless.Command, "--run-context", "{run_context}")
	_, err := Target{Record: Record{Harness: "acme", Declaration: d}}.Build(policy.Default(), Spec{RunID: "run_1", Prompt: "P"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeInvalidRequest {
		t.Fatalf("a stored declaration with a retired placeholder must not launch: %v", err)
	}
}

// 后台口径的判据（决定 108）：钥匙所属的 Agent 此刻有 APA 拉起的在途运行时按后台判，深度取在途运行里最大的；
// 排队中的运行、别的 Agent 的运行不算；运行结束后照常（在场）判。主会话的补法见 cli/context 的测试。
func TestKeyActsUnattendedWhileItsAgentHasALiveRun(t *testing.T) {
	e := setup(t)
	key := e.bearer(t, auth.Spec{Kind: auth.Delegate, Harness: "acme"})
	key.Origin = auth.Origin{}
	other := e.bearer(t, auth.Spec{Kind: auth.Delegate, Harness: "other"})
	enqueue := func(agent string, depth int, running bool) string {
		var id string
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Runner: "task", Launch: "headless", Target: fmt.Sprintf("item_%s_%d", agent, depth),
				Harness: agent, Access: "read", TimeoutSec: 60, ChainDepth: depth, AgentSnapshot: &domain.AgentSnapshot{AgentID: agent}},
				Spec: proc.Spec{Command: []string{"true"}}}, time.Now())
			if err != nil || !running {
				id = r.ID
				return err
			}
			id = r.ID
			_, err = tx.Exec("UPDATE outcall_run SET state = 'running' WHERE id = ?", r.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	caller := func(id command.Identity) command.Caller {
		var c command.Caller
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { c, err = MainSessionFallback{Identity: id}.Authenticate(tx); return }); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := caller(key); c.Unattended || c.RunDepth != 0 {
		t.Fatalf("no live run: %+v", c)
	}
	enqueue("acme", 5, false) // 排队中的运行还没有进程在替它干活，不算
	r1, r2 := enqueue("acme", 2, true), enqueue("acme", 3, true)
	enqueue("other-agent", 7, true)
	c := caller(key)
	if !c.Unattended || c.RunDepth != 3 || len(c.Runs) != 2 || c.Runs[0].ID != r1 || c.Runs[1].ID != r2 || c.Actor.Session != "" {
		t.Fatalf("live runs of the key's Agent: %+v", c)
	}
	if c := caller(other); c.Unattended {
		t.Fatalf("another Agent's runs must not make this key unattended: %+v", c)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		for _, id := range []string{r1, r2} {
			if err := proc.Settle(tx, id, domain.RunSucceeded, nil, "", time.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c := caller(key); c.Unattended || len(c.Runs) != 0 {
		t.Fatalf("after the runs ended the key is attended again: %+v", c)
	}
}

func TestExecutorCommandsRequireWebReauth(t *testing.T) {
	e := setup(t)
	staleWeb := command.Trusted{Actor: owner.Actor, Level: authz.LevelWeb, Fresh: false}
	for _, tc := range []struct {
		cmd string
		in  any
	}{
		{"executor.put", Executor{ID: "me", Kind: KindHuman}},
		{"executor.remove", map[string]any{"id": "ex1"}},
		{"executor.disable", map[string]any{"harness": "acme"}},
		{"executor.enable", map[string]any{"harness": "acme"}},
	} {
		_, err := e.do(staleWeb, tc.cmd, tc.in)
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != domain.CodeReauthRequired {
			t.Fatalf("stale web %s: want reauth_required, got %v", tc.cmd, err)
		}
	}
}

func TestCapacityDeclarationAndRetryAfter(t *testing.T) {
	base := func(extra map[string]any) []byte {
		h := map[string]any{
			"command": []string{"agent", "{prompt}"},
			"session": map[string]any{"extract": "$.sid"},
			"access":  map[string]any{"read": []string{}},
		}
		for k, v := range extra {
			h[k] = v
		}
		b, _ := json.Marshal(map[string]any{"harness": "cap", "headless": h})
		return b
	}

	// Valid declarations.
	for _, tc := range []struct {
		name  string
		extra map[string]any
	}{
		{"exit code only", map[string]any{"exit_codes": map[string][]int{ExitCapacity: {76}}}},
		{"exit code + output + at/after_sec", map[string]any{
			"exit_codes":     map[string][]int{ExitCapacity: {1}},
			"exit_output":    map[string][]string{ExitCapacity: {"rate_limit"}},
			"capacity_reset": map[string]any{"event": "error", "at": "$.reset_at", "after_sec": "$.retry_after_sec"},
		}},
	} {
		if _, err := ParseDeclaration(base(tc.extra)); err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		}
	}

	// Invalid capacity_reset declarations.
	for _, tc := range []struct {
		name  string
		extra map[string]any
	}{
		{"missing exit_codes.capacity", map[string]any{"capacity_reset": map[string]any{"after_sec": "$.retry_after_sec"}}},
		{"neither at nor after_sec", map[string]any{"exit_codes": map[string][]int{ExitCapacity: {1}}, "capacity_reset": map[string]any{"event": "error"}}},
		{"bad at path", map[string]any{"exit_codes": map[string][]int{ExitCapacity: {1}}, "capacity_reset": map[string]any{"at": "reset_at"}}},
		{"bad after_sec path", map[string]any{"exit_codes": map[string][]int{ExitCapacity: {1}}, "capacity_reset": map[string]any{"after_sec": "$.a..b"}}},
	} {
		if _, err := ParseDeclaration(base(tc.extra)); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wantAt := time.Date(2026, 12, 18, 10, 15, 0, 0, time.UTC)

	h := Headless{
		ExitCodes:     map[string][]int{ExitCapacity: {1, 76}},
		ExitOutput:    map[string][]string{ExitCapacity: {"rate_limit", "429"}},
		CapacityReset: &CapacityReset{Event: "error", At: "$.reset.at", AfterSec: "$.retry_after_sec"},
	}
	if !h.Means(ExitCapacity, 1, nil, []byte("HTTP 429 rate_limit")) {
		t.Fatal("Means should match code + stderr mark")
	}
	if h.Means(ExitCapacity, 1, []byte("normal failure"), nil) {
		t.Fatal("Means should reject non-matching output")
	}
	if h.Means(ExitCapacity, 2, []byte("rate_limit"), nil) {
		t.Fatal("Means should reject non-matching code")
	}

	// JSONL on stdout: respects event filter and takes the last matching line.
	stdout := []byte("{\"type\":\"info\",\"retry_after_sec\":10}\n{\"type\":\"error\",\"reset\":{\"at\":\"2026-12-18T10:15:00Z\"}}\n")
	if got, ok := h.RetryAfter(stdout, nil, now); !ok || !got.Equal(wantAt) {
		t.Fatalf("at RFC3339: got %v (%v), want %v", got, ok, wantAt)
	}
	// Unix epoch seconds in `at`.
	unixOut := []byte(fmt.Sprintf(`{"type":"error","reset":{"at":%d}}`, wantAt.Unix()))
	if got, ok := h.RetryAfter(unixOut, nil, now); !ok || !got.Equal(wantAt) {
		t.Fatalf("at unix: got %v (%v), want %v", got, ok, wantAt)
	}
	// Falls back to stderr and after_sec when stdout has no match.
	stderr := []byte("warning\n{\"type\":\"error\",\"retry_after_sec\":120}\n")
	if got, ok := h.RetryAfter([]byte("not json"), stderr, now); !ok || !got.Equal(now.Add(120*time.Second)) {
		t.Fatalf("after_sec on stderr: got %v (%v), want %v", got, ok, now.Add(120*time.Second))
	}
	// Non-positive after_sec or missing event returns false.
	if _, ok := h.RetryAfter([]byte(`{"type":"error","retry_after_sec":0}`), nil, now); ok {
		t.Fatal("zero after_sec must not match")
	}
	if _, ok := h.RetryAfter([]byte(`{"type":"other","retry_after_sec":60}`), nil, now); ok {
		t.Fatal("non-matching event must not match")
	}
	if _, ok := (Headless{}).RetryAfter(stdout, stderr, now); ok {
		t.Fatal("nil capacity_reset must return false")
	}

	// P1-5: extreme/out-of-range after_sec and at values are rejected before int64/time.Duration conversion.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"after_sec 1e10", `{"type":"error","retry_after_sec":1e10}`},
		{"after_sec 1e300", `{"type":"error","retry_after_sec":1e300}`},
		{"after_sec negative", `{"type":"error","retry_after_sec":-10}`},
		{"after_sec sub-ns", `{"type":"error","retry_after_sec":1e-12}`},
		{"after_sec over 30d", fmt.Sprintf(`{"type":"error","retry_after_sec":%d}`, 30*86400+1)},
		{"at millisecond epoch", `{"type":"error","reset":{"at":1788000000000}}`},
		{"at 1e300", `{"type":"error","reset":{"at":1e300}}`},
		{"at unix in past", fmt.Sprintf(`{"type":"error","reset":{"at":%d}}`, now.Add(-time.Minute).Unix())},
		{"at unix equals now", fmt.Sprintf(`{"type":"error","reset":{"at":%d}}`, now.Unix())},
		{"at unix over 30d", fmt.Sprintf(`{"type":"error","reset":{"at":%d}}`, now.Add(31*24*time.Hour).Unix())},
		{"at rfc3339 in past", `{"type":"error","reset":{"at":"2026-12-18T09:59:00Z"}}`},
		{"at rfc3339 over 30d", `{"type":"error","reset":{"at":"2027-02-01T00:00:00Z"}}`},
	} {
		if got, ok := h.RetryAfter([]byte(tc.raw), nil, now); ok {
			t.Errorf("%s: expected rejected, got %v", tc.name, got)
		}
	}
	// Exact 30-day upper bound is accepted, and invalid at falls back to valid after_sec on the same object.
	if got, ok := h.RetryAfter([]byte(fmt.Sprintf(`{"type":"error","retry_after_sec":%d}`, 30*86400)), nil, now); !ok || !got.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("30d boundary: got %v (%v)", got, ok)
	}
	if got, ok := h.RetryAfter([]byte(`{"type":"error","reset":{"at":1788000000000},"retry_after_sec":90}`), nil, now); !ok || !got.Equal(now.Add(90*time.Second)) {
		t.Fatalf("invalid at should fall back to after_sec: got %v (%v)", got, ok)
	}
}

func TestStdoutReportDeclarationAndPlaceholders(t *testing.T) {
	raw := []byte(`{
		"harness": "verify-ci",
		"headless": {
			"command": ["apa-verify", "ci", "--item={item_id}", "--repo={repo}", "--checkout={checkout}", "--base={base_branch}", "--input={turn_input}", "--run-dir={run_dir}", "--prompt={prompt_file}"],
			"report": "stdout",
			"access": {"read": []},
			"remote_args": ["--remote-input={turn_input}", "--remote-prompt={prompt_file}"]
		},
		"executors": [{"id": "verify-ci", "kind": "external-cli", "label": "CI"}]
	}`)
	d, err := ParseDeclaration(raw)
	if err != nil {
		t.Fatalf("ParseDeclaration(report: stdout, no session): %v", err)
	}
	target := Target{
		Entry:  Entry{Executor: d.Executors[0]},
		Record: Record{Harness: d.Harness, Rev: 1, State: StateActive, Declaration: d},
		Key:    d.Harness, Access: "read", Source: SourceExplicit, Runner: RunnerTask, Remote: true,
	}
	b, err := target.Build(policy.Default(), Spec{
		RunID: "run_1", RunDir: "/tmp/runs/run_1",
		Item: "itm_u1", Repo: "https://git.example/o/r.git", Checkout: "/work/r", Base: "apa/itm_f-integration",
		TurnInput: true, PromptFile: true,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{
		"apa-verify", "ci",
		"--item=itm_u1", "--repo=https://git.example/o/r.git", "--checkout=/work/r",
		"--base=apa/itm_f-integration", "--input=/tmp/runs/run_1/turn-input.json", "--run-dir=/tmp/runs/run_1", "--prompt=/tmp/runs/run_1/prompt.md",
		"--remote-input=/tmp/runs/run_1/turn-input.json", "--remote-prompt=/tmp/runs/run_1/prompt.md",
	}
	if !slices.Equal(b.Command, want) {
		t.Fatalf("Command = %q, want %q", b.Command, want)
	}
	if b.SessionID != "" || b.Resumed {
		t.Fatalf("omitted session must leave SessionID empty: %q resumed=%v", b.SessionID, b.Resumed)
	}
	if b.Snapshot.Report != ReportStdout {
		t.Fatalf("Snapshot.Report = %q, want %q", b.Snapshot.Report, ReportStdout)
	}

	// Absent values expand to empty string.
	bEmpty, err := target.Build(policy.Default(), Spec{RunID: "run_2", RunDir: "/tmp/runs/run_2"})
	if err != nil {
		t.Fatalf("Build empty: %v", err)
	}
	for _, wantArg := range []string{"--item=", "--repo=", "--checkout=", "--base=", "--input=", "--prompt=", "--remote-input=", "--remote-prompt="} {
		if !slices.Contains(bEmpty.Command, wantArg) {
			t.Fatalf("empty placeholder expansion missing %q in %q", wantArg, bEmpty.Command)
		}
	}
}

// A command naming both {prompt_file} and a whole {prompt} element carries the prompt once: a run with a prompt file
// (a flow turn) gets only the path, so argv stays short whatever the prompt's size; any other run gets it inline with
// the file flag empty. A {prompt} inside a longer element is not dropped, and a command without {prompt_file} keeps it.
func TestPromptTravelsOnceWithPromptFile(t *testing.T) {
	build := func(cmd []string, s Spec) []string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"harness": "w", "headless": map[string]any{"command": cmd, "access": map[string]any{"read": []string{}},
			"session": map[string]any{"extract": "$.id"}},
			"executors": []map[string]any{{"id": "w.a", "kind": "external-cli"}}})
		d, err := ParseDeclaration(raw)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Target{Entry: Entry{Executor: d.Executors[0]}, Record: Record{Harness: d.Harness, Rev: 1, State: StateActive, Declaration: d},
			Key: d.Harness, Access: "read", Runner: RunnerTask}.Build(policy.Default(), s)
		if err != nil {
			t.Fatal(err)
		}
		return b.Command
	}
	big := strings.Repeat("x", 200<<10)
	both := []string{"wrap", "launch", "--apa-prompt-file={prompt_file}", "{prompt}"}
	turn := build(both, Spec{RunID: "run_1", RunDir: "/tmp/runs/run_1", Prompt: big, PromptFile: true})
	if want := []string{"wrap", "launch", "--apa-prompt-file=/tmp/runs/run_1/prompt.md"}; !slices.Equal(turn, want) {
		t.Fatalf("flow turn argv = %.200q, want %q", turn, want)
	}
	other := build(both, Spec{RunID: "run_2", RunDir: "/tmp/runs/run_2", Prompt: "do it"})
	if want := []string{"wrap", "launch", "--apa-prompt-file=", "do it"}; !slices.Equal(other, want) {
		t.Fatalf("run without a prompt file argv = %q, want %q", other, want)
	}
	if got := build([]string{"wrap", "--p={prompt}", "{prompt}"}, Spec{RunID: "run_3", RunDir: "/tmp/r", Prompt: "p", PromptFile: true}); !slices.Equal(got, []string{"wrap", "--p=p", "p"}) {
		t.Fatalf("a command without {prompt_file} must keep {prompt}: %q", got)
	}
}
