package flow

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
)

// The plan ledger (G1, §7.3): a planning turn reports a plan, the expand step materializes it once as flow_unit items
// with blocks relations (upstream to downstream), then starts ready units by weight up to the parallel limit and joins
// when every unit has an outcome. The flow's state keeps only the plan's revision and, until materialized, the draft's
// blob; the units are ledger items read with items.UnitsOf.

// Kernel bounds of a plan (§7.3).
const (
	MaxPlanUnits   = 500 // all units a plan ever has, fix units and dropped ones included
	MaxUnitDeps    = 64
	MaxPlanEdges   = 4000
	MaxAttachBytes = 2 << 20 // the attachments of one turn result (the plan), stored in a blob
	maxUnitIDBytes = 64
	unitTitleBytes = 240
	maxPlanFinding = 50 // plan_invalid findings put into one brief
	// maxEnter bounds the steps one Decide walks through (gates chain into steps); a graph that loops through gates
	// only is handed back rather than spinning.
	maxEnter = 32
)

// Kernel findings put into the next brief when work is sent back (§7.3): a failed gate, a plan that cannot run, or a
// plan reported when the flow already has one.
const (
	FindingGatePrefix  = "gate:"
	FindingPlanInvalid = "plan_invalid:"
	FindingPlanExists  = "plan_exists"
)

// Codes of plan_invalid findings.
const (
	planSize      = "size"
	planID        = "id"
	planTitle     = "title"
	planDep       = "dep"
	planDepsOver  = "deps_over"
	planEdgesOver = "edges_over"
	planCycle     = "cycle"
	planRepo      = "repo"
	planClaim     = "claim"
	planMissing   = "missing"
	planLevel     = "complexity"
)

func planFinding(code, unit, detail string) string {
	if unit == "" {
		unit = "-"
	}
	return FindingPlanInvalid + code + " " + unit + " " + detail
}

// checkPlan is the structural check of a plan (§7.3): size, ids, titles, dependencies, no cycle, and each unit's repo
// one of the project's (repos; omitted, the first). It returns at most maxPlanFinding findings, none when the plan holds.
func checkPlan(us []PlanUnit, repos []string) []string {
	var out []string
	add := func(code, unit, detail string) bool {
		out = append(out, planFinding(code, unit, detail))
		return len(out) < maxPlanFinding
	}
	if len(us) == 0 || len(us) > MaxPlanUnits {
		add(planSize, "", fmt.Sprintf("1 to %d units are needed, the plan has %d", MaxPlanUnits, len(us)))
		return out
	}
	ids := make(map[string]bool, len(us))
	for _, u := range us {
		switch {
		case strings.TrimSpace(u.ID) == "" || ids[u.ID]:
			if !add(planID, u.ID, "every unit needs a unique id") {
				return out
			}
		case len(u.ID) > maxUnitIDBytes:
			if !add(planID, u.ID, "unit ids are at most 64 bytes") {
				return out
			}
		}
		ids[u.ID] = true
	}
	if len(out) > 0 { // dependencies name ids: check them once the ids hold
		return out
	}
	edges := 0
	for _, u := range us {
		if strings.TrimSpace(u.Title) == "" && !add(planTitle, u.ID, "a title is required") {
			return out
		}
		if len(u.Deps) > MaxUnitDeps && !add(planDepsOver, u.ID, fmt.Sprintf("at most %d dependencies", MaxUnitDeps)) {
			return out
		}
		for i, dep := range u.Deps {
			var why string
			switch {
			case !ids[dep] || dep == u.ID:
				why = "depends on " + strconv.Quote(dep) + ", which is not another unit"
			case slices.Contains(u.Deps[:i], dep):
				why = "lists " + strconv.Quote(dep) + " twice"
			}
			if why != "" && !add(planDep, u.ID, why) {
				return out
			}
		}
		edges += len(u.Deps)
		if _, ok := unitRepo(u.Repo, repos); !ok && !add(planRepo, u.ID, strconv.Quote(u.Repo)+" is not a repository of the project") {
			return out
		}
		if !validComplexity(u.Complexity) && !add(planLevel, u.ID, strconv.Quote(u.Complexity)+" is not "+strings.Join(Complexities, ", ")) {
			return out
		}
		for _, c := range u.Claims {
			if strings.TrimSpace(c.Kind) == "" || strings.TrimSpace(c.ID) == "" {
				if !add(planClaim, u.ID, "every claim needs a kind and an id") {
					return out
				}
				break
			}
		}
	}
	if edges > MaxPlanEdges {
		add(planEdgesOver, "", fmt.Sprintf("at most %d dependencies in all, the plan has %d", MaxPlanEdges, edges))
	}
	if len(out) > 0 {
		return out
	}
	if _, cyc := topoOrder(us); cyc != "" {
		add(planCycle, cyc, "the dependencies form a cycle")
	}
	return out
}

