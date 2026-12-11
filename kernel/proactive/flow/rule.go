package flow

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
)

// RuleAction is the enumerated rule action that starts a flow (Appendix C.6).
const RuleAction = "start_flow"

// until is the text of the pack prompt a start_flow names as its criterion.
func (s *Service) until(rule, template string) (string, error) {
	pack, _, _ := strings.Cut(rule, "/")
	if s.o.Packs == nil {
		return "", invalid("packs are not loaded")
	}
	pk, ok := s.o.Packs.Get(pack)
	if !ok {
		return "", invalid("pack " + pack + " is not loaded")
	}
	pr, ok := pk.Prompts[template]
	if !ok {
		return "", invalid("prompt " + pack + "/" + template + " does not exist")
	}
	return strings.TrimSpace(pr.Body), nil
}

func (s *Service) startInput(item, rule string, p packs.FlowParams) (startIn, error) {
	until, err := s.until(rule, p.UntilTemplate)
	if err != nil {
		return startIn{}, err
	}
	in := startIn{Item: item, Playbook: p.Playbook, Coordinator: p.Coordinator, Until: until, Cadence: p.Cadence, Autonomy: p.Autonomy,
		Origin: "rule", Reason: "rule " + rule}
	if len(p.Budget) > 0 {
		b := &budgetIn{}
		for k, v := range p.Budget {
			n := v
			switch k {
			case "max_turns":
				b.MaxTurns = &n
			case "max_again":
				b.MaxAgain = &n
			case "max_idle":
				b.MaxIdle = &n
			case "max_parallel":
				b.MaxParallel = &n
			case "turn_timeout_sec":
				b.TurnTimeoutSec = &n
			}
		}
		in.Budget = b
	}
	return in, nil
}

// Handler is the rule action start_flow (§7.3, Appendix C.6): the triggering item becomes a flow, with the rule's chain
// depth carried over (the action's command inherits it). It runs flow.start as the rule.
func (s *Service) Handler() rules.Handler {
	return func(ctx context.Context, c rules.Call) error {
		if c.Item == nil {
			return invalid("start_flow needs a triggering item, but this rule has none")
		}
		in, err := s.startInput(c.Item.ID, c.Rule, packs.FlowParamsOf(c.Action))
		if err != nil {
			return err
		}
		_, err = c.Do("flow.start", in)
		return err
	}
}

// StartForEvent is the source-rule exit then: start_flow (§9.3, W29): a new item for the source event (its subject,
// summary and text), the event's correlation keys registered on it as the flow's subject keys, then flow.start. Later
// events with one of the keys attach to the flow (§9.4). The kernel acts on the owner's behalf, as the rule.
func (s *Service) StartForEvent(ctx context.Context, ev domain.SourceEvent, project, rule string, p packs.FlowParams) (string, error) {
	in, err := s.startInput("", rule, p)
	if err != nil {
		return "", err
	}
	who := command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: Principal, Via: domain.ViaSource, OnBehalfOf: s.o.Owner}, Level: authz.LevelDelegate}
	title := strings.TrimSpace(ev.Subject)
	if title == "" {
		title = ev.Type
	}
	body := strings.TrimSpace(strings.Join([]string{ev.Summary, ev.Detail, ev.Link}, "\n\n"))
	create := map[string]any{"kind": "task", "title": title, "phase": "open", "body": body, "project": project,
		"origin": map[string]string{"source": "source:" + ev.SourceID, "ref": ev.ID}, "reason": "rule " + rule + ": source event " + ev.ID}
	b, _ := json.Marshal(create)
	res, err := s.o.Exec.Do(ctx, command.Request{Identity: who, Command: "item.create", Input: b, Owner: s.o.Owner, IdemKey: "flow:event:" + ev.ID + ":item"})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Value, &out); err != nil || out.ID == "" {
		return "", invalid("item.create returned no id")
	}
	in.Item, in.Subjects = out.ID, ev.CorrelationKeys
	sb, _ := json.Marshal(in)
	if _, err := s.o.Exec.Do(ctx, command.Request{Identity: who, Command: "flow.start", Input: sb, Owner: s.o.Owner, IdemKey: "flow:event:" + ev.ID + ":start",
		Chain: command.Chain{Mode: command.ChainKeep, From: out.ID}}); err != nil {
		return "", err
	}
	return out.ID, nil
}
