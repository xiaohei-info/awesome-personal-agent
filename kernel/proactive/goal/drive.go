package goal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Relay wakeup delays for drive-mode lifecycle transitions (§7.3).
const (
	DelegationWakeCooldown    = 30 * time.Second
	ResumeAfterAnswerCooldown = 5 * time.Second
)

const driveTimerPrefix = "goal_drive_"

// DriveTimerID is the clock timer id of a drive-mode goal instance's one-shot relay timer.
func DriveTimerID(instanceID string) string { return driveTimerPrefix + instanceID }

// Owns reports whether c is a drive relay timer owned by this package.
func Owns(c clock.Command) bool {
	return c.Target != "" && c.TimerID == DriveTimerID(c.Target)
}

// HandleTimer fires a drive relay timer inside the clock's transaction: it appends instance.fired with chain_depth 0
// so long multi-round drives do not trip ChainDepthThreshold. If the instance or goal is no longer eligible to drive,
// it returns nil so the clock deletes the timer silently.
func HandleTimer(tx *store.Tx, c clock.Command) error {
	if !Owns(c) {
		return domain.NewError(domain.CodeInvalidRequest, "timer "+c.TimerID+" is not handled by the goal module", "route through goal.Owns")
	}
	in, err := instances.Get(tx, c.Target)
	if isNotFound(err) || (err == nil && !in.Enabled) {
		return nil
	}
	if err != nil {
		return err
	}
	goalID := instances.GoalOf(in.Params)
	if goalID == "" {
		return nil
	}
	g, err := items.Get(tx, goalID)
	if isNotFound(err) || (err == nil && (g.Kind != domain.KindGoal || g.Phase != domain.PhaseOpen)) {
		return nil
	}
	if err != nil {
		return err
	}
	var known Spec
	_ = json.Unmarshal(object(g.Spec), &known)
	if !known.IsDrive() {
		return nil
	}
	b, err := json.Marshal(struct {
		instances.Instance
		Due time.Time `json:"due"`
	}{in, c.Due})
	if err != nil {
		return err
	}
	_, err = eventlog.Append(tx, domain.Event{
		Type:       instances.EvFired,
		Object:     in.ID,
		Actor:      c.Actor,
		Reason:     "goal drive timer elapsed",
		Payload:    b,
		ChainDepth: 0,
		At:         c.Due,
	})
	return err
}

// RecordSession records the latest succeeded drive round's usable harness session on goal.spec.state so the next round
// can prefer resuming it (§7.3). No-op when the goal is not in drive mode, sessionID is empty, or already recorded.
func RecordSession(ctx context.Context, x *command.Executor, goalID, roundID, sessionID, harness, executor string) error {
	if goalID == "" || sessionID == "" {
		return nil
	}
	var (
		spec  map[string]json.RawMessage
		known Spec
		ok    bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		g, err := items.Get(tx, goalID)
		if isNotFound(err) {
			return nil
		}
		if err != nil || g.Kind != domain.KindGoal || g.Phase.Terminal() {
			return err
		}
		_ = json.Unmarshal(object(g.Spec), &known)
		if !known.IsDrive() {
			return nil
		}
		if known.State != nil && known.State.SessionID == sessionID && known.State.SessionHarness == harness && known.State.SessionExecutor == executor {
			return nil
		}
		if err := json.Unmarshal(object(g.Spec), &spec); err != nil {
			return err
		}
		ok = true
		return nil
	}); err != nil || !ok {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	st := State{Round: roundID, At: x.Now()}
	if known.State != nil {
		st = *known.State
	}
	st.SessionID, st.SessionHarness, st.SessionExecutor = sessionID, harness, executor
	spec["state"], _ = json.Marshal(st)
	in, err := json.Marshal(map[string]any{"id": goalID, "spec": spec, "reason": "goal drive: record session from " + roundID})
	if err != nil {
		return err
	}
	_, err = x.Do(ctx, command.Request{
		Identity: system,
		Command:  "item.update",
		Input:    in,
		IdemKey:  "goal:session:" + roundID + ":" + sessionID,
		Chain:    command.Chain{Mode: command.ChainKeep, From: goalID},
	})
	return err
}

