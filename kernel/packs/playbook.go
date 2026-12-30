package packs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
)

// Playbook is a closed graph of steps the flow engine drives (Appendix C.6a, W29): declarative data checked when the
// pack loads; no code, no expressions, no change of the graph while a flow runs. A flow keeps a copy of its playbook
// from the moment it starts (spec.flow.graph), so upgrading the pack does not change flows in progress.
type Playbook struct {
	ID       string          `yaml:"id" json:"id"`
	Roles    map[string]Role `yaml:"roles" json:"roles"`
	Budget   PlaybookBudget  `yaml:"budget" json:"budget,omitzero"`
	Requires []string        `yaml:"requires" json:"requires,omitempty"`
	Steps    []Step          `yaml:"steps" json:"steps"`
}

// Role is a role of a playbook; DefaultRunner is how its turns run unless a step names a runner; it does not choose the
// executor, a role mapping does (Decision 163, §7.3). DistinctFrom are roles whose executors may not play this one in the
// same flow tree (separation of duties, §7.3): roles of this playbook or of a playbook in its static nesting tree.
type Role struct {
	DefaultRunner string   `yaml:"default_runner" json:"default_runner"`
	DistinctFrom  []string `yaml:"distinct_from" json:"distinct_from,omitempty"`
}

// PlaybookBudget are the budget defaults of the playbook's flows; zero keeps the kernel default.
type PlaybookBudget struct {
	MaxTurns    int `yaml:"max_turns" json:"max_turns,omitempty"`
	MaxAgain    int `yaml:"max_again" json:"max_again,omitempty"`
	MaxIdle     int `yaml:"max_idle" json:"max_idle,omitempty"`
	MaxParallel int `yaml:"max_parallel" json:"max_parallel,omitempty"`
}

// Step is one step; exactly one of Role (a turn step), Gate, Wait, Expand and Subflow is set.
type Step struct {
	ID          string            `yaml:"id" json:"id"`
	Role        string            `yaml:"role" json:"role,omitempty"`
	Brief       string            `yaml:"brief" json:"brief,omitempty"`
	Runner      string            `yaml:"runner" json:"runner,omitempty"`
	Effects     []string          `yaml:"effects" json:"effects,omitempty"`
	Pass        []string          `yaml:"pass" json:"pass,omitempty"`
	RoleIfSmall string            `yaml:"role_if_small" json:"role_if_small,omitempty"`
	Gate        string            `yaml:"gate" json:"gate,omitempty"`
	Wait        string            `yaml:"wait" json:"wait,omitempty"`
	Expand      *Expand           `yaml:"expand" json:"expand,omitempty"`
	Subflow     string            `yaml:"subflow" json:"subflow,omitempty"`
	On          map[string]string `yaml:"on" json:"on,omitempty"`
	// FocusMaterials are material kinds the pack declares: the kernel puts excerpts (and ids) of each at the top of
	// the step's brief (turn steps only): root basis materials, then flow/parent outputs, then project latest owned.
	FocusMaterials []string `yaml:"focus_materials" json:"focus_materials,omitempty"`
	// Produces are structured material kinds (declared in material_kinds with schema and format) this turn step
	// produces as artifacts (G3, turn steps only).
	Produces []string `yaml:"produces" json:"produces,omitempty"`
	// Obligations declares static and path-derived obligations evaluated when a turn of this step starts (N3, turn
	// steps only).
	Obligations *Obligations `yaml:"obligations,omitempty" json:"obligations,omitempty"`
}

// Obligations is a turn step's obligation declaration (N3, Appendix C.6a): static entries listed verbatim, followed by
// each entries whose closed N2 paths derive one <as>:<value> obligation per extracted scalar.
type Obligations struct {
	Static []StaticObligation `yaml:"static,omitempty" json:"static,omitempty"`
	Each   []EachObligation   `yaml:"each,omitempty" json:"each,omitempty"`
}

// StaticObligation is one fixed obligation on a turn step.
type StaticObligation struct {
	ID   string `yaml:"id" json:"id"`
	Text string `yaml:"text" json:"text"`
}

// EachObligation derives one obligation (<as>:<value>) for each scalar extracted by Path.
type EachObligation struct {
	Path string `yaml:"path" json:"path"`
	As   string `yaml:"as" json:"as"`
}

