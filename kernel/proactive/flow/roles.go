package flow

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// A flow's own role settings (§7.3, Decision 165): who plays a role (spec.flow.role_executor) and the model and thinking
// level its turns run with (spec.flow.role_override). A key is a role, or <role>@<complexity> for the units of that
// complexity. Every turn reads them when it starts, so flow.roles changes them while the flow runs.

// Complexities are the values of a plan unit's complexity; empty is none given.
var Complexities = []string{"light", "standard", "heavy"}

func validComplexity(c string) bool { return c == "" || slices.Contains(Complexities, c) }

// RoleOverride is the model and the thinking level of a role's turns; an empty one is the executor's own default.
type RoleOverride struct {
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

func roleKey(role, complexity string) string {
	if complexity == "" {
		return role
	}
	return role + "@" + complexity
}

// ownKey is the key of the pool the flow itself gives role: its complexity's when it has one, else the role's.
func (sp Spec) ownKey(role string) string {
	if k := roleKey(role, sp.Complexity); len(sp.RoleExecutor[k]) > 0 {
		return k
	}
	return role
}

// override is the model and thinking level of role's turns. What the flow's complexity leaves open comes from the role,
// unless the complexity has executors of its own: the role's values were chosen for other executors.
func (sp Spec) override(role string) RoleOverride {
	k := roleKey(role, sp.Complexity)
	o, base := sp.RoleOverride[k], sp.RoleOverride[role]
	if len(sp.RoleExecutor[k]) > 0 {
		return o
	}
	return RoleOverride{Model: cmp.Or(o.Model, base.Model), Thinking: cmp.Or(o.Thinking, base.Thinking)}
}

// roleSettings are role settings as flow.start and flow.roles take them: only what is given changes, an empty executor,
// model or thinking removes the setting.
type roleSettings struct {
	// RoleExecutor maps playbook roles (including roles of child playbooks reachable via expand/subflow) to executor
	// pools for this flow only (spec.flow.role_executor): it takes precedence over the project and global mappings; a
	// role not named here resolves from them, and one mapped nowhere refuses the start (checkRoles).
	RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
	RoleOverride map[string]struct {
		Model    *string `json:"model,omitempty"`
		Thinking *string `json:"thinking,omitempty"`
	} `json:"role_override,omitempty"`
}

// removes reports whether a normalized pool is the empty executor that removes a setting.
func removes(p domain.ExecutorPool) bool { return len(p) == 1 && len(p[0]) == 1 && p[0][0] == "" }

// setRoles writes checked settings (checkRoleKeys) into the flow.
func (sp *Spec) setRoles(v roleSettings) {
	for k, pool := range v.RoleExecutor {
		if pool = pool.Normalized(); removes(pool) {
			delete(sp.RoleExecutor, k)
			continue
		}
		if sp.RoleExecutor == nil {
			sp.RoleExecutor = map[string]domain.ExecutorPool{}
		}
		sp.RoleExecutor[k] = pool
	}
	for k, in := range v.RoleOverride {
		o := sp.RoleOverride[k]
		if in.Model != nil {
			o.Model = strings.TrimSpace(*in.Model)
		}
		if in.Thinking != nil {
			o.Thinking = strings.TrimSpace(*in.Thinking)
		}
		if o == (RoleOverride{}) {
			delete(sp.RoleOverride, k)
			continue
		}
		if sp.RoleOverride == nil {
			sp.RoleOverride = map[string]RoleOverride{}
		}
		sp.RoleOverride[k] = o
	}
}

// checkRoleKeys checks the shape of settings for the flow sp: every key a role of its playbook or of a playbook it runs
// as a unit or subflow, with a complexity only where a unit plays it, and every pool usable.
func (s *Service) checkRoleKeys(sp Spec, v roleSettings) error {
	if len(v.RoleExecutor)+len(v.RoleOverride) == 0 {
		return nil
	}
	if sp.Driver != DriverPlaybook || sp.Graph == nil {
		return invalid("role_executor and role_override are only for playbook flows")
	}
	pbs, err := s.reachable(sp.Pack, sp.Graph)
	if err != nil {
		return err
	}
	allowed, unit := map[string]bool{}, map[string]bool{}
	for i, pb := range pbs {
		for role := range pb.Roles {
			allowed[role] = true
			unit[role] = unit[role] || i > 0 || sp.Origin == OriginUnit
		}
	}
	check := func(field, key string) error {
		role, c, at := strings.Cut(key, "@")
		switch {
		case !allowed[role]:
			return invalid(field + ": " + strconv.Quote(key) + " is not a role of playbook " + sp.Playbook + " (roles: " + strings.Join(slices.Sorted(maps.Keys(allowed)), ", ") + ")")
		case at && !slices.Contains(Complexities, c):
			return invalid(field + ": " + strconv.Quote(key) + ": the complexity after @ must be " + strings.Join(Complexities, ", "))
		case at && !unit[role]:
			return invalid(field + ": " + strconv.Quote(key) + ": only the roles of units take a complexity")
		}
		return nil
	}
	for k, pool := range v.RoleExecutor {
		if err := check("role_executor", k); err != nil {
			return err
		}
		if pool = pool.Normalized(); removes(pool) && len(sp.RoleExecutor[k]) > 0 {
			continue
		}
		if why := pool.Check(); why != "" {
			return invalid("role_executor: role " + strconv.Quote(k) + " " + why)
		}
	}
	for k, o := range v.RoleOverride {
		if err := check("role_override", k); err != nil {
			return err
		}
		if o.Model == nil && o.Thinking == nil {
			return invalid("role_override: role " + strconv.Quote(k) + " needs model or thinking")
		}
	}
	return nil
}

// roleExecutorIDs are the executors of a role_executor, trimmed, each once, in order: the executors checked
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

// checkListed refuses a role_executor naming an executor that is not in the executor list.
func checkListed(tx *store.Tx, m map[string]domain.ExecutorPool) error {
	for _, e := range roleExecutorIDs(m) {
		if _, ok, err := executors.Get(tx, e); err != nil {
			return err
		} else if !ok {
			return conflict("role_executor: executor "+e+" is not in the executor list", "pick one from apa executors")
		}
	}
	return nil
}

// checkRoles refuses role settings with which a playbook flow could not run: every role of its playbook and of the
// playbooks it runs as units or subflows (only those in only, unless nil) must be mapped to an executor that can take
// the role's turns (Decision 163, §7.3), the same check each turn's start makes, so a flow never starts on an executor
// nobody chose; and every executor of a role with a model or thinking level must offer it. The executors a complexity
// has are checked the same way. One error names every role at fault.
func (s *Service) checkRoles(tx *store.Tx, sp Spec, pol policy.Policy, proj *domain.Project, only map[string]bool) error {
	pbs, err := s.reachable(sp.Pack, sp.Graph)
	if err != nil {
		return err
	}
	missing, broken, unoffered := map[string]bool{}, map[string]string{}, map[string]string{}
	for i, pb := range pbs {
		cwd := ""
		if i == 0 { // units and subflows do not take the flow's launch options
			cwd = sp.Launch.CwdMode
		}
		for role := range pb.Roles {
			if only != nil && !only[role] {
				continue
			}
			for _, c := range append([]string{""}, Complexities...) {
				key, as := roleKey(role, c), sp
				if as.Complexity = c; c != "" && len(sp.RoleExecutor[key]) == 0 && sp.RoleOverride[key] == (RoleOverride{}) {
					continue
				}
				pool := poolOf(as, pol, proj, pb, role).Executors()
				if len(pool) == 0 {
					missing[key] = true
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
						broken[key] = strings.Join(why, "; ")
					}
				}
				if why, err := notOffered(tx, pool, as.override(role)); err != nil {
					return err
				} else if why != "" {
					unoffered[key] = why
				}
			}
		}
	}
	if len(missing)+len(broken) > 0 {
		var parts []string
		if len(missing) > 0 {
			parts = append(parts, "no executor is configured for: "+strings.Join(slices.Sorted(maps.Keys(missing)), ", "))
		}
		for _, key := range slices.Sorted(maps.Keys(broken)) {
			parts = append(parts, "no executor of role "+key+" can run ("+broken[key]+")")
		}
		e := conflict("playbook "+sp.Playbook+" needs a working executor for each of its roles; "+strings.Join(parts, "; "),
			"bind each role with --role <role>=<executor> (role_executor in POST /flows), or map it in the project's or the global role_executor settings; executors: apa executors")
		if len(missing) > 0 {
			e.Reason = ReasonRoleUnbound
		}
		return e
	}
	if len(unoffered) > 0 {
		var parts []string
		for _, key := range slices.Sorted(maps.Keys(unoffered)) {
			parts = append(parts, "role "+key+": "+unoffered[key])
		}
		return domain.NewError(domain.CodeInvalidRequest, "role_override: "+strings.Join(parts, "; "),
			"pick values apa executors lists under overridable for every executor of the role, or bind the role to executors that offer them")
	}
	return nil
}

