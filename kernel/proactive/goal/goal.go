// Package goal is the goal follow-up and continuous-drive state machine of Proactive (design §7.3): a goal is an item
// that a bound instance follows up round after round in watch mode (periodic schedule) or drives continuously in drive
// mode (one-shot relay timers, delegation wakeups, explicit wait_until and stop-loss bounds). This package folds each
// finished round back into the goal, manages drive relay timers and decides when to ask the owner to accept, continue
// or wrap up; creating rounds is rule execution, stopping the instance when the goal ends is the instances module, and
// retrying a round whose run failed transiently is the task agent's settlement.
//
//   - Fold: when a round reaches done with a result (spec.status), the goal's spec.state becomes that round's
//     status, strategy, next focus and verification, the goal's one-line summary becomes the first line of the status,
//     and a milestone the round reported becomes one progress entry on the goal. The goal's body is never touched, so
//     the original background stays; the full trail of each round stays on the round items under the goal.
//   - Idle counting: spec.idle_rounds counts rounds in a row that reported no progress; a round with progress resets
//     it. In drive mode an objective progress check also catches rounds that report progressed: true with no ledger
//     activity and empty actions_taken or unchanged status.
//   - Wrap-up & acceptance: unless the goal is standing (spec.standing), watch mode moves to needs_input with
//     goal_wrap_up on until_met, deadline or idle_limit (default 3, 0 never). Drive mode moves to needs_input on
//     verified until_met (requires non-empty verification evidence), deadline, max_rounds (default 10, 0 unlimited) or
//     idle_limit (default 2, 0 never); it never auto-closes a goal.
//   - All writes go through the command model (item.update, item.progress, item.transition) as a kernel identity;
//     this package starts no process and makes no network call.
package goal

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Modes of a goal (goal.spec.mode).
const (
	ModeWatch = "watch"
	ModeDrive = "drive"
)

// DefaultIdleLimit is the number of rounds in a row without progress after which the owner is asked in watch mode,
// when the goal spec does not set idle_limit.
const DefaultIdleLimit = 3

// Drive-mode defaults and bounds (§7.3).
const (
	DefaultDriveIdleLimit   = 2
	DefaultDriveMaxRounds   = 10
	DefaultDriveCooldownSec = 120
	MinDriveCooldownSec     = 15
)

// MaxRetries is how many times in a row a round whose run failed transiently is replaced by a fresh round.
const MaxRetries = 2

// ReasonRetry is the reason recorded when a round is dropped to be retried.
const ReasonRetry = "round run failed; retrying with a fresh round"

// Why values of the goal_wrap_up question (Ask.Params["why"]).
const (
	WhyCondition   = "condition"
	WhyDeadline    = "deadline"
	WhyIdle        = "idle"
	WhyRoundsLimit = "rounds_limit"
)

// Drive holds optional drive-mode settings on goal.spec.drive.
type Drive struct {
	MaxRounds    *int   `json:"max_rounds,omitempty"`
	CooldownSec  *int   `json:"cooldown_sec,omitempty"`
	CwdMode      string `json:"cwd_mode,omitempty"`
	ReuseSession *bool  `json:"reuse_session,omitempty"`
}

// Spec is the part of a goal's spec the kernel reads and writes. Other keys are kept as they are.
type Spec struct {
	Mode       string `json:"mode,omitempty"`
	Watch      string `json:"watch,omitempty"`
	Until      string `json:"until,omitempty"`
	Standing   bool   `json:"standing,omitempty"`
	IdleLimit  *int   `json:"idle_limit,omitempty"`
	Drive      *Drive `json:"drive,omitempty"`
	State      *State `json:"state,omitempty"`
	IdleRounds int    `json:"idle_rounds,omitempty"`
	WrapAsked  string `json:"wrap_asked,omitempty"`
}

// IsDrive reports whether the goal is in continuous-drive mode.
func (s Spec) IsDrive() bool { return s.Mode == ModeDrive }

