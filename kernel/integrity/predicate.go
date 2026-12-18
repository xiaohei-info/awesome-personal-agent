package integrity

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// allowedUnitFields are the only generic top-level unit fields reachable from
// sources "plan" and "unit". Paths entering "contract" or any other field are
// rejected at parse/load time.
var allowedUnitFields = map[string]bool{
	"id":      true,
	"repo":    true,
	"inputs":  true,
	"outputs": true,
	"scope":   true,
	"claims":  true,
	"fix_of":  true,
}

var allowedClaimFields = map[string]bool{
	"kind": true,
	"id":   true,
}

// Segment is one step of a closed path: .field, .field[], or .field[key=val].
type Segment struct {
	Field     string
	All       bool
	FilterKey string
	FilterVal string
}

// Path is a parsed closed path: [source ":"] "$" segment*.
type Path struct {
	Raw      string
	Source   string
	Segments []Segment
}

// Scope constrains which path sources are valid in a given pack declaration context
// (load check 13).
type Scope struct {
	AllowThis     bool
	AllowPlan     bool
	AllowUnit     bool
	MaterialKinds map[string]bool
}

// Predicate is one of unique(P), refs(F, T), or covers(T, B).
type Predicate struct {
	Raw   string
	Kind  string
	Left  Path
	Right Path // zero for unique
}

// ParsePath parses a closed path expression and enforces built-in source rules
// (including that "plan" and "unit" only access generic top-level unit fields and
// never enter "contract").
func ParsePath(raw string) (Path, error) {
	if raw == "" {
		return Path{}, fmt.Errorf("empty path")
	}
	if strings.TrimSpace(raw) != raw {
		return Path{}, fmt.Errorf("path %q must not have leading or trailing whitespace", raw)
	}
	source := SourceThis
	rest := raw
	if !strings.HasPrefix(raw, "$") {
		idx := strings.IndexByte(raw, ':')
		if idx < 0 {
			return Path{}, fmt.Errorf("path %q: must start with '$' or '<source>:$'", raw)
		}
		source = raw[:idx]
		rest = raw[idx+1:]
		if !validIdent(source) {
			return Path{}, fmt.Errorf("path %q: invalid source %q", raw, source)
		}
	}
	if !strings.HasPrefix(rest, "$") {
		return Path{}, fmt.Errorf("path %q: must start with '$'", raw)
	}
	rest = rest[1:]
	var segs []Segment
	for len(rest) > 0 {
		if rest[0] != '.' {
			return Path{}, fmt.Errorf("path %q: expected '.' before %q", raw, rest)
		}
		rest = rest[1:]
		seg, next, err := parseSegment(raw, rest)
		if err != nil {
			return Path{}, err
		}
		segs = append(segs, seg)
		rest = next
	}
	p := Path{Raw: raw, Source: source, Segments: segs}
	if err := checkBuiltInSourceFields(p); err != nil {
		return Path{}, err
	}
	return p, nil
}

func parseSegment(raw, rest string) (Segment, string, error) {
	end := 0
	for end < len(rest) && rest[end] != '.' && rest[end] != '[' {
		end++
	}
	field := rest[:end]
	if !validIdent(field) {
		return Segment{}, "", fmt.Errorf("path %q: invalid field name %q", raw, field)
	}
	rest = rest[end:]
	seg := Segment{Field: field}
	if len(rest) == 0 || rest[0] == '.' {
		return seg, rest, nil
	}
	// Must be '[' — either "[]" or "[key=literal]", at most one selector per segment.
	closeIdx := strings.IndexByte(rest, ']')
	if closeIdx < 0 {
		return Segment{}, "", fmt.Errorf("path %q: unclosed '[' on segment %q", raw, field)
	}
	inner := rest[1:closeIdx]
	rest = rest[closeIdx+1:]
	if len(rest) > 0 && rest[0] == '[' {
		return Segment{}, "", fmt.Errorf("path %q: segment %q allows at most one selector", raw, field)
	}
	if inner == "" {
		seg.All = true
		return seg, rest, nil
	}
	eq := strings.IndexByte(inner, '=')
	if eq < 0 {
		return Segment{}, "", fmt.Errorf("path %q: selector [%s] must be [key=value]", raw, inner)
	}
	key := inner[:eq]
	val := inner[eq+1:]
	if !validIdent(key) {
		return Segment{}, "", fmt.Errorf("path %q: invalid selector key %q", raw, key)
	}
	if val == "" || strings.ContainsAny(val, "[]=,()\r\n") || strings.TrimSpace(val) != val {
		return Segment{}, "", fmt.Errorf("path %q: invalid selector literal %q", raw, val)
	}
	seg.FilterKey = key
	seg.FilterVal = val
	return seg, rest, nil
}

func validIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if i > 0 && !isLetter && !isDigit && c != '-' {
			return false
		}
	}
	return true
}

func checkBuiltInSourceFields(p Path) error {
	switch p.Source {
	case SourceUnit:
		if len(p.Segments) == 0 {
			return fmt.Errorf("path %q: source %q requires a unit field", p.Raw, SourceUnit)
		}
		return checkUnitSegments(p.Raw, p.Segments)
	case SourcePlan:
		if len(p.Segments) < 2 {
			return fmt.Errorf("path %q: source %q must traverse units.<field>", p.Raw, SourcePlan)
		}
		u := p.Segments[0]
		if u.Field != "units" || (!u.All && u.FilterKey == "") {
			return fmt.Errorf("path %q: source %q must start with $.units[] or $.units[field=value]", p.Raw, SourcePlan)
		}
		if u.FilterKey != "" {
			if u.FilterKey == "contract" {
				return fmt.Errorf("path %q: path may not access contract", p.Raw)
			}
			if !allowedUnitFields[u.FilterKey] {
				return fmt.Errorf("path %q: unit selector field %q is not an allowed generic unit field", p.Raw, u.FilterKey)
			}
		}
		return checkUnitSegments(p.Raw, p.Segments[1:])
	}
	return nil
}

func checkUnitSegments(raw string, segs []Segment) error {
	top := segs[0]
	if top.Field == "contract" {
		return fmt.Errorf("path %q: path may not enter contract", raw)
	}
	if !allowedUnitFields[top.Field] {
		return fmt.Errorf("path %q: unit field %q is not an allowed generic top-level field", raw, top.Field)
	}
	if top.Field == "claims" {
		if top.FilterKey != "" && !allowedClaimFields[top.FilterKey] {
			return fmt.Errorf("path %q: claims selector field %q must be kind or id", raw, top.FilterKey)
		}
		if len(segs) > 2 {
			return fmt.Errorf("path %q: claims only has scalar fields kind and id", raw)
		}
		if len(segs) == 2 {
			sub := segs[1]
			if !allowedClaimFields[sub.Field] || sub.All || sub.FilterKey != "" {
				return fmt.Errorf("path %q: claims field %q must be plain .kind or .id", raw, sub.Field)
			}
		}
		return nil
	}
	if top.FilterKey != "" {
		return fmt.Errorf("path %q: unit field %q does not hold objects for selector [%s=%s]", raw, top.Field, top.FilterKey, top.FilterVal)
	}
	if len(segs) > 1 {
		return fmt.Errorf("path %q: unit field %q has no nested fields", raw, top.Field)
	}
	return nil
}

// ValidatePath checks that a parsed path's source is permitted in scope (load check 13).
func ValidatePath(p Path, scope Scope) error {
	if err := checkBuiltInSourceFields(p); err != nil {
		return err
	}
	switch p.Source {
	case SourceThis:
		if !scope.AllowThis {
			return fmt.Errorf("path %q: source %q is not allowed here", p.Raw, SourceThis)
		}
	case SourcePlan:
		if !scope.AllowPlan {
			return fmt.Errorf("path %q: source %q is only allowed in expand.checks and parent flow steps", p.Raw, SourcePlan)
		}
	case SourceUnit:
		if !scope.AllowUnit {
			return fmt.Errorf("path %q: source %q is only allowed in unit playbooks", p.Raw, SourceUnit)
		}
	default:
		if !scope.MaterialKinds[p.Source] {
			return fmt.Errorf("path %q: undeclared source %q", p.Raw, p.Source)
		}
	}
	return nil
}

