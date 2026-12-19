//go:build e2e

package deliveryflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	ledger "github.com/xiaohei-info/awesome-personal-agent/tests/fixtures/ledger"
)

// SQL runs a read-only query on the ledger with the sqlite3 CLI and returns its output, trimmed.
func (r *Rig) SQL(q string) string {
	r.T.Helper()
	out, err := exec.Command("sqlite3", "-readonly", filepath.Join(r.Home, "ledger.db"), q).CombinedOutput()
	if err != nil {
		r.T.Fatalf("sqlite3 %q: %v %s", q, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Count counts the events of a type on an object.
func (r *Rig) Count(typ, object string) int {
	r.T.Helper()
	var n int
	fmt.Sscan(r.SQL(fmt.Sprintf(`SELECT COUNT(*) FROM eventlog_event WHERE type = '%s' AND object = '%s'`, typ, object)), &n)
	return n
}

// AllFlows lists every flow (units included).
func (r *Rig) AllFlows() []flow.Summary {
	r.T.Helper()
	var l struct {
		Flows []flow.Summary `json:"flows"`
	}
	r.WebJSON("GET", "/flows", "", 200, &l)
	return l.Flows
}

// CheckFlows checks the flow invariants on the running kernel (blueprint §8.1 assertions 1-3, 5): every unfinished flow
// has exactly one wake guarantee; every plan unit id is one unit with its own item; plan.rev is 1 plus the plan
// revisions; the fix budget is not exceeded.
func (r *Rig) CheckFlows() {
	r.T.Helper()
	for _, s := range r.AllFlows() {
		v := r.Flow(s.ID)
		finished := r.Count("flow.finished", s.ID)+r.Count("flow.stopped", s.ID) > 0
		if finished && r.Count("flow.finished", s.ID) > 1 {
			r.T.Fatalf("flow %s finished %d times", s.ID, r.Count("flow.finished", s.ID))
		}
		if !finished && !v.Phase.Terminal() && !v.Guaranteed {
			r.T.Fatalf("unfinished flow %s (%s, step %s) has no wake guarantee: %+v", s.ID, v.Phase, v.Flow.State.Step, v.Flow.State)
		}
		pl := v.Flow.State.Plan
		if pl == nil || pl.Rev == 0 {
			continue
		}
		if amended := r.Count("flow.plan_amended", s.ID); pl.Rev != 1+amended {
			r.T.Fatalf("flow %s: plan.rev %d with %d revisions", s.ID, pl.Rev, amended)
		}
		p := r.Plan(s.ID)
		ids, its, live := map[string]bool{}, map[string]bool{}, 0
		for _, u := range p.Units {
			if ids[u.ID] || (u.Item != "" && its[u.Item]) {
				r.T.Fatalf("flow %s: unit %s (item %s) twice", s.ID, u.ID, u.Item)
			}
			ids[u.ID], its[u.Item] = true, true
			if len(u.FixOf) == 0 && u.State != "dropped" {
				live++
			}
		}
		limit := min(max(flow.DefaultMinFixes, (15*live+99)/100), flow.MaxFixesCap) // the plan-wide fix budget (§7.3 G2)
		if b := v.Flow.Budget.MaxFixes; b > 0 {
			limit = min(b, flow.MaxFixesCap)
		}
		if p.Fixes.Used > limit {
			r.T.Fatalf("flow %s: %d fix units, budget %d", s.ID, p.Fixes.Used, limit)
		}
	}
}

var blobRe = regexp.MustCompile(`apa://blob/([0-9a-f]{64})`)

// CheckLedger runs CheckFlows, stops the kernel and checks the ledger offline (blueprint §8.1 assertions 4 and 6):
// SQLite integrity; every item's projection equals its event fold, its version is the version of record and every
// version has its event; every blob the ledger references exists.
func (r *Rig) CheckLedger() {
	r.T.Helper()
	r.CheckFlows()
	r.Unwatch()
	r.StopKernel()
	if err := CheckLedgerAt(r.Home); err != nil {
		r.T.Fatal(err)
	}
}

// CheckLedgerAt checks the ledger of a stopped kernel at home.
func CheckLedgerAt(home string) error {
	reg, err := ledger.RegistryAt(1 << 30)
	if err != nil {
		return err
	}
	st, err := store.Open(home, reg)
	if err != nil {
		return fmt.Errorf("reopen the ledger: %w", err)
	}
	defer st.Close()
	return st.View(context.Background(), func(tx *store.Tx) error {
		var verdict string
		if err := scanOne(tx, "PRAGMA integrity_check", &verdict); err != nil {
			return err
		}
		if verdict != "ok" {
			return fmt.Errorf("sqlite integrity_check: %s", verdict)
		}
		if err := items.Verify(tx); err != nil {
			return fmt.Errorf("projection diverges from events: %w", err)
		}
		all, err := items.List(tx, items.Filter{})
		if err != nil {
			return err
		}
		for _, it := range all {
			v, err := command.Version(tx, it.ID)
			if err != nil {
				return err
			}
			if it.Version != v {
				return fmt.Errorf("item %s: projection version %d, version of record %d", it.ID, it.Version, v)
			}
			var n int64
			if err := scanOne(tx, fmt.Sprintf(`SELECT COUNT(*) FROM eventlog_event WHERE object = '%s' AND type != 'command.rejected'`, it.ID), &n); err != nil {
				return err
			}
			// Every version has its event; flow commands that keep the version (KeepVersion) add events without one.
			if n < v {
				return fmt.Errorf("item %s (%s): version %d but only %d events", it.ID, it.Kind, v, n)
			}
		}
		rows, err := tx.Query(`SELECT payload FROM eventlog_event WHERE payload LIKE '%apa://blob/%' UNION ALL SELECT data FROM items WHERE data LIKE '%apa://blob/%'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			for _, m := range blobRe.FindAllStringSubmatch(p, -1) {
				if _, err := blobs.Get(filepath.Join(home, "blobs"), m[1]); err != nil {
					return fmt.Errorf("a referenced blob is missing: %s: %v", m[0], err)
				}
			}
		}
		return rows.Err()
	})
}

func scanOne(tx *store.Tx, q string, dst any) error {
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

// unmarshal is json.Unmarshal that fails the test.
func (r *Rig) unmarshal(b string, v any) {
	r.T.Helper()
	if err := json.Unmarshal([]byte(b), v); err != nil {
		r.T.Fatalf("%v: %s", err, b)
	}
}
