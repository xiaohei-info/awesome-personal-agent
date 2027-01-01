package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

// Target scale of a cross-host turn (engineering norms M2): MaxPlanUnits units, MaxObligations obligations and a focus
// material of 200 KB. maxArgBytes is Linux's limit on one argument (MAX_ARG_STRLEN).
const (
	scaleFocusBytes = 200 << 10
	maxArgBytes     = 128 << 10
)

// splitStarter starts the turns of the shipped paseo declaration's executors through the real launch path
// (background.Service.StartTurn: run directory, companion files, Target.Build) and the others with the fake starter,
// so a large flow is driven to the step under test without launching every turn before it.
type splitStarter struct {
	fake *fakeStarter
	real *background.Service
}

func (s splitStarter) pick(executor string) Starter {
	if strings.HasPrefix(executor, "paseo.") {
		return s.real
	}
	return s.fake
}

func (s splitStarter) StartTurn(tx *store.Tx, now time.Time, t background.TurnStart) (background.StartedTurn, error) {
	return s.pick(t.Executor).StartTurn(tx, now, t)
}

func (s splitStarter) TurnRefusal(tx *store.Tx, pol policy.Policy, executor, runner, cwdMode string, p *domain.Project) (*background.TurnRefused, error) {
	return s.pick(executor).TurnRefusal(tx, pol, executor, runner, cwdMode, p)
}

// queuedOnly leaves the queued runs queued: the test reads the command the run was queued with.
type queuedOnly struct{}

func (queuedOnly) Dispatch(context.Context) error { return nil }

