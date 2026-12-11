package decisions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) permitRow(t *testing.T, p PermitRow) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error { return insertPermit(tx, p) }); err != nil {
		t.Fatal(err)
	}
}

func (e *env) project(t *testing.T, name string) string {
	t.Helper()
	r, err := e.do(owner, "project.create", "", map[string]any{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ ID string }
	_ = json.Unmarshal(r.Value, &p)
	return p.ID
}

// listAll pages *Decided for you* to its end and returns every row in page order.
func (e *env) listAll(t *testing.T, f AutonomousFilter) []Autonomous {
	t.Helper()
	var all []Autonomous
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("the cursor does not end")
		}
		var page []Autonomous
		var next string
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { page, next, err = ListAutonomous(tx, f); return }); err != nil {
			t.Fatal(err)
		}
		if len(page) > f.Limit {
			t.Fatalf("page of %d over the limit %d", len(page), f.Limit)
		}
		all = append(all, page...)
		if next == "" {
			return all
		}
		f.Cursor = next
	}
}

func keys(rows []Autonomous) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Kind + ":" + r.Title + ":" + r.State
		if r.Kind == KindPermit {
			out[i] = r.Kind + ":" + r.Permit + ":" + r.State
		}
	}
	return strings.Join(out, " ")
}

// Major #4: effect permits the autonomy policy granted (decision_permit via autonomy) are rows of *Decided for you*
// next to the decisions, newest first; the cursor pages the merged list without losing or repeating a row, the
// project filter and since apply to both, a used permit has happened, a revoked one is reverted, an old one expired;
// permits the owner granted are not listed.
func TestAutonomousListsPermitsMergedAndPaged(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	pa, pb := e.project(t, "a"), e.project(t, "b")
	fa := e.item(t, map[string]any{"assignee": "wrk", "project": pa})
	fb := e.item(t, map[string]any{"assignee": "wrk", "project": pb})
	decide := func(at time.Duration, project, title string) {
		e.now = t0.Add(at)
		id := e.item(t, map[string]any{"assignee": "wrk", "project": project})
		e.must(t, owner, "item.update", "", map[string]any{"id": id, "title": title})
		if r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose})); err != nil || r.Routed.Routed != RoutedAuto {
			t.Fatalf("routed: %+v %v", r, err)
		}
	}
	permit := func(id, flow, state, via string, at time.Duration) {
		created := t0.Add(at)
		exp := created.Add(PermitTTL)
		e.permitRow(t, PermitRow{ID: id, Flow: flow, Effect: domain.ClassNotifyExternal, Subject: "chat:thread:" + id, Gen: 1, State: state, Via: via,
			Basis: Basis{Preset: policy.PresetRoutine, Layer: LayerPreset}, CreatedAt: created, DecidedAt: &created, ExpiresAt: &exp})
	}
	permit("pmt_old", fa, PermitGranted, ViaAutonomy, -48*time.Hour) // granted two days ago: expired now
	decide(time.Minute, pa, "d1")
	permit("pmt_1", fa, PermitGranted, ViaAutonomy, 2*time.Minute)
	decide(3*time.Minute, pb, "d2")
	permit("pmt_2", fb, PermitUsed, ViaAutonomy, 4*time.Minute)
	permit("pmt_own", fa, PermitGranted, ViaOwner, 4*time.Minute+30*time.Second) // the owner's answer: not decided for you
	permit("pmt_3", fa, PermitRevoked, ViaAutonomy, 5*time.Minute)
	now := t0.Add(6 * time.Minute)

	want := "permit:pmt_3:reverted permit:pmt_2:happened decision:d2:active permit:pmt_1:active decision:d1:active permit:pmt_old:expired"
	for _, limit := range []int{1, 2, 4, 50} {
		if got := keys(e.listAll(t, AutonomousFilter{Limit: limit, Now: now})); got != want {
			t.Errorf("limit %d:\n got %s\nwant %s", limit, got, want)
		}
	}
	if got := keys(e.listAll(t, AutonomousFilter{Project: pa, Limit: 1, Now: now})); got != "permit:pmt_3:reverted permit:pmt_1:active decision:d1:active permit:pmt_old:expired" {
		t.Errorf("project a: %s", got)
	}
	if got := keys(e.listAll(t, AutonomousFilter{Since: t0.Add(3 * time.Minute), Limit: 2, Now: now})); got != "permit:pmt_3:reverted permit:pmt_2:happened decision:d2:active" {
		t.Errorf("since: %s", got)
	}
	rows := e.listAll(t, AutonomousFilter{Limit: 50, Now: now})
	p := rows[3]
	if p.Item != fa || p.Project != pa || p.Class != domain.ClassNotifyExternal || p.Subject != "chat:thread:pmt_1" || p.Basis == nil || p.Basis.Layer != LayerPreset || p.Seq != 0 {
		t.Errorf("permit row: %+v", p)
	}
	if err := e.st.View(bg, func(tx *store.Tx) error {
		_, _, err := ListAutonomous(tx, AutonomousFilter{Cursor: "not-a-cursor"})
		return err
	}); exit(err) != domain.ExitUsage {
		t.Errorf("a bad cursor: %v", err)
	}
}