// ClearSession removes the recorded drive session from goal.spec.state when a resumed session is found missing.
func ClearSession(ctx context.Context, x *command.Executor, goalID, roundID string) error {
	if goalID == "" {
		return nil
	}
	var (
		spec  map[string]json.RawMessage
		known Spec
		ok    bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		g, err := items.Get(tx, goalID)
		if isNotFound(err) {
			return nil
		}
		if err != nil || g.Kind != domain.KindGoal || g.Phase.Terminal() {
			return err
		}
		_ = json.Unmarshal(object(g.Spec), &known)
		if !known.IsDrive() || known.State == nil || known.State.SessionID == "" {
			return nil
		}
		if err := json.Unmarshal(object(g.Spec), &spec); err != nil {
			return err
		}
		ok = true
		return nil
	}); err != nil || !ok {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	st := *known.State
	st.SessionID, st.SessionHarness, st.SessionExecutor = "", "", ""
	spec["state"], _ = json.Marshal(st)
	in, err := json.Marshal(map[string]any{"id": goalID, "spec": spec, "reason": "goal drive: clear missing session on " + roundID})
	if err != nil {
		return err
	}
	_, err = x.Do(ctx, command.Request{
		Identity: system,
		Command:  "item.update",
		Input:    in,
		IdemKey:  "goal:clear-session:" + roundID,
		Chain:    command.Chain{Mode: command.ChainKeep, From: goalID},
	})
	return err
}

// armDriveTimer schedules the drive relay one-shot timer. It reuses domain.TimerWaitUntil with the distinct
// DriveTimerID prefix ("goal_drive_<instance_id>"); correct dispatch depends on goal.Owns being checked before
// the items.HandleTimer fallback in cli/serve/assemble.go (and test clock routers).
func armDriveTimer(ctx context.Context, st *store.Store, instanceID string, at time.Time) error {
	return st.Update(ctx, func(tx *store.Tx) error {
		if err := clock.Cancel(tx, DriveTimerID(instanceID)); err != nil && !isNotFound(err) {
			return err
		}
		_, err := clock.Add(tx, domain.Timer{ID: DriveTimerID(instanceID), Target: instanceID, Kind: domain.TimerWaitUntil, At: at.UTC()})
		return err
	})
}

func cancelDriveTimer(ctx context.Context, st *store.Store, instanceID string) error {
	return st.Update(ctx, func(tx *store.Tx) error {
		if err := clock.Cancel(tx, DriveTimerID(instanceID)); err != nil && !isNotFound(err) {
			return err
		}
		return nil
	})
}

// roundActivity inspects ledger state created during r's execution window for objective progress and waiting delegations.
func roundActivity(tx *store.Tx, r Round) (activeDelegation, ledgerActivity bool, err error) {
	kids, err := items.Children(tx, r.Goal.ID)
	if err != nil {
		return false, false, err
	}
	for _, k := range kids {
		if k.Kind != domain.KindDelegation {
			continue
		}
		if !k.CreatedAt.Before(r.Item.CreatedAt) {
			ledgerActivity = true
		}
		if !k.Phase.Terminal() && !strings.HasPrefix(k.StatusLabel, "blocked: ") {
			activeDelegation = true
		}
	}
	if !ledgerActivity {
		ps, err := items.Progress(tx, r.Goal.ID)
		if err != nil {
			return false, false, err
		}
		for _, p := range ps {
			// Ignore milestone progress entries folded by kernel:goal itself; only real ledger progress writes count.
			if p.Actor != system.Actor.Principal && !p.At.Before(r.Item.CreatedAt) {
				ledgerActivity = true
				break
			}
		}
	}
	return activeDelegation, ledgerActivity, nil
}

// driveProgressed applies the objective progress guard for drive mode: claiming progressed: true without real ledger
// activity (such as a new delegation or direct goal progress entry) still requires non-empty actions_taken and a
// changed status; self-reported round milestones do not satisfy this check.
func driveProgressed(res Result, known Spec, hasLedgerActivity bool) bool {
	if res.UntilMet && strings.TrimSpace(res.Verification) != "" {
		return true
	}
	if res.Progressed == nil || !*res.Progressed {
		return false
	}
	if hasLedgerActivity {
		return true
	}
	hasAction := false
	for _, a := range res.ActionsTaken {
		if strings.TrimSpace(a) != "" {
			hasAction = true
			break
		}
	}
	if !hasAction {
		return false
	}
	if known.State != nil && strings.TrimSpace(res.Status) == strings.TrimSpace(known.State.Status) {
		return false
	}
	return true
}

