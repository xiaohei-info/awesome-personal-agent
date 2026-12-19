package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// artifactPack builds a test pack declaring design_source (free text), design_doc (front_matter),
// acceptance_doc (json), acceptance_report (json with cross-material checks) and a multi-step playbook.
func artifactPack() *packs.Pack {
	return &packs.Pack{
		Name: "art", Version: "1.0.0", Description: "artifact test pack",
		MaterialKinds: []packs.MaterialKind{
			{Name: "design_source", Title: "Design Source", WritePolicy: policy.WriteDirect},
			{
				Name: "design_doc", Title: "Design Doc", WritePolicy: policy.WriteProposed,
				Format: packs.FormatFrontMatter,
				Schema: map[string]any{
					"type":     "object",
					"required": []any{"problem", "registries"},
					"properties": map[string]any{
						"problem": map[string]any{"type": "string", "maxLength": 200},
						"level":   map[string]any{"type": "integer", "enum": []any{1, 2, 3}},
						"registries": map[string]any{
							"type":     "array",
							"minItems": 1,
							"items": map[string]any{
								"type":     "object",
								"required": []any{"id"},
								"properties": map[string]any{
									"id": map[string]any{"type": "string"},
								},
							},
						},
					},
				},
				Checks: []string{"unique($.registries[].id)"},
			},
			{
				Name: "acceptance_doc", Title: "Acceptance Doc", WritePolicy: policy.WriteDirect,
				Format: packs.FormatJSON,
				Schema: map[string]any{
					"type":     "object",
					"required": []any{"flows"},
					"properties": map[string]any{
						"flows": map[string]any{
							"type":     "array",
							"minItems": 1,
							"items": map[string]any{
								"type":     "object",
								"required": []any{"id"},
								"properties": map[string]any{
									"id": map[string]any{"type": "string"},
								},
							},
						},
					},
				},
				Checks: []string{"unique($.flows[].id)"},
			},
			{
				Name: "acceptance_report", Title: "Acceptance Report", WritePolicy: policy.WriteDirect,
				Format: packs.FormatYAML,
				Schema: map[string]any{
					"type":     "object",
					"required": []any{"flows"},
					"properties": map[string]any{
						"flows": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type":     "object",
								"required": []any{"id", "status"},
								"properties": map[string]any{
									"id":     map[string]any{"type": "string"},
									"status": map[string]any{"type": "string", "enum": []any{"pass", "fail"}},
								},
							},
						},
					},
				},
				Checks: []string{
					"refs($.flows[].id, acceptance_doc:$.flows[].id)",
					"covers(acceptance_doc:$.flows[].id, $.flows[].id)",
				},
			},
		},
		Prompts: map[string]packs.Prompt{
			"draft":  {Body: "Draft artifact."},
			"verify": {Body: "Verify artifact."},
			"intake": {Body: "Intake design source."},
		},
		Playbooks: []packs.Playbook{
			{
				ID:    "art-delivery",
				Roles: map[string]packs.Role{"planner": {DefaultRunner: packs.RunnerTask}, "acceptor": {DefaultRunner: packs.RunnerTask}},
				Steps: []packs.Step{
					{ID: "design", Role: "planner", Brief: "draft", FocusMaterials: []string{"design_source"}, Produces: []string{"design_doc"}, Pass: []string{packs.GateArtifactValid + "design_doc"}},
					{ID: "accept", Role: "planner", Brief: "draft", FocusMaterials: []string{"design_doc"}, Produces: []string{"acceptance_doc"}, Pass: []string{packs.GateArtifactValid + "acceptance_doc"}},
					{ID: "report", Role: "acceptor", Brief: "verify", FocusMaterials: []string{"acceptance_doc"}, Produces: []string{"acceptance_report"}, Pass: []string{packs.GateArtifactValid + "acceptance_report"}},
				},
			},
			{
				ID:    "art-batch",
				Roles: map[string]packs.Role{"planner": {DefaultRunner: packs.RunnerTask}},
				Steps: []packs.Step{
					{ID: "both", Role: "planner", Brief: "draft", Produces: []string{"design_doc", "acceptance_doc"}, Pass: []string{packs.GateArtifactValid + "design_doc", packs.GateArtifactValid + "acceptance_doc"}},
					{ID: "final", Role: "planner", Brief: "verify", Produces: []string{"acceptance_report"}, Pass: []string{packs.GateArtifactValid + "acceptance_report"}},
				},
			},
		},
	}
}

type multiPacks struct{ ps []*packs.Pack }

func (m multiPacks) Get(name string) (*packs.Pack, bool) {
	for _, p := range m.ps {
		if p.Name == name {
			return p, true
		}
	}
	return nil, false
}
func (m multiPacks) List() []*packs.Pack { return m.ps }