// Expand starts one unit subflow of playbook Unit per planned unit, at most MaxParallel at a time. Contract names a
// material kind of the pack with a schema: every unit's contract is checked against it. Checks are the integrity
// predicates (unique, refs, covers) the plan must hold when it is reported, materialized and amended (§7.3).
type Expand struct {
	Unit        string   `yaml:"unit" json:"unit"`
	MaxParallel int      `yaml:"max_parallel" json:"max_parallel,omitempty"`
	Contract    string   `yaml:"contract" json:"contract,omitempty"`
	Checks      []string `yaml:"checks" json:"checks,omitempty"`
}

// ExpandStep is the playbook's expand step (load check 10: at most one).
func (p *Playbook) ExpandStep() (Step, bool) {
	for _, s := range p.Steps {
		if s.Expand != nil {
			return s, true
		}
	}
	return Step{}, false
}

// Step kinds.
const (
	StepKindTurn    = "turn"
	StepKindGate    = "gate"
	StepKindWait    = "wait"
	StepKindExpand  = "expand"
	StepKindSubflow = "subflow"
)

// Pseudo-steps an on target may name: the flow is achieved, or goes to the owner for review. A step whose id is review
// takes precedence over the pseudo-step of that name; done is reserved. TargetOwnerReview is the default declined way:
// to the owner for review, whatever the steps are called.
const (
	TargetDone        = "done"
	TargetReview      = "review"
	TargetOwnerReview = ":review"
)

// Gates are the closed set of gate predicates the kernel decides (C.6a); fact_seen takes an event type after the
// colon, and artifact_valid takes a material kind produced by a step of the playbook; plan_ready holds once the flow has
// a checked plan draft or a materialized plan (only in a playbook with an expand step); stubs_clear holds when no stub
// debt (a finding reported with stub: true and not fixed since) is open in the flow or its done units.
const (
	GateSmallChange     = "small_change"
	GateFindingsClear   = "findings_clear"
	GateHasVerification = "has_verification"
	GateHasAssumptions  = "has_assumptions"
	GateHasRollback     = "has_rollback"
	GateObligationsMet  = "obligations_met"
	GatePlanReady       = "plan_ready"
	GateStubsClear      = "stubs_clear"
	GateFactSeen        = "fact_seen:"
	GateArtifactValid   = "artifact_valid:"
)

// MaxObligationIDBytes caps static obligation ids and each[].as categories at pack load time (C.6a load check 14).
const MaxObligationIDBytes = 64

// Wait step values: the release train, a source fact of a type, or a time span.
const (
	WaitReleaseTrain = "release_train"
	WaitFactPrefix   = "fact:"
	WaitTimePrefix   = "time:"
)

// Playbook caps (C.6a load check 9) and the static nesting limit of expand and subflow (load check 8).
const (
	PlaybookMaxTurns    = 100
	PlaybookMaxAgain    = 10
	PlaybookMaxIdle     = 100
	PlaybookMaxParallel = 8
	PlaybookMaxNesting  = 3
	MaxTimeWait         = 30 * 24 * time.Hour
)

// Runners a role or a step may name.
const (
	RunnerTask        = "task"
	RunnerMainSession = "main_session"
)

// ValidGate reports whether g is one of the kernel's gate predicates.
func ValidGate(g string) bool {
	switch g {
	case GateSmallChange, GateFindingsClear, GateHasVerification, GateHasAssumptions, GateHasRollback, GateObligationsMet, GatePlanReady, GateStubsClear:
		return true
	}
	if t, ok := strings.CutPrefix(g, GateFactSeen); ok {
		return t != ""
	}
	if k, ok := strings.CutPrefix(g, GateArtifactValid); ok {
		return k != ""
	}
	return false
}

// Kind is the step's kind.
func (s Step) Kind() string {
	switch {
	case s.Role != "":
		return StepKindTurn
	case s.Gate != "":
		return StepKindGate
	case s.Wait != "":
		return StepKindWait
	case s.Expand != nil:
		return StepKindExpand
	case s.Subflow != "":
		return StepKindSubflow
	}
	return ""
}

// BriefName is the prompt template of a turn step's brief (the file name with or without .md).
func (s Step) BriefName() string { return strings.TrimSuffix(s.Brief, ".md") }

// Step returns the step with id and its index.
func (p *Playbook) Step(id string) (Step, int, bool) {
	for i, s := range p.Steps {
		if s.ID == id {
			return s, i, true
		}
	}
	return Step{}, -1, false
}

