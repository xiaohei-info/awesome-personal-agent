package attention

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 标已读与撤销（§6.9、§14.3）：本人在 Web 点"知道了"，或 Agent 替本人把已经处理过的提醒标已读。
// Agent 只能标提醒类（今天页的提醒卡，含来源处理结论），必须写理由；"Agent 替你答了"是本人核对 Agent 的凭据，只有本人能标。
const (
	CmdRead   = "delivery.read"
	CmdUnread = "delivery.unread"
	maxReason = 500
)

type readInput struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

func parseRead(in json.RawMessage) (readInput, error) {
	var v readInput
	if err := json.Unmarshal(in, &v); err != nil || v.ID == "" {
		return v, domain.NewError(domain.CodeInvalidRequest, "delivery id is required", "send {\"id\": \"<delivery id>\", \"reason\": \"...\"}")
	}
	v.Reason = strings.TrimSpace(v.Reason)
	return v, nil
}

// twin 是两层都推时的另一条（本人那份 ↔ <id>@agent）：两条是同一件事，标已读一并标。
func twin(id string) string {
	if base, ok := strings.CutSuffix(id, AgentSuffix); ok {
		return base
	}
	return id + AgentSuffix
}

// RegisterRead 登记标已读与撤销两条命令。两条都属"处理来源事件"：它们只处置一条已经送出的提醒，不改以后的规则；
// 对 Agent 而言，提醒类以外的投递（决策、简报、健康）与"Agent 替你答了"按这一次的对象归"只有本人"（退出码 20）。
func RegisterRead(x *command.Executor, q *delivery.Queue) error {
	object := func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
		v, err := parseRead(in)
		if err != nil {
			return authz.Object{}, err
		}
		_, err = q.Get(tx, v.ID)
		return authz.Object{ID: v.ID}, err
	}
	group := func(tx *store.Tx, c command.Caller, o authz.Object, _ json.RawMessage) (authz.Group, error) {
		if c.Level == authz.LevelWeb {
			return authz.GroupSourceEvents, nil
		}
		d, err := q.Get(tx, o.ID)
		if err != nil {
			return "", err
		}
		if !delivery.AgentReadable(d) {
			return authz.GroupOwner, nil
		}
		return authz.GroupSourceEvents, nil
	}
	reason := func(c *command.Ctx) (readInput, error) {
		v, _ := parseRead(c.Input)
		switch {
		case v.Reason == "" && c.Caller.Level != authz.LevelWeb:
			return v, domain.NewError(domain.CodeInvalidRequest, "reason is required", "say why the owner no longer needs it, e.g. --reason \"the owner settled it in chat\"")
		case utf8.RuneCountInString(v.Reason) > maxReason:
			return v, domain.NewError(domain.CodeInvalidRequest, "reason is longer than 500 characters", "shorten the reason")
		}
		return v, nil
	}
	if err := x.Register(command.Spec{Name: CmdRead, Action: authz.ActionManageSource, Group: authz.GroupSourceEvents, GroupFor: group,
		Page: "/today", KeepVersion: true, Object: object,
		Apply: func(c *command.Ctx) (any, error) {
			v, err := reason(c)
			if err != nil {
				return nil, err
			}
			var read []string
			for _, id := range []string{v.ID, twin(v.ID)} {
				d, err := q.Get(c.Tx, id)
				if err != nil {
					if id != v.ID && isNotFound(err) {
						continue
					}
					return nil, err
				}
				if d.State == domain.DeliveryAcknowledged || d.State == domain.DeliverySuperseded && id != v.ID {
					continue
				}
				_, res, err := q.Confirm(c.Tx, id, d.Version)
				if err != nil {
					return nil, err
				}
				if res == delivery.Stale {
					return nil, domain.NewError(domain.CodeConflict, "delivery "+id+" is superseded", "re-read the unread list")
				}
				read = append(read, id)
			}
			if len(read) > 0 {
				p, _ := json.Marshal(map[string]any{"ids": read})
				if _, err := c.Emit(domain.Event{Type: delivery.EvRead, Object: v.ID, Reason: v.Reason, Payload: p}); err != nil {
					return nil, err
				}
			}
			return map[string]any{"id": v.ID, "read": nonNil(read)}, nil
		}}); err != nil {
		return err
	}
	return x.Register(command.Spec{Name: CmdUnread, Action: authz.ActionManageSource, Group: authz.GroupSourceEvents, GroupFor: group,
		Page: "/today", KeepVersion: true, Object: object,
		Apply: func(c *command.Ctx) (any, error) {
			v, err := reason(c)
			if err != nil {
				return nil, err
			}
			// 回到未读的是本人那份：Agent 层那条只在两层都推时存在，它的已读不影响今天页。
			id := v.ID
			if base := strings.TrimSuffix(id, AgentSuffix); base != id {
				if _, err := q.Get(c.Tx, base); err == nil {
					id = base
				} else if !isNotFound(err) {
					return nil, err
				}
			}
			ok, err := q.Unconfirm(c.Tx, id)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, domain.NewError(domain.CodeConflict, "delivery "+id+" is not marked read", "re-read it; only a read reminder can go back to unread")
			}
			p, _ := json.Marshal(map[string]any{"ids": []string{id}})
			if _, err := c.Emit(domain.Event{Type: delivery.EvUnread, Object: v.ID, Reason: v.Reason, Payload: p}); err != nil {
				return nil, err
			}
			return map[string]any{"id": v.ID, "unread": []string{id}}, nil
		}})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
