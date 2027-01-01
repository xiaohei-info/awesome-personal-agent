package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

func conflict(why, next string) *domain.Error { return domain.NewError(domain.CodeConflict, why, next) }

func decode(in json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad input: " + err.Error())
	}
	return nil
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// itemObject is the authorization object of a command on an item; every field comes from the ledger.
func itemObject(tx *store.Tx, id string) (authz.Object, domain.Item, error) {
	if blank(id) {
		return authz.Object{}, domain.Item{}, invalid("id is required")
	}
	it, err := items.Get(tx, id)
	if err != nil {
		return authz.Object{}, it, err
	}
	return authz.Object{ID: it.ID, Assignee: it.Assignee, Kind: string(it.Kind), Project: it.Project}, it, nil
}

// ---- flow.start ----

type startIn struct {
	Item        string            `json:"item"`
	Playbook    string            `json:"playbook,omitempty"`
	Coordinator string            `json:"coordinator,omitempty"`
	Until       string            `json:"until,omitempty"`
	Budget      *budgetIn         `json:"budget,omitempty"`
	Autonomy    map[string]string `json:"autonomy,omitempty"`
	Subjects    []string          `json:"subjects,omitempty"`
	Cadence     string            `json:"cadence,omitempty"`
	Launch      *Launch           `json:"launch,omitempty"`
	// Base and Bases are the base branches named for the flow (chooseBases); POST /flows sends Bases as ResolveBases
	// returned them, looked up. A repository not named takes its own base branch, unchecked when no caller looked it up.
	Base  string            `json:"base,omitempty"`
	Bases map[string]string `json:"bases,omitempty"`
	// RoleExecutor maps playbook roles (including roles of child playbooks reachable via expand/subflow) to executor
	// pools for this flow only (spec.flow.role_executor): it takes precedence over the project and global mappings; a
	// role not named here resolves from them, and one mapped nowhere refuses the start (checkRoles).
	RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
	Origin       string                         `json:"origin,omitempty"` // rule: set by the start_flow action only
	Reason       string                         `json:"reason,omitempty"`
}

