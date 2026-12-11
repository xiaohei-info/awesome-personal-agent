// Package feishu is the bundled pull program for Feishu / Lark group chats (design §9.1, §9.2, Appendix D.10).
//
// It follows the Source execution contract (stdin JSON → standard event JSONL + last-line cursor + exit code) and
// reads through the official lark-cli (§5.7) with the bot (application) identity, so it sees the groups the bot is
// a member of and needs no per-user OAuth. This package only maps messages to events and keeps the cursor.
// Replacing lark-cli (with the platform's SDK or another tool) means writing another type that implements API and
// swapping it in cmd/feishu-source; events, cursor and exit codes do not change.
//
// Messages are read with the raw platform call `lark-cli api GET /open-apis/im/v1/messages` (container: chat), not
// with the `im +chat-messages-list` shortcut: the shortcut prints times at minute precision, forces
// only_thread_root_messages=true and omits parent_id / root_id, while the raw call returns millisecond create_time and
// the platform's own message fields (message_id, root_id, parent_id, thread_id, sender, body.content, mentions).
// Only what that listing returns is read: ordinary group messages and quoted replies (parent_id) are covered; whether a
// reply inside a topic thread appears in a chat listing is the platform's behavior and is not guaranteed here, and
// no per-thread listing is made (Appendix D.10 states this limit).
//
// One event per message, id `feishu-<message_id>`. A message that directly mentions the bot itself (its open_id, read
// once per run with BotOpenID) or someone in config.mention_ids / config.mention_names is `chat.mention`, so the built-in
// rule queues it as urgent without a model (§9.1); a mention of everyone (@all) does not count. Every other message is
// `chat.message`. Each event keeps what is needed to answer
// the message later (the owner confirms first; the reply is a lark-cli call by the main session, not an APA
// write-back): chat id and name, message id, thread id, parent and root message id, sender id, in `headers`,
// and the message as the platform returned it in `original`.
//
// Correlation keys are per message and per thread, never per chat: one group carries many unrelated topics, and a
// chat-wide key would attach them all to one item (§9.4). A message carries `feishu:msg:<its id>` and, when it
// replies to another message, `feishu:msg:<parent id>`; a message in a topic thread also carries
// `feishu:thread:<thread id>`.
//
// The cursor is per chat (see stream) and has millisecond precision; the read starts a whole second before it
// (the platform's start_time is in seconds) and drops what was already emitted. One run is bounded by event count
// and by output bytes (maxBytes), the first event always being sent, so one huge message cannot stall the cursor.
package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Exit codes of the Source contract (§9.2).
const (
	ExitOK        = 0
	ExitTemporary = 1 // network, rate limit, timeout: retry with backoff
	ExitAuth      = 2 // setup, authorization or configuration failure: the owner has to act
)

const (
	// maxEvents bounds one run; a larger backlog continues on the next run from the cursor.
	maxEvents    = 500
	maxChatPages = 20
	sumLimit     = 200
	// maxPages bounds the message pages read for one chat in one run.
	maxPages = 40
)

// maxBytes bounds the event bytes of one run, below the kernel's default max_source_output_mb (32 MiB, Appendix D).
// The first event is always sent, so a single huge message still moves the cursor. A variable so tests can shrink it.
var maxBytes = 24 << 20

// API is the read side of the platform. Failures should be *Error so they map to exit codes; other errors count as temporary.
type API interface {
	Chats(ctx context.Context) ([]Chat, error)
	Messages(ctx context.Context, chatID string, start time.Time, pageToken string) (Page, error)
	// BotOpenID is the open_id of the bot the source reads as; a mention of it makes a message chat.mention.
	BotOpenID(ctx context.Context) (string, error)
}

// Chat is one group the bot is in.
type Chat struct {
	ChatID     string `json:"chat_id"`
	Name       string `json:"name"`
	ChatStatus string `json:"chat_status"`
}