func (e *env) plan(t *testing.T, q string, args ...any) string {
	t.Helper()
	var out []string
	if err := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id, parent, unused int64
			var detail string
			if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			out = append(out, detail)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// Nit #12: every query of decision_permit reads through its index (§3.10 of the W29 design): no scan of the table, and
// the lists (a flow's permits, Decided for you) come in index order without a temporary sort.
func TestPermitQueriesUseIndexes(t *testing.T) {
	e := setup(t)
	for _, c := range []struct {
		name, where, index string
		args               []any
		sorted             bool
	}{
		{"flow permits", whereFlow, "decision_permit_flow", []any{"f"}, true},
		{"fact check", whereMatch, "decision_permit_flow", []any{"s", PermitGranted, "f"}, true},
		{"same ask in a generation", whereOpen, "decision_permit_flow", []any{"f", 1, "deploy", "s", "", PermitAsked, PermitGranted}, true},
		{"owner's earlier answer", whereLastAnswer, "decision_permit_subject", []any{"s", "deploy", PermitGranted, PermitUsed, PermitDenied, ViaOwner, "", "x"}, false},
		{"one permit", whereID, "sqlite_autoindex_decision_permit_1", []any{"p"}, true},
		{"decided for you", whereAutonomous(false, false), "decision_permit_via", []any{ViaAutonomy, 5}, true},
		{"decided for you, since and after a cursor", whereAutonomous(true, true), "decision_permit_via", []any{ViaAutonomy, "a", "b", "b", 3, 5}, true},
	} {
		p := e.plan(t, selectPermits+c.where, c.args...)
		if strings.Contains(p, "SCAN decision_permit") || !strings.Contains(p, "INDEX "+c.index) {
			t.Errorf("%s does not read %s:\n%s", c.name, c.index, p)
		}
		if c.sorted && strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("%s sorts in a temporary tree:\n%s", c.name, p)
		}
	}
}

// Major (review 2) #1: decision_permit stores its times with a fixed nine-digit fraction, so text order is time order:
// permits within one second sort newest first next to a decision in that second on every page size, a whole-second
// since keeps the sub-second permits of that second, and an owner's answer a fraction after since is found.
func TestPermitTimesCompareWithinASecond(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	pa := e.project(t, "a")
	flow := e.item(t, map[string]any{"assignee": "wrk", "project": pa})
	sec := t0.Add(time.Hour) // a whole second
	permit := func(id string, at time.Duration) {
		created := sec.Add(at)
		exp := created.Add(PermitTTL)
		e.permitRow(t, PermitRow{ID: id, Flow: flow, Effect: domain.ClassNotifyExternal, Subject: "chat:thread:" + id, Gen: 1, State: PermitGranted,
			Via: ViaAutonomy, Basis: Basis{Preset: policy.PresetRoutine, Layer: LayerPreset}, CreatedAt: created, DecidedAt: &created, ExpiresAt: &exp})
	}
	permit("pmt_000", 0)
	permit("pmt_123", 123*time.Millisecond)
	permit("pmt_100", 100*time.Millisecond)
	e.now = sec.Add(75 * time.Millisecond)
	id := e.item(t, map[string]any{"assignee": "wrk", "project": pa})
	e.must(t, owner, "item.update", "", map[string]any{"id": id, "title": "d75"})
	if r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose})); err != nil || r.Routed.Routed != RoutedAuto {
		t.Fatalf("routed: %+v %v", r, err)
	}
	permit("pmt_050", 50*time.Millisecond)
	now := sec.Add(time.Second)

	want := "permit:pmt_123:active permit:pmt_100:active decision:d75:active permit:pmt_050:active permit:pmt_000:active"
	for _, limit := range []int{1, 2, 50} {
		if got := keys(e.listAll(t, AutonomousFilter{Limit: limit, Now: now})); got != want {
			t.Errorf("limit %d:\n got %s\nwant %s", limit, got, want)
		}
		if got := keys(e.listAll(t, AutonomousFilter{Since: sec, Limit: limit, Now: now})); got != want {
			t.Errorf("since the whole second, limit %d:\n got %s\nwant %s", limit, got, want)
		}
	}

	decided := sec.Add(250 * time.Millisecond)
	e.permitRow(t, PermitRow{ID: "pmt_own", Flow: flow, Effect: domain.ClassNotifyExternal, Subject: "chat:thread:x", Gen: 1, State: PermitGranted,
		Via: ViaOwner, CreatedAt: sec, DecidedAt: &decided})
	var got PermitRow
	var ok bool
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		got, ok, err = lastAnswer(tx, "chat:thread:x", domain.ClassNotifyExternal, "", sec)
		return
	}); err != nil || !ok || got.ID != "pmt_own" {
		t.Errorf("an answer 250ms after a whole-second since: %+v %v %v", got, ok, err)
	}
}
