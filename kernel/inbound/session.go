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
// store the conversation name (§9.3). kind is the source type of ev's source: for a chat source the conversation is the
// chat named by subject, otherwise the aggregated conversation (runner.SessionItems). Retired chat captures have none.
func sessionItems(tx *store.Tx, ev domain.SourceEvent, kind string) ([]sessionItem, error) {
	if domain.IsCaptureSource(ev.SourceID) {
		return nil, nil
	}
	ids, err := runner.SessionItems(tx, ev, kind)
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

// sessionKey names ev's conversation so a batch lists its in-flight items once ("" when it has none): the chat for a
// chat source, whatever the event's sender and correlation keys, otherwise the aggregated conversation of threadKey.
func sessionKey(ev domain.SourceEvent, kind string) string {
	if kind == runner.KindChat && ev.Subject != "" && !domain.IsCaptureSource(ev.SourceID) {
		return ev.SourceID + "\x00" + ev.Subject
	}
	return threadKey(ev)
}

// sourceKind is the registered source type of a source; retired chat captures are not registered and have none.
func sourceKind(tx *store.Tx, id string) (string, error) {
	if domain.IsCaptureSource(id) {
		return "", nil
	}
	src, err := registry.Get(tx, id)
	if de := (*domain.Error)(nil); errors.As(err, &de) && de.Code == domain.CodeNotFound {
		return "", nil // removed since the event was queued
	}
	return src.SourceKind, err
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

// replyChars caps the replied-to text that travels with an event: enough to say what was asked, below the excerpt scope.
const replyChars = 300

// replyTo is the earlier source event the event continues (runner.RelatedEvent), as given to the judge in reply_to (§9.3).
type replyTo struct {
	Sender     string `json:"sender,omitempty"`
	OccurredAt string `json:"occurred_at,omitempty"`
	Text       string `json:"text,omitempty"`
}

// replyOf condenses the replied-to event: its excerpt-scope text (§14.14), whitespace folded, at most replyChars.
func replyOf(ev domain.SourceEvent) replyTo {
	t, _ := registry.Trim(ev, registry.ScopeExcerpt)
	text := strings.Join(strings.Fields(orElse(t.Detail, t.Summary, t.Subject)), " ")
	if r := []rune(text); len(r) > replyChars {
		text = string(r[:replyChars]) + "…"
	}
	return replyTo{Sender: t.Sender, OccurredAt: t.OccurredAt, Text: text}
}

// replyNote is appended to the "handle it or not" criteria only when reply_to is in the input (§9.3).
func replyNote() string {
	return domain.T("这条消息接着结构化输入 reply_to 里的那条（被引用或被回复的原消息）。"+
		"若它是对原消息的答复、进展或结果，结合原消息判断要不要处理，不要因为回复很短（如「已修复」「好了」）就判「否」。",
		"This message continues the one in reply_to of the structured input (the original message it quotes or replies to). "+
			"If it answers, reports progress on or gives the result of that message, judge it together with the original; "+
			"do not answer \"no\" only because the reply is short (such as \"fixed\" or \"done\").")
}
