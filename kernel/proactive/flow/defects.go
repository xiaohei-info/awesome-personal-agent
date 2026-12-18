package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Defect feedback (G2, §7.3): a unit whose review finds a blocking defect in a done upstream unit reports it with
// upstream and anchors and concludes again; instead of reworking it parks (wait upstream on its flow). The flow, at its
// expand step, sends every parked report it has not handled to an increment turn (expand's on.again), which names them
// (spec.turn.handles) and answers with one plan_delta: fix units for them, an abandon, or an empty revision with a
// reason. Applying it records the reports as handled (plan.handled). A parked unit goes on along its own again once its
// report is handled and every unit it directly depends on ended. The kernel adds no kind, ledger or event for defects:
// they are findings, fingerprints, a wait and the plan's revisions, bounded by the fix budgets and a fix chain of one.

// Kernel findings and hand-back reasons of defect feedback.
const (
	FindingUpstreamAdded     = "upstream_added:"     // a parked unit's report got this fix unit
	FindingUpstreamUnchanged = "upstream_unchanged:" // a parked unit's report was handled without a fix; the revision's reason follows
	ReasonFixChain           = "fix_chain"
	ReasonUpstreamDefect     = "upstream_defect"
	LimitFixes               = "fixes"
	LimitFixesPerUnit        = "fixes_per_unit"
)

// anchorsText is a finding's anchors on one line of a brief, each defused like any text a turn reported.
func anchorsText(as []string) string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = oneLine(a)
	}
	return strings.Join(out, " | ")
}

// findingID is a finding's fingerprint id: its id, or for an upstream defect dfx- and the first 16 hexadecimal digits
// of sha256(upstream "\n" anchors sorted, one per line), so the same defect keeps its fingerprint across rounds.
func findingID(f Finding) string {
	if f.Upstream == "" {
		return f.ID
	}
	as := slices.Clone(f.Anchors)
	slices.Sort(as)
	sum := sha256.Sum256([]byte(f.Upstream + "\n" + strings.Join(as, "\n")))
	return "dfx-" + hex.EncodeToString(sum[:])[:16]
}

// upstreamDefects are the blocking upstream defects of a result reported in step, each fingerprint once.
func upstreamDefects(step string, fs []Finding) []UnitDefect {
	var out []UnitDefect
	for _, f := range fs {
		if f.Upstream == "" || !isBlockingFinding(f) {
			continue
		}
		key := step + "/" + findingID(f)
		if !slices.ContainsFunc(out, func(d UnitDefect) bool { return d.Key == key }) {
			out = append(out, UnitDefect{Key: key, Upstream: f.Upstream})
		}
	}
	return out
}

func unitByID(us []UnitFact, id string) (UnitFact, bool) {
	i := slices.IndexFunc(us, func(u UnitFact) bool { return u.ID == id })
	if i < 0 {
		return UnitFact{}, false
	}
	return us[i], true
}

// ---- the reporting unit (pure) ----

// park parks a unit whose turn concluded again with blocking upstream defects (G2): it waits on its flow instead of
// reworking. A fix unit that reports one, or a defect in a fix unit, hands the unit back instead (fix_chain: the fix
// chain is one deep). false when the result names no upstream defect, so the conclusion is reworked as usual.
func (d *decider) park(turn, step string, res *Result) bool {
	defects := upstreamDefects(step, res.Findings)
	p := d.in.Facts.Parent
	if len(defects) == 0 || d.s.Origin != OriginUnit || p == nil {
		return false
	}
	me, _ := unitByID(p.Units, d.s.Unit)
	for _, df := range defects {
		if up, _ := unitByID(p.Units, df.Upstream); len(me.FixOf) > 0 || len(up.FixOf) > 0 {
			d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": ReasonFixChain, "unit": d.s.Unit, "upstream": df.Upstream})
			return true
		}
	}
	d.setWait(&WaitState{Kind: WaitUpstream, Since: d.in.Now, Ref: d.s.ParentFlow, Report: turn, Defects: defects})
	return true
}

// checkUpstream wakes a parked unit once its flow handled its report and every unit it directly depends on ended: a
// dependency abandoned without satisfying its dependents, or skipped, hands it back (upstream_defect); otherwise it goes
// on along its step's again with the fix units added for its defects (upstream_added) or the reason of the revision
// that added none (upstream_unchanged).
func (d *decider) checkUpstream() {
	st, p := d.st(), d.in.Facts.Parent
	w := st.Wait
	if p == nil || d.inFlight() || p.Handled[w.Report] == 0 {
		return
	}
	me, _ := unitByID(p.Units, d.s.Unit)
	var broken string
	for _, dep := range me.Deps {
		u, _ := unitByID(p.Units, dep)
		switch {
		case u.State == UnitPending || u.State == UnitRunning:
			return
		case broken == "" && (u.State == UnitSkipped || u.State == UnitDropped && !u.Satisfies):
			broken = dep
		}
	}
	d.resume()
	if broken != "" {
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": ReasonUpstreamDefect, "unit": d.s.Unit, "upstream": broken})
		return
	}
	var notes []string
	for _, u := range p.Units {
		if slices.ContainsFunc(w.Defects, func(df UnitDefect) bool { return slices.Contains(u.FixOf, df.Key) }) {
			notes = append(notes, FindingUpstreamAdded+u.ID)
		}
	}
	if len(notes) == 0 {
		notes = []string{FindingUpstreamUnchanged + strconv.Itoa(p.Handled[w.Report]) + " " + oneLine(p.Note)}
	}
	d.rework(st.Step, notes)
}