// EffectiveIdleLimit returns the idle-round threshold for s (0 means never ask on idle rounds).
func (s Spec) EffectiveIdleLimit() int {
	if s.IdleLimit != nil {
		return *s.IdleLimit
	}
	if s.IsDrive() {
		return DefaultDriveIdleLimit
	}
	return DefaultIdleLimit
}

// EffectiveMaxRounds returns the per-stage round cap for drive mode (0 means explicitly unlimited).
func (s Spec) EffectiveMaxRounds() int {
	if s.Drive != nil && s.Drive.MaxRounds != nil {
		return *s.Drive.MaxRounds
	}
	return DefaultDriveMaxRounds
}

// EffectiveCooldown returns the inter-round cooldown duration for drive mode (clamped to MinDriveCooldownSec).
func (s Spec) EffectiveCooldown() time.Duration {
	sec := DefaultDriveCooldownSec
	if s.Drive != nil && s.Drive.CooldownSec != nil {
		sec = *s.Drive.CooldownSec
	}
	if sec < MinDriveCooldownSec {
		sec = MinDriveCooldownSec
	}
	return time.Duration(sec) * time.Second
}

// EffectiveCwdMode returns the configured cwd_mode (empty means automatic project_checkout when available).
func (s Spec) EffectiveCwdMode() string {
	if s.Drive == nil {
		return ""
	}
	return s.Drive.CwdMode
}

// ShouldReuseSession reports whether drive rounds should prefer reusing the previous round's harness session.
func (s Spec) ShouldReuseSession() bool {
	if !s.IsDrive() {
		return false
	}
	if s.Drive != nil && s.Drive.ReuseSession != nil {
		return *s.Drive.ReuseSession
	}
	return true
}

// State is the goal's converged latest state: what the latest round found and drive relay metadata.
type State struct {
	Status          string     `json:"status"`
	Strategy        string     `json:"strategy,omitempty"`
	NextFocus       string     `json:"next_focus,omitempty"`
	Verification    string     `json:"verification,omitempty"`
	RoundsUsed      int        `json:"rounds_used,omitempty"`
	NextAt          *time.Time `json:"next_at,omitempty"`
	SessionID       string     `json:"session_id,omitempty"`
	SessionHarness  string     `json:"session_harness,omitempty"`
	SessionExecutor string     `json:"session_executor,omitempty"`
	Round           string     `json:"round"`
	At              time.Time  `json:"at"`
}

// Result is what a round writes into its own spec (the goal pack's goal_round kind).
type Result struct {
	Status       string   `json:"status"`
	Strategy     string   `json:"strategy"`
	NextFocus    string   `json:"next_focus"`
	Progressed   *bool    `json:"progressed"`
	Milestone    string   `json:"milestone"`
	UntilMet     bool     `json:"until_met"`
	ActionsTaken []string `json:"actions_taken"`
	Verification string   `json:"verification"`
	WaitUntil    string   `json:"wait_until"`
}

// Round is an item created by a goal's schedule under that goal.
type Round struct {
	Item     domain.Item
	Goal     domain.Item
	Instance string
}

// RoundOf reports whether it is a round of a goal: its parent is a goal and it was created by a schedule bound to
// that goal. Rounds are recognized from the ledger only, whatever kind the pack gives them.
func RoundOf(tx *store.Tx, it domain.Item) (Round, bool, error) {
	if it.Origin == nil {
		return Round{}, false, nil
	}
	inst, found := strings.CutPrefix(it.Origin.Source, domain.OriginInstancePrefix)
	if !found || inst == "" {
		return Round{}, false, nil
	}
	parent, has, err := items.ParentOf(tx, it.ID)
	if err != nil || !has {
		return Round{}, false, err
	}
	g, err := items.Get(tx, parent)
	if err != nil || g.Kind != domain.KindGoal {
		return Round{}, false, err
	}
	in, err := instances.Get(tx, inst)
	if err != nil {
		var de *domain.Error
		if errors.As(err, &de) && de.Code == domain.CodeNotFound {
			return Round{}, false, nil
		}
		return Round{}, false, err
	}
	if instances.GoalOf(in.Params) != g.ID {
		return Round{}, false, nil
	}
	return Round{Item: it, Goal: g, Instance: in.ID}, true, nil
}

