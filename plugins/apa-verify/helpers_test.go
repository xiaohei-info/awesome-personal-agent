package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain doubles as the script run executes: with APA_VERIFY_HELPER set the test binary behaves as that script.
func TestMain(m *testing.M) {
	switch os.Getenv("APA_VERIFY_HELPER") {
	case "":
		os.Exit(m.Run())
	case "pass":
		fmt.Println("ok all good")
		os.Exit(0)
	case "fail":
		wd, _ := os.Getwd()
		fmt.Printf("=== RUN TestB\n--- FAIL: TestB (0.%02ds)\n    %s/b_test.go:12: error: got %d want 1 at %s\n--- FAIL: TestA (0.01s)\nFAIL\texample.com/pkg\t0.%03ds\n",
			time.Now().Nanosecond()%100, wd, time.Now().Nanosecond(), time.Now().Format(time.RFC3339Nano), time.Now().Nanosecond()%1000)
		os.Exit(1)
	case "sleep":
		time.Sleep(time.Minute)
	case "wt-echo":
		wd, _ := os.Getwd()
		in, _ := io.ReadAll(os.Stdin)
		b, _ := json.Marshal(map[string]any{"cwd": wd, "args": os.Args[1:], "stdin": string(in)})
		fmt.Println(string(b))
		if s := os.Getenv("APA_VERIFY_STDERR"); s != "" {
			fmt.Fprintln(os.Stderr, s)
		}
		code, _ := strconv.Atoi(os.Getenv("APA_VERIFY_EXIT"))
		os.Exit(code)
	case "wt-hold":
		wd, _ := os.Getwd()
		fmt.Printf("READY %s\n", wd)
		_, _ = io.ReadAll(os.Stdin)
		fmt.Println("DONE")
		os.Exit(0)
	case "wt-sig":
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
		fmt.Println("READY")
		s := <-ch
		fmt.Printf("CAUGHT %s\n", s)
		os.Exit(99)
	case "wt-wrap":
		os.Setenv("APA_VERIFY_HELPER", os.Getenv("APA_VERIFY_CHILD_HELPER"))
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
}

type cli struct {
	code     int
	out, err string
}

// last is the turn result: the last line of stdout.
func (c cli) last(t *testing.T) Result {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(c.out), "\n")
	var r Result
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &r); err != nil {
		t.Fatalf("exit %d, stdout %q, stderr %q: %v", c.code, c.out, c.err, err)
	}
	return r
}

func runCLI(args ...string) cli {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return cli{code, out.String(), errb.String()}
}

// isolate points the plugin's directories at a temporary APA home.
func isolate(t *testing.T) {
	t.Setenv("APA_HOME", t.TempDir())
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull} {
		t.Setenv(k, v)
	}
}

func writeInput(t *testing.T, in map[string]any) string {
	t.Helper()
	in["v"] = 1
	if in["flow_base"] != nil { // as the kernel writes it
		in["v"] = 2
	}
	if in["flow_bases"] != nil {
		in["v"] = 3
	}
	b, _ := json.Marshal(in)
	p := filepath.Join(t.TempDir(), "turn-input.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes file with content on the current branch of dir and returns the new head.
func commit(t *testing.T, dir, file, content, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, dir, "add", file)
	sh(t, dir, "commit", "-q", "-m", msg)
	return sh(t, dir, "rev-parse", "HEAD")
}

// newRepo makes an origin (bare) and a clone with main pushed; it returns both paths.
func newRepo(t *testing.T) (origin, clone string) {
	t.Helper()
	root := t.TempDir()
	origin, clone = filepath.Join(root, "origin.git"), filepath.Join(root, "clone")
	sh(t, root, "init", "-q", "--bare", "-b", "main", origin)
	sh(t, root, "clone", "-q", origin, clone)
	sh(t, clone, "checkout", "-q", "-b", "main")
	commit(t, clone, "README", "base\n", "base")
	sh(t, clone, "push", "-q", "origin", "main")
	return origin, clone
}