// roleExecutorIDs are the executors of a start's role_executor, trimmed, each once, in order: the executors checked
// against the project's allowed executors (exit code 21, §14.7).
func roleExecutorIDs(m map[string]domain.ExecutorPool) []string {
	var ids []string
	for _, pool := range m {
		for _, e := range pool.Executors() {
			if e = strings.TrimSpace(e); e != "" && !slices.Contains(ids, e) {
				ids = append(ids, e)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

// reachable returns root and the child playbooks of the same pack reachable through expand or subflow steps: the
// playbooks one start runs, whose roles flow.start can bind (e.g. unit-delivery) and requires to be mapped.
func (s *Service) reachable(packRef string, root *packs.Playbook) ([]*packs.Playbook, error) {
	pbPack, _, _ := strings.Cut(packRef, "@")
	all := []*packs.Playbook{root}
	for i := 0; i < len(all); i++ {
		for _, st := range all[i].Steps {
			ref := st.Subflow
			if st.Expand != nil {
				ref = st.Expand.Unit
			}
			if ref == "" || slices.ContainsFunc(all, func(p *packs.Playbook) bool { return p.ID == ref }) {
				continue
			}
			_, child, err := s.playbook(pbPack + "/" + ref)
			if err != nil {
				return nil, err
			}
			all = append(all, child)
		}
	}
	return all, nil
}

// checkRoles refuses the start of a playbook flow unless every role of its playbook and of the playbooks it runs as
// units or subflows is mapped to an executor that can take the role's turns (Decision 163, §7.3): the same check each
// turn's start makes, so a flow never starts on an executor nobody chose. One error names every role at fault.
func (s *Service) checkRoles(tx *store.Tx, sp Spec, pol policy.Policy, proj *domain.Project) error {
	pbs, err := s.reachable(sp.Pack, sp.Graph)
	if err != nil {
		return err
	}
	missing, broken := map[string]bool{}, map[string]string{}
	for i, pb := range pbs {
		cwd := ""
		if i == 0 { // units and subflows do not take the flow's launch options
			cwd = sp.Launch.CwdMode
		}
		for role := range pb.Roles {
			pool := RolePool(sp, pol, proj, role).Executors()
			if len(pool) == 0 {
				missing[role] = true
				continue
			}
			for _, runner := range roleRunners(pb, role) {
				var why []string
				for _, e := range pool {
					refused, err := s.o.Starter.TurnRefusal(tx, pol, e, runner, cwd, proj)
					if err != nil {
						return err
					}
					if refused == nil {
						why = nil
						break
					}
					why = append(why, refused.Detail)
				}
				if len(why) > 0 {
					broken[role] = strings.Join(why, "; ")
				}
			}
		}
	}
	if len(missing)+len(broken) == 0 {
		return nil
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "no executor is configured for: "+strings.Join(slices.Sorted(maps.Keys(missing)), ", "))
	}
	for _, role := range slices.Sorted(maps.Keys(broken)) {
		parts = append(parts, "no executor of role "+role+" can run ("+broken[role]+")")
	}
	e := conflict("playbook "+sp.Playbook+" needs a working executor for each of its roles; "+strings.Join(parts, "; "),
		"bind each role with --role <role>=<executor> (role_executor in POST /flows), or map it in the project's or the global role_executor settings; executors: apa executors")
	if len(missing) > 0 {
		e.Reason = ReasonRoleUnbound
	}
	return e
}

type budgetIn struct {
	MaxTurns       *int       `json:"max_turns,omitempty"`
	MaxAgain       *int       `json:"max_again,omitempty"`
	MaxIdle        *int       `json:"max_idle,omitempty"`
	MaxParallel    *int       `json:"max_parallel,omitempty"`
	Deadline       *time.Time `json:"deadline,omitempty"`
	TurnTimeoutSec *int       `json:"turn_timeout_sec,omitempty"`
	// MaxFixes and MaxFixesPerUnit override the fix budgets (G2); 0 keeps the default.
	MaxFixes        *int `json:"max_fixes,omitempty"`
	MaxFixesPerUnit *int `json:"max_fixes_per_unit,omitempty"`
}

// notFlows are kinds the kernel already moves itself: a delegation follows its parent, a brief its pack, a turn and a
// plan unit their flow.
var notFlows = map[domain.Kind]bool{domain.KindDelegation: true, domain.KindBrief: true, domain.KindFlowTurn: true, domain.KindFlowUnit: true, domain.KindGoalRound: true}

// coordinatorOf resolves the coordinator executor: empty or "main" is the main executor (§6.17).
func coordinatorOf(pol policy.Policy, c string) string {
	if c == "" || c == "main" {
		return pol.MainExecutor
	}
	return c
}

// spec is spec.flow of a flow to start: a playbook flow pins a copy of the playbook (its pack version) with its budget
// defaults; a coordinator flow names its coordinator and needs a criterion. proj is the item's project, nil without one.
func (s *Service) spec(v startIn, pol policy.Policy, proj *domain.Project) (Spec, error) {
	sp := Spec{V: 1, Budget: Budget{MaxTurns: DefaultMaxTurns, MaxAgain: DefaultMaxAgain, MaxIdle: DefaultMaxIdle, MaxParallel: DefaultMaxParallel},
		State: State{Step: StepTurn, Gen: 1}}
	switch {
	case v.Playbook != "" && v.Coordinator != "":
		return sp, invalid("give either playbook or coordinator, not both")
	case v.Playbook != "":
		pk, pb, err := s.playbook(v.Playbook)
		if err != nil {
			return sp, err
		}
		sp = playbookSpec(pk, pb)
		sp.StrictRoles = true
		if slices.ContainsFunc(sp.Graph.Steps, func(st packs.Step) bool { return st.Expand != nil }) {
			sp.Integration = IntegrationBranch(v.Item)
		}
		if strings.TrimSpace(v.Cadence) != "" {
			return sp, invalid("cadence is only for coordinator flows")
		}
	default:
		sp.Driver, sp.Coordinator = DriverCoordinator, coordinatorOf(pol, v.Coordinator)
		if sp.Coordinator == "" {
			return sp, conflict("no coordinator: the main executor is not set", "pick one with --coordinator <executor>, or set the main executor under Settings › Agent")
		}
	}
	if len(v.RoleExecutor) > 0 {
		if sp.Driver != DriverPlaybook {
			return sp, invalid("role_executor is only for playbook flows")
		}
		pbs, err := s.reachable(sp.Pack, sp.Graph)
		if err != nil {
			return sp, err
		}
		allowed := map[string]bool{}
		for _, pb := range pbs {
			for role := range pb.Roles {
				allowed[role] = true
			}
		}
		sp.RoleExecutor = map[string]domain.ExecutorPool{}
		for role, pool := range v.RoleExecutor {
			if !allowed[role] {
				return sp, invalid("role_executor: " + strconv.Quote(role) + " is not a role of playbook " + sp.Playbook + " (roles: " + strings.Join(slices.Sorted(maps.Keys(allowed)), ", ") + ")")
			}
			norm := pool.Normalized()
			if why := norm.Check(); why != "" {
				return sp, invalid("role_executor: role " + strconv.Quote(role) + " " + why)
			}
			sp.RoleExecutor[role] = norm
		}
	}
	sp.Until, sp.Cadence, sp.Autonomy, sp.Origin = strings.TrimSpace(v.Until), strings.TrimSpace(v.Cadence), v.Autonomy, v.Origin
	var repos []domain.Repo
	if proj != nil {
		repos = proj.Repos
	}
	bases, err := chooseBases(repos, v.Base, v.Bases)
	if err != nil {
		return sp, err
	}
	sp.setBases(repos, bases)
	if sp.Until == "" && sp.Driver == DriverCoordinator {
		return sp, invalid("until is required: say what counts as achieved")
	}
	if utf8.RuneCountInString(sp.Until) > MaxSummary {
		return sp, invalid("until is longer than 4000 characters")
	}
	if sp.Cadence != "" {
		if _, err := clock.ParseSchedule(sp.Cadence); err != nil {
			return sp, invalid("cadence: " + err.Error())
		}
	}
	if b := v.Budget; b != nil {
		set := func(dst *int, p *int, lo, hi int, name string) error {
			if p == nil {
				return nil
			}
			if *p < lo || *p > hi {
				return invalid(fmt.Sprintf("budget.%s (%d) is out of range [%d, %d]", name, *p, lo, hi))
			}
			*dst = *p
			return nil
		}
		for _, e := range []error{set(&sp.Budget.MaxTurns, b.MaxTurns, 1, MaxTurnsCap, "max_turns"), set(&sp.Budget.MaxAgain, b.MaxAgain, 0, MaxAgainCap, "max_again"),
			set(&sp.Budget.MaxIdle, b.MaxIdle, 0, MaxTurnsCap, "max_idle"), set(&sp.Budget.MaxParallel, b.MaxParallel, 1, MaxParallelCap, "max_parallel"),
			set(&sp.Budget.TurnTimeoutSec, b.TurnTimeoutSec, 0, 1<<30, "turn_timeout_sec"), set(&sp.Budget.MaxFixes, b.MaxFixes, 0, MaxFixesCap, "max_fixes"),
			set(&sp.Budget.MaxFixesPerUnit, b.MaxFixesPerUnit, 0, MaxFixesPerUnitCap, "max_fixes_per_unit")} {
			if e != nil {
				return sp, e
			}
		}
		sp.Budget.Deadline = b.Deadline
	}
	if sp.Budget.MaxIdle == 0 && sp.Cadence == "" {
		return sp, invalid("budget.max_idle 0 (never hand back on idle turns) is only for flows with a cadence")
	}
	if v.Launch != nil {
		if v.Launch.CwdMode != "" && v.Launch.CwdMode != "project_checkout" && v.Launch.CwdMode != "run_dir" {
			return sp, invalid("launch.cwd_mode must be project_checkout or run_dir")
		}
		sp.Launch = Launch{ReuseSession: v.Launch.ReuseSession, CwdMode: v.Launch.CwdMode}
	}
	if err := policy.CheckAutonomyRows("autonomy", v.Autonomy); err != nil {
		return sp, invalid(err.Error())
	}
	return sp, nil
}

func (s *Service) start() command.Spec {
	parse := func(in json.RawMessage) (startIn, error) {
		var v startIn
		return v, decode(in, &v)
	}
	loosens := func(tx *store.Tx, v startIn) (bool, error) {
		_, pol, err := policy.Current(tx)
		if err != nil || len(v.Autonomy) == 0 {
			return false, err
		}
		it, err := items.Get(tx, v.Item)
		if err != nil {
			return false, err
		}
		rows, err := projectRows(tx, it.Project)
		if err != nil {
			return false, err
		}
		return decisions.CheckTighten(pol, rows, v.Autonomy) != nil, nil
	}
	// KeepVersion: the start writes one item event for spec.flow and one per new subject key, and bumps the item for each.
	return command.Spec{Name: "flow.start", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, KeepVersion: true,
		// A flow-level override that loosens a row is the owner's alone (§7.2): an Agent gets 20, the owner re-enters the password.
		GroupFor: func(tx *store.Tx, _ command.Caller, _ authz.Object, in json.RawMessage) (authz.Group, error) {
			v, err := parse(in)
			if err != nil {
				return "", err
			}
			if l, err := loosens(tx, v); err != nil || l {
				return authz.GroupOwner, err
			}
			return authz.GroupOrganize, nil
		},
		Actions: func(tx *store.Tx, c command.Caller, o authz.Object, in json.RawMessage) []authz.Action {
			if v, err := parse(in); err == nil && v.Playbook != "" && len(v.RoleExecutor) == 0 { // Validate checks the pools' executors (checkRoles)
				return []authz.Action{authz.ActionUpdateOwn}
			}
			return []authz.Action{authz.ActionUpdateOwn, authz.ActionRunnerTask} // the coordinator must be allowed in the project (exit 21)
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, it, err := itemObject(tx, v.Item)
			if err != nil {
				return o, err
			}
			_, pol, err := policy.Current(tx)
			if err != nil {
				return o, err
			}
			if v.Playbook == "" {
				o.Executor = coordinatorOf(pol, v.Coordinator)
			} else {
				o.Followers = roleExecutorIDs(v.RoleExecutor) // the flow's own role executors are checked like a coordinator
			}
			if it.Project != "" {
				p, err := projects.Get(tx, it.Project)
				if err != nil {
					return o, err
				}
				o.ProjectInfo = &p
			}
			return o, nil
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			it, err := items.Get(tx, v.Item)
			if err != nil {
				return err
			}
			switch {
			case notFlows[it.Kind]:
				return invalid("a " + string(it.Kind) + " item cannot become a flow")
			case it.Phase == domain.PhaseProposed || it.Phase.Terminal():
				return conflict("only an accepted, unfinished item can become a flow (phase is "+string(it.Phase)+")", "accept or reopen the item first")
			case it.Phase == domain.PhaseNeedsInput: // its open question would stay behind, unanswered, under the flow
				return conflict("the item waits for an answer to its question", "answer the question first, then start the flow")
			case items.IsFlow(it):
				return conflict("the item is already a flow", "read it with apa flow show")
			}
			_, pol, err := policy.Current(tx)
			if err != nil {
				return err
			}
			proj, err := projectOf(tx, it)
			if err != nil {
				return err
			}
			sp, err := s.spec(v, pol, proj)
			if err != nil {
				return err
			}
			for _, k := range v.Subjects {
				if blank(k) {
					return invalid("subjects must not be blank")
				}
			}
			for _, e := range roleExecutorIDs(sp.RoleExecutor) {
				if _, ok, err := executors.Get(tx, e); err != nil {
					return err
				} else if !ok {
					return conflict("role_executor: executor "+e+" is not in the executor list", "pick one from apa executors")
				}
			}
			if sp.Driver != DriverCoordinator {
				return s.checkRoles(tx, sp, pol, proj)
			}
			if _, ok, err := executors.Get(tx, sp.Coordinator); err != nil {
				return err
			} else if !ok {
				return conflict("coordinator "+sp.Coordinator+" is not in the executor list", "pick one from apa executors")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			_, pol, err := policy.Current(c.Tx)
			if err != nil {
				return nil, err
			}
			if c.Caller.Level != authz.LevelWeb && c.Caller.Actor.Type != domain.ActorSystem {
				it, err := items.Get(c.Tx, v.Item)
				if err != nil {
					return nil, err
				}
				rows, err := projectRows(c.Tx, it.Project)
				if err != nil {
					return nil, err
				}
				if err := decisions.CheckTighten(pol, rows, v.Autonomy); err != nil {
					return nil, err
				}
			}
			if v.Origin != "" && c.Caller.Actor.Via != domain.ViaRule && c.Caller.Actor.Type != domain.ActorSystem {
				v.Origin = "" // only a rule's start_flow marks a flow as rule-started
			}
			cur, err := items.Get(c.Tx, v.Item)
			if err != nil {
				return nil, err
			}
			proj, err := projectOf(c.Tx, cur)
			if err != nil {
				return nil, err
			}
			sp, err := s.spec(v, pol, proj)
			if err != nil {
				return nil, err
			}
			sp.Depth = c.ChainDepth
			if err := seedFacts(c.Tx, cur, v.Subjects, &sp); err != nil {
				return nil, err
			}
			// Revise moves a waiting item to open and drops its own wait timer; the phase change is an event of its own.
			before, it, snap, err := items.Revise(c.Tx, v.Item, "flow.start", c.Now(), func(it *domain.Item) error {
				it.Spec, err = withSpec(it.Spec, "flow", sp)
				it.Phase, it.WaitingOn = domain.PhaseOpen, nil
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := command.Bump(c.Tx, it.ID); err != nil {
				return nil, err
			}
			typ := domain.EvItemUpdated
			if before.Phase != it.Phase {
				typ = domain.EvItemPhaseChanged
			}
			if _, err := c.Emit(domain.Event{Type: typ, Object: it.ID, Reason: "flow started", Payload: snap}); err != nil {
				return nil, err
			}
			for _, k := range v.Subjects { // the subject keys: later source events with one of them attach to the flow (§9.4)
				b, added, err := items.RelateKey(c.Tx, it.ID, items.Correlation{Key: strings.TrimSpace(k)}, c.Now())
				if err != nil {
					return nil, err
				}
				if added {
					if _, err := command.Bump(c.Tx, it.ID); err != nil {
						return nil, err
					}
					if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: it.ID, Reason: "flow subject " + k, Payload: b}); err != nil {
						return nil, err
					}
				}
			}
			if err := emitFlow(c, domain.EvFlowStarted, it.ID, reasonOr(v.Reason, "flow started"), map[string]any{"driver": sp.Driver,
				"coordinator": sp.Coordinator, "playbook": sp.Playbook, "pack": sp.Pack, "until": sp.Until, "cadence": sp.Cadence, "budget": sp.Budget,
				"subjects": v.Subjects}); err != nil {
				return nil, err
			}
			return map[string]any{"id": it.ID, "flow": sp}, nil
		}}
}

func projectRows(tx *store.Tx, project string) (map[string]string, error) {
	if project == "" {
		return nil, nil
	}
	p, err := projects.Get(tx, project)
	var de *domain.Error
	switch {
	case err == nil:
		return p.Autonomy, nil
	case errors.As(err, &de) && de.Code == domain.CodeNotFound:
		return nil, nil
	}
	return nil, err
}

func reasonOr(r, def string) string {
	if blank(r) {
		return def
	}
	return r
}

func emitFlow(c *command.Ctx, typ, flow, reason string, payload map[string]any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: typ, Object: flow, Reason: reason, Payload: b})
	return err
}

// ---- flow.report and flow.turn_ended ----

type reportIn struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Reason string          `json:"reason,omitempty"`
}

// turnObject is the authorization object of a turn receipt: the turn item, assigned to its executor. Only the Agent of
// the turn's executor passes the receipt check below (exit code 4, not_turn_executor).
func turnObject(tx *store.Tx, id string) (authz.Object, error) {
	o, it, err := itemObject(tx, id)
	if err != nil {
		return o, err
	}
	if it.Kind != domain.KindFlowTurn {
		return o, invalid(id + " is not a flow turn")
	}
	return o, nil
}

// notTurnExecutor is the refusal of a receipt or permit from someone other than the turn's executor.
func notTurnExecutor() error {
	e := domain.NewError(domain.CodePermissionDenied, "only the Agent of the turn's executor can do this", "do not retry")
	e.Reason = "not_turn_executor"
	return e
}

// checkTurnCaller: the Web owner and the kernel always pass; an Agent must belong to the turn's executor (§6.6 of the
// W29 design). A key bound to the executor id is that executor; otherwise the key's Agent must be the executor's Agent.
func checkTurnCaller(tx *store.Tx, c command.Caller, turn domain.Item) error {
	if c.Level == authz.LevelWeb || c.Actor.Type == domain.ActorSystem || c.Actor.Principal == turn.Assignee {
		return nil
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	t, err := executors.Resolve(tx, pol, executors.Want{Executor: turn.Assignee, Source: executors.SourceExplicit, Runner: executors.RunnerMainSession})
	if err != nil {
		return err
	}
	if t.Key != "" && t.Key == c.Agent() {
		return nil
	}
	return notTurnExecutor()
}

// resultInvalid refuses a turn result (exit code 6, result_invalid); the turn stays open.
func resultInvalid(why string) error {
	e := domain.NewError(domain.CodeConflict, "turn result: "+why, "fix the result and report it again; the turn stays open")
	e.Reason = "result_invalid"
	return e
}

// CheckResult validates a turn result against the contract (§7.3): exit code 6 on anything invalid or missing (the
// first problem checkResult finds).
func CheckResult(raw json.RawMessage) (Result, error) {
	r, errs := checkResult(raw)
	if len(errs) > 0 {
		return r, errs[0]
	}
	return r, nil
}

// checkResult validates a turn result against the contract (§7.3) and returns every problem it finds, in order: none
// past decodeResult's when the result cannot be read at all.
func checkResult(raw json.RawMessage) (Result, []error) {
	r, err := decodeResult(raw)
	if err != nil {
		return r, []error{err}
	}
	return r, checkFields(r)
}

// decodeResult reads a turn result: one JSON object of known fields within the size limits, null for a field not given
// (ResultSchema) and a unit's contract possibly as JSON text (jsonschema.FromText).
func decodeResult(raw json.RawMessage) (Result, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return Result{}, resultInvalid("must be a JSON object")
	}
	if _, old := top["units"]; old {
		return Result{}, resultInvalid("units is replaced by plan: report {\"plan\": {\"units\": [...]}}")
	}
	attach := len(top["plan"]) + len(top["plan_delta"]) + len(top["obligations"])
	if rawArts := bytes.TrimSpace(top["artifacts"]); len(rawArts) > 0 && !bytes.Equal(rawArts, []byte("null")) {
		var arts []map[string]json.RawMessage
		if json.Unmarshal(rawArts, &arts) == nil {
			for _, a := range arts {
				attach += len(a["content"])
			}
		}
	}
	if attach > MaxAttachBytes {
		return Result{}, resultInvalid("attachments (plan, plan_delta, artifacts content and obligations) are larger than 2 MB")
	}
	if len(raw)-attach > MaxResultBytes {
		return Result{}, resultInvalid("larger than 64 KB besides attachments")
	}
	var r Result
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, resultInvalid(err.Error())
	}
	if p := r.Plan; p != nil {
		for i := range p.Units {
			p.Units[i].Contract = jsonschema.FromText(p.Units[i].Contract)
		}
	}
	if d := r.PlanDelta; d != nil {
		for i := range d.Ops {
			d.Ops[i].Contract = jsonschema.FromText(d.Ops[i].Contract)
		}
	}
	return r, nil
}

