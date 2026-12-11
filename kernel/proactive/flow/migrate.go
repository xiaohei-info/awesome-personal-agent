package flow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Reasons recorded by the goal migration (§16.5).
const (
	ReasonMigrated        = "migrated_to_flow"
	ReasonWrapUpRetired   = "goal_wrap_up_retired"
	askGoalWrapUp         = "goal_wrap_up" // the retired question code, recognized only here
	migratedWatchPrefixZh = "持续关注："
	migratedWatchPrefixEn = "Keep an eye on: "
)

// oldGoal is the part of a retired goal's spec the migration reads (kernel/proactive/goal until W29). It is read only.
type oldGoal struct {
	Mode      string `json:"mode"`
	Watch     string `json:"watch"`
	Until     string `json:"until"`
	Standing  bool   `json:"standing"`
	IdleLimit *int   `json:"idle_limit"`
	Drive     *struct {
		MaxRounds    *int   `json:"max_rounds"`
		CwdMode      string `json:"cwd_mode"`
		ReuseSession *bool  `json:"reuse_session"`
	} `json:"drive"`
	State *struct {
		RoundsUsed      int        `json:"rounds_used"`
		NextAt          *time.Time `json:"next_at"`
		SessionID       string     `json:"session_id"`
		SessionExecutor string     `json:"session_executor"`
	} `json:"state"`
	IdleRounds int `json:"idle_rounds"`
}

type migrateIn struct {
	ID string `json:"id"`
}

// migrated builds the flow of a retired goal (§16.5 and §3.11 of the W29 design). schedule is the bound schedule's
// expression and executor when it is enabled.
func migrated(it domain.Item, pol policy.Policy, schedule, executor string, unfinished []string, now time.Time) (Spec, domain.Phase, *WaitState) {
	var g oldGoal
	_ = json.Unmarshal(it.Spec, &g)
	drive := g.Mode == "drive"
	sp := Spec{V: 1, Driver: DriverCoordinator, Budget: Budget{MaxTurns: DefaultMaxTurns, MaxAgain: DefaultMaxAgain, MaxIdle: DefaultMaxIdle, MaxParallel: DefaultMaxParallel},
		State: State{Step: StepTurn, Gen: 1}}
	sp.Coordinator = executor
	if sp.Coordinator == "" && g.State != nil {
		sp.Coordinator = g.State.SessionExecutor
	}
	if sp.Coordinator == "" {
		sp.Coordinator = pol.MainExecutor
	}
	switch {
	case strings.TrimSpace(g.Until) != "":
		sp.Until = strings.TrimSpace(g.Until)
	default:
		watch := strings.TrimSpace(g.Watch)
		if watch == "" {
			watch = it.Title
		}
		sp.Until = domain.T(migratedWatchPrefixZh, migratedWatchPrefixEn) + watch
	}
	if !drive {
		sp.Cadence = schedule
	}
	if drive {
		sp.Budget.MaxTurns = 10
		if g.Drive != nil && g.Drive.MaxRounds != nil {
			sp.Budget.MaxTurns = *g.Drive.MaxRounds
		}
		if sp.Budget.MaxTurns == 0 {
			sp.Budget.MaxTurns = MaxTurnsCap
		}
	}
	idle := DefaultMaxIdle
	if !drive {
		idle = 3
	}
	if g.IdleLimit != nil {
		idle = *g.IdleLimit
	}
	if g.Standing {
		idle = 0
	}
	sp.Budget.MaxIdle = idle
	sp.Launch.ReuseSession = drive
	if g.Drive != nil {
		sp.Launch.CwdMode = g.Drive.CwdMode
		if g.Drive.ReuseSession != nil {
			sp.Launch.ReuseSession = *g.Drive.ReuseSession
		}
	}
	if g.State != nil {
		sp.State.Turns, sp.Launch.Session = g.State.RoundsUsed, g.State.SessionID
	}
	sp.State.Idle = g.IdleRounds
	phase := it.Phase
	var wait *WaitState
	switch {
	case it.Phase == domain.PhaseNeedsInput && it.Ask != nil && string(it.Ask.Code) == askGoalWrapUp && it.Ask.Resolution == nil:
		phase = domain.PhaseReview
	case it.Phase == domain.PhaseWaiting && len(unfinished) > 0: // waiting on delegated work: wait for all of it, with a limit
		wait = &WaitState{Kind: WaitChildren, Mode: "all", Children: unfinished, Since: now, Until: at(now.Add(ChildrenWait))}
	case g.State != nil && g.State.NextAt != nil && g.State.NextAt.After(now) && it.Phase != domain.PhaseNeedsInput && it.Phase != domain.PhaseReview:
		wait = &WaitState{Kind: WaitTime, Since: now, Until: at(*g.State.NextAt)}
	case it.Phase == domain.PhaseWaiting: // waiting on something the kernel does not know: a turn looks again
		phase = domain.PhaseOpen
	}
	if wait != nil {
		phase = domain.PhaseWaiting
	}
	sp.State.Wait = wait
	return sp, phase, wait
}

