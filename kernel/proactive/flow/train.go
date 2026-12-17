package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ---- playbooks: finding one, and the spec of a new playbook flow ----

// playbook finds a loaded playbook: <pack>/<id>, or a bare id that exactly one loaded pack declares.
func (s *Service) playbook(ref string) (*packs.Pack, *packs.Playbook, error) {
	if s.o.Packs == nil {
		return nil, nil, conflict("packs are not loaded", "start a coordinator flow with --coordinator <executor>")
	}
	name, id, scoped := strings.Cut(ref, "/")
	if !scoped {
		id, name = ref, ""
	}
	var pk *packs.Pack
	var pb *packs.Playbook
	for _, p := range s.o.Packs.List() {
		if name != "" && p.Name != name {
			continue
		}
		if b, ok := p.Playbook(id); ok {
			if pb != nil {
				return nil, nil, conflict("playbook "+id+" is declared by packs "+pk.Name+" and "+p.Name, "name it as <pack>/"+id)
			}
			pk, pb = p, b
		}
	}
	if pb == nil {
		return nil, nil, conflict("playbook "+ref+" is not loaded", "apa pack list shows the loaded packs; or start a coordinator flow with --coordinator <executor>")
	}
	return pk, pb, nil
}

// playbookSpec is spec.flow of a new playbook flow: the graph copied and the pack version pinned, the playbook's budget
// defaults and requirements, the first step.
func playbookSpec(pk *packs.Pack, pb *packs.Playbook) Spec {
	g := *pb
	b := Budget{MaxTurns: DefaultMaxTurns, MaxAgain: DefaultMaxAgain, MaxIdle: DefaultMaxIdle, MaxParallel: DefaultMaxParallel}
	for _, v := range []struct {
		dst *int
		v   int
	}{{&b.MaxTurns, pb.Budget.MaxTurns}, {&b.MaxAgain, pb.Budget.MaxAgain}, {&b.MaxIdle, pb.Budget.MaxIdle}, {&b.MaxParallel, pb.Budget.MaxParallel}} {
		if v.v > 0 {
			*v.dst = v.v
		}
	}
	return Spec{V: 1, Driver: DriverPlaybook, Playbook: pb.ID, Pack: pk.Name + "@" + pk.Version, Graph: &g, Requires: pb.Requires, Budget: b,
		State: State{Step: pb.Steps[0].ID, Gen: 1}}
}

// createFlow creates a flow item the kernel starts (a unit subflow, a release) in the caller's transaction, with its
// item.created and flow.started events: the next Sync starts its first step.
func createFlow(c *command.Ctx, it domain.Item, parent string, sp Spec, reason string) (domain.Item, error) {
	var err error
	if it.Spec, err = withSpec(nil, "flow", sp); err != nil {
		return it, err
	}
	it, snap, err := items.Create(c.Tx, it, parent, c.Now())
	if err != nil {
		return it, err
	}
	if _, err := command.Bump(c.Tx, it.ID); err != nil {
		return it, err
	}
	if _, err := c.Emit(domain.Event{Type: domain.EvItemCreated, Object: it.ID, Reason: reason, Payload: snap}); err != nil {
		return it, err
	}
	return it, emitFlow(c, domain.EvFlowStarted, it.ID, reason, map[string]any{"driver": sp.Driver, "playbook": sp.Playbook, "pack": sp.Pack,
		"budget": sp.Budget, "parent_flow": sp.ParentFlow, "unit": sp.Unit, "train": sp.Train})
}

// ---- units ----

// IntegrationBranch names the branch the units of a flow are delivered through: each unit starts from it and merges
// into it, and the flow's last merge brings it into the default branch (§7.3). It is not the flow's own working
// branch (apa/<flow>): git cannot keep both a branch and a namespace of that name.
func IntegrationBranch(flow string) string { return "apa/" + flow + "-integration" }