// unitRepo is the project repository a unit's repo names (omitted: the first; none when the project lists none).
func unitRepo(repo string, repos []string) (string, bool) {
	if strings.TrimSpace(repo) == "" {
		if len(repos) == 0 {
			return "", true
		}
		return repos[0], true
	}
	for _, r := range repos {
		if projects.SameRepo(r, repo) {
			return r, true
		}
	}
	return "", false
}

// topoOrder gives the indexes of us with every unit after the units it depends on (in submission order among the
// ready ones), or, when the dependencies form a cycle, the smallest id on it.
func topoOrder(us []PlanUnit) (order []int, cycle string) {
	idx := make(map[string]int, len(us))
	for i, u := range us {
		idx[u.ID] = i
	}
	indeg := make([]int, len(us))
	down := make([][]int, len(us))
	for i, u := range us {
		for _, dep := range u.Deps {
			j := idx[dep]
			down[j] = append(down[j], i)
			indeg[i]++
		}
	}
	var queue []int
	for i := range us {
		if indeg[i] == 0 {
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		order = append(order, i)
		for _, k := range down[i] {
			if indeg[k]--; indeg[k] == 0 {
				queue = append(queue, k)
			}
		}
	}
	if len(order) == len(us) {
		return order, ""
	}
	for i, u := range us {
		if indeg[i] > 0 && (cycle == "" || u.ID < cycle) {
			cycle = u.ID
		}
	}
	return nil, cycle
}

// LaidUnit is a unit of a checked plan with its layout: seq (submission order, from 1), weight (how many units depend
// on it, directly or not) and depth (the longest chain of dependencies above it), and its repo resolved.
type LaidUnit struct {
	PlanUnit
	Seq, Weight, Depth int
}

// layout lays out a checked plan (checkPlan found nothing).
func layout(us []PlanUnit, repos []string) []LaidUnit {
	order, _ := topoOrder(us)
	idx := make(map[string]int, len(us))
	out := make([]LaidUnit, len(us))
	for i, u := range us {
		idx[u.ID] = i
		u.Repo, _ = unitRepo(u.Repo, repos)
		u.Title = clipJSON(strings.TrimSpace(u.Title), unitTitleBytes)
		out[i] = LaidUnit{PlanUnit: u, Seq: i + 1}
	}
	for _, i := range order {
		for _, dep := range us[i].Deps {
			out[i].Depth = max(out[i].Depth, out[idx[dep]].Depth+1)
		}
	}
	// below[i] is the set of units that depend on i, directly or not: built from the bottom of the order up.
	words := (len(us) + 63) / 64
	below := make([][]uint64, len(us))
	for k := len(order) - 1; k >= 0; k-- {
		i := order[k]
		if below[i] == nil {
			below[i] = make([]uint64, words)
		}
		for _, dep := range us[i].Deps {
			j := idx[dep]
			if below[j] == nil {
				below[j] = make([]uint64, words)
			}
			below[j][i/64] |= 1 << (i % 64)
			for w := range below[i] {
				below[j][w] |= below[i][w]
			}
		}
	}
	for i := range out {
		for _, w := range below[i] {
			out[i].Weight += bits.OnesCount64(w)
		}
	}
	return out
}

// planned reports whether the flow's plan is materialized.
func (d *decider) planned() bool { p := d.st().Plan; return p != nil && p.Rev > 0 }

// takePlan records the plan a turn reported as the flow's draft, or sends the step back: with plan_exists when the
// flow already has one, with plan_invalid findings when it does not hold. ok is false when the step was sent back.
func (d *decider) takePlan(t *Turn, ref *Plan) bool {
	if d.planned() {
		d.rework(t.Step, []string{FindingPlanExists})
		return false
	}
	units := d.in.Facts.Turn.Plan
	if len(units) == 0 {
		d.rework(t.Step, []string{planFinding(planMissing, "", "the plan's blob could not be read; report the plan again")})
		return false
	}
	if bad := d.checkDraft(units); len(bad) > 0 {
		d.rework(t.Step, bad)
		return false
	}
	d.st().Plan = &PlanState{Draft: &PlanDraft{Blob: ref.Blob, Digest: ref.Digest, Turn: t.ID, Step: t.Step, Units: len(units)}}
	d.draft = units
	return true
}

// expand runs an expand step: the first time, it checks the draft again and materializes it (rev 1); then, and when
// the flow comes back to the step after a revision, it progresses the units. A flow without a plan, or whose draft no
// longer holds, sends the planning step back.
func (d *decider) expand(step packs.Step) {
	if step.Kind() == packs.StepKindSubflow {
		d.subflow(step)
		return
	}
	st := d.st()
	units := d.units() // progressUnits marks skips on its copy: the facts stay as read
	if !d.planned() {
		draft := d.draft
		if draft == nil {
			draft = d.in.Facts.Draft
		}
		by := d.planner(step)
		if st.Plan == nil || st.Plan.Draft == nil || len(draft) == 0 {
			d.rework(by, []string{planFinding(planMissing, "", "the flow has no plan to expand: report one")})
			return
		}
		if bad := d.checkDraft(draft); len(bad) > 0 {
			st.Plan = nil
			d.rework(by, bad)
			return
		}
		laid := layout(draft, d.in.Facts.Repos)
		d.act(Action{Kind: ActMaterialize, Units: laid, Params: map[string]string{"blob": st.Plan.Draft.Blob, "digest": st.Plan.Draft.Digest}})
		st.Plan = &PlanState{Rev: 1}
		units = make([]UnitFact, len(laid))
		for i, u := range laid {
			units[i] = UnitFact{ID: u.ID, Title: u.Title, State: UnitPending, Held: u.Held, Seq: u.Seq, Weight: u.Weight, Deps: u.Deps}
		}
	}
	if w := st.Wait; w == nil || w.Kind != WaitUnits || w.Ref != step.ID {
		d.setWait(&WaitState{Kind: WaitUnits, Since: d.in.Now, Ref: step.ID})
	}
	d.progressUnits(step, units)
}

// checkDraft checks a plan not materialized yet: its structure, then its contracts and integrity rules (§7.3).
func (d *decider) checkDraft(us []PlanUnit) []string {
	if bad := checkPlan(us, d.in.Facts.Repos); len(bad) > 0 {
		return bad
	}
	facts := make([]UnitFact, len(us))
	for i, u := range us {
		facts[i] = factOf(u, d.in.Facts.Repos)
	}
	return d.in.Facts.Rules.check(facts, us)
}

// planner is the step whose plan the expand step runs: the draft's, else the step before the expand step.
func (d *decider) planner(step packs.Step) string {
	if p := d.st().Plan; p != nil && p.Draft != nil && p.Draft.Step != "" {
		return p.Draft.Step
	}
	_, i, _ := d.s.Graph.Step(step.ID)
	return d.s.Graph.Steps[max(i-1, 0)].ID
}

// progressUnits skips pending units a dependency of which did not get done, starts ready units (pending, not held,
// every dependency done) by weight, then submission order, up to the step's parallel limit (parked units do not count
// against it), and joins: no unit pending or running, the step goes on; a parked report no revision handled yet, the
// step goes along its on.again to an increment turn (G2; without one the flow is handed back, upstream_defect); nothing
// running, nothing able to start and no parked unit about to wake, the flow is handed back (flow_step_failed,
// units_held).
func (d *decider) progressUnits(step packs.Step, units []UnitFact) {
	state := make(map[string]string, len(units))
	for _, u := range units {
		state[u.ID] = u.State
		if u.State == UnitDropped && u.Satisfies { // abandoned so that its dependents go on as if it were done
			state[u.ID] = UnitDone
		}
	}
	for changed := true; changed; { // a unit whose dependency was dropped or skipped is skipped
		changed = false
		for i := range units {
			u := &units[i]
			if u.State == UnitPending && slices.ContainsFunc(u.Deps, func(dep string) bool { return state[dep] == UnitDropped || state[dep] == UnitSkipped }) {
				u.State, state[u.ID], changed = UnitSkipped, UnitSkipped, true
				d.act(Action{Kind: ActSkip, Unit: u.ID})
			}
		}
	}
	limit := d.s.Budget.MaxParallel
	if step.Expand != nil && step.Expand.MaxParallel > 0 {
		limit = step.Expand.MaxParallel
	}
	limit = min(max(limit, 1), MaxParallelCap)
	active, parked, pending, unhandled := 0, 0, 0, 0
	waking := false // a parked unit whose report is handled and whose dependencies all ended wakes by itself
	var ready []int
	for i, u := range units {
		switch {
		case u.State == UnitRunning && u.Parked:
			parked++
			if !d.handled(u.Report) {
				unhandled++
			} else if !slices.ContainsFunc(u.Deps, func(dep string) bool { return state[dep] == UnitPending || state[dep] == UnitRunning }) {
				waking = true
			}
		case u.State == UnitRunning:
			active++
		case u.State == UnitPending:
			pending++
			if !u.Held && !slices.ContainsFunc(u.Deps, func(dep string) bool { return state[dep] != UnitDone }) {
				ready = append(ready, i)
			}
		}
	}
	slices.SortFunc(ready, func(a, b int) int {
		return cmp.Or(cmp.Compare(units[b].Weight, units[a].Weight), cmp.Compare(units[a].Seq, units[b].Seq))
	})
	for _, i := range ready[:min(len(ready), max(limit-active, 0))] {
		d.act(Action{Kind: ActExpand, Step: step.ID, Unit: units[i].ID})
		active++
		pending--
	}
	switch {
	case active+parked+pending == 0:
		d.resume()
		d.move(d.s.Graph.Next(step.ID, "advance"))
	case unhandled > 0:
		d.resume()
		if to, ok := step.On["again"]; ok {
			d.move(to)
			return
		}
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": ReasonUpstreamDefect, "step": step.ID})
	case active == 0 && !waking:
		var held []string
		for _, u := range units {
			if u.State == UnitPending && u.Held {
				held = append(held, u.ID)
			}
		}
		d.resume()
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "units_held", "step": step.ID, "units": strings.Join(held[:min(len(held), 20)], ",")})
	}
}

// subflow runs a subflow step: it starts the child flow, waits for it, and goes on along advance when the child is
// done, along fail otherwise.
func (d *decider) subflow(step packs.Step) {
	w := d.st().Wait
	if w == nil || w.Kind != WaitUnits || w.Ref != step.ID {
		d.act(Action{Kind: ActExpand, Step: step.ID, Unit: step.ID})
		d.setWait(&WaitState{Kind: WaitUnits, Since: d.in.Now, Ref: step.ID})
		return
	}
	ph := d.in.Facts.Subflow
	if ph == nil || !ph.Terminal() {
		return
	}
	d.resume()
	key := "advance"
	if *ph != domain.PhaseDone {
		key = "fail"
	}
	d.move(d.s.Graph.Next(step.ID, key))
}