func setupArtifactEnv(t *testing.T) (*env, string) {
	t.Helper()
	e, proj := deliveryEnv(t)
	flowPk, _ := e.f.o.Packs.Get(Pack)
	artPk := artifactPack()
	mp := multiPacks{ps: []*packs.Pack{flowPk, artPk}}
	e.f.o.Packs = mp
	if err := materials.RegisterWith(e.x, packMaterialSource{mp}); err != nil {
		t.Fatal(err)
	}
	// Agent "planner" has no "Decide for me" open on card "restricted" when testing proposed updates;
	// keep default card closed by creating a dedicated executor with its own harness.
	return e, proj
}

func TestParseArtifactContent(t *testing.T) {
	cases := []struct {
		name    string
		format  string
		content string
		wantErr string
	}{
		{"valid json", packs.FormatJSON, `{"a":1,"b":"ok"}`, ""},
		{"json trailing data", packs.FormatJSON, `{"a":1} {"b":2}`, "trailing"},
		{"valid yaml", packs.FormatYAML, "flows:\n  - id: f1\n    status: pass\n", ""},
		{"yaml non-string key", packs.FormatYAML, "1: bad\n", "string"},
		{"valid front matter", packs.FormatFrontMatter, "---\nproblem: x\nlevel: 2\n---\n# Body\n", ""},
		{"front matter CRLF", packs.FormatFrontMatter, "---\r\nproblem: x\r\n---\r\nbody", ""},
		{"empty front matter", packs.FormatFrontMatter, "---\n---\nbody", ""},
		{"missing front matter", packs.FormatFrontMatter, "# no front matter\n", "front matter"},
		{"unknown format", "toml", "a = 1", "unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseArtifactContent(tc.format, tc.content)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got (%v, %v), want err containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil {
				t.Fatal("expected non-nil decoded document")
			}
		})
	}
}