// migrateSpec is the internal command flow.migrate_goal (§16.5): it turns one unfinished goal into a coordinator flow,
// once. A goal that already has spec.flow is left as it is, so running it again changes nothing.
func (s *Service) migrateSpec() command.Spec {
	parse := func(in json.RawMessage) (migrateIn, error) {
		var v migrateIn
		return v, decode(in, &v)
	}
	return command.Spec{Name: "flow.migrate_goal", Action: authz.ActionUpdateOwn, Group: authz.GroupInternal, KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := itemObject(tx, v.ID)
			return o, err
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			it, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			if it.Kind != domain.KindGoal || it.Phase.Terminal() || items.IsFlow(it) {
				return map[string]any{"id": it.ID, "migrated": false}, nil
			}
			_, pol, err := policy.Current(c.Tx)
			if err != nil {
				return nil, err
			}
			schedule, executor, err := boundSchedule(c.Tx, it.ID)
			if err != nil {
				return nil, err
			}
			var unfinished []string
			cs, err := children(c.Tx, it.ID)
			if err != nil {
				return nil, err
			}
			for _, ch := range cs {
				if !ch.Ended {
					unfinished = append(unfinished, ch.ID)
				}
			}
			sp, phase, wait := migrated(it, pol, schedule, executor, unfinished, c.Now())
			reason := "goal migrated to a flow"
			if phase == domain.PhaseReview && it.Phase == domain.PhaseNeedsInput {
				reason = ReasonWrapUpRetired
			}
			_, after, snap, err := items.Revise(c.Tx, it.ID, "flow.migrate_goal", c.Now(), func(x *domain.Item) error {
				var err error
				if x.Spec, err = withSpec(x.Spec, "flow", sp); err != nil {
					return err
				}
				x.Phase = phase
				x.WaitingOn = nil
				if phase == domain.PhaseWaiting {
					x.WaitingOn = waitingOn(sp)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			if _, err := command.Bump(c.Tx, it.ID); err != nil {
				return nil, err
			}
			typ := domain.EvItemUpdated
			if after.Phase != it.Phase {
				typ = domain.EvItemPhaseChanged
			}
			if _, err := c.Emit(domain.Event{Type: typ, Object: it.ID, Reason: reason, Payload: snap}); err != nil {
				return nil, err
			}
			if wait != nil {
				if err := armTimer(c.Tx, it.ID, wait.Until); err != nil {
					return nil, err
				}
			}
			return map[string]any{"id": it.ID, "migrated": true}, emitFlow(c, domain.EvFlowMigrated, it.ID, reason,
				map[string]any{"coordinator": sp.Coordinator, "cadence": sp.Cadence, "budget": sp.Budget, "phase": phase})
		}}
}

// boundSchedule is the enabled schedule bound to a goal (instances.ForGoal): its expression and executor parameter.
func boundSchedule(tx *store.Tx, goal string) (schedule, executor string, err error) {
	ins, err := instances.ForGoal(tx, goal)
	if err != nil {
		return "", "", err
	}
	for _, in := range ins {
		var p struct {
			Schedule string `json:"schedule"`
			Executor string `json:"executor"`
		}
		_ = json.Unmarshal(in.Params, &p)
		if executor == "" {
			executor = p.Executor
		}
		if in.Enabled && schedule == "" {
			schedule = p.Schedule
		}
	}
	return schedule, executor, nil
}

// Migrate turns every unfinished goal into a coordinator flow, once and idempotently (§16.5): flow.migrate_goal per
// goal, then the goal's enabled schedules are turned off (instance.toggle, reason migrated_to_flow); their records stay.
// Run at every start; goals that are already flows are skipped.
func (s *Service) Migrate(ctx context.Context) (int, error) {
	var goals []string
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		all, err := items.List(tx, items.Filter{Kind: domain.KindGoal})
		for _, it := range all {
			if !it.Phase.Terminal() && !items.IsFlow(it) {
				goals = append(goals, it.ID)
			}
		}
		return err
	}); err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, id := range goals {
		b, _ := json.Marshal(migrateIn{ID: id})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "flow.migrate_goal", Input: b, Owner: s.o.Owner,
			IdemKey: "flow:migrate:" + id, Chain: command.Chain{Mode: command.ChainKeep, From: id}}); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	// Schedules of goals that are now flows (this run, or an earlier one interrupted before this step).
	var stop []string
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		all, err := items.List(tx, items.Filter{Kind: domain.KindGoal})
		if err != nil {
			return err
		}
		for _, it := range all {
			if !items.IsFlow(it) {
				continue
			}
			ins, err := instances.ForGoal(tx, it.ID)
			if err != nil {
				return err
			}
			for _, in := range ins {
				if in.Enabled {
					stop = append(stop, in.ID)
				}
			}
		}
		return nil
	}); err != nil {
		return n, errors.Join(append(errs, err)...)
	}
	for _, id := range stop {
		b, _ := json.Marshal(map[string]any{"id": id, "enabled": false, "reason": ReasonMigrated})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "instance.toggle", Input: b, Owner: s.o.Owner}); err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