// checkFields checks the fields of a decoded turn result against the contract and returns every problem it finds.
// flow.report (through checkResult) and the offline check (ValidateOffline) share it.
func checkFields(r Result) []error {
	var errs []error
	bad := func(why string) { errs = append(errs, resultInvalid(why)) }
	if blank(r.Summary) {
		bad("summary is required")
	}
	if utf8.RuneCountInString(r.Summary) > MaxSummary {
		bad("summary is longer than 4000 characters")
	}
	if p := r.Plan; p != nil && (p.Blob != "" || p.Digest != "" || p.Bytes != 0 || len(p.Units) == 0) {
		bad("plan needs units, and only units")
	}
	if len(r.Artifacts) > MaxArtifacts {
		bad("at most 8 artifacts")
	}
	artKinds := map[string]bool{}
	for _, a := range r.Artifacts {
		if blank(a.Kind) || artKinds[a.Kind] {
			bad("every artifact needs a unique kind")
		}
		artKinds[a.Kind] = true
		if a.Material != "" || a.State != "" || a.Valid || a.Error != "" || a.Blob != "" || a.Digest != "" || a.Bytes != 0 {
			bad("artifact " + a.Kind + ": give only kind and either content or revision")
		}
		if hasContent, hasRev := a.Content != "", !blank(a.Revision); hasContent == hasRev {
			bad("artifact " + a.Kind + ": give either content or revision, not both")
		}
	}
	if r.ObligationsBlob != nil || r.ObligationsVerdict != nil {
		bad("obligations_blob and obligations_verdict are set by the kernel")
	}
	if len(r.Obligations) > MaxObligations {
		bad(fmt.Sprintf("at most %d obligation answers", MaxObligations))
	}
	oblIDs := make(map[string]bool, len(r.Obligations))
	for _, o := range r.Obligations {
		if blank(o.ID) || oblIDs[o.ID] {
			bad("every obligation answer needs a unique id")
		}
		oblIDs[o.ID] = true
		if o.Status != ObligationPass && o.Status != ObligationFail && o.Status != ObligationNA {
			bad("obligation " + o.ID + ": status must be pass, fail or na")
		}
	}
	if p := r.PlanDelta; p != nil {
		if p.Blob != "" || p.Digest != "" || p.Bytes != 0 {
			bad("plan_delta needs base_rev, ops and reason only")
		}
		if why := checkOps(p.Ops, p.Reason); why != "" {
			bad("plan_delta: " + why)
		}
	}
	if r.ReviewedCommit != "" && !IsCommit(r.ReviewedCommit) {
		bad("reviewed_commit must be 7 to 40 hexadecimal characters")
	}
	if len(r.Assumptions) > MaxAssumptions {
		bad("at most 20 assumptions")
	}
	if slices.ContainsFunc(r.Assumptions, func(a string) bool { return blank(a) || utf8.RuneCountInString(a) > MaxAssumptionRunes }) {
		bad("every assumption needs text of at most 500 characters")
	}
	if utf8.RuneCountInString(r.Rollback) > MaxRollbackRunes {
		bad("rollback is longer than 1000 characters")
	}
	ids := map[string]bool{}
	for _, f := range r.Findings {
		if blank(f.ID) || ids[f.ID] {
			bad("every finding needs a unique id")
		}
		ids[f.ID] = true
		if !slices.Contains([]string{"blocker", "important", "nit", "design_gap"}, f.Severity) || !slices.Contains([]string{"open", "fixed", "wontfix"}, f.Status) {
			bad("finding " + f.ID + ": severity or status is not in the enumeration")
		}
		if f.Severity == "blocker" && f.Status == "open" && !f.PreExisting && blank(f.Evidence) {
			bad("finding " + f.ID + ": an open blocker needs evidence (where and why it breaks); without it, report the finding as important")
		}
		if f.Stub && (f.Upstream != "" || len(f.ID) > MaxStubIDBytes || strings.IndexFunc(f.ID, func(r rune) bool { return unicode.IsSpace(r) || isUnsafeControlRune(r) }) >= 0 || len(f.Anchors) == 0) {
			bad(fmt.Sprintf("finding %s: a stub debt has an id of at most %d bytes without white space, 1 to 10 anchors and no upstream", f.ID, MaxStubIDBytes))
		}
		if f.Upstream != "" {
			if blank(f.Upstream) || len(f.Upstream) > maxUnitIDBytes || len(f.Anchors) == 0 || len(f.Anchors) > MaxAnchors {
				bad("finding " + f.ID + ": an upstream defect names the unit (upstream) and 1 to 10 anchors")
			}
		} else if len(f.Anchors) > MaxAnchors {
			bad(fmt.Sprintf("finding %s: at most %d anchors", f.ID, MaxAnchors))
		}
		if slices.ContainsFunc(f.Anchors, func(a string) bool {
			return blank(a) || utf8.RuneCountInString(a) > MaxAnchorRunes || strings.IndexFunc(a, isUnsafeControlRune) >= 0
		}) {
			bad("finding " + f.ID + ": every anchor needs one line of text of at most 200 characters")
		}
	}
	switch r.Conclusion {
	case ResAdvance, ResAgain, ResFail:
	case ResDone:
		if blank(r.Verification) {
			bad("done needs verification")
		}
	case ResWait:
		w := r.Wait
		if w == nil || (w.Children == "" && w.Fact == nil && w.Until == nil) {
			bad("wait needs children, fact or until")
			break
		}
		if w.Children != "" && w.Children != "all" && w.Children != "any" {
			bad("wait.children must be all or any")
		}
		if w.Fact != nil && blank(w.Fact.Type) {
			bad("wait.fact needs a type")
		}
	case ResDecide:
		d := r.Decision
		if d == nil || !d.Class.Valid() {
			bad("decide needs a decision with a valid class")
			break
		}
		if err := domain.CheckAsk(domain.AskInput{Question: d.Question, Options: d.Options, FreeText: d.FreeText, Class: d.Class}); err != nil {
			errs = append(errs, err)
		}
	default:
		bad("conclusion must be advance, again, done, wait, decide or fail")
	}
	return errs
}

