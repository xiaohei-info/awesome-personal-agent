package registry

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// setupExport 另装上执行者模块：导出器来自已生效的声明。
func setupExport(t *testing.T) *env {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, executors.Module, Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{st: st, au: auth.New(nil), x: command.New(st, nil), dir: t.TempDir(), declare: declareByID}
	if err := executors.Register(e.x, executors.Options{Owner: "me"}); err != nil {
		t.Fatal(err)
	}
	if err := Register(e.x, Options{Layout: config.LayoutOf(e.dir), Declared: e.declare}); err != nil {
		t.Fatal(err)
	}
	return e
}

func exportDecl() m {
	return m{"harness": "acme", "name": m{"zh": "Acme", "en": "Acme"},
		"headless":            m{"command": []string{"acme", "{prompt}"}, "session": m{"extract": "$.session_id"}, "access": m{"read": []string{}}},
		"conversation_export": m{"command": "acme-apa-export", "name": m{"zh": "Acme 对话", "en": "Acme conversations"}}}
}

func (e *env) exporters(t *testing.T) []Exporter {
	t.Helper()
	var out []Exporter
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { out, err = Exporters(tx); return }); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *env) sources(t *testing.T) []domain.Source {
	t.Helper()
	var out []domain.Source
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { out, err = List(tx); return }); err != nil {
		t.Fatal(err)
	}
	return out
}

// 声明里的导出器只在本人确认后列出，确认也不登记来源；本人在 Web 一键开启，登记成每日回看的脚本来源，之后不再列为待开启。
func TestConversationExporterIsEnabledOnlyByTheOwner(t *testing.T) {
	e := setupExport(t)
	worker := e.bearer(t, auth.Worker)
	if _, err := e.do(worker, "executor.declare", exportDecl()); err != nil {
		t.Fatal(err)
	}
	if got := e.exporters(t); len(got) != 0 {
		t.Fatalf("a pending declaration offers nothing: %+v", got)
	}
	if _, err := e.do(owner, CmdEnableExport, m{"harness": "acme"}); exit(err) != domain.ExitNotFound {
		t.Fatalf("enable before confirmation: %v", err)
	}
	if _, err := e.do(owner, "executor.confirm", m{"harness": "acme", "rev": 1}); err != nil {
		t.Fatal(err)
	}
	got := e.exporters(t)
	if len(got) != 1 || got[0].SourceID != "src_acme_conversations" || got[0].Command != "acme-apa-export" || got[0].Schedule != "1h" || got[0].Source != "" {
		t.Fatalf("exporters: %+v", got)
	}
	if n := len(e.sources(t)); n != 0 {
		t.Fatalf("confirming the declaration registered %d source(s)", n)
	}

	// Agent 即使开了"接入来源"也只得硬线：它登记可执行命令并定处理方式，只有 Web 本人能做。
	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "a", Via: domain.ViaCLI}, Level: authz.LevelDelegate, CredentialAgentID: "agent_a"}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "card", func(p *policy.Policy) error {
			p.AgentCards = map[string]policy.Card{"agent_a": {Groups: map[string]policy.GroupGrant{policy.GroupConnect: {}}, Tool: policy.PermRead}}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(agent, CmdEnableExport, m{"harness": "acme"}); exit(err) != domain.ExitWebOnly {
		t.Fatalf("agent with connect open: %v", err)
	}
	if _, err := e.do(e.bearer(t, auth.Delegate), CmdEnableExport, m{"harness": "acme"}); exit(err) != domain.ExitTierClosed {
		t.Fatalf("delegate: %v", err)
	}
	if _, err := e.do(owner, CmdEnableExport, m{"harness": "acme", "command": "/bin/sh -c evil"}); exit(err) != domain.ExitUsage {
		t.Fatalf("the command comes only from the declaration: %v", err)
	}
	if n := len(e.sources(t)); n != 0 {
		t.Fatalf("refused attempts registered %d source(s)", n)
	}

	if _, err := e.do(owner, CmdEnableExport, m{"harness": "acme"}); err != nil {
		t.Fatal(err)
	}
	s := e.get(t, "src_acme_conversations")
	if s.Type != domain.SourceScript || s.Command != "acme-apa-export" || s.Schedule != "1h" || s.Timeout != ExportTimeout ||
		s.HandlingMode != domain.HandlingDailyReview || !s.Enabled || s.Name != domain.T("Acme 对话", "Acme conversations") {
		t.Fatalf("registered source: %+v", s)
	}
	if got := e.exporters(t); got[0].Source != s.ID {
		t.Fatalf("an enabled exporter is no longer pending: %+v", got)
	}
	if _, err := e.do(owner, CmdEnableExport, m{"harness": "acme"}); exit(err) != domain.ExitConflict {
		t.Fatalf("enable twice: %v", err)
	}
}

// 按旧说明手工登记过同一个导出器（python3 <插件目录>/export/<程序>）的，算已开启，不再给一键开启，免得同一份对话导两遍。
func TestHandRegisteredExporterCountsAsEnabled(t *testing.T) {
	e := setupExport(t)
	if _, err := e.do(owner, "executor.register", exportDecl()); err != nil {
		t.Fatal(err)
	}
	hand := m{"id": "src_mine", "type": "script", "command": "python3 /opt/plugins/acme/export/acme-apa-export", "schedule": "1h", "timeout": 60}
	if _, err := e.do(owner, CmdRegisterExec, hand); err != nil {
		t.Fatal(err)
	}
	if got := e.exporters(t); len(got) != 1 || got[0].Source != "src_mine" {
		t.Fatalf("exporters: %+v", got)
	}
	if _, err := e.do(owner, CmdEnableExport, m{"harness": "acme"}); exit(err) != domain.ExitConflict {
		t.Fatalf("enable over a hand-registered exporter: %v", err)
	}
}
