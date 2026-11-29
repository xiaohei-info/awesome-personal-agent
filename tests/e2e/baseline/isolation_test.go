//go:build e2e

package baseline

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestInheritedRunEnvCannotReachLive 复现 2026-11-29 的事故：测试进程继承了委派运行的 APA_RUN_CONTEXT 与 PATH 上的运行标记，
// CLI 按运行上下文改连"线上"并带运行凭据，`apa declare` 把桩声明写进了线上账本。这里用一个记数的假线上代替真线上：
// 带着这些变量建好环境（其中 OpenDelegateTier 正是那次的 apa declare），假线上一次请求也不能收到。
func TestInheritedRunEnvCannotReachLive(t *testing.T) {
	var hits atomic.Int32
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer live.Close()
	dir := t.TempDir()
	ctx, _ := json.Marshal(map[string]string{"run": "run_live", "url": live.URL, "token": "live-run-token", "project": "prj_live"})
	rc := filepath.Join(dir, "run_live")
	if err := os.WriteFile(rc, ctx, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APA_RUN_CONTEXT", rc)
	t.Setenv("APA_RUN", "run_live")
	t.Setenv("APA_URL", live.URL)
	t.Setenv("APA_TOKEN", "live-run-token")
	t.Setenv("PATH", filepath.Join(dir, ".apa-run")+string(os.PathListSeparator)+os.Getenv("PATH"))

	e := New(t)
	e.StartKernel()
	e.IssueCredentials()
	if r := e.Apa(e.OBS, "", "executors"); r.Code != 0 {
		t.Fatalf("apa executors 退出码 %d: %s%s", r.Code, r.Stdout, r.Stderr)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("假线上收到 %d 次请求：测试实例的 CLI 连到了继承变量指向的内核", n)
	}
}
