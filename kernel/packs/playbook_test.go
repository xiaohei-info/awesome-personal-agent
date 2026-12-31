package packs

import (
	"encoding/json"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
	"github.com/xiaohei-info/awesome-personal-agent/packs"
)

var briefs = map[string]string{
	"implement": "---\nagent: task\n---\nImplement the change.\n",
	"review":    "---\nagent: task\n---\nReview the change.\n",
}

// pbPack is a pack whose playbooks section is body (indented under playbooks:).
func pbPack(body string) string { return v2Head + "playbooks:\n" + body }

const goodPlaybook = `  - id: deliver
    roles: {implementer: {default_runner: task}, reviewer: {default_runner: task}}
    budget: {max_turns: 20, max_again: 3, max_idle: 2}
    requires: [has_verification]
    steps:
      - {id: implement, role: implementer, brief: implement.md, effects: [push_branch], pass: [has_verification], on: {advance: classify}}
      - {id: classify, gate: small_change, on: {pass: merge, fail: review}}
      - {id: review, role: reviewer, brief: review, pass: [findings_clear], on: {advance: merge, again: implement}}
      - {id: merge, role: implementer, brief: implement, effects: [merge_own], on: {advance: train, declined: review}}
      - {id: train, wait: release_train, on: {advance: done}}
  - id: plan
    roles: {planner: {default_runner: main_session}}
    steps:
      - {id: plan, role: planner, brief: implement}
      - {id: units, expand: {unit: unit, max_parallel: 3}}
      - {id: one, subflow: unit}
  - id: unit
    roles: {implementer: {default_runner: task}}
    steps:
      - {id: implement, role: implementer, brief: implement, on: {fail: review}}
`

// A valid playbook loads; each of the nine load checks of Appendix C.6a refuses the whole pack with one case.
func TestPlaybookLoadChecks(t *testing.T) {
	if got := validate(t, pbPack(goodPlaybook), briefs); got != "" {
		t.Fatalf("valid playbooks rejected: %s", got)
	}
	one := func(steps string) string {
		return "  - id: p\n    roles: {r: {default_runner: task}}\n    steps:\n" + steps
	}
	cases := []struct{ name, body, want string }{
		{"1 unique step ids", one("      - {id: a, role: r, brief: review}\n      - {id: a, role: r, brief: review}\n"), "duplicate step id"},
		{"2 on targets exist", one("      - {id: a, role: r, brief: review, on: {again: nowhere}}\n"), "is not a step, done or review"},
		{"3 every step reachable", one("      - {id: a, role: r, brief: review, on: {advance: done}}\n      - {id: b, role: r, brief: review}\n"), "cannot be reached"},
		{"3 declined is a way on only from a step with effects", one("      - {id: a, role: r, brief: review, on: {advance: done, declined: b}}\n      - {id: b, role: r, brief: review}\n"), "cannot be reached"},
		{"3 done reachable", one("      - {id: a, role: r, brief: review, on: {advance: b}}\n      - {id: b, role: r, brief: review, on: {advance: a}}\n"), "no path reaches done"},
		{"4 roles declared", one("      - {id: a, role: ghost, brief: review}\n"), "is not declared in roles"},
		{"5 brief template exists", one("      - {id: a, role: r, brief: missing.md}\n"), "not found in prompts/"},
		{"6 effects in the enumeration", one("      - {id: a, role: r, brief: review, effects: [launch_rocket]}\n"), "effect classes"},
		{"6 gates in the enumeration", one("      - {id: a, gate: looks_fine, on: {pass: done, fail: done}}\n"), "is not a gate"},
		{"6 focus_materials names a kind the pack declares", one("      - {id: a, role: r, brief: review, focus_materials: [ghost]}\n"), "this pack declares in material_kinds"},
		{"6 focus_materials only on turn steps", one("      - {id: a, gate: small_change, focus_materials: [ghost], on: {pass: done, fail: done}}\n"), "only for turn steps"},
		{"7 no mode", one("      - {id: a, role: r, brief: review, mode: auto}\n"), "a playbook declares no mode"},
		{"7 no command", one("      - {id: a, role: r, brief: review, command: [make]}\n"), "packs carry no commands"},
		{"8 referenced playbook exists", one("      - {id: a, subflow: elsewhere}\n"), "is not in this pack"},
		{"8 no self reference", one("      - {id: a, subflow: p}\n"), "refers to itself"},
		{"9 budget within caps", "  - id: p\n    roles: {r: {default_runner: task}}\n    budget: {max_turns: 101}\n    steps:\n      - {id: a, role: r, brief: review}\n", "kernel cap"},
		{"15 plan_ready only with an expand step", one("      - {id: a, role: r, brief: review, pass: [plan_ready]}\n"), "only for a playbook with an expand step"},
		{"15 plan_ready gate only with an expand step", one("      - {id: a, gate: plan_ready, on: {pass: done, fail: done}}\n"), "only for a playbook with an expand step"},
		{"15 plan_ready requires only with an expand step", "  - id: p\n    roles: {r: {default_runner: task}}\n    requires: [plan_ready]\n    steps:\n      - {id: a, role: r, brief: review}\n", "only for a playbook with an expand step"},
		{"9 parallel within caps", "  - id: p\n    steps:\n      - {id: a, expand: {unit: q, max_parallel: 9}}\n  - id: q\n    roles: {r: {default_runner: task}}\n    steps:\n      - {id: b, role: r, brief: review}\n", "kernel cap"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := validate(t, pbPack(c.body), briefs); got == "" || !strings.Contains(got, c.want) {
				t.Errorf("error %q, want it to contain %q", got, c.want)
			}
		})
	}
	// 8: nesting deeper than 3 is refused.
	deep := "  - id: a\n    steps: [{id: s, subflow: b}]\n  - id: b\n    steps: [{id: s, subflow: c}]\n  - id: c\n    steps: [{id: s, subflow: d}]\n" +
		"  - id: d\n    roles: {r: {default_runner: task}}\n    steps: [{id: s, role: r, brief: review}]\n"
	if got := validate(t, pbPack(deep), briefs); !strings.Contains(got, "nest 4 deep") {
		t.Errorf("deep nesting: %q", got)
	}
}

