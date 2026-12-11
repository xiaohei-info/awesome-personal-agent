package items

import (
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// An item that ends records its keys and subject versions in the same command; closing it again after a reopen
// moves the fingerprint's time; a reopened item does not suppress (§9.3).
func TestClosureFingerprints(t *testing.T) {
	e := setup(t)
	RegisterClosures(e.x, func(_ *store.Tx, item string) ([]SubjectKey, error) {
		return []SubjectKey{{Domain: "gh", Key: "o/r#7", Version: "sha1"}, {Domain: "chat", Key: "chat:thread:t1", Version: "v9"}, {Domain: "gh", Key: "nov", Version: ""}}, nil
	})
	id := e.create(t, owner, map[string]any{"phase": "open"})
	e.must(t, owner, "item.transition", map[string]any{"id": id, "to": "done", "reason": "finished"})
	find := func(dom, key, version string) (Closure, bool) {
		var c Closure
		var ok bool
		if err := e.st.View(bg, func(tx *store.Tx) (err error) {
			c, ok, err = RecentClosure(tx, dom, key, version, e.now.Add(-time.Hour))
			return
		}); err != nil {
			t.Fatal(err)
		}
		return c, ok
	}
	if c, ok := find("other", "o/r#7", "sha1"); !ok || c.Domain != "" || c.Item != id || c.Outcome != "done" {
		t.Fatalf("a code-hosting key is global: %+v %v", c, ok)
	}
	if _, ok := find("other", "chat:thread:t1", "v9"); ok {
		t.Error("a key of another dedup domain matched")
	}
	if _, ok := find("chat", "chat:thread:t1", "v9"); !ok {
		t.Error("no fingerprint in its own domain")
	}
	if _, ok := find("gh", "o/r#7", "sha2"); ok {
		t.Error("another version matched")
	}
	e.must(t, owner, "item.transition", map[string]any{"id": id, "to": "open", "reason": "again"})
	if _, ok := find("gh", "o/r#7", "sha1"); ok {
		t.Error("a reopened item still suppresses")
	}
	var n int64
	if err := e.st.Update(bg, func(tx *store.Tx) (err error) { n, err = ExpireClosures(tx, e.now.Add(time.Hour)); return }); err != nil || n != 2 {
		t.Fatalf("expired %d (%v), want the 2 rows with a version", n, err)
	}
}

// The suppression lookup and the purge read through the primary key and item_closure_closed, never a table scan.
func TestClosureQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	for name, q := range map[string]string{
		"lookup": `SELECT item FROM item_closure WHERE domain IN ('d', '') AND key = 'k' AND version = 'v' AND closed_at >= 'x' ORDER BY closed_at DESC`,
		"purge":  `SELECT 1 FROM item_closure WHERE closed_at < 'x'`,
	} {
		if p := e.explain(t, q); strings.Contains(p, "SCAN item_closure") {
			t.Errorf("%s scans item_closure:\n%s", name, p)
		}
	}
}
