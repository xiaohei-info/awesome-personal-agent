//go:build apa_testclock

package store

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// ACT-UPG-15：测试构建里，迁移在第 n 步之后失败，整体回滚，账本与升级前一致，旧模块集合仍能打开。
func TestMigrationFaultInjectionRollsBackEverything(t *testing.T) {
	home := t.TempDir()
	s := open(t, home, mustReg(t, v2Mod))
	s.Update(ctx, func(tx *Tx) error {
		_, err := tx.Exec("INSERT INTO items_item (id, title) VALUES (1, 'keep')")
		return err
	})
	s.Close()

	for _, n := range []string{"1", "2", "3"} {
		t.Setenv("APA_TEST_MIGRATION_FAIL_AFTER", n)
		_, err := Open(home, mustReg(t, v3Items, v3New))
		want := "migration fault injected after step " + n
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("n=%s: err = %v", n, err)
		}
		t.Setenv("APA_TEST_MIGRATION_FAIL_AFTER", "")
		s := open(t, home, mustReg(t, v2Mod))
		if got := one(t, s, "SELECT title FROM items_item WHERE id = 1"); got != "keep" {
			t.Fatalf("n=%s: data = %v", n, got)
		}
		if got := one(t, s, "SELECT count(*) FROM store_migrations"); got != int64(2) {
			t.Fatalf("n=%s: applied = %v", n, got)
		}
		if _, err := s.c.exec("SELECT count(*) FROM judgments_j", nil); err == nil {
			t.Fatalf("n=%s: new table survived rollback", n)
		}
		s.Close()
	}

	t.Setenv("APA_TEST_MIGRATION_FAIL_AFTER", "")
	s = open(t, home, mustReg(t, v3Items, v3New))
	if s.SchemaLedger() != 3 {
		t.Fatal("clean retry did not reach ledger 3")
	}
}

// faultEvMod is the event log table the commit fault reads (the real one has more columns).
var faultEvMod = Module{Name: "eventlog", Migrations: []Migration{{Version: 1, Name: "create-event",
	SQL: `CREATE TABLE eventlog_event (seq INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL, payload TEXT NOT NULL)`}}}

func appendEvent(s *Store, command, typ, payload string) error {
	return s.Update(WithCommand(ctx, command), func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO eventlog_event (type, payload) VALUES (?, ?)`, typ, payload)
		return err
	})
}

func armCommitFault(t *testing.T, rule string) {
	t.Setenv(CommitFaultEnv, rule)
	faultOnce, faultRule = sync.Once{}, nil
	t.Cleanup(func() { faultOnce, faultRule = sync.Once{}, nil })
}

// V1: at=lost commits the n-th matching transaction of the command and returns ErrCommitFaultLost; other commands,
// other event types and payloads without the substring are not counted.
func TestCommitFaultLost(t *testing.T) {
	armCommitFault(t, "cmd=flow.step,event=flow.plan_set,has=units,n=2,at=lost")
	s := open(t, t.TempDir(), mustReg(t, faultEvMod))
	for i, c := range []struct {
		cmd, typ, payload string
		want              error
	}{
		{"flow.step", "flow.plan_set", `{"units":3}`, nil},
		{"flow.report", "flow.plan_set", `{"units":3}`, nil},
		{"flow.step", "flow.waiting", `{"units":3}`, nil},
		{"flow.step", "flow.plan_set", `{}`, nil},
		{"flow.step", "flow.plan_set", `{"units":4}`, ErrCommitFaultLost},
		{"flow.step", "flow.plan_set", `{"units":5}`, nil},
	} {
		if err := appendEvent(s, c.cmd, c.typ, c.payload); err != c.want {
			t.Fatalf("write %d: %v, want %v", i, err, c.want)
		}
	}
	if got := one(t, s, "SELECT count(*) FROM eventlog_event"); got != int64(6) {
		t.Fatalf("events = %v, want 6 (the faulted one committed)", got)
	}
}

// V1: at=before kills the process before COMMIT (the write is gone), at=after right after it (the write stays).
func TestCommitFaultKills(t *testing.T) {
	if home := os.Getenv("APA_STORE_FAULT_CHILD"); home != "" {
		s, err := Open(home, mustReg(t, faultEvMod))
		if err != nil {
			t.Fatal(err)
		}
		_ = appendEvent(s, "flow.report", "flow.turn_reported", `{"turn":"t1"}`)
		t.Fatal("the commit fault did not kill the process")
	}
	for at, want := range map[string]int64{"before": 0, "after": 1} {
		home := t.TempDir()
		open(t, home, mustReg(t, faultEvMod)).Close()
		cmd := exec.Command(os.Args[0], "-test.run=^TestCommitFaultKills$")
		cmd.Env = append(os.Environ(), "APA_STORE_FAULT_CHILD="+home, CommitFaultEnv+"=cmd=flow.report,event=flow.turn_reported,at="+at)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != -1 || !strings.Contains(string(out), "commit fault") {
			t.Fatalf("at=%s: the child was not killed: %v\n%s", at, err, out)
		}
		if got := one(t, open(t, home, mustReg(t, faultEvMod)), "SELECT count(*) FROM eventlog_event"); got != want {
			t.Fatalf("at=%s: %v events after the kill, want %d", at, got, want)
		}
	}
}
