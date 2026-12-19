//go:build e2e

package deliveryflow

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(f), "..", "..", "..")
}

// E2E-12 (blueprint §8.3) the red lines hold with flow 2.0: the redline check passes on the tree and still catches a
// kernel file of the flow engine that starts processes or names a harness; the deterministic executor plugin is named
// nowhere in the kernel or the packs; the crash drill's commit fault exists only in the test build of the store.
func TestE2E12RedLines(t *testing.T) {
	root := repoRoot(t)
	run := func(dir string) (string, int) {
		cmd := exec.Command("go", "run", "./tools/redline", dir)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := run("."); code != 0 || !strings.Contains(out, "redline: ok") {
		t.Fatalf("redline on the tree: exit %d\n%s", code, out)
	}
	bad := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(bad, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module github.com/xiaohei-info/awesome-personal-agent\n\ngo 1.24\n")
	write("kernel/proactive/flow/bad.go", "package flow\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	if out, code := run(bad); code != 1 || !strings.Contains(out, "kernel/proactive/flow/bad.go") {
		t.Fatalf("redline missed a process start in the flow engine: exit %d\n%s", code, out)
	}

	for _, dir := range []string{"kernel", "packs"} {
		prod := func(rel string) bool { return strings.HasSuffix(rel, "_test.go") }
		if hits := grep(t, filepath.Join(root, dir), "apa-verify", prod); len(hits) > 0 {
			t.Fatalf("%s names the deterministic executor plugin: %v", dir, hits)
		}
	}
	if hits := grep(t, filepath.Join(root, "kernel"), "APA_TEST_COMMIT_FAULT", func(rel string) bool { return strings.HasPrefix(rel, "store/fault_") }); len(hits) > 0 {
		t.Fatalf("the commit fault is reachable outside the store's test build: %v", hits)
	}
}

// grep lists the Go and YAML files under dir (relative paths) containing s, except those skip accepts.
func grep(t *testing.T, dir, s string, skip func(rel string) bool) []string {
	t.Helper()
	var hits []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !(strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".md")) {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if skip != nil && skip(filepath.ToSlash(rel)) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err == nil && bytes.Contains(b, []byte(s)) {
			hits = append(hits, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits
}
