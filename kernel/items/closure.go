package items

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Closure fingerprints (§9.3, W29): when an item with correlation keys reaches done or dropped, Items records, in the
// same transaction, one row per key with the subject version of the latest source event on that key. Inbound skips an
// event whose (dedup domain, key, version) was closed within ClosureCooldown; a new or unknown version is not
// suppressed. Rows older than ClosureRetention are purged.

const (
	// ClosureCooldown is how long a closed subject version is not raised again (a kernel constant, not a setting).
	ClosureCooldown = 30 * 24 * time.Hour
	// ClosureRetention: fingerprints older than this are purged.
	ClosureRetention = 90 * 24 * time.Hour
)

// Reason codes of closing by evidence (§7.1 item.transition with evidence, owner.close).
var CloseReasons = []string{"already_done", "superseded", "duplicate", "obsolete"}

// closureMigration is items v10 (ledger structure version 26, W29).
var closureMigration = store.Migration{
	Version: 10, Ledger: 26, Name: "ledger-v26-item-closure",
	SQL: `CREATE TABLE item_closure (
	domain     TEXT NOT NULL,
	key        TEXT NOT NULL,
	version    TEXT NOT NULL,
	item       TEXT NOT NULL,
	outcome    TEXT NOT NULL,
	reason     TEXT NOT NULL DEFAULT '',
	closed_at  TEXT NOT NULL,
	suppressed INTEGER NOT NULL DEFAULT 0,
	last_suppressed_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (domain, key, version, item)
) WITHOUT ROWID;
CREATE INDEX item_closure_closed ON item_closure(closed_at);`,
}

// SubjectKey is one correlation key an item holds with the subject version last seen on it.
type SubjectKey struct {
	Domain, Key, Version string
}

// SubjectVersions gives the keys an item holds with their latest subject versions (keys without a known version are
// left out). The source runner answers it; Items does not read source events itself.
type SubjectVersions func(tx *store.Tx, item string) ([]SubjectKey, error)

// globalKey is a code-hosting key owner/repo#N, matched across dedup domains (§9.4): its fingerprint has the empty domain.
var globalKey = regexp.MustCompile(`^[\w.-]+/[\w.-]+#\d+$`)

// ClosureDomain is the domain a fingerprint of key in dedup domain dom is stored under.
func ClosureDomain(dom, key string) string {
	if globalKey.MatchString(strings.TrimSpace(key)) {
		return ""
	}
	return dom
}

// RegisterClosures records closure fingerprints in the transaction of every command that ends an item (an item event
// moving it into done or dropped). versions gives the item's keys and versions.
func RegisterClosures(x *command.Executor, versions SubjectVersions) {
	x.InTx(func(c *command.Ctx) error {
		seen := map[string]bool{}
		for _, e := range c.Events() {
			if seen[e.Object] || !Ended(e) {
				continue
			}
			seen[e.Object] = true
			it, err := Get(c.Tx, e.Object)
			if err != nil || !it.Phase.Terminal() {
				if isNotFound(err) {
					continue
				}
				return err
			}
			if err := recordClosure(c.Tx, versions, it, closeReason(e, it), c.Now()); err != nil {
				return err
			}
		}
		return nil
	})
}

// closeReason is the close reason code of the event that ended the item: its own reason when that is a code, else,
// when the owner's answer to a close-by-evidence question ended it (decision.resolved, whose reason defaults to
// "decision answered"), the reason code the question carries.
func closeReason(e domain.Event, it domain.Item) string {
	if slices.Contains(CloseReasons, e.Reason) {
		return e.Reason
	}
	if a := it.Ask; e.Type == domain.EvDecisionResolved && a != nil && a.Code == domain.AskCloseEvidence && slices.Contains(CloseReasons, a.Params["reason"]) {
		return a.Params["reason"]
	}
	return ""
}

func recordClosure(tx *store.Tx, versions SubjectVersions, it domain.Item, reason string, at time.Time) error {
	keys, err := versions(tx, it.ID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.Version == "" || k.Key == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO item_closure (domain, key, version, item, outcome, reason, closed_at) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT (domain, key, version, item) DO UPDATE SET outcome = excluded.outcome, reason = excluded.reason, closed_at = excluded.closed_at`,
			ClosureDomain(k.Domain, k.Key), k.Key, k.Version, it.ID, string(it.Phase), reason, closureStamp(at)); err != nil {
			return err
		}
	}
	return nil
}

// Closure is one closure fingerprint.
type Closure struct {
	Domain, Key, Version, Item, Outcome, Reason string
	ClosedAt                                    time.Time
}

// RecentClosure finds a fingerprint of (dom, key, version) closed at or after since whose item is still closed: the
// event re-raises a subject version recently settled (§9.3). An empty version never matches.
func RecentClosure(tx *store.Tx, dom, key, version string, since time.Time) (Closure, bool, error) {
	if version == "" {
		return Closure{}, false, nil
	}
	r, err := tx.Query(`SELECT domain, key, version, item, outcome, reason, closed_at FROM item_closure
		WHERE domain IN (?, '') AND key = ? AND version = ? AND closed_at >= ? ORDER BY closed_at DESC`, dom, key, version, closureStamp(since))
	if err != nil {
		return Closure{}, false, err
	}
	var all []Closure
	for r.Next() {
		var c Closure
		var at string
		if err := r.Scan(&c.Domain, &c.Key, &c.Version, &c.Item, &c.Outcome, &c.Reason, &at); err != nil {
			r.Close()
			return Closure{}, false, err
		}
		c.ClosedAt, _ = time.Parse(time.RFC3339Nano, at)
		all = append(all, c)
	}
	if err := r.Close(); err != nil {
		return Closure{}, false, err
	}
	for _, c := range all {
		it, err := Get(tx, c.Item)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return Closure{}, false, err
		}
		if it.Phase.Terminal() { // reopened since: the open item takes the event, not the fingerprint
			return c, true, nil
		}
	}
	return Closure{}, false, nil
}

// Suppressed counts one suppressed re-raise on a fingerprint (in the inbound disposition's transaction).
func Suppressed(tx *store.Tx, c Closure, at time.Time) error {
	_, err := tx.Exec(`UPDATE item_closure SET suppressed = suppressed + 1, last_suppressed_at = ? WHERE domain = ? AND key = ? AND version = ? AND item = ?`,
		closureStamp(at), c.Domain, c.Key, c.Version, c.Item)
	return err
}

// ExpireClosures deletes fingerprints closed before before (retention, §6.15).
func ExpireClosures(tx *store.Tx, before time.Time) (int64, error) {
	return tx.Exec(`DELETE FROM item_closure WHERE closed_at < ?`, closureStamp(before))
}

func closureStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }
