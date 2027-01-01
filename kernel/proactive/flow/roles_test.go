package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// declareLevels registers two declarations that name their model and thinking parameters differently, with executors
// la.1, la.2, la.3 and lb.1, on another host: models m1, m2 and thinking low, high in la; model g1 and thinking low, max in lb.
func (e *env) declareLevels(script string) {
	e.t.Helper()
	label := map[string]string{"zh": "参数", "en": "Parameter"}
	declare := func(harness, model, thinking string, models, levels []string, ids ...string) {
		var ex []map[string]any
		for _, id := range ids {
			ex = append(ex, map[string]any{"id": id, "kind": "remote-agent", "host": "far", "handle": map[string]string{}})
		}
		e.must(ownerID, "executor.register", map[string]any{"harness": harness,
			"headless": map[string]any{"command": []string{"sh", script, "{prompt}", "{run_dir}"}, "session": map[string]any{"extract": "$.session_id"},
				"access": map[string]any{"read": []string{}}},
			"overrides": map[string]any{model: map[string]any{"label": label, "args": []string{"--" + model, "{" + model + "}"}, "choices": models, "role": "model"},
				thinking: map[string]any{"label": label, "args": []string{"--" + thinking, "{" + thinking + "}"}, "choices": levels, "role": "thinking"}},
			"executors": ex})
		e.update(func(tx *store.Tx) error {
			_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
				p.AgentCards[harness] = policy.DefaultCard().With(policy.GroupDecide)
				return nil
			})
			return err
		})
	}
	declare("la", "model", "thinking", []string{"m1", "m2"}, []string{"low", "high"}, "la.1", "la.2", "la.3")
	declare("lb", "engine", "effort", []string{"g1"}, []string{"low", "max"}, "lb.1")
}

type m = map[string]any

// Roles changed while a turn runs (flow.roles, §7.3): the turn in flight goes on as it was launched, and the next turn
// is launched on the new executor with the new model and thinking level, as that executor's declaration names them.
func TestRolesTakeEffectAtTheNextLaunch(t *testing.T) {
	e, l := setupCrossHost(t)
	proj := e.deliveryProject()
	e.declareLevels(l.script)
	e.must(ownerID, "project.automation", m{"id": proj, "role_executor": m{"implementer": "la.1", "reviewer": "la.1"},
		"small_change": m{"core_paths": []string{"README.md"}}}) // not small: a review follows
	x := e.projectItem(proj, "x")
	e.must(ownerID, "flow.start", m{"item": x, "playbook": "change-delivery", "role_override": m{"implementer": m{"thinking": "low"}}})
	e.sync()
	t1 := e.current(x)
	e.must(mainAgent, "flow.roles", m{"id": x, "role_executor": m{"reviewer": "lb.1"},
		"role_override": m{"implementer": m{"thinking": "high"}, "reviewer": m{"model": "g1", "thinking": "max"}}})
	e.sync()
	if got := e.current(x); got.ID != t1.ID {
		t.Fatalf("the turn in flight was replaced: %+v", got)
	}
	flagsOf := func(run string) string {
		argv := l.argv(t, run)
		return strings.Join(argv[len(argv)-min(len(argv), 4):], " ")
	}
	first := l.settle(e)
	if got, s := flagsOf(first.Run.ID), first.Run.AgentSnapshot; !strings.Contains(got, "--thinking low") || strings.Contains(got, "--model") || s.Executor != "la.1" || s.ConfiguredThinking != "low" {
		t.Fatalf("turn in flight launched with %q, %+v", got, s)
	}
	if got := e.current(x); got.Step != "review" || got.Executor != "lb.1" {
		t.Fatalf("next turn %+v, want the review on lb.1", got)
	}
	second := l.settle(e)
	if got, s := flagsOf(second.Run.ID), second.Run.AgentSnapshot; got != "--effort max --engine g1" || s.ConfiguredModel != "g1" || s.ConfiguredThinking != "max" {
		t.Fatalf("next turn launched with %q, %+v", got, s)
	}
	if n := e.count(domain.EvFlowUpdated, x); n != 1 {
		t.Fatalf("flow.updated events: %d", n)
	}
}

// startsOf are the turns started on an item's flow, in order, as <executor> <model>/<thinking>.
func (e *env) startsOf(flow string) []string {
	var out []string
	for _, s := range e.sp.starts {
		if s.Flow == flow {
			out = append(out, describe(s))
		}
	}
	return out
}

func describe(s background.TurnStart) string {
	return fmt.Sprintf("%s %s/%s", s.Executor, s.Model, s.Thinking)
}