// notOffered says which executors of pool do not let o's model or thinking level be chosen, empty when all do.
func notOffered(tx *store.Tx, pool []string, o RoleOverride) (string, error) {
	if o == (RoleOverride{}) {
		return "", nil
	}
	var out []string
	for _, id := range pool {
		e, _, err := executors.Get(tx, id)
		if err != nil {
			return "", err
		}
		ov, err := executors.Overridable(tx, e.Harness)
		if err != nil {
			return "", err
		}
		if _, missing := executors.ByRole(ov, o.Model, o.Thinking); len(missing) > 0 {
			out = append(out, "executor "+id+" does not offer "+strings.Join(missing, ", "))
		}
	}
	return strings.Join(out, "; "), nil
}

// ---- flow.roles ----

type rolesIn struct {
	ID string `json:"id"`
	roleSettings
	Reason string `json:"reason,omitempty"`
}

// roles is flow.roles (§7.3, Decision 165): it changes who plays the roles of a running playbook flow and the model and
// thinking level of their turns. The same settings go to its unfinished unit flows in the same transaction, so every
// turn started from now on, in the flow or in a unit, takes them; a turn in flight is left alone (flow.failover moves
// it). "Organize items", with the executors checked against the project like a start's.
func (s *Service) roles() command.Spec {
	parse := func(in json.RawMessage) (rolesIn, error) {
		var v rolesIn
		return v, decode(in, &v)
	}
	type bound struct {
		it domain.Item
		sp Spec
	}
	// prepare checks the settings and gives the flow and its unfinished unit flows with them.
	prepare := func(tx *store.Tx, v rolesIn) ([]bound, error) {
		if len(v.RoleExecutor)+len(v.RoleOverride) == 0 {
			return nil, invalid("give role_executor or role_override")
		}
		it, err := items.Get(tx, v.ID)
		if err != nil {
			return nil, err
		}
		sp, _ := specOf(it)
		if !items.ActiveFlow(it) {
			return nil, conflict(v.ID+" is not an active flow", "read it with apa flow show")
		}
		if err := s.checkRoleKeys(sp, v.roleSettings); err != nil {
			return nil, err
		}
		if err := checkListed(tx, v.RoleExecutor); err != nil {
			return nil, err
		}
		_, pol, err := policy.Current(tx)
		if err != nil {
			return nil, err
		}
		proj, err := projectOf(tx, it)
		if err != nil {
			return nil, err
		}
		sp.setRoles(v.roleSettings)
		moved, touched := map[string]bool{}, map[string]bool{}
		for k := range v.RoleExecutor {
			role, _, _ := strings.Cut(k, "@")
			moved[role], touched[role] = true, true
		}
		for k := range v.RoleOverride {
			role, _, _ := strings.Cut(k, "@")
			touched[role] = true
		}
		if err := s.checkRoles(tx, sp, pol, proj, touched); err != nil {
			return nil, err
		}
		out := []bound{{it, sp}}
		for i := 0; i < len(out); i++ {
			kids, err := items.ChildrenOfKinds(tx, out[i].it.ID, domain.KindFlowUnit, domain.KindTask)
			if err != nil {
				return nil, err
			}
			for _, k := range kids {
				if ks, ok := specOf(k); ok && !k.Phase.Terminal() && ks.Origin == OriginUnit && ks.ParentFlow == out[i].it.ID {
					ks.setRoles(v.roleSettings)
					out = append(out, bound{k, ks})
				}
			}
			if err := checkSeparation(tx, out[i].it, out[i].sp, pol, proj, moved); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return command.Spec{Name: "flow.roles", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		Actions: func(_ *store.Tx, _ command.Caller, _ authz.Object, in json.RawMessage) []authz.Action {
			if v, err := parse(in); err == nil && len(roleExecutorIDs(v.RoleExecutor)) == 0 {
				return []authz.Action{authz.ActionUpdateOwn}
			}
			return []authz.Action{authz.ActionUpdateOwn, authz.ActionRunnerTask} // the executors must be allowed in the project (exit 21)
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, it, err := itemObject(tx, v.ID)
			if err != nil {
				return o, err
			}
			o.Followers = roleExecutorIDs(v.RoleExecutor)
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
			_, err = prepare(tx, v)
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			flows, err := prepare(c.Tx, v)
			if err != nil {
				return nil, err
			}
			reason := reasonOr(v.Reason, "roles changed")
			units := []string{}
			for i, f := range flows {
				_, _, snap, err := items.Revise(c.Tx, f.it.ID, "flow.roles", c.Now(), func(x *domain.Item) error {
					var err error
					x.Spec, err = withSpec(x.Spec, "flow", f.sp)
					return err
				})
				if err != nil {
					return nil, err
				}
				if i > 0 { // the command itself moves the version of the flow it names
					units = append(units, f.it.ID)
					if _, err := command.Bump(c.Tx, f.it.ID); err != nil {
						return nil, err
					}
				}
				if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: f.it.ID, Reason: reason, Payload: snap}); err != nil {
					return nil, err
				}
			}
			sp := flows[0].sp
			return map[string]any{"id": v.ID, "role_executor": sp.RoleExecutor, "role_override": sp.RoleOverride, "units": units},
				emitFlow(c, domain.EvFlowUpdated, v.ID, reason, map[string]any{"field": "roles", "role_executor": v.RoleExecutor, "role_override": v.RoleOverride, "units": units})
		}}
}

