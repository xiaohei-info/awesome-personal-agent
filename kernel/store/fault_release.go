//go:build !apa_testclock

package store

import "context"

// migrationFault 在发布构建里恒为不注入：APA_TEST_MIGRATION_FAIL_AFTER 只在 apa_testclock 测试构建生效（REQ-ENV-MIGFAULT）。
func migrationFault() (int, bool) { return 0, false }

// commitFault is never armed in the release build: APA_TEST_COMMIT_FAULT only works in the apa_testclock test build.
func commitFault(context.Context, *Tx) func() faultAt { return nil }

func kill() {}

func afterCommit(faultAt) error { return nil }