// parseWaitUntil validates an optional RFC 3339 wait_until timestamp strictly after now, clamping to deadline if later.
func parseWaitUntil(raw string, now time.Time, deadline *time.Time) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, s)
	if err != nil || !at.After(now) {
		return time.Time{}, false
	}
	if deadline != nil && deadline.After(now) && at.After(*deadline) {
		at = *deadline
	}
	return at.UTC(), true
}

// onDriveCommit wires drive-mode lifecycle events on commit:
//   - ReasonGoalContinues / delegation end under open drive goal → schedule short-cooldown wake (~30s)
//   - decision.answer / transition back from needs_input on goal → reset idle_rounds/rounds_used & resume
//   - decision.answer on a drive goal_round → close answered round & resume goal
//   - drive round dropped/done without Fold, or drive goal returning to open → schedule cooldown wake if eligible
//   - goal ended / waiting / needs_input / switched to watch → cancel drive timer & clear next_at
//   - run.stop on a drive round → pause drive schedule & drop stopped round (stop whole drive)
//   - instance.toggle off/on, instance.run → cancel or resume drive timer
func onDriveCommit(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Actor.Principal == system.Actor.Principal && c.Command == "item.update" {
		return nil // ignore our own state/next_at updates
	}
	switch c.Command {
	case "delegate.report", "delegate.settle":
		return handleDelegationContinues(ctx, x, c)
	case "delegate.create":
		return handleDelegateCreated(ctx, x, c)
	case "decision.answer":
		return handleAnswered(ctx, x, c)
	case "item.transition", "item.revert", "purge.object":
		return handleGoalPhaseChange(ctx, x, c)
	case "item.update":
		return handleGoalModeChange(ctx, x, c)
	case "instance.toggle":
		return handleInstanceToggle(ctx, x, c)
	case "instance.run":
		return handleInstanceRun(ctx, x, c)
	case "run.stop":
		return handleRunStopped(ctx, x, c)
	}
	return nil
}