// checkSeparation refuses (separation_unavailable) executors for the moved roles of a flow that all played a role the
// moved one is distinct_from in its flow tree (G4): its next turn of the role would only hand the flow back.
func checkSeparation(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, proj *domain.Project, moved map[string]bool) error {
	if len(moved) == 0 || sp.Graph == nil {
		return nil
	}
	excluded, err := separation(tx, it, sp)
	if err != nil {
		return err
	}
	for _, role := range slices.Sorted(maps.Keys(moved)) {
		if pool := poolOf(sp, pol, proj, sp.Graph, role); len(pool) > 0 && len(without(pool, excluded[role])) == 0 {
			e := conflict(fmt.Sprintf("role %s of %s must not be played by who played %s there: %s", role, it.ID,
				strings.Join(sp.Graph.Roles[role].DistinctFrom, ", "), strings.Join(pool.Executors(), ", ")), "add an executor to the role's pool that did not")
			e.Reason = ReasonSeparationUnavailable
			return e
		}
	}
	return nil
}

// poolOf is who may play a role of playbook g in the flow sp: RolePool, and for a flow started before roles had to be
// mapped (StrictRoles false) the role's default runner when nobody is mapped.
func poolOf(sp Spec, pol policy.Policy, proj *domain.Project, g *packs.Playbook, role string) domain.ExecutorPool {
	pool := RolePool(sp, pol, proj, role)
	if r, ok := g.Roles[role]; ok && len(pool) == 0 && !sp.StrictRoles {
		return defaultPool(pol, r.DefaultRunner)
	}
	return pool
}

