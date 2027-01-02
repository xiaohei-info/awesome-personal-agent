package flow

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Companion files of a cross-host turn (§7.3): what the executor on another host cannot read with apa, written in full
// under runDir/materials next to the focus materials and the plan draft, and named in its brief.
const (
	planUnitsFileName     = "plan-units.json"
	obligationsFileName   = "obligations.json"
	priorFindingsFileName = "prior-findings.json"
	validationFileName    = "validation-context.json"
)

// companion is one companion file: its name under materials/, what it holds (for the brief) and its content.
type companion struct {
	name, label string
	body        []byte
}

func companionRel(name string) string { return filepath.Join(remoteMaterialsDir, name) }

// companionText names the companion files in a cross-host brief, with the paths under runDir they are written to.
func companionText(cs []companion, runDir string) string {
	if len(cs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(domain.T("\n配套文件（全文，直接读取，不要调用 apa 命令）：\n", "\nCompanion files (in full; read them directly, do not call apa):\n"))
	for _, c := range cs {
		fmt.Fprintf(&b, "- %s: %s\n", c.label, filepath.Join(runDir, companionRel(c.name)))
	}
	return b.String()
}

// companions builds the companion files of turn t of flow (§7.3): the plan's units once materialized, the turn's
// obligations, the prior blocking findings and failed gates, the result contract and the offline validation context.
// It runs only for a cross-host turn (background.TurnStart.RemoteFor), in the transaction that starts it.
func (s *Service) companions(tx *store.Tx, flow domain.Item, sp Spec, facts Facts, t *Turn, derived []DerivedObligation, ref *ObligationsRef) ([]companion, error) {
	var out []companion
	add := func(name, label string, v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err == nil {
			out = append(out, companion{name: name, label: label, body: b})
		}
		return err
	}
	var unitIDs []string
	if p := sp.State.Plan; p != nil && p.Rev > 0 {
		doc, err := planUnitsDoc(tx, flow.ID, p.Rev)
		if err != nil {
			return nil, err
		}
		for _, u := range doc.Units {
			unitIDs = append(unitIDs, u.ID)
		}
		if err := add(planUnitsFileName, domain.T("计划的全部单元（状态、范围、输入输出、声明、契约与交付）", "all units of the plan (state, scope, inputs, outputs, claims, contract and delivery)"), doc); err != nil {
			return nil, err
		}
	}
	if ref != nil {
		doc := obligationsDoc{Turn: t.ID, Count: len(derived), Truncated: ref.Truncated, Unresolved: ref.Unresolved, Invalid: ref.Invalid, Obligations: derived}
		if err := add(obligationsFileName, domain.T("本回合的全部义务（含全文）", "all obligations of this turn, with their texts"), doc); err != nil {
			return nil, err
		}
	}
	prior, err := priorFindings(tx, sp)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if err := add(priorFindingsFileName, domain.T("此前的阻塞问题（含证据）、没过的门禁与上一回合的完整总结", "earlier blocking findings with their evidence, failed gates and the previous turn's full summary"), prior); err != nil {
			return nil, err
		}
	}
	vc, err := s.validationContext(tx, flow, sp, facts, t, derived, ref, unitIDs)
	if err != nil {
		return nil, err
	}
	out = append(out, companion{name: executors.ReportSchemaFile, label: domain.T("回合结果的结构（JSON Schema）", "the turn result contract (JSON Schema)"), body: vc.ReportSchema})
	if err := add(validationFileName, domain.T("自检用的校验上下文（apa flow validate-turn --context 读它）", "the validation context to check the result against (apa flow validate-turn --context reads it)"), vc); err != nil {
		return nil, err
	}
	return out, nil
}

