//go:build apa_testclock

package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// migrationFault 读 APA_TEST_MIGRATION_FAIL_AFTER=<n>：迁移在完成第 n 步之后失败（整体回滚）。
// 只编进 apa_testclock 测试构建，发布构建不含这个入口。
func migrationFault() (int, bool) {
	v := os.Getenv("APA_TEST_MIGRATION_FAIL_AFTER")
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		panic("APA_TEST_MIGRATION_FAIL_AFTER must be a positive integer, got " + v) // 测试构建里写错就暴露，别让测试以为注入生效
	}
	return n, true
}

// CommitFaultEnv is the commit fault of the crash drill (blueprint §8.1 V1), read once per process:
//
//	APA_TEST_COMMIT_FAULT=cmd=<command>,event=<event type>,has=<payload substring>,n=<k>,at=before|after|lost
//
// The k-th write transaction (default 1) run by command cmd (empty: any, including writes outside a command) that
// appended an event of the type (empty: any) whose payload contains has (empty: any) is faulted: before kills the
// process before COMMIT, after kills it right after COMMIT, lost commits and returns ErrCommitFaultLost as if the reply
// were lost. Only the apa_testclock test build has it; the release build has no injection point.
const CommitFaultEnv = "APA_TEST_COMMIT_FAULT"

// ErrCommitFaultLost is what a transaction faulted with at=lost returns after it committed.
var ErrCommitFaultLost = errors.New("store: commit fault injected: committed, reply lost")

type commitRule struct {
	cmd, event, has, at string
	n, seen             int
}

var (
	faultOnce sync.Once
	faultMu   sync.Mutex
	faultRule *commitRule
)

func loadCommitRule() {
	v := os.Getenv(CommitFaultEnv)
	if v == "" {
		return
	}
	r := &commitRule{n: 1}
	for _, kv := range strings.Split(v, ",") {
		k, val, _ := strings.Cut(kv, "=")
		switch k {
		case "cmd":
			r.cmd = val
		case "event":
			r.event = val
		case "has":
			r.has = val
		case "at":
			r.at = val
		case "n":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				panic(CommitFaultEnv + ": n must be a positive integer, got " + val)
			}
			r.n = n
		default:
			panic(CommitFaultEnv + ": unknown key " + k) // a typo must not look like a fault that never fired
		}
	}
	if r.at != "before" && r.at != "after" && r.at != "lost" {
		panic(CommitFaultEnv + ": at must be before, after or lost, got " + r.at)
	}
	faultRule = r
}

// commitFault arms the commit fault of one write transaction: begin runs before fn, and the returned decide runs on
// the open transaction just before COMMIT and says what to do around it.
func commitFault(ctx context.Context, tx *Tx) (decide func() faultAt) {
	faultOnce.Do(loadCommitRule)
	if faultRule == nil || (faultRule.cmd != "" && commandOf(ctx) != faultRule.cmd) {
		return nil
	}
	var begin int64
	if err := scanInt(tx, `SELECT COALESCE(MAX(seq), 0) FROM eventlog_event`, &begin); err != nil {
		return nil // no event log yet (a fresh ledger being created)
	}
	return func() faultAt {
		rows, err := tx.Query(`SELECT type, payload FROM eventlog_event WHERE seq > ?`, begin)
		if err != nil {
			return faultNone
		}
		hit := false
		for rows.Next() {
			var typ, payload string
			if rows.Scan(&typ, &payload) == nil && (faultRule.event == "" || typ == faultRule.event) && strings.Contains(payload, faultRule.has) {
				hit = true
			}
		}
		rows.Close()
		if !hit {
			return faultNone
		}
		faultMu.Lock()
		defer faultMu.Unlock()
		if faultRule.seen++; faultRule.seen != faultRule.n {
			return faultNone
		}
		fmt.Fprintf(os.Stderr, "store: commit fault %s injected at %s (command %q)\n", os.Getenv(CommitFaultEnv), faultRule.at, commandOf(ctx))
		return map[string]faultAt{"before": faultBefore, "after": faultAfter, "lost": faultLost}[faultRule.at]
	}
}

// afterCommit kills the process (after) or reports the committed transaction as failed (lost).
func afterCommit(at faultAt) error {
	switch at {
	case faultAfter:
		kill()
	case faultLost:
		return ErrCommitFaultLost
	}
	return nil
}

// kill ends the process at once, as a crash would: no deferred function runs and nothing else commits.
func kill() {
	p, _ := os.FindProcess(os.Getpid())
	_ = p.Kill()
	select {} // the signal is on its way
}

func scanInt(tx *Tx, q string, dst *int64) error {
	rows, err := tx.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return rows.Scan(dst)
	}
	return rows.Err()
}