func handleDelegationContinues(ctx context.Context, x *command.Executor, c command.Commit) error {
	var goals []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			goals = append(goals, id)
		}
	}
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		for _, seq := range c.Seqs {
			e, ok, err := readEventBySeq(tx, seq)
			if err != nil || !ok {
				if err != nil {
					return err
				}
				continue
			}
			if e.Type == domain.EvItemPhaseChanged && e.Reason == delegation.ReasonGoalContinues {
				add(e.Object)
			}
		}
		// If the owner moved a waiting drive goal back to open while a delegation was still running, ReasonGoalContinues
		// will not fire when the delegation finishes; resume the open drive goal once its delegated child ends.
		if c.Object != "" {
			if it, err := items.Get(tx, c.Object); err == nil && it.Kind == domain.KindDelegation &&
				(it.Phase.Terminal() || strings.HasPrefix(it.StatusLabel, "blocked: ")) {
				if parent, has, err := items.ParentOf(tx, it.ID); err == nil && has {
					if g, err := items.Get(tx, parent); err == nil && g.Kind == domain.KindGoal && g.Phase == domain.PhaseOpen {
						add(g.ID)
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var errs []error
	for _, g := range goals {
		errs = append(errs, scheduleGoalWake(ctx, x, g, DelegationWakeCooldown, false, true, "delegations finished"))
	}
	return errors.Join(errs...)
}

func handleDelegateCreated(ctx context.Context, x *command.Executor, c command.Commit) error {
	var goals []string
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		for _, seq := range c.Seqs {
			e, ok, err := readEventBySeq(tx, seq)
			if err != nil || !ok {
				if err != nil {
					return err
				}
				continue
			}
			if e.Type == domain.EvItemPhaseChanged {
				it, err := items.Get(tx, e.Object)
				if err == nil && it.Kind == domain.KindGoal && it.Phase == domain.PhaseWaiting {
					goals = append(goals, it.ID)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var errs []error
	for _, g := range goals {
		errs = append(errs, stopGoalDriveTimer(ctx, x, g, "waiting on delegated work"))
	}
	return errors.Join(errs...)
}

func handleAnswered(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" {
		return nil
	}
	var (
		it    domain.Item
		round Round
		isRd  bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		it, err = items.Get(tx, c.Object)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if it.Kind != domain.KindGoal {
			round, isRd, err = RoundOf(tx, it)
		}
		return err
	}); err != nil || it.ID == "" {
		return err
	}
	if it.Kind == domain.KindGoal {
		if it.Phase == domain.PhaseOpen {
			return scheduleGoalWake(ctx, x, it.ID, ResumeAfterAnswerCooldown, true, false, "owner answered goal question")
		}
		return stopGoalDriveTimer(ctx, x, it.ID, "goal left open after answer")
	}
	if isRd {
		var known Spec
		_ = json.Unmarshal(object(round.Goal.Spec), &known)
		if !known.IsDrive() {
			return nil
		}
		// If answering a round's question returned the round to open, close it so single-flight does not stall
		// and wake the next drive round (which receives the resolved Q&A via goalMaterial).
		if it.Phase == domain.PhaseOpen && it.Ask != nil && it.Ask.Resolution != nil {
			in, _ := json.Marshal(map[string]any{"id": it.ID, "to": domain.PhaseDone, "reason": "owner answered round question"})
			if _, err := x.Do(ctx, command.Request{
				Identity: system,
				Command:  "item.transition",
				Input:    in,
				IdemKey:  "goal:round-answered:" + it.ID + ":" + it.Ask.Resolution.ResolvedAt.UTC().Format(time.RFC3339Nano),
				Chain:    command.Chain{Mode: command.ChainKeep, From: it.ID},
			}); err != nil {
				return err
			}
			return scheduleGoalWake(ctx, x, round.Goal.ID, ResumeAfterAnswerCooldown, true, false, "owner answered round question")
		}
		if it.Phase == domain.PhaseDropped {
			return scheduleGoalWake(ctx, x, round.Goal.ID, ResumeAfterAnswerCooldown, false, false, "round dropped after answer")
		}
	}
	return nil
}

func handleGoalPhaseChange(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" {
		return nil
	}
	var (
		it               domain.Item
		exists           bool
		fromNeedsIn      bool
		enteredOpen      bool
		hasInstances     bool
		boundInsts       []instances.Instance
		goalSpec         Spec
		round            Round
		isRd             bool
		roundGoalSpec    Spec
		delegationParent string
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		it, err = items.Get(tx, c.Object)
		if err == nil {
			exists = true
		} else if !isNotFound(err) {
			return err
		}
		boundInsts, err = instances.ForGoal(tx, c.Object)
		if err != nil {
			return err
		}
		hasInstances = len(boundInsts) > 0
		if exists && it.Kind == domain.KindGoal {
			_ = json.Unmarshal(object(it.Spec), &goalSpec)
			if it.Phase == domain.PhaseOpen {
				for _, seq := range c.Seqs {
					e, ok, err := readEventBySeq(tx, seq)
					if err != nil || !ok {
						continue
					}
					if e.Type == domain.EvItemPhaseChanged && e.Object == it.ID {
						var p struct {
							Before *struct {
								Phase domain.Phase `json:"phase"`
							} `json:"before"`
						}
						if json.Unmarshal(e.Payload, &p) == nil && p.Before != nil {
							if p.Before.Phase == domain.PhaseNeedsInput {
								fromNeedsIn = true
							}
							if p.Before.Phase != domain.PhaseOpen {
								enteredOpen = true
							}
						}
					}
				}
			}
			return nil
		}
		if exists && it.Kind != domain.KindGoal {
			if round, isRd, err = RoundOf(tx, it); err != nil {
				return err
			}
			if isRd {
				_ = json.Unmarshal(object(round.Goal.Spec), &roundGoalSpec)
				return nil
			}
			if it.Kind == domain.KindDelegation && (it.Phase.Terminal() || strings.HasPrefix(it.StatusLabel, "blocked: ")) {
				if parent, has, err := items.ParentOf(tx, it.ID); err == nil && has {
					if g, err := items.Get(tx, parent); err == nil && g.Kind == domain.KindGoal && g.Phase == domain.PhaseOpen {
						delegationParent = g.ID
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if hasInstances {
		if !exists || it.Kind != domain.KindGoal || it.Phase != domain.PhaseOpen {
			var errs []error
			for _, in := range boundInsts {
				errs = append(errs, cancelDriveTimer(ctx, x.Store(), in.ID))
			}
			if exists && it.Kind == domain.KindGoal && !it.Phase.Terminal() {
				errs = append(errs, clearNextAt(ctx, x, it.ID, "goal paused or waiting"))
			}
			return errors.Join(errs...)
		}
		if fromNeedsIn {
			return scheduleGoalWake(ctx, x, it.ID, ResumeAfterAnswerCooldown, true, false, "goal resumed from needs_input")
		}
		if enteredOpen && goalSpec.IsDrive() {
			return scheduleGoalWake(ctx, x, it.ID, goalSpec.EffectiveCooldown(), false, true, "goal returned to open")
		}
		return nil
	}
	if isRd && roundGoalSpec.IsDrive() {
		if c.Actor.Type == domain.ActorSystem {
			// System/rule transitions (Retry, handleAnswered, handleRunStopped, or rule handBack when a round is
			// refused before launch) must never re-arm relay; if a non-goal system actor dropped the round (such as
			// rule handBack on a timer-triggered launch refusal), clear any stale next_at without arming a timer.
			if c.Actor.Principal != system.Actor.Principal && it.Phase == domain.PhaseDropped {
				return clearNextAt(ctx, x, round.Goal.ID, "drive round dropped by system")
			}
			return nil
		}
		if it.Phase == domain.PhaseDropped {
			return scheduleGoalWake(ctx, x, round.Goal.ID, roundGoalSpec.EffectiveCooldown(), false, true, "drive round dropped")
		}
		if it.Phase == domain.PhaseDone && (roundGoalSpec.State == nil || roundGoalSpec.State.Round != it.ID) {
			return settleUnfoldedDriveRound(ctx, x, round)
		}
		return nil
	}
	if delegationParent != "" {
		return scheduleGoalWake(ctx, x, delegationParent, DelegationWakeCooldown, false, true, "delegations finished")
	}
	return nil
}

func handleGoalModeChange(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" {
		return nil
	}
	var (
		cancel bool
		insts  []instances.Instance
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, c.Object)
		if isNotFound(err) || err != nil || it.Kind != domain.KindGoal {
			return err
		}
		var known Spec
		_ = json.Unmarshal(object(it.Spec), &known)
		if known.IsDrive() {
			return nil
		}
		insts, err = instances.ForGoal(tx, it.ID)
		if err != nil {
			return err
		}
		if len(insts) > 0 || (known.State != nil && known.State.NextAt != nil) {
			cancel = true
		}
		return nil
	}); err != nil || !cancel {
		return err
	}
	var errs []error
	for _, in := range insts {
		errs = append(errs, cancelDriveTimer(ctx, x.Store(), in.ID))
	}
	errs = append(errs, clearNextAt(ctx, x, c.Object, "goal switched to watch mode"))
	return errors.Join(errs...)
}

func handleInstanceToggle(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" {
		return nil
	}
	var (
		in     instances.Instance
		goalID string
		exists bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		in, err = instances.Get(tx, c.Object)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		exists = true
		goalID = instances.GoalOf(in.Params)
		return nil
	}); err != nil || !exists || goalID == "" {
		return err
	}
	if !in.Enabled {
		if err := cancelDriveTimer(ctx, x.Store(), in.ID); err != nil {
			return err
		}
		return clearNextAt(ctx, x, goalID, "goal drive paused")
	}
	return scheduleGoalWake(ctx, x, goalID, ResumeAfterAnswerCooldown, false, false, "goal drive resumed")
}

func handleRunStopped(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" || len(c.Seqs) == 0 {
		return nil
	}
	var (
		it    domain.Item
		round Round
		isRd  bool
		isDrv bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		it, err = items.Get(tx, c.Object)
		if isNotFound(err) || err != nil {
			return err
		}
		round, isRd, err = RoundOf(tx, it)
		if err != nil || !isRd {
			return err
		}
		var known Spec
		_ = json.Unmarshal(object(round.Goal.Spec), &known)
		isDrv = known.IsDrive()
		return nil
	}); err != nil || !isRd || !isDrv {
		return err
	}
	// Stopping a drive round stops the whole drive (§7.3): pause the schedule first (cancelling any relay timer and
	// clearing next_at), then drop the round so a later resume starts cleanly without hitting SkipGoalRoundActive.
	tog, _ := json.Marshal(map[string]any{"id": round.Instance, "enabled": false, "reason": "drive stopped by owner"})
	if _, err := x.Do(ctx, command.Request{
		Identity: system,
		Command:  "instance.toggle",
		Input:    tog,
		Chain:    command.Chain{Mode: command.ChainKeep, From: it.ID},
	}); err != nil {
		return err
	}
	if !it.Phase.Terminal() {
		drop, _ := json.Marshal(map[string]any{"id": it.ID, "to": domain.PhaseDropped, "reason": "drive stopped by owner"})
		if _, err := x.Do(ctx, command.Request{
			Identity: system,
			Command:  "item.transition",
			Input:    drop,
			Chain:    command.Chain{Mode: command.ChainKeep, From: it.ID},
		}); err != nil {
			return err
		}
	}
	return nil
}

func handleInstanceRun(ctx context.Context, x *command.Executor, c command.Commit) error {
	if c.Object == "" {
		return nil
	}
	var (
		in     instances.Instance
		goalID string
		isDrv  bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		in, err = instances.Get(tx, c.Object)
		if isNotFound(err) || err != nil {
			return err
		}
		goalID = instances.GoalOf(in.Params)
		if goalID == "" {
			return nil
		}
		g, err := items.Get(tx, goalID)
		if isNotFound(err) || err != nil || g.Kind != domain.KindGoal {
			return err
		}
		var known Spec
		_ = json.Unmarshal(object(g.Spec), &known)
		isDrv = known.IsDrive()
		return nil
	}); err != nil || !isDrv {
		return err
	}
	if err := cancelDriveTimer(ctx, x.Store(), in.ID); err != nil {
		return err
	}
	return clearNextAt(ctx, x, goalID, "manual drive round started")
}