// startUnit starts the unit subflow of one unit of the flow's expand or subflow step (§7.3): a child item of the flow
// in its project, its playbook taken from the same pack (a new flow pins the pack version it starts with).
func (s *Service) startUnit(c *command.Ctx, flow domain.Item, sp *Spec, a Action) error {
	st := &sp.State
	i := slices.IndexFunc(st.Units, func(u UnitState) bool { return u.ID == a.Unit })
	step, _, ok := sp.Graph.Step(st.Step)
	if i < 0 || !ok {
		return fmt.Errorf("flow %s: unit %s of step %s is not planned", flow.ID, a.Unit, st.Step)
	}
	ref := step.Subflow
	if step.Expand != nil {
		ref = step.Expand.Unit
	}
	pbPack, _, _ := strings.Cut(sp.Pack, "@")
	pk, pb, err := s.playbook(pbPack + "/" + ref)
	if err != nil {
		return err
	}
	u := &st.Units[i]
	child := playbookSpec(pk, pb)
	child.Origin, child.ParentFlow, child.Unit = OriginUnit, flow.ID, u.ID
	child.Autonomy = sp.Autonomy
	if step.Expand != nil {
		child.Integration = sp.Integration
	}
	child.RoleExecutor = sp.RoleExecutor
	title, body := flow.Title, flow.Body
	if step.Kind() != packs.StepKindSubflow {
		title = u.Title
		if body, err = plannedBrief(c.Tx, st.PlanTurn, u.ID); err != nil {
			return err
		}
	}
	child.Until = strings.TrimSpace(title)
	child.Depth = sp.Depth // a unit runs in its flow's chain
	it, err := createFlow(c, domain.Item{Phase: domain.PhaseOpen, Kind: "task", Title: title, Body: body, Priority: flow.Priority, Project: flow.Project,
		ItemKernelState: domain.ItemKernelState{ChainDepth: sp.Depth}}, flow.ID, child, "unit "+u.ID+" of flow "+flow.ID)
	if err != nil {
		return err
	}
	u.Item = it.ID
	return nil
}

// plannedBrief is the whole brief of a planned unit, as the planning turn reported it (its result keeps the plan; the
// flow's state does not). A flow planned before the state named its planning turn has none: the unit starts without.
func plannedBrief(tx *store.Tx, turn, unit string) (string, error) {
	if turn == "" {
		return "", nil
	}
	ti, err := items.Get(tx, turn)
	if err != nil {
		return "", err
	}
	if _, res, ok := turnOf(ti); ok && res != nil {
		for _, pu := range res.Units {
			if pu.ID == unit {
				return strings.TrimSpace(pu.Brief), nil
			}
		}
	}
	return "", nil
}

// dropUnits ends the unit subflows still running when their flow ends: the unit item is dropped and its turn in
// flight closed (its run stops because its item ended).
func (s *Service) dropUnits(c *command.Ctx, sp Spec) error {
	for _, u := range sp.State.Units {
		if u.State != UnitRunning || u.Item == "" {
			continue
		}
		ui, err := items.Get(c.Tx, u.Item)
		if notFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if ui.Phase.Terminal() {
			continue
		}
		if usp, ok := specOf(ui); ok && usp.State.Turn != nil && usp.State.Turn.ID != "" {
			if err := s.closeTurn(c, usp.State.Turn.ID, "flow_ended"); err != nil {
				return err
			}
		}
		_, _, snap, err := items.Revise(c.Tx, u.Item, "flow.unit_dropped", c.Now(), func(x *domain.Item) error {
			x.Phase, x.WaitingOn, x.Ask = domain.PhaseDropped, nil, nil
			return nil
		})
		if err != nil {
			return err
		}
		if _, err := command.Bump(c.Tx, u.Item); err != nil {
			return err
		}
		if _, err := c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: u.Item, Reason: "unit dropped: its flow ended", Payload: snap}); err != nil {
			return err
		}
	}
	return nil
}

// ---- the release train (§7.3; no table: derived from the flows waiting at a release_train step) ----

// TrainPrefix names a project's release train timer: flow_train_<project>.
const TrainPrefix = "flow_train_"

// TrainTimerID is the release train timer of a project.
func TrainTimerID(project string) string { return TrainPrefix + project }