// ParsePredicate parses unique(P), refs(F, T), or covers(T, B).
func ParsePredicate(raw string) (Predicate, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Predicate{}, fmt.Errorf("empty predicate")
	}
	open := strings.IndexByte(trimmed, '(')
	if open <= 0 || trimmed[len(trimmed)-1] != ')' {
		return Predicate{}, fmt.Errorf("predicate %q: expected name(args)", raw)
	}
	name := trimmed[:open]
	argsRaw := trimmed[open+1 : len(trimmed)-1]
	if strings.ContainsAny(argsRaw, "()") {
		return Predicate{}, fmt.Errorf("predicate %q: nested or stray parentheses are not allowed", raw)
	}
	parts := strings.Split(argsRaw, ",")
	switch name {
	case PredUnique:
		if len(parts) != 1 {
			return Predicate{}, fmt.Errorf("predicate %q: unique takes 1 path argument", raw)
		}
		p, err := ParsePath(strings.TrimSpace(parts[0]))
		if err != nil {
			return Predicate{}, fmt.Errorf("predicate %q: %w", raw, err)
		}
		return Predicate{Raw: trimmed, Kind: PredUnique, Left: p}, nil
	case PredRefs, PredCovers:
		if len(parts) != 2 {
			return Predicate{}, fmt.Errorf("predicate %q: %s takes 2 path arguments", raw, name)
		}
		left, err := ParsePath(strings.TrimSpace(parts[0]))
		if err != nil {
			return Predicate{}, fmt.Errorf("predicate %q: first argument: %w", raw, err)
		}
		right, err := ParsePath(strings.TrimSpace(parts[1]))
		if err != nil {
			return Predicate{}, fmt.Errorf("predicate %q: second argument: %w", raw, err)
		}
		return Predicate{Raw: trimmed, Kind: name, Left: left, Right: right}, nil
	default:
		return Predicate{}, fmt.Errorf("predicate %q: unsupported predicate %q (allowed: unique, refs, covers)", raw, name)
	}
}

// ValidatePredicate validates all paths of pred against scope (load check 13).
func ValidatePredicate(pred Predicate, scope Scope) error {
	if err := ValidatePath(pred.Left, scope); err != nil {
		return fmt.Errorf("predicate %q: %w", pred.Raw, err)
	}
	if pred.Kind == PredRefs || pred.Kind == PredCovers {
		if err := ValidatePath(pred.Right, scope); err != nil {
			return fmt.Errorf("predicate %q: %w", pred.Raw, err)
		}
	}
	return nil
}

// EvalPath evaluates a parsed path against decoded JSON/YAML documents keyed by
// source name. Extracted values must be strings or integers (integers are rendered
// as base-10 strings). Violations are returned on missing sources or type errors.
func EvalPath(p Path, sources map[string]any) ([]string, []Violation) {
	root, ok := sources[p.Source]
	if !ok {
		return nil, []Violation{{
			Code:   CodeSourceMissing,
			Value:  p.Source,
			Detail: fmt.Sprintf("source %q not found for path %s", p.Source, p.Raw),
		}}
	}
	nodes := []any{root}
	var vs []Violation
	for _, seg := range p.Segments {
		next := make([]any, 0, len(nodes))
		for _, node := range nodes {
			obj, ok := node.(map[string]any)
			if !ok {
				vs = append(vs, Violation{
					Code:   CodeType,
					Value:  p.Raw,
					Detail: fmt.Sprintf("path %s: expected object before .%s, got %T", p.Raw, seg.Field, node),
				})
				if len(vs) >= MaxViolations {
					return nil, vs
				}
				continue
			}
			val, exists := obj[seg.Field]
			if !exists {
				continue
			}
			if !seg.All && seg.FilterKey == "" {
				next = append(next, val)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				vs = append(vs, Violation{
					Code:   CodeType,
					Value:  p.Raw,
					Detail: fmt.Sprintf("path %s: expected array at .%s, got %T", p.Raw, seg.Field, val),
				})
				if len(vs) >= MaxViolations {
					return nil, vs
				}
				continue
			}
			if seg.All {
				next = append(next, arr...)
				continue
			}
			for _, el := range arr {
				elObj, ok := el.(map[string]any)
				if !ok {
					vs = append(vs, Violation{
						Code:   CodeType,
						Value:  p.Raw,
						Detail: fmt.Sprintf("path %s: expected object inside .%s[%s=%s], got %T", p.Raw, seg.Field, seg.FilterKey, seg.FilterVal, el),
					})
					if len(vs) >= MaxViolations {
						return nil, vs
					}
					continue
				}
				fv, has := elObj[seg.FilterKey]
				if !has {
					continue
				}
				if s, ok := scalarString(fv); ok && s == seg.FilterVal {
					next = append(next, elObj)
				}
			}
		}
		nodes = next
	}
	if len(vs) > 0 {
		return nil, vs
	}
	vals := make([]string, 0, len(nodes))
	for _, node := range nodes {
		s, ok := scalarString(node)
		if !ok {
			vs = append(vs, Violation{
				Code:   CodeType,
				Value:  p.Raw,
				Detail: fmt.Sprintf("path %s: expected string or integer leaf value, got %T", p.Raw, node),
			})
			if len(vs) >= MaxViolations {
				return nil, vs
			}
			continue
		}
		vals = append(vals, s)
	}
	if len(vs) > 0 {
		return nil, vs
	}
	return vals, nil
}

