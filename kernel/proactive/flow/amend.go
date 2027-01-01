package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Plan revisions (N1, §7.3): a materialized plan changes only by appending and abandoning, in batches checked whole.
// add_unit, add_dep, abandon_unit, hold_unit and set_complexity are the only ops; done units never change. A batch made
// only of fixes (fix units for open blocking findings, and dependencies from them to parked units) and of complexities
// (which role settings a unit's turns take, not what is delivered) applies at once; a batch that
// changes the flow's scope applies at once when the owner submits it, otherwise it becomes the question flow_plan_change
// and applies only when it is answered apply, by the owner or an Agent with "Decide for me" (Q2 = B, Decision 159). Revisions never read the autonomy policy
// and are never recorded as decided for the owner.

// Plan revision ops and add_unit purposes.
const (
	OpAddUnit    = "add_unit"
	OpAddDep     = "add_dep"
	OpAbandon    = "abandon_unit"
	OpHold       = "hold_unit"
	OpComplexity = "set_complexity"
	PurposeFix   = "fix"
	PurposeScope = "scope"
	MaxDeltaOps  = 50
	// MaxDeltaReason is the rune limit of a revision's reason.
	MaxDeltaReason = 500
)

// How a revision was applied (flow.plan_amended via).
const (
	ViaOwner = "owner"
	ViaWork  = "work"
)

// Exit-code-6 reasons of flow.amend and the brief marks of a revision the owner did not apply.
const (
	ReasonPlanRevChanged = "plan_rev_changed"
	ReasonAmendInvalid   = "amend_invalid"
	ChoiceApply          = "apply"
	ChoiceDecline        = "decline"
	MarkPlanStale        = "plan_stale"
	MarkPlanDeclined     = "plan_declined"
)

// Codes of plan_invalid findings a revision adds.
const (
	planOp       = "op"
	planFix      = "fix_of"
	planContract = "contract"
	planRev      = ReasonPlanRevChanged
)

// PlanRules are what a plan is checked against besides its structure (§7.3): the schema of the expand step's contract
// kind, the step's integrity checks and the material documents they read (by kind).
type PlanRules struct {
	Contract map[string]any
	Checks   []integrity.Predicate
	Sources  map[string]any
}

// check runs the contract schema on the units fresh brings (a new plan, or the units a revision adds) and the closed
// integrity checks (closure, scopes, the step's predicates) on units, the plan as it would be. At most maxPlanFinding.
func (r PlanRules) check(units []UnitFact, fresh []PlanUnit) []string {
	var out []string
	if r.Contract != nil {
		for _, u := range fresh {
			var v any
			if len(u.Contract) > 0 && json.Unmarshal(u.Contract, &v) != nil {
				out = append(out, planFinding(planContract, u.ID, "the contract is not JSON"))
			} else if err := jsonschema.Validate(r.Contract, v, "contract"); err != nil {
				out = append(out, planFinding(planContract, u.ID, err.Error()))
			}
			if len(out) >= maxPlanFinding {
				return out
			}
		}
	}
	for _, v := range integrity.CheckPlan(n2(units), r.Checks, r.Sources) {
		if len(out) >= maxPlanFinding {
			break
		}
		detail := v.Detail
		if v.Check != "" {
			detail = v.Check + ": " + detail
		}
		out = append(out, planFinding(v.Code, v.Unit, detail))
	}
	return out
}

// factOf is a reported unit as a pending unit fact, its repo resolved to the project's (omitted: the first): the
// integrity checks compare repos, so the projection never sees the unit as written. A repo the project does not have
// stays as written, for the structural check to refuse.
func factOf(u PlanUnit, repos []string) UnitFact {
	repo, ok := unitRepo(u.Repo, repos)
	if !ok {
		repo = u.Repo
	}
	return UnitFact{ID: u.ID, Title: u.Title, State: UnitPending, Held: u.Held, Deps: u.Deps, Repo: repo, Inputs: u.Inputs, Outputs: u.Outputs,
		Scope: u.Scope, Claims: u.Claims, Complexity: u.Complexity}
}

// planOf is units as a plan, for the structural check.
func planOf(units []UnitFact) []PlanUnit {
	out := make([]PlanUnit, len(units))
	for i, u := range units {
		out[i] = PlanUnit{ID: u.ID, Title: u.Title, Repo: u.Repo, Deps: u.Deps, Inputs: u.Inputs, Outputs: u.Outputs, Scope: u.Scope, Claims: u.Claims, Held: u.Held,
			Complexity: u.Complexity}
	}
	return out
}

