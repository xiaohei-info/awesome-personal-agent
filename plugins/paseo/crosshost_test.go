package paseo_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// stubPaseo plays the paseo CLI: it records each call's arguments (NUL-separated) and answers run, ls and logs.
const stubPaseo = `#!/bin/sh
n=$(ls "$STUB_LOG" | grep -c '^paseo-')
for a in "$@"; do printf '%s\0' "$a"; done > "$STUB_LOG/paseo-$n"
[ "$1" = "--host" ] && shift 2
case "$1" in
run) echo '{"agentId": "a1", "status": "idle"}';;
ls) echo '[{"id": "a1", "status": "idle", "createdAt": "2026-12-19T00:00:00Z"}]';;
logs) cat "$STUB_LOG/logs.json";;
*) echo '{}';;
esac
`

// stubSSH plays the far machine: it runs the remote command in a shell whose home is REMOTE_HOME.
const stubSSH = `#!/bin/sh
while [ "$1" = "-o" ]; do shift 2; done
echo "$1" >> "$STUB_LOG/ssh"
shift
cd "$REMOTE_HOME" && HOME="$REMOTE_HOME" exec sh -c "$*"
`

// stubAPA records that something called apa: a cross-host run must never need it.
const stubAPA = `#!/bin/sh
echo "$*" >> "$STUB_LOG/apa-called"
exit 1
`