// scalarString converts a string or integer value (from JSON or YAML decoding)
// to its canonical string representation. Floats with fractional parts, booleans,
// nil, objects and arrays are rejected.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int32:
		return strconv.FormatInt(int64(x), 10), true
	case uint:
		return strconv.FormatUint(uint64(x), 10), true
	case uint64:
		return strconv.FormatUint(x, 10), true
	case uint32:
		return strconv.FormatUint(uint64(x), 10), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			return "", false
		}
		// Reject values outside int64 exact representable range (2^63 rounds up from MaxInt64).
		if x < -9223372036854775808.0 || x >= 9223372036854775808.0 {
			return "", false
		}
		i := int64(x)
		if float64(i) != x {
			return "", false
		}
		return strconv.FormatInt(i, 10), true
	case json.Number:
		i, err := x.Int64()
		if err != nil {
			return "", false
		}
		return strconv.FormatInt(i, 10), true
	}
	return "", false
}

// EvalPredicate evaluates a single parsed predicate against sources.
// At most MaxViolations violations are returned, in deterministic order.
func EvalPredicate(pred Predicate, sources map[string]any) []Violation {
	return evalPredicate(pred, sources, MaxViolations)
}

// EvalPredicates evaluates a slice of predicates in order, returning at most
// MaxViolations violations.
func EvalPredicates(preds []Predicate, sources map[string]any) []Violation {
	return evalPredicates(preds, sources, MaxViolations)
}

func evalPredicates(preds []Predicate, sources map[string]any, limit int) []Violation {
	var out []Violation
	for _, pred := range preds {
		if len(out) >= limit {
			break
		}
		out = append(out, evalPredicate(pred, sources, limit-len(out))...)
	}
	return out
}

func evalPredicate(pred Predicate, sources map[string]any, limit int) []Violation {
	if limit <= 0 {
		return nil
	}
	tag := func(vs []Violation) []Violation {
		if len(vs) > limit {
			vs = vs[:limit]
		}
		for i := range vs {
			vs[i].Check = pred.Raw
		}
		return vs
	}
	switch pred.Kind {
	case PredUnique:
		vals, ev := EvalPath(pred.Left, sources)
		if len(ev) > 0 {
			return tag(ev)
		}
		seen := make(map[string]bool, len(vals))
		reported := map[string]bool{}
		var vs []Violation
		for _, v := range vals {
			if seen[v] {
				if !reported[v] {
					reported[v] = true
					vs = append(vs, Violation{
						Code:   CodeDup,
						Check:  pred.Raw,
						Value:  v,
						Detail: fmt.Sprintf("duplicate value %q in %s", v, pred.Left.Raw),
					})
					if len(vs) >= limit {
						return vs
					}
				}
				continue
			}
			seen[v] = true
		}
		return vs
	case PredRefs, PredCovers:
		leftVals, ev1 := EvalPath(pred.Left, sources)
		rightVals, ev2 := EvalPath(pred.Right, sources)
		if len(ev1) > 0 || len(ev2) > 0 {
			return tag(append(ev1, ev2...))
		}
		rightSet := make(map[string]bool, len(rightVals))
		for _, v := range rightVals {
			rightSet[v] = true
		}
		code := CodeDangling
		verb := "dangling reference"
		if pred.Kind == PredCovers {
			code = CodeUncovered
			verb = "uncovered target"
		}
		reported := map[string]bool{}
		var vs []Violation
		for _, v := range leftVals {
			if !rightSet[v] && !reported[v] {
				reported[v] = true
				vs = append(vs, Violation{
					Code:   code,
					Check:  pred.Raw,
					Value:  v,
					Detail: fmt.Sprintf("%s %q from %s missing in %s", verb, v, pred.Left.Raw, pred.Right.Raw),
				})
				if len(vs) >= limit {
					return vs
				}
			}
		}
		return vs
	default:
		return []Violation{{
			Code:   CodeType,
			Check:  pred.Raw,
			Detail: fmt.Sprintf("unsupported predicate %q", pred.Kind),
		}}
	}
}