// planUnitDoc is one unit in plan-units.json: its plan fields as the planning turn wrote them, its state and what its
// delivery left (the latest commit and conclusion of its subflow).
type planUnitDoc struct {
	ID         string          `json:"id"`
	Item       string          `json:"item"`
	Title      string          `json:"title"`
	State      string          `json:"state"`
	Held       bool            `json:"held,omitempty"`
	Repo       string          `json:"repo,omitempty"`
	Deps       []string        `json:"deps,omitempty"`
	Inputs     []string        `json:"inputs,omitempty"`
	Outputs    []string        `json:"outputs,omitempty"`
	Scope      []string        `json:"scope,omitempty"`
	Claims     []Claim         `json:"claims,omitempty"`
	Contract   json.RawMessage `json:"contract,omitempty"`
	FixOf      []string        `json:"fix_of,omitempty"`
	Dropped    string          `json:"dropped,omitempty"`
	Brief      string          `json:"brief,omitempty"`
	Commit     string          `json:"commit,omitempty"`
	Conclusion Conclusion      `json:"conclusion,omitempty"`
}

type planUnitsJSON struct {
	Flow  string        `json:"flow"`
	Rev   int           `json:"rev"`
	Units []planUnitDoc `json:"units"`
}

// planUnitsDoc reads every unit of flow's plan with its dependencies (unitFacts) and its item (contract, brief, the
// subflow's delivery), in submission order.
func planUnitsDoc(tx *store.Tx, flow string, rev int) (planUnitsJSON, error) {
	facts, err := unitFacts(tx, flow)
	if err != nil {
		return planUnitsJSON{}, err
	}
	its, err := items.UnitsOf(tx, flow)
	if err != nil {
		return planUnitsJSON{}, err
	}
	byItem := make(map[string]domain.Item, len(its))
	for _, it := range its {
		byItem[it.ID] = it
	}
	doc := planUnitsJSON{Flow: flow, Rev: rev, Units: make([]planUnitDoc, 0, len(facts))}
	for _, f := range facts {
		it := byItem[f.Item]
		us, _ := unitSpecOf(it)
		u := planUnitDoc{ID: f.ID, Item: f.Item, Title: f.Title, State: f.State, Held: f.Held, Repo: f.Repo, Deps: f.Deps, Inputs: f.Inputs,
			Outputs: f.Outputs, Scope: f.Scope, Claims: f.Claims, Contract: us.Contract, FixOf: f.FixOf, Dropped: us.Dropped, Brief: it.Body}
		if sp, ok := specOf(it); ok {
			if h := sp.State.Handoff; h != nil {
				u.Commit = h.Commit
			}
			if l := sp.State.Last; l != nil {
				u.Conclusion = l.Conclusion
			}
		}
		doc.Units = append(doc.Units, u)
	}
	return doc, nil
}

type obligationsDoc struct {
	Turn        string              `json:"turn"`
	Count       int                 `json:"count"`
	Truncated   int                 `json:"truncated,omitempty"`
	Unresolved  []string            `json:"unresolved,omitempty"`
	Invalid     []string            `json:"invalid,omitempty"`
	Obligations []DerivedObligation `json:"obligations"`
}

// priorFindingsDoc is prior-findings.json: the blocking findings of the latest review (the latest turn of a step that
// gates on findings_clear, kept across the turns after it, so a verify turn in between does not hide them), those of
// the previous turn when it is another, the kernel findings of the failed gates, and the previous turn's summary whole.
type priorFindingsDoc struct {
	Review   *turnFindings `json:"review,omitempty"`
	Previous *turnFindings `json:"previous,omitempty"`
	Gates    []string      `json:"gates,omitempty"`
}

type turnFindings struct {
	Turn       string     `json:"turn"`
	Step       string     `json:"step,omitempty"`
	Conclusion Conclusion `json:"conclusion,omitempty"`
	Summary    string     `json:"summary,omitempty"`
	Findings   []Finding  `json:"findings,omitempty"`
}

