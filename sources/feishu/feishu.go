// Package feishu is the bundled pull program for Feishu / Lark group chats (design §9.1, §9.2, Appendix D.10).
//
// It follows the Source execution contract (stdin JSON → standard event JSONL + last-line cursor + exit code) and
// reads through the official lark-cli (§5.7) with the bot (application) identity, so it sees the groups the bot is
// a member of and needs no per-user OAuth. This package only maps messages to events and keeps the cursor.
// Replacing lark-cli (with the platform's SDK or another tool) means writing another type that implements API and
// swapping it in cmd/feishu-source; events, cursor and exit codes do not change.
//
// One event per message, `chat.message`, id `feishu-<message_id>`. Each event keeps what is needed to answer
// the message later (the owner confirms first; the reply is a lark-cli call by the main session, not an APA
// write-back): chat id and name, message id, thread id, parent message id, sender id and name, in `headers`,
// and the message as lark-cli returned it in `original`.
//
// Correlation keys are per message and per thread, never per chat: one group carries many unrelated topics, and a
// chat-wide key would attach them all to one item (§9.4). A message carries `feishu:msg:<its id>` and, when it
// replies to another message, `feishu:msg:<parent id>`; a message in a topic thread also carries
// `feishu:thread:<thread id>`.
//
// The cursor is per chat (see stream). Message times have second precision, so a stream keeps the ids already emitted
// for its newest second, the same way the code-hosting source does.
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

// API is the read side of the platform. Failures should be *Error so they map to exit codes; other errors count as temporary.
type API interface {
	Chats(ctx context.Context) ([]Chat, error)
	Messages(ctx context.Context, chatID string, start time.Time, pageToken string) (Page, error)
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
}

// Config is the registration's config. Without Chats the source reads every group the bot is in.
type Config struct {
	Chats        []string `json:"chats"`         // allow list of chat ids (oc_…); empty: every group the bot is in
	ExcludeChats []string `json:"exclude_chats"` // chat ids never read, applied after Chats
	Profile      string   `json:"profile"`       // optional lark-cli profile inside the credentials directory
	IncludeBots  bool     `json:"include_bots"`  // also emit messages sent by apps and bots (default: skipped, so the bot's own replies do not loop back)
}

var chatIDRe = regexp.MustCompile(`^oc_[A-Za-z0-9]+$`)
var profileRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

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
	events, cursor, err := pull(ctx, stdin, api, now())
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
	_ = enc.Encode(map[string]string{"cursor": cursor})
	return ExitOK
}

// RunStdin takes credentials_path and the profile from stdin to build the API, then runs like Run.
// A registration without credentials_path is a configuration failure.
func RunStdin(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, newAPI func(credentialsPath, profile string) API, now func() time.Time) int {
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
	if in.Config.Profile != "" && !profileRe.MatchString(in.Config.Profile) {
		fmt.Fprintf(stderr, "feishu source: bad profile %q\n", in.Config.Profile)
		return ExitAuth
	}
	return Run(ctx, bytes.NewReader(raw), stdout, stderr, newAPI(in.CredentialsPath, in.Config.Profile), now)
}

// stream is one chat's resume position. At is the create time of the newest message handled; Seen holds the ids
// already emitted whose create time equals At (the platform's time has second precision, so more messages can arrive
// in that second after a run).
type stream struct {
	At   time.Time `json:"at"`
	Seen []string  `json:"seen,omitempty"`
}

// admit records a message and reports whether it is new.
func (s *stream) admit(at time.Time, id string) bool {
	if at.Before(s.At) {
		return false
	}
	if at.After(s.At) {
		s.At, s.Seen = at, nil
	}
	if slices.Contains(s.Seen, id) {
		return false
	}
	s.Seen = append(s.Seen, id)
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

func pull(ctx context.Context, stdin io.Reader, api API, now time.Time) ([]event, string, error) {
	var in Input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return nil, "", &Error{Exit: ExitAuth, Msg: "bad input: " + err.Error()}
	}
	for _, id := range append(slices.Clone(in.Config.Chats), in.Config.ExcludeChats...) {
		if !chatIDRe.MatchString(id) {
			return nil, "", &Error{Exit: ExitAuth, Msg: fmt.Sprintf("bad chat id %q, want oc_…", id)}
		}
	}
	saved := map[string]*stream{}
	if in.Cursor != "" {
		if err := json.Unmarshal([]byte(in.Cursor), &saved); err != nil {
			return nil, "", &Error{Exit: ExitAuth, Msg: "bad cursor: " + err.Error()}
		}
	}
	to, err := parseWindow("to", in.Window.To)
	if err != nil {
		return nil, "", err
	}
	if to.IsZero() {
		to = now
	}
	to = to.UTC().Truncate(time.Second)
	from, err := parseWindow("from", in.Window.From)
	if err != nil {
		return nil, "", err
	}
	// A chat seen for the first time starts at the window start, or now: the history is not poured into the pipeline.
	start := from.UTC().Truncate(time.Second)
	if from.IsZero() {
		start = to
	}

	chats, err := api.Chats(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("list chats: %w", err)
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
				return nil, "", &Error{Exit: ExitAuth, Msg: fmt.Sprintf("chat %s is not among the groups the bot is in; add the bot to the group or remove it from config.chats", id)}
			}
			ids = append(ids, id)
		}
	} else {
		for id := range byID {
			ids = append(ids, id)
		}
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(in.Config.ExcludeChats, id) })
	sort.Strings(ids)
	ids = slices.Compact(ids)

	next := saved // chats not listed this time keep their position
	var out []event
	budget := maxEvents
	for _, id := range ids {
		s := saved[id]
		if s == nil {
			s = &stream{At: start}
		}
		next[id] = s
		if budget <= 0 {
			continue
		}
		evs, err := sweep(ctx, api, byID[id], in.Config.IncludeBots, s, to, budget)
		if err != nil {
			return nil, "", fmt.Errorf("chat %s: %w", id, err)
		}
		out = append(out, evs...)
		budget -= len(evs)
	}
	cursor, err := json.Marshal(next)
	if err != nil {
		return nil, "", err
	}
	return out, string(cursor), nil
}

