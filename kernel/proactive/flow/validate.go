package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// ValidationContextVersion is OfflineValidationContext.V.
const ValidationContextVersion = 1

// OfflineValidationContext is what a turn result is checked against away from the APA host (§7.3): a cross-host turn
// gets it as materials/validation-context.json, and `apa flow validate-turn` checks a result against it with no ledger,
// no network and no key. It holds the turn's contract and rules only, never a secret or a credential.
type OfflineValidationContext struct {
	V    int    `json:"v"`
	Flow string `json:"flow"`
	Turn string `json:"turn"`
	Step string `json:"step"`
	// Pass are the step's pass gates (checked on advance) and Requires the flow's (checked on done).
	Pass     []string `json:"pass,omitempty"`
	Requires []string `json:"requires,omitempty"`
	// ReportSchema is the turn result contract as a JSON Schema (ResultSchema).
	ReportSchema json.RawMessage `json:"report_schema"`
	// MaterialSchemas are the kinds the step produces (format, schema, checks); UnitContract the schema of a plan unit's
	// contract and PlanChecks the expand step's integrity checks; Sources the material documents those checks read.
	MaterialSchemas map[string]packs.MaterialKind `json:"material_schemas,omitempty"`
	UnitContract    map[string]any                `json:"unit_contract,omitempty"`
	PlanChecks      []string                      `json:"plan_checks,omitempty"`
	Sources         map[string]any                `json:"sources,omitempty"`
	// Obligations are the ids derived for the turn (null: the turn has none, and answers are refused).
	Obligations []string `json:"obligations"`
	// Repos are the project's repositories (a unit's repo is one of them); PlanRev the plan's revision (0: none yet)
	// and UnitIDs its units, what a plan_delta is made against.
	Repos []string `json:"repos,omitempty"`
	// Integration is the flow's integration branch and FlowBases its base branch in each of Repos (empty: the default
	// branch), absent when it is the default branch everywhere: for the turn to read, the checks do not use them.
	Integration string            `json:"integration,omitempty"`
	FlowBases   map[string]string `json:"flow_bases,omitempty"`
	PlanRev     int               `json:"plan_rev"`
	UnitIDs     []string          `json:"unit_ids,omitempty"`
	// Held are the keys that hold the flow, what decision.waives may name; Waived those the owner accepted.
	Held   []string `json:"held,omitempty"`
	Waived []string `json:"waived,omitempty"`
	// DecisionClasses are the classes a decide conclusion may carry.
	DecisionClasses []domain.AskClass `json:"decision_classes"`
}

// offlineGates are the gates a result decides by itself; the others (small_change, fact_seen) read the ledger.
var offlineGates = []string{packs.GateFindingsClear, packs.GateHasVerification, packs.GateHasAssumptions, packs.GateHasRollback,
	packs.GateObligationsMet, packs.GatePlanReady}