// ---- the flow (pure) ----

// handled reports whether a revision of the flow named the parked report.
func (d *decider) handled(report string) bool {
	p := d.st().Plan
	return p != nil && p.Handled[report] > 0
}

// unhandled are the parked units whose report no revision named yet, in submission order, at most MaxHandles: what an
// increment turn names.
func (d *decider) unhandled() []Handle {
	if !d.planned() {
		return nil
	}
	var out []Handle
	for _, u := range d.units() {
		if u.State == UnitRunning && u.Parked && !d.handled(u.Report) && len(out) < MaxHandles {
			out = append(out, Handle{Unit: u.ID, Report: u.Report})
		}
	}
	return out
}

// pruneHandled drops the handled reports no unit is parked on any more (it woke, or parked again on a new report).
func (d *decider) pruneHandled() {
	p := d.st().Plan
	if p == nil || len(p.Handled) == 0 || len(d.in.Facts.Units) == 0 {
		return
	}
	for r := range p.Handled {
		if !slices.ContainsFunc(d.in.Facts.Units, func(u UnitFact) bool { return u.Parked && u.Report == r }) {
			delete(p.Handled, r)
		}
	}
	if len(p.Handled) == 0 {
		p.Handled = nil
	}
}

// overBudget checks the fix budgets of a revision that adds fix units (fresh): the fix units of the plan as it would be
// (fix_of set, dropped ones included) against max_fixes, and those of each suspected unit (fix_for) against
// max_fixes_per_unit. nil when the revision adds no fix or stays within both; otherwise the flow_budget_exhausted
// parameters.
func overBudget(after []UnitFact, fresh map[string]bool, b Budget) map[string]string {
	live, used := 0, 0
	per := map[string]int{}
	var suspects []string
	for _, u := range after {
		switch {
		case len(u.FixOf) > 0:
			used++
			if u.FixFor != "" {
				per[u.FixFor]++
				if fresh[u.ID] && !slices.Contains(suspects, u.FixFor) {
					suspects = append(suspects, u.FixFor)
				}
			}
		case u.State != UnitDropped && u.State != UnitSkipped:
			live++
		}
	}
	if !slices.ContainsFunc(after, func(u UnitFact) bool { return fresh[u.ID] && len(u.FixOf) > 0 }) {
		return nil
	}
	if m := b.fixesMax(live); used > m {
		return map[string]string{"limit": LimitFixes, "used": strconv.Itoa(used), "max": strconv.Itoa(m)}
	}
	m := b.fixesPerUnitMax()
	for _, s := range suspects {
		if per[s] > m {
			return map[string]string{"limit": LimitFixesPerUnit, "unit": s, "used": strconv.Itoa(per[s]), "max": strconv.Itoa(m)}
		}
	}
	return nil
}

// ---- the ledger's side ----

