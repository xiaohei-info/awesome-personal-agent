//go:build !apa_testclock

package store

import "testing"

// REQ-ENV-MIGFAULT：发布构建里这个变量不生效。
func TestMigrationFaultVariableIgnoredInReleaseBuild(t *testing.T) {
	t.Setenv("APA_TEST_MIGRATION_FAIL_AFTER", "1")
	s := open(t, t.TempDir(), mustReg(t, v3Items, v3New))
	if s.SchemaLedger() != 3 {
		t.Fatal("not migrated")
	}
}

// V1: the commit fault of the crash drill does not exist in the release build.
func TestCommitFaultIgnoredInReleaseBuild(t *testing.T) {
	t.Setenv("APA_TEST_COMMIT_FAULT", "at=lost")
	s := open(t, t.TempDir(), mustReg(t, Module{Name: "eventlog", Migrations: []Migration{{Version: 1, Name: "create-event",
		SQL: `CREATE TABLE eventlog_event (seq INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL, payload TEXT NOT NULL)`}}}))
	if err := s.Update(WithCommand(ctx, "flow.step"), func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO eventlog_event (type, payload) VALUES ('flow.plan_set', '{}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