// ValidateOffline checks a turn result against ctx without the ledger and returns every problem found, none when it
// passes (§7.3). It runs the kernel's own checks: the result contract (checkResult), the step's rules
// (checkStepResult), the obligation ids and the obligations verdict, each artifact's format, schema and checks
// (checkArtifact), a plan's structure, contracts and integrity rules (checkPlan, PlanRules), a plan_delta's base
// revision and units, and, for advance and done, the gates a result decides by itself. What only the ledger knows
// (an artifact given by revision, the owner's answers, a fact) is left to flow.report.
func ValidateOffline(ctx OfflineValidationContext, raw json.RawMessage) []string {
	r, err := decodeResult(raw)
	if err != nil {
		return []string{errText(err)}
	}
	st := State{Gen: 1, Step: ctx.Step, Artifacts: map[string]ArtifactState{}, Held: &HeldState{Keys: ctx.Held}, Waivers: []Waiver{{Keys: ctx.Waived}}}
	var out []string
	for _, e := range append(checkFields(r), checkStepResult(&st, packs.Step{ID: ctx.Step, Pass: ctx.Pass}, r)...) {
		out = append(out, errText(e))
	}

	if ctx.Obligations == nil && len(r.Obligations) > 0 {
		out = append(out, "obligations: this turn has no obligations; leave obligations[] out")
	} else if unknown := unknownObligations(ctx.Obligations, r.Obligations); len(unknown) > 0 {
		out = append(out, "obligations: unknown ids "+strings.Join(unknown, ", ")+"; answer only the ids derived for this turn")
	}
	if ctx.Obligations != nil {
		v, _ := obligationsVerdict(ctx.Obligations, nil, r.Obligations)
		r.ObligationsVerdict = &v
		for _, ex := range v.Examples {
			if !strings.HasPrefix(ex, "failed:") { // a failed obligation is an honest answer, not a malformed one
				out = append(out, "obligations: "+ex)
			}
		}
	}

	batch := map[string]any{}
	for _, a := range r.Artifacts {
		if a.Revision != "" { // a revision is read on the APA host
			st.Artifacts[a.Kind] = ArtifactState{State: materials.StateCurrent}
			continue
		}
		mk, ok := ctx.MaterialSchemas[a.Kind]
		if !ok || mk.Schema == nil || mk.Format == "" {
			out = append(out, artifactInvalidFinding(a.Kind, "step "+ctx.Step+" does not produce this kind"))
			continue
		}
		doc, why, _ := checkArtifact(mk, a.Kind, a.Content, func(src string) (any, string, error) {
			if d, ok := batch[src]; ok {
				return d, "", nil
			}
			if d, ok := ctx.Sources[src]; ok {
				return d, "", nil
			}
			return nil, fmt.Sprintf("material %q not found", src), nil
		})
		if why != "" {
			out = append(out, artifactInvalidFinding(a.Kind, why))
			continue
		}
		batch[a.Kind] = doc
		st.Artifacts[a.Kind] = ArtifactState{State: materials.StateCurrent}
	}

	rules := PlanRules{Contract: ctx.UnitContract, Sources: ctx.Sources}
	for _, raw := range ctx.PlanChecks {
		if pred, err := integrity.ParsePredicate(raw); err == nil { // checked when the pack loaded
			rules.Checks = append(rules.Checks, pred)
		}
	}
	if p := r.Plan; p != nil {
		switch {
		case ctx.PlanRev > 0:
			out = append(out, FindingPlanExists+": the flow already has a plan; revise it with plan_delta")
		default:
			bad := checkPlan(p.Units, ctx.Repos)
			if len(bad) == 0 {
				facts := make([]UnitFact, len(p.Units))
				for i, u := range p.Units {
					facts[i] = factOf(u, ctx.Repos)
				}
				bad = rules.check(facts, p.Units)
			}
			out = append(out, bad...)
			st.Plan = &PlanState{Draft: &PlanDraft{Units: len(p.Units)}}
		}
	} else if ctx.PlanRev > 0 {
		st.Plan = &PlanState{Rev: ctx.PlanRev}
	}
	if d := r.PlanDelta; d != nil {
		out = append(out, checkDeltaOffline(ctx, d)...)
	}

	if g := gatesOf(r.Conclusion, ctx); len(g) > 0 {
		dc := &decider{s: Spec{State: st}}
		for _, f := range dc.failed(g, &r) {
			out = append(out, FindingGatePrefix+f+": the "+string(r.Conclusion)+" conclusion needs it; the kernel sends the step back without it")
		}
	}
	return out
}

// gatesOf are the gates a conclusion is checked against that a result decides by itself.
func gatesOf(c Conclusion, ctx OfflineValidationContext) []string {
	var gs []string
	switch c {
	case ResAdvance:
		gs = ctx.Pass
	case ResDone:
		gs = append(slices.Clone(ctx.Pass), ctx.Requires...)
	}
	return slices.DeleteFunc(slices.Clone(gs), func(g string) bool {
		return !slices.Contains(offlineGates, g) && !strings.HasPrefix(g, packs.GateArtifactValid)
	})
}

// checkDeltaOffline checks a plan_delta against the plan's revision and units: the base revision, the units its ops
// name and the ids add_unit gives. The rest of a revision's rules read the units' states and run on the APA host.
func checkDeltaOffline(ctx OfflineValidationContext, d *PlanDelta) []string {
	var out []string
	if ctx.PlanRev == 0 {
		return []string{planFinding(planMissing, "", "the flow has no plan to revise")}
	}
	if d.BaseRev != ctx.PlanRev {
		out = append(out, planFinding(planRev, "", fmt.Sprintf("base_rev is %d, the plan is at revision %d", d.BaseRev, ctx.PlanRev)))
	}
	known := slices.Clone(ctx.UnitIDs)
	for _, op := range d.Ops {
		switch op.Op {
		case OpAddUnit:
			if slices.Contains(known, op.ID) {
				out = append(out, planFinding(planID, op.ID, "the plan already has this unit"))
			}
			if op.Purpose != PurposeFix && op.Purpose != PurposeScope {
				out = append(out, planFinding(planOp, op.ID, "purpose must be fix or scope"))
			}
			known = append(known, op.ID)
		case OpAddDep:
			if !slices.Contains(known, op.From) || !slices.Contains(known, op.To) {
				out = append(out, planFinding(planDep, op.To, "add_dep names a unit the plan does not have"))
			}
		case OpAbandon, OpHold, OpComplexity:
			if !slices.Contains(ctx.UnitIDs, op.Unit) {
				out = append(out, planFinding(planOp, op.Unit, op.Op+" names a unit the plan does not have"))
			}
		}
	}
	return out
}

// errText is the reason of a refusal without the error envelope.
func errText(err error) string {
	if e, ok := errors.AsType[*domain.Error](err); ok {
		return e.Why
	}
	return err.Error()
}
