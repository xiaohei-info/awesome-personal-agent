package flow

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// TimerPrefix names the flow's wait timer: flow_wait_<flow>.
const TimerPrefix = "flow_wait_"

// TimerID is the clock timer of a flow's wait.
func TimerID(flow string) string { return TimerPrefix + flow }

// facts reads what one step needs for a flow, in the step's transaction (§4.2 of the W29 design).
func (s *Service) facts(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, limit int) (Facts, error) {
	var f Facts
	if t := sp.State.Turn; t != nil && t.ID != "" {
		ti, err := items.Get(tx, t.ID)
		if err != nil && !notFound(err) {
			return f, err
		}
		if err == nil {
			ts, res, _ := turnOf(ti)
			f.Turn = &TurnFact{ID: ti.ID, Phase: ti.Phase, Result: res, Handles: ts.Handles}
			if ti.Phase == domain.PhaseOpen {
				if f.Turn.Live, err = proc.InFlight(tx, ti.ID); err != nil {
					return f, err
				}
			}
			if res != nil && res.Plan != nil {
				f.Turn.Plan = s.planUnits(res.Plan.Blob)
			}
			if res != nil && res.PlanDelta != nil && res.PlanDelta.Blob != "" {
				f.Turn.Delta = s.deltaOps(res.PlanDelta.Blob)
			}
		}
	}
	var err error
	if f.Children, err = children(tx, it.ID); err != nil {
		return f, err
	}
	if err := s.permitFacts(tx, it.ID, s.o.Now(), &f); err != nil {
		return f, err
	}
	if tm, ok, err := clock.Get(tx, TimerID(it.ID)); err != nil {
		return f, err
	} else if ok {
		at := tm.At.UTC()
		f.TimerAt = &at
	}
	f.ChainOver = sp.Depth+1 > limit
	var err2 error
	if sp.Driver == DriverPlaybook {
		err2 = s.playbookFacts(tx, it, sp, pol, &f)
	} else if len(sp.Bases) > 0 { // the turn's brief and input list the base branch of each repository
		var proj *domain.Project
		if proj, err2 = projectOf(tx, it); proj != nil {
			f.Repos = remotesOf(proj)
		}
	}
	return f, err2
}

// permitFacts reads the permits of the flow: all of them (a playbook step's declared effects) and the asked ones (the
// questions to put on the flow once no turn is in flight).
func (s *Service) permitFacts(tx *store.Tx, flow string, now time.Time, f *Facts) error {
	ps, err := decisions.FlowPermits(tx, flow)
	if err != nil {
		return err
	}
	f.Permits, f.AskedPermits = nil, nil
	for _, p := range ps {
		pf := PermitFact{ID: p.ID, Effect: p.Effect, Subject: p.Subject, Version: p.Version, Gen: p.Gen, State: p.State, Live: p.Live(now),
			Auto: p.Via == decisions.ViaAutonomy}
		f.Permits = append(f.Permits, pf)
		if p.State == decisions.PermitAsked {
			f.AskedPermits = append(f.AskedPermits, pf)
		}
	}
	return nil
}