// A unit's complexity picks the executors and levels set for it (§7.3); a unit without one, or whose complexity has
// nothing set, takes the role's. Settings changed on the flow reach its started units and those not started yet, and
// set_complexity moves a unit, started or not, without a question to the owner.
func TestUnitComplexityPicksRoleSettings(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.declareLevels("x.sh")
	y := e.projectItem(proj, "orders")
	e.must(ownerID, "flow.start", m{"item": y, "playbook": "plan-units",
		"role_executor": m{"implementer": "la.1", "implementer@light": "lb.1", "verifier": "la.3"},
		"role_override": m{"implementer": m{"model": "m1", "thinking": "high"}, "implementer@heavy": m{"model": "m2"}, "verifier@light": m{"thinking": "low"}}})
	e.sync()
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "l", Title: "l", Complexity: "light"}, {ID: "h", Title: "h", Complexity: "heavy"},
		{ID: "n", Title: "n"}, {ID: "later", Title: "later", Deps: []string{"l"}}})})
	id := func(u string) string { return e.unit(y, u).Item }
	check := func(u string, want ...string) {
		t.Helper()
		if got := e.startsOf(id(u)); !slices.Equal(got, want) {
			t.Fatalf("unit %s: turns %q, want %q", u, got, want)
		}
	}
	check("l", "lb.1 /")       // its own executors: the role's model was chosen for others
	check("h", "la.1 m2/high") // the model of its complexity, the thinking level of the role
	check("n", "la.1 m1/high")

	// Changed on the flow: a started unit's next turn, and the units started later.
	var out struct{ Units []string }
	_ = json.Unmarshal(e.must(ownerID, "flow.roles", m{"id": y, "role_executor": m{"implementer": "la.2"}, "role_override": m{"verifier": m{"thinking": "high"}}}), &out)
	if len(out.Units) != 3 {
		t.Fatalf("started units told: %v", out.Units)
	}
	e.play(id("l"), "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	check("l", "lb.1 /", "la.3 /low")
	e.play(id("h"), "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	check("h", "la.1 m2/high", "la.3 /high")
	// set_complexity by an Agent applies at once; "later" has not started, "h" is running.
	e.must(mainAgent, "flow.amend", m{"id": y, "base_rev": 1, "ops": []m{{"op": OpComplexity, "unit": "later", "complexity": "heavy"}, {"op": OpComplexity, "unit": "n", "complexity": "light"}}})
	if it := e.item(y); it.Ask != nil || e.spec(y).State.Plan.Rev != 2 || e.unit(y, "later").Complexity != "heavy" {
		t.Fatalf("set_complexity: ask %+v, plan %+v", it.Ask, e.spec(y).State.Plan)
	}
	e.play(id("n"), "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	check("n", "la.1 m1/high", "la.3 /low")
	e.play(id("l"), "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(id("l"), "review", Result{Conclusion: ResAdvance})
	e.play(id("l"), "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})
	check("later", "la.2 m2/high")

	got := map[string]string{}
	for _, r := range e.show(y).Roles {
		got[roleKey(r.Role, r.Complexity)] = fmt.Sprintf("%v %s/%s", r.Executor.Executors(), r.Model, r.Thinking)
	}
	for k, want := range map[string]string{"implementer": "[la.2] m1/high", "implementer@light": "[lb.1] /", "implementer@heavy": "[la.2] m2/high", "verifier": "[la.3] /high",
		"verifier@light": "[la.3] /low", "reviewer": "[rev] /", "planner": "[planner] /"} {
		if got[k] != want {
			t.Errorf("flow view: %s is %q, want %q (%v)", k, got[k], want, got)
		}
	}
}

// Settings that could not run are refused whole, with nothing written.
func TestRolesRefusals(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.declareLevels("x.sh")
	e.must(ownerID, "project.allowed_executors.set", m{"id": proj, "executors": []string{"impl", "rev", "planner", "ops", "main", "la.1", "lb.1"}})
	y := e.projectItem(proj, "orders")
	e.must(ownerID, "flow.start", m{"item": y, "playbook": "plan-units", "role_executor": m{"implementer": "la.1"}})
	e.sync()
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "u1"}})})
	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	coord := e.newItem("coordinated")
	e.startFlow(coord, nil)
	plainItem := e.newItem("plain")
	for name, c := range map[string]struct {
		id   string
		by   command.Trusted
		in   m
		exit int
		why  string
	}{
		"nothing given":                     {y, ownerID, m{}, domain.ExitUsage, "give role_executor"},
		"unknown role":                      {y, ownerID, m{"role_executor": m{"gardener": "la.1"}}, domain.ExitUsage, "gardener"},
		"unknown complexity":                {y, ownerID, m{"role_override": m{"implementer@huge": m{"thinking": "low"}}}, domain.ExitUsage, "light, standard, heavy"},
		"a complexity of a role of no unit": {y, ownerID, m{"role_executor": m{"planner@light": "la.1"}}, domain.ExitUsage, "only the roles of units"},
		"nothing to remove":                 {y, ownerID, m{"role_executor": m{"verifier": ""}}, domain.ExitUsage, "empty executor"},
		"a level it does not offer":         {y, ownerID, m{"role_override": m{"implementer": m{"thinking": "max"}}}, domain.ExitUsage, "la.1 does not offer thinking max"},
		"one of the pool does not offer it": {y, ownerID, m{"role_executor": m{"implementer": []string{"la.1", "lb.1"}}, "role_override": m{"implementer": m{"model": "m1"}}}, domain.ExitUsage, "lb.1 does not offer model m1"},
		"not allowed in the project":        {y, mainAgent, m{"role_executor": m{"implementer@light": "la.2"}}, domain.ExitExecutorNotAllowed, "not allowed"},
		"implemented the unit":              {y, ownerID, m{"role_executor": m{"reviewer": "la.1"}}, domain.ExitConflict, "must not be played by"},
		"a worker's key":                    {y, reviewer, m{"role_override": m{"implementer": m{"thinking": "low"}}}, domain.ExitPermissionDenied, ""},
		"a coordinator flow":                {coord, ownerID, m{"role_executor": m{"implementer": "la.1"}}, domain.ExitUsage, "only for playbook flows"},
		"not a flow":                        {plainItem, ownerID, m{"role_executor": m{"implementer": "la.1"}}, domain.ExitConflict, "not an active flow"},
	} {
		t.Run(name, func(t *testing.T) {
			before, unit := string(e.item(y).Spec), string(e.item(u1).Spec)
			c.in["id"] = c.id
			if _, err := e.do(c.by, "flow.roles", c.in); exitOf(err) != c.exit || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("exit %d, want %d with %q: %v", exitOf(err), c.exit, c.why, err)
			}
			if string(e.item(y).Spec) != before || string(e.item(u1).Spec) != unit || e.count(domain.EvFlowUpdated, y) != 0 {
				t.Fatal("a refused change was written")
			}
		})
	}
	if _, err := e.do(ownerID, "flow.start", m{"item": e.projectItem(proj, "z"), "playbook": "plan-units", "role_executor": m{"implementer": "la.1"},
		"role_override": m{"implementer@light": m{"thinking": "max"}}}); exitOf(err) != domain.ExitUsage {
		t.Fatalf("a start with a level nobody offers: %v", err)
	}
}