// checkStepResult checks a turn result against the rules of its playbook step that flow.report enforces (§7.3): a
// review step (pass gate findings_clear) that sends the work back names at least one open blocker with evidence, so a
// round of nits alone never starts a fix-and-review loop.
func checkStepResult(pass []string, r Result) []error {
	if r.Conclusion == ResAgain && slices.Contains(pass, packs.GateFindingsClear) && openBlockers(r.Findings) == 0 {
		return []error{resultInvalid("again on a review step needs at least one open blocker with evidence; conclude advance when only nits or important findings remain")}
	}
	return nil
}

// checkTurnStep runs checkStepResult with the step of turn's flow (nothing for a coordinator turn).
func checkTurnStep(tx *store.Tx, turn string, r Result) error {
	ti, err := items.Get(tx, turn)
	if err != nil {
		return err
	}
	ts, _, _ := turnOf(ti)
	fi, err := items.Get(tx, ts.Flow)
	if err != nil {
		return err
	}
	sp, ok := specOf(fi)
	if !ok || sp.Graph == nil {
		return nil
	}
	step, _, _ := sp.Graph.Step(ts.Step)
	if errs := checkStepResult(step.Pass, r); len(errs) > 0 {
		return errs[0]
	}
	n := len(sp.State.Stubs)
	for _, f := range r.Findings {
		if _, known := sp.State.Stubs[f.ID]; f.Stub && !known {
			n++
		}
	}
	if n > MaxStubs { // refused rather than dropped: an unrecorded stub debt would pass stubs_clear
		return resultInvalid(fmt.Sprintf("findings: the flow would keep %d stub debts, at most %d; wire some of them before registering more", n, MaxStubs))
	}
	return nil
}