// n2 projects units for the integrity checks. A running unit is running whatever its phase (open, waiting, parked,
// needs_input); a dropped unit is abandoned (satisfying its dependents only when abandoned so), a skipped one skipped.
func n2(units []UnitFact) []integrity.Unit {
	out := make([]integrity.Unit, len(units))
	for i, u := range units {
		st := integrity.StatusAbandoned
		switch u.State {
		case UnitPending:
			st = integrity.StatusPending
		case UnitRunning:
			st = integrity.StatusRunning
		case UnitDone:
			st = integrity.StatusDone
		case UnitSkipped:
			st = integrity.StatusSkipped
		}
		cs := make([]integrity.Claim, len(u.Claims))
		for k, c := range u.Claims {
			cs[k] = integrity.Claim{Kind: c.Kind, ID: c.ID}
		}
		out[i] = integrity.Unit{ID: u.ID, Repo: u.Repo, Deps: u.Deps, Inputs: u.Inputs, Outputs: u.Outputs, Scope: u.Scope, Claims: cs, FixOf: u.FixOf,
			Status: st, Satisfies: u.Satisfies}
	}
	return out
}

// checkOps checks a revision's shape (exit code 6 on a command, result_invalid on a turn result): at most MaxDeltaOps
// known ops, a reason of at most MaxDeltaReason runes, required when there is no op.
func checkOps(ops []PlanOp, reason string) string {
	switch {
	case len(ops) > MaxDeltaOps:
		return fmt.Sprintf("at most %d ops", MaxDeltaOps)
	case utf8.RuneCountInString(reason) > MaxDeltaReason:
		return fmt.Sprintf("reason is longer than %d characters", MaxDeltaReason)
	case len(ops) == 0 && blank(reason):
		return "a revision without ops needs a reason"
	}
	for _, op := range ops {
		if !slices.Contains([]string{OpAddUnit, OpAddDep, OpAbandon, OpHold, OpComplexity}, op.Op) {
			return "op " + strconv.Quote(op.Op) + " is not add_unit, add_dep, abandon_unit, hold_unit or set_complexity"
		}
	}
	return ""
}

