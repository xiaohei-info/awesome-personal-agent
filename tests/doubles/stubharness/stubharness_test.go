package stubharness_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/stubharness"
)

var bin string

func TestMain(m *testing.M) {
	dir, _ := os.MkdirTemp("", "stubharness")
	bin = filepath.Join(dir, "stub-harness")
	if out, err := exec.Command("go", "build", "-o", bin, "./cmd/stub-harness").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.Exit(2)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	stdout string
	code   int
	dir    string
}

func run(t *testing.T, env []string, args ...string) result {
	t.Helper()
	dir := t.TempDir()
	var out bytes.Buffer
	code := stubharness.Run(args, append([]string{"PATH=" + os.Getenv("PATH")}, env...), dir, &out)
	return result{out.String(), code, dir}
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return l[len(l)-1]
}

func readEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "stub-harness-env.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// flow-env-baseline: 环境变量写入运行目录。
func TestRecordsEnvironmentInRunDir(t *testing.T) {
	r := run(t, []string{"ACC_SECRET=leak", "APA_HOME=/h", "STUB_HARNESS_MODE=exit1"}, "prompt")
	env := readEnv(t, r.dir)
	if env["ACC_SECRET"] != "leak" || env["APA_HOME"] != "/h" {
		t.Fatalf("env not recorded: %v", env)
	}
	if _, ok := env["APA_AGENT"]; ok {
		t.Fatal("recorded a variable that was not passed")
	}
}

// flow-agent-cascade: 模式 1，调 CLI 回执后退出；回执命令真被执行且继承运行环境。
func TestReceiptModeInvokesCLIAndExitsZero(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "receipt.txt")
	cli := filepath.Join(dir, "fakecli.sh")
	os.WriteFile(cli, []byte("#!/bin/sh\necho \"$APA_AGENT $*\" > "+marker+"\n"), 0o755)
	r := run(t, []string{"APA_AGENT=r7", "STUB_HARNESS_RECEIPT_CMD=" + cli + " report item-1 --outcome done"}, "do it")
	if r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	got, _ := os.ReadFile(marker)
	if strings.TrimSpace(string(got)) != "r7 report item-1 --outcome done" {
		t.Fatalf("receipt cmd result %q", got)
	}
	var sum map[string]string
	if err := json.Unmarshal([]byte(lastLine(r.stdout)), &sum); err != nil || sum["session_id"] == "" {
		t.Fatalf("stdout tail must carry session id: %q", r.stdout)
	}
}

func TestReceiptModeFailsLoudlyWhenCLIFails(t *testing.T) {
	r := run(t, []string{"STUB_HARNESS_RECEIPT_CMD=false"}, "x")
	if r.code == 0 {
		t.Fatal("must not pretend receipt succeeded")
	}
	r = run(t, nil, "x") // 未配置回执命令
	if r.code == 0 {
		t.Fatal("receipt mode without command must fail")
	}
}

// 模式 2：不回执退出，也不写摘要。
func TestNoReceiptExitsZeroWithoutSummary(t *testing.T) {
	r := run(t, []string{"STUB_HARNESS_MODE=no-receipt"}, "x")
	if r.code != 0 || strings.Contains(r.stdout, "session_id") {
		t.Fatalf("code=%d stdout=%q", r.code, r.stdout)
	}
}

// 模式 3：退出码 1。
func TestExitOne(t *testing.T) {
	if r := run(t, []string{"STUB_HARNESS_MODE=exit1"}, "x"); r.code != 1 {
		t.Fatalf("exit %d", r.code)
	}
}

// 模式 5：只在 stdout 末段写结构化摘要，不调 CLI。
func TestSummaryOnlyWritesStructuredTail(t *testing.T) {
	r := run(t, []string{"STUB_HARNESS_MODE=summary-only", "STUB_HARNESS_SESSION_ID=s-42", "STUB_HARNESS_RECEIPT_CMD=false"}, "x")
	if r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	var sum map[string]string
	if err := json.Unmarshal([]byte(lastLine(r.stdout)), &sum); err != nil {
		t.Fatalf("tail not json: %q", r.stdout)
	}
	if sum["session_id"] != "s-42" || sum["outcome"] != "done" {
		t.Fatalf("summary %v", sum)
	}
}