// Load check 15: distinct_from names another role of the playbook's static nesting tree (itself, a playbook it nests,
// a playbook that nests it), once; a sibling's role is outside the tree.
func TestPlaybookDistinctFrom(t *testing.T) {
	tree := func(reviewer string) string {
		return "  - id: parent\n    roles: {planner: {default_runner: task}}\n    steps:\n      - {id: plan, role: planner, brief: review}\n" +
			"      - {id: units, expand: {unit: unit}}\n" +
			"  - id: unit\n    roles: {implementer: {default_runner: task}, reviewer: {default_runner: task, distinct_from: " + reviewer + "}}\n" +
			"    steps:\n      - {id: a, role: implementer, brief: implement}\n      - {id: b, role: reviewer, brief: review}\n" +
			"  - id: sibling\n    roles: {auditor: {default_runner: task}}\n    steps:\n      - {id: a, role: auditor, brief: review}\n"
	}
	if got := validate(t, pbPack(tree("[implementer, planner]")), briefs); got != "" {
		t.Fatalf("own and parent roles rejected: %s", got)
	}
	parentNames := "  - id: parent\n    roles: {planner: {default_runner: task, distinct_from: [implementer]}}\n    steps:\n" +
		"      - {id: units, expand: {unit: unit}}\n  - id: unit\n    roles: {implementer: {default_runner: task}}\n" +
		"    steps:\n      - {id: a, role: implementer, brief: implement}\n"
	if got := validate(t, pbPack(parentNames), briefs); got != "" {
		t.Fatalf("a nested playbook's role rejected: %s", got)
	}
	for _, c := range []struct{ name, list, want string }{
		{"sibling role", "[auditor]", "is not declared by this playbook"},
		{"unknown role", "[ghost]", "is not declared by this playbook"},
		{"itself", "[reviewer]", "not distinct from itself"},
		{"listed twice", "[implementer, implementer]", "listed twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := validate(t, pbPack(tree(c.list)), briefs); !strings.Contains(got, c.want) {
				t.Errorf("error %q, want it to contain %q", got, c.want)
			}
		})
	}
}