// priorFindings reads the prior findings of flow's next turn; nil when there are none.
func priorFindings(tx *store.Tx, sp Spec) (*priorFindingsDoc, error) {
	st := sp.State
	read := func(id string) (*turnFindings, error) {
		it, err := items.Get(tx, id)
		if notFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ts, res, _ := turnOf(it)
		if res == nil {
			return nil, nil
		}
		return &turnFindings{Turn: it.ID, Step: ts.Step, Conclusion: res.Conclusion, Summary: res.Summary, Findings: blockingFindings(res.Findings)}, nil
	}
	doc := priorFindingsDoc{Gates: st.Gates}
	var err error
	if rv := st.Review; rv != nil && rv.ReviewedTurn != "" {
		if doc.Review, err = read(rv.ReviewedTurn); err != nil {
			return nil, err
		}
	}
	if l := st.Last; l != nil && l.Turn != "" && (doc.Review == nil || doc.Review.Turn != l.Turn) {
		if doc.Previous, err = read(l.Turn); err != nil {
			return nil, err
		}
	}
	if doc.Review != nil && len(doc.Review.Findings) == 0 {
		doc.Review = nil
	}
	if doc.Review == nil && doc.Previous == nil && len(doc.Gates) == 0 {
		return nil, nil
	}
	return &doc, nil
}

// validationContext is turn t's OfflineValidationContext: the step's rules, the schemas of the kinds it produces and of
// a unit's contract, the plan's integrity checks with the material documents they and the artifact checks read
// (resolved as flow.report resolves them), the derived obligation ids, the project's repositories and the plan's units.
func (s *Service) validationContext(tx *store.Tx, flow domain.Item, sp Spec, facts Facts, t *Turn, derived []DerivedObligation, ref *ObligationsRef, unitIDs []string) (OfflineValidationContext, error) {
	vc := OfflineValidationContext{V: ValidationContextVersion, Flow: flow.ID, Turn: t.ID, Step: t.Step, Requires: sp.Requires,
		ReportSchema: s.reportSchema(sp), Repos: facts.Repos, UnitIDs: unitIDs,
		Integration: sp.Integration, FlowBases: sp.basesOf(facts.Repos)}
	vc.DecisionClasses = append(append([]domain.AskClass{}, domain.WorkClasses...), domain.AutonomyRows()...)
	if p := sp.State.Plan; p != nil {
		vc.PlanRev = p.Rev
	}
	if h := sp.State.Held; h != nil {
		vc.Held = h.Keys
	}
	vc.Waived = sp.State.waivedKeys()
	if ref != nil {
		vc.Obligations = make([]string, len(derived))
		for i, d := range derived {
			vc.Obligations[i] = d.ID
		}
	}
	if sp.Graph == nil {
		return vc, nil
	}
	step, _, _ := sp.Graph.Step(t.Step)
	vc.Pass = step.Pass
	rules, err := s.planRules(tx, flow, sp)
	if err != nil {
		return vc, err
	}
	vc.UnitContract, vc.Sources = rules.Contract, rules.Sources
	if es, ok := sp.Graph.ExpandStep(); ok {
		vc.PlanChecks = es.Expand.Checks
	}
	pk := s.packOf(sp)
	if pk == nil {
		return vc, nil
	}
	for _, kind := range step.Produces {
		mk, ok := pk.MaterialKind(kind)
		if !ok {
			continue
		}
		if vc.MaterialSchemas == nil {
			vc.MaterialSchemas = map[string]packs.MaterialKind{}
		}
		vc.MaterialSchemas[kind] = mk
		for _, raw := range mk.Checks {
			pred, err := integrity.ParsePredicate(raw)
			if err != nil {
				continue
			}
			for _, p := range []integrity.Path{pred.Left, pred.Right} {
				src := p.Source
				if src == "" || src == integrity.SourceThis || slices.Contains(step.Produces, src) || vc.Sources[src] != nil {
					continue
				}
				doc, reason, err := resolveCheckSource(tx, flow, sp, pk, src, nil)
				if err != nil {
					return vc, err
				}
				if reason == "" {
					if vc.Sources == nil {
						vc.Sources = map[string]any{}
					}
					vc.Sources[src] = doc
				}
			}
		}
	}
	return vc, nil
}
