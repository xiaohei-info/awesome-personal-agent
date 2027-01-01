package flow

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

func reviewContext() OfflineValidationContext {
	return OfflineValidationContext{V: ValidationContextVersion, Flow: "f", Turn: "t", Step: "review",
		Pass: []string{packs.GateObligationsMet, packs.GateFindingsClear}, ReportSchema: ResultSchema(nil),
		Obligations: []string{"dimension:authority", "acceptance:checkout"}}
}

// A result that follows the step-turn protocol passes the offline check; one that breaks it gets every problem at once.
func TestValidateOfflineCollectsEveryProblem(t *testing.T) {
	ok := `{"conclusion":"advance","summary":"reviewed","progress":{"progressed":true},"reviewed_commit":"abc1234",
		"findings":[{"id":"F1","severity":"nit","status":"open"}],
		"obligations":[{"id":"dimension:authority","status":"pass","locator":"file:kernel/x.go:42"},
			{"id":"acceptance:checkout","status":"na","note":"not touched by this unit at all"}]}`
	if errs := ValidateOffline(reviewContext(), json.RawMessage(ok)); len(errs) != 0 {
		t.Fatalf("a valid result was refused: %v", errs)
	}
	bad := `{"conclusion":"again","summary":"s","progress":{"progressed":false},"reviewed_commit":"sha:abc1234",
		"findings":[{"id":"F1","severity":"blocker","status":"open"}],
		"obligations":[{"id":"dimension:authority","status":"pass","locator":"somewhere"},{"id":"nope","status":"na","note":"short"}]}`
	errs := ValidateOffline(reviewContext(), json.RawMessage(bad))
	nits := `{"conclusion":"again","summary":"s","progress":{"progressed":false},"findings":[{"id":"F2","severity":"nit","status":"open"}]}`
	if errs := ValidateOffline(reviewContext(), json.RawMessage(nits)); !strings.Contains(strings.Join(errs, "\n"), "again on a review step") {
		t.Errorf("a nit-only again passed: %v", errs)
	}
	for _, want := range []string{"reviewed_commit", "an open blocker needs evidence", "unknown ids nope",
		"invalid:dimension:authority (locator)", "missing:acceptance:checkout"} {
		if !strings.Contains(strings.Join(errs, "\n"), want) {
			t.Errorf("missing %q in %v", want, errs)
		}
	}
	if errs := ValidateOffline(reviewContext(), json.RawMessage(`[]`)); len(errs) != 1 {
		t.Errorf("an unreadable result gives one problem: %v", errs)
	}
}

