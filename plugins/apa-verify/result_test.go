package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSignatureIgnoresTimesPathsHexAndNumbers(t *testing.T) {
	a := signature("ci", []string{"test", "lint"}, "/srv/a/w1/pkg/x.go:12: error at 2026-12-18T10:00:01Z in 0xdeadbeef (took 3.1s)")
	b := signature("ci", []string{"lint", "test", "test"}, "/srv/b/w2/pkg/x.go:40: error at 2026-12-19T11:22:33Z in 0xcafef00d (took 9.7s)")
	if a != b || len(a) != 8 {
		t.Fatalf("same failure must keep its signature: %s vs %s", a, b)
	}
	for name, other := range map[string]string{
		"other case":  signature("ci", []string{"test"}, "/srv/a/w1/pkg/x.go:12: error at 2026-12-18T10:00:01Z in 0xdeadbeef (took 3.1s)"),
		"other error": signature("ci", []string{"test", "lint"}, "/srv/a/w1/pkg/y.go:12: error at 2026-12-18T10:00:01Z"),
		"other check": signature("run", []string{"test", "lint"}, "/srv/a/w1/pkg/x.go:12: error at 2026-12-18T10:00:01Z in 0xdeadbeef (took 3.1s)"),
	} {
		if other == a {
			t.Errorf("%s must change the signature", name)
		}
	}
}

func TestPendingBacksOffFromThePreviousWait(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	now = func() time.Time { return t0 }
	defer func() { now = time.Now }()
	in := Input{Step: "verify"}
	want := []time.Duration{60 * time.Second, 120 * time.Second, 300 * time.Second, 300 * time.Second}
	for i, d := range want {
		r := pending(in, "pending", nil)
		if r.Conclusion != "wait" || r.Progress.Progressed || !r.Wait.Until.Equal(t0.Add(d)) {
			t.Fatalf("pending #%d: %+v, want until +%s", i+1, r, d)
		}
		in.Results = map[string]PrevResult{"verify": {Conclusion: r.Conclusion, Evidence: r.Evidence}}
	}
	in.Results["verify"] = PrevResult{Conclusion: "again", Evidence: []string{pendingMark + "3"}}
	if r := pending(in, "pending", nil); !r.Wait.Until.Equal(t0.Add(60 * time.Second)) {
		t.Fatalf("a result other than wait restarts the backoff: %v", r.Wait.Until)
	}
	in.Results["verify"] = PrevResult{Conclusion: "wait", Evidence: []string{pendingMark + "-1"}}
	if r := pending(in, "pending", nil); !r.Wait.Until.Equal(t0.Add(60 * time.Second)) {
		t.Fatalf("a bad count restarts the backoff: %v", r.Wait.Until)
	}
}

func TestDeadlineCapsTheBudget(t *testing.T) {
	d := time.Now().Add(90 * time.Second)
	if b := (Input{Deadline: &d}).budget(600 * time.Second); b > 31*time.Second || b < 29*time.Second {
		t.Fatalf("budget = %s, want about deadline − 60 s", b)
	}
	past := time.Now()
	if b := (Input{Deadline: &past}).budget(600 * time.Second); b != 0 {
		t.Fatalf("past deadline: budget = %s", b)
	}
}

func TestRotateLogsDropsExpiredThenOldest(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, size int, age time.Duration) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		_ = os.Chtimes(p, mt, mt)
	}
	write("expired", 10, 15*24*time.Hour)
	write("old", 60, 3*time.Hour)
	write("mid", 60, 2*time.Hour)
	write("new", 60, time.Hour)
	rotateLogs(dir, 14*24*time.Hour, 150)
	for name, keep := range map[string]bool{"expired": false, "old": false, "mid": true, "new": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != keep {
			t.Errorf("%s kept = %v, want %v", name, err == nil, keep)
		}
	}
}