func TestCheckResultArtifacts(t *testing.T) {
	base := func(extra string) json.RawMessage {
		return json.RawMessage(`{"conclusion":"advance","summary":"s","progress":{"progressed":true}` + extra + `}`)
	}
	for name, tc := range map[string]struct {
		extra string
		ok    bool
	}{
		"valid content":             {`,"artifacts":[{"kind":"design_doc","content":"hi"}]`, true},
		"valid revision":            {`,"artifacts":[{"kind":"design_doc","revision":"rev_1"}]`, true},
		"missing content and rev":   {`,"artifacts":[{"kind":"design_doc"}]`, false},
		"both content and revision": {`,"artifacts":[{"kind":"design_doc","content":"hi","revision":"rev_1"}]`, false},
		"duplicate kind":            {`,"artifacts":[{"kind":"a","content":"1"},{"kind":"a","content":"2"}]`, false},
		"empty kind":                {`,"artifacts":[{"kind":" ","content":"1"}]`, false},
		"output field on input":     {`,"artifacts":[{"kind":"a","content":"1","valid":true}]`, false},
		"blob field on input":       {`,"artifacts":[{"kind":"a","content":"1","blob":"apa://blob/1"}]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := CheckResult(base(tc.extra))
			if (err == nil) != tc.ok {
				t.Fatalf("valid=%v, err=%v", tc.ok, err)
			}
		})
	}
	// More than 8 artifacts refused.
	var nine []Artifact
	for i := range MaxArtifacts + 1 {
		nine = append(nine, Artifact{Kind: fmt.Sprintf("k%d", i), Content: "x"})
	}
	b, _ := json.Marshal(nine)
	if _, err := CheckResult(base(`,"artifacts":` + string(b))); err == nil {
		t.Fatal("expected 9 artifacts to fail CheckResult")
	}
	// Large artifact content (>64KB, <2MB) counts against attachment budget, not 64KB core budget.
	big := strings.Repeat("x", 100<<10)
	bigJSON, _ := json.Marshal([]Artifact{{Kind: "design_doc", Content: big}})
	if _, err := CheckResult(base(`,"artifacts":` + string(bigJSON))); err != nil {
		t.Fatalf("100KB artifact content should fit 2MB attachment budget, got %v", err)
	}
	// Over 2MB refused.
	tooBig := strings.Repeat("x", MaxAttachBytes+10)
	tooBigJSON, _ := json.Marshal([]Artifact{{Kind: "design_doc", Content: tooBig}})
	if _, err := CheckResult(base(`,"artifacts":` + string(tooBigJSON))); err == nil {
		t.Fatal("expected >2MB artifact content to fail CheckResult")
	}
}

// End-to-end G3 artifact submission: front_matter + json + yaml with cross-material N2 checks,
// schema validation, blob stripping, output relation, flow.turn_reported payload, and artifact_valid gate.
func TestArtifactSubmissionValidationAndCrossChecks(t *testing.T) {
	e, proj := setupArtifactEnv(t)
	f := e.projectItem(proj, "deliver feature X")
	e.startPlaybook(f, "art/art-delivery")

	// 1. Turn omits design_doc -> fails artifact_valid:design_doc gate, stays on design step.
	e.play(f, "design", Result{Conclusion: ResAdvance})
	if sp := e.spec(f); sp.State.Step != "design" || sp.State.Again["design"] != 1 {
		t.Fatalf("missing artifact should fail gate: step=%s again=%v", sp.State.Step, sp.State.Again)
	}

	// 2. Turn submits design_doc with duplicate registry id (fails N2 unique check) -> no material committed,
	// flow.turn_reported carries valid:false, rework brief carries artifact_invalid:design_doc.
	badDesign := "---\nproblem: duplicate ids\nlevel: 2\nregistries:\n  - id: r1\n  - id: r1\n---\n# Body\n"
	e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: badDesign}}})
	if sp := e.spec(f); sp.State.Step != "design" || sp.State.Again["design"] != 2 {
		t.Fatalf("invalid artifact should rework: step=%s again=%v", sp.State.Step, sp.State.Again)
	}
	e.view(func(tx *store.Tx) error {
		outIDs, err := items.RelatedTo(tx, f, domain.RelOutput)
		if err != nil {
			return err
		}
		if len(outIDs) != 0 {
			t.Fatalf("invalid artifact should not create output material: %v", outIDs)
		}
		return nil
	})
	t3 := e.current(f)
	if body := e.item(t3.ID).Body; !strings.Contains(body, "artifact_invalid:design_doc") || !strings.Contains(body, "dup") {
		t.Fatalf("rework brief lacks artifact_invalid:design_doc with dup detail:\n%s", body)
	}

	// 3. Turn submits valid front_matter design_doc -> committed direct (new material), linked as output,
	// content stripped to blob ref, flow.turn_reported lists artifacts, advances to accept step.
	goodDesign := "---\nproblem: clean design\nlevel: 2\nregistries:\n  - id: r1\n  - id: r2\n---\n# Full Design\nDetails here.\n"
	tDesign := e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodDesign}}})
	if sp := e.spec(f); sp.State.Step != "accept" {
		t.Fatalf("valid design_doc did not advance to accept: step=%s state=%+v", sp.State.Step, sp.State)
	}
	// Verify result content was stripped and stored in blob, and flow.turn_reported includes artifacts[].
	var designMatID string
	e.view(func(tx *store.Tx) error {
		ti, err := items.Get(tx, tDesign.ID)
		if err != nil {
			return err
		}
		_, res, _ := turnOf(ti)
		if len(res.Artifacts) != 1 || res.Artifacts[0].Content != "" || !res.Artifacts[0].Valid || res.Artifacts[0].Blob == "" {
			t.Fatalf("stored artifact = %+v", res.Artifacts)
		}
		designMatID = res.Artifacts[0].Material
		h, err := blobs.ParseRef(res.Artifacts[0].Blob)
		if err != nil {
			return err
		}
		gotBlob, err := blobs.Get(e.f.o.Blobs, h)
		if err != nil || string(gotBlob.Content) != goodDesign {
			t.Fatalf("blob mismatch: %q %v", string(gotBlob.Content), err)
		}
		outIDs, err := items.RelatedTo(tx, f, domain.RelOutput)
		if err != nil || !slices.Equal(outIDs, []string{designMatID}) {
			t.Fatalf("output relations = %v, want [%s]", outIDs, designMatID)
		}
		es, err := eventlog.Query(tx, eventlog.Filter{Object: f, Types: []string{domain.EvFlowTurnReported}}, 0, 50)
		if err != nil {
			return err
		}
		last := es[len(es)-1]
		var p struct {
			Artifacts []reportedArtifact `json:"artifacts"`
		}
		if err := json.Unmarshal(last.Event.Payload, &p); err != nil || len(p.Artifacts) != 1 || !p.Artifacts[0].Valid || p.Artifacts[0].Material != designMatID {
			t.Fatalf("flow.turn_reported artifacts payload = %s", string(last.Event.Payload))
		}
		return nil
	})

	// Next step (accept) has focus_materials: [design_doc], so its brief should include designMatID from flow output!
	tAccept := e.current(f)
	if body := e.item(tAccept.ID).Body; !strings.Contains(body, designMatID) || !strings.Contains(body, "problem: clean design") {
		t.Fatalf("accept brief missing flow output design_doc %s:\n%s", designMatID, body)
	}

	// 4. Submit acceptance_doc (json) by {kind, revision} after committing via material.commit!
	accContent := `{"flows":[{"id":"F1"},{"id":"F2"}]}`
	var matRes materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "acceptance_doc", "title": "acc", "content": accContent, "reason": "draft",
	}), &matRes)
	e.play(f, "accept", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Revision: matRes.Revision}}})
	if sp := e.spec(f); sp.State.Step != "report" {
		t.Fatalf("valid acceptance_doc by revision did not advance to report: step=%s", sp.State.Step)
	}

	// 5. Report step submits acceptance_report (yaml) missing F2 -> fails covers(acceptance_doc:$.flows[].id, $.flows[].id)!
	badReport := "flows:\n  - id: F1\n    status: pass\n"
	e.play(f, "report", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_report", Content: badReport}}})
	if sp := e.spec(f); sp.State.Step != "report" || sp.State.Again["report"] != 1 {
		t.Fatalf("uncovered acceptance_report should rework: step=%s again=%v", sp.State.Step, sp.State.Again)
	}
	if body := e.item(e.current(f).ID).Body; !strings.Contains(body, "uncovered") {
		t.Fatalf("report rework brief should mention uncovered:\n%s", body)
	}

	// 6. Report step submits complete acceptance_report -> passes cross-material refs & covers, finishes flow!
	goodReport := "flows:\n  - id: F1\n    status: pass\n  - id: F2\n    status: pass\n"
	e.play(f, "report", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_report", Content: goodReport}}})
	if ph := e.item(f).Phase; ph != domain.PhaseReview && ph != domain.PhaseDone {
		t.Fatalf("flow did not finish after valid acceptance_report: phase=%s state=%+v", ph, e.spec(f).State)
	}
}

// WaitMaterial lifecycle: proposed artifact enters WaitMaterial (no timer, guaranteed),
// confirm wakes and advances, reject wakes and reworks with artifact_rejected:<kind>,
// on_stale=rebase updates awaited revision and keeps waiting, and Scan recovers missed wakeups.
func TestWaitMaterialConfirmRejectRebaseAndScan(t *testing.T) {
	e, proj := setupArtifactEnv(t)
	// Give "planner" a dedicated harness whose permission card does NOT open "Decide for me",
	// so revising an existing owned material produces StateProposed.
	e.must(ownerID, "executor.put", map[string]any{"id": "planner_ro", "kind": "external-cli"})
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE executors_entry SET harness = 'ro_harness' WHERE id = 'planner_ro'`)
		return err
	})
	e.must(ownerID, "project.automation", map[string]any{
		"id":            proj,
		"role_executor": map[string]string{"planner": "planner_ro", "acceptor": "planner_ro"},
	})

	goodV1 := "---\nproblem: v1\nregistries:\n  - id: r1\n---\nv1"
	goodV2 := "---\nproblem: v2\nregistries:\n  - id: r1\n---\nv2"
	goodV3 := "---\nproblem: v3\nregistries:\n  - id: r1\n---\nv3"

	// Helper: start a flow, seed its output design_doc so the next submission is an update -> StateProposed!
	startWithExistingOutput := func(title string) (flowID, matID, baseRev string) {
		flowID = e.projectItem(proj, title)
		e.startPlaybook(flowID, "art/art-delivery")
		// First turn submits v1 with ResAgain so we stay on design step with an existing output material!
		t1 := e.play(flowID, "design", Result{Conclusion: ResAgain, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV1}}})
		e.view(func(tx *store.Tx) error {
			ti, _ := items.Get(tx, t1.ID)
			_, res, _ := turnOf(ti)
			matID, baseRev = res.Artifacts[0].Material, res.Artifacts[0].Revision
			return nil
		})
		return flowID, matID, baseRev
	}

	// Case 1: Proposed revision -> WaitMaterial (no timer, Guarantee=true) -> owner confirms -> advances to accept!
	t.Run("confirm advances", func(t *testing.T) {
		f, matID, _ := startWithExistingOutput("confirm flow")
		t2 := e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV2}}})
		sp := e.spec(f)
		if e.item(f).Phase != domain.PhaseWaiting || sp.State.Wait == nil || sp.State.Wait.Kind != WaitMaterial || sp.State.Wait.Until != nil {
			t.Fatalf("expected untimed WaitMaterial, got phase=%s wait=%+v", e.item(f).Phase, sp.State.Wait)
		}
		if _, hasTimer := e.timerAt(f); hasTimer {
			t.Fatal("WaitMaterial must not arm a timeout timer")
		}
		if ok, err := e.guarantee(f); err != nil || !ok {
			t.Fatalf("WaitMaterial should be guaranteed while revision is proposed: ok=%v err=%v", ok, err)
		}
		var propRev string
		e.view(func(tx *store.Tx) error {
			ti, _ := items.Get(tx, t2.ID)
			_, res, _ := turnOf(ti)
			propRev = res.Artifacts[0].Revision
			return nil
		})
		if sp.State.Wait.Ref != matID || len(sp.State.Wait.Materials) != 1 || sp.State.Wait.Materials[0].Revision != propRev {
			t.Fatalf("unexpected WaitMaterial details: %+v", sp.State.Wait)
		}
		// Owner confirms -> Sync emits SigMaterial -> flow wakes and advances to accept!
		e.must(ownerID, "revision.confirm", map[string]any{"id": propRev, "reason": "looks good"})
		e.sync()
		if sp2 := e.spec(f); sp2.State.Step != "accept" || e.item(f).Phase != domain.PhaseOpen {
			t.Fatalf("confirm did not advance flow to accept: phase=%s step=%s wait=%+v", e.item(f).Phase, sp2.State.Step, sp2.State.Wait)
		}
	})

	// Case 2: Proposed revision -> owner rejects -> wakes and reworks with artifact_rejected:design_doc!
	t.Run("reject reworks with artifact_rejected", func(t *testing.T) {
		f, _, _ := startWithExistingOutput("reject flow")
		e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV2}}})
		propRev := e.spec(f).State.Wait.Materials[0].Revision
		e.must(ownerID, "revision.reject", map[string]any{"id": propRev, "reason": "needs more detail"})
		e.sync()
		sp := e.spec(f)
		if sp.State.Step != "design" || e.item(f).Phase != domain.PhaseOpen || sp.State.Turn == nil {
			t.Fatalf("reject did not rework design step: phase=%s step=%s turn=%+v", e.item(f).Phase, sp.State.Step, sp.State.Turn)
		}
		if body := e.item(sp.State.Turn.ID).Body; !strings.Contains(body, "artifact_rejected:design_doc") {
			t.Fatalf("rework brief missing artifact_rejected:design_doc:\n%s", body)
		}
	})

	// Case 3: Owner edits material concurrently, then confirms with on_stale=rebase -> WaitMaterial follows new revision!
	t.Run("rebase updates wait then confirm advances", func(t *testing.T) {
		f, matID, baseRev := startWithExistingOutput("rebase flow")
		e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV2}}})
		propRev := e.spec(f).State.Wait.Materials[0].Revision
		// Owner commits directly on top of baseRev, making propRev stale.
		e.must(ownerID, "material.commit", map[string]any{"id": matID, "content": goodV3, "reason": "owner edit", "based_on": baseRev})
		e.sync()
		// Still waiting on propRev (it is still proposed).
		if e.item(f).Phase != domain.PhaseWaiting || e.spec(f).State.Wait.Kind != WaitMaterial {
			t.Fatalf("unrelated commit should not wake WaitMaterial: phase=%s wait=%+v", e.item(f).Phase, e.spec(f).State.Wait)
		}
		// Owner confirms with on_stale=rebase -> creates new proposed revision.
		var rebased materials.Result
		_ = json.Unmarshal(e.must(ownerID, "revision.confirm", map[string]any{"id": propRev, "on_stale": materials.OnStaleRebase, "reason": "rebase"}), &rebased)
		e.sync()
		sp := e.spec(f)
		if e.item(f).Phase != domain.PhaseWaiting || sp.State.Wait.Kind != WaitMaterial || sp.State.Wait.Materials[0].Revision != rebased.Revision {
			t.Fatalf("rebase should update awaited revision and stay waiting: phase=%s wait=%+v wantRev=%s", e.item(f).Phase, sp.State.Wait, rebased.Revision)
		}
		// Confirm the rebased revision -> flow wakes and advances!
		e.must(ownerID, "revision.confirm", map[string]any{"id": rebased.Revision, "reason": "approved"})
		e.sync()
		if sp2 := e.spec(f); sp2.State.Step != "accept" {
			t.Fatalf("confirming rebased revision did not advance: step=%s", sp2.State.Step)
		}
	})

	// Case 4: Missed event recovery via Guarantee + Scan.
	t.Run("scan recovers missed confirm", func(t *testing.T) {
		f, _, _ := startWithExistingOutput("scan flow")
		e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV2}}})
		propRev := e.spec(f).State.Wait.Materials[0].Revision
		// Confirm the revision, then advance flow_cursor past the event to simulate a missed wakeup.
		e.must(ownerID, "revision.confirm", map[string]any{"id": propRev, "reason": "ok"})
		e.update(func(tx *store.Tx) error {
			head, err := eventlog.Head(tx)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO flow_cursor (id, seq) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET seq = excluded.seq`, head)
			return err
		})
		if ok, err := e.guarantee(f); err != nil || ok {
			t.Fatalf("expected Guarantee=false after revision settled without wake, got ok=%v err=%v", ok, err)
		}
		if err := e.f.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		if sp := e.spec(f); sp.State.Step != "accept" {
			t.Fatalf("Scan did not recover WaitMaterial: phase=%s step=%s", e.item(f).Phase, sp.State.Step)
		}
	})

	// Case 5: Multiple proposed artifacts in one turn — stays waiting until ALL are confirmed.
	t.Run("multiple proposed artifacts wait until all confirmed", func(t *testing.T) {
		f := e.projectItem(proj, "multi proposed flow")
		e.startPlaybook(f, "art/art-batch")
		// First turn creates both materials (direct) and concludes again so second turn updates both -> both proposed!
		accV1 := `{"flows":[{"id":"F1"}]}`
		accV2 := `{"flows":[{"id":"F1"},{"id":"F2"}]}`
		e.play(f, "both", Result{Conclusion: ResAgain, Artifacts: []Artifact{
			{Kind: "design_doc", Content: goodV1},
			{Kind: "acceptance_doc", Content: accV1},
		}})
		e.play(f, "both", Result{Conclusion: ResAdvance, Artifacts: []Artifact{
			{Kind: "design_doc", Content: goodV2},
			{Kind: "acceptance_doc", Content: accV2},
		}})
		sp := e.spec(f)
		if e.item(f).Phase != domain.PhaseWaiting || sp.State.Wait == nil || sp.State.Wait.Kind != WaitMaterial || len(sp.State.Wait.Materials) != 2 {
			t.Fatalf("expected WaitMaterial with 2 revisions: phase=%s wait=%+v", e.item(f).Phase, sp.State.Wait)
		}
		rev1, rev2 := sp.State.Wait.Materials[0].Revision, sp.State.Wait.Materials[1].Revision
		// Confirm first -> still waiting on second!
		e.must(ownerID, "revision.confirm", map[string]any{"id": rev1, "reason": "ok 1"})
		e.sync()
		if e.item(f).Phase != domain.PhaseWaiting || e.spec(f).State.Wait == nil || e.spec(f).State.Wait.Kind != WaitMaterial {
			t.Fatalf("should still wait for second proposed revision: phase=%s wait=%+v", e.item(f).Phase, e.spec(f).State.Wait)
		}
		// Confirm second -> advances to final!
		e.must(ownerID, "revision.confirm", map[string]any{"id": rev2, "reason": "ok 2"})
		e.sync()
		if sp2 := e.spec(f); sp2.State.Step != "final" || e.item(f).Phase != domain.PhaseOpen {
			t.Fatalf("confirming second revision did not advance: phase=%s step=%s", e.item(f).Phase, sp2.State.Step)
		}
	})

	// Case 6: Regression for >500 historical material events — a confirmed revision later superseded by another commit
	// must still be classified as confirmed (not misclassified as artifact_rejected) when recovered via Scan.
	t.Run("scan recovers confirmed superseded revision after 500+ history events", func(t *testing.T) {
		f, matID, _ := startWithExistingOutput("long history flow")
		// Seed 520 prior material.revised events on matID in one transaction so the awaited revision sits past offset 500
		// while keeping the test sub-second.
		e.update(func(tx *store.Tx) error {
			for i := range 520 {
				payload := fmt.Sprintf(`{"material":{"id":%q},"revision":{"id":"rev_hist_%03d"}}`, matID, i)
				if _, err := eventlog.Append(tx, domain.Event{
					Type:    domain.EvMaterialRevised,
					Object:  matID,
					Actor:   ownerID.Actor,
					Reason:  fmt.Sprintf("history %d", i),
					Payload: json.RawMessage(payload),
					At:      e.now,
				}); err != nil {
					return err
				}
			}
			return nil
		})
		e.sync()

		// Turn proposes goodV2 -> enters WaitMaterial.
		e.play(f, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: goodV2}}})
		propRev := e.spec(f).State.Wait.Materials[0].Revision

		// Owner confirms propRev, then immediately commits goodV3 so propRev becomes StateSuperseded.
		e.must(ownerID, "revision.confirm", map[string]any{"id": propRev, "reason": "approved"})
		e.must(ownerID, "material.commit", map[string]any{
			"id": matID, "content": goodV3, "reason": "follow-up edit", "based_on": propRev,
		})
		// Advance flow_cursor past both events so Scan must recover from ledger state via materialFact.
		e.update(func(tx *store.Tx) error {
			head, err := eventlog.Head(tx)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO flow_cursor (id, seq) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET seq = excluded.seq`, head)
			return err
		})
		if err := e.f.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		if sp := e.spec(f); sp.State.Step != "accept" || e.item(f).Phase != domain.PhaseOpen {
			t.Fatalf("Scan misclassified confirmed superseded revision after >500 events: phase=%s step=%s wait=%+v", e.item(f).Phase, sp.State.Step, sp.State.Wait)
		}
	})
}

