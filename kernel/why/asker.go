package why

import (
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Asker is who put the open question on an item and why: the latest decision.requested on it, or else the latest
// phase change (the kernel puts questions up through item.update). It is the one line a question card shows, so
// the card does not replay the whole item. Reason is trimmed by level the same way as in a replay (StepOf).
type Asker struct {
	Type   string       `json:"type"`
	Actor  domain.Actor `json:"actor"`
	Reason string       `json:"reason,omitempty"`
}

// AskerOf returns the asker of item id; nil when the item has neither event.
func AskerOf(tx *store.Tx, id string, l authz.Level) (*Asker, error) {
	for _, typ := range []string{domain.EvDecisionRequested, domain.EvItemPhaseChanged} {
		es, err := eventlog.QueryBefore(tx, eventlog.Filter{Object: id, Type: typ}, 0, 1)
		if err != nil {
			return nil, err
		}
		if len(es) > 0 {
			s := StepOf(es[0], l)
			return &Asker{Type: s.Type, Actor: s.Actor, Reason: s.Reason}, nil
		}
	}
	return nil, nil
}