// 提示词中的开关优先于环境开关（按提示词切换行为）。
func TestPromptSwitchOverridesEnv(t *testing.T) {
	r := run(t, []string{"STUB_HARNESS_MODE=exit1"}, "template ... STUB_MODE=no-receipt ... item-1")
	if r.code != 0 {
		t.Fatalf("prompt switch ignored, exit %d", r.code)
	}
}

func TestUnknownModeRejected(t *testing.T) {
	if r := run(t, []string{"STUB_HARNESS_MODE=bogus"}, "x"); r.code != 2 {
		t.Fatalf("exit %d", r.code)
	}
}

// 模式 4：挂起不退出，直到被杀；可派生子进程并记录其 pid。
func TestHangUntilKilledAndSpawnsChild(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(bin, "x")
	cmd.Dir = dir
	cmd.Env = []string{"STUB_HARNESS_MODE=hang", "STUB_HARNESS_SPAWN_CHILD=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	var child int
	for i := 0; i < 100 && child == 0; i++ {
		if b, err := os.ReadFile(filepath.Join(dir, "stub-harness-child.pid")); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if child == 0 || syscall.Kill(child, 0) != nil {
		t.Fatalf("child not running: %d", child)
	}
	select {
	case err := <-done:
		t.Fatalf("hang mode exited: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("not killable")
	}
}

func TestHangForBoundedThenExits(t *testing.T) {
	start := time.Now()
	r := run(t, []string{"STUB_HARNESS_MODE=hang", "STUB_HARNESS_HANG_FOR=200ms"}, "x")
	if r.code != 0 || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("code=%d elapsed=%v", r.code, time.Since(start))
	}
}

// 提示词开关 STUB_MODE=hang 时派生的子进程也必须挂起，且不得触发回执。
func TestPromptHangChildStaysAliveAndNeverReceipts(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "receipt.txt")
	cli := filepath.Join(dir, "cli.sh")
	os.WriteFile(cli, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	cmd := exec.Command(bin, "template STUB_MODE=hang item-1")
	cmd.Dir = dir
	cmd.Env = []string{"STUB_HARNESS_SPAWN_CHILD=1", "STUB_HARNESS_RECEIPT_CMD=" + cli}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait()
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	var child int
	for i := 0; i < 100 && child == 0; i++ {
		if b, err := os.ReadFile(filepath.Join(dir, "stub-harness-child.pid")); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if child == 0 {
		t.Fatal("no child pid")
	}
	time.Sleep(500 * time.Millisecond)
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(child) + "/stat")
	if err != nil || strings.Contains(string(stat), ") Z ") {
		t.Fatalf("child exited or is zombie: %v %s", err, stat)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("child triggered a receipt")
	}
}

// flow-report-links: 回执命令带上每个 --link，空项跳过；不设时命令不变。
func TestReceiptAppendsEveryLink(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "args.txt")
	cli := filepath.Join(dir, "cli.sh")
	os.WriteFile(cli, []byte("#!/bin/sh\necho \"$*\" > "+marker+"\n"), 0o755)
	r := run(t, []string{"STUB_HARNESS_RECEIPT_CMD=" + cli + " report i --outcome done", "STUB_HARNESS_RECEIPT_LINKS=a://x, b://y,,"}, "x")
	got, _ := os.ReadFile(marker)
	if r.code != 0 || strings.TrimSpace(string(got)) != "report i --outcome done --link a://x --link b://y" {
		t.Fatalf("code=%d args=%q", r.code, got)
	}
}

// flow-chat-dispose / flow-wb-env: 四种入口的会话类型随回执命令的环境发出、会话以 --session 放在命令行上；未选入口时都不加。
func TestEntriesReportSessionKind(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"terminal", []string{"STUB_HARNESS_ENTRY=terminal"}, "direct"},
		{"dm", []string{"STUB_HARNESS_ENTRY=dm"}, "direct"},
		{"group", []string{"STUB_HARNESS_ENTRY=group"}, "group"},
		{"listed platform", []string{"STUB_HARNESS_ENTRY=listed"}, "direct"},
		{"listed platform + group chat stays group", []string{"STUB_HARNESS_ENTRY=listed", "STUB_HARNESS_CHAT_TYPE=group"}, "group"},
		{"dm without sender", []string{"STUB_HARNESS_ENTRY=dm", "STUB_HARNESS_SENDER=", "STUB_HARNESS_PLATFORM=webhook"}, "direct"},
		{"non-chat platform", []string{"STUB_HARNESS_PLATFORM=webhook"}, "unknown"},
		{"not set", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "kind.txt")
			cli := filepath.Join(dir, "cli.sh")
			os.WriteFile(cli, []byte("#!/bin/sh\necho \"$APA_SESSION_KIND|$*\" > "+marker+"\n"), 0o755)
			r := run(t, append([]string{"STUB_HARNESS_RECEIPT_CMD=" + cli}, c.env...), "x")
			got, _ := os.ReadFile(marker)
			want := c.want + "|--session stub-session-1"
			if c.want == "" {
				want = "|"
			}
			if r.code != 0 || strings.TrimSpace(string(got)) != want {
				t.Fatalf("code=%d got %q want %q", r.code, got, want)
			}
		})
	}
}