// sweep reads a chat from s.At forward, oldest first, up to budget events, and advances s.
// Messages after `to` are left for the next run. Skipped messages (system, recalled, bots) still move the cursor.
func sweep(ctx context.Context, api API, chat Chat, includeBots bool, s *stream, to time.Time, budget int) ([]event, error) {
	var out []event
	// Start one second early: if the platform treats the start as exclusive or rounds it, nothing is lost; the
	// older messages are dropped below.
	since := s.At.Add(-time.Second)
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
				return nil, fmt.Errorf("message %s: unreadable create_time %q", m.MessageID, m.CreateTime)
			}
			if at.After(to) {
				return out, nil
			}
			if !s.admit(at, m.MessageID) {
				continue
			}
			if ev, ok := toEvent(chat, m, raw, at, includeBots); ok {
				out = append(out, ev)
			}
			if len(out) >= budget {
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

type message struct {
	MessageID  string `json:"message_id"`
	MsgType    string `json:"msg_type"`
	Content    string `json:"content"`
	CreateTime any    `json:"create_time"`
	Deleted    bool   `json:"deleted"`
	ChatID     string `json:"chat_id"`
	ThreadID   string `json:"thread_id"`
	ReplyTo    string `json:"reply_to"`
	ParentID   string `json:"parent_id"`
	RootID     string `json:"root_id"`
	AppLink    string `json:"message_app_link"`
	Sender     struct {
		ID         string `json:"id"`
		IDType     string `json:"id_type"`
		SenderType string `json:"sender_type"`
		Name       string `json:"name"`
	} `json:"sender"`
	Mentions []struct {
		ID   any    `json:"id"`
		Name string `json:"name"`
	} `json:"mentions"`
}

// parseTime reads lark-cli's create_time: "2006-01-02 15:04:05" in the local zone of the machine it runs on
// (which is where this program runs too), RFC3339, or epoch seconds / milliseconds.
func parseTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case float64:
		return epoch(int64(x)), true
	case string:
		x = strings.TrimSpace(x)
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return epoch(n), true
		}
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t.UTC(), true
		}
		for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
			if t, err := time.ParseInLocation(layout, x, time.Local); err == nil {
				return t.UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func epoch(n int64) time.Time {
	if n > 1e11 { // milliseconds
		return time.UnixMilli(n).UTC().Truncate(time.Second)
	}
	return time.Unix(n, 0).UTC()
}

// toEvent maps a message to an event; ok is false for messages that carry nothing to act on.
func toEvent(chat Chat, m message, raw json.RawMessage, at time.Time, includeBots bool) (event, bool) {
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
	parent := m.ParentID
	if parent == "" {
		parent = m.ReplyTo
	}
	keys := []string{"feishu:msg:" + m.MessageID}
	if parent != "" {
		keys = append(keys, "feishu:msg:"+parent)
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
	set("Parent-Id", parent)
	set("Root-Id", m.RootID)
	set("Sender-Id", m.Sender.ID)
	set("Sender-Id-Type", m.Sender.IDType)
	set("Sender-Type", m.Sender.SenderType)
	set("Sender-Name", m.Sender.Name)
	var mentions []string
	for _, mt := range m.Mentions {
		mentions = append(mentions, strings.TrimSpace(mt.Name))
	}
	if len(mentions) > 0 {
		h["Mentions"] = mentions
	}
	who := m.Sender.Name
	if who == "" {
		who = m.Sender.ID
	}
	ev := event{
		ID:              "feishu-" + m.MessageID,
		Type:            "chat.message",
		Subject:         name,
		Summary:         clip(strings.TrimSpace(who+": "+m.Content), sumLimit),
		Detail:          m.Content,
		Headers:         h,
		Original:        &original{MediaType: "application/json", Text: string(raw)},
		Link:            m.AppLink,
		OccurredAt:      at.UTC().Format(time.RFC3339),
		CorrelationKeys: keys,
		Sender:          m.Sender.ID,
		SenderVerified:  m.Sender.ID != "",
	}
	switch m.MsgType {
	case "text", "post", "":
	default:
		// Images, files, audio, video and cards arrive as placeholders in the text; the binaries are not fetched.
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