// Rounds returns the rounds of goal created by instance, oldest first.
func Rounds(tx *store.Tx, goal, instance string) ([]domain.Item, error) {
	kids, err := items.Children(tx, goal)
	if err != nil {
		return nil, err
	}
	src := domain.OriginInstancePrefix + instance
	kids = slices.DeleteFunc(kids, func(k domain.Item) bool { return k.Origin == nil || k.Origin.Source != src })
	slices.SortStableFunc(kids, func(a, b domain.Item) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return kids, nil
}

// transientFaults are run faults worth one more try: the run started and then timed out, exited non-zero, was
// killed, or was cut off. Faults of the environment (could not start, not executable, not found) fail again until
// someone fixes them, so they are not retried.
var transientFaults = map[domain.RunFaultCode]bool{domain.FaultTimeout: true, domain.FaultExitNonzero: true, domain.FaultKilled: true,
	domain.FaultLost: true, domain.FaultInterrupted: true, domain.FaultUnreachable: true}

// Retryable reports whether a failed round run is replaced by a fresh round: the failure is transient (a transient
// fault, or fault nil for a run that ended without writing its result), the round was not manually stopped, the
// schedule is still on, and fewer than MaxRetries rounds directly before this one were dropped. Rounds of a goal
// waiting for the owner are not retried: rule execution would skip the fresh round anyway.
func Retryable(tx *store.Tx, r Round, fault *domain.Fault) (bool, error) {
	if fault != nil && !transientFaults[fault.Code] {
		return false, nil
	}
	if r.Goal.Phase != domain.PhaseOpen && r.Goal.Phase != domain.PhaseWaiting {
		return false, nil
	}
	if stopped, err := eventlog.Query(tx, eventlog.Filter{Object: r.Item.ID, Type: domain.EvRunStopped}, 0, 1); err != nil {
		return false, err
	} else if len(stopped) > 0 {
		return false, nil
	}
	in, err := instances.Get(tx, r.Instance)
	if err != nil || !in.Enabled {
		return false, err
	}
	rounds, err := Rounds(tx, r.Goal.ID, r.Instance)
	if err != nil {
		return false, err
	}
	dropped := 0
	for i := len(rounds) - 1; i >= 0; i-- {
		if rounds[i].ID == r.Item.ID {
			continue
		}
		if rounds[i].Phase != domain.PhaseDropped {
			break
		}
		dropped++
	}
	return dropped < MaxRetries, nil
}

// system is the kernel identity of the goal follow-up.
var system = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:goal", Via: domain.ViaClock}, Level: authz.LevelDelegate}

// Retry drops the round and fires its schedule once more ("run once now"), so the fresh round goes through the same
// path as a scheduled one. The idempotency keys are per round, so settling the same run twice retries once.
func Retry(ctx context.Context, x *command.Executor, r Round, cause string) error {
	in, _ := json.Marshal(map[string]any{"id": r.Item.ID, "to": domain.PhaseDropped, "reason": ReasonRetry + ": " + cause})
	if _, err := x.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: in, IdemKey: "goal:retry:" + r.Item.ID + ":drop",
		Chain: command.Chain{Mode: command.ChainKeep, From: r.Item.ID}}); err != nil {
		return err
	}
	run, _ := json.Marshal(map[string]string{"id": r.Instance})
	_, err := x.Do(ctx, command.Request{Identity: system, Command: "instance.run", Input: run, IdemKey: "goal:retry:" + r.Item.ID + ":run",
		Chain: command.Chain{Mode: command.ChainKeep, From: r.Item.ID}})
	return err
}

// folders are the commands whose commit can leave a round done.
var folders = map[string]bool{"item.transition": true, "decision.answer": true, "delegate.report": true, "item.revert": true}

