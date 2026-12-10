package items

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ReasonPromoted is the reason of the item.updated event written by item.promote; the event's before snapshot
// keeps the item's previous kind and spec, so promotion can be undone with item.revert (§6.3, §7.1).
const ReasonPromoted = "promoted to goal"

type promoteIn struct {
	ID   string          `json:"id"`
	Spec json.RawMessage `json:"spec"`
	// Deadline is optional: absent keeps the current deadline, null clears it (a standing goal has none).
	Deadline *json.RawMessage `json:"deadline"`
	Reason   string           `json:"reason"`
}

// notPromotable are kinds that already carry their own kernel behavior: a delegation follows its parent,
// a brief is written by its pack, a goal round is created and closed by its goal, and a goal is already one.
var notPromotable = map[domain.Kind]bool{domain.KindGoal: true, domain.KindDelegation: true, domain.KindBrief: true, domain.KindGoalRound: true}

// Has reports whether a spec schema is registered for kind (that is, a loaded pack declares it).
func (k *Kinds) Has(kind domain.Kind) bool {
	if k == nil {
		return false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	_, ok := k.schemas[kind]
	return ok
}

// promote is item.promote: it turns an existing item into a goal in place (§6.3, §7.1). Title, body, project,
// relations, progress and history stay; the kind becomes goal and the spec is replaced by the goal spec, which
// must match the schema of the goal pack. The phase does not change. Binding a follow-up schedule is a separate
// instance.create with the parameter goal (§7.3), so promotion stays within this module's data.
func (s *svc) promote() command.Spec {
	plan := func(tx *store.Tx, in json.RawMessage) (cur, next domain.Item, v promoteIn, err error) {
		if err = decode(in, &v); err != nil {
			return
		}
		if blank(v.ID) {
			err = invalid("item id is required")
			return
		}
		if len(bytes.TrimSpace(v.Spec)) == 0 || bytes.Equal(bytes.TrimSpace(v.Spec), []byte("null")) {
			err = invalid("spec is required: watch mode needs spec.watch and drive mode needs spec.until")
			return
		}
		if cur, err = Get(tx, v.ID); err != nil {
			return
		}
		next = cur
		next.Kind, next.Spec = domain.KindGoal, v.Spec
		if v.Deadline != nil {
			next.Deadline = nil
			if !bytes.Equal(bytes.TrimSpace(*v.Deadline), []byte("null")) {
				var at time.Time
				if json.Unmarshal(*v.Deadline, &at) != nil {
					err = invalid("deadline must be an RFC 3339 time or null")
					return
				}
				next.Deadline = &at
			}
		}
		return
	}
	return command.Spec{Name: "item.promote", Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			cur, next, _, err := plan(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			return object(tx, cur, next)
		},
		Actions: func(tx *store.Tx, c command.Caller, o authz.Object, _ json.RawMessage) []authz.Action {
			return editActions(boundOr(tx, c, o), false, false)
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			cur, next, _, err := plan(tx, in)
			if err != nil {
				return err
			}
			switch {
			case !s.kinds.Has(domain.KindGoal):
				return invalid("the goal pack is not loaded, so there is no goal kind to promote to")
			case notPromotable[cur.Kind]:
				return invalid("a " + string(cur.Kind) + " item cannot be promoted to a goal")
			case cur.Phase == domain.PhaseProposed || cur.Phase.Terminal():
				return domain.NewError(domain.CodeConflict, "only an accepted, unfinished item can be promoted to a goal (phase is "+string(cur.Phase)+")",
					"accept or reopen the item first")
			}
			if err := checkGoalSpec(next.Spec); err != nil {
				return err
			}
			return s.check(tx, next)
		},
		Apply: func(c *command.Ctx) (any, error) {
			cur, next, v, err := plan(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			next = stamped(next, c.Now())
			if err := save(c.Tx, next); err != nil {
				return nil, err
			}
			if err := syncTimer(c.Tx, cur, next); err != nil {
				return nil, err
			}
			reason := ReasonPromoted
			if !blank(v.Reason) {
				reason += ": " + v.Reason
			}
			return ref{next.ID}, emit(c, domain.EvItemUpdated, reason, "", payload{Op: "update", Before: &cur, Item: next})
		}}
}

// checkGoalSpec validates mode-dependent requirements of a goal's spec (§6.3, §7.3):
// watch mode (default) requires spec.watch; drive mode requires spec.until and valid drive bounds.
func checkGoalSpec(spec json.RawMessage) error {
	var v struct {
		Mode  string `json:"mode"`
		Watch string `json:"watch"`
		Until string `json:"until"`
		Drive *struct {
			MaxRounds   *int   `json:"max_rounds"`
			CooldownSec *int   `json:"cooldown_sec"`
			CwdMode     string `json:"cwd_mode"`
		} `json:"drive"`
	}
	if err := json.Unmarshal(spec, &v); err != nil {
		return invalid("goal spec must be a JSON object")
	}
	switch v.Mode {
	case "", "watch":
		if blank(v.Watch) {
			return invalid("spec.watch is required: say what to keep an eye on")
		}
	case "drive":
		if blank(v.Until) {
			return invalid("spec.until is required in drive mode: say what counts as achieved")
		}
		if v.Drive != nil {
			if v.Drive.MaxRounds != nil && *v.Drive.MaxRounds < 0 {
				return invalid("spec.drive.max_rounds must be 0 or more")
			}
			if v.Drive.CooldownSec != nil && *v.Drive.CooldownSec < 15 {
				return invalid("spec.drive.cooldown_sec must be at least 15 seconds")
			}
			if v.Drive.CwdMode != "" && v.Drive.CwdMode != "project_checkout" && v.Drive.CwdMode != "run_dir" {
				return invalid("spec.drive.cwd_mode must be project_checkout or run_dir")
			}
		}
	default:
		return invalid("spec.mode must be watch or drive")
	}
	return nil
}