// The built-in flow pack's playbooks (and their English overlay) pass every load check, and the English overlay differs
// from the original only in its texts.
func TestBuiltinPlaybooksLoad(t *testing.T) {
	var zh *Pack
	for _, lang := range []string{"zh", "en"} {
		p, _, err := parsePack(packs.For(lang), "flow", func(raw json.RawMessage) error { _, err := jsonschema.Parse(raw); return err })
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		for _, id := range []string{"pr-review", "change-delivery", "design-plan", "doc-plan", "plan-units", "unit-delivery", "release"} {
			if _, ok := p.Playbook(id); !ok {
				t.Errorf("%s: playbook %s missing", lang, id)
			}
		}
		for _, k := range []string{"review_focus", "verify_guide"} {
			if m, ok := p.MaterialKind(k); !ok || m.WritePolicy != "proposed" {
				t.Errorf("%s: material kind %s is not declared", lang, k)
			}
		}
		for pb, step := range map[string]string{"unit-delivery": "verify", "release": "verify", "plan-units": "accept", "design-plan": "final_accept", "doc-plan": "final_accept"} {
			if s, _, _ := mustPlaybook(t, p, pb).Step(step); !slices.Contains(s.FocusMaterials, "verify_guide") {
				t.Errorf("%s: %s.%s does not carry the project's verify_guide: %v", lang, pb, step, s.FocusMaterials)
			}
		}
		// apa-verify merge reads the checked head from this form
		for _, name := range []string{"verify", "accept", "final-accept", "release-verify", "review"} {
			if b, err := fs.ReadFile(packs.For(lang), "flow/prompts/"+name+".md"); err != nil || !strings.Contains(string(b), "=pass@<commit>`") {
				t.Errorf("%s: the brief %s does not bind the verification to a commit (%v)", lang, name, err)
			}
		}
		for _, role := range []string{"verifier", "reviewer"} {
			if r := mustPlaybook(t, p, "unit-delivery").Roles[role]; !slices.Contains(r.DistinctFrom, "implementer") {
				t.Errorf("%s: unit-delivery.%s may be played by the implementer", lang, role)
			}
		}
		for _, k := range []string{"design_doc", "acceptance_doc", "unit_contract", "acceptance_report"} {
			if m, ok := p.MaterialKind(k); !ok || m.Schema == nil || m.Format == "" {
				t.Errorf("%s: artifact kind %s lacks a format and schema", lang, k)
			}
		}
		if s, _, _ := mustPlaybook(t, p, "change-delivery").Step("implement"); !slices.Contains(s.Pass, GateHasAssumptions) || !slices.Contains(s.Pass, GateHasRollback) {
			t.Errorf("%s: change-delivery.implement lacks the delivery note gates: %v", lang, s.Pass)
		}
		// doc-plan is design-plan with intake in place of design and design_review, written out step by step.
		dp, dc := mustPlaybook(t, p, "design-plan"), mustPlaybook(t, p, "doc-plan")
		if !reflect.DeepEqual(dp.Steps[3:], dc.Steps[2:]) || !reflect.DeepEqual(dp.Roles, dc.Roles) {
			t.Errorf("%s: doc-plan differs from design-plan from decompose on", lang)
		}
		want := []string{"acceptor", "deployer", "implementer", "integrator", "plan_reviewer", "planner", "responder", "reviewer", "reviewer_light", "verifier"}
		if got := PlaybookRoles([]*Pack{p}); !slices.Equal(got, want) {
			t.Errorf("%s: roles %v, want %v", lang, got, want)
		}
		if len(p.AutomationPresets) == 0 {
			t.Errorf("%s: no automation presets", lang)
		}
		if got := AutomationPresets([]*Pack{p}); len(got) != 2 || got[0].ID != "verify-ci" || got[1].ID != "verify-local" {
			t.Errorf("%s: AutomationPresets = %+v", lang, got)
		}
		// Only the texts are translated: blank them and the overlay equals the original.
		for i := range p.MaterialKinds {
			p.MaterialKinds[i].Title = ""
		}
		for i := range p.AutomationPresets {
			p.AutomationPresets[i].Title, p.AutomationPresets[i].Note = "", ""
		}
		for _, pb := range p.Playbooks {
			for _, s := range pb.Steps {
				if s.Obligations != nil {
					st := slices.Clone(s.Obligations.Static) // static lists are shared through yaml aliases
					for j := range st {
						st[j].Text = ""
					}
					s.Obligations.Static = st
				}
			}
		}
		if zh == nil {
			zh = p
		} else if !reflect.DeepEqual(zh.MaterialKinds, p.MaterialKinds) || !reflect.DeepEqual(zh.Playbooks, p.Playbooks) || !reflect.DeepEqual(zh.AutomationPresets, p.AutomationPresets) {
			t.Errorf("the english flow pack differs from the original beyond its texts")
		}
	}
}