func (s *Service) report() command.Spec {
	parse := func(in json.RawMessage) (reportIn, error) {
		var v reportIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.report", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, Receipt: true, Unbounded: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			return turnObject(tx, v.ID)
		},
		Refine: func(tx *store.Tx, c command.Caller, o *authz.Object, _ json.RawMessage) error {
			it, err := items.Get(tx, o.ID)
			if err != nil {
				return err
			}
			return checkTurnCaller(tx, c, it)
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			res, err := CheckResult(v.Result)
			if err != nil {
				return err
			}
			if err := checkTurnStep(tx, v.ID, res); err != nil {
				return err
			}
			return checkUpstreams(tx, v.ID, res)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			res, _ := CheckResult(v.Result)
			cur, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			ts, _, _ := turnOf(cur)
			if cur.Phase.Terminal() { // a result after the turn was closed is only progress (like a late delegation report)
				w, err := items.AppendProgress(c.Tx, cur.ID, domain.T("回合关闭后才交的结果：", "Result reported after the turn was closed: ")+res.Summary, c.Caller.Actor.Principal, c.Now())
				if err != nil {
					return nil, err
				}
				if _, err := c.Emit(domain.Event{Type: w.Type, Object: w.Object, Reason: "late turn result", Payload: w.Payload}); err != nil {
					return nil, err
				}
				return map[string]any{"id": cur.ID, "late": true}, nil
			}
			repObl, err := s.processObligations(ts, &res)
			if err != nil {
				return nil, err
			}
			if err := s.storePlan(res.Plan); err != nil {
				return nil, err
			}
			if err := s.storeDelta(res.PlanDelta); err != nil {
				return nil, err
			}
			repArts, err := s.processArtifacts(c, cur, ts, &res)
			if err != nil {
				return nil, err
			}
			_, it, snap, err := items.Revise(c.Tx, v.ID, "flow.report", c.Now(), func(it *domain.Item) error {
				it.Spec, err = withSpec(it.Spec, "result", res)
				it.Phase, it.WaitingOn = domain.PhaseDone, nil
				it.Summary = firstLine(res.Summary)
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: it.ID, Reason: reasonOr(v.Reason, "turn reported "+string(res.Conclusion)),
				Evidence: strings.Join(res.Evidence, " "), Payload: snap}); err != nil {
				return nil, err
			}
			evPayload := map[string]any{"turn": it.ID, "no": ts.No, "gen": ts.Gen, "conclusion": res.Conclusion}
			if len(repArts) > 0 {
				evPayload["artifacts"] = repArts
			}
			if repObl != nil {
				evPayload["obligations"] = repObl
			}
			return map[string]any{"id": it.ID, "flow": ts.Flow, "conclusion": res.Conclusion},
				emitFlow(c, domain.EvFlowTurnReported, ts.Flow, "turn "+it.ID+" reported "+string(res.Conclusion), evPayload)
		}}
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if r := []rune(l); len(r) > 200 {
				return string(r[:200]) + "…"
			}
			return l
		}
	}
	return ""
}