// The examples the prompts give are the ones the kernel takes, so the prompts and the validator do not drift apart.
func TestPromptExamplesHoldAgainstTheValidator(t *testing.T) {
	read := func(p string) string {
		b, err := fs.ReadFile(rootpacks.FS, p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	locator := regexp.MustCompile("(?:file|section):[^\\s、，,）)`]+")
	for _, p := range []string{"flow/prompts/step-turn.md", "i18n/en/flow/prompts/step-turn.md"} {
		ls := locator.FindAllString(read(p), -1)
		if len(ls) == 0 {
			t.Fatalf("%s gives no locator example", p)
		}
		for _, l := range ls {
			if !validObligationLocator(l) {
				t.Errorf("%s: locator example %q is refused", p, l)
			}
		}
	}
	scope := regexp.MustCompile(`kernel/[a-z/]+[a-z]`)
	for _, p := range []string{"flow/prompts/decompose.md", "i18n/en/flow/prompts/decompose.md"} {
		for _, s := range scope.FindAllString(read(p), -1) {
			if _, err := integrity.ParseScopeKey(s); err != nil {
				t.Errorf("%s: scope example %q is refused: %v", p, s, err)
			}
		}
	}
	for _, s := range []string{"/kernel", "kernel/", "kernel/*"} { // what decompose.md tells the planner not to write
		if _, err := integrity.ParseScopeKey(s); err == nil {
			t.Errorf("scope %q is taken though the prompt forbids it", s)
		}
	}
	plan := `{"conclusion":"advance","summary":"s","progress":{"progressed":true},"plan":{"units":[
		{"id":"u1","title":"a","scope":["kernel/"]},{"id":"u2","title":"b","scope":["kernel/proactive/flow"],"deps":["u1"]}]}}`
	ctx := OfflineValidationContext{Step: "decompose", Pass: []string{packs.GatePlanReady}}
	if errs := ValidateOffline(ctx, json.RawMessage(plan)); !strings.Contains(strings.Join(errs, "\n"), "u1") {
		t.Errorf("a trailing-slash scope passed: %v", errs)
	}
	for _, rb := range []string{"none", "n/a", "同上", "待定"} { // the placeholders step-turn.md names
		if usableRollback(rb) || usableAssumptions([]string{rb}) {
			t.Errorf("placeholder %q passes the delivery-note gates", rb)
		}
	}
}

// The result shapes the step briefs document are the ones the validator takes (engineering norms M4), in both
// languages: every artifact kind a brief shows is one its steps produce and every kind they produce is shown; every
// enum a brief spells as "field": "a|b" is exactly that field's enum in the produced kinds' schemas (the schemas
// checkArtifact validates against); every required top-level field of a produced kind is named in the brief.
func TestPromptShapesMatchTheValidator(t *testing.T) {
	pk, ok := packFS(t)
	if !ok {
		t.Fatal("flow pack not loaded")
	}
	steps := map[string][]packs.Step{} // brief name → the steps that use it
	for _, pb := range pk.Playbooks {
		for _, s := range pb.Steps {
			if s.Brief != "" {
				steps[s.BriefName()] = append(steps[s.BriefName()], s)
			}
		}
	}
	kindRe := regexp.MustCompile(`"kind":\s*"([a-z_]+)"`)
	enumRe := regexp.MustCompile(`"([a-z_]+)":\s*"([a-z_]+(?:\|[a-z_]+)+)"`)
	checked := 0
	for brief, ss := range steps {
		produced := map[string]packs.MaterialKind{}
		for _, s := range ss {
			for _, k := range s.Produces {
				mk, ok := pk.MaterialKind(k)
				if !ok {
					t.Fatalf("step %s produces %s, which the pack does not declare", s.ID, k)
				}
				produced[k] = mk
			}
		}
		for _, dir := range []string{"flow/prompts/", "i18n/en/flow/prompts/"} {
			p := dir + brief + ".md"
			raw, err := fs.ReadFile(rootpacks.FS, p)
			if err != nil {
				t.Fatal(err)
			}
			body := string(raw)
			shown := map[string]bool{}
			for _, m := range kindRe.FindAllStringSubmatch(body, -1) {
				shown[m[1]] = true
				if _, ok := produced[m[1]]; !ok {
					t.Errorf("%s shows an artifact of kind %s, which its steps do not produce", p, m[1])
				}
			}
			for k, mk := range produced {
				if !shown[k] {
					t.Errorf("%s does not show the artifact kind %s its step produces", p, k)
				}
				req, _ := mk.Schema["required"].([]any)
				for _, f := range req {
					if !strings.Contains(body, f.(string)) {
						t.Errorf("%s does not name %s, a required field of %s", p, f, k)
					}
				}
			}
			for _, m := range enumRe.FindAllStringSubmatch(body, -1) {
				want := strings.Split(m[2], "|")
				var got []string
				for _, mk := range produced {
					if e, ok := schemaEnum(mk.Schema, m[1]); ok {
						got = e
					}
				}
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(want, got) {
					t.Errorf("%s documents %s as %v; the schema takes %v", p, m[1], want, got)
				}
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("no enum documented in any step brief was checked")
	}
}

// schemaEnum is the enum of property field anywhere in a JSON Schema.
func schemaEnum(s any, field string) ([]string, bool) {
	switch v := s.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			if f, ok := props[field].(map[string]any); ok {
				if e, ok := f["enum"].([]any); ok {
					out := make([]string, len(e))
					for i, x := range e {
						out[i], _ = x.(string)
					}
					return out, true
				}
			}
		}
		for _, c := range v {
			if e, ok := schemaEnum(c, field); ok {
				return e, true
			}
		}
	case []any:
		for _, c := range v {
			if e, ok := schemaEnum(c, field); ok {
				return e, true
			}
		}
	}
	return nil, false
}