// automation_presets name roles of the pack's playbooks with non-empty executor pools.
func TestAutomationPresets(t *testing.T) {
	pack := func(presets string) string { return pbPack(goodPlaybook) + "automation_presets:\n" + presets }
	if got := validate(t, pack("  - {id: ci, title: CI, role_executor: {reviewer: [verify-ci]}, note: hint}\n"), briefs); got != "" {
		t.Fatalf("valid preset rejected: %s", got)
	}
	for _, c := range []struct{ name, body, want string }{
		{"unknown role", "  - {id: ci, title: CI, role_executor: {ghost: [x]}}\n", "is not declared by a playbook"},
		{"empty pool", "  - {id: ci, title: CI, role_executor: {reviewer: []}}\n", "non-empty list"},
		{"no title", "  - {id: ci, role_executor: {reviewer: [x]}}\n", "title and role_executor"},
		{"duplicate executor", "  - {id: ci, title: CI, role_executor: {reviewer: [x, y, x]}}\n", "unique within the pool"},
		{"duplicate id", "  - {id: ci, title: A, role_executor: {reviewer: [x]}}\n  - {id: ci, title: B, role_executor: {reviewer: [x]}}\n", "must be unique"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := validate(t, pack(c.body), briefs); !strings.Contains(got, c.want) {
				t.Errorf("error %q, want it to contain %q", got, c.want)
			}
		})
	}
}

func mustPlaybook(t *testing.T, p *Pack, id string) *Playbook {
	t.Helper()
	pb, ok := p.Playbook(id)
	if !ok {
		t.Fatalf("playbook %s missing", id)
	}
	return pb
}

func TestArtifactMaterialKindsAndLoadChecks(t *testing.T) {
	checkSchema := func(raw json.RawMessage) error {
		_, err := jsonschema.Parse(raw)
		return err
	}
	load := func(yamlBody string) (*Pack, error) {
		fs := fstest.MapFS{
			"p/pack.yaml":         {Data: []byte(yamlBody)},
			"p/prompts/draft.md":  {Data: []byte("---\nagent: task\n---\ndraft")},
			"p/prompts/report.md": {Data: []byte("---\nagent: task\n---\nreport")},
		}
		p, _, err := parsePack(fs, "p", checkSchema)
		return p, err
	}

	validYAML := `name: p
version: 1.0.0
description: artifacts test
material_kinds:
  - name: design_source
    write_policy: direct
  - name: design_doc
    write_policy: direct
    format: front_matter
    schema:
      type: object
      required: [problem, command]
      properties:
        problem: {type: string}
        command: {type: string}
        registries:
          type: array
          items:
            type: object
            properties:
              id: {type: string}
    checks:
      - unique($.registries[].id)
  - name: acceptance_doc
    write_policy: proposed
    format: json
    schema:
      type: object
      properties:
        flows:
          type: array
          minItems: 1
          items:
            type: object
            properties:
              id: {type: string}
    checks:
      - unique($.flows[].id)
  - name: acceptance_report
    write_policy: direct
    format: json
    schema:
      type: object
      properties:
        flows:
          type: array
          items:
            type: object
            properties:
              id: {type: string}
    checks:
      - refs($.flows[].id, acceptance_doc:$.flows[].id)
      - covers(acceptance_doc:$.flows[].id, $.flows[].id)
playbooks:
  - id: deliver
    roles: {planner: {default_runner: task}}
    steps:
      - {id: design, role: planner, brief: draft, focus_materials: [design_source], produces: [design_doc], pass: ["artifact_valid:design_doc"]}
      - {id: accept, role: planner, brief: draft, produces: [acceptance_doc], pass: ["artifact_valid:acceptance_doc"]}
      - {id: verify, role: planner, brief: report, produces: [acceptance_report], pass: ["artifact_valid:acceptance_report"]}
      - {id: check, gate: "artifact_valid:acceptance_report", on: {pass: done, fail: verify}}
`
	if _, err := load(validYAML); err != nil {
		t.Fatalf("valid artifact pack failed to load: %v", err)
	}

	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"reserved material kind this", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: this, write_policy: direct}
