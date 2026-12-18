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
	ID string `json:"id"`
	// Deadline is optional: absent keeps the current deadline, null clears it (a standing goal has none).
	Deadline *json.RawMessage `json:"deadline"`
	Reason   string           `json:"reason"`
}

// notPromotable are kinds that already carry their own kernel behavior: a delegation follows its parent, a brief is
// written by its pack, a turn and a plan unit by their flow, a goal round is history, and a goal is already one.
var notPromotable = map[domain.Kind]bool{domain.KindGoal: true, domain.KindDelegation: true, domain.KindBrief: true, domain.KindGoalRound: true,
	domain.KindFlowTurn: true, domain.KindFlowUnit: true}

// promote is item.promote: it turns an existing item into a goal in place (§6.3, §7.1). Title, body, spec, project,
// relations, progress and history stay; only the kind becomes goal (and the deadline when given). The phase does not
// change. What moves a goal forward is a flow (apa flow start, §7.3), a separate command.
func (s *svc) promote() command.Spec {
	plan := func(tx *store.Tx, in json.RawMessage) (cur, next domain.Item, v promoteIn, err error) {
		if err = decode(in, &v); err != nil {
			return
		}
		if blank(v.ID) {
			err = invalid("item id is required")
			return
		}
		if cur, err = Get(tx, v.ID); err != nil {
			return
		}
		next = cur
		next.Kind = domain.KindGoal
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
			case notPromotable[cur.Kind]:
				return invalid("a " + string(cur.Kind) + " item cannot be promoted to a goal")
			case cur.Phase == domain.PhaseProposed || cur.Phase.Terminal():
				return domain.NewError(domain.CodeConflict, "only an accepted, unfinished item can be promoted to a goal (phase is "+string(cur.Phase)+")",
					"accept or reopen the item first")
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
