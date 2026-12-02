//go:build apa_testclock

package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The test build only runs on a temporary APA_HOME, never talks to the default port and marks every request (§20.4).
func TestTestBuildLock(t *testing.T) {
	rc := newRecorder(t, `{}`)
	home := keyed(t, rc.URL, "t")
	if r := apa(t, map[string]string{}, home, "", "items"); r.code != 0 {
		t.Fatalf("temporary home must work: %+v", r)
	}
	if h := rc.headers(); len(h) != 1 || h[0].Get(headerBuild) != "test" {
		t.Fatalf("build header: %v", h)
	}
	// APA_HOME unset (the helper only sets it when home != ""), or outside the temp directory: refused before anything.
	for name, env := range map[string]map[string]string{
		"unset":   {},
		"outside": {"APA_HOME": "/opt/apa-live"},
	} {
		r := apa(t, env, "", "", "items")
		if r.code != 2 || !strings.Contains(r.errOut, "test build") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// A key on the default port is refused locally, nothing is sent there.
	hit := false
	live := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer live.Close()
	writeKey(t, home, "live", "http://127.0.0.1:7777", "t")
	if r := apa(t, map[string]string{}, home, "", "--as", "live", "items"); r.code != 2 || !strings.Contains(r.errOut, "7777") {
		t.Fatalf("default port: %+v", r)
	}
	if r := apa(t, map[string]string{}, home, "", "login", "--url", "http://localhost:7777", "--token", "t"); r.code != 2 {
		t.Fatalf("login to default port: %+v", r)
	}
	if hit {
		t.Fatal("unexpected request")
	}
	if len(rc.headers()) != 1 {
		t.Fatalf("refused calls reached the recorder: %v", rc.headers())
	}
}