// Next is where a step goes on key (C.6a defaults): advance and a gate's pass go to the next step in the list (done after
// the last); again and wait stay on the step; declined goes to review; fail without a target is "" (hand back).
func (p *Playbook) Next(id, key string) string {
	s, i, ok := p.Step(id)
	if !ok {
		return ""
	}
	if t, ok := s.On[key]; ok && t != "" {
		return t
	}
	switch key {
	case "advance", "pass":
		if i+1 < len(p.Steps) {
			return p.Steps[i+1].ID
		}
		return TargetDone
	case "again", "wait":
		return id
	case "declined":
		return TargetOwnerReview
	}
	return ""
}

// onKeys are the on keys each step kind takes.
var onKeys = map[string][]string{
	StepKindTurn:    {"advance", "again", "wait", "fail", "declined"},
	StepKindGate:    {"pass", "fail"},
	StepKindWait:    {"advance"},
	StepKindExpand:  {"advance", "again"},
	StepKindSubflow: {"advance", "fail"},
}

// ParseWaitSpan reads the span of a time:<duration> wait: a Go duration or whole days (3d), at most 30 days.
func ParseWaitSpan(s string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(s, "d"); ok {
		k, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("%q is not a duration", s)
		}
		d = time.Duration(k) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("%q is not a duration", s)
		}
	}
	if d <= 0 || d > MaxTimeWait {
		return 0, fmt.Errorf("%q must be more than zero and at most 30 days", s)
	}
	return d, nil
}

// checkPlaybookModes is load check 7: no mode field anywhere in a playbook (a playbook declares no rule mode; commands
// and scripts are refused for the whole pack by the forbidden keys).
func checkPlaybookModes(root *yaml.Node) error {
	if root == nil || len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	top := root.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value == "playbooks" {
			return findKey(top.Content[i+1], "mode")
		}
	}
	return nil
}

func findKey(n *yaml.Node, key string) error {
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if err := findKey(c, key); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return fmt.Errorf("playbooks: line %d: field %q is not allowed: a playbook declares no mode, command or script", n.Content[i].Line, key)
			}
			if err := findKey(n.Content[i+1], key); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkPlaybooks runs the load checks of C.6a on the pack's playbooks (after its prompts are read): 1 unique step ids,
// 2 on targets exist, 3 every step reachable and done reachable, 4 roles declared, 5 brief templates exist, 6 effects
// and gates in their enumerations, 8 expand and subflow name existing playbooks without self-reference and nest at
// most 3 deep, 9 budgets within the kernel caps, 11 artifacts produced, 13 path grammar and source scoping, 14
// obligations on turn steps with valid static ids, 15 distinct_from names roles of the static nesting tree and
// plan_ready is only in a playbook with an expand step. Check 7
// runs on the raw yaml (checkPlaybookModes).
func checkPlaybooks(p *Pack) error {
	byID := map[string]*Playbook{}
	unitPlaybooks := map[string]bool{}
	for i := range p.Playbooks {
		pb := &p.Playbooks[i]
		if !packName.MatchString(pb.ID) {
			return fmt.Errorf("playbooks: id %q must be lowercase letters, digits and dashes", pb.ID)
		}
		if byID[pb.ID] != nil {
			return fmt.Errorf("playbooks: duplicate id %q", pb.ID)
		}
		byID[pb.ID] = pb
		for _, s := range pb.Steps {
			if s.Expand != nil && s.Expand.Unit != "" {
				unitPlaybooks[s.Expand.Unit] = true
			}
		}
	}
	matKinds := map[string]bool{}
	for _, m := range p.MaterialKinds {
		matKinds[m.Name] = true
	}
	for i := range p.Playbooks {
		pb := &p.Playbooks[i]
		hasExpand := slices.ContainsFunc(pb.Steps, func(s Step) bool { return s.Expand != nil })
		oblScope := integrity.Scope{AllowPlan: hasExpand, AllowUnit: unitPlaybooks[pb.ID], MaterialKinds: matKinds}
		if err := checkPlaybook(p, pb, byID, oblScope); err != nil {
			return err
		}
	}
	for _, pb := range p.Playbooks {
		if _, err := nesting(pb.ID, byID, nil); err != nil {
			return err
		}
	}
	return checkDistinct(p, byID)
}

