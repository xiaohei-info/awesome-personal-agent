//go:build !apa_testclock

package client

import "testing"

// A release build has no build lock and never says it is a test build.
func TestReleaseBuildSendsNoBuildHeader(t *testing.T) {
	rc := newRecorder(t, `{}`)
	home := keyed(t, rc.URL, "t")
	if r := apa(t, map[string]string{}, home, "", "items"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if h := rc.headers(); len(h) != 1 || h[0].Get(headerBuild) != "" {
		t.Fatalf("headers: %v", h)
	}
}