`, "reserved"},
		{"reserved material kind plan", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: plan, write_policy: direct}
`, "reserved"},
		{"reserved material kind unit", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: unit, write_policy: direct}
`, "reserved"},
		{"duplicate material kind", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct}
  - {name: doc, write_policy: proposed}
`, "duplicate"},
		{"12 invalid format", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: xml}
`, "format"},
		{"12 schema outside subset", `name: p
version: 1.0.0
description: d
material_kinds:
  - name: doc
    write_policy: direct
    format: json
    schema: {type: string, pattern: "^[a-z]+$"}
`, "invalid JSON Schema"},
		{"12 checks without format", `name: p
version: 1.0.0
description: d
material_kinds:
  - name: doc
    write_policy: direct
    checks: ["unique($.ids[])"]
`, "format"},
		{"13 checks undeclared source", `name: p
version: 1.0.0
description: d
material_kinds:
  - name: doc
    write_policy: direct
    format: json
    checks: ["refs($.ids[], ghost:$.ids[])"]
`, "undeclared source"},
		{"13 checks disallow plan source", `name: p
version: 1.0.0
description: d
material_kinds:
  - name: doc
    write_policy: direct
    format: json
    checks: ["refs($.ids[], plan:$.units[].id)"]
`, "plan"},
		{"13 checks disallow unit source", `name: p
version: 1.0.0
description: d
material_kinds:
  - name: doc
    write_policy: direct
    format: json
    checks: ["refs($.ids[], unit:$.outputs[])"]
`, "unit"},
		{"11 produces only on turn step", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: g, gate: small_change, produces: [doc], on: {pass: done, fail: done}}
`, "only for turn steps"},
		{"11 produces requires schema", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, produces: [doc]}
`, "must declare a schema"},
		{"11 produces requires format", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, produces: [doc]}
`, "must declare a format"},
		{"11 produces listed twice", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, produces: [doc, doc]}
`, "listed twice"},
		{"11 artifact_valid in pass must be produced", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, pass: ["artifact_valid:doc"]}
`, "not produced by any step"},
		{"11 artifact_valid in gate must be produced", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, gate: "artifact_valid:doc", on: {pass: done, fail: done}}