// checkDistinct is load check 15 for distinct_from: each listed role is another role, listed once, declared by the
// playbook itself, a playbook it reaches through expand or subflow, or a playbook that reaches it (run after check 8,
// so the references are acyclic).
func checkDistinct(p *Pack, byID map[string]*Playbook) error {
	refs := func(pb *Playbook) []string {
		var out []string
		for _, s := range pb.Steps {
			if s.Expand != nil {
				out = append(out, s.Expand.Unit)
			} else if s.Subflow != "" {
				out = append(out, s.Subflow)
			}
		}
		return out
	}
	// reach reports whether from reaches to through expand and subflow (depth ≤ 3 by check 8).
	var reach func(from, to string) bool
	reach = func(from, to string) bool {
		return slices.ContainsFunc(refs(byID[from]), func(r string) bool { return r == to || reach(r, to) })
	}
	for _, pb := range p.Playbooks {
		for name, r := range pb.Roles {
			for i, d := range r.DistinctFrom {
				where := "playbooks." + pb.ID + ".roles." + name + ".distinct_from"
				if d == name {
					return fmt.Errorf("%s: a role is not distinct from itself", where)
				}
				if slices.Contains(r.DistinctFrom[:i], d) {
					return fmt.Errorf("%s: %q is listed twice", where, d)
				}
				if !slices.ContainsFunc(p.Playbooks, func(o Playbook) bool {
					_, ok := o.Roles[d]
					return ok && (o.ID == pb.ID || reach(pb.ID, o.ID) || reach(o.ID, pb.ID))
				}) {
					return fmt.Errorf("%s: role %q is not declared by this playbook or one it nests with through expand or subflow", where, d)
				}
			}
		}
	}
	return nil
}

func checkPlaybook(p *Pack, pb *Playbook, byID map[string]*Playbook, oblScope integrity.Scope) error {
	where := "playbooks." + pb.ID
	if len(pb.Steps) == 0 {
		return fmt.Errorf("%s: at least one step is required", where)
	}
	for name, r := range pb.Roles {
		if r.DefaultRunner != RunnerTask && r.DefaultRunner != RunnerMainSession {
			return fmt.Errorf("%s.roles.%s: default_runner must be task or main_session", where, name)
		}
	}
	b := pb.Budget
	for _, c := range []struct {
		name   string
		v, cap int
	}{{"max_turns", b.MaxTurns, PlaybookMaxTurns}, {"max_again", b.MaxAgain, PlaybookMaxAgain}, {"max_idle", b.MaxIdle, PlaybookMaxIdle},
		{"max_parallel", b.MaxParallel, PlaybookMaxParallel}} { // 9
		if c.v < 0 || c.v > c.cap {
			return fmt.Errorf("%s.budget.%s must be 0..%d (the kernel cap)", where, c.name, c.cap)
		}
	}
	for _, g := range pb.Requires { // 6
		if !ValidGate(g) {
			return fmt.Errorf("%s.requires: %q is not a gate (small_change, findings_clear, has_verification, has_assumptions, has_rollback, obligations_met, plan_ready, fact_seen:<type>, artifact_valid:<kind>)", where, g)
		}
	}
	expands := 0
	ids := map[string]bool{}
	produced := map[string]bool{}
	oblSteps := map[string]bool{}
	for _, s := range pb.Steps { // 1
		if s.Expand != nil {
			if expands++; expands > 1 { // 10
				return fmt.Errorf("%s: at most one expand step", where)
			}
		}
		if s.ID == "" || s.ID == TargetDone {
			return fmt.Errorf("%s: step id %q is empty or reserved (done)", where, s.ID)
		}
		if ids[s.ID] {
			return fmt.Errorf("%s: duplicate step id %q", where, s.ID)
		}
		ids[s.ID] = true
		for _, k := range s.Produces {
			produced[k] = true
		}
		if s.Obligations != nil {
			oblSteps[s.ID] = true
		}
	}
	for _, s := range pb.Steps {
		if err := checkStep(p, pb, s, ids, produced, byID, oblScope); err != nil {
			return fmt.Errorf("%s.steps.%s: %w", where, s.ID, err)
		}
		if !oblScope.AllowPlan && (s.Gate == GatePlanReady || slices.Contains(s.Pass, GatePlanReady)) { // 15
			return fmt.Errorf("%s.steps.%s: plan_ready is only for a playbook with an expand step", where, s.ID)
		}
	}
	if !oblScope.AllowPlan && slices.Contains(pb.Requires, GatePlanReady) { // 15
		return fmt.Errorf("%s.requires: plan_ready is only for a playbook with an expand step", where)
	}
	for _, g := range pb.Requires { // 11, 14
		if k, ok := strings.CutPrefix(g, GateArtifactValid); ok && !produced[k] {
			return fmt.Errorf("%s.requires: artifact_valid:%s is not produced by any step of this playbook", where, k)
		}
		if g == GateObligationsMet && len(oblSteps) == 0 {
			return fmt.Errorf("%s.requires: obligations_met requires at least one step of this playbook to declare obligations", where)
		}
	}
	// 14: a gate step checking obligations_met must be preceded by a step declaring obligations.
	if slices.ContainsFunc(pb.Steps, func(s Step) bool { return s.Kind() == StepKindGate && s.Gate == GateObligationsMet }) {
		reachedFromObl := map[string]bool{}
		var q []string
		for id := range oblSteps {
			q = append(q, id)
		}
		for len(q) > 0 {
			id := q[0]
			q = q[1:]
			s, _, ok := pb.Step(id)
			if !ok {
				continue
			}
			for _, k := range onKeys[s.Kind()] {
				if k == "declined" && len(s.Effects) == 0 {
					continue
				}
				if t := pb.Next(id, k); t != "" && !reachedFromObl[t] {
					reachedFromObl[t] = true
					q = append(q, t)
				}
			}
		}
		for _, s := range pb.Steps {
			if s.Kind() == StepKindGate && s.Gate == GateObligationsMet && !reachedFromObl[s.ID] {
				return fmt.Errorf("%s.steps.%s: gate obligations_met requires a preceding step declaring obligations", where, s.ID)
			}
		}
	}
	// 3: every step reachable from the first, and done reachable.
	seen := map[string]bool{pb.Steps[0].ID: true}
	queue := []string{pb.Steps[0].ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		s, _, ok := pb.Step(id)
		if !ok {
			continue
		}
		for _, k := range onKeys[s.Kind()] {
			if k == "declined" && len(s.Effects) == 0 { // only a declared effect can be declined
				continue
			}
			if t := pb.Next(id, k); t != "" && !seen[t] {
				seen[t] = true
				queue = append(queue, t)
			}
		}
	}
	for _, s := range pb.Steps {
		if !seen[s.ID] {
			return fmt.Errorf("%s: step %q cannot be reached from the first step", where, s.ID)
		}
	}
	if !seen[TargetDone] {
		return fmt.Errorf("%s: no path reaches done", where)
	}
	return nil
}