func (e *env) view(fn func(*store.Tx) error) {
	e.t.Helper()
	if err := e.st.View(bg, fn); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) guarantee(id string) (bool, error) {
	var ok bool
	var gerr error
	e.view(func(tx *store.Tx) error {
		it, err := items.Get(tx, id)
		if err != nil {
			return err
		}
		ok, gerr = Guarantee(tx, it)
		return nil
	})
	return ok, gerr
}

// Batch atomicity: if one artifact in a multi-artifact turn is invalid, neither is committed.
func TestArtifactBatchAtomicity(t *testing.T) {
	e, proj := setupArtifactEnv(t)
	f := e.projectItem(proj, "batch flow")
	e.startPlaybook(f, "art/art-batch")

	goodDesign := "---\nproblem: ok\nregistries:\n  - id: r1\n---\nbody"
	badAcc := `{"flows":[]}` // violates minItems: 1
	e.play(f, "both", Result{
		Conclusion: ResAdvance,
		Artifacts: []Artifact{
			{Kind: "design_doc", Content: goodDesign},
			{Kind: "acceptance_doc", Content: badAcc},
		},
	})
	if sp := e.spec(f); sp.State.Step != "both" || sp.State.Again["both"] != 1 {
		t.Fatalf("batch with invalid artifact should rework: step=%s again=%v", sp.State.Step, sp.State.Again)
	}
	e.view(func(tx *store.Tx) error {
		outIDs, err := items.RelatedTo(tx, f, domain.RelOutput)
		if err != nil {
			return err
		}
		if len(outIDs) != 0 {
			t.Fatalf("partial material committed on failed batch: %v", outIDs)
		}
		return nil
	})
	// Now submit both valid -> both commit and advance to final.
	goodAcc := `{"flows":[{"id":"F1"}]}`
	e.play(f, "both", Result{
		Conclusion: ResAdvance,
		Artifacts: []Artifact{
			{Kind: "design_doc", Content: goodDesign},
			{Kind: "acceptance_doc", Content: goodAcc},
		},
	})
	if sp := e.spec(f); sp.State.Step != "final" {
		t.Fatalf("valid batch did not advance: step=%s", sp.State.Step)
	}
}

