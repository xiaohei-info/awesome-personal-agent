package flow

import (
	"encoding/json"
	"fmt"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
)

// ResultSchema is the turn result contract (Result, §7.3) as a JSON Schema. A cross-host turn gets it through
// {report_schema} and returns its result on stdout in this shape; flow.report then checks it as for any turn
// (CheckResult), so the schema only guides the executor and decides nothing. It is an output schema (jsonschema.Object):
// a field that does not apply is null. contract is the schema of a plan unit's contract the flow's playbook declares
// (nil: none), within the limits of jsonschema.AsOutput.
func ResultSchema(contract map[string]any) json.RawMessage {
	str := map[string]any{"type": "string"}
	strs := map[string]any{"type": "array", "items": str}
	num := map[string]any{"type": "integer"}
	flag := map[string]any{"type": "boolean"}
	enum := func(vs ...string) map[string]any { return map[string]any{"type": "string", "enum": vs} }
	note := func(text string) map[string]any { return map[string]any{"type": "string", "description": text} }
	most := func(n int, item any) map[string]any {
		return map[string]any{"type": "array", "items": item, "description": fmt.Sprintf("at most %d", n)}
	}
	obj := jsonschema.Object
	list := func(item any) map[string]any { return map[string]any{"type": "array", "items": item} }
	var classes []string
	for _, c := range append(append([]domain.AskClass{}, domain.WorkClasses...), domain.AutonomyRows()...) {
		classes = append(classes, string(c))
	}
	unit := map[string]any{"id": str, "title": str, "brief": str, "repo": str, "deps": strs, "inputs": strs, "outputs": strs, "scope": strs,
		"claims": list(obj(map[string]any{"kind": str, "id": str}, "kind", "id")), "contract": jsonschema.AsOutput(contract), "held": flag, "complexity": enum(Complexities...)}
	op := map[string]any{"op": enum(OpAddUnit, OpAddDep, OpAbandon, OpHold, OpComplexity), "purpose": enum(PurposeFix, PurposeScope), "fix_of": strs,
		"from": str, "to": str, "unit": str, "satisfies_dependents": flag}
	for k, v := range unit {
		op[k] = v
	}
	s := obj(map[string]any{
		"conclusion": enum(string(ResAdvance), string(ResAgain), string(ResDone), string(ResWait), string(ResDecide), string(ResFail)),
		"summary":    map[string]any{"type": "string", "maxLength": MaxSummary},
		"progress":   obj(map[string]any{"progressed": flag, "actions": strs}, "progressed"),
		"findings": list(obj(map[string]any{"id": str, "severity": enum("blocker", "important", "nit", "design_gap"), "evidence": str,
			"status": enum("open", "fixed", "wontfix"), "pre_existing": flag, "stub": flag, "upstream": map[string]any{"type": "string", "maxLength": maxUnitIDBytes},
			"anchors": most(MaxAnchors, map[string]any{"type": "string", "minLength": 1, "maxLength": MaxAnchorRunes})},
			"id", "severity", "status")),
		"change": obj(map[string]any{"files": num, "additions": num, "deletions": num, "paths": strs, "affects_runtime": flag},
			"files", "additions", "deletions"),
		"wait": obj(map[string]any{"children": enum("all", "any"), "fact": obj(map[string]any{"type": str, "key": str}, "type"),
			"until": map[string]any{"type": "string", "format": "date-time"}}),
		"decision": obj(map[string]any{"class": enum(classes...), "question": str, "options": list(obj(map[string]any{"id": str, "label": str}, "id", "label")),
			"recommend": str, "free_text": flag, "waives": list(obj(map[string]any{"option": str, "blockers": strs}, "option", "blockers"))}, "class", "question"),
		"verification": str,
		"plan":         obj(map[string]any{"units": list(obj(unit, "id", "title"))}, "units"),
		"plan_delta": obj(map[string]any{"base_rev": num, "ops": most(MaxDeltaOps, obj(op, "op")),
			"reason": map[string]any{"type": "string", "maxLength": MaxDeltaReason}}, "base_rev"),
		"artifacts": most(MaxArtifacts, obj(map[string]any{"kind": str, "content": str, "revision": str}, "kind")),
		"obligations": most(MaxObligations, obj(map[string]any{
			"id": str, "status": enum(ObligationPass, ObligationFail, ObligationNA),
			"locator": map[string]any{"type": "string", "maxLength": MaxLocatorRunes}, "note": str}, "id", "status")),
		"evidence":        strs,
		"reviewed_commit": note("7 to 40 hexadecimal characters"),
		"assumptions":     most(MaxAssumptions, map[string]any{"type": "string", "minLength": 1, "maxLength": MaxAssumptionRunes}),
		"rollback":        map[string]any{"type": "string", "maxLength": MaxRollbackRunes},
	}, "conclusion", "summary", "progress")
	b, _ := json.Marshal(s) // maps of strings, numbers and booleans always marshal
	return b
}
