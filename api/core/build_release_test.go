//go:build !apa_testclock

package core

import (
	"net/http"
	"testing"
)

// 发布构建的内核拒绝测试构建的客户端（自报 X-APA-Build: test）：认证之前、任何路由上都拒绝，测试进程连不到线上（§20.4）。
func TestReleaseKernelRefusesTestBuildClients(t *testing.T) {
	e := setup(t)
	secret := e.issue("observer")
	for _, path := range []string{"/v1/echo", "/v1/public", "/v1/whoami"} {
		r := e.do("GET", path, "", func(r *http.Request) { bearer(secret)(r); r.Header.Set(BuildHeader, BuildTest) })
		var body struct{ Code string }
		r.json(&body)
		if r.Code != http.StatusBadRequest || body.Code != "invalid_request" {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body)
		}
	}
	if r := e.do("GET", "/v1/echo", "", bearer(secret)); r.Code != http.StatusOK {
		t.Fatalf("a release client is served: %d %s", r.Code, r.Body)
	}
}