// focus_materials retrieval priority (§3.4):
//  1. Root flow's basis materials of that kind (ALL listed, including owned + hosted + link, inherited by units);
//  2. Flow & parent chain outputs of that kind (beats project LatestOwned);
//  3. Project LatestOwned fallback;
//
// Plus clipping to 15 non-empty lines / 1500 runes while listing every resolved material id.
func TestFocusMaterialsBasisPriorityAndClipping(t *testing.T) {
	e, proj := setupArtifactEnv(t)

	// Project-level design_source (Priority 3 fallback) — newer than anything else.
	var projDS materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_source", "title": "Project Latest DS", "content": "PROJECT_FALLBACK_TEXT", "reason": "p3",
	}), &projDS)

	// Two basis materials on root: one owned (with 20 lines to test clipping) and one link material!
	var longBody strings.Builder
	for i := range 20 {
		fmt.Fprintf(&longBody, "basis-line-%02d\n\n", i)
	}
	var basisOwned materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_source", "title": "Basis Owned", "content": longBody.String(), "reason": "b1",
	}), &basisOwned)
	var basisLink materials.LinkResult
	_ = json.Unmarshal(e.must(ownerID, "material.link", map[string]any{
		"project": proj, "kind": "design_source", "title": "Basis Link", "link": "https://example.com/design.md", "reason": "b2",
	}), &basisLink)

	// Also create a hosted basis material directly in store (AddHosted).
	var basisHostedID string
	e.update(func(tx *store.Tx) error {
		m, err := materials.AddHosted(tx, proj, "design_source", "Basis Hosted", nil, "repo:docs/design.md")
		if err != nil {
			return err
		}
		basisHostedID = m.ID
		return nil
	})

	root := e.projectItem(proj, "doc-plan root")
	for _, mid := range []string{basisOwned.Material, basisLink.Material, basisHostedID} {
		e.must(ownerID, "item.relate", map[string]any{"from": root, "to": mid, "type": domain.RelBasis, "reason": "doc-plan input"})
	}

	// Flow's own output of design_source (Priority 2) — must still lose to Priority 1 basis!
	var outDS materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_source", "title": "Output DS", "content": "OUTPUT_SHOULD_LOSE_TO_BASIS", "reason": "o1",
	}), &outDS)
	e.must(ownerID, "item.relate", map[string]any{"from": root, "to": outDS.Material, "type": domain.RelOutput, "reason": "out"})

	// Flow's own output of design_doc (Priority 2, no basis of design_doc) + newer project design_doc (Priority 3).
	var outDD materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_doc", "title": "Flow Output DD", "content": "FLOW_OUTPUT_DD_TEXT", "reason": "o2",
	}), &outDD)
	e.must(ownerID, "item.relate", map[string]any{"from": root, "to": outDD.Material, "type": domain.RelOutput, "reason": "out"})
	e.now = e.now.Add(10)
	e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_doc", "title": "Newer Project DD", "content": "PROJECT_NEWER_DD_MUST_NOT_SHADOW", "reason": "p3",
	})

	// Project-only acceptance_doc (Priority 3, neither basis nor output).
	var projAD materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "acceptance_doc", "title": "Project AD", "content": "PROJECT_AD_FALLBACK", "reason": "p3",
	}), &projAD)

	e.startPlaybook(root, "art/art-delivery")
	rootItem := e.item(root)
	rootSpec := e.spec(root)

	// Simulate a unit child flow under root to verify root basis & parent output inheritance.
	unitItem := domain.Item{ID: "itm_unit_fake", Project: proj}
	unitSpec := Spec{Driver: DriverPlaybook, ParentFlow: root, Origin: OriginUnit}

	e.view(func(tx *store.Tx) error {
		// Priority 1 (basis) on root AND on unit child: all 3 basis materials listed, clipped at 15 lines, no P2/P3 leak.
		for _, target := range []struct {
			name string
			it   domain.Item
			sp   Spec
		}{{"root", rootItem, rootSpec}, {"unit", unitItem, unitSpec}} {
			txt, err := focusText(tx, target.it, target.sp, []string{"design_source"})
			if err != nil {
				return err
			}
			for _, want := range []string{basisOwned.Material, basisLink.Material, basisHostedID, "https://example.com/design.md", "repo:docs/design.md", "basis-line-00", "basis-line-14", "apa material show"} {
				if !strings.Contains(txt, want) {
					t.Errorf("%s: focusText(design_source) missing %q:\n%s", target.name, want, txt)
				}
			}
			for _, forbid := range []string{"basis-line-15", "OUTPUT_SHOULD_LOSE_TO_BASIS", "PROJECT_FALLBACK_TEXT"} {
				if strings.Contains(txt, forbid) {
					t.Errorf("%s: focusText(design_source) should not contain %q:\n%s", target.name, forbid, txt)
				}
			}
		}

		// Priority 2 (flow/parent output) beats Priority 3 (newer project LatestOwned).
		txtDD, err := focusText(tx, unitItem, unitSpec, []string{"design_doc"})
		if err != nil {
			return err
		}
		if !strings.Contains(txtDD, outDD.Material) || !strings.Contains(txtDD, "FLOW_OUTPUT_DD_TEXT") {
			t.Errorf("unit should inherit parent output design_doc:\n%s", txtDD)
		}
		if strings.Contains(txtDD, "PROJECT_NEWER_DD_MUST_NOT_SHADOW") {
			t.Errorf("project LatestOwned should not shadow flow output:\n%s", txtDD)
		}

		// Priority 3 (project LatestOwned) when neither basis nor output exists.
		txtAD, err := focusText(tx, rootItem, rootSpec, []string{"acceptance_doc"})
		if err != nil {
			return err
		}
		if !strings.Contains(txtAD, projAD.Material) || !strings.Contains(txtAD, "PROJECT_AD_FALLBACK") {
			t.Errorf("expected LatestOwned fallback for acceptance_doc:\n%s", txtAD)
		}

		// EXPLAIN QUERY PLAN check for RelatedTo & RelatedFrom: must use index, no full table SCAN or USE TEMP B-TREE.
		for name, q := range map[string]struct {
			sql  string
			args []any
		}{
			"RelatedTo":   {`EXPLAIN QUERY PLAN SELECT to_id FROM item_relations WHERE type = ? AND from_id = ? ORDER BY to_id`, []any{domain.RelBasis, root}},
			"RelatedFrom": {`EXPLAIN QUERY PLAN SELECT from_id FROM item_relations INDEXED BY item_relations_to WHERE to_id = ? AND type = ? ORDER BY from_id`, []any{outDD.Material, domain.RelOutput}},
		} {
			r, err := tx.Query(q.sql, q.args...)
			if err != nil {
				return err
			}
			var plans []string
			for r.Next() {
				var id, parent, notused int64
				var detail string
				if err := r.Scan(&id, &parent, &notused, &detail); err != nil {
					r.Close()
					return err
				}
				plans = append(plans, detail)
			}
			r.Close()
			joined := strings.Join(plans, "; ")
			if strings.Contains(joined, "SCAN ") {
				t.Errorf("%s EXPLAIN QUERY PLAN scanned table: %s", name, joined)
			}
			if name == "RelatedTo" && strings.Contains(joined, "USE TEMP B-TREE") {
				t.Errorf("%s EXPLAIN QUERY PLAN used temp B-tree: %s", name, joined)
			}
		}
		return nil
	})
}