// RoleView is who plays a role now and with what: in the flow, or (Complexity) in its units of that complexity.
type RoleView struct {
	Role       string              `json:"role"`
	Complexity string              `json:"complexity,omitempty"`
	Executor   domain.ExecutorPool `json:"executor,omitempty"`
	RoleOverride
}

// roleViews resolves the roles of a playbook flow and of the playbooks it runs, sorted, each followed by the
// complexities with settings of their own. A unit flow shows its roles as its own complexity has them.
func (s *Service) roleViews(tx *store.Tx, it domain.Item, sp Spec) ([]RoleView, error) {
	if sp.Graph == nil {
		return nil, nil
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return nil, err
	}
	proj, err := projectOf(tx, it)
	if err != nil {
		return nil, err
	}
	pbs, err := s.reachable(sp.Pack, sp.Graph)
	if err != nil { // the pack no longer has a child playbook: the flow's own roles still show
		pbs = []*packs.Playbook{sp.Graph}
	}
	in := map[string]*packs.Playbook{}
	for _, pb := range pbs {
		for role := range pb.Roles {
			if in[role] == nil {
				in[role] = pb
			}
		}
	}
	var out []RoleView
	for _, role := range slices.Sorted(maps.Keys(in)) {
		out = append(out, RoleView{Role: role, Executor: poolOf(sp, pol, proj, in[role], role), RoleOverride: sp.override(role)})
		for _, c := range Complexities {
			key, as := roleKey(role, c), sp
			if as.Complexity = c; sp.Complexity == "" && (len(sp.RoleExecutor[key]) > 0 || sp.RoleOverride[key] != (RoleOverride{})) {
				out = append(out, RoleView{Role: role, Complexity: c, Executor: poolOf(as, pol, proj, in[role], role), RoleOverride: as.override(role)})
			}
		}
	}
	return out, nil
}