// checkDelta applies a revision's ops to the plan's units in memory and checks the result whole: each op's own rule,
// then the plan's structure and its integrity rules. open are the flow's open blocking findings (what a fix unit may
// fix; besides them, the upstream defects parked units reported, G2). It returns the units as they would be (a fix unit
// with fix_for, the unit its parked defects are in), the findings (none when the revision holds) and whether it changes
// the flow's scope (anything but fix units, dependencies from them to parked units, and complexities).
func checkDelta(ops []PlanOp, units []UnitFact, repos []string, open map[string]bool, rules PlanRules) (after []UnitFact, bad []string, scope bool) {
	add := func(code, unit, detail string) { bad = append(bad, planFinding(code, unit, detail)) }
	after = slices.Clone(units)
	at := make(map[string]int, len(units))
	seq := 0
	for i, u := range units {
		at[u.ID] = i
		seq = max(seq, u.Seq)
	}
	existing := func(id string) (int, bool) { i, ok := at[id]; return i, ok && i < len(units) }
	parked := map[string]string{} // the defects parked units reported -> the suspected unit (G2)
	for _, u := range units {
		for _, df := range u.Defects {
			parked[df.Key] = df.Upstream
		}
	}
	fixes := map[string]bool{} // fix units this revision adds
	var fresh []PlanUnit
	for _, op := range ops {
		switch op.Op {
		case OpAddUnit:
			fixFor := ""
			switch op.Purpose {
			case PurposeFix:
				fixes[op.ID] = true
				if len(op.FixOf) == 0 {
					add(planFix, op.ID, "a fix unit names the open blocking findings it fixes in fix_of")
				}
				for _, f := range op.FixOf {
					up, isDefect := parked[f]
					switch {
					case !open[f] && !isDefect:
						add(planFix, op.ID, strconv.Quote(f)+" is not an open blocking finding of the flow")
					case isDefect && fixFor != "" && up != fixFor:
						add(planFix, op.ID, "a fix unit fixes upstream defects of one unit: "+strconv.Quote(fixFor)+" and "+strconv.Quote(up))
					case isDefect:
						fixFor = up
					}
				}
			case PurposeScope:
				scope = true
				if len(op.FixOf) > 0 {
					add(planFix, op.ID, "only a fix unit has fix_of")
				}
			default:
				add(planOp, op.ID, "purpose must be fix or scope")
			}
			seq++
			f := factOf(op.PlanUnit, repos)
			f.Seq, f.FixOf, f.FixFor = seq, op.FixOf, fixFor
			if _, dup := at[op.ID]; !dup {
				at[op.ID] = len(after)
			}
			after = append(after, f)
			fresh = append(fresh, op.PlanUnit)
		case OpAddDep:
			j, ok := at[op.To]
			_, from := at[op.From]
			switch {
			case !ok || !from:
				add(planDep, op.To, "add_dep names a unit the plan does not have")
			case after[j].State == UnitDone:
				add(planDep, op.To, "a done unit takes no new dependency")
			case slices.Contains(after[j].Deps, op.From):
				add(planDep, op.To, "already depends on "+strconv.Quote(op.From))
			default:
				after[j].Deps = append(slices.Clone(after[j].Deps), op.From)
			}
			if !(fixes[op.From] && ok && after[j].Parked) {
				scope = true
			}
		case OpAbandon:
			scope = true
			j, ok := existing(op.Unit)
			switch {
			case !ok:
				add(planOp, op.Unit, "abandon_unit names a unit the plan does not have")
			case after[j].State == UnitPending, after[j].State == UnitSkipped, after[j].State == UnitRunning && after[j].Phase == domain.PhaseNeedsInput:
				after[j].State, after[j].Satisfies = UnitDropped, op.Satisfies
			default:
				add(planOp, op.Unit, "only a pending, skipped or handed-back unit is abandoned; the owner stops a running one first")
			}
		case OpHold:
			scope = true
			j, ok := existing(op.Unit)
			if !ok || after[j].State != UnitPending {
				add(planOp, op.Unit, "only a pending unit is held or released")
			} else {
				after[j].Held = op.Held
			}
		case OpComplexity:
			j, ok := existing(op.Unit)
			if !ok || after[j].State != UnitPending && after[j].State != UnitRunning {
				add(planOp, op.Unit, "only a pending or running unit takes a complexity")
			} else {
				after[j].Complexity = op.Complexity // checked with the plan
			}
		default:
			add(planOp, "-", "op must be add_unit, add_dep, abandon_unit, hold_unit or set_complexity")
		}
		if len(bad) >= maxPlanFinding {
			return after, bad[:maxPlanFinding], scope
		}
	}
	if len(bad) > 0 {
		return after, bad, scope
	}
	if bad = checkPlan(planOf(after), repos); len(bad) > 0 {
		return after, bad, scope
	}
	return after, rules.check(after, fresh), scope
}

// opsSummary is a short summary of a revision's ops, for the question and the event.
func opsSummary(ops []PlanOp) string {
	parts := make([]string, 0, len(ops))
	for _, op := range ops {
		switch op.Op {
		case OpAddUnit:
			parts = append(parts, op.Op+":"+op.ID+"("+op.Purpose+")")
		case OpAddDep:
			parts = append(parts, op.Op+":"+op.From+">"+op.To)
		case OpHold:
			parts = append(parts, op.Op+":"+op.Unit+"="+strconv.FormatBool(op.Held))
		case OpComplexity:
			parts = append(parts, op.Op+":"+op.Unit+"="+op.Complexity)
		default:
			parts = append(parts, op.Op+":"+op.Unit)
		}
	}
	return clipJSON(strings.Join(parts, ", "), 500)
}

// ---- the flow engine's side (pure) ----

// openFindings are what a fix unit of the flow may fix (openFixable).
func (d *decider) openFindings() map[string]bool { return openFixable(d.st(), d.units()) }

// openFixable are the flow's open blocking findings (fingerprint keys <step>/<finding id>) and the open stub debts of
// the flow and its done units (stub:<id>): what a fix unit may name in fix_of, for the engine and flow.amend alike.
func openFixable(st *State, units []UnitFact) map[string]bool {
	out := map[string]bool{}
	for k, f := range st.Fingerprints {
		if f.Open {
			out[k] = true
		}
	}
	for id := range openStubsOf(st.Stubs, units, nil, 0) {
		out[FixOfStubPrefix+id] = true
	}
	return out
}