func (s *Service) turnEnded() command.Spec {
	parse := func(in json.RawMessage) (reportIn, error) {
		var v reportIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.turn_ended", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, Receipt: true, Unbounded: true, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			return turnObject(tx, v.ID)
		},
		Refine: func(tx *store.Tx, c command.Caller, o *authz.Object, _ json.RawMessage) error {
			it, err := items.Get(tx, o.ID)
			if err != nil {
				return err
			}
			return checkTurnCaller(tx, c, it)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			it, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			ts, res, _ := turnOf(it)
			if it.Phase != domain.PhaseOpen || res != nil {
				return map[string]any{"noop": true}, nil
			}
			return map[string]any{"noop": false}, emitFlow(c, domain.EvFlowTurnEnded, ts.Flow, "turn "+it.ID+" ended without a result",
				map[string]any{"turn": it.ID, "no": ts.No, "gen": ts.Gen})
		}}
}

// ---- flow.permit ----

type permitIn struct {
	ID      string          `json:"id"`
	Effect  domain.AskClass `json:"effect"`
	Subject string          `json:"subject"`
	Version string          `json:"subject_version,omitempty"`
}

func (s *Service) permit() command.Spec {
	parse := func(in json.RawMessage) (permitIn, error) {
		var v permitIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.permit", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, it, err := itemObject(tx, v.ID)
			if err != nil {
				return o, err
			}
			if sp, ok := specOf(it); ok && sp.State.Turn != nil {
				o.Assignee = sp.State.Turn.Executor // the current turn's executor acts on the flow for this
			}
			return o, nil
		},
		Refine: func(tx *store.Tx, c command.Caller, o *authz.Object, _ json.RawMessage) error {
			it, err := items.Get(tx, o.ID)
			if err != nil {
				return err
			}
			sp, ok := specOf(it)
			if !ok || sp.State.Turn == nil || sp.State.Turn.ID == "" {
				if c.Level == authz.LevelWeb {
					return nil
				}
				return notTurnExecutor()
			}
			turn, err := items.Get(tx, sp.State.Turn.ID)
			if err != nil {
				return err
			}
			return checkTurnCaller(tx, c, turn)
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			it, err := items.Get(tx, v.ID)
			if err != nil {
				return err
			}
			sp, ok := specOf(it)
			switch {
			case !ok || it.Phase.Terminal():
				return conflict(v.ID+" is not an active flow", "read it with apa flow show")
			case sp.State.Wait != nil && sp.State.Wait.Kind == WaitHold:
				return conflict("the flow is paused", "wait for the owner to resume it")
			case !v.Effect.Effect():
				return conflict("effect "+string(v.Effect)+" is not one of the effect classes", "apa guide lists them")
			case blank(v.Subject):
				return invalid("subject is required")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			it, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			sp, _ := specOf(it)
			pv, pol, err := policy.Current(c.Tx)
			if err != nil {
				return nil, err
			}
			who := sp.Coordinator
			if t := sp.State.Turn; t != nil && t.Executor != "" {
				who = t.Executor // a playbook turn asks with its own executor's card
			}
			scope, err := s.scope(c.Tx, it, sp, pol, pv, c.Now(), who)
			if err != nil {
				return nil, err
			}
			turn := ""
			if sp.State.Turn != nil {
				turn = sp.State.Turn.ID
			}
			return decisions.Permit(c, decisions.PermitRequest{Flow: it.ID, Turn: turn, Gen: sp.State.Gen, Effect: v.Effect, Subject: strings.TrimSpace(v.Subject),
				Version: v.Version, AuthorIsOwner: s.authoredByOwner(c.Tx, it.ID, sp, v.Subject), Policy: pol, Scope: scope})
		}}
}