`, "not produced by any step"},
		{"11 artifact_valid in requires must be produced", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    requires: ["artifact_valid:doc"]
    steps:
      - {id: a, role: r, brief: draft}
`, "not produced by any step"},
		{"schema exemption does not apply under event_rules.when", `name: p
version: 1.0.0
description: d
event_rules:
  - id: r1
    when:
      schema:
        command: bad
    mode: observe
    do:
      - {action: add_tag, tag: t}
`, `field "command" is not allowed`},
		{"schema exemption does not apply under source_rules.match", `name: p
version: 1.0.0
description: d
source_rules:
  - id: r1
    match:
      schema:
        exec: bad
    kind: task
    project_by: default
    then: proposed
    mode: observe
`, `field "exec" is not allowed`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(tc.yaml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestObligationsLoadChecks(t *testing.T) {
	load := func(packYAML string) (*Pack, error) {
		fsys := fstest.MapFS{
			"p/pack.yaml":        {Data: []byte(packYAML)},
			"p/prompts/draft.md": {Data: []byte("---\nagent: task\n---\nbody\n")},
		}
		p, _, err := parsePack(fsys, "p", func(raw json.RawMessage) error {
			_, err := jsonschema.Parse(raw)
			return err
		})
		return p, err
	}

	valid := `name: p
version: 1.0.0
description: obligations test pack
material_kinds:
  - {name: acceptance_doc, write_policy: direct, format: json, schema: {type: object}}
playbooks:
  - id: parent
    roles: {planner: {default_runner: task}}
    requires: [obligations_met]
    steps:
      - id: review
        role: planner
        brief: draft
        obligations:
          static:
            - {id: "dimension:authority", text: "Check authority"}
          each:
            - {path: "acceptance_doc:$.flows[].id", as: flow}
            - {path: "plan:$.units[].id", as: unit_item}
        pass: [obligations_met]
      - {id: check_gate, gate: obligations_met, on: {pass: units, fail: review}}
      - {id: units, expand: {unit: unit-pb, max_parallel: 2}}
  - id: unit-pb
    roles: {impl: {default_runner: task}}
    steps:
      - id: implement
        role: impl
        brief: draft
        obligations:
          each:
            - {path: "unit:$.claims[kind=flow].id", as: acceptance}
            - {path: "unit:$.outputs[]", as: interface}
            - {path: "unit:$.fix_of[]", as: defect}
            - {path: "acceptance_doc:$.flows[].id", as: flow}
        pass: [obligations_met]
`
	if _, err := load(valid); err != nil {
		t.Fatalf("valid obligations pack rejected: %v", err)
	}

	longID := strings.Repeat("a", MaxObligationIDBytes+1)
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"14 obligations on gate step", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, gate: obligations_met, obligations: {static: [{id: x, text: y}]}, on: {pass: done, fail: done}}
`, "only for turn steps"},
		{"14 empty obligations", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {}}
`, "at least one static or each"},
		{"14 static id empty", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id whitespace", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad id", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id NBSP", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\u00a0id", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id U+2028", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\u2028id", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id vertical tab", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\vid", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id form feed", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\fid", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id NUL", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\0id", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 static id format char", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "bad\u200bid", text: "ok"}]}}
`, "non-empty without whitespace"},
		{"14 pass obligations_met without obligations", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, pass: [obligations_met]}
`, "obligations_met requires this step to declare obligations"},
		{"14 gate obligations_met with no obligations step", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft}
      - {id: g, gate: obligations_met, on: {pass: done, fail: a}}
`, "gate obligations_met requires a preceding step declaring obligations"},
		{"14 gate obligations_met before only obligations step", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: g, gate: obligations_met, on: {pass: done, fail: a}}
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "x", text: "ok"}]}, on: {advance: done}}
`, "gate obligations_met requires a preceding step declaring obligations"},
		{"14 requires obligations_met with no obligations step", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    requires: [obligations_met]
    steps:
      - {id: a, role: r, brief: draft}
`, "requires: obligations_met requires at least one step"},
		{"14 static id over 64 bytes", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "` + longID + `", text: "ok"}]}}
`, "exceeds 64 bytes"},
		{"14 duplicate static id", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "dup", text: "one"}, {id: "dup", text: "two"}]}}
`, "duplicate id"},
		{"14 static text empty", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {static: [{id: "ok", text: "   "}]}}
`, "non-empty text"},
		{"14 each invalid as", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "doc:$.a[]", as: "bad:cat"}]}}
`, "obligations.each: as"},
		{"13 each path enters contract", `name: p
version: 1.0.0
description: d
playbooks:
  - id: parent
    steps: [{id: u, expand: {unit: unit-pb}}]
  - id: unit-pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "unit:$.contract.objective", as: obj}]}}
`, "contract"},
		{"13 each path uses this source", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "$.flows[].id", as: flow}]}}
`, `source "this" is not allowed`},
		{"13 plan source outside parent flow", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "plan:$.units[].id", as: u}]}}
`, `source "plan" is only allowed`},
		{"13 unit source outside unit playbook", `name: p
version: 1.0.0
description: d
playbooks:
  - id: parent
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "unit:$.outputs[]", as: iface}]}}
      - {id: u, expand: {unit: unit-pb}}
  - id: unit-pb
    roles: {r: {default_runner: task}}
    steps: [{id: b, role: r, brief: draft}]
`, `source "unit" is only allowed`},
		{"13 undeclared material source", `name: p
