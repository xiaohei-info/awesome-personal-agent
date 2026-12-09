package registry

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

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

// Confirmed declarations with conversation_export get their exporter source enabled by default (normal handling mode;
// conversation.window routes to the built-in daily review by event type). Unconfirmed declarations register nothing,
// and disabling the source afterwards is respected on subsequent runs of EnsureExporters.
func TestEnsureExportersAutoEnablesConfirmedDeclarations(t *testing.T) {
	e := setupExport(t)
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	worker := e.bearer(t, auth.Worker)
	if _, err := e.do(worker, "executor.declare", exportDecl()); err != nil {
		t.Fatal(err)
	}
	if n, err := EnsureExporters(bg, e.st, now); err != nil || n != 0 {
		t.Fatalf("pending declaration must not auto-register: n=%d err=%v", n, err)
	}
	if _, err := e.do(owner, "executor.confirm", m{"harness": "acme", "rev": 1}); err != nil {
		t.Fatal(err)
	}
	if n, err := EnsureExporters(bg, e.st, now); err != nil || n != 1 {
		t.Fatalf("EnsureExporters after confirm: n=%d err=%v", n, err)
	}
	s := e.get(t, "src_acme_conversations")
	if s.Type != domain.SourceScript || s.Command != "acme-apa-export" || s.Schedule != "1h" || s.Timeout != ExportTimeout ||
		s.HandlingMode != domain.HandlingNormal || !s.Enabled || s.Name != domain.T("Acme 对话", "Acme conversations") {
		t.Fatalf("registered source: %+v", s)
	}
	got := e.exporters(t)
	if len(got) != 1 || got[0].Source != s.ID || !got[0].Enabled {
		t.Fatalf("exporters: %+v", got)
	}
	// Idempotent: calling again registers nothing.
	if n, err := EnsureExporters(bg, e.st, now); err != nil || n != 0 {
		t.Fatalf("second EnsureExporters: n=%d err=%v", n, err)
	}
	// If the owner disables the source, EnsureExporters leaves it disabled and does not register a second copy.
	if _, err := e.do(owner, CmdSetEnabled, m{"id": s.ID, "enabled": false}); err != nil {
		t.Fatal(err)
	}
	if n, err := EnsureExporters(bg, e.st, now); err != nil || n != 0 {
		t.Fatalf("EnsureExporters after disable: n=%d err=%v", n, err)
	}
	if got := e.exporters(t); len(got) != 1 || got[0].Source != s.ID || got[0].Enabled {
		t.Fatalf("disabled exporter must stay disabled: %+v", got)
	}
}

// A hand-registered script running the same exporter program counts as already running, so EnsureExporters does not duplicate it.
func TestHandRegisteredExporterCountsAsEnabled(t *testing.T) {
	e := setupExport(t)
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	if _, err := e.do(owner, "executor.register", exportDecl()); err != nil {
		t.Fatal(err)
	}
	hand := m{"id": "src_mine", "type": "script", "command": "python3 /opt/plugins/acme/export/acme-apa-export", "schedule": "1h", "timeout": 60}
	if _, err := e.do(owner, CmdRegisterExec, hand); err != nil {
		t.Fatal(err)
	}
	if got := e.exporters(t); len(got) != 1 || got[0].Source != "src_mine" || !got[0].Enabled {
		t.Fatalf("exporters: %+v", got)
	}
	if n, err := EnsureExporters(bg, e.st, now); err != nil || n != 0 {
		t.Fatalf("EnsureExporters over hand-registered exporter: n=%d err=%v", n, err)
	}
}

// Multi-word exporter commands (with an interpreter) only match identical command tokens.
func TestExporterWithInterpreterIgnoresUnrelatedScripts(t *testing.T) {
	e := setupExport(t)
	d := exportDecl()
	d["conversation_export"].(m)["command"] = "python3 /opt/acme/export.py"
	if _, err := e.do(owner, "executor.register", d); err != nil {
		t.Fatal(err)
	}
	other := m{"id": "src_job", "type": "script", "command": "python3 /opt/unrelated/job.py", "schedule": "1h", "timeout": 60}
	if _, err := e.do(owner, CmdRegisterExec, other); err != nil {
		t.Fatal(err)
	}
	if got := e.exporters(t); len(got) != 1 || got[0].Source != "" {
		t.Fatalf("an unrelated script must not count as the exporter: %+v", got)
	}
	same := m{"id": "src_mine", "type": "script", "command": "python3  /opt/acme/export.py", "schedule": "1h", "timeout": 60}
	if _, err := e.do(owner, CmdRegisterExec, same); err != nil {
		t.Fatal(err)
	}
	if got := e.exporters(t); got[0].Source != "src_mine" {
		t.Fatalf("the same command counts as enabled: %+v", got)
	}
}

// Legacy sources with handling_mode='daily_review' are normalized on read and cleared by ClearDailyReviewHandling;
// setting handling_mode='daily_review' via command is rejected.
func TestDailyReviewHandlingModeRetired(t *testing.T) {
	e := setupExport(t)
	if _, err := e.do(owner, CmdRegisterExec, m{"id": "src_conv", "type": "script", "command": "acme-apa-export", "schedule": "1h", "timeout": 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(owner, CmdSetHandling, m{"id": "src_conv", "mode": "daily_review"}); exit(err) != domain.ExitUsage {
		t.Fatalf("setting retired daily_review handling mode must fail with usage error: %v", err)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE sources_registry_source SET handling_mode = 'daily_review' WHERE id = 'src_conv'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, "src_conv"); got.HandlingMode != domain.HandlingNormal {
		t.Fatalf("legacy daily_review must normalize to normal on read, got %q", got.HandlingMode)
	}
	if n, err := ClearDailyReviewHandling(bg, e.st); err != nil || n != 1 {
		t.Fatalf("ClearDailyReviewHandling: n=%d err=%v", n, err)
	}
	if n, err := ClearDailyReviewHandling(bg, e.st); err != nil || n != 0 {
		t.Fatalf("second ClearDailyReviewHandling must be idempotent: n=%d err=%v", n, err)
	}
}