// Register subscribes the fold and drive lifecycle handlers to commits. onError receives failures; it is required.
func Register(x *command.Executor, onError func(command.Commit, error)) error {
	if onError == nil {
		return errors.New("goal: onError is required")
	}
	x.OnCommit(func(c command.Commit) {
		if folders[c.Command] && c.Object != "" {
			if err := Fold(context.Background(), x, c.Object); err != nil {
				onError(c, err)
			}
		}
		if err := onDriveCommit(context.Background(), x, c); err != nil {
			onError(c, err)
		}
	})
	return nil
}

// Fold folds a finished round into its goal (see the package comment). It does nothing when item is not a round,
// is not done, wrote no status, or was folded already, so calling it again is harmless.
func Fold(ctx context.Context, x *command.Executor, item string) error {
	var (
		r                   Round
		ok                  bool
		res                 Result
		spec                map[string]json.RawMessage
		known               Spec
		instEnabled         bool
		hasActiveDelegation bool
		hasLedgerActivity   bool
	)
	if err := x.Store().View(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, item)
		if err != nil {
			var de *domain.Error
			if errors.As(err, &de) && de.Code == domain.CodeNotFound {
				return nil
			}
			return err
		}
		if it.Phase != domain.PhaseDone {
			return nil
		}
		if r, ok, err = RoundOf(tx, it); err != nil || !ok {
			return err
		}
		// An older round that finished late does not overwrite the state a newer round already left.
		_ = json.Unmarshal(object(r.Goal.Spec), &known)
		if known.State != nil && known.State.Round != "" && known.State.Round != it.ID {
			last, err := items.Get(tx, known.State.Round)
			if err == nil && last.CreatedAt.After(it.CreatedAt) {
				ok = false
				return nil
			}
		}
		if in, err := instances.Get(tx, r.Instance); err == nil {
			instEnabled = in.Enabled
		}
		if known.IsDrive() {
			hasActiveDelegation, hasLedgerActivity, err = roundActivity(tx, r)
			return err
		}
		return nil
	}); err != nil || !ok {
		return err
	}
	_ = json.Unmarshal(r.Item.Spec, &res) // a round closed by hand may carry no result; then there is nothing to fold
	if strings.TrimSpace(res.Status) == "" {
		return nil
	}
	if err := json.Unmarshal(object(r.Goal.Spec), &spec); err != nil {
		return err
	}
	if spec == nil {
		spec = map[string]json.RawMessage{}
	}
	if known.State != nil && known.State.Round == r.Item.ID {
		return nil // folded already
	}
	now := x.Now()
	do := func(step, cmd string, in any) error {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		_, err = x.Do(ctx, command.Request{Identity: system, Command: cmd, Input: b, IdemKey: "goal:fold:" + r.Item.ID + ":" + step,
			Chain: command.Chain{Mode: command.ChainKeep, From: r.Item.ID}})
		return err
	}
	if m := strings.TrimSpace(res.Milestone); m != "" {
		if err := do("milestone", "item.progress", map[string]any{"id": r.Goal.ID, "text": m}); err != nil {
			return err
		}
	}

	st := State{
		Status:       res.Status,
		Strategy:     res.Strategy,
		NextFocus:    res.NextFocus,
		Verification: strings.TrimSpace(res.Verification),
		Round:        r.Item.ID,
		At:           now,
	}
	if known.State != nil {
		st.Strategy = cmp.Or(st.Strategy, known.State.Strategy)
		st.Verification = cmp.Or(st.Verification, known.State.Verification)
		st.SessionID = known.State.SessionID
		st.SessionHarness = known.State.SessionHarness
		st.SessionExecutor = known.State.SessionExecutor
	}

	var (
		idle       int
		roundsUsed int
		why        string
		nextAt     *time.Time
	)
	limit := known.EffectiveIdleLimit()
	if known.IsDrive() {
		roundsUsed = 1
		if known.State != nil {
			roundsUsed = known.State.RoundsUsed + 1
		}
		st.RoundsUsed = roundsUsed
		if !driveProgressed(res, known, hasLedgerActivity) {
			idle = known.IdleRounds + 1
		}
		verifiedMet := res.UntilMet && strings.TrimSpace(res.Verification) != ""
		maxRounds := known.EffectiveMaxRounds()
		switch g := r.Goal; {
		case verifiedMet:
			why = WhyCondition
		case !known.Standing && g.Deadline != nil && !now.Before(*g.Deadline) && known.WrapAsked != g.Deadline.UTC().Format(time.RFC3339):
			why = WhyDeadline
		case maxRounds > 0 && roundsUsed >= maxRounds:
			why = WhyRoundsLimit
		case !known.Standing && limit > 0 && idle > 0 && idle%limit == 0:
			why = WhyIdle
		}
		if r.Goal.Phase != domain.PhaseOpen && r.Goal.Phase != domain.PhaseWaiting {
			why = ""
		}
		if why == "" && r.Goal.Phase == domain.PhaseOpen && instEnabled && !hasActiveDelegation {
			if waitAt, ok := parseWaitUntil(res.WaitUntil, now, r.Goal.Deadline); ok {
				nextAt = &waitAt
			} else {
				at := now.Add(known.EffectiveCooldown()).UTC()
				nextAt = &at
			}
			st.NextAt = nextAt
		}
	} else {
		if res.Progressed == nil || !*res.Progressed {
			idle = known.IdleRounds + 1
		}
		switch g := r.Goal; {
		case known.Standing:
		case res.UntilMet:
			why = WhyCondition
		case g.Deadline != nil && !now.Before(*g.Deadline) && known.WrapAsked != g.Deadline.UTC().Format(time.RFC3339):
			why = WhyDeadline
		case limit > 0 && idle > 0 && idle%limit == 0:
			why = WhyIdle
		}
		if r.Goal.Phase != domain.PhaseOpen && r.Goal.Phase != domain.PhaseWaiting {
			why = ""
		}
	}

	if why == WhyDeadline { // recorded only when the question is really asked, so a goal reopened later is still asked
		spec["wrap_asked"], _ = json.Marshal(r.Goal.Deadline.UTC().Format(time.RFC3339))
	}
	spec["state"], _ = json.Marshal(st)
	spec["idle_rounds"], _ = json.Marshal(idle)
	upd := map[string]any{"id": r.Goal.ID, "spec": spec, "summary": firstLine(res.Status), "reason": "goal follow-up: round " + r.Item.ID}
	if why != "" {
		upd["ask"] = wrapUpAsk(r.Goal, why, idle, roundsUsed, res.Verification)
	}
	if err := do("state", "item.update", upd); err != nil {
		return err
	}
	if known.IsDrive() {
		if nextAt != nil {
			if err := armDriveTimer(ctx, x.Store(), r.Instance, *nextAt); err != nil {
				return err
			}
		} else {
			if err := cancelDriveTimer(ctx, x.Store(), r.Instance); err != nil {
				return err
			}
		}
	}
	if why == "" {
		return nil
	}
	return do("ask", "item.transition", map[string]any{"id": r.Goal.ID, "to": domain.PhaseNeedsInput, "reason": "goal follow-up: " + why})
}

func wrapUpAsk(g domain.Item, why string, idle, roundsUsed int, verification string) map[string]any {
	roundsParam := strconv.Itoa(idle)
	if why == WhyRoundsLimit {
		roundsParam = strconv.Itoa(roundsUsed)
	}
	params := map[string]string{"why": why, "rounds": roundsParam, "title": g.Title}
	if why == WhyCondition && strings.TrimSpace(verification) != "" {
		params["verification"] = firstLine(verification)
	}
	return map[string]any{
		"question":  domain.T("这个目标还要继续跟进吗？", "Should this goal keep going?"),
		"code":      domain.AskGoalWrapUp,
		"params":    params,
		"options":   domain.GoalWrapUpOptions(),
		"free_text": true,
	}
}

func object(spec json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(spec))) == 0 {
		return json.RawMessage(`{}`)
	}
	return spec
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#*->")); l != "" {
			return l
		}
	}
	return ""
}