// units are the plan's units as this step sees them: as read, or as a revision applied in this step left them.
func (d *decider) units() []UnitFact {
	if d.amended != nil {
		return slices.Clone(d.amended)
	}
	return slices.Clone(d.in.Facts.Units)
}

// takeDelta takes the plan revision a turn reported (open: the flow's open blocking findings before this turn's
// findings counted): a fix-only revision applies at once (via work); one that changes the scope waits for the owner
// (state.plan.change, asked by the guarantee). A revision that cannot apply sends the step back; one over a fix budget
// hands the flow back (flow_budget_exhausted); ok is false then. A revision of a turn naming parked reports (handles)
// handles them when it applies, an empty one too (G2).
func (d *decider) takeDelta(t *Turn, pd *PlanDelta, open map[string]bool) bool {
	st := d.st()
	ops, handles := d.in.Facts.Turn.Delta, d.in.Facts.Turn.Handles
	switch {
	case !d.planned():
		d.rework(t.Step, []string{planFinding(planMissing, "", "the flow has no plan to revise")})
		return false
	case pd.BaseRev != st.Plan.Rev || st.Plan.Change != nil:
		d.rework(t.Step, []string{planFinding(planRev, "", fmt.Sprintf("base_rev is %d, the plan is at revision %d or has a revision waiting for the owner; revise it again", pd.BaseRev, st.Plan.Rev))})
		return false
	case pd.Blob == "" && len(handles) > 0: // no ops: the revision only handles the turn's parked reports
		d.amend(nil, d.units(), ViaWork, t.Executor, "", pd.Reason, handles, "")
		return true
	case pd.Blob == "":
		return true // no ops: nothing to apply
	case len(ops) == 0:
		d.rework(t.Step, []string{planFinding(planMissing, "", "the revision's blob could not be read; report it again")})
		return false
	}
	after, bad, scope := checkDelta(ops, d.units(), d.in.Facts.Repos, open, d.in.Facts.Rules)
	if len(bad) > 0 {
		d.rework(t.Step, bad)
		return false
	}
	if over := overBudget(after, added(ops), d.s.Budget); over != nil {
		d.handBack(domain.AskFlowBudgetExhausted, over)
		return false
	}
	if scope {
		st.Plan.Change = &PlanChange{Blob: pd.Blob, BaseRev: pd.BaseRev, By: t.Executor, Ops: opsSummary(ops), Open: fixedOpen(ops, open),
			Reason: pd.Reason, Handles: handles}
		return true
	}
	d.amend(ops, after, ViaWork, t.Executor, pd.Blob, pd.Reason, handles, "")
	return true
}

// added are the units a revision adds.
func added(ops []PlanOp) map[string]bool {
	out := map[string]bool{}
	for _, op := range ops {
		if op.Op == OpAddUnit {
			out[op.ID] = true
		}
	}
	return out
}