// ---- flow.pause, flow.resume, flow.stop, flow.budget ----

type controlIn struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

var controlEvents = map[string]string{"pause": domain.EvFlowPaused, "resume": domain.EvFlowResumed, "stop": domain.EvFlowStopped}

// control records the owner's (or a delegate's) control of a flow; the flow engine applies it as a signal. Pause and
// stop are "Organize items"; resume is "Decide for me" (§7.3, Decision 159): the owner, or an Agent whose card opens it,
// takes a flow back out of hold.
func (s *Service) control(name, op string) command.Spec {
	parse := func(in json.RawMessage) (controlIn, error) {
		var v controlIn
		return v, decode(in, &v)
	}
	sp := command.Spec{Name: name, Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			it, err := items.Get(tx, v.ID)
			if err != nil {
				return err
			}
			f, ok := specOf(it)
			paused := ok && f.State.Wait != nil && f.State.Wait.Kind == WaitHold
			switch {
			case !ok || it.Phase.Terminal():
				return conflict(v.ID+" is not an active flow", "read it with apa flow show")
			case op == "pause" && paused:
				return conflict("the flow is already paused", "resume it on the Web")
			case op == "resume" && !paused:
				return conflict("the flow is not paused", "nothing to resume")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			return map[string]any{"id": v.ID, "op": op}, emitFlow(c, controlEvents[op], v.ID, reasonOr(v.Reason, op), map[string]any{"op": op})
		}}
	if op == "resume" {
		sp.Group = authz.GroupDecide
	}
	return sp
}

type budgetAddIn struct {
	ID       string `json:"id"`
	Reason   string `json:"reason,omitempty"`
	AddTurns int    `json:"add_turns,omitempty"`
	// AddFixes and AddFixesPerUnit raise the fix budgets (G2) from their effective values, up to the kernel caps.
	AddFixes        int `json:"add_fixes,omitempty"`
	AddFixesPerUnit int `json:"add_fixes_per_unit,omitempty"`
}

// liveUnits are the plan units of flow that count toward the default fix budget: not fix units, not dropped or skipped.
func liveUnits(tx *store.Tx, flow string) (int, error) {
	units, err := unitFacts(tx, flow)
	if err != nil {
		return 0, err
	}
	live := 0
	for _, u := range units {
		if len(u.FixOf) == 0 && u.State != UnitDropped && u.State != UnitSkipped {
			live++
		}
	}
	return live, nil
}