// A new generation keeps confirmed artifacts and drops ones still waiting for the owner.
func TestArtifactValidKeptOnNewGen(t *testing.T) {
	s := pbSpec("design")
	s.Graph.Steps = []packs.Step{
		{ID: "design", Role: "r", Brief: "b", Produces: []string{"design_doc"}, Pass: []string{packs.GateArtifactValid + "design_doc"}},
	}
	s.State.Artifacts = map[string]ArtifactState{
		"design_doc":     {Material: "mat_1", Revision: "rev_1", State: materials.StateCurrent},
		"acceptance_doc": {Material: "mat_2", Revision: "rev_2", State: materials.StateProposed},
	}
	// Editing "until" starts a new generation.
	o := Decide(Input{
		Flow:    "f",
		Now:     now,
		Spec:    s,
		Phase:   domain.PhaseOpen,
		Facts:   pbFacts(Facts{}),
		Signals: []Signal{{Kind: SigOwnerEdit, Detail: map[string]string{"field": "until"}}},
	})
	if a := o.Spec.State.Artifacts; o.Spec.State.Gen != 2 || len(a) != 1 || a["design_doc"].Revision != "rev_1" {
		t.Fatalf("newGen should keep only confirmed artifacts: gen=%d artifacts=%+v", o.Spec.State.Gen, a)
	}
}
