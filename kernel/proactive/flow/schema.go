package flow

import (
	"encoding/json"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// ResultSchema is the turn result contract (Result, §7.3) as a JSON Schema. A cross-host turn gets it through
// {report_schema} and returns its result on stdout in this shape; flow.report then checks it as for any turn
// (CheckResult), so the schema only guides the executor and decides nothing.
var ResultSchema = resultSchema()

func resultSchema() json.RawMessage {
	str := map[string]any{"type": "string"}
	strs := map[string]any{"type": "array", "items": str}
	num := map[string]any{"type": "integer", "minimum": 0}
	flag := map[string]any{"type": "boolean"}
	enum := func(vs ...string) map[string]any { return map[string]any{"type": "string", "enum": vs} }
	obj := func(props map[string]any, required ...string) map[string]any {
		o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	list := func(item any) map[string]any { return map[string]any{"type": "array", "items": item} }
	var classes []string
	for _, c := range append(append([]domain.AskClass{}, domain.WorkClasses...), domain.AutonomyRows()...) {
		classes = append(classes, string(c))
	}
	unit := map[string]any{"id": str, "title": str, "brief": str, "repo": str, "deps": strs, "inputs": strs, "outputs": strs, "scope": strs,
		"claims": list(obj(map[string]any{"kind": str, "id": str}, "kind", "id")), "contract": map[string]any{"type": "object"}, "held": flag}
	op := map[string]any{"op": enum(OpAddUnit, OpAddDep, OpAbandon, OpHold), "purpose": enum(PurposeFix, PurposeScope), "fix_of": strs,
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
			"anchors": map[string]any{"type": "array", "minItems": 1, "maxItems": MaxAnchors, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": MaxAnchorRunes}}},
			"id", "severity", "status")),
		"change": obj(map[string]any{"files": num, "additions": num, "deletions": num, "paths": strs, "affects_runtime": flag},
			"files", "additions", "deletions"),
		"wait": obj(map[string]any{"children": enum("all", "any"), "fact": obj(map[string]any{"type": str, "key": str}, "type"),
			"until": map[string]any{"type": "string", "format": "date-time"}}),
		"decision": obj(map[string]any{"class": enum(classes...), "question": str, "options": list(obj(map[string]any{"id": str, "label": str}, "id", "label")),
			"recommend": str, "free_text": flag}, "class", "question"),
		"verification": str,
		"plan":         obj(map[string]any{"units": list(obj(unit, "id", "title"))}, "units"),
		"plan_delta": obj(map[string]any{"base_rev": num, "ops": map[string]any{"type": "array", "maxItems": MaxDeltaOps, "items": obj(op, "op")},
			"reason": map[string]any{"type": "string", "maxLength": MaxDeltaReason}}, "base_rev"),
		"artifacts": map[string]any{"type": "array", "maxItems": MaxArtifacts, "items": obj(map[string]any{
			"kind": str, "content": str, "revision": str}, "kind")},
		"obligations": map[string]any{"type": "array", "maxItems": MaxObligations, "items": obj(map[string]any{
			"id": str, "status": enum(ObligationPass, ObligationFail, ObligationNA),
			"locator": map[string]any{"type": "string", "maxLength": MaxLocatorRunes}, "note": str}, "id", "status")},
		"evidence":        strs,
		"reviewed_commit": map[string]any{"type": "string", "pattern": "^[0-9a-fA-F]{7,40}$"},
		"assumptions":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1, "maxLength": MaxAssumptionRunes}, "maxItems": MaxAssumptions},
		"rollback":        map[string]any{"type": "string", "maxLength": MaxRollbackRunes},
	}, "conclusion", "summary", "progress")
	b, _ := json.Marshal(s) // maps of strings, numbers and booleans always marshal
	return b
}