// A doc-plan flow at target scale reaches final acceptance on an executor of the shipped paseo declaration on another
// host: 1999 acceptance flows (with runtime:stubs, MaxObligations obligations), a materialized plan of 500 units (MaxPlanUnits), an
// acceptance_doc of more than 200 KB as the focus material. The queued command keeps every argument under 128 KB (the prompt travels by
// --apa-prompt-file), runDir/materials holds every companion file whole, the prompt names no ledger-reading apa
// command, and spec.flow stays within MaxSpecBytes.
func TestCrossHostTurnAtTargetScale(t *testing.T) {
	if testing.Short() {
		t.Skip("target-scale cross-host turn: materializes 500 units")
	}
	runs := filepath.Join(t.TempDir(), "runs")
	e := setupWith(t, func(e *env) Starter {
		ld := packs.New(packs.Options{Builtin: rootpacks.FS, Kinds: items.NewKinds()})
		if _, err := ld.Load(); err != nil {
			t.Fatal(err)
		}
		svc, err := background.New(background.Options{Store: e.st, Exec: e.x, Packs: ld, Queue: queuedOnly{}, RunsDir: runs, Owner: "owner", Host: "h",
			Now: func() time.Time { return e.now }, OnError: func(_ string, err error) { t.Errorf("background: %v", err) }})
		if err != nil {
			t.Fatal(err)
		}
		return splitStarter{fake: e.sp, real: svc}
	})
	proj := e.deliveryProject()
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": "https://git.example/o/ledger.git"})

	// The shipped declaration, as an owner registers it, with one executor on another host.
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "plugins", "paseo", "declaration.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl map[string]any
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	decl["headless"].(map[string]any)["access"].(map[string]any)["read"] = []string{} // the acceptor reads; the example declares edit only
	decl["executors"] = []map[string]any{{"id": "paseo.far", "kind": "remote-agent", "host": "far", "handle": map[string]string{"provider": "p", "host": "far:6767"}}}
	e.must(ownerID, "executor.register", decl)
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
			p.AgentCards["paseo"] = policy.DefaultCard().With(policy.GroupDecide)
			return nil
		})
		return err
	})
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev",
		"acceptor": "paseo.far", "implementer": "impl", "verifier": "rev", "reviewer": "rev2", "integrator": "ops"}})

	type action struct {
		ID   string   `json:"id"`
		Kind string   `json:"kind"`
		Reqs []string `json:"requirement_ids"`
	}
	type accFlow struct {
		ID      string   `json:"id"`
		Actions []action `json:"actions"`
	}
	var acc struct {
		Flows        []accFlow           `json:"flows"`
		Requirements []map[string]string `json:"requirements"`
	}
	flowIDs := make([]string, MaxObligations-1) // final_accept's static runtime:stubs takes the last obligation
	for i := range flowIDs {
		flowIDs[i] = fmt.Sprintf("f%04d", i)
		acc.Flows = append(acc.Flows, accFlow{ID: flowIDs[i], Actions: []action{{ID: fmt.Sprintf("a%04d", i), Kind: "step", Reqs: []string{}}}})
		acc.Requirements = append(acc.Requirements, map[string]string{"id": fmt.Sprintf("d%04d", i), "class": "deferred",
			"reason": fmt.Sprintf("deferred to the next release, see section %04d of the design source", i)})
	}
	accDoc, _ := json.Marshal(acc)
	if len(accDoc) < scaleFocusBytes {
		t.Fatalf("acceptance_doc is %d bytes, the scale needs at least %d", len(accDoc), scaleFocusBytes)
	}

	y := e.projectItem(proj, "orders at scale")
	e.startPlaybook(y, "doc-plan")
	design := "---\nproblem: orders lose their id\nnon_goals: []\nmodules: [orders]\ncontracts: []\nregistries: []\ncompat: []\n---\n# Design\n"
	e.play(y, "intake", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: design}}})
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Content: string(accDoc)}}})

	// 500 units: u000 claims every acceptance flow, the rest wait on it.
	contract := json.RawMessage(`{"objective":"deliver the part","source_of_truth":[],"non_goals":[],"verification_notes":"v"}`)
	us := make([]PlanUnit, MaxPlanUnits)
	for i := range us {
		us[i] = PlanUnit{ID: fmt.Sprintf("u%03d", i), Title: fmt.Sprintf("part %d", i), Brief: fmt.Sprintf("BRIEF-%03d build part %d of the orders service", i, i),
			Scope: []string{fmt.Sprintf("kernel/orders/p%03d", i)}, Contract: contract}
		if i > 0 {
			us[i].Deps = []string{"u000"}
		}
	}
	for _, id := range flowIDs {
		us[0].Claims = append(us[0].Claims, Claim{Kind: "flow", ID: id})
	}
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan(us)})
	e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	summary := strings.Repeat("the plan was walked through unit by unit. ", 80) + "CONFIRM-SUMMARY-TAIL"
	e.play(y, "confirm", Result{Conclusion: ResAdvance, Summary: summary})
	if got := len(e.units(y)); got != MaxPlanUnits {
		t.Fatalf("materialized %d units, want %d", got, MaxPlanUnits)
	}

	// The owner abandons the waiting units (at most MaxDeltaOps per revision); u000 is delivered.
	rev := e.spec(y).State.Plan.Rev
	for from := 1; from < MaxPlanUnits; from += MaxDeltaOps {
		var ops []any
		for i := from; i < min(from+MaxDeltaOps, MaxPlanUnits); i++ {
			ops = append(ops, map[string]any{"op": OpAbandon, "unit": fmt.Sprintf("u%03d", i)})
		}
		e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": rev, "ops": ops, "reason": "not in this release"})
		e.sync()
		rev++
	}
	u0 := e.unit(y, "u000").Item
	e.play(u0, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
	e.play(u0, "verify", Result{Conclusion: ResAdvance, Verification: "ci:test=pass@abc1234"})
	e.play(u0, "review", Result{Conclusion: ResAdvance})
	e.play(u0, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})

	if it := e.item(y); it.Phase != domain.PhaseOpen {
		t.Fatalf("the flow is %s before final acceptance: %+v", it.Phase, it.Ask)
	}
	tn := e.current(y)
	if tn.Step != "final_accept" || tn.Executor != "paseo.far" || tn.Run == "" {
		t.Fatalf("final acceptance did not start on the far executor: %+v", tn)
	}
	var rec proc.Record
	var accContent, accID string
	e.view(func(tx *store.Tx) error {
		if rec, err = proc.Get(tx, tn.Run); err != nil {
			return err
		}
		m, err := outputMaterialOf(tx, y, "acceptance_doc")
		if err != nil || m == nil {
			t.Fatalf("acceptance_doc: %v %v", m, err)
		}
		v, err := materials.GetRevision(tx, m.CurrentRev)
		accContent, accID = v.Content, m.ID
		return err
	})
	runDir := filepath.Join(runs, tn.Run)

	// argv: every element under 128 KB, the prompt by file and never inline.
	prompt, err := os.ReadFile(filepath.Join(runDir, executors.PromptFileName))
	if err != nil {
		t.Fatal(err)
	}
	longest := 0
	for _, a := range rec.Spec.Command {
		longest = max(longest, len(a))
		if len(a) >= maxArgBytes {
			t.Errorf("an argument of %d bytes (limit %d): %.120q", len(a), maxArgBytes, a)
		}
		if a == string(prompt) {
			t.Errorf("the prompt travels inline in argv")
		}
	}
	if want := "--apa-prompt-file=" + filepath.Join(runDir, executors.PromptFileName); !containsArg(rec.Spec.Command, want) {
		t.Fatalf("argv lacks %s: %q", want, rec.Spec.Command)
	}
	t.Logf("argv: %d elements, longest %d bytes; prompt.md %d bytes", len(rec.Spec.Command), longest, len(prompt))
	for _, banned := range []string{"apa item ", "apa material ", "apa flow show", "apa flow obligations", "apa flow units", "apa context", "apa search",
		"apa project ", "apa why", "apa pending", "\x00"} {
		if strings.Contains(string(prompt), banned) {
			t.Errorf("the cross-host prompt names %q", banned)
		}
	}

	// Companion files: all there and whole.
	read := func(name string, v any) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(runDir, remoteMaterialsDir, name))
		if err != nil {
			t.Fatalf("companion %s: %v", name, err)
		}
		if v != nil {
			if err := json.Unmarshal(b, v); err != nil {
				t.Fatalf("companion %s: %v", name, err)
			}
		}
		if !strings.Contains(string(prompt), filepath.Join(runDir, remoteMaterialsDir, name)) {
			t.Errorf("the prompt does not name %s", name)
		}
		return b
	}
	var pu planUnitsJSON
	read(planUnitsFileName, &pu)
	if len(pu.Units) != MaxPlanUnits || len(pu.Units[0].Claims) != MaxObligations-1 || !strings.Contains(pu.Units[MaxPlanUnits-1].Brief, "BRIEF-499") {
		t.Errorf("plan-units.json: %d units, u000 with %d claims", len(pu.Units), len(pu.Units[0].Claims))
	}
	var od obligationsDoc
	read(obligationsFileName, &od)
	if od.Count != MaxObligations || len(od.Obligations) != MaxObligations || od.Truncated != 0 || od.Obligations[MaxObligations-1].ID != "flow:f1998" {
		t.Errorf("obligations.json: count %d, %d listed, truncated %d", od.Count, len(od.Obligations), od.Truncated)
	}
	if b := read(priorFindingsFileName, nil); !strings.Contains(string(b), "CONFIRM-SUMMARY-TAIL") {
		t.Errorf("prior-findings.json lacks the previous turn's whole summary")
	}
	if b := read(executors.ReportSchemaFile, nil); string(b) != string(e.f.reportSchema(e.spec(y))) || !strings.Contains(string(b), "source_of_truth") {
		t.Errorf("report-schema.json is not the result schema with the playbook's unit contract")
	}
	var vc OfflineValidationContext
	read(validationFileName, &vc)
	if len(vc.Obligations) != MaxObligations || len(vc.UnitIDs) != MaxPlanUnits {
		t.Errorf("validation-context.json: %d obligations, %d unit ids", len(vc.Obligations), len(vc.UnitIDs))
	}
	if b := read(filepath.Base(focusFileRel(accID)), nil); string(b) != accContent || len(b) < scaleFocusBytes {
		t.Errorf("the focus material file is %d bytes, the material %d", len(b), len(accContent))
	}

	sp, _ := json.Marshal(e.spec(y))
	if len(sp) > MaxSpecBytes {
		t.Errorf("spec.flow is %d bytes, limit %d", len(sp), MaxSpecBytes)
	}
	t.Logf("spec.flow: %d bytes", len(sp))
}

func containsArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}