// trainFlows are a project's active flows sorted out for the release train: the members at the station (oldest first),
// the release in progress, and whether a delivery flow (a playbook with a release_train step, not at the station) is in
// flight. One read of the project's active flows through the partial index items_flow_active.
type trainFlows struct {
	station  []domain.Item
	since    map[string]time.Time
	release  string
	inFlight bool
}

func readTrain(tx *store.Tx, project string) (trainFlows, error) {
	var t trainFlows
	fs, err := items.ActiveFlowsOf(tx, project)
	if err != nil {
		return t, err
	}
	t.since = map[string]time.Time{}
	for _, f := range fs {
		sp, ok := specOf(f)
		if !ok || sp.Driver != DriverPlaybook || sp.Graph == nil {
			continue
		}
		if sp.Train != nil {
			t.release = f.ID
			continue
		}
		w := sp.State.Wait
		switch {
		case w != nil && w.Kind == WaitTrain && w.Ref == "":
			t.station = append(t.station, f)
			t.since[f.ID] = w.Since
		case w != nil && w.Kind == WaitTrain:
		case f.Phase == domain.PhaseReview || w != nil && w.Kind == WaitHold:
			// Not in flight: a delivery left for the owner's acceptance, or held by the owner, does not keep the
			// project from being quiet (it would hold every later member to max_wait_hours).
		case delivers(sp.Graph):
			t.inFlight = true
		}
	}
	slices.SortStableFunc(t.station, func(a, b domain.Item) int { return t.since[a.ID].Compare(t.since[b.ID]) })
	return t, nil
}

// delivers reports whether a playbook ends at the release train (a delivery playbook).
func delivers(pb *packs.Playbook) bool {
	return slices.ContainsFunc(pb.Steps, func(s packs.Step) bool { return s.Wait == packs.WaitReleaseTrain })
}

// affectsRuntime reports whether a member's latest change touches the running system: it says so, or a path matches the
// project's runtime paths.
func affectsRuntime(sp Spec, rt []string) bool {
	c := sp.State.Change
	if c == nil {
		return false
	}
	return c.AffectsRuntime || slices.ContainsFunc(c.Paths, func(p string) bool {
		return slices.ContainsFunc(rt, func(pat string) bool { return domain.PathMatch(pat, p) })
	})
}

// recompute decides the project's release train in the caller's transaction (§3.9 of the W29 design): no member, no
// timer; a release in progress, the members wait for it to end; otherwise departure is now when a member affects the
// runtime, else at the earlier of the first member's boarding plus max_wait_hours and the start of quiet (no delivery
// flow in flight) plus quiet_min. The timer flow_train_<project> holds that time; a timer already set no later than it
// is kept (it holds the start of quiet). fired is true when that timer fired: quiet has lasted. When the time has come
// the release departs.
func (s *Service) recompute(c *command.Ctx, project string, fired bool) error {
	t, err := readTrain(c.Tx, project)
	if err != nil {
		return err
	}
	id := TrainTimerID(project)
	if len(t.station) == 0 || t.release != "" {
		if err := clock.Cancel(c.Tx, id); err != nil && !notFound(err) {
			return err
		}
		return nil
	}
	p, err := projects.Get(c.Tx, project)
	if err != nil {
		return err
	}
	cfg := p.ReleaseTrain.Effective()
	now := c.Now().UTC()
	runtime := slices.ContainsFunc(t.station, func(f domain.Item) bool { sp, _ := specOf(f); return affectsRuntime(sp, cfg.RuntimePaths) })
	target, reason := t.since[t.station[0].ID].Add(time.Duration(cfg.MaxWaitHours)*time.Hour).UTC(), DepartMaxWait
	cur, armed, err := clock.Get(c.Tx, id)
	if err != nil {
		return err
	}
	if !t.inFlight {
		quiet := now.Add(time.Duration(cfg.QuietMin) * time.Minute)
		switch {
		case fired: // every start of quiet recomputes and sets the timer, so a timer that fired while quiet ends it
			quiet = now
		case armed && !cur.At.After(quiet) && cur.At.Before(target):
			quiet = cur.At.UTC()
		}
		if quiet.Before(target) {
			target, reason = quiet, DepartQuiet
		}
	}
	if runtime {
		target, reason = now, DepartRuntime
	}
	if now.Before(target) {
		if armed && cur.At.Equal(target) {
			return nil
		}
		if err := clock.Cancel(c.Tx, id); err != nil && !notFound(err) {
			return err
		}
		_, err := clock.Add(c.Tx, domain.Timer{ID: id, Target: project, Kind: domain.TimerWaitUntil, At: target})
		return err
	}
	if err := clock.Cancel(c.Tx, id); err != nil && !notFound(err) {
		return err
	}
	return s.depart(c, p, cfg, t.station, reason)
}