// Page is one page of messages (raw JSON, oldest first) and the token of the next page ("" at the end).
type Page struct {
	Messages []json.RawMessage
	Next     string
}

// Error is a failure with an exit code.
type Error struct {
	Exit int
	Msg  string
	// Code is the platform's reason in one word (such as PAGE_NOT_READY, or rate_limit), reported with a chat that
	// could not be read (main document §9.2 source targets); empty when unknown.
	Code string
}

func (e *Error) Error() string { return e.Msg }

// Input is the stdin of the Source contract.
type Input struct {
	SourceID string `json:"source_id"`
	RunID    string `json:"run_id"`
	Config   Config `json:"config"`
	Cursor   string `json:"cursor"`
	Window   struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"window"`
	CredentialsPath string `json:"credentials_path"`
	// SkipTargets are the quarantined chats the kernel asks to leave out, ProbeTargets those of them to try once (§9.2).
	SkipTargets  []string `json:"skip_targets"`
	ProbeTargets []string `json:"probe_targets"`
}

// target is one chat's outcome in this run, reported beside the cursor (main document §9.2). The platform answers
// PAGE_NOT_READY both for a dissolved group (or one the bot left) and for a page not ready yet, so a chat that cannot be
// read is always transient with the platform's code; the kernel quarantines it after 3 in a row (Appendix D).
type target struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
}

// Config is the registration's config. Without Chats the source reads every group the bot is in.
type Config struct {
	Chats        []string `json:"chats"`         // allow list of chat ids (oc_…); empty: every group the bot is in
	ExcludeChats []string `json:"exclude_chats"` // chat ids never read, applied after Chats
	IncludeBots  bool     `json:"include_bots"`  // also emit messages sent by apps and bots (default: skipped, so the bot's own replies do not loop back)
	// A message that mentions one of these open_ids (the owner, another account to watch), or someone whose display name
	// equals one of MentionNames (case-insensitive, a fallback when the id is not known), is chat.mention; so is a mention of the bot itself.
	MentionIDs   []string `json:"mention_ids"`
	MentionNames []string `json:"mention_names"`
}

// watched is who a direct mention must name for a message to be chat.mention.
type watched struct {
	ids   map[string]bool
	names []string
}

func newWatched(bot string, c Config) watched {
	w := watched{ids: map[string]bool{}}
	for _, id := range append([]string{bot}, c.MentionIDs...) {
		if id = strings.TrimSpace(id); id != "" {
			w.ids[id] = true
		}
	}
	for _, n := range c.MentionNames {
		if n = strings.TrimSpace(n); n != "" {
			w.names = append(w.names, n)
		}
	}
	return w
}

// named reports whether the message directly mentions a watched id or name; mentions of everyone are skipped.
func (w watched) named(m message) bool {
	for _, mt := range m.Mentions {
		id := mentionID(mt.ID)
		if mt.Key == "@_all" || id == "all" {
			continue
		}
		if id != "" && w.ids[id] {
			return true
		}
		for _, n := range w.names {
			if strings.EqualFold(strings.TrimSpace(mt.Name), n) {
				return true
			}
		}
	}
	return false
}

// mentionID reads a mention's id: the open_id as a string, or the open_id field of an id object.
func mentionID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		id, _ := x["open_id"].(string)
		return strings.TrimSpace(id)
	}
	return ""
}

var chatIDRe = regexp.MustCompile(`^oc_[A-Za-z0-9]+$`)

type event struct {
	ID              string         `json:"id"`
	Type            string         `json:"type"`
	Subject         string         `json:"subject"`
	Summary         string         `json:"summary,omitempty"`
	Detail          string         `json:"detail,omitempty"`
	Headers         map[string]any `json:"headers,omitempty"`
	Original        *original      `json:"original,omitempty"`
	Content         *declared      `json:"content,omitempty"`
	Link            string         `json:"link,omitempty"`
	OccurredAt      string         `json:"occurred_at"`
	CorrelationKeys []string       `json:"correlation_keys,omitempty"`
	Sender          string         `json:"sender,omitempty"`
	SenderVerified  bool           `json:"sender_verified,omitempty"`
}

type original struct {
	MediaType string `json:"media_type"`
	Text      string `json:"text"`
}

type declared struct {
	State   string    `json:"state"`
	Missing []missing `json:"missing"`
}

type missing struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

// Run executes one pull. On success stdout gets all events and then the cursor line; on failure stdout stays
// empty and the diagnosis goes to stderr, so the cursor never moves past events that were not delivered.
func Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, api API, now func() time.Time) int {
	events, cursor, targets, err := pull(ctx, stdin, stderr, api, now())
	if err != nil {
		fmt.Fprintln(stderr, "feishu source:", err)
		var e *Error
		if errors.As(err, &e) {
			return e.Exit
		}
		return ExitTemporary
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	for _, ev := range events {
		_ = enc.Encode(ev)
	}
	last := map[string]any{"cursor": cursor}
	if len(targets) > 0 {
		last["targets"] = targets
	}
	_ = enc.Encode(last)
	return ExitOK
}

// RunStdin takes credentials_path from stdin to build the API, then runs like Run.
// A registration without credentials_path is a configuration failure.
func RunStdin(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, newAPI func(credentialsPath string) API, now func() time.Time) int {
	raw, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintln(stderr, "feishu source:", err)
		return ExitTemporary
	}
	var in Input
	if err := json.Unmarshal(raw, &in); err != nil {
		fmt.Fprintln(stderr, "feishu source: bad input:", err)
		return ExitAuth
	}
	if in.CredentialsPath == "" {
		fmt.Fprintln(stderr, "feishu source: the source has no credentials_path, register one and run `apa source auth`")
		return ExitAuth
	}
	return Run(ctx, bytes.NewReader(raw), stdout, stderr, newAPI(in.CredentialsPath), now)
}

// stream is one chat's resume position. At is the create time (millisecond precision) of the newest message handled;
// Seen holds the ids handled whose create time equals At (several messages can share a millisecond).
type stream struct {
	At   time.Time `json:"at"`
	Seen []string  `json:"seen,omitempty"`
}

// isNew reports whether a message is past the position: not older than At and not already handled at At.
func (s *stream) isNew(at time.Time, id string) bool {
	return !at.Before(s.At) && !(at.Equal(s.At) && slices.Contains(s.Seen, id))
}

// record moves the position to the message.
func (s *stream) record(at time.Time, id string) {
	if at.After(s.At) {
		s.At, s.Seen = at, nil
	}
	s.Seen = append(s.Seen, id)
}

// budget is the event count and byte allowance of one run, shared by all chats.
type budget struct{ events, bytes int }

func (b *budget) full() bool { return b.events >= maxEvents || b.bytes >= maxBytes }

// take accounts for an event of n bytes; it refuses once the allowance would be exceeded, except for the first event.
func (b *budget) take(n int) bool {
	if b.events > 0 && (b.events >= maxEvents || b.bytes+n > maxBytes) {
		return false
	}
	b.events++
	b.bytes += n
	return true
}

func parseWindow(name, v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, &Error{Exit: ExitAuth, Msg: fmt.Sprintf("bad window.%s %q, want RFC3339: %v", name, v, err)}
	}
	return t, nil
}

// pull reads the chats; warnings that do not stop the run (the bot's open_id is unknown) go to warn.
func pull(ctx context.Context, stdin io.Reader, warn io.Writer, api API, now time.Time) ([]event, string, []target, error) {
	var in Input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return nil, "", nil, &Error{Exit: ExitAuth, Msg: "bad input: " + err.Error()}
	}
	for _, id := range append(slices.Clone(in.Config.Chats), in.Config.ExcludeChats...) {
		if !chatIDRe.MatchString(id) {
			return nil, "", nil, &Error{Exit: ExitAuth, Msg: fmt.Sprintf("bad chat id %q, want oc_…", id)}
		}
	}
	saved := map[string]*stream{}
	if in.Cursor != "" {
		if err := json.Unmarshal([]byte(in.Cursor), &saved); err != nil {
			return nil, "", nil, &Error{Exit: ExitAuth, Msg: "bad cursor: " + err.Error()}
		}
	}
	to, err := parseWindow("to", in.Window.To)
	if err != nil {
		return nil, "", nil, err
	}
	if to.IsZero() {
		to = now
	}
	to = to.UTC().Truncate(time.Millisecond)
	from, err := parseWindow("from", in.Window.From)
	if err != nil {
		return nil, "", nil, err
	}
	// A chat seen for the first time starts at the window start, or now: the history is not poured into the pipeline.
	start := from.UTC().Truncate(time.Millisecond)
	if from.IsZero() {
		start = to
	}

	chats, err := api.Chats(ctx)
	if err != nil {
		return nil, "", nil, fmt.Errorf("list chats: %w", err)
	}
	byID := map[string]Chat{}
	for _, c := range chats {
		if c.ChatStatus == "" || c.ChatStatus == "normal" {
			byID[c.ChatID] = c
		}
	}
	var ids []string
	if len(in.Config.Chats) > 0 {
		for _, id := range in.Config.Chats {
			if _, ok := byID[id]; !ok {
				return nil, "", nil, &Error{Exit: ExitAuth, Msg: fmt.Sprintf("chat %s is not among the groups the bot is in; add the bot to the group or remove it from config.chats", id)}
			}
			ids = append(ids, id)
		}
	} else {
		for id := range byID {
			ids = append(ids, id)
		}
	}
	ids = slices.DeleteFunc(ids, func(id string) bool {
		quarantined := slices.Contains(in.SkipTargets, id) && !slices.Contains(in.ProbeTargets, id)
		return slices.Contains(in.Config.ExcludeChats, id) || quarantined
	})
	sort.Strings(ids)
	ids = slices.Compact(ids)

	// A failure here only loses the bot's own mentions for this run: messages are still read, configured mentions still count.
	bot, err := api.BotOpenID(ctx)
	if err != nil {
		fmt.Fprintln(warn, "feishu source: bot open_id unknown, mentions of the bot are not detected this run:", err)
		bot = ""
	}
	who := newWatched(bot, in.Config)

	next := saved // chats not listed this time keep their position
	var out []event
	var targets []target
	var bud budget
	for _, id := range ids {
		s := saved[id]
		if s == nil {
			s = &stream{At: start}
		}
		next[id] = s
		if bud.full() {
			continue
		}
		before := *s
		evs, err := sweep(ctx, api, byID[id], in.Config.IncludeBots, who, s, to, &bud)
		var e *Error
		switch {
		case err == nil:
			targets = append(targets, target{ID: id, Status: "ok"})
		case ctx.Err() == nil && errors.As(err, &e) && e.Exit == ExitTemporary && e.Code != "" && e.Code != rateLimit:
			// The platform refused this chat's page with a reason (PAGE_NOT_READY for a dissolved group, one the bot
			// left, or a page not ready yet): the others go on and the kernel counts it (§9.2). Nothing of it is kept.
			fmt.Fprintf(warn, "feishu source: chat %s: %v\n", id, err)
			*s = before
			targets = append(targets, target{ID: id, Status: "transient", Code: e.Code})
			continue
		default: // auth, rate limit, network or an unreadable message: the run fails and is retried as before
			return nil, "", nil, fmt.Errorf("chat %s: %w", id, err)
		}
		out = append(out, evs...)
	}
	cursor, err := json.Marshal(next)
	if err != nil {
		return nil, "", nil, err
	}
	return out, string(cursor), targets, nil
}

// sweep reads a chat from s.At forward, oldest first, while the run's budget allows, and advances s.
// Messages after `to` are left for the next run. Skipped messages (system, recalled, bots) still move the cursor.
func sweep(ctx context.Context, api API, chat Chat, includeBots bool, who watched, s *stream, to time.Time, bud *budget) ([]event, error) {
	var out []event
	// The platform's start is in whole seconds: start one second before the cursor's second, so a rounded or
	// exclusive start cannot lose a message; what was handled already is dropped below.
	since := s.At.Truncate(time.Second).Add(-time.Second)
	token := ""
	for page := 0; page < maxPages; page++ {
		p, err := api.Messages(ctx, chat.ChatID, since, token)
		if err != nil {
			return nil, err
		}
		for _, raw := range p.Messages {
			var m message
			if err := json.Unmarshal(raw, &m); err != nil || m.MessageID == "" {
				return nil, fmt.Errorf("unexpected message: %.200s", raw)
			}
			at, ok := parseTime(m.CreateTime)
			if !ok {
				return nil, fmt.Errorf("message %s: unreadable create_time %v", m.MessageID, m.CreateTime)
			}
			if at.After(to) {
				return out, nil
			}
			if !s.isNew(at, m.MessageID) {
				continue
			}
			if ev, ok := toEvent(chat, m, raw, at, includeBots, who); ok {
				b, err := json.Marshal(ev)
				if err != nil {
					return nil, err
				}
				if !bud.take(len(b) + 1) {
					return out, nil // left for the next run: the cursor stays before it
				}
				out = append(out, ev)
			}
			s.record(at, m.MessageID)
			if bud.events >= maxEvents {
				return out, nil
			}
		}
		if p.Next == "" {
			return out, nil
		}
		token = p.Next
	}
	return out, nil
}

// message is one item of the platform's message listing (GET /open-apis/im/v1/messages).
type message struct {
	MessageID  string `json:"message_id"`
	MsgType    string `json:"msg_type"`
	CreateTime any    `json:"create_time"` // epoch milliseconds, as a string
	Deleted    bool   `json:"deleted"`
	ChatID     string `json:"chat_id"`
	ThreadID   string `json:"thread_id"`
	ParentID   string `json:"parent_id"`
	RootID     string `json:"root_id"`
	Sender     struct {
		ID         string `json:"id"`
		IDType     string `json:"id_type"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Body struct {
		Content string `json:"content"` // JSON text whose shape depends on msg_type
	} `json:"body"`
	Mentions []struct {
		Key  string `json:"key"` // the placeholder in the text, e.g. @_user_1
		ID   any    `json:"id"`
		Name string `json:"name"`
	} `json:"mentions"`
}