func checkStep(p *Pack, pb *Playbook, s Step, ids, produced map[string]bool, byID map[string]*Playbook, oblScope integrity.Scope) error {
	n := 0
	for _, set := range []bool{s.Role != "", s.Gate != "", s.Wait != "", s.Expand != nil, s.Subflow != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("a step is exactly one of role, gate, wait, expand and subflow")
	}
	kind := s.Kind()
	if kind != StepKindTurn && (s.Brief != "" || s.Runner != "" || len(s.Effects) > 0 || len(s.Pass) > 0 || s.RoleIfSmall != "" || len(s.FocusMaterials) > 0 || len(s.Produces) > 0 || s.Obligations != nil) {
		return fmt.Errorf("brief, runner, effects, pass, role_if_small, focus_materials, produces and obligations are only for turn steps")
	}
	for k, t := range s.On { // 2
		if !slices.Contains(onKeys[kind], k) {
			return fmt.Errorf("on.%s is not an on key of a %s step (%s)", k, kind, strings.Join(onKeys[kind], ", "))
		}
		if t != TargetDone && t != TargetReview && !ids[t] {
			return fmt.Errorf("on.%s: target %q is not a step, done or review", k, t)
		}
	}
	switch kind {
	case StepKindTurn:
		for _, r := range []string{s.Role, s.RoleIfSmall} { // 4
			if _, ok := pb.Roles[r]; r != "" && !ok {
				return fmt.Errorf("role %q is not declared in roles", r)
			}
		}
		if s.Runner != "" && s.Runner != RunnerTask && s.Runner != RunnerMainSession {
			return fmt.Errorf("runner must be task or main_session")
		}
		if s.Brief == "" {
			return fmt.Errorf("a turn step needs a brief template")
		}
		if _, ok := p.Prompts[s.BriefName()]; !ok { // 5
			return fmt.Errorf("brief %q not found in prompts/", s.Brief)
		}
		for _, e := range s.Effects { // 6
			if !domain.AskClass(e).Effect() {
				return fmt.Errorf("effect %q is not one of the 10 effect classes", e)
			}
		}
		for _, g := range s.Pass {
			if !ValidGate(g) {
				return fmt.Errorf("pass: %q is not a gate", g)
			}
			if k, ok := strings.CutPrefix(g, GateArtifactValid); ok && !produced[k] { // 11
				return fmt.Errorf("pass: artifact_valid:%s is not produced by any step of this playbook", k)
			}
			if g == GateObligationsMet && s.Obligations == nil { // 14
				return fmt.Errorf("pass: obligations_met requires this step to declare obligations")
			}
		}
		for i, k := range s.FocusMaterials {
			if !slices.ContainsFunc(p.MaterialKinds, func(m MaterialKind) bool { return m.Name == k }) {
				return fmt.Errorf("focus_materials: %q is not a material kind this pack declares in material_kinds", k)
			}
			if slices.Contains(s.FocusMaterials[:i], k) {
				return fmt.Errorf("focus_materials: %q is listed twice", k)
			}
		}
		for i, k := range s.Produces { // 11
			mk, ok := p.MaterialKind(k)
			if !ok {
				return fmt.Errorf("produces: %q is not a material kind this pack declares in material_kinds", k)
			}
			if slices.Contains(s.Produces[:i], k) {
				return fmt.Errorf("produces: %q is listed twice", k)
			}
			if mk.Schema == nil {
				return fmt.Errorf("produces: material kind %q must declare a schema", k)
			}
			if mk.Format == "" {
				return fmt.Errorf("produces: material kind %q must declare a format (json, yaml or front_matter)", k)
			}
		}
		if s.Obligations != nil { // 13, 14
			if err := checkObligations(s.Obligations, oblScope); err != nil {
				return err
			}
		}
	case StepKindGate:
		if !ValidGate(s.Gate) {
			return fmt.Errorf("gate %q is not a gate (small_change, findings_clear, has_verification, has_assumptions, has_rollback, obligations_met, plan_ready, fact_seen:<type>, artifact_valid:<kind>)", s.Gate)
		}
		if k, ok := strings.CutPrefix(s.Gate, GateArtifactValid); ok && !produced[k] { // 11
			return fmt.Errorf("gate: artifact_valid:%s is not produced by any step of this playbook", k)
		}
	case StepKindWait:
		switch {
		case s.Wait == WaitReleaseTrain:
		case strings.HasPrefix(s.Wait, WaitFactPrefix) && len(s.Wait) > len(WaitFactPrefix):
		case strings.HasPrefix(s.Wait, WaitTimePrefix):
			if _, err := ParseWaitSpan(strings.TrimPrefix(s.Wait, WaitTimePrefix)); err != nil {
				return fmt.Errorf("wait: %w", err)
			}
		default:
			return fmt.Errorf("wait %q must be release_train, fact:<event type> or time:<duration>", s.Wait)
		}
	case StepKindExpand:
		if s.Expand.MaxParallel < 0 || s.Expand.MaxParallel > PlaybookMaxParallel { // 9
			return fmt.Errorf("expand.max_parallel must be 0..%d (the kernel cap)", PlaybookMaxParallel)
		}
		if byID[s.Expand.Unit] == nil { // 8
			return fmt.Errorf("expand.unit: playbook %q is not in this pack", s.Expand.Unit)
		}
		if c := s.Expand.Contract; c != "" && !slices.ContainsFunc(p.MaterialKinds, func(m MaterialKind) bool { return m.Name == c && m.Schema != nil }) { // 10
			return fmt.Errorf("expand.contract: %q is not a material kind this pack declares with a schema", c)
		}
		if t, ok := s.On["again"]; ok { // 10: parked defects go to an increment turn (G2)
			if ts, _, found := pb.Step(t); !found || ts.Kind() != StepKindTurn {
				return fmt.Errorf("on.again: %q must be a turn step (the increment turn that handles parked defects)", t)
			}
		}
		scope := integrity.Scope{AllowPlan: true, MaterialKinds: map[string]bool{}}
		for _, m := range p.MaterialKinds {
			scope.MaterialKinds[m.Name] = true
		}
		for _, raw := range s.Expand.Checks { // 13
			pred, err := integrity.ParsePredicate(raw)
			if err == nil {
				err = integrity.ValidatePredicate(pred, scope)
			}
			if err != nil {
				return fmt.Errorf("expand.checks: %w", err)
			}
		}
	case StepKindSubflow:
		if byID[s.Subflow] == nil { // 8
			return fmt.Errorf("subflow: playbook %q is not in this pack", s.Subflow)
		}
	}
	return nil
}

