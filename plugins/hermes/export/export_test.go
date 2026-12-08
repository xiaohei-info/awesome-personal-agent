package export_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
)

func run(t *testing.T, stdin string) []byte {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	cmd := exec.Command("python3", "hermes-apa-export")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("exporter: %v\n%s", err, stderr.String())
	}
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// store makes a Hermes session store with the columns the exporter reads.
func store(t *testing.T, path string, rows func(exec func(string, ...any))) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	con, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	ex := func(q string, args ...any) {
		t.Helper()
		if _, err := con.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ex(`CREATE TABLE sessions (id TEXT PRIMARY KEY, source TEXT, title TEXT, display_name TEXT, started_at REAL NOT NULL, ended_at REAL, last_activity_at REAL)`)
	ex(`CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT, timestamp REAL NOT NULL,
		api_content TEXT, display_kind TEXT, _compressed_summary INTEGER NOT NULL DEFAULT 0)`)
	rows(ex)
}

// The exporter reads what was said (content, never api_content) in the owner's sessions of the home and of each
// profile, leaves out one-shot and cron sessions, notifications, compaction summaries and APA's background prompts,
// keeps one answer per turn, and the windows are accepted by the kernel (§9.3).
func TestHermesExportWindows(t *testing.T) {
	home := t.TempDir()
	ago := func(min int) float64 {
		return float64(time.Now().Add(-time.Duration(min)*time.Minute).UnixNano()) / 1e9
	}
	store(t, filepath.Join(home, "state.db"), func(ex func(string, ...any)) {
		ex(`INSERT INTO sessions (id, source, title, started_at, last_activity_at) VALUES ('s_cli', 'cli', '发版', ?, ?), ('s_cron', 'cron', 'c', ?, ?), ('s_one', 'oneshot', 'o', ?, ?),
			('s_run', 'cli', 'run', ?, ?)`, ago(90), ago(30), ago(90), ago(30), ago(90), ago(30), ago(90), ago(30))
		ex(`INSERT INTO messages (session_id, role, content, api_content, timestamp, display_kind) VALUES
			('s_cli', 'user', '周五之前把发版说明写完', '[APA 账本增量] INJECTED 周五之前把发版说明写完', ?, NULL),
			('s_cli', 'assistant', '我先看看', NULL, ?, NULL),
			('s_cli', 'tool', 'TOOL-OUTPUT', NULL, ?, NULL),
			('s_cli', 'assistant', '好的，记下了', NULL, ?, NULL),
			('s_cli', 'user', 'background task finished', NULL, ?, 'process_complete'),
			('s_cli', 'user', '[CONTEXT COMPACTION — REFERENCE ONLY] summary', NULL, ?, NULL),
			('s_cli', 'user', '你在子事项 itm_1 上自己完成工作', NULL, ?, NULL),
			('s_cron', 'user', '每日巡检', NULL, ?, NULL),
			('s_one', 'user', '一次性任务', NULL, ?, NULL),
			('s_run', 'user', '被标记的后台运行', NULL, ?, NULL)`,
			ago(60), ago(59), ago(58), ago(57), ago(56), ago(55), ago(54), ago(50), ago(50), ago(50))
	})
	// The plugin's headless wrapper marks APA's own runs under apa-state/headless.
	if err := os.MkdirAll(filepath.Join(home, "apa-state", "headless"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "apa-state", "headless", "s_run"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	store(t, filepath.Join(home, "profiles", "work", "state.db"), func(ex func(string, ...any)) {
		ex(`INSERT INTO sessions (id, source, display_name, started_at) VALUES ('s_tg', 'telegram', '群聊', ?)`, ago(40))
		ex(`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('s_tg', 'user', '明天上午开会', ?)`, ago(40))
	})

	cfg := `{"home":` + quote(home) + `}`
	out := run(t, `{"config":`+cfg+`,"cursor":null}`)
	evs, rejects := runner.ParseEvents(out, 16<<20)
	if len(rejects) != 0 || len(evs) != 2 {
		t.Fatalf("want the cli session and the profile's session: %+v\n%s", rejects, out)
	}
	for _, s := range []string{"INJECTED", "TOOL-OUTPUT", "我先看看", "background task", "CONTEXT COMPACTION", "子事项", "每日巡检", "一次性任务", "被标记的后台运行"} {
		if strings.Contains(string(out), s) {
			t.Fatalf("%q leaked: %s", s, out)
		}
	}
	by := map[string]runner.IngestEvent{}
	for _, ev := range evs {
		if ev.Type != domain.ConversationWindow {
			t.Fatalf("type %s", ev.Type)
		}
		by[ev.Headers[domain.HeaderSessionID].(string)] = ev
	}
	if c := by["s_cli"]; len(c.Items) != 2 || c.Items[0].Text != "周五之前把发版说明写完" || c.Items[1].Text != "好的，记下了" || c.Subject != "发版" {
		t.Fatalf("cli window: %+v", c)
	}
	if p := by["s_tg"]; len(p.Items) != 1 || p.Subject != "群聊" || !strings.HasPrefix(p.ID, "hermes:work:") {
		t.Fatalf("profile window: %+v", p)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var cur struct{ Cursor string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &cur); err != nil || cur.Cursor == "" {
		t.Fatalf("cursor line: %s", lines[len(lines)-1])
	}
	if again, _ := runner.ParseEvents(run(t, `{"config":`+cfg+`,"cursor":`+quote(cur.Cursor)+`}`), 16<<20); len(again) != 0 {
		t.Fatalf("second run repeated windows: %+v", again)
	}
}

// An answer belongs to the user turn before it: replies to notifications and to an assistant row before the owner's
// first turn neither leak nor replace the owner's last answer; the owner's own "[APA" text is kept (APA's injected
// blocks are the kernel's to strip); a session without a source is exported; an empty exclude list leaves nothing out;
// a session id that is not a plain file name is not looked up under the headless marks.
func TestHermesExportOwnerTurns(t *testing.T) {
	home := filepath.Join(t.TempDir(), "h #o%3Fme")
	ago := func(min int) float64 {
		return float64(time.Now().Add(-time.Duration(min)*time.Minute).UnixNano()) / 1e9
	}
	store(t, filepath.Join(home, "state.db"), func(ex func(string, ...any)) {
		ex(`INSERT INTO sessions (id, source, title, started_at, last_activity_at) VALUES ('s_null', NULL, '无来源', ?, ?), ('s_empty', '', '空来源', ?, ?),
			('../escape', 'cli', 'x', ?, ?)`, ago(90), ago(30), ago(90), ago(30), ago(90), ago(30))
		ex(`INSERT INTO messages (session_id, role, content, timestamp, display_kind) VALUES
			('s_null', 'assistant', 'ORPHAN 上一段的回答', ?, NULL),
			('s_null', 'user', '[APA] 这条是我自己写的', ?, NULL),
			('s_null', 'assistant', '收到，记下了', ?, NULL),
			('s_null', 'user', 'job finished', ?, 'internal_notification'),
			('s_null', 'assistant', 'AUTOMATED 通知回复', ?, NULL),
			('s_null', 'user', '[Cron] daily', ?, NULL),
			('s_null', 'assistant', 'AUTOMATED cron 回复', ?, NULL),
			('s_empty', 'user', '空来源的会话', ?, NULL),
			('../escape', 'user', '异常会话', ?, NULL)`,
			ago(60), ago(59), ago(58), ago(57), ago(56), ago(55), ago(54), ago(50), ago(50))
	})
	out := run(t, `{"config":{"home":`+quote(home)+`,"exclude_sources":[]},"cursor":null}`)
	evs, rejects := runner.ParseEvents(out, 16<<20)
	if len(rejects) != 0 {
		t.Fatalf("rejected: %+v\n%s", rejects, out)
	}
	by := map[string]runner.IngestEvent{}
	for _, ev := range evs {
		by[ev.Headers[domain.HeaderSessionID].(string)] = ev
	}
	if len(by) != 2 || len(by["s_empty"].Items) != 1 {
		t.Fatalf("want the sessions without a source and with an empty one: %s", out)
	}
	if it := by["s_null"].Items; len(it) != 2 || it[0].Text != "[APA] 这条是我自己写的" || it[1].Text != "收到，记下了" {
		t.Fatalf("window: %+v", it)
	}
	if strings.Contains(string(out), "AUTOMATED") || strings.Contains(string(out), "ORPHAN") {
		t.Fatalf("answers to left-out turns leaked: %s", out)
	}
	// With the default exclude list a session without a source is still the owner's.
	if evs, _ := runner.ParseEvents(run(t, `{"config":{"home":`+quote(home)+`},"cursor":null}`), 16<<20); len(evs) != 2 {
		t.Fatalf("default exclude list: %+v", evs)
	}
}
