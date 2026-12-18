package jsonschema

import (
	"encoding/json"
	"errors"
	"testing"
)

func mustParse(t *testing.T, raw string) map[string]any {
	t.Helper()
	s, err := Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return s
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The subset's boundary: malformed or unsupported keywords are refused, naming path and keyword.
func TestCheckRefuses(t *testing.T) {
	for _, c := range []struct{ schema, path, keyword string }{
		{`{"pattern":"x"}`, "schema", "pattern"},
		{`{"$ref":"#/a"}`, "schema", "$ref"},
		{`{"oneOf":[]}`, "schema", "oneOf"},
		{`{"type":"nope"}`, "schema", "type"},
		{`{"minimum":"1"}`, "schema", "minimum"},
		{`{"minItems":-1}`, "schema", "minItems"},
		{`{"maxItems":1.5}`, "schema", "maxItems"},
		{`{"maxLength":"3"}`, "schema", "maxLength"},
		{`{"required":"n"}`, "schema", "required"},
		{`{"required":[1]}`, "schema", "required"},
		{`{"enum":1}`, "schema", "enum"},
		{`{"additionalProperties":{}}`, "schema", "additionalProperties"},
		{`{"items":true}`, "schema", "items"},
		{`{"properties":{"a":1}}`, "schema.a", "properties"},
		{`{"properties":{"a":{"items":{"maxLength":-2}}}}`, "schema.a[]", "maxLength"},
	} {
		_, err := Parse(json.RawMessage(c.schema))
		var e *Error
		if !errors.As(err, &e) || e.Path != c.path || e.Keyword != c.keyword {
			t.Errorf("%s: got %#v, want path %s keyword %s", c.schema, err, c.path, c.keyword)
		}
	}
	for _, raw := range []string{`[]`, `null`, `{"type":"object"`} {
		if _, err := Parse(json.RawMessage(raw)); err == nil {
			t.Errorf("%s must be refused", raw)
		}
	}
}

// Pack YAML decodes numbers as int; Check accepts them, and Validate applies them.
func TestYAMLIntBounds(t *testing.T) {
	s := map[string]any{"type": "array", "minItems": 1, "maxItems": 2, "items": map[string]any{"type": "string", "maxLength": 2}}
	if err := Check(s); err != nil {
		t.Fatal(err)
	}
	if err := Validate(s, decode(t, `["ab"]`), "v"); err != nil {
		t.Fatal(err)
	}
	if err := Validate(s, decode(t, `[]`), "v"); err == nil {
		t.Fatal("minItems from YAML int not applied")
	}
}

func TestValidate(t *testing.T) {
	s := mustParse(t, `{
		"type":"object","required":["id","tags"],"additionalProperties":false,
		"properties":{
			"id":{"type":"string","maxLength":3},
			"n":{"type":"integer","minimum":1,"maximum":5},
			"kind":{"enum":["a","b"]},
			"tags":{"type":"array","minItems":1,"maxItems":2,"items":{"type":"string","maxLength":2}}
		}}`)
	if err := Validate(s, decode(t, `{"id":"零一二","n":5,"kind":"b","tags":["ab","c"]}`), "spec"); err != nil {
		t.Fatalf("valid value refused (maxLength counts characters, not bytes): %v", err)
	}
	for _, c := range []struct{ value, path, keyword string }{
		{`[]`, "spec", "type"},
		{`{"tags":["a"]}`, "spec", "required"},
		{`{"id":"a","tags":["a"],"x":1}`, "spec", "additionalProperties"},
		{`{"id":"abcd","tags":["a"]}`, "spec.id", "maxLength"},
		{`{"id":"a","n":1.5,"tags":["a"]}`, "spec.n", "type"},
		{`{"id":"a","n":0,"tags":["a"]}`, "spec.n", "minimum"},
		{`{"id":"a","n":6,"tags":["a"]}`, "spec.n", "maximum"},
		{`{"id":"a","kind":"c","tags":["a"]}`, "spec.kind", "enum"},
		{`{"id":"a","tags":[]}`, "spec.tags", "minItems"},
		{`{"id":"a","tags":["a","b","c"]}`, "spec.tags", "maxItems"},
		{`{"id":"a","tags":["a","abc"]}`, "spec.tags[1]", "maxLength"},
		{`{"id":"a","tags":["a",1]}`, "spec.tags[1]", "type"},
	} {
		err := Validate(s, decode(t, c.value), "spec")
		var e *Error
		if !errors.As(err, &e) || e.Path != c.path || e.Keyword != c.keyword || e.Reason == "" {
			t.Errorf("%s: got %#v, want path %s keyword %s", c.value, err, c.path, c.keyword)
		}
	}
}

// Several violations: the one reported is stable (properties visited in name order).
func TestValidateStableOrder(t *testing.T) {
	s := mustParse(t, `{"properties":{"a":{"type":"string"},"b":{"type":"string"},"c":{"type":"string"}}}`)
	for range 20 {
		var e *Error
		if err := Validate(s, decode(t, `{"c":1,"a":1,"b":1}`), "v"); !errors.As(err, &e) || e.Path != "v.a" {
			t.Fatalf("got %v, want v.a first", err)
		}
	}
}