// A cross-host flow turn through the real paseo-apa with no APA key anywhere (engineering norms M4): the command comes
// from the shipped declaration through the kernel's Target.Build (the prompt by --apa-prompt-file, never inline);
// launch syncs report-schema.json and materials/** whole to the far machine, rewrites their paths in the prompt, puts
// the over-64 KB prompt in a file there behind a short bootstrap prompt, and keeps --output-schema local; await reads the
// agent's last message back to the last complete result, which the kernel's ObjectOf finds and the offline validator
// takes. Nothing calls apa, and no APA address, token or key file exists in the environment.
func TestCrossHostLaunchThroughWrapperWithoutKeys(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	wrapper, err := filepath.Abs("paseo-apa")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home, remoteHome, stubs, logs := filepath.Join(root, "home"), filepath.Join(root, "far"), filepath.Join(root, "bin"), filepath.Join(root, "log")
	for _, d := range []string{home, remoteHome, stubs, logs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"paseo": stubPaseo, "ssh": stubSSH, "apa": stubAPA} {
		if err := os.WriteFile(filepath.Join(stubs, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(root, "paseo-apa.json")
	if err := os.WriteFile(cfg, []byte(`{"remote_cwd": {"machine-a:6767": "/srv/far"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The run directory as APA leaves it for a cross-host turn: the prompt, the result schema and the companion files.
	runDir := filepath.Join(root, "runs", "run_1")
	files := map[string][]byte{
		executors.ReportSchemaFile:          flow.ResultSchema(nil),
		"materials/plan-units.json":         []byte(`{"flow":"itm_f","rev":1,"units":[{"id":"u1","item":"itm_u1","title":"t","state":"running"}]}`),
		"materials/validation-context.json": []byte(`{"v":1,"step":"review"}`),
		"materials/mat_design.md":           []byte("DESIGN-HEAD\n" + strings.Repeat("设计正文。", 20000) + "\nDESIGN-TAIL\n"),
		"materials/sub/prior-findings.json": []byte(`{"gates":["gate:findings_clear"]}`),
	}
	prompt := "Read " + filepath.Join(runDir, "materials", "mat_design.md") + " and " + filepath.Join(runDir, "materials", "plan-units.json") +
		"; the result schema is " + filepath.Join(runDir, executors.ReportSchemaFile) + ".\n" + strings.Repeat("protocol line\n", 6000) + "PROMPT-TAIL\n"
	files[executors.PromptFileName] = []byte(prompt)
	for rel, body := range files {
		p := filepath.Join(runDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(prompt) <= 64<<10 {
		t.Fatalf("the prompt must be over 64 KB to be offloaded: %d", len(prompt))
	}

	// The launch and await commands, as the kernel builds them from the shipped declaration for a cross-host turn.
	raw, err := os.ReadFile("declaration.example.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := executors.ParseDeclaration(raw)
	if err != nil {
		t.Fatal(err)
	}
	far := d.Executors[1]
	if far.Kind != "remote-agent" {
		t.Fatalf("the example's second executor is %s, want remote-agent", far.Kind)
	}
	target := executors.Target{Entry: executors.Entry{Executor: far}, Record: executors.Record{Harness: d.Harness, Rev: 1, State: executors.StateActive, Declaration: d},
		Key: d.Harness, Access: "edit", Runner: executors.RunnerTask, Remote: true}
	built, err := target.Build(policy.Default(), executors.Spec{RunID: "run_1", RunDir: runDir, Prompt: prompt, PromptFile: true, ReportSchema: true, Item: "itm_f"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range built.Command {
		if a == prompt || len(a) >= 64<<10 {
			t.Fatalf("the prompt travels in APA's own argv (%d bytes)", len(a))
		}
	}

	env := []string{"PATH=" + stubs + string(os.PathListSeparator) + filepath.Dir(py) + string(os.PathListSeparator) + "/usr/bin:/bin",
		"HOME=" + home, "PASEO_APA_CONFIG=" + cfg, "STUB_LOG=" + logs, "REMOTE_HOME=" + remoteHome}
	run := func(argv []string) (string, string) {
		t.Helper()
		cmd := exec.Command(py, append([]string{"-I", wrapper}, argv[1:]...)...)
		cmd.Env = env
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v\n%s", argv[1:3], err, errb.String())
		}
		return out.String(), errb.String()
	}
	run(built.Command)

	// The companion files arrived whole on the far machine; the prompt is there with its paths rewritten.
	remoteRun := filepath.Join(remoteHome, ".apa", "runs", "run_1")
	for rel, body := range files {
		if rel == executors.PromptFileName {
			continue
		}
		got, err := os.ReadFile(filepath.Join(remoteRun, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, body) {
			t.Errorf("%s on the far machine: %d bytes (want %d), %v", rel, len(got), len(body), err)
		}
	}
	remotePrompt, err := os.ReadFile(filepath.Join(remoteRun, executors.PromptFileName))
	if err != nil {
		t.Fatal(err)
	}
	rp := string(remotePrompt)
	if strings.Contains(rp, runDir) || !strings.Contains(rp, filepath.Join(remoteRun, "materials", "mat_design.md")) ||
		!strings.Contains(rp, filepath.Join(remoteRun, executors.ReportSchemaFile)) || !strings.HasSuffix(rp, "PROMPT-TAIL\n") {
		t.Errorf("the prompt on the far machine is not whole with its paths rewritten:\n%.300s", rp)
	}
	argv := paseoCall(t, logs, "run")
	last := ""
	for i, a := range argv {
		if len(a) >= 64<<10 {
			t.Errorf("paseo got a %d-byte argument", len(a))
		}
		if a == "--output-schema" && argv[i+1] != filepath.Join(runDir, executors.ReportSchemaFile) {
			t.Errorf("--output-schema is %s, want the local schema", argv[i+1])
		}
		if strings.HasPrefix(a, "--apa-") {
			t.Errorf("paseo got the wrapper's flag %s", a)
		}
		if strings.Contains(a, "too long to pass on the command line") {
			last = a
		}
	}
	if !strings.Contains(last, filepath.Join(remoteRun, executors.PromptFileName)) {
		t.Errorf("paseo did not get the bootstrap prompt pointing at the far prompt file: %q", last)
	}

	// await reads the agent's last message back to the last complete result, which the kernel takes.
	result := `{"conclusion": "again", "summary": "F2 is still open", "progress": {"progressed": true, "actions": ["review"]},
		"reviewed_commit": "abc1234", "findings": [{"id": "F2", "severity": "blocker", "status": "open", "evidence": "kernel/x.go:42 still double-charges"}]}`
	message := "Checked the fix. A draft first: {\"conclusion\": \"advance\", \"summary\": \"draft\"}\nFinal:\n```json\n" + result + "\n```\nDone } here."
	logsJSON, _ := json.Marshal(map[string]any{"items": []map[string]string{{"type": "assistant_message", "text": message}}})
	if err := os.WriteFile(filepath.Join(logs, "logs.json"), logsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _ := run(built.Await)
	got, ok := executors.ObjectOf([]byte(out), "conclusion", "summary")
	if !ok {
		t.Fatalf("the kernel finds no result in await's output:\n%s", out)
	}
	var r flow.Result
	if err := json.Unmarshal(got, &r); err != nil || r.Conclusion != flow.ResAgain || len(r.Findings) != 1 || r.Findings[0].ID != "F2" {
		t.Fatalf("await handed back the wrong object %s: %v", got, err)
	}
	ctx := flow.OfflineValidationContext{V: flow.ValidationContextVersion, Step: "review", Pass: []string{packs.GateFindingsClear}, ReportSchema: flow.ResultSchema(nil)}
	if errs := flow.ValidateOffline(ctx, got); len(errs) != 0 {
		t.Fatalf("the result await handed back is refused: %v", errs)
	}

	if b, err := os.ReadFile(filepath.Join(logs, "apa-called")); err == nil {
		t.Fatalf("a cross-host run called apa: %s", b)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "APA_URL=") || strings.HasPrefix(kv, "APA_TOKEN=") {
			t.Fatalf("an APA address or token in the environment: %s", kv)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(home, ".apa")); len(entries) != 0 {
		t.Fatalf("files under ~/.apa on the APA side's home: %v", entries)
	}
}

// paseoCall is the arguments of the first recorded paseo call whose subcommand is sub.
func paseoCall(t *testing.T, logs, sub string) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(logs, "paseo-*"))
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		s := argv
		if len(s) > 2 && s[0] == "--host" {
			s = s[2:]
		}
		if len(s) > 0 && s[0] == sub {
			return argv
		}
	}
	t.Fatalf("no paseo %s call recorded", sub)
	return nil
}