// playbookFacts reads what a playbook flow's step needs: the executor of each role, the project's small-change rule, the
// flow's subject, the phases of its unit subflows and of the release a train member rides.
func (s *Service) playbookFacts(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, f *Facts) error {
	proj, err := projectOf(tx, it)
	if err != nil {
		return err
	}
	if sp.Graph != nil {
		if err := s.roleFacts(tx, it, sp, pol, proj, f); err != nil {
			return err
		}
	}
	if proj != nil {
		f.Small = proj.SmallChange.Effective()
	} else {
		f.Small = (*domain.SmallChange)(nil).Effective()
	}
	keys, err := items.Correlations(tx, it.ID)
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		f.Subject = keys[0].Key
	}
	if proj != nil {
		f.Repos = remotesOf(proj)
	}
	if p := sp.State.Plan; p != nil && p.Rev > 0 {
		if f.Units, err = unitFacts(tx, it.ID); err != nil {
			return err
		}
	} else if p != nil && p.Draft != nil {
		f.Draft = s.planUnits(p.Draft.Blob)
	}
	if p := sp.State.Plan; p != nil && p.Change != nil {
		f.Change = s.deltaOps(p.Change.Blob)
	}
	// The rules read materials: only when a plan or a revision is to be checked in this step.
	if t := f.Turn; t != nil && (t.Plan != nil || t.Delta != nil) || f.Draft != nil || f.Change != nil {
		if f.Rules, err = s.planRules(tx, it, sp); err != nil {
			return err
		}
	}
	if w := sp.State.Wait; w != nil && w.Kind == WaitUnits && len(w.Children) > 0 {
		ph := domain.PhaseDropped // a child that vanished counts as dropped
		if c, err := items.Get(tx, w.Children[0]); err == nil {
			ph = c.Phase
		} else if !notFound(err) {
			return err
		}
		f.Subflow = &ph
	}
	if w := sp.State.Wait; w != nil && w.Kind == WaitTrain && w.Ref != "" {
		ph := domain.PhaseDropped
		if r, err := items.Get(tx, w.Ref); err == nil {
			ph = r.Phase
		} else if !notFound(err) {
			return err
		}
		f.Release = &ph
	}
	if err := readMaterialFacts(tx, sp, f); err != nil {
		return err
	}
	// A unit reporting an upstream defect (now, or in the turn a material confirmation resumes), or parked on one, reads
	// its flow's plan (G2).
	reports := f.Turn != nil && f.Turn.Result != nil && len(upstreamDefects("", f.Turn.Result.Findings)) > 0 ||
		f.WaitTurn != nil && len(upstreamDefects("", f.WaitTurn.Findings)) > 0
	if w := sp.State.Wait; sp.Origin == OriginUnit && it.Kind == domain.KindFlowUnit && (reports || w != nil && w.Kind == WaitUpstream) {
		if f.Parent, err = s.parentFacts(tx, sp); err != nil {
			return err
		}
	}
	return nil
}

// readMaterialFacts populates Facts.Materials for WaitMaterial revisions (and for proposed artifacts on a turn that
// just reported) and loads Facts.WaitTurn when a WaitMaterial wait is active.
func readMaterialFacts(tx *store.Tx, sp Spec, f *Facts) error {
	var revs []MaterialWait
	if w := sp.State.Wait; w != nil && w.Kind == WaitMaterial {
		revs = append(revs, w.Materials...)
		if w.Turn != "" && (f.Turn == nil || f.Turn.ID != w.Turn) {
			ti, err := items.Get(tx, w.Turn)
			if err != nil && !notFound(err) {
				return err
			}
			if err == nil {
				_, res, _ := turnOf(ti)
				f.WaitTurn = res
			}
		}
	}
	if f.Turn != nil && f.Turn.Result != nil {
		for _, a := range f.Turn.Result.Artifacts {
			if a.Valid && a.State == materials.StateProposed && a.Revision != "" {
				revs = append(revs, MaterialWait{Kind: a.Kind, Material: a.Material, Revision: a.Revision})
			}
		}
	}
	if len(revs) == 0 {
		return nil
	}
	f.Materials = make(map[string]MaterialFact, len(revs))
	for _, mw := range revs {
		if _, seen := f.Materials[mw.Revision]; seen {
			continue
		}
		mf, err := materialFact(tx, mw.Material, mw.Revision)
		if err != nil {
			return err
		}
		f.Materials[mw.Revision] = mf
	}
	return nil
}