// settleUnfoldedDriveRound accounts for a drive round that reached done without writing spec.status (so Fold returned
// early). It counts the round against rounds_used and idle_rounds (unless real ledger activity occurred during the
// round), enforces drive stop-loss bounds (deadline, max_rounds, idle_limit), and schedules the cooldown wake only
// if the goal remains open and eligible.
func settleUnfoldedDriveRound(ctx context.Context, x *command.Executor, r Round) error {
	var (
		g              domain.Item
		known          Spec
		spec           map[string]json.RawMessage
		instID         string
		hasActiveRound bool
		activeDel      bool
		ledgerActivity bool
		timerArmed     bool
		shouldProcess  bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, r.Item.ID)
		if isNotFound(err) || err != nil || it.Phase != domain.PhaseDone {
			return err
		}
		var res Result
		_ = json.Unmarshal(it.Spec, &res)
		if strings.TrimSpace(res.Status) != "" {
			return nil // has status; Fold owns it
		}
		g, err = items.Get(tx, r.Goal.ID)
		if isNotFound(err) || err != nil || g.Kind != domain.KindGoal || g.Phase != domain.PhaseOpen {
			return err
		}
		_ = json.Unmarshal(object(g.Spec), &known)
		if !known.IsDrive() {
			return nil
		}
		if known.State != nil && known.State.Round != "" {
			if known.State.Round == it.ID {
				return nil // already accounted for
			}
			if last, err := items.Get(tx, known.State.Round); err == nil && last.CreatedAt.After(it.CreatedAt) {
				return nil // older round finished late
			}
		}
		ins, err := instances.ForGoal(tx, g.ID)
		if err != nil {
			return err
		}
		for _, in := range ins {
			if in.Enabled {
				instID = in.ID
				break
			}
		}
		if instID == "" {
			return nil
		}
		if _, armed, err := clock.Get(tx, DriveTimerID(instID)); err != nil {
			return err
		} else {
			timerArmed = armed
		}
		kids, err := items.Children(tx, g.ID)
		if err != nil {
			return err
		}
		for _, k := range kids {
			if k.Origin != nil && k.Origin.Source == domain.OriginInstancePrefix+instID &&
				(k.Phase == domain.PhaseOpen || k.Phase == domain.PhaseNeedsInput) {
				hasActiveRound = true
			}
		}
		activeDel, ledgerActivity, err = roundActivity(tx, Round{Item: it, Goal: g, Instance: instID})
		if err != nil {
			return err
		}
		if err := json.Unmarshal(object(g.Spec), &spec); err != nil {
			return err
		}
		shouldProcess = true
		return nil
	}); err != nil || !shouldProcess {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	now := x.Now()
	st := State{Round: r.Item.ID, At: now}
	if known.State != nil {
		st = *known.State
		st.Round = r.Item.ID
		st.At = now
	}
	roundsUsed := st.RoundsUsed + 1
	st.RoundsUsed = roundsUsed
	idle := 0
	if !ledgerActivity {
		idle = known.IdleRounds + 1
	}
	maxRounds := known.EffectiveMaxRounds()
	limit := known.EffectiveIdleLimit()
	var why string
	switch {
	case !known.Standing && g.Deadline != nil && !now.Before(*g.Deadline) && known.WrapAsked != g.Deadline.UTC().Format(time.RFC3339):
		why = WhyDeadline
	case maxRounds > 0 && roundsUsed >= maxRounds:
		why = WhyRoundsLimit
	case !known.Standing && limit > 0 && idle > 0 && idle%limit == 0:
		why = WhyIdle
	}
	var nextAt *time.Time
	if why != "" {
		st.NextAt = nil
	} else if !hasActiveRound && !activeDel && !timerArmed {
		at := now.Add(known.EffectiveCooldown()).UTC()
		nextAt = &at
		st.NextAt = nextAt
	}
	if why == WhyDeadline {
		spec["wrap_asked"], _ = json.Marshal(g.Deadline.UTC().Format(time.RFC3339))
	}
	spec["state"], _ = json.Marshal(st)
	spec["idle_rounds"], _ = json.Marshal(idle)
	upd := map[string]any{"id": g.ID, "spec": spec, "reason": "goal drive: round " + r.Item.ID + " finished without status"}
	if why != "" {
		upd["ask"] = wrapUpAsk(g, why, idle, roundsUsed, "")
	}
	do := func(step, cmd string, in any) error {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		_, err = x.Do(ctx, command.Request{
			Identity: system,
			Command:  cmd,
			Input:    b,
			IdemKey:  "goal:unfolded:" + r.Item.ID + ":" + step,
			Chain:    command.Chain{Mode: command.ChainKeep, From: r.Item.ID},
		})
		return err
	}
	if err := do("state", "item.update", upd); err != nil {
		return err
	}
	if why != "" {
		if err := cancelDriveTimer(ctx, x.Store(), instID); err != nil {
			return err
		}
		return do("ask", "item.transition", map[string]any{"id": g.ID, "to": domain.PhaseNeedsInput, "reason": "goal follow-up: " + why})
	}
	if nextAt != nil {
		return armDriveTimer(ctx, x.Store(), instID, *nextAt)
	}
	return nil
}