// fixedOpen are the open blocking findings the fix units of ops fix: a revision waiting for the owner keeps them, so
// the owner's apply checks it against the findings it was checked against, not the ones the turn closed since.
func fixedOpen(ops []PlanOp, open map[string]bool) []string {
	var out []string
	for _, op := range ops {
		for _, f := range op.FixOf {
			if open[f] && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// amend applies a checked revision: the plan's revision goes up by one, the units this step sees are the ones after it,
// and the parked reports the revision's turn named are handled by it (G2).
func (d *decider) amend(ops []PlanOp, after []UnitFact, via, by, blob, reason string, handles []Handle, decision string) {
	p := d.st().Plan
	p.Rev++
	var named []string
	for _, h := range handles {
		if p.Handled == nil {
			p.Handled = map[string]int{}
		}
		p.Handled[h.Report] = p.Rev
		if u, ok := unitByID(after, h.Unit); ok {
			named = append(named, u.Item)
		}
	}
	d.amended = after
	d.act(Action{Kind: ActAmend, Ops: ops, After: after, Params: map[string]string{"via": via, "by": by, "blob": blob,
		"base_rev": strconv.Itoa(p.Rev - 1), "decision": decision, "reason": reason, "handled": strings.Join(named, ",")}})
}

// askPlanChange puts the revision waiting for the owner as the flow's question, once (the guarantee calls it).
func (d *decider) askPlanChange() {
	st := d.st()
	if !planChangeUnasked(*st) {
		return
	}
	ch := st.Plan.Change
	params := map[string]string{"rev": strconv.Itoa(ch.BaseRev + 1), "base_rev": strconv.Itoa(ch.BaseRev), "by": ch.By, "ops": ch.Ops, "delta_blob": ch.Blob}
	d.ask(Pending{Origin: FromPlan, Code: domain.AskFlowPlanChange, Params: params, FreeText: true,
		Question: domain.T("这次计划修订改了流程的业务范围，要应用吗？", "This plan revision changes the flow's scope. Apply it?"),
		Options:  []domain.AskOption{{ID: ChoiceApply, Label: domain.T("应用", "Apply")}, {ID: ChoiceDecline, Label: domain.T("不应用", "Do not apply")}}})
}

// planChangeUnasked reports whether a revision waits for the owner and its question is neither asked nor queued.
func planChangeUnasked(st State) bool {
	if st.Plan == nil || st.Plan.Change == nil {
		return false
	}
	asked := func(p Pending) bool { return p.Code == domain.AskFlowPlanChange }
	return !(st.Asked != nil && asked(*st.Asked)) && !slices.ContainsFunc(st.Pending, asked)
}

// planChangeAnswered applies the owner's answer to flow_plan_change: apply checks the revision again against the plan
// as it is now and applies it (via owner) or, when it no longer holds, leaves plan_stale for the next brief; any other
// answer applies nothing and leaves plan_declined with the owner's note. A revision not applied still handles the parked
// reports it named, at the plan's current revision. Either way the flow goes back to its expand
// step, which starts what is ready and joins again; the generation does not change.
func (d *decider) planChangeAnswered(q *Pending, choice, text string, ev int64) {
	st := d.st()
	ch := st.Plan.Change
	st.Plan.Change = nil
	mark := MarkPlanDeclined
	if choice == ChoiceApply && ch != nil {
		open := d.openFindings()
		for _, f := range ch.Open {
			open[f] = true
		}
		after, bad, _ := checkDelta(d.in.Facts.Change, d.units(), d.in.Facts.Repos, open, d.in.Facts.Rules)
		over := overBudget(after, added(d.in.Facts.Change), d.s.Budget)
		if ch.BaseRev == st.Plan.Rev && len(d.in.Facts.Change) > 0 && len(bad) == 0 && over == nil {
			decision := ""
			if ev > 0 {
				decision = strconv.FormatInt(ev, 10)
			}
			d.amend(d.in.Facts.Change, after, ViaOwner, ch.By, ch.Blob, ch.Reason, ch.Handles, decision)
			mark = ""
		} else {
			mark = MarkPlanStale
		}
	}
	if mark != "" {
		st.Decided = append(st.Decided, Decided{Code: q.Code, Question: q.Question, Choice: mark, Text: text, Via: "owner"})
		// The parked reports the revision named are answered all the same, at the revision in force: the parked units go
		// on (upstream_unchanged) instead of the flow naming them again in a loop of declined revisions.
		if ch != nil && len(ch.Handles) > 0 {
			if st.Plan.Handled == nil {
				st.Plan.Handled = map[string]int{}
			}
			for _, h := range ch.Handles {
				st.Plan.Handled[h.Report] = st.Plan.Rev
			}
		}
	}
	d.phase = domain.PhaseOpen
	if step, ok := d.s.Graph.ExpandStep(); ok && st.Step != step.ID {
		st.Step, st.Wait = step.ID, nil
	} else if st.Wait != nil {
		d.phase = domain.PhaseWaiting
	}
}

// ---- the ledger's side ----

// packOf is the loaded pack of the flow's playbook; nil when there is none.
func (s *Service) packOf(sp Spec) *packs.Pack {
	if s.o.Packs == nil {
		return nil
	}
	name, _, _ := strings.Cut(sp.Pack, "@")
	pk, _ := s.o.Packs.Get(name)
	return pk
}

// unitContract is the schema of the contract kind the expand step names; nil when it names none.
func unitContract(pk *packs.Pack, step packs.Step) map[string]any {
	if pk == nil || step.Expand == nil || step.Expand.Contract == "" {
		return nil
	}
	m, _ := pk.MaterialKind(step.Expand.Contract)
	return m.Schema
}

// reportSchema is the output schema of the flow's turns, with the unit contract its playbook declares.
func (s *Service) reportSchema(sp Spec) json.RawMessage {
	if sp.Graph == nil {
		return ResultSchema(nil)
	}
	step, _ := sp.Graph.ExpandStep()
	return ResultSchema(unitContract(s.packOf(sp), step))
}

// planRules reads what the flow's plan is checked against: the contract kind's schema from the loaded pack and the
// material of each kind the expand step's checks read, resolved and decoded as artifact checks resolve them
// (resolveCheckSource: the flow's own outputs first, then its basis, then the project's newest; JSON, YAML or the
// front matter of a document), so the flow reads its own documents, not another flow's in the same project. A
// material that does not resolve is left out and its checks report source_missing.
func (s *Service) planRules(tx *store.Tx, it domain.Item, sp Spec) (PlanRules, error) {
	var r PlanRules
	if sp.Graph == nil {
		return r, nil
	}
	step, ok := sp.Graph.ExpandStep()
	if !ok {
		return r, nil
	}
	pk := s.packOf(sp)
	r.Contract = unitContract(pk, step)
	for _, raw := range step.Expand.Checks {
		pred, err := integrity.ParsePredicate(raw)
		if err != nil { // checked when the pack loaded
			continue
		}
		r.Checks = append(r.Checks, pred)
		for _, p := range []integrity.Path{pred.Left, pred.Right} {
			k := p.Source
			if k == "" || k == integrity.SourcePlan || k == integrity.SourceThis || k == integrity.SourceUnit || r.Sources[k] != nil {
				continue
			}
			doc, reason, err := resolveCheckSource(tx, it, sp, pk, k, nil)
			if err != nil {
				return r, err
			}
			if reason == "" && doc != nil {
				if r.Sources == nil {
					r.Sources = map[string]any{}
				}
				r.Sources[k] = doc
			}
		}
	}
	return r, nil
}

// applyDelta writes a checked revision (a.Ops, a.After) on the plan of flow, whose spec already holds the new revision:
// new units are created like materialized ones (spec.unit rev the new revision, fix_of), dependencies into existing
// units added as blocks relations, abandoned units dropped (spec.unit.dropped abandoned, satisfies), held ones and complexities revised;
// flow.plan_amended follows.
func (s *Service) applyDelta(c *command.Ctx, flow domain.Item, sp Spec, a Action, repos []string, x *unitIndex) error {
	if err := x.load(c.Tx); err != nil {
		return err
	}
	rev := sp.State.Plan.Rev
	// shortcut: only the new units get their weight and depth; earlier units keep theirs, so the order they start in
	// does not count the units a revision added below them. Update every unit when that order matters.
	plain := planOf(a.After)
	laid := layout(plain, repos)
	order, cyc := topoOrder(plain) // upstream first, so a new unit's new dependencies exist when it is created
	if cyc != "" {
		return fmt.Errorf("flow %s: revised plan has a cycle at %s", flow.ID, cyc)
	}
	adds := map[string]PlanOp{}
	for _, op := range a.Ops {
		if op.Op == OpAddUnit {
			adds[op.ID] = op
		}
	}
	for _, i := range order {
		u := laid[i]
		op, ok := adds[u.ID]
		if !ok || x.ids[u.ID] != "" {
			continue
		}
		u.Brief, u.Contract = op.Brief, op.Contract
		fixFor := ""
		if f, ok := unitByID(a.After, u.ID); ok {
			fixFor = f.FixFor
		}
		if err := s.createUnit(c, flow, sp.Depth, UnitSpec{Rev: rev, FixOf: op.FixOf, FixFor: fixFor}, u, x); err != nil {
			return err
		}
	}
	reason := "plan revision " + strconv.Itoa(rev) + " of flow " + flow.ID
	for _, op := range a.Ops {
		switch op.Op {
		case OpAddDep:
			if _, isNew := adds[op.To]; isNew { // created with it
				continue
			}
			payload, added, err := items.Relate(c.Tx, x.ids[op.From], x.ids[op.To], domain.RelBlocks, c.Now())
			if err != nil {
				return err
			}
			if !added { // already there (a replayed step)
				continue
			}
			if _, err := command.Bump(c.Tx, x.ids[op.From]); err != nil {
				return err
			}
			if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: x.ids[op.From], Reason: reason, Payload: payload}); err != nil {
				return err
			}
		case OpAbandon:
			if err := s.dropUnit(c, x.ids[op.Unit], DroppedAbandoned, op.Satisfies, "unit abandoned: "+reason); err != nil {
				return err
			}
		case OpHold:
			if err := s.reviseUnit(c, x.ids[op.Unit], "flow.unit_held", reason, func(us *UnitSpec) { us.Held = op.Held }); err != nil {
				return err
			}
		case OpComplexity:
			if err := s.reviseUnit(c, x.ids[op.Unit], "flow.unit_complexity", reason, func(us *UnitSpec) { us.Complexity = op.Complexity }); err != nil {
				return err
			}
		}
	}
	payload := map[string]any{"rev": rev, "base_rev": rev - 1, "via": a.Params["via"], "by": a.Params["by"], "ops": opsSummary(a.Ops),
		"delta_blob": a.Params["blob"]}
	if v := a.Params["decision"]; v != "" {
		payload["decision"] = v
	}
	if v := a.Params["reason"]; v != "" {
		payload["reason"] = v
	}
	if v := a.Params["handled"]; v != "" { // the parked units whose reports this revision handled (G2): each gets SigUpstream
		payload["handled"] = strings.Split(v, ",")
	}
	return emitFlow(c, domain.EvFlowPlanAmended, flow.ID, fmt.Sprintf("plan revised to %d (%s)", rev, a.Params["via"]), payload)
}

// reviseUnit changes spec.unit of a unit that has not ended; the flow of a running one follows its complexity, which its
// next turn reads.
func (s *Service) reviseUnit(c *command.Ctx, id, op, reason string, set func(*UnitSpec)) error {
	_, _, snap, err := items.Revise(c.Tx, id, op, c.Now(), func(x *domain.Item) error {
		us, _ := unitSpecOf(*x)
		set(&us)
		var err error
		if x.Spec, err = withSpec(x.Spec, "unit", us); err != nil {
			return err
		}
		if sp, ok := specOf(*x); ok && sp.Complexity != us.Complexity {
			sp.Complexity = us.Complexity
			x.Spec, err = withSpec(x.Spec, "flow", sp)
		}
		return err
	})
	if err != nil {
		return err
	}
	if _, err := command.Bump(c.Tx, id); err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: id, Reason: reason, Payload: snap})
	return err
}