version: 1.0.0
description: d
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "missing_doc:$.flows[].id", as: flow}]}}
`, `undeclared source "missing_doc"`},
		{"13 multi-selector segment rejected", `name: p
version: 1.0.0
description: d
material_kinds:
  - {name: doc, write_policy: direct, format: json}
playbooks:
  - id: pb
    roles: {r: {default_runner: task}}
    steps:
      - {id: a, role: r, brief: draft, obligations: {each: [{path: "doc:$.items[a=1][b=2].id", as: item}]}}
`, "at most one selector"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(tc.yaml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err %v, want substring %q", err, tc.want)
			}
		})
	}
}

// Load checks 10 and 13 for an expand step (§7.3): one per playbook, a contract kind with a schema, checks that parse
// and read only the plan and the pack's material kinds; a material kind's schema stays in the kernel subset.
func TestExpandContractAndChecks(t *testing.T) {
	head := v2Head + `material_kinds:
  - {name: unit_contract, write_policy: direct, schema: {type: object, required: [objective], properties: {objective: {type: string}, command: {type: string}}}}
  - {name: acceptance_doc, write_policy: direct}
playbooks:
`
	pb := func(expand string) string {
		return "  - id: p\n    steps:\n      - {id: units, expand: {unit: q, " + expand + "}}\n" +
			"  - id: q\n    roles: {r: {default_runner: task}}\n    steps:\n      - {id: b, role: r, brief: review}\n"
	}
	good := pb(`contract: unit_contract, checks: ["covers(acceptance_doc:$.flows[].id, plan:$.units[].claims[kind=flow].id)", "unique(plan:$.units[].outputs[])"]`)
	if got := validate(t, head+good, briefs); got != "" {
		t.Fatalf("valid expand rejected: %s", got)
	}
	for _, c := range []struct{ name, body, want string }{
		{"10 contract kind without a schema", pb("contract: acceptance_doc"), "with a schema"},
		{"10 contract kind not declared", pb("contract: ghost"), "with a schema"},
		{"10 one expand step", "  - id: p\n    steps:\n      - {id: a, expand: {unit: q}}\n      - {id: b, expand: {unit: q}}\n" +
			"  - id: q\n    roles: {r: {default_runner: task}}\n    steps:\n      - {id: b, role: r, brief: review}\n", "at most one expand step"},
		{"13 not a predicate", pb(`checks: ["exists(plan:$.units[].id)"]`), "expand.checks"},
		{"13 path into contract", pb(`checks: ["unique(plan:$.units[].contract)"]`), "contract"},
		{"13 undeclared source", pb(`checks: ["unique(design_doc:$.ids[])"]`), "undeclared source"},
		{"13 unit source on a parent step", pb(`checks: ["unique(unit:$.outputs[])"]`), "unit playbooks"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := validate(t, head+c.body, briefs); got == "" || !strings.Contains(got, c.want) {
				t.Errorf("error %q, want it to contain %q", got, c.want)
			}
		})
	}
	// 10: an expand step's on.again leads to the increment turn that handles parked upstream defects (G2).
	again := func(to, step string) string {
		return "  - id: p\n    roles: {r: {default_runner: task}}\n    steps:\n      - {id: units, expand: {unit: q}, on: {again: " + to + ", advance: done}}\n" +
			"      - " + step + "\n  - id: q\n    roles: {r: {default_runner: task}}\n    steps:\n      - {id: b, role: r, brief: review}\n"
	}
	if got := validate(t, head+again("inc", "{id: inc, role: r, brief: review, on: {advance: units}}"), briefs); got != "" {
		t.Errorf("on.again to a turn step rejected: %s", got)
	}
	if got := validate(t, head+again("g", "{id: g, gate: small_change, on: {pass: units, fail: units}}"), briefs); !strings.Contains(got, "must be a turn step") {
		t.Errorf("on.again to a gate: %q", got)
	}
	bad := v2Head + "material_kinds:\n  - {name: k, write_policy: direct, schema: {type: object, pattern: x}}\n"
	if got := validate(t, bad, briefs); !strings.Contains(got, "material_kinds.k.schema") {
		t.Errorf("schema outside the subset: %q", got)
	}
}
