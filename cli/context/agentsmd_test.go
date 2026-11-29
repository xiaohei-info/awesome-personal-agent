package context

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// 上报检出根目录 AGENTS.md 的 origin 与 hash（子目录里也一样）；没有文件报 missing；不在检出里什么都不带。
func TestReportAgentsMD(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "remote", "add", "origin", "https://example.com/acme/app.git")
	sub := filepath.Join(dir, "pkg", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	reportAgentsMD(q, sub)
	if q.Get("agents_md_repo") != "https://example.com/acme/app.git" || q.Get("agents_md_missing") != "1" || q.Has("agents_md_hash") {
		t.Fatalf("missing file: %v", q)
	}
	content := "# AGENTS.md\n\n- 规则  \n"
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	q = url.Values{}
	reportAgentsMD(q, sub)
	if q.Get("agents_md_hash") != agentsmd.FileHash(content) || q.Has("agents_md_missing") {
		t.Fatalf("hash: %v", q)
	}
	q = url.Values{}
	reportAgentsMD(q, t.TempDir())
	if len(q) != 0 {
		t.Fatalf("outside a checkout nothing is reported: %v", q)
	}
}
