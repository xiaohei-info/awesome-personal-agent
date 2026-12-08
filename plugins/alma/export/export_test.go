package export_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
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
	out, stderr, err := exporter(t, stdin)
	if err != nil {
		t.Fatalf("exporter: %v\n%s", err, stderr)
	}
	return out
}

func exporter(t *testing.T, stdin string) ([]byte, string, error) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	cmd := exec.Command("python3", "alma-apa-export")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.String(), err
}

// chatStore makes an Alma chat store with the columns the exporter reads.
func chatStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	con, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { con.Close() })
	for _, q := range []string{
		`CREATE TABLE chat_threads (id TEXT PRIMARY KEY, title TEXT NOT NULL, metadata TEXT DEFAULT '{}', is_incognito INTEGER DEFAULT 0, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE chat_messages (id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, message TEXT NOT NULL, metadata TEXT DEFAULT '{}', created_at TEXT NOT NULL)`,
	} {
		if _, err := con.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return con
}

func at(minAgo int) string {
	return time.Now().UTC().Add(-time.Duration(minAgo) * time.Minute).Format("2006-01-02T15:04:05.000Z")
}

func msg(role string, parts ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"id": "m", "role": role, "parts": parts})
	return string(b)
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// The exporter turns the owner's Alma conversations into conversation windows the kernel accepts, leaving out what
// is not the owner talking and Alma's own wrappers, keeping one answer per turn, and moving the cursor on (§9.3).
func TestAlmaExportWindows(t *testing.T) {
	db := filepath.Join(t.TempDir(), "chat_threads.db")
	con := chatStore(t, db)
	long := strings.Repeat("结论", 400)
	for _, q := range []string{
		`INSERT INTO chat_threads (id, title, metadata) VALUES ('t_main', '合同', '{}'), ('t_side', '旁路', '{"personalRun":{"runId":"r"}}'),
			('t_head', 'run', '{"headless":true}'), ('t_quiet', 'bot', '{}')`,
		`INSERT INTO chat_threads (id, title, is_incognito) VALUES ('t_inc', 'secret', 1)`,
	} {
		if _, err := con.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, thread, message, meta string, minAgo int) {
		t.Helper()
		if _, err := con.Exec(`INSERT INTO chat_messages (id, thread_id, message, metadata, created_at) VALUES (?, ?, ?, ?, ?)`, id, thread, message, meta, at(minAgo)); err != nil {
			t.Fatal(err)
		}
	}
	add("m1", "t_main", msg("user", text("帮我把合同发给小王")), `{"source":"app"}`, 60)
	add("m2", "t_main", msg("assistant", map[string]any{"type": "reasoning", "text": "THINKING"}, text("正在查")), `{}`, 59)
	add("m3", "t_main", msg("assistant", map[string]any{"type": "tool-Bash", "output": "TOOL-OUTPUT"}, text(long)), `{}`, 58)
	add("m4", "t_main", msg("user", text("<apa-push kind=\"reminder\">\n合同\n</apa-push>")), `{"source":"app","automated":true}`, 57)
	add("m5", "t_main", msg("user", text("<apa-wake run=\"r1\">\nx\n</apa-wake>")), `{"source":"thread-send"}`, 56)
	add("m6", "t_side", msg("user", text("[The user is replying to your (the assistant's) message id x. Quoted excerpt: 很长的引述]\n\n那就周五发\n<system-reminder>The user sent this in the main conversation.</system-reminder>")),
		`{"source":"dispatch","personalRunId":"r"}`, 50)
	add("m7", "t_head", msg("user", text("后台运行的提示词")), `{"source":"app"}`, 50)
	add("m8", "t_inc", msg("user", text("无痕")), `{"source":"app"}`, 50)
	add("m9", "t_quiet", msg("assistant", text("只有助手说话")), `{}`, 50)
	add("m10", "t_main", msg("user", text("太新的消息")), `{"source":"app"}`, 1)

	cfg := `{"db":` + strconvQuote(db) + `}`
	out := run(t, `{"config":`+cfg+`,"cursor":null}`)
	evs, rejects := runner.ParseEvents(out, 16<<20)
	if len(rejects) != 0 {
		t.Fatalf("the kernel rejects the windows: %+v\n%s", rejects, out)
	}
	byThread := map[string]runner.IngestEvent{}
	for _, ev := range evs {
		if ev.Type != domain.ConversationWindow {
			t.Fatalf("type %s", ev.Type)
		}
		byThread[ev.Headers[domain.HeaderSessionID].(string)] = ev
	}
	if len(byThread) != 2 {
		t.Fatalf("only the main and the side thread have the owner talking: %s", out)
	}
	main := byThread["t_main"]
	if len(main.Items) != 2 || main.Items[0].Text != "帮我把合同发给小王" || main.Items[1].Sender != "assistant" ||
		!strings.Contains(main.Items[1].Text, "…") || len([]rune(main.Items[1].Text)) > 410 {
		t.Fatalf("main window: %+v", main.Items)
	}
	if strings.Contains(string(out), "THINKING") || strings.Contains(string(out), "TOOL-OUTPUT") || strings.Contains(string(out), "正在查") || strings.Contains(string(out), "太新的消息") {
		t.Fatalf("reasoning, tools, progress or unsettled messages leaked: %s", out)
	}
	if side := byThread["t_side"]; len(side.Items) != 1 || side.Items[0].Text != "那就周五发" {
		t.Fatalf("side thread wrappers not removed: %+v", side.Items)
	}

	// The next run from the returned cursor exports nothing new.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var cur struct{ Cursor string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &cur); err != nil || cur.Cursor == "" {
		t.Fatalf("cursor line: %s", lines[len(lines)-1])
	}
	again := run(t, `{"config":`+cfg+`,"cursor":`+strconvQuote(cur.Cursor)+`}`)
	if evs, _ := runner.ParseEvents(again, 16<<20); len(evs) != 0 {
		t.Fatalf("second run repeated windows: %s", again)
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// An answer belongs to the user turn before it: the reply to a left-out automated turn neither leaks nor replaces the
// owner's last answer, and an assistant message before the stretch's first owner turn is left out too.
func TestAlmaExportSkipsAnswersToLeftOutTurns(t *testing.T) {
	// The path has characters that a SQLite URI would otherwise read as a query or an escape.
	db := filepath.Join(t.TempDir(), "a #b%3Fc", "chat_threads.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	con := chatStore(t, db)
	if _, err := con.Exec(`INSERT INTO chat_threads (id, title) VALUES ('t1', '周报')`); err != nil {
		t.Fatal(err)
	}
	for i, m := range []struct{ msg, meta string }{
		{msg("assistant", text("ORPHAN 上一段的回答")), `{}`},
		{msg("user", text("周报改成周四交")), `{"source":"app"}`},
		{msg("assistant", text("好，改到周四")), `{}`},
		{msg("user", text("<apa-push kind=\"reminder\">\n周报\n</apa-push>")), `{"source":"app","automated":true}`},
		{msg("assistant", text("AUTOMATED 已处理提醒")), `{}`},
		{msg("user", text("cron nudge")), `{"source":"cron"}`},
		{msg("assistant", text("AUTOMATED cron 回复")), `{}`},
	} {
		if _, err := con.Exec(`INSERT INTO chat_messages (id, thread_id, message, metadata, created_at) VALUES (?, 't1', ?, ?, ?)`,
			fmt.Sprintf("m%d", i), m.msg, m.meta, at(60-i)); err != nil {
			t.Fatal(err)
		}
	}
	out := run(t, `{"config":{"db":`+strconvQuote(db)+`},"cursor":null}`)
	evs, rejects := runner.ParseEvents(out, 16<<20)
	if len(rejects) != 0 || len(evs) != 1 {
		t.Fatalf("want one window: %+v\n%s", rejects, out)
	}
	if it := evs[0].Items; len(it) != 2 || it[0].Text != "周报改成周四交" || it[1].Text != "好，改到周四" {
		t.Fatalf("window: %+v", it)
	}
	if strings.Contains(string(out), "AUTOMATED") || strings.Contains(string(out), "ORPHAN") {
		t.Fatalf("answers to left-out turns leaked: %s", out)
	}
}

// A missing store fails at once with a short message on stderr, without creating a store or leaving a copy behind.
func TestAlmaExportMissingStore(t *testing.T) {
	db := filepath.Join(t.TempDir(), "nope", "chat_threads.db")
	out, stderr, err := exporter(t, `{"config":{"db":`+strconvQuote(db)+`},"cursor":null}`)
	if err == nil || len(out) != 0 || !strings.Contains(stderr, "chat store not found") || strings.Contains(stderr, "Traceback") {
		t.Fatalf("err %v, stdout %q, stderr %q", err, out, stderr)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("a store was created: %v", err)
	}
}