func fakeAPA(t *testing.T, dir string) (bin, rec string) {
	t.Helper()
	rec = filepath.Join(dir, "apa-args.txt")
	bin = filepath.Join(dir, "apa.sh")
	os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+rec+"\n"), 0o755)
	return
}

func briefRun(t *testing.T, mode string) (result, string, string) {
	t.Helper()
	dir := t.TempDir()
	apa, rec := fakeAPA(t, t.TempDir())
	mat := `{"materials":[{"name":"schedule","body":"{\"schedule\":[{\"title\":\"周会\"},{\"title\":\"评审\"}]}"},{"name":"digest","body":"{\"digest\":[]}"},{"name":"instance_params","body":"{\"schedule\":\"x\"}"}]}`
	os.WriteFile(filepath.Join(dir, "materials.json"), []byte(mat), 0o600)
	os.WriteFile(filepath.Join(dir, "instruction.txt"), []byte("要求"), 0o600)
	os.WriteFile(filepath.Join(dir, "src-1.txt"), []byte("原文"), 0o600)
	save := filepath.Join(t.TempDir(), "saved")
	env := []string{"STUB_HARNESS_RUN_DIR=" + dir, "STUB_HARNESS_APA=" + apa, "STUB_HARNESS_SAVE_DIR=" + save}
	var out bytes.Buffer
	code := stubharness.Run([]string{"write itm_ab12 STUB_MODE=" + mode}, append([]string{"PATH=" + os.Getenv("PATH")}, env...), t.TempDir(), &out)
	return result{out.String(), code, dir}, save, rec
}

// flow-brief-material: 读资料与原文文件、保存副本、按段写回 sections。
func TestBriefReadsMaterialsSavesFilesAndWritesSections(t *testing.T) {
	r, save, rec := briefRun(t, "brief")
	if r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	for _, n := range []string{"materials.json", "instruction.txt", "src-1.txt"} {
		if _, err := os.Stat(filepath.Join(save, n)); err != nil {
			t.Fatalf("not saved: %s", n)
		}
	}
	args, _ := os.ReadFile(rec)
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if len(lines) < 4 || strings.Join(lines[:3], " ") != "item update itm_ab12" || lines[3] != "--spec" {
		t.Fatalf("apa args %q", args)
	}
	var spec struct {
		Period   string
		Sections []map[string]string
	}
	if err := json.Unmarshal([]byte(lines[4]), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Period == "" || len(spec.Sections) != 2 ||
		spec.Sections[0]["title"] != "schedule" || spec.Sections[0]["body"] != "周会；评审" ||
		spec.Sections[1]["title"] != "digest" || spec.Sections[1]["body"] != "无" {
		t.Fatalf("spec %s", lines[4])
	}
	if lastLine(r.stdout) == "" || !strings.Contains(r.stdout, "session_id") {
		t.Fatalf("no summary: %q", r.stdout)
	}
}

// brief-period 只写 period，不带 sections。
func TestBriefPeriodOnlyOmitsSections(t *testing.T) {
	r, _, rec := briefRun(t, "brief-period")
	args, _ := os.ReadFile(rec)
	if r.code != 0 || !strings.Contains(string(args), `"period"`) || strings.Contains(string(args), "sections") {
		t.Fatalf("code=%d args=%q", r.code, args)
	}
}

func TestBriefFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	if r := run(t, []string{"STUB_HARNESS_RUN_DIR=" + dir, "STUB_HARNESS_MODE=brief"}, "x"); r.code == 0 {
		t.Fatal("missing materials must fail")
	}
	os.WriteFile(filepath.Join(dir, "materials.json"), []byte(`{"materials":[]}`), 0o600)
	if r := run(t, []string{"STUB_HARNESS_RUN_DIR=" + dir, "STUB_HARNESS_MODE=brief"}, "no item"); r.code == 0 {
		t.Fatal("missing item/apa must fail")
	}
	apa := filepath.Join(dir, "bad.sh")
	os.WriteFile(apa, []byte("#!/bin/sh\nexit 9\n"), 0o755)
	if r := run(t, []string{"STUB_HARNESS_RUN_DIR=" + dir, "STUB_HARNESS_MODE=brief", "STUB_HARNESS_APA=" + apa, "STUB_HARNESS_ITEM=itm_1"}, "x"); r.code == 0 {
		t.Fatal("apa failure must surface")
	}
}