// scheduleGoalWake arms the drive relay timer for an eligible open drive goal and updates state.next_at.
// When resetCounters is true (resuming after owner answer / needs_input), idle_rounds and state.rounds_used reset to 0.
// When keepExisting is true, an already-armed drive timer (such as a wait_until) is preserved instead of overwritten.
func scheduleGoalWake(ctx context.Context, x *command.Executor, goalID string, delay time.Duration, resetCounters, keepExisting bool, reason string) error {
	var (
		g        domain.Item
		known    Spec
		spec     map[string]json.RawMessage
		instID   string
		eligible bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		g, err = items.Get(tx, goalID)
		if isNotFound(err) || err != nil || g.Kind != domain.KindGoal || g.Phase != domain.PhaseOpen {
			return err
		}
		_ = json.Unmarshal(object(g.Spec), &known)
		if !known.IsDrive() {
			return nil
		}
		ins, err := instances.ForGoal(tx, goalID)
		if err != nil {
			return err
		}
		for _, in := range ins {
			if in.Enabled {
				instID = in.ID
				break
			}
		}
		if instID == "" {
			return nil
		}
		if keepExisting {
			if _, armed, err := clock.Get(tx, DriveTimerID(instID)); err != nil {
				return err
			} else if armed {
				return nil
			}
		}
		kids, err := items.Children(tx, goalID)
		if err != nil {
			return err
		}
		for _, k := range kids {
			if k.Origin != nil && k.Origin.Source == domain.OriginInstancePrefix+instID &&
				(k.Phase == domain.PhaseOpen || k.Phase == domain.PhaseNeedsInput) {
				return nil // active round already in flight or awaiting owner
			}
			if k.Kind == domain.KindDelegation && !k.Phase.Terminal() && !strings.HasPrefix(k.StatusLabel, "blocked: ") {
				return nil // still waiting on delegated work
			}
		}
		if err := json.Unmarshal(object(g.Spec), &spec); err != nil {
			return err
		}
		eligible = true
		return nil
	}); err != nil || !eligible {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	now := x.Now()
	nextAt := now.Add(delay).UTC()
	st := State{At: now}
	if known.State != nil {
		st = *known.State
	}
	st.NextAt = &nextAt
	if resetCounters {
		st.RoundsUsed = 0
		spec["idle_rounds"], _ = json.Marshal(0)
	}
	spec["state"], _ = json.Marshal(st)
	in, err := json.Marshal(map[string]any{"id": goalID, "spec": spec, "reason": "goal drive: " + reason})
	if err != nil {
		return err
	}
	if _, err := x.Do(ctx, command.Request{
		Identity: system,
		Command:  "item.update",
		Input:    in,
		Chain:    command.Chain{Mode: command.ChainKeep, From: goalID},
	}); err != nil {
		return err
	}
	return armDriveTimer(ctx, x.Store(), instID, nextAt)
}