// depart starts the release of the members (§7.3): one release flow of the project's release playbook (at most one at a
// time), the members listed on it; each member's wait now refers to it.
func (s *Service) depart(c *command.Ctx, p domain.Project, cfg domain.ReleaseTrain, members []domain.Item, reason string) error {
	pk, pb, err := s.playbook(cfg.Playbook)
	if err != nil {
		return err
	}
	ids := make([]string, len(members))
	var body strings.Builder
	for i, m := range members {
		ids[i] = m.ID
		fmt.Fprintf(&body, "- %s %s\n", m.ID, oneLine(m.Title))
	}
	sp := playbookSpec(pk, pb)
	sp.Origin, sp.Train = OriginTrain, &TrainSpec{Project: p.ID, Members: ids, Reason: reason}
	sp.Until = domain.T("这一班的改动已部署到运行环境并通过验证", "The changes of this release are deployed and verified")
	title := fmt.Sprintf(domain.T("发版 %s：%d 项改动", "Release %s: %d changes"), p.Name, len(ids))
	r, err := createFlow(c, domain.Item{Phase: domain.PhaseOpen, Kind: "task", Title: title, Body: body.String(), Project: p.ID}, "", sp,
		"release train departed: "+reason)
	if err != nil {
		return err
	}
	for _, m := range ids {
		_, _, snap, err := items.Revise(c.Tx, m, "flow.train_departed", c.Now(), func(x *domain.Item) error {
			msp, ok := specOf(*x)
			if !ok || msp.State.Wait == nil {
				return nil
			}
			msp.State.Wait.Ref = r.ID
			var err error
			x.Spec, err = withSpec(x.Spec, "flow", msp)
			return err
		})
		if err != nil {
			return err
		}
		if _, err := command.Bump(c.Tx, m); err != nil {
			return err
		}
		if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: m, Reason: "boarded release " + r.ID, Payload: snap}); err != nil {
			return err
		}
	}
	return nil
}

type trainIn struct {
	Project string `json:"project"`
	// Fired is true when the project's train timer fired (quiet has lasted); the maintenance scan recomputes with false,
	// so it keeps the start of quiet the timer holds instead of ending the quiet window.
	Fired bool `json:"fired,omitempty"`
}

// trainSpec is the internal command flow.train: recompute a project's release train (its timer fired, or the
// maintenance scan), departing when the time has come.
func (s *Service) trainSpec() command.Spec {
	return command.Spec{Name: "flow.train", Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, KeepVersion: true, Unbounded: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			var v trainIn
			if err := decode(in, &v); err != nil {
				return authz.Object{}, err
			}
			if blank(v.Project) {
				return authz.Object{}, invalid("project is required")
			}
			return authz.Object{ID: v.Project}, nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			var v trainIn
			_ = decode(c.Input, &v)
			return map[string]any{"project": v.Project}, s.recompute(c, v.Project, v.Fired)
		}}
}

// trainProjects are the projects with members at a release train station (the scan recomputes each).
func trainProjects(tx *store.Tx) ([]string, error) {
	fs, err := items.ActiveFlows(tx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range fs {
		sp, ok := specOf(f)
		if ok && f.Project != "" && sp.State.Wait != nil && sp.State.Wait.Kind == WaitTrain && sp.State.Wait.Ref == "" && !slices.Contains(out, f.Project) {
			out = append(out, f.Project)
		}
	}
	return out, nil
}