// budget is flow.budget: the owner, or an Agent whose card opens "Decide for me" (Decision 159), grants more turns or
// raises the fix budgets; the generation does not change.
func (s *Service) budget() command.Spec {
	parse := func(in json.RawMessage) (budgetAddIn, error) {
		var v budgetAddIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.budget", Action: authz.ActionUpdateOwn, Group: authz.GroupDecide,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			switch {
			case v.AddTurns < 0 || v.AddTurns > MaxTurnsCap:
				return invalid("add_turns must be 1..100")
			case v.AddFixes < 0 || v.AddFixes > MaxFixesCap:
				return invalid("add_fixes must be 1..100")
			case v.AddFixesPerUnit < 0 || v.AddFixesPerUnit > MaxFixesPerUnitCap:
				return invalid("add_fixes_per_unit must be 1..5")
			case v.AddTurns+v.AddFixes+v.AddFixesPerUnit == 0:
				return invalid("give add_turns, add_fixes or add_fixes_per_unit")
			}
			it, err := items.Get(tx, v.ID)
			if err != nil {
				return err
			}
			if !items.ActiveFlow(it) {
				return conflict(v.ID+" is not an active flow", "read it with apa flow show")
			}
			// over a cap is refused, not clipped: a clipped addition would record a raise that did not happen
			sp, _ := specOf(it)
			if v.AddFixes > 0 {
				live, err := liveUnits(tx, v.ID)
				if err != nil {
					return err
				}
				if cur := sp.Budget.fixesMax(live); cur+v.AddFixes > MaxFixesCap {
					return conflict(fmt.Sprintf("max_fixes is %d; adding %d goes over the cap of %d", cur, v.AddFixes, MaxFixesCap),
						fmt.Sprintf("add at most %d", MaxFixesCap-cur))
				}
			}
			if cur := sp.Budget.fixesPerUnitMax(); v.AddFixesPerUnit > 0 && cur+v.AddFixesPerUnit > MaxFixesPerUnitCap {
				return conflict(fmt.Sprintf("max_fixes_per_unit is %d; adding %d goes over the cap of %d", cur, v.AddFixesPerUnit, MaxFixesPerUnitCap),
					fmt.Sprintf("add at most %d", MaxFixesPerUnitCap-cur))
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			live := 0
			if v.AddFixes > 0 {
				var err error
				if live, err = liveUnits(c.Tx, v.ID); err != nil {
					return nil, err
				}
			}
			var b Budget
			var granted int
			_, it, snap, err := items.Revise(c.Tx, v.ID, "flow.budget", c.Now(), func(it *domain.Item) error {
				sp, _ := specOf(*it)
				sp.State.GrantedTurns += v.AddTurns
				if v.AddFixes > 0 {
					sp.Budget.MaxFixes = sp.Budget.fixesMax(live) + v.AddFixes // under the cap: Validate checked it
				}
				if v.AddFixesPerUnit > 0 {
					sp.Budget.MaxFixesPerUnit = sp.Budget.fixesPerUnitMax() + v.AddFixesPerUnit
				}
				granted, b = sp.State.GrantedTurns, sp.Budget
				var err error
				it.Spec, err = withSpec(it.Spec, "flow", sp)
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: it.ID, Reason: "flow budget", Payload: snap}); err != nil {
				return nil, err
			}
			payload := map[string]any{"field": "budget"}
			out := map[string]any{"id": it.ID, "granted_turns": granted}
			if v.AddTurns > 0 {
				payload["add_turns"] = v.AddTurns
			}
			if v.AddFixes > 0 {
				payload["add_fixes"], out["max_fixes"] = v.AddFixes, b.MaxFixes
			}
			if v.AddFixesPerUnit > 0 {
				payload["add_fixes_per_unit"], out["max_fixes_per_unit"] = v.AddFixesPerUnit, b.MaxFixesPerUnit
			}
			return out, emitFlow(c, domain.EvFlowUpdated, it.ID, reasonOr(v.Reason, "budget raised"), payload)
		}}
}

// ---- flow.failover ----

type failoverIn struct {
	ID     string `json:"id"`
	Turn   string `json:"turn,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ReasonNoAlternate refuses flow.failover when the turn's role has no available executor it has not run on.
const ReasonNoAlternate = "no_alternate_executor"

// failoverRefusal is why the turn in flight of a flow cannot be switched to another executor now (exit code 6): only a
// running playbook flow switches, and only its current turn (turn empty: whichever is current).
func failoverRefusal(it domain.Item, sp Spec, turn string) error {
	t := sp.State.Turn
	switch {
	case !items.ActiveFlow(it):
		return conflict(it.ID+" is not an active flow", "read it with apa flow show")
	case sp.Driver != DriverPlaybook || sp.Graph == nil:
		return conflict("only a playbook flow switches the executor of a turn", "stop the turn and resume the flow")
	case sp.State.Wait != nil && sp.State.Wait.Kind == WaitHold:
		return conflict("the flow is paused", "resume it on the Web")
	case t == nil:
		return conflict("the flow has no turn in flight", "read it with apa flow show")
	case turn != "" && turn != t.ID:
		return conflict(turn+" is not the flow's turn in flight", "read the current turn with apa flow show")
	}
	return nil
}

// failover is flow.failover (§7.3): the turn in flight is run again on the next executor of its role's pool it has not
// run on. The command only records flow.updated (field executor); the flow engine closes the turn, which stops its run,
// and starts it again in one step. It is a control like pause and stop ("Organize items"): the owner or a coordinator
// may switch.
func (s *Service) failover() command.Spec {
	parse := func(in json.RawMessage) (failoverIn, error) {
		var v failoverIn
		return v, decode(in, &v)
	}
	// pick checks the flow and gives its turn in flight and the executor it would go to.
	pick := func(tx *store.Tx, v failoverIn) (*Turn, string, error) {
		it, err := items.Get(tx, v.ID)
		if err != nil {
			return nil, "", err
		}
		sp, _ := specOf(it)
		if err := failoverRefusal(it, sp, v.Turn); err != nil {
			return nil, "", err
		}
		to, err := s.failoverTo(tx, it, sp)
		if err != nil {
			return nil, "", err
		}
		t := sp.State.Turn
		if to == "" {
			e := domain.NewError(domain.CodeConflict, fmt.Sprintf("role %s (%s) has no available executor the turn has not run on (tried %s)",
				t.Role, t.Runner, strings.Join(append(triedIDs(t.Tried), t.Executor), ", ")), "add an executor to the role's pool, or wait for the turn")
			e.Reason = ReasonNoAlternate
			return nil, "", e
		}
		return t, to, nil
	}
	return command.Spec{Name: "flow.failover", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, err := parse(in)
			if err != nil {
				return err
			}
			_, _, err = pick(tx, v)
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			t, to, err := pick(c.Tx, v)
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": v.ID, "turn": t.ID, "to": to}, emitFlow(c, domain.EvFlowUpdated, v.ID, reasonOr(v.Reason, "switch executor"),
				map[string]any{"field": "executor", "op": "failover", "turn": t.ID, "from": t.Executor, "to": to})
		}}
}
