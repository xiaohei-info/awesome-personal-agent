package jsonschema

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
)

// Output schemas (§13.6) tell an executor what JSON to return and are handed to model vendors' structured outputs,
// whose strict modes each accept another subset of JSON Schema. What the kernel sends stays within the part they share:
// every object is closed and lists its properties, all of them required; one that may be left out takes null instead;
// bounds on numbers and item counts, which some vendors refuse, are left to the kernel's own checks.

// outputKeywords are the keywords an output schema may use, besides anyOf.
var outputKeywords = map[string]bool{"type": true, "enum": true, "properties": true, "required": true, "additionalProperties": true,
	"items": true, "format": true, "minLength": true, "maxLength": true, "title": true, "description": true}

// Object is an object of an output schema. The properties not named in given may be null, which reads as not given.
func Object(props map[string]any, given ...string) map[string]any {
	out := make(map[string]any, len(props))
	for name, p := range props {
		if !slices.Contains(given, name) {
			p = map[string]any{"anyOf": []any{p, map[string]any{"type": "null"}}}
		}
		out[name] = p
	}
	required := []any{}
	for _, name := range slices.Sorted(maps.Keys(props)) {
		required = append(required, name)
	}
	return map[string]any{"type": "object", "properties": out, "required": required, "additionalProperties": false}
}

// CheckOutput reports the first place where s, a decoded schema, leaves what structured outputs share.
func CheckOutput(s map[string]any) error {
	if s["type"] != "object" {
		return fail("schema", "type", "the root must be an object")
	}
	return checkOutput(s, "schema")
}

func checkOutput(s map[string]any, path string) error {
	if branches, ok := s["anyOf"].([]any); ok {
		if len(s) > 1 || len(branches) == 0 {
			return fail(path, "anyOf", "anyOf must stand alone and have branches")
		}
		for _, b := range branches {
			sub, _ := b.(map[string]any)
			if err := checkOutput(sub, path+"|"); err != nil {
				return err
			}
		}
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(s)) {
		if !outputKeywords[key] {
			return fail(path, key, "keyword %q is not shared by structured outputs", key)
		}
	}
	if t, _ := s["type"].(string); !types[t] {
		return fail(path, "type", "needs one type, not %v", s["type"])
	}
	if f, ok := s["format"]; ok && f != "date-time" {
		return fail(path, "format", "format %v is not shared by structured outputs", f)
	}
	if e, ok := s["enum"]; ok {
		if l, _ := e.([]any); len(l) == 0 || slices.ContainsFunc(l, func(v any) bool { return !typeMatches("string", v) }) {
			return fail(path, "enum", "enum must list strings")
		}
	}
	switch s["type"] {
	case "array":
		sub, _ := s["items"].(map[string]any)
		return checkOutput(sub, path+"[]")
	case "object":
		props, _ := s["properties"].(map[string]any)
		required, _ := s["required"].([]any)
		if len(props) == 0 {
			return fail(path, "properties", "an object must list its properties")
		}
		if s["additionalProperties"] != false {
			return fail(path, "additionalProperties", "an object must be closed")
		}
		if len(required) != len(props) {
			return fail(path, "required", "every property must be required, once")
		}
		for _, name := range slices.Sorted(maps.Keys(props)) {
			if !slices.Contains(required, any(name)) {
				return fail(path, "required", "every property must be required, %q is not", name)
			}
			sub, _ := props[name].(map[string]any)
			if err := checkOutput(sub, path+"."+name); err != nil {
				return err
			}
		}
	}
	return nil
}

// AsOutput is s, a schema within the subset Check accepts, as part of an output schema: its objects closed, and the
// keywords structured outputs do not share dropped (Validate still checks a value against s itself). When s cannot be
// one, such as an object that names no properties or has optional ones, the value travels as JSON text (FromText).
func AsOutput(s map[string]any) map[string]any {
	if out := closed(s); CheckOutput(out) == nil {
		return out
	}
	text := "the JSON value, written as JSON text"
	if b, err := json.Marshal(s); err == nil && s != nil {
		text += ", valid against this JSON Schema: " + string(b)
	}
	return map[string]any{"type": "string", "description": text}
}

func closed(s map[string]any) map[string]any {
	out := map[string]any{}
	for key, v := range s {
		sub, _ := v.(map[string]any)
		switch {
		case key == "properties":
			props := make(map[string]any, len(sub))
			for name, p := range sub {
				p, _ := p.(map[string]any)
				props[name] = closed(p)
			}
			out[key] = props
		case key == "items":
			out[key] = closed(sub)
		case outputKeywords[key]:
			out[key] = v
		}
	}
	if out["type"] == "object" {
		out["additionalProperties"] = false
	}
	return out
}

// FromText reads a value an output schema may carry as JSON text (AsOutput): null is no value, a string holding a JSON
// object is that object, and anything else stays as given.
func FromText(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var text string
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &text) == nil && json.Unmarshal([]byte(text), &obj) == nil && obj != nil {
		return json.RawMessage(text)
	}
	return raw
}