// checkObligations runs load checks 13 and 14 on a turn step's obligations declaration.
func checkObligations(ob *Obligations, scope integrity.Scope) error {
	if len(ob.Static) == 0 && len(ob.Each) == 0 {
		return fmt.Errorf("obligations: at least one static or each entry is required")
	}
	seen := map[string]bool{}
	for _, st := range ob.Static {
		if st.ID == "" || hasSpaceOrControl(st.ID) {
			return fmt.Errorf("obligations.static: id %q must be non-empty without whitespace or control characters", st.ID)
		}
		if len(st.ID) > MaxObligationIDBytes {
			return fmt.Errorf("obligations.static: id %q exceeds %d bytes", st.ID, MaxObligationIDBytes)
		}
		if seen[st.ID] {
			return fmt.Errorf("obligations.static: duplicate id %q", st.ID)
		}
		seen[st.ID] = true
		if strings.TrimSpace(st.Text) == "" {
			return fmt.Errorf("obligations.static: %q needs non-empty text", st.ID)
		}
	}
	for _, e := range ob.Each {
		if !validObligationAs(e.As) {
			return fmt.Errorf("obligations.each: as %q must be 1..%d ASCII letters, digits, _ or - (starting with a letter or digit)", e.As, MaxObligationIDBytes)
		}
		p, err := integrity.ParsePath(e.Path)
		if err != nil {
			return fmt.Errorf("obligations.each: %w", err)
		}
		if err := integrity.ValidatePath(p, scope); err != nil {
			return fmt.Errorf("obligations.each: %w", err)
		}
	}
	return nil
}

func hasSpaceOrControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func validObligationAs(s string) bool {
	if len(s) == 0 || len(s) > MaxObligationIDBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if i > 0 && !alnum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// nesting is the static depth of a playbook through its expand and subflow steps (load check 8); a playbook that
// reaches itself is refused.
func nesting(id string, byID map[string]*Playbook, path []string) (int, error) {
	if slices.Contains(path, id) {
		return 0, fmt.Errorf("playbooks.%s: refers to itself through %s", id, strings.Join(append(path, id), " → "))
	}
	path = append(path, id)
	depth := 1
	for _, s := range byID[id].Steps {
		ref := s.Subflow
		if s.Expand != nil {
			ref = s.Expand.Unit
		}
		if ref == "" {
			continue
		}
		d, err := nesting(ref, byID, path)
		if err != nil {
			return 0, err
		}
		depth = max(depth, d+1)
	}
	if depth > PlaybookMaxNesting {
		return 0, fmt.Errorf("playbooks.%s: expand and subflow nest %d deep, more than %d", id, depth, PlaybookMaxNesting)
	}
	return depth, nil
}

// Playbook returns the pack's playbook with id.
func (p *Pack) Playbook(id string) (*Playbook, bool) {
	for i := range p.Playbooks {
		if p.Playbooks[i].ID == id {
			return &p.Playbooks[i], true
		}
	}
	return nil, false
}

// PlaybookRoles is the sorted set of role names the playbooks of ps declare: the roles a role_executor mapping can name
// (§6.17). A mapping may still name a role no loaded pack declares (a pack not yet installed); this only lists the
// known ones.
func PlaybookRoles(ps []*Pack) []string {
	out := []string{}
	for _, p := range ps {
		for _, pb := range p.Playbooks {
			for r := range pb.Roles {
				out = append(out, r)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// AutomationPresets returns the automation presets declared by ps, sorted by pack name and preset id.
func AutomationPresets(ps []*Pack) []AutomationPreset {
	type tagged struct {
		pack   string
		preset AutomationPreset
	}
	var all []tagged
	for _, p := range ps {
		for _, pr := range p.AutomationPresets {
			all = append(all, tagged{pack: p.Name, preset: pr})
		}
	}
	slices.SortFunc(all, func(a, b tagged) int {
		if a.pack != b.pack {
			return strings.Compare(a.pack, b.pack)
		}
		return strings.Compare(a.preset.ID, b.preset.ID)
	})
	out := make([]AutomationPreset, len(all))
	for i, x := range all {
		out[i] = x.preset
	}
	return out
}