// A flow started before these settings existed, and before roles had to be mapped, keeps its spec as it was and takes
// them like any other; an empty value takes a setting back out.
func TestRolesOnAnEarlierFlow(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.declareLevels("x.sh")
	e.mapRoles(proj, map[string]string{"implementer": "impl", "reviewer": "rev"})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	e.legacy(x)
	e.mapRoles(proj, map[string]string{"implementer": "impl"}) // the reviewer falls back to the everyday executor
	if raw := string(e.item(x).Spec); strings.Contains(raw, "role_override") || strings.Contains(raw, "complexity") {
		t.Fatalf("new keys on a flow without settings: %s", raw)
	}
	if _, err := e.do(ownerID, "flow.roles", m{"id": x, "role_executor": m{"implementer": "ghost"}}); exitOf(err) != domain.ExitConflict || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("an executor that is not listed: %v", err)
	}
	e.must(ownerID, "flow.roles", m{"id": x, "role_executor": m{"implementer": "la.1"}, "role_override": m{"implementer": m{"model": "m1", "thinking": "low"}}})
	e.must(ownerID, "flow.roles", m{"id": x, "role_override": m{"implementer": m{"model": ""}}})
	if sp := e.spec(x); sp.RoleOverride["implementer"] != (RoleOverride{Thinking: "low"}) {
		t.Fatalf("role_override %+v", sp.RoleOverride)
	}
	e.must(ownerID, "flow.roles", m{"id": x, "role_executor": m{"implementer": ""}, "role_override": m{"implementer": m{"thinking": ""}}})
	if sp := e.spec(x); len(sp.RoleExecutor)+len(sp.RoleOverride) != 0 {
		t.Fatalf("settings left: %+v %+v", sp.RoleExecutor, sp.RoleOverride)
	}
}

// A role bound to another executor while its turn runs: the turn can be moved there (flow.failover), and a retry of it
// goes there, although the role has one executor only.
func TestTurnMovesToTheRolesNewExecutor(t *testing.T) {
	for name, move := range map[string]func(e *env, x string){
		"by hand":       func(e *env, x string) { e.must(ownerID, "flow.failover", m{"id": x}); e.sync() },
		"when it fails": func(e *env, x string) { e.endRun(x, OutcomeFailed) },
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.must(ownerID, "executor.put", m{"id": "impl2", "kind": "external-cli"})
			x := e.projectItem(e.deliveryProject(), "x")
			e.startPlaybook(x, "change-delivery")
			if v := e.show(x); v.Failover != nil {
				t.Fatalf("one executor, yet a switch to %+v is offered", v.Failover)
			}
			e.must(ownerID, "flow.roles", m{"id": x, "role_executor": m{"implementer": "impl2"}})
			move(e, x)
			if got := fmt.Sprint(e.startedOn()); got != "[impl impl2]" {
				t.Fatalf("turns started on %s", got)
			}
		})
	}
}
