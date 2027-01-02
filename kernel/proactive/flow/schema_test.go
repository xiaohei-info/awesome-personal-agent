package flow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
)

// jsonFields are the json names of t's fields, embedded structs flattened.
func jsonFields(t reflect.Type) []string {
	var out []string
	for f := range t.Fields() {
		if f.Anonymous {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

// The cross-host result schema declares every field a turn may give (additionalProperties is false, so a structured
// output cannot carry one it leaves out): findings with upstream and anchors, and plan_delta with its ops.
func TestResultSchemaFields(t *testing.T) {
	type props struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Items      json.RawMessage            `json:"items"`
	}
	var top props
	if err := json.Unmarshal(ResultSchema(nil), &top); err != nil {
		t.Fatal(err)
	}
	at := func(raw json.RawMessage, items bool) props {
		var p props
		var optional struct{ AnyOf []json.RawMessage }
		if _ = json.Unmarshal(raw, &optional); len(optional.AnyOf) > 0 {
			raw = optional.AnyOf[0]
		}
		_ = json.Unmarshal(raw, &p)
		if items {
			_ = json.Unmarshal(p.Items, &p)
		}
		return p
	}
	kernel := map[string]bool{"obligations_blob": true, "obligations_verdict": true, "blob": true, "digest": true, "bytes": true}
	for _, c := range []struct {
		name string
		p    props
		typ  any
	}{
		{"result", top, Result{}},
		{"findings", at(top.Properties["findings"], true), Finding{}},
		{"plan_delta", at(top.Properties["plan_delta"], false), PlanDelta{}},
		{"plan_delta.ops", at(at(top.Properties["plan_delta"], false).Properties["ops"], true), PlanOp{}},
		{"decision", at(top.Properties["decision"], false), Decision{}},
		{"decision.waives", at(at(top.Properties["decision"], false).Properties["waives"], true), Waive{}},
	} {
		for _, f := range jsonFields(reflect.TypeOf(c.typ)) {
			if _, ok := c.p.Properties[f]; !ok && !kernel[f] {
				t.Errorf("%s: %s is not in the schema", c.name, f)
			}
		}
	}
	// ObligationsVerdict (what the gate obligations_met reads, failed_ids included) is the kernel's alone.
	if _, ok := top.Properties["obligations_verdict"]; ok {
		t.Error("result: obligations_verdict is in the schema")
	}
}

// The result schema of every built-in playbook, and of a pack's own unit contract whatever its schema, stays within
// what the vendors' structured outputs share: an open object or an optional property fails every turn of a strict
// executor before it starts.
func TestResultSchemaIsAStrictOutputSchema(t *testing.T) {
	check := func(name string, raw json.RawMessage) {
		t.Helper()
		var s map[string]any
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		if err := jsonschema.CheckOutput(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	pk, ok := packFS(t)
	if !ok || len(pk.Playbooks) == 0 {
		t.Fatal("no built-in playbooks")
	}
	s := &Service{o: Options{Packs: flowPacks{pk}}}
	inline := 0
	for i := range pk.Playbooks {
		pb := &pk.Playbooks[i]
		raw := s.reportSchema(Spec{Pack: Pack, Graph: pb})
		check(pb.ID, raw)
		if step, ok := pb.ExpandStep(); ok && step.Expand.Contract != "" {
			inline++
			if !strings.Contains(string(raw), `"verification_notes"`) {
				t.Errorf("%s: the declared unit contract is not in the schema", pb.ID)
			}
		}
	}
	if inline == 0 {
		t.Error("no built-in playbook declares a unit contract")
	}
	check("no playbook", s.reportSchema(Spec{}))
	check("open contract", ResultSchema(map[string]any{"type": "object"}))
}

// What a strict executor returns reads as if the fields that do not apply were left out: every field is there, null
// where optional, and a contract that travelled as JSON text is the object it holds.
func TestStrictResultReadsAsGiven(t *testing.T) {
	unit := `"id":"u1","title":"t","brief":null,"repo":null,"deps":null,"inputs":null,"outputs":["o"],"scope":null,"claims":null,"held":null`
	strict := func(contract string) string {
		return `{"conclusion":"advance","summary":"s","progress":{"progressed":true,"actions":null},"findings":null,"change":null,"wait":null,
			"decision":null,"verification":null,"plan":{"units":[{` + unit + `,"contract":` + contract + `}]},
			"plan_delta":{"base_rev":1,"reason":null,"ops":[{"op":"add_unit","purpose":"scope","fix_of":null,"from":null,"to":null,"unit":null,
			"satisfies_dependents":null,` + unit + `,"contract":` + contract + `}]},
			"artifacts":null,"obligations":null,"evidence":null,"reviewed_commit":null,"assumptions":null,"rollback":null}`
	}
	sparse := func(contract string) string {
		return `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"plan":{"units":[{"id":"u1","title":"t","outputs":["o"]` + contract + `}]},
			"plan_delta":{"base_rev":1,"ops":[{"op":"add_unit","purpose":"scope","id":"u1","title":"t","outputs":["o"]` + contract + `}]}}`
	}
	for _, c := range [][2]string{{`null`, ``}, {`{"a":1}`, `,"contract":{"a":1}`}, {`"{\"a\":1}"`, `,"contract":{"a":1}`}} {
		got, err := CheckResult(json.RawMessage(strict(c[0])))
		if err != nil {
			t.Fatalf("contract %s: %v", c[0], err)
		}
		want, err := CheckResult(json.RawMessage(sparse(c[1])))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("contract %s:\n got %+v\nwant %+v", c[0], got, want)
		}
	}
}