func stopGoalDriveTimer(ctx context.Context, x *command.Executor, goalID, reason string) error {
	var insts []instances.Instance
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		var err error
		insts, err = instances.ForGoal(tx, goalID)
		return err
	}); err != nil {
		return err
	}
	var errs []error
	for _, in := range insts {
		errs = append(errs, cancelDriveTimer(ctx, x.Store(), in.ID))
	}
	errs = append(errs, clearNextAt(ctx, x, goalID, reason))
	return errors.Join(errs...)
}

func clearNextAt(ctx context.Context, x *command.Executor, goalID, reason string) error {
	var (
		spec  map[string]json.RawMessage
		known Spec
		need  bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		g, err := items.Get(tx, goalID)
		if isNotFound(err) || err != nil || g.Kind != domain.KindGoal || g.Phase.Terminal() {
			return err
		}
		_ = json.Unmarshal(object(g.Spec), &known)
		if known.State == nil || known.State.NextAt == nil {
			return nil
		}
		if err := json.Unmarshal(object(g.Spec), &spec); err != nil {
			return err
		}
		need = true
		return nil
	}); err != nil || !need {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	st := *known.State
	st.NextAt = nil
	spec["state"], _ = json.Marshal(st)
	in, err := json.Marshal(map[string]any{"id": goalID, "spec": spec, "reason": "goal drive: " + reason})
	if err != nil {
		return err
	}
	_, err = x.Do(ctx, command.Request{
		Identity: system,
		Command:  "item.update",
		Input:    in,
		Chain:    command.Chain{Mode: command.ChainKeep, From: goalID},
	})
	return err
}

func readEventBySeq(tx *store.Tx, seq int64) (domain.Event, bool, error) {
	if seq <= 0 {
		return domain.Event{}, false, nil
	}
	es, err := eventlog.Query(tx, eventlog.Filter{}, seq-1, 1)
	if err != nil || len(es) == 0 || es[0].Event.Seq != seq {
		return domain.Event{}, false, err
	}
	return es[0].Event, true, nil
}

func isNotFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}