// parseTime reads create_time: epoch milliseconds (what the platform returns), or epoch seconds, as a string or number.
func parseTime(v any) (time.Time, bool) {
	var n int64
	switch x := v.(type) {
	case float64:
		n = int64(x)
	case string:
		var err error
		if n, err = strconv.ParseInt(strings.TrimSpace(x), 10, 64); err != nil {
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	if n <= 0 {
		return time.Time{}, false
	}
	if n > 1e11 { // milliseconds
		return time.UnixMilli(n).UTC(), true
	}
	return time.Unix(n, 0).UTC(), true
}

// render turns body.content into the text shown in detail: text and post messages as text, anything else as a placeholder.
func render(m message) string {
	var c map[string]any
	if json.Unmarshal([]byte(m.Body.Content), &c) != nil {
		return m.Body.Content
	}
	switch m.MsgType {
	case "text":
		t, _ := c["text"].(string)
		for _, mt := range m.Mentions {
			if mt.Key != "" && strings.TrimSpace(mt.Name) != "" {
				t = strings.ReplaceAll(t, mt.Key, "@"+strings.TrimSpace(mt.Name))
			}
		}
		return t
	case "post":
		return postText(c)
	}
	return "[" + m.MsgType + " message]"
}

// postText flattens a rich-text message: the title, then one line per paragraph. The content is either
// {title, content} or the same under a locale key.
func postText(c map[string]any) string {
	if _, ok := c["content"]; !ok {
		for _, v := range c {
			if inner, ok := v.(map[string]any); ok {
				c = inner
				break
			}
		}
	}
	var lines []string
	if t, _ := c["title"].(string); t != "" {
		lines = append(lines, t)
	}
	paras, _ := c["content"].([]any)
	for _, p := range paras {
		var line strings.Builder
		els, _ := p.([]any)
		for _, e := range els {
			el, _ := e.(map[string]any)
			switch el["tag"] {
			case "text", "a":
				t, _ := el["text"].(string)
				line.WriteString(t)
			case "at":
				name, _ := el["user_name"].(string)
				line.WriteString("@" + name)
			case "img":
				line.WriteString("[image]")
			}
		}
		lines = append(lines, line.String())
	}
	return strings.Join(lines, "\n")
}

// toEvent maps a message to an event; ok is false for messages that carry nothing to act on.
func toEvent(chat Chat, m message, raw json.RawMessage, at time.Time, includeBots bool, who watched) (event, bool) {
	if m.Deleted || m.MsgType == "system" {
		return event{}, false
	}
	bot := m.Sender.SenderType != "" && m.Sender.SenderType != "user"
	if bot && !includeBots {
		return event{}, false
	}
	chatID := m.ChatID
	if chatID == "" {
		chatID = chat.ChatID
	}
	name := chat.Name
	if name == "" {
		name = chatID
	}
	keys := []string{"feishu:msg:" + m.MessageID}
	if m.ParentID != "" {
		keys = append(keys, "feishu:msg:"+m.ParentID)
	}
	if m.ThreadID != "" {
		keys = append(keys, "feishu:thread:"+m.ThreadID)
	}
	h := map[string]any{"Chat-Id": chatID, "Chat-Name": name, "Message-Id": m.MessageID, "Message-Type": m.MsgType}
	set := func(k, v string) {
		if v != "" {
			h[k] = v
		}
	}
	set("Thread-Id", m.ThreadID)
	set("Parent-Id", m.ParentID)
	set("Root-Id", m.RootID)
	set("Sender-Id", m.Sender.ID)
	set("Sender-Id-Type", m.Sender.IDType)
	set("Sender-Type", m.Sender.SenderType)
	var mentions []string
	for _, mt := range m.Mentions {
		label := strings.TrimSpace(mt.Name)
		if label == "" {
			label = mentionID(mt.ID) // an unnamed mention keeps its id rather than an empty entry
		}
		if label != "" {
			mentions = append(mentions, label)
		}
	}
	if len(mentions) > 0 {
		h["Mentions"] = mentions
	}
	text := render(m)
	typ := "chat.message"
	if who.named(m) {
		typ = "chat.mention"
	}
	ev := event{
		ID:              "feishu-" + m.MessageID,
		Type:            typ,
		Subject:         name,
		Summary:         clip(strings.TrimSpace(m.Sender.ID+": "+text), sumLimit),
		Detail:          text,
		Headers:         h,
		Original:        &original{MediaType: "application/json", Text: string(raw)},
		OccurredAt:      at.UTC().Format(time.RFC3339Nano),
		CorrelationKeys: keys,
		Sender:          m.Sender.ID,
		SenderVerified:  m.Sender.ID != "",
	}
	switch m.MsgType {
	case "text", "post", "":
	default:
		// Images, files, audio, video and cards are shown as a placeholder; the binaries are not fetched.
		ev.Content = &declared{State: "partial", Missing: []missing{{Part: "attachments", Reason: "message type " + m.MsgType + " is shown as a placeholder; media is not fetched"}}}
	}
	return ev, true
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
