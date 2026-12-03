package inbound

import (
	"errors"
	"fmt"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// sessionLimit caps how many in-flight items of one conversation travel with an event.
const sessionLimit = 5

// sessionItem is an item of the event's conversation that still waits on someone: a proposal the user has not
// decided, or a waiting item (§9.3). Open items do not count: a long-running task would match every message of
// its group.
type sessionItem struct {
	ID    string       `json:"-"`
	Title string       `json:"title"`
	Phase domain.Phase `json:"phase"`
}

// sessionItems finds the in-flight items of ev's conversation through the conversation's other events: items do not
// store the conversation name (§9.3). Conversation captures and events with correlation keys have no conversation.
func sessionItems(tx *store.Tx, ev domain.SourceEvent) ([]sessionItem, error) {
	if IsCaptureSource(ev.SourceID) {
		return nil, nil
	}
	ids, err := runner.SessionItems(tx, ev)
	if err != nil {
		return nil, err
	}
	var out []sessionItem
	for _, id := range ids {
		it, err := items.Get(tx, id)
		if de := (*domain.Error)(nil); errors.As(err, &de) && de.Code == domain.CodeNotFound {
			continue // purged
		} else if err != nil {
			return nil, err
		}
		if it.Phase != domain.PhaseProposed && it.Phase != domain.PhaseWaiting {
			continue
		}
		out = append(out, sessionItem{ID: it.ID, Title: strings.Join(strings.Fields(it.Title), " "), Phase: it.Phase})
		if len(out) == sessionLimit {
			break
		}
	}
	return out, nil
}

// sessionShareable reports whether item titles of this source may go into the structured input shared by every
// level: titles summarize source content, so every endpoint that receives anything must have at least an excerpt
// (§14.14). A meta-only endpoint keeps the whole input free of them.
func sessionShareable(o domain.Outbound, locs []string) bool {
	for _, s := range registry.Decide(o, locs...).Scopes {
		if s == registry.ScopeMeta {
			return false
		}
	}
	return true
}

// sessionNote is appended to the "handle it or not" criteria only when session_items is in the input (§9.3): events
// without in-flight items keep exactly the template's question and criteria, and the owner's own criteria do not drop it.
func sessionNote() string {
	return domain.T("同一会话里还有等本人定的建议或等待中的事项，见结构化输入的 session_items（标题与阶段）。"+
		"这条消息是在回应其中任何一件的（答复、办了、给了结果），一律判「是」，哪怕回应很短（如「开了」「好的」）：由后续处理去了结原事，不在这里按「已办结」判「否」。",
		"The same conversation has proposals the user has not decided or waiting items, listed in session_items of the structured input (title and phase). "+
			"If this message answers any of them (replies, did it, gives the result), answer \"yes\", however short the answer (such as \"it's on\" or \"ok\"): "+
			"the later processing closes the original matter, so do not answer \"no\" here as already settled.")
}

// sessionLines renders the in-flight items for the batch prompt, one per line, with the id the batch run needs.
func sessionLines(its []sessionItem) []string {
	out := make([]string, len(its))
	for i, it := range its {
		out[i] = fmt.Sprintf(domain.T("%s「%s」（阶段 %s）", "%s “%s” (phase %s)"), it.ID, it.Title, it.Phase)
	}
	return out
}
