package jsonschema

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// What one vendor's strict mode or another refuses is refused here, wherever it sits in the schema.
func TestCheckOutputRefuses(t *testing.T) {
	for _, c := range []struct{ prop, path, keyword string }{
		{`{"type":"object"}`, "schema.p", "properties"},
		{`{"type":"array","items":{"type":"object","additionalProperties":false}}`, "schema.p[]", "properties"},
		{`{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},{"type":"null"}]}`, "schema.p|", "additionalProperties"},
		{`{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false}`, "schema.p", "required"},
		{`{"type":"object","properties":{"a":{"type":"string"}},"required":["b"],"additionalProperties":false}`, "schema.p", "required"},
		{`{"type":"array"}`, "schema.p[]", "type"},
		{`{}`, "schema.p", "type"},
		{`{"type":["string","null"]}`, "schema.p", "type"},
		{`{"type":"string","anyOf":[{"type":"null"}]}`, "schema.p", "anyOf"},
		{`{"oneOf":[{"type":"string"}]}`, "schema.p", "oneOf"},
		{`{"type":"integer","minimum":0}`, "schema.p", "minimum"},
		{`{"type":"array","items":{"type":"string"},"maxItems":3}`, "schema.p", "maxItems"},
		{`{"type":"string","pattern":"^a$"}`, "schema.p", "pattern"},
		{`{"type":"string","format":"uri"}`, "schema.p", "format"},
		{`{"type":"string","enum":[]}`, "schema.p", "enum"},
	} {
		s := decode(t, `{"type":"object","properties":{"p":`+c.prop+`},"required":["p"],"additionalProperties":false}`).(map[string]any)
		var e *Error
		if err := CheckOutput(s); !errors.As(err, &e) || e.Path != c.path || e.Keyword != c.keyword {
			t.Errorf("%s: got %v, want %s at %s", c.prop, err, c.keyword, c.path)
		}
	}
	if CheckOutput(decode(t, `{"anyOf":[{"type":"null"}]}`).(map[string]any)) == nil {
		t.Error("the root must be an object")
	}
}

// A declared schema is carried as it is, closed and without the bounds; one that cannot be strict travels as JSON text,
// which reads back as the same value.
func TestAsOutput(t *testing.T) {
	s := mustParse(t, `{"type":"object","required":["items"],"properties":{"items":{"type":"array","minItems":1,"items":{"type":"string","maxLength":9}}}}`)
	got, _ := json.Marshal(AsOutput(s))
	if want := `{"additionalProperties":false,"properties":{"items":{"items":{"maxLength":9,"type":"string"},"type":"array"}},"required":["items"],"type":"object"}`; string(got) != want {
		t.Errorf("got %s", got)
	}
	for _, raw := range []string{
		`{"type":"object"}`,
		`{"type":"object","required":["a"],"properties":{"a":{"type":"string"},"b":{"type":"string"}}}`,
		`{"type":"object","required":["a"],"properties":{"a":{"type":"object"}}}`,
		`{"type":"object","required":["a"],"properties":{"a":{"enum":[1,2]}}}`,
	} {
		out := AsOutput(mustParse(t, raw))
		if text, _ := out["description"].(string); out["type"] != "string" || !strings.Contains(text, `"type":"object"`) {
			t.Errorf("%s: got %v, want JSON text that names its schema", raw, out)
		}
	}
	for in, want := range map[string]string{`"{\"a\": 1}"`: `{"a": 1}`, `{"a":1}`: `{"a":1}`, `null`: ``, ``: ``, `"text"`: `"text"`, `"null"`: `"null"`} {
		if got := FromText(json.RawMessage(in)); string(got) != want {
			t.Errorf("FromText(%s) = %s, want %s", in, got, want)
		}
	}
}
