package decisions

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CmdClose is closing an item by evidence (§7.1, W29): a move to done or dropped that carries evidence references and a
// close reason code, routed as the ask class owner.close (§7.2). Automatic means it is applied (resolved_via autonomy,
// listed in Decided for you and revertible with item.revert); owner means a person-only question whose "close" option
// moves the item. The owner on the Web closes directly.
const CmdClose = "decision.close"

// EvidencePrefixes are the reference kinds closing by evidence accepts.
var EvidencePrefixes = []string{"commit:", "pr:", "run:", "conv:", "event:"}

type closeIn struct {
	ID       string       `json:"id"`
	To       domain.Phase `json:"to"`
	Reason   string       `json:"reason"`
	Evidence []string     `json:"evidence"`
}

func parseClose(in json.RawMessage) (closeIn, error) {
	var v closeIn
	if err := decode(in, &v); err != nil {
		return v, err
	}
	if v.To != domain.PhaseDone && v.To != domain.PhaseDropped {
		return v, invalid("closing by evidence moves an item to done or dropped")
	}
	if !slices.Contains(items.CloseReasons, v.Reason) {
		return v, invalid("reason must be one of " + strings.Join(items.CloseReasons, ", "))
	}
	if len(v.Evidence) == 0 {
		return v, invalid("closing by evidence needs at least one evidence reference (" + strings.Join(EvidencePrefixes, ", ") + ")")
	}
	for _, e := range v.Evidence {
		ok := false
		for _, p := range EvidencePrefixes {
			ok = ok || (strings.HasPrefix(e, p) && len(strings.TrimSpace(e)) > len(p) && !strings.ContainsAny(e, " \t\r\n"))
		}
		if !ok {
			return v, invalid("evidence " + e + " is not a reference (" + strings.Join(EvidencePrefixes, ", ") + ")")
		}
	}
	return v, nil
}

// closeAsk is the question closing by evidence stands for: close (to the target phase) or keep the item. Keeping
// leaves a proposal a proposal and a result awaiting acceptance in review (the question must not accept either on the
// owner's behalf); an open or waiting item goes on open.
func closeAsk(v closeIn, from domain.Phase) domain.AskInput {
	keep := domain.AskOption{ID: "keep", Label: domain.T("不结案，继续", "Keep it open")}
	if from == domain.PhaseProposed || from == domain.PhaseReview {
		keep.Next = from
	}
	return domain.AskInput{
		Question: domain.T("按证据结案吗？", "Close this item on the evidence given?") + " " + v.Reason + ": " + strings.Join(v.Evidence, " "),
		Code:     domain.AskCloseEvidence, Params: map[string]string{"to": string(v.To), "reason": v.Reason, "evidence": strings.Join(v.Evidence, " ")},
		Options: []domain.AskOption{{ID: "close", Label: domain.T("结案", "Close it"), Next: v.To},
			keep},
		Recommend: "close", Class: domain.ClassClose,
	}
}

func closeSpec() command.Spec {
	return command.Spec{Name: CmdClose, Action: authz.ActionUpdateOwn, Group: authz.GroupOrganize,
		// Moving an item out of proposed or review is "Decide for me" by whatever command (§14.3), as item.transition
		// judges it: a tier-one Agent cannot take a proposal or a result awaiting acceptance out by closing on evidence.
		GroupFor: func(tx *store.Tx, _ command.Caller, o authz.Object, _ json.RawMessage) (authz.Group, error) {
			it, err := items.Get(tx, o.ID)
			if err == nil && (it.Phase == domain.PhaseProposed || it.Phase == domain.PhaseReview) {
				return authz.GroupDecide, nil
			}
			return authz.GroupOrganize, err
		},
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parseClose(in)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := object(tx, v.ID)
			return o, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parseClose(in)
			_, it, err := object(tx, v.ID)
			if err != nil {
				return err
			}
			if items.ActiveFlow(it) || it.Kind == domain.KindFlowTurn && !it.Phase.Terminal() {
				e := domain.NewError(domain.CodeConflict, "a flow and its turns are moved by the flow engine", "report the turn result, or stop the flow")
				e.Reason = ReasonFlowOwned
				return e
			}
			switch it.Phase {
			case domain.PhaseProposed, domain.PhaseOpen, domain.PhaseWaiting, domain.PhaseReview:
			default:
				return conflict("closing by evidence applies to proposed, open, waiting or review items", "re-read the item")
			}
			// An interest is never done (Decision 140): stopping or ignoring it is dropped, and accepting a proposal is
			// owner.accept.proposal, which closing by evidence must not stand in for.
			if it.Kind == domain.KindInterest && v.To == domain.PhaseDone {
				return invalid("an interest is not completed: stop or ignore it with to: dropped")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parseClose(c.Input)
			if c.Caller.Level == authz.LevelWeb || c.Caller.Actor.Type == domain.ActorSystem { // the owner decides it as they do it
				return closeNow(c, v)
			}
			it, err := items.Get(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			req := requestIn{ID: v.ID, Ask: closeAsk(v, it.Phase), Reason: v.Reason}
			r, err := route(c, req, true)
			if err != nil {
				return nil, err
			}
			if r.Routed == RoutedAsked {
				return askOwner(c, req, r)
			}
			return settleRouted(c, req, r)
		}}
}

// closeNow moves the item as the owner's own close: item.phase_changed with the reason code and the evidence.
func closeNow(c *command.Ctx, v closeIn) (any, error) {
	_, it, snap, err := items.Revise(c.Tx, v.ID, "transition", c.Now(), func(it *domain.Item) error {
		it.Phase, it.WaitingOn = v.To, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	_, err = c.Emit(domain.Event{Type: domain.EvItemPhaseChanged, Object: it.ID, Reason: v.Reason, Evidence: strings.Join(v.Evidence, " "), Payload: snap})
	return ref{it.ID}, err
}
