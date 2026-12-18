package flow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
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
	if err := json.Unmarshal(ResultSchema, &top); err != nil {
		t.Fatal(err)
	}
	at := func(raw json.RawMessage, items bool) props {
		var p props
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
	} {
		for _, f := range jsonFields(reflect.TypeOf(c.typ)) {
			if _, ok := c.p.Properties[f]; !ok && !kernel[f] {
				t.Errorf("%s: %s is not in the schema", c.name, f)
			}
		}
	}
	var anchors struct{ MinItems, MaxItems int }
	_ = json.Unmarshal(at(top.Properties["findings"], true).Properties["anchors"], &anchors)
	if anchors.MinItems != 1 || anchors.MaxItems != MaxAnchors {
		t.Fatalf("anchors %+v", anchors)
	}
}