// ---- flow.amend ----

type amendIn struct {
	ID      string   `json:"id"`
	BaseRev int      `json:"base_rev"`
	Ops     []PlanOp `json:"ops"`
	Reason  string   `json:"reason,omitempty"`
}

// pastExpand reports whether a playbook flow's step comes after its expand step: the graph does not lead it back there
// unless a turn sends it back.
func pastExpand(sp Spec) bool {
	if sp.Graph == nil {
		return false
	}
	x, ok := sp.Graph.ExpandStep()
	if !ok {
		return false
	}
	_, i, _ := sp.Graph.Step(x.ID)
	_, j, ok := sp.Graph.Step(sp.State.Step)
	return ok && j > i
}

func amendRefused(reason, why, next string) error {
	e := domain.NewError(domain.CodeConflict, why, next)
	e.Reason = reason
	return e
}

// amend is flow.amend (§7.3): a revision of a flow's materialized plan, checked whole against the plan as it is. The
// owner's revision, and a fix-only one, apply in the command (flow.plan_amended); a revision that changes the scope,
// from anyone else, waits for the owner (state.plan.change, the question flow_plan_change) and the command returns
// {routed: asked, question: <flow>}. "Organize items".
func (s *Service) amend() command.Spec {
	parse := func(in json.RawMessage) (amendIn, error) {
		var v amendIn
		return v, decode(in, &v)
	}
	// prepare checks the revision against the flow in tx and gives what applying it needs.
	type prepared struct {
		it    domain.Item
		sp    Spec
		after []UnitFact
		repos []string
		scope bool
		open  map[string]bool
	}
	prepare := func(tx *store.Tx, v amendIn) (prepared, error) {
		var p prepared
		if len(v.Ops) == 0 {
			return p, invalid("ops are required")
		}
		if why := checkOps(v.Ops, v.Reason); why != "" {
			return p, invalid(why)
		}
		it, err := items.Get(tx, v.ID)
		if err != nil {
			return p, err
		}
		sp, ok := specOf(it)
		switch {
		case !items.ActiveFlow(it) || !ok:
			return p, conflict(v.ID+" is not an active flow", "read it with apa flow show")
		case sp.State.Plan == nil || sp.State.Plan.Rev == 0:
			return p, conflict("the flow has no materialized plan", "a plan is revised once its expand step has started")
		case it.Phase == domain.PhaseReview || pastExpand(sp):
			// Nothing would start the units it adds: the flow does not come back to its expand step by itself.
			return p, conflict("the flow is past its expand step ("+sp.State.Step+", "+string(it.Phase)+")",
				"revise the plan once the flow is back at its expand step or a step before it")
		case v.BaseRev != sp.State.Plan.Rev || sp.State.Plan.Change != nil:
			return p, amendRefused(ReasonPlanRevChanged, fmt.Sprintf("base_rev is %d, the plan is at revision %d or has a revision waiting for the owner", v.BaseRev, sp.State.Plan.Rev),
				"read the plan again and revise it against its current revision")
		}
		units, err := unitFacts(tx, it.ID)
		if err != nil {
			return p, err
		}
		proj, err := projectOf(tx, it)
		if err != nil {
			return p, err
		}
		if proj != nil {
			for _, r := range proj.Repos {
				p.repos = append(p.repos, r.Remote)
			}
		}
		rules, err := s.planRules(tx, it, sp)
		if err != nil {
			return p, err
		}
		open := openFixable(&sp.State, units)
		after, bad, scope := checkDelta(v.Ops, units, p.repos, open, rules)
		if len(bad) > 0 {
			return p, amendRefused(ReasonAmendInvalid, "the revision does not hold: "+strings.Join(bad[:min(len(bad), 10)], "; "), "fix the ops and submit the whole batch again")
		}
		if over := overBudget(after, added(v.Ops), sp.Budget); over != nil {
			return p, amendRefused(ReasonAmendInvalid, fmt.Sprintf("the revision is over the fix budget (%s: %s of %s)", over["limit"], over["used"], over["max"]),
				"raise the fix budget with flow.budget, or add fewer fix units")
		}
		p.it, p.sp, p.after, p.scope, p.open = it, sp, after, scope, open
		return p, nil
	}
	return command.Spec{Name: "flow.amend", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, Unbounded: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			if len(in) > MaxAttachBytes {
				return invalid("the revision is larger than 2 MB")
			}
			v, err := parse(in)
			if err != nil {
				return err
			}
			_, err = prepare(tx, v)
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			p, err := prepare(c.Tx, v)
			if err != nil {
				return nil, err
			}
			by := c.Caller.Actor.Principal
			d := PlanDelta{Ops: v.Ops}
			if err := s.storeDelta(&d); err != nil {
				return nil, err
			}
			sp := p.sp
			via, out := ViaWork, map[string]any{"id": p.it.ID}
			switch {
			case c.Caller.Level == authz.LevelWeb:
				via = ViaOwner
			case p.scope: // changes the scope and the owner did not submit it: the owner decides (Q2 = B)
				sp.State.Plan.Change = &PlanChange{Blob: d.Blob, BaseRev: v.BaseRev, By: by, Ops: opsSummary(v.Ops), Open: fixedOpen(v.Ops, p.open), Reason: v.Reason}
				out["routed"], out["question"] = "asked", p.it.ID
			}
			if sp.State.Plan.Change == nil {
				sp.State.Plan.Rev++
				out["rev"], out["via"] = sp.State.Plan.Rev, via
				a := Action{Kind: ActAmend, Ops: v.Ops, After: p.after, Params: map[string]string{"via": via, "by": by, "blob": d.Blob, "reason": v.Reason}}
				if err := s.applyDelta(c, p.it, sp, a, p.repos, &unitIndex{flow: p.it.ID}); err != nil {
					return nil, err
				}
			}
			_, it, snap, err := items.Revise(c.Tx, p.it.ID, "flow.amend", c.Now(), func(x *domain.Item) error {
				var err error
				x.Spec, err = withSpec(x.Spec, "flow", sp)
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: it.ID, Reason: reasonOr(v.Reason, "plan revision"), Payload: snap}); err != nil {
				return nil, err
			}
			if sp.State.Plan.Change != nil {
				return out, emitFlow(c, domain.EvFlowUpdated, it.ID, reasonOr(v.Reason, "plan revision for the owner"),
					map[string]any{"field": "plan", "base_rev": v.BaseRev, "ops": sp.State.Plan.Change.Ops})
			}
			return out, nil
		}}
}