// feedRun runs a feed mode on a material with two interests and returns the spec written back.
func feedRun(t *testing.T, mode string, env ...string) (int, map[string]any) {
	t.Helper()
	dir := t.TempDir()
	apa, rec := fakeAPA(t, t.TempDir())
	mat := `{"materials":[{"name":"interests","body":"{\"interests\":[{\"id\":\"itm_a1\",\"title\":\"Rust\",\"earlier\":[]},{\"id\":\"itm_b2\",\"title\":\"Zig\",\"earlier\":[]}],\"blocked_topics\":[]}"}]}`
	os.WriteFile(filepath.Join(dir, "materials.json"), []byte(mat), 0o600)
	var out bytes.Buffer
	code := stubharness.Run([]string{"写回事项 itm_ed01 STUB_MODE=" + mode},
		append([]string{"PATH=" + os.Getenv("PATH"), "STUB_HARNESS_RUN_DIR=" + dir, "STUB_HARNESS_APA=" + apa}, env...), t.TempDir(), &out)
	args, _ := os.ReadFile(rec)
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	spec := map[string]any{}
	if len(lines) > 4 && strings.Join(lines[:3], " ") == "item update itm_ed01" {
		json.Unmarshal([]byte(lines[4]), &spec)
	}
	return code, spec
}

// feed checks every interest of the batch with one article and puts the notice on the first; the variant spells the
// same link differently.
func TestFeedWritesCheckedSectionsAndOneNotice(t *testing.T) {
	code, spec := feedRun(t, "feed")
	secs, _ := spec["sections"].([]any)
	notice, _ := spec["notice"].(map[string]any)
	if code != 0 || len(secs) != 2 || fmt.Sprint(spec["checked"]) != "[itm_a1 itm_b2]" || notice["section"] != stubharness.FeedArticle("Rust") ||
		notice["source"] != stubharness.FeedLink("itm_a1", false) || notice["priority"] != "time_sensitive" {
		t.Fatalf("code=%d spec=%v", code, spec)
	}
	if _, spec := feedRun(t, "feed", "STUB_HARNESS_FEED_VARIANT=1", "STUB_HARNESS_FEED_PRIORITY=ordinary"); spec["notice"].(map[string]any)["source"] != stubharness.FeedLink("itm_a1", true) ||
		spec["notice"].(map[string]any)["priority"] != "ordinary" {
		t.Fatalf("variant spec=%v", spec)
	}
}

// feed-unable lists every interest as unable; feed-invalid cites a non-http link.
func TestFeedUnableAndInvalid(t *testing.T) {
	if code, spec := feedRun(t, "feed-unable"); code != 0 || fmt.Sprint(spec["unable"]) != "[itm_a1 itm_b2]" || fmt.Sprint(spec["checked"]) != "[]" {
		t.Fatalf("unable: code=%d spec=%v", code, spec)
	}
	_, spec := feedRun(t, "feed-invalid")
	if src := fmt.Sprint(spec["sections"]); !strings.Contains(src, "ftp://") {
		t.Fatalf("invalid: spec=%v", spec)
	}
}
