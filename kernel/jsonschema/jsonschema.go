// Package jsonschema validates JSON values against the kernel's JSON Schema subset, shared by item
// kinds, pack instance parameters, material kinds and unit contracts.
//
// Supported keywords: type, enum, required, properties, additionalProperties (boolean), items,
// minimum, maximum, minItems, maxItems, maxLength, plus the annotations $schema, title and
// description. Any other keyword is refused by Check rather than silently ignored; pattern, $ref
// and oneOf are deliberately not supported. No third-party validator is used.
package jsonschema

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"unicode/utf8"
)

// Error is one violation: where (path), which keyword failed, and why.
type Error struct {
	Path    string `json:"path"`
	Keyword string `json:"keyword"`
	Reason  string `json:"reason"`
}

func (e *Error) Error() string { return e.Path + ": " + e.Reason }

func fail(path, keyword, format string, a ...any) *Error {
	return &Error{Path: path, Keyword: keyword, Reason: fmt.Sprintf(format, a...)}
}

var annotations = map[string]bool{"$schema": true, "title": true, "description": true}

var types = map[string]bool{"string": true, "number": true, "integer": true, "boolean": true, "object": true, "array": true, "null": true}

// Parse decodes raw as a schema object and checks it is within the subset.
func Parse(raw json.RawMessage) (map[string]any, error) {
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
		return nil, &Error{Path: "schema", Reason: "schema is not a JSON object"}
	}
	if err := Check(s); err != nil {
		return nil, err
	}
	return s, nil
}

// Check reports the first keyword of s outside the subset or malformed. s may come from JSON
// (numbers are float64) or from pack YAML (numbers are int).
func Check(s map[string]any) error { return check(s, "schema") }

func check(s map[string]any, path string) error {
	for _, key := range slices.Sorted(maps.Keys(s)) {
		v := s[key]
		switch key {
		case "type":
			if t, _ := v.(string); !types[t] {
				return fail(path, key, "unsupported type %v", v)
			}
		case "minimum", "maximum":
			if _, ok := num(v); !ok {
				return fail(path, key, "%s must be a number", key)
			}
		case "minItems", "maxItems", "maxLength":
			if n, ok := num(v); !ok || n < 0 || n != float64(int64(n)) {
				return fail(path, key, "%s must be a non-negative integer", key)
			}
		case "enum":
			if _, ok := v.([]any); !ok {
				return fail(path, key, "enum must be a list")
			}
		case "required":
			l, ok := v.([]any)
			if !ok {
				return fail(path, key, "required must be a list")
			}
			for _, r := range l {
				if _, ok := r.(string); !ok {
					return fail(path, key, "required must list strings")
				}
			}
		case "properties":
			props, ok := v.(map[string]any)
			if !ok {
				return fail(path, key, "properties must be an object")
			}
			for _, name := range slices.Sorted(maps.Keys(props)) {
				sub, ok := props[name].(map[string]any)
				if !ok {
					return fail(path+"."+name, key, "schema must be an object")
				}
				if err := check(sub, path+"."+name); err != nil {
					return err
				}
			}
		case "additionalProperties":
			if _, ok := v.(bool); !ok {
				return fail(path, key, "additionalProperties must be a boolean")
			}
		case "items":
			sub, ok := v.(map[string]any)
			if !ok {
				return fail(path, key, "items must be a schema object")
			}
			if err := check(sub, path+"[]"); err != nil {
				return err
			}
		default:
			if !annotations[key] {
				return fail(path, key, "unsupported keyword %q", key)
			}
		}
	}
	return nil
}

// Validate checks the decoded JSON value v against schema s (which must have passed Check) and
// returns the first violation as *Error; root names v in the error path (e.g. "spec", "params").
// Properties are visited in name order so the reported violation is stable.
func Validate(s map[string]any, v any, root string) error {
	if err := validate(s, v, root); err != nil {
		return err
	}
	return nil
}

func validate(s map[string]any, v any, path string) *Error {
	if t, ok := s["type"].(string); ok && !typeMatches(t, v) {
		return fail(path, "type", "want type %s", t)
	}
	if e, ok := s["enum"].([]any); ok && !slices.ContainsFunc(e, func(x any) bool { return reflect.DeepEqual(x, v) }) {
		return fail(path, "enum", "not in enum")
	}
	switch x := v.(type) {
	case float64:
		if m, ok := num(s["minimum"]); ok && x < m {
			return fail(path, "minimum", "below minimum %v", m)
		}
		if m, ok := num(s["maximum"]); ok && x > m {
			return fail(path, "maximum", "above maximum %v", m)
		}
	case string:
		if m, ok := num(s["maxLength"]); ok && float64(utf8.RuneCountInString(x)) > m {
			return fail(path, "maxLength", "longer than %v characters", m)
		}
	case map[string]any:
		if req, ok := s["required"].([]any); ok {
			for _, r := range req {
				if _, has := x[r.(string)]; !has {
					return fail(path, "required", "missing required %q", r)
				}
			}
		}
		props, _ := s["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(x)) {
			sub, declared := props[name].(map[string]any)
			if !declared {
				if ap, ok := s["additionalProperties"].(bool); ok && !ap {
					return fail(path, "additionalProperties", "unexpected property %q", name)
				}
				continue
			}
			if err := validate(sub, x[name], path+"."+name); err != nil {
				return err
			}
		}
	case []any:
		if m, ok := num(s["minItems"]); ok && float64(len(x)) < m {
			return fail(path, "minItems", "fewer than %v items", m)
		}
		if m, ok := num(s["maxItems"]); ok && float64(len(x)) > m {
			return fail(path, "maxItems", "more than %v items", m)
		}
		if sub, ok := s["items"].(map[string]any); ok {
			for i, el := range x {
				if err := validate(sub, el, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func typeMatches(t string, v any) bool {
	switch t {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == float64(int64(f))
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "null":
		return v == nil
	}
	return false
}

// num reads a schema number as float64: JSON decoding gives float64, pack YAML decoding gives int.
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	}
	return 0, false
}