// projectOf is the flow's project, nil when it has none or the project is gone.
func projectOf(tx *store.Tx, it domain.Item) (*domain.Project, error) {
	if it.Project == "" {
		return nil, nil
	}
	p, err := projects.Get(tx, it.Project)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// remotesOf are the registered remotes of the project's repositories, in order.
func remotesOf(p *domain.Project) []string {
	var out []string
	for _, r := range p.Repos {
		out = append(out, r.Remote)
	}
	return out
}

// failoverTo is the executor flow.failover would run the playbook turn in flight on now: the first available executor of
// its role's pool (Facts.Pools, read as a step reads them) that the turn has not run on; "" when there is none.
func (s *Service) failoverTo(tx *store.Tx, it domain.Item, sp Spec) (string, error) {
	t := sp.State.Turn
	if t == nil || sp.Graph == nil {
		return "", nil
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return "", err
	}
	proj, err := projectOf(tx, it)
	if err != nil {
		return "", err
	}
	var f Facts
	if err := s.roleFacts(tx, it, sp, pol, proj, &f); err != nil {
		return "", err
	}
	to, _ := pickFailover(f.Pools[RoleRun{t.Role, t.Runner}], append(triedIDs(t.Tried), t.Executor))
	return to, nil
}

// RolePool resolves who may play a playbook role of the flow sp (§6.17): the flow's own role_executor pool (ownKey), the
// project's, then the global one. Empty when none names the role.
func RolePool(sp Spec, pol policy.Policy, p *domain.Project, role string) domain.ExecutorPool {
	if pool := sp.RoleExecutor[sp.ownKey(role)]; len(pool) > 0 {
		return pool
	}
	if p != nil && len(p.RoleExecutor[role]) > 0 {
		return p.RoleExecutor[role]
	}
	return pol.RoleExecutor[role]
}

// defaultPool is who plays an unmapped role in a flow started before roles had to be mapped (Spec.StrictRoles false):
// the role's default runner (task: the everyday executor; main_session: the main executor).
func defaultPool(pol policy.Policy, defaultRunner string) domain.ExecutorPool {
	e := pol.DefaultExecutor
	if defaultRunner == executors.RunnerMainSession {
		e = pol.MainExecutor
	}
	if e == "" {
		return nil
	}
	return domain.ExecutorPool{{e}}
}

// roleFacts chooses the executor of each role under each runner its turn steps run with (Facts.Roles, Facts.Pools;
// runnerOf: a step may run its role with another runner than the role's default). A role the flow maps itself (the
// owner's "change the executor") or whose pool has one executor is not balanced, unless the turn in flight runs on an
// executor the role no longer has. Otherwise the executors that cannot take
// a turn of that runner now (Starter.TurnRefusal, the check StartTurn makes: not listed, not launchable, disabled, not
// allowed in the project, no checkout or repository where it would run; an executor on another host takes task turns
// only, in cross-host mode) are passed over, and the rest are ordered by their priority tier, then within a tier by
// their runs in flight, fewest first, then by their place in the tier: a lower tier is chosen only when no executor of
// a higher one can take the turn, or by failover. Facts.Closed marks those whose permission card does not open "Decide for me" for the flow's
// project now.
//
// Separation of duties (G4): the executors that played a role the role is distinct_from anywhere in the flow tree
// (Facts.Excluded) are taken out of its pool first, so the choice, failover, capacity switches and flow.failover never
// offer them; a role mapped by the flow, or with one executor, is checked when its turn starts (decider.separated). A
// pool of several executors that distinct_from narrows to one is still balanced (Pools, Closed), and one it empties is
// marked in Facts.Emptied.
func (s *Service) roleFacts(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, proj *domain.Project, f *Facts) error {
	f.Roles, f.Pools, f.Closed, f.Emptied = map[RoleRun]string{}, nil, nil, nil
	var err error
	if f.Excluded, err = separation(tx, it, sp); err != nil {
		return err
	}
	var load map[string]int
	now := s.o.Now()
	for role := range sp.Graph.Roles {
		raw := poolOf(sp, pol, proj, sp.Graph, role)
		// A turn in flight on an executor its role no longer has (flow.roles) can be run again on the one that took over.
		t := sp.State.Turn
		moved := t != nil && t.Role == role && !slices.Contains(raw.Executors(), t.Executor)
		pool, size := without(raw, f.Excluded[role]), len(raw.Executors())
		if size > 0 && len(pool) == 0 {
			if f.Emptied == nil {
				f.Emptied = map[string]bool{}
			}
			f.Emptied[role] = true
		}
		for _, runner := range roleRunners(sp.Graph, role) {
			rr := RoleRun{role, runner}
			all := pool.Executors()
			if len(all) > 0 {
				f.Roles[rr] = all[0]
			}
			if len(all) == 0 || size < 2 && !moved {
				continue
			}
			var avail []string
			for _, tier := range pool {
				var in []string
				for _, e := range tier {
					refused, err := s.o.Starter.TurnRefusal(tx, pol, e, runner, sp.Launch.CwdMode, proj)
					if err != nil {
						return err
					}
					if refused == nil {
						in = append(in, e)
					}
				}
				if len(in) > 1 && load == nil {
					var err error
					if load, err = executors.InFlight(tx); err != nil {
						return err
					}
				}
				slices.SortStableFunc(in, func(a, b string) int { return load[a] - load[b] })
				avail = append(avail, in...)
			}
			if len(avail) == 0 {
				continue
			}
			f.Roles[rr] = avail[0]
			if f.Pools == nil {
				f.Pools = map[RoleRun][]string{}
			}
			f.Pools[rr] = avail
			for _, e := range avail {
				if f.Closed[e] {
					continue
				}
				card, err := cardOf(tx, pol, e)
				if err != nil {
					return err
				}
				if !authz.DecideOpen(card, it.Project, now) {
					if f.Closed == nil {
						f.Closed = map[string]bool{}
					}
					f.Closed[e] = true
				}
			}
		}
	}
	return nil
}

// roleRunners is how the turns role plays in g run: its default runner and the runners its turn steps name.
func roleRunners(g *packs.Playbook, role string) []string {
	runners := []string{runnerOf(g, packs.Step{}, role)}
	for _, st := range g.Steps {
		if st.Kind() == packs.StepKindTurn && (st.Role == role || st.RoleIfSmall == role) {
			if run := runnerOf(g, st, role); !slices.Contains(runners, run) {
				runners = append(runners, run)
			}
		}
	}
	return runners
}

// without is pool less the executors in ex, empty tiers dropped.
func without(pool domain.ExecutorPool, ex []string) domain.ExecutorPool {
	if len(ex) == 0 {
		return pool
	}
	var out domain.ExecutorPool
	for _, tier := range pool {
		var in []string
		for _, e := range tier {
			if !slices.Contains(ex, e) {
				in = append(in, e)
			}
		}
		if len(in) > 0 {
			out = append(out, in)
		}
	}
	return out
}

// separation is Facts.Excluded (G4, §7.3): for each role of the flow's playbook with distinct_from, the executors that
// started a turn of one of those roles in the flow tree, sorted. Nil when no role declares distinct_from.
func separation(tx *store.Tx, it domain.Item, sp Spec) (map[string][]string, error) {
	distinct := false
	for _, r := range sp.Graph.Roles {
		distinct = distinct || len(r.DistinctFrom) > 0
	}
	if !distinct {
		return nil, nil
	}
	actors, err := treeActors(tx, it, sp)
	if err != nil {
		return nil, err
	}
	var out map[string][]string
	for role, r := range sp.Graph.Roles {
		var ex []string
		for _, d := range r.DistinctFrom {
			for _, e := range actors[d] {
				if !slices.Contains(ex, e) {
					ex = append(ex, e)
				}
			}
		}
		if len(ex) > 0 {
			slices.Sort(ex)
			if out == nil {
				out = map[string][]string{}
			}
			out[role] = ex
		}
	}
	return out, nil
}

type actorLite struct {
	Origin     string `json:"origin,omitempty"`
	ParentFlow string `json:"parent_flow,omitempty"`
	State      struct {
		Actors map[string][]string `json:"actors,omitempty"`
	} `json:"state"`
}

func actorLiteOf(it domain.Item) (actorLite, bool) {
	if len(it.Spec) == 0 {
		return actorLite{}, false
	}
	var w struct {
		Flow *actorLite `json:"flow"`
	}
	if json.Unmarshal(it.Spec, &w) != nil || w.Flow == nil {
		return actorLite{}, false
	}
	return *w.Flow, true
}

// treeActors are the executors of each role that bind a turn of the flow being stepped (G4): the flow itself, its line
// up to the root flow (parent_flow) and the unit flows below it (each at most the static nesting depth). Sibling units
// do not count, so separation holds per unit there: an executor that implemented one unit may review another, but not
// its own; a turn of the root flow (final acceptance) counts every unit. The flow being stepped is read from sp, the
// others from the ledger.
func treeActors(tx *store.Tx, it domain.Item, sp Spec) (map[string][]string, error) {
	out := map[string][]string{}
	add := func(actors map[string][]string) {
		for role, es := range actors {
			for _, e := range es {
				if !slices.Contains(out[role], e) {
					out[role] = append(out[role], e)
				}
			}
		}
	}
	add(sp.State.Actors)
	parent := sp.ParentFlow
	for range packs.PlaybookMaxNesting {
		if parent == "" {
			break
		}
		p, err := items.Get(tx, parent)
		if notFound(err) {
			break
		}
		if err != nil {
			return nil, err
		}
		ps, ok := actorLiteOf(p)
		if !ok {
			break
		}
		add(ps.State.Actors)
		parent = ps.ParentFlow
	}
	// Kind-filtered read skips flow_turn and delegation children; actorLiteOf avoids decoding spec.flow.graph.
	level := []string{it.ID}
	for range packs.PlaybookMaxNesting {
		var next []string
		for _, id := range level {
			kids, err := items.ChildrenOfKinds(tx, id, domain.KindFlowUnit, domain.KindTask)
			if err != nil {
				return nil, err
			}
			for _, k := range kids {
				if ks, ok := actorLiteOf(k); ok && ks.Origin == OriginUnit && ks.ParentFlow == id {
					add(ks.State.Actors)
					next = append(next, k.ID)
				}
			}
		}
		if level = next; len(level) == 0 {
			break
		}
	}
	return out, nil
}

// children are the delegated items under the flow and under each of its turns.
func children(tx *store.Tx, flow string) ([]Child, error) {
	kids, err := items.ChildrenOfKinds(tx, flow, domain.KindDelegation, domain.KindFlowTurn)
	if err != nil {
		return nil, err
	}
	var out []Child
	add := func(k domain.Item) error {
		if k.Kind != domain.KindDelegation {
			return nil
		}
		c := Child{ID: k.ID}
		reps, err := delegation.Reports(tx, k.ID)
		if err != nil {
			return err
		}
		var seq int64
		var last string
		for _, r := range reps {
			if r.Outcome == delegation.OutcomeDone || r.Outcome == delegation.OutcomeBlocked {
				seq, last = r.Seq, r.Outcome
			}
		}
		switch {
		case k.Phase == domain.PhaseDropped:
			c.Ended, c.Outcome = true, string(domain.PhaseDropped)
		case k.Phase == domain.PhaseDone:
			c.Ended, c.Outcome = true, string(domain.PhaseDone)
		case strings.HasPrefix(k.StatusLabel, "blocked: ") || last == delegation.OutcomeBlocked:
			c.Ended, c.Outcome = true, delegation.OutcomeBlocked
		}
		if c.Ended {
			c.Key = k.ID + ":" + strconv.FormatInt(seq, 10)
			if seq == 0 {
				c.Key = k.ID + ":" + c.Outcome
			}
		}
		out = append(out, c)
		return nil
	}
	for _, k := range kids {
		if k.Kind == domain.KindFlowTurn {
			sub, err := items.Children(tx, k.ID)
			if err != nil {
				return nil, err
			}
			for _, g := range sub {
				if err := add(g); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := add(k); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scope is what decisions.Effective reads for a flow: the project's and the flow's row overrides and the permission
// card of the Agent the executor acting for the flow belongs to (§7.2): the coordinator, or a playbook step's executor.
func (s *Service) scope(tx *store.Tx, it domain.Item, sp Spec, pol policy.Policy, pv int, now time.Time, executor string) (decisions.Scope, error) {
	sc := decisions.Scope{Project: it.Project, FlowRows: sp.Autonomy, Now: now, PolicyVersion: pv}
	rows, err := projectRows(tx, it.Project)
	if err != nil {
		return sc, err
	}
	sc.ProjectRows = rows
	card, err := cardOf(tx, pol, executor)
	if err != nil {
		return sc, err
	}
	sc.Card = &card
	return sc, nil
}

// cardOf is the permission card of the declaration executor belongs to (§14.5).
func cardOf(tx *store.Tx, pol policy.Policy, executor string) (policy.Card, error) {
	t, err := executors.Resolve(tx, pol, executors.Want{Executor: executor, Source: executors.SourceExplicit, Runner: executors.RunnerMainSession})
	if err != nil {
		return policy.Card{}, err
	}
	return pol.Card(t.Key), nil
}

// actor is the executor acting for the flow now: the coordinator; for a playbook flow the executor of the turn in flight,
// else of the current step's role.
func actor(sp Spec, f Facts) string {
	if sp.Driver != DriverPlaybook {
		return sp.Coordinator
	}
	if t := sp.State.Turn; t != nil && t.Executor != "" {
		return t.Executor
	}
	if sp.Graph != nil {
		if step, _, ok := sp.Graph.Step(sp.State.Step); ok && step.Role != "" {
			if e := f.Roles[RoleRun{step.Role, runnerOf(sp.Graph, step, step.Role)}]; e != "" {
				return e
			}
			if ex := sp.RoleExecutor[sp.ownKey(step.Role)].Executors(); len(ex) > 0 {
				return ex[0]
			}
		}
	}
	return ""
}

// autonomy gives all 16 effective rows in one call (decisions.EffectiveAll): true is automatic.
func (s *Service) autonomy(tx *store.Tx, it domain.Item, sp Spec, f Facts, pol policy.Policy, pv int, now time.Time) (map[domain.AskClass]bool, error) {
	sc, err := s.scope(tx, it, sp, pol, pv, now, actor(sp, f))
	if err != nil {
		return nil, err
	}
	out := map[domain.AskClass]bool{}
	for _, r := range decisions.EffectiveAll(pol, sc) {
		out[r.Row] = r.Value == policy.AutonomyAuto
	}
	return out, nil
}

// authoredByOwner reports whether the subject is the owner's own change (§7.2). Two things count, unknown being not the
// owner: a source event attached to the flow or that started it, carrying the subject key, whose verified sender is the
// owner; or, when the subject is the flow item itself (the flow has no external subject), the pull request the flow's
// own turn opened under a push_branch permit it was granted. A flow that holds a pull-request event opened by anyone
// else, or by an unknown sender, never gets the second reading: the source event is the authority there. For a flow
// with an integration branch the branch holds the changes of every unit it ever started, so the two negative facts on
// a unit (a key registered for it, a pull-request event not opened by the owner) are read before either reading and
// rule both out; the flow's own negative facts keep their place in each reading.
func (s *Service) authoredByOwner(tx *store.Tx, flow string, sp Spec, subject string) bool {
	units, err := unitItems(tx, flow, sp)
	if err != nil {
		return false
	}
	for _, u := range units {
		if keys, err := items.Correlations(tx, u); err != nil || len(keys) != 0 {
			return false
		}
		for _, ev := range s.sourceEvents(tx, u) {
			if strings.HasSuffix(ev.Type, ".opened") && (s.o.OwnerOf == nil || !s.o.OwnerOf(tx, ev)) {
				return false
			}
		}
	}
	foreign := false
	for _, ev := range s.sourceEvents(tx, flow) {
		if !strings.HasSuffix(ev.Type, ".opened") {
			continue
		}
		if s.o.OwnerOf == nil || !s.o.OwnerOf(tx, ev) {
			foreign = true
			continue
		}
		if hasKey(ev, subject) {
			return true
		}
	}
	if subject != flow || foreign {
		return false
	}
	keys, err := items.Correlations(tx, flow)
	return err == nil && len(keys) == 0 && s.pushedOwnBranch(tx, flow, units)
}

// unitItems are the units a flow with an integration branch ever started (items.UnitsOf, those with spec.flow): the
// integration branch carries the changes of all of them, whatever their outcome.
func unitItems(tx *store.Tx, flow string, sp Spec) ([]string, error) {
	if sp.Integration == "" || sp.Origin == OriginUnit {
		return nil, nil
	}
	us, err := items.UnitsOf(tx, flow)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, u := range us {
		if items.IsFlow(u) {
			out = append(out, u.ID)
		}
	}
	return out, nil
}

// pushedOwnBranch reports whether the flow's playbook step engine (stepPermit, Turn empty) was granted push_branch for
// the flow itself and that grant was not revoked or declined: its implement turn opened the pull request, so the flow
// authored it. A flow with an integration branch (plan-units) has no push step of its own: its unit subflows pushed the
// branch the final merge brings into the default branch, so their step grants count the same way. A permit a turn
// asked for by hand through flow.permit carries the turn and is not trusted.
func (s *Service) pushedOwnBranch(tx *store.Tx, flow string, units []string) bool {
	for _, sub := range append([]string{flow}, units...) {
		ps, err := decisions.FlowPermits(tx, sub)
		if err != nil {
			return false
		}
		for _, p := range ps {
			if p.Effect == domain.ClassPushBranch && p.Subject == sub && p.Turn == "" && (p.State == decisions.PermitGranted || p.State == decisions.PermitUsed) {
				return true
			}
		}
	}
	return false
}

func hasKey(ev domain.SourceEvent, key string) bool {
	for _, k := range ev.CorrelationKeys {
		if k == key {
			return true
		}
	}
	return false
}

// sourceEvents are the source events the flow item holds, oldest first: the ones attached to it (followmsg.attached)
// and the one it was proposed from (an item accepted from a proposal, then made a flow by hand).
func (s *Service) sourceEvents(tx *store.Tx, flow string) []domain.SourceEvent {
	evs, err := runner.Held(tx, flow, nil)
	if err != nil {
		return nil
	}
	return evs
}

func notFound(err error) bool {
	de, ok := err.(*domain.Error)
	return ok && de.Code == domain.CodeNotFound
}
