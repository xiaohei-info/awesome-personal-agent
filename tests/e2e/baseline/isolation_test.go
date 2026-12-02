//go:build e2e

package baseline

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestInheritedEnvCannotReachLive 复现 2026-11-29 的事故条件：测试进程在一个 Agent 的会话里跑，继承了宿主的 APA_* 变量。
// 现在 CLI 只从 APA_HOME 下的钥匙文件取地址与钥匙（§17.4），测试实例的 APA_HOME 是临时目录：带着这些变量建好环境
// （其中 OpenDelegateTier 正是那次的 apa declare），记数的假线上一次请求也不能收到。
func TestInheritedEnvCannotReachLive(t *testing.T) {
	var hits atomic.Int32
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer live.Close()
	t.Setenv("APA_AGENT", "live-agent")
	t.Setenv("APA_URL", live.URL)
	t.Setenv("APA_TOKEN", "live-token")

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
