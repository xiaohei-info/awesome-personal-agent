package flow

import (
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// Stub debt (§7.3): a temporary placeholder or unwired implementation left on a production path is reported as a
// finding with stub: true, never left silently. The kernel adds no kind, table or event for it: each flow keeps the
// latest report of each stub id in state.stubs, and the gate stubs_clear refuses the work while any stub id of the flow
// or of its done units (their code is on the integration branch) is open at its latest report. An increment turn wires
// an open one with a fix unit whose fix_of names stub:<id>; that unit reports the same id fixed.

// recordStubs records the stub debts a turn of the flow reported, each as its latest report.
func (d *decider) recordStubs(res *Result) {
	st := d.st()
	for _, f := range res.Findings {
		if !f.Stub {
			continue
		}
		if st.Stubs == nil {
			st.Stubs = map[string]StubDebt{}
		}
		st.Stubs[f.ID] = StubDebt{Open: f.Status != "fixed", At: d.in.Now.UnixMilli()}
	}
}

// openStubs are the stub debts open at their latest report across the flow, its done units and res (a turn just
// reported, not yet recorded), each id with where it was last reported open (a unit id, "" for the flow itself).
func (d *decider) openStubs(res *Result) map[string]string {
	return openStubsOf(d.st().Stubs, d.units(), res, d.in.Now.UnixMilli())
}

// openStubsOf is openStubs over the flow's own stub debts, its units and res reported at now (unix milliseconds). At the
// same instant an open report wins.
func openStubsOf(flow map[string]StubDebt, units []UnitFact, res *Result, now int64) map[string]string {
	type latest struct {
		StubDebt
		where string
	}
	m := map[string]latest{}
	put := func(where string, ss map[string]StubDebt) {
		for id, s := range ss {
			if l, ok := m[id]; !ok || s.At > l.At || s.At == l.At && s.Open {
				m[id] = latest{s, where}
			}
		}
	}
	put("", flow)
	for _, u := range units {
		if u.State == UnitDone {
			put(u.ID, u.Stubs)
		}
	}
	if res != nil {
		for _, f := range res.Findings {
			if f.Stub {
				put("", map[string]StubDebt{f.ID: {Open: f.Status != "fixed", At: now}})
			}
		}
	}
	out := map[string]string{}
	for id, l := range m {
		if l.Open {
			out[id] = l.where
		}
	}
	return out
}

// stubsFinding is the kernel finding of a failed stubs_clear: the open stub debts as stub:<id> (with the unit that
// reported it), what an increment turn's fix unit names in fix_of.
func stubsFinding(open map[string]string) string {
	ids := make([]string, 0, len(open))
	for id, where := range open {
		s := FixOfStubPrefix + oneLine(id)
		if where != "" {
			s += "@" + oneLine(where)
		}
		ids = append(ids, s)
	}
	slices.Sort(ids)
	return FindingGatePrefix + packs.GateStubsClear + " (open: " + strings.Join(ids, ", ") + ")"
}