// checkUpstreams refuses a turn result naming an upstream defect that is not in a done unit upstream of the reporting
// unit, directly or not (result_invalid): only a plan unit reports one.
func checkUpstreams(tx *store.Tx, turn string, res Result) error {
	if !slices.ContainsFunc(res.Findings, func(f Finding) bool { return f.Upstream != "" }) {
		return nil
	}
	ti, err := items.Get(tx, turn)
	if err != nil {
		return err
	}
	ts, _, _ := turnOf(ti)
	fi, err := items.Get(tx, ts.Flow)
	if err != nil {
		return err
	}
	us, ok := unitSpecOf(fi)
	if !ok {
		return resultInvalid("findings: only a unit of a plan reports an upstream defect")
	}
	units, err := unitFacts(tx, us.Flow)
	if err != nil {
		return err
	}
	ups := map[string]bool{}
	for queue := []string{us.ID}; len(queue) > 0; queue = queue[1:] {
		u, _ := unitByID(units, queue[0])
		for _, dep := range u.Deps {
			if !ups[dep] {
				ups[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	for _, f := range res.Findings {
		if u, _ := unitByID(units, f.Upstream); f.Upstream != "" && (!ups[f.Upstream] || u.State != UnitDone) {
			return resultInvalid("finding " + f.ID + ": upstream " + strconv.Quote(f.Upstream) + " is not a done unit this unit depends on")
		}
	}
	return nil
}

// parentFacts reads what a unit needs of its flow while it reports or is parked on an upstream defect (G2): the flow's
// units and handled reports, and, for a parked report handled without a fix, the reason of the revision that handled
// it (from that revision's flow.plan_amended, through the event object index). nil when the flow is gone.
func (s *Service) parentFacts(tx *store.Tx, sp Spec) (*ParentFact, error) {
	p, err := items.Get(tx, sp.ParentFlow)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	psp, ok := specOf(p)
	if !ok {
		return nil, nil
	}
	pf := &ParentFact{}
	if pf.Units, err = unitFacts(tx, p.ID); err != nil {
		return nil, err
	}
	if psp.State.Plan != nil {
		pf.Handled = psp.State.Plan.Handled
	}
	w := sp.State.Wait
	if w == nil || w.Kind != WaitUpstream || pf.Handled[w.Report] == 0 || slices.ContainsFunc(pf.Units, func(u UnitFact) bool {
		return slices.ContainsFunc(w.Defects, func(df UnitDefect) bool { return slices.Contains(u.FixOf, df.Key) })
	}) {
		return pf, nil
	}
	es, err := eventlog.QueryBefore(tx, eventlog.Filter{Object: p.ID, Type: domain.EvFlowPlanAmended}, 0, MaxPlanUnits)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		var pl struct {
			Rev    int    `json:"rev"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(e.Event.Payload, &pl) == nil && pl.Rev == pf.Handled[w.Report] {
			pf.Note = pl.Reason
			break
		}
	}
	return pf, nil
}

// handlesText puts the parked reports an increment turn names into its brief (G2): each defect in full with its
// fingerprint, the reporting unit and the suspected unit, then what the fix budgets have left, and what to answer.
func handlesText(tx *store.Tx, b *strings.Builder, budget Budget, units []UnitFact, hs []Handle) error {
	if len(hs) == 0 {
		return nil
	}
	line := func(format string, a ...any) { fmt.Fprintf(b, format+"\n", a...) }
	line("%s", domain.T("\n停放的单元报告了上游缺陷，本回合点名处理它们（每份报告只点名一次）：",
		"\nParked units reported upstream defects; this turn handles them (each report is named once):"))
	for _, h := range hs {
		ti, err := items.Get(tx, h.Report)
		if err != nil && !notFound(err) {
			return err
		}
		ts, res, _ := turnOf(ti)
		if res == nil {
			line(domain.T("- 单元 %s：报告 %s 读不到", "- unit %s: report %s cannot be read"), h.Unit, h.Report)
			continue
		}
		for _, f := range res.Findings {
			if f.Upstream == "" || !isBlockingFinding(f) {
				continue
			}
			line(domain.T("- 指纹 %s/%s：单元 %s（报告 %s）认为缺陷在单元 %s。锚点：%s。证据：%s",
				"- fingerprint %s/%s: unit %s (report %s) finds the defect in unit %s. Anchors: %s. Evidence: %s"),
				ts.Step, findingID(f), h.Unit, h.Report, f.Upstream, anchorsText(f.Anchors), oneLine(f.Evidence))
		}
	}
	live, used := 0, 0
	per := map[string]int{}
	for _, u := range units {
		switch {
		case len(u.FixOf) > 0:
			used++
			per[u.FixFor]++
		case u.State != UnitDropped && u.State != UnitSkipped:
			live++
		}
	}
	var each []string
	for _, h := range hs {
		for _, u := range units {
			for _, df := range u.Defects {
				if u.ID == h.Unit && !slices.Contains(each, df.Upstream) {
					each = append(each, df.Upstream)
				}
			}
		}
	}
	for i, s := range each {
		each[i] = fmt.Sprintf("%s %d/%d", s, per[s], budget.fixesPerUnitMax())
	}
	line(domain.T("修复预算：全计划 %d/%d；被疑单元 %s。", "Fix budget: %d/%d in the plan; per suspected unit %s."), used, budget.fixesMax(live), strings.Join(each, ", "))
	line("%s", domain.T("交一份 plan_delta：为缺陷插修复单元（purpose fix，fix_of 写上面的指纹）并 add_dep（修复单元 → 报告单元），或放弃单元，或交空修订并写明理由；要本人取舍时交 decide。修复单元不再报上游缺陷，也不作为被疑单元。",
		"Report one plan_delta: add fix units for the defects (purpose fix, fix_of the fingerprints above) with add_dep (fix unit → reporting unit), abandon units, or an empty revision with a reason; conclude decide when the owner must choose. A fix unit reports no upstream defect and is never the suspected unit."))
	return nil
}
