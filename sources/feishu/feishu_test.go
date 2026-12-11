package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fake is an in-memory platform: messages per chat, oldest first, paged by pageSize like lark-cli.
type fake struct {
	chats    []Chat
	msgs     map[string][]string // chat id → raw messages, oldest first
	pageSize int
	chatsErr error
	msgErr   map[string]error
	calls    []string
	bot      string // the bot's own open_id
	botErr   error
	botCalls int
}

func (f *fake) Chats(context.Context) ([]Chat, error) { return f.chats, f.chatsErr }

func (f *fake) BotOpenID(context.Context) (string, error) {
	f.botCalls++
	return f.bot, f.botErr
}

func (f *fake) Messages(_ context.Context, chat string, start time.Time, token string) (Page, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s@%s#%s", chat, start.UTC().Format(time.RFC3339), token))
	if err := f.msgErr[chat]; err != nil {
		return Page{}, err
	}
	var in []json.RawMessage
	for _, raw := range f.msgs[chat] {
		var m message
		_ = json.Unmarshal([]byte(raw), &m)
		if at, ok := parseTime(m.CreateTime); !ok || !at.Before(start) {
			in = append(in, json.RawMessage(raw))
		}
	}
	size := f.pageSize
	if size == 0 {
		size = 50
	}
	off := 0
	fmt.Sscanf(token, "%d", &off)
	end := min(off+size, len(in))
	p := Page{Messages: in[off:end]}
	if end < len(in) {
		p.Next = fmt.Sprint(end)
	}
	return p, nil
}

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// msg builds a message as the platform's listing returns it: create_time is epoch milliseconds in a string,
// the text is JSON inside body.content, and the sender carries no name.
func msg(id string, at time.Time, text string, extra string) string {
	content, _ := json.Marshal(map[string]string{"text": text})
	return fmt.Sprintf(`{"message_id":%q,"msg_type":"text","body":{"content":%q},"create_time":"%d","chat_id":"oc_1",`+
		`"sender":{"id":"ou_a","id_type":"open_id","sender_type":"user","tenant_key":"t"}%s}`, id, content, at.UnixMilli(), extra)
}

func input(cfg string, cursor string, from, to time.Time) string {
	return fmt.Sprintf(`{"source_id":"src_f","config":%s,"cursor":%q,"window":{"from":%q,"to":%q},"credentials_path":"/c"}`,
		cfg, cursor, from.Format(time.RFC3339), to.Format(time.RFC3339))
}

type result struct {
	code    int
	events  []event
	cursor  string
	targets []target
	stderr  string
	raw     string
}

func run(t *testing.T, api API, in string, now time.Time) result {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), strings.NewReader(in), &out, &errb, api, func() time.Time { return now })
	r := result{code: code, stderr: errb.String(), raw: out.String()}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != ExitOK {
		if out.Len() != 0 {
			t.Fatalf("a failed run must print nothing, got %q", out.String())
		}
		return r
	}
	var last struct {
		Cursor  string   `json:"cursor"`
		Targets []target `json:"targets"` // source targets beside the cursor (main document §9.2)
	}
	dec := json.NewDecoder(strings.NewReader(lines[len(lines)-1]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&last); err != nil || last.Cursor == "" {
		t.Fatalf("last line is not a cursor: %q", lines[len(lines)-1])
	}
	r.cursor, r.targets = last.Cursor, last.Targets
	for _, l := range lines[:len(lines)-1] {
		if l == "" {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatal(err)
		}
		r.events = append(r.events, ev)
	}
	return r
}

func ids(evs []event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.ID)
	}
	return out
}

func twoChats() *fake {
	return &fake{chats: []Chat{{ChatID: "oc_1", Name: "Ops", ChatStatus: "normal"}, {ChatID: "oc_2", Name: "Fun", ChatStatus: "normal"}, {ChatID: "oc_3", Name: "Old", ChatStatus: "dissolved"}},
		msgs: map[string][]string{}}
}

// First pull: a chat seen for the first time starts at the window start; auto-discovery skips dissolved groups.
func TestFirstPullStartsAtWindowAndDiscoversChats(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{msg("om_old", t0.Add(-time.Hour), "before the window", ""), msg("om_1", t0.Add(time.Minute), "first", ""), msg("om_2", t0.Add(2*time.Minute), "second", "")}
	f.msgs["oc_2"] = []string{msg("om_3", t0.Add(time.Minute), "fun", "")}
	f.msgs["oc_3"] = []string{msg("om_4", t0.Add(time.Minute), "dissolved", "")}
	r := run(t, f, input(`{}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got, want := ids(r.events), []string{"feishu-om_1", "feishu-om_2", "feishu-om_3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	// Without a window start the history is not poured in: a new chat starts at "now".
	f2 := twoChats()
	f2.msgs["oc_1"] = []string{msg("om_x", t0.Add(-time.Hour), "old", "")}
	in := fmt.Sprintf(`{"config":{},"cursor":"","window":{"from":"","to":""},"credentials_path":"/c"}`)
	if r := run(t, f2, in, t0); r.code != ExitOK || len(r.events) != 0 {
		t.Fatalf("no window: code %d events %v", r.code, ids(r.events))
	}
}

// Incremental: the cursor moves to the newest message; the next run emits only what is new, and a replay emits nothing.
func TestCursorAdvancesAndReplayIsEmpty(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{msg("om_1", t0.Add(time.Minute), "one", ""), msg("om_2", t0.Add(2*time.Minute), "two", "")}
	r1 := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	f.msgs["oc_1"] = append(f.msgs["oc_1"], msg("om_3", t0.Add(3*time.Minute), "three", ""))
	r2 := run(t, f, input(`{"chats":["oc_1"]}`, r1.cursor, t0, t0.Add(2*time.Hour)), t0.Add(2*time.Hour))
	if got := ids(r2.events); !reflect.DeepEqual(got, []string{"feishu-om_3"}) {
		t.Fatalf("second run = %v", got)
	}
	r3 := run(t, f, input(`{"chats":["oc_1"]}`, r2.cursor, t0, t0.Add(3*time.Hour)), t0.Add(3*time.Hour))
	if len(r3.events) != 0 || r3.cursor != r2.cursor {
		t.Fatalf("replay: events %v, cursor %s vs %s", ids(r3.events), r3.cursor, r2.cursor)
	}
	// The read starts a second before the cursor, so an exclusive or rounded start cannot lose a message.
	last := f.calls[len(f.calls)-1]
	if !strings.HasPrefix(last, "oc_1@"+t0.Add(3*time.Minute-time.Second).Format(time.RFC3339)) {
		t.Fatalf("last call %s", last)
	}
}

// Messages sharing the newest second: the ones already emitted are not repeated, a late one in that second is.
func TestSameSecondMessagesAreNotLostOrRepeated(t *testing.T) {
	f := twoChats()
	at := t0.Add(time.Minute)
	f.msgs["oc_1"] = []string{msg("om_1", at, "a", "")}
	r1 := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	f.msgs["oc_1"] = append(f.msgs["oc_1"], msg("om_2", at, "b", ""))
	r2 := run(t, f, input(`{"chats":["oc_1"]}`, r1.cursor, t0, t0.Add(2*time.Hour)), t0.Add(2*time.Hour))
	if got := ids(r2.events); !reflect.DeepEqual(got, []string{"feishu-om_2"}) {
		t.Fatalf("got %v", got)
	}
}

// Paging and the per-run budget: a backlog larger than one run resumes where it stopped, with no gap and no repeat.
func TestBacklogResumesAcrossRuns(t *testing.T) {
	f := twoChats()
	f.pageSize = 20
	var want []string
	for i := 0; i < maxEvents+30; i++ {
		id := fmt.Sprintf("om_%04d", i)
		f.msgs["oc_1"] = append(f.msgs["oc_1"], msg(id, t0.Add(time.Duration(i+1)*time.Second), "m", ""))
		want = append(want, "feishu-"+id)
	}
	r1 := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	r2 := run(t, f, input(`{"chats":["oc_1"]}`, r1.cursor, t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if len(r1.events) != maxEvents {
		t.Fatalf("first run emitted %d, want %d", len(r1.events), maxEvents)
	}
	if got := append(ids(r1.events), ids(r2.events)...); !reflect.DeepEqual(got, want) {
		t.Fatalf("two runs emitted %d events, want %d in order", len(got), len(want))
	}
}

// Messages after window.to wait for the next run, and do not move the cursor past themselves.
func TestMessagesAfterWindowEndWait(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{msg("om_1", t0.Add(time.Minute), "in", ""), msg("om_2", t0.Add(time.Hour), "later", "")}
	r1 := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(10*time.Minute)), t0.Add(10*time.Minute))
	if !reflect.DeepEqual(ids(r1.events), []string{"feishu-om_1"}) {
		t.Fatalf("got %v", ids(r1.events))
	}
	r2 := run(t, f, input(`{"chats":["oc_1"]}`, r1.cursor, t0, t0.Add(2*time.Hour)), t0.Add(2*time.Hour))
	if !reflect.DeepEqual(ids(r2.events), []string{"feishu-om_2"}) {
		t.Fatalf("got %v", ids(r2.events))
	}
}

// The event carries everything the main session needs to reply later, and correlation keys never name the whole chat.
func TestLocatorFieldsAndCorrelationKeys(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{
		msg("om_top", t0.Add(time.Minute), "plain", ""),
		msg("om_reply", t0.Add(2*time.Minute), "a reply", `,"parent_id":"om_top","root_id":"om_top"`),
		msg("om_topic", t0.Add(3*time.Minute), "in a topic", `,"thread_id":"omt_9","parent_id":"om_top","root_id":"om_top"`),
	}
	r := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if len(r.events) != 3 {
		t.Fatalf("events %v", ids(r.events))
	}
	top, reply, topic := r.events[0], r.events[1], r.events[2]
	if !reflect.DeepEqual(top.CorrelationKeys, []string{"feishu:msg:om_top"}) {
		t.Errorf("top keys %v", top.CorrelationKeys)
	}
	if !reflect.DeepEqual(reply.CorrelationKeys, []string{"feishu:msg:om_reply", "feishu:msg:om_top"}) {
		t.Errorf("reply keys %v", reply.CorrelationKeys)
	}
	if !reflect.DeepEqual(topic.CorrelationKeys, []string{"feishu:msg:om_topic", "feishu:msg:om_top", "feishu:thread:omt_9"}) {
		t.Errorf("topic keys %v", topic.CorrelationKeys)
	}
	for _, e := range r.events {
		for _, k := range e.CorrelationKeys {
			if strings.Contains(k, "oc_1") {
				t.Errorf("a key names the whole chat: %s", k)
			}
		}
	}
	want := map[string]any{"Chat-Id": "oc_1", "Chat-Name": "Ops", "Message-Id": "om_topic", "Message-Type": "text", "Thread-Id": "omt_9",
		"Parent-Id": "om_top", "Root-Id": "om_top", "Sender-Id": "ou_a", "Sender-Id-Type": "open_id", "Sender-Type": "user"}
	if !reflect.DeepEqual(topic.Headers, want) {
		t.Errorf("headers %v", topic.Headers)
	}
	if topic.Type != "chat.message" || topic.Subject != "Ops" || topic.Sender != "ou_a" || !topic.SenderVerified ||
		topic.Detail != "in a topic" || topic.Summary != "ou_a: in a topic" {
		t.Errorf("event %+v", topic)
	}
	if topic.Original == nil || topic.Original.MediaType != "application/json" || !strings.Contains(topic.Original.Text, `"thread_id":"omt_9"`) {
		t.Errorf("original %+v", topic.Original)
	}
	if topic.OccurredAt != t0.Add(3*time.Minute).Format(time.RFC3339) {
		t.Errorf("occurred_at %s", topic.OccurredAt)
	}
}

// Filters: allow list, exclude list, bot senders, recalled and system messages; skipped messages still move the cursor.
func TestFilters(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{
		msg("om_1", t0.Add(time.Minute), "ok", ""),
		`{"message_id":"om_bot","msg_type":"text","body":{"content":"{\"text\":\"I am the bot\"}"},"create_time":"` + fmt.Sprint(t0.Add(2*time.Minute).UnixMilli()) + `","sender":{"id":"cli_app","sender_type":"app"}}`,
		msg("om_del", t0.Add(3*time.Minute), "gone", `,"deleted":true`),
		strings.Replace(msg("om_sys", t0.Add(4*time.Minute), "joined", ""), `"msg_type":"text"`, `"msg_type":"system"`, 1),
	}
	f.msgs["oc_2"] = []string{msg("om_f", t0.Add(time.Minute), "fun", "")}
	r := run(t, f, input(`{"exclude_chats":["oc_2"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if got := ids(r.events); !reflect.DeepEqual(got, []string{"feishu-om_1"}) {
		t.Fatalf("got %v", got)
	}
	var cur map[string]stream
	_ = json.Unmarshal([]byte(r.cursor), &cur)
	if !cur["oc_1"].At.Equal(t0.Add(4 * time.Minute)) {
		t.Errorf("skipped messages must still advance the cursor: %v", cur["oc_1"].At)
	}
	if _, ok := cur["oc_2"]; ok {
		t.Error("an excluded chat has no cursor")
	}
	r = run(t, f, input(`{"include_bots":true,"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if got := ids(r.events); !reflect.DeepEqual(got, []string{"feishu-om_1", "feishu-om_bot"}) {
		t.Fatalf("include_bots: %v", got)
	}
}

// Non-text messages are kept as placeholders and said to be partial.
func TestMediaMessageIsPartial(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{strings.Replace(msg("om_img", t0.Add(time.Minute), "", ""), `"msg_type":"text"`, `"msg_type":"image"`, 1)}
	r := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	c := r.events[0].Content
	if r.events[0].Detail != "[image message]" {
		t.Errorf("detail %q", r.events[0].Detail)
	}
	if c == nil || c.State != "partial" || c.Missing[0].Part != "attachments" {
		t.Fatalf("content %+v", c)
	}
}

func TestParseTimeReadsPlatformForms(t *testing.T) {
	want := time.Date(2026, 12, 1, 10, 0, 5, 0, time.UTC)
	for _, v := range []any{fmt.Sprint(want.UnixMilli()), fmt.Sprint(want.Unix()), float64(want.Unix())} {
		if got, ok := parseTime(v); !ok || !got.Equal(want) {
			t.Errorf("%v → %v %v", v, got, ok)
		}
	}
	if got, _ := parseTime("1764583205123"); got.Nanosecond() != 123e6 {
		t.Errorf("milliseconds were truncated: %v", got)
	}
	// The minute-precision text of the `+chat-messages-list` shortcut is not accepted: it would silently lose messages.
	for _, bad := range []any{"2026-12-01 10:00", "yesterday", "0", nil} {
		if _, ok := parseTime(bad); ok {
			t.Errorf("%v must not parse", bad)
		}
	}
}

// A window that starts at a non-zero second inside a minute: messages after it in that same second and in the rest of
// the minute are emitted, earlier ones are not.
func TestStartInsideMinuteLosesNothing(t *testing.T) {
	f := twoChats()
	from := time.Date(2026, 12, 3, 10, 0, 35, 0, time.UTC) // the kernel's window carries whole seconds
	f.msgs["oc_1"] = []string{
		msg("om_before", from.Add(-time.Millisecond), "just before", ""),
		msg("om_same", from.Add(100*time.Millisecond), "same second", ""),
		msg("om_rest", from.Add(20*time.Second), "rest of the minute", ""),
	}
	r := run(t, f, input(`{"chats":["oc_1"]}`, "", from, from.Add(time.Hour)), from.Add(time.Hour))
	if got, want := ids(r.events), []string{"feishu-om_same", "feishu-om_rest"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if r.events[0].OccurredAt != "2026-12-03T10:00:35.1Z" {
		t.Errorf("occurred_at %s", r.events[0].OccurredAt)
	}
}

// Output bytes: a run stops before the event that would exceed the budget and the cursor stays before it;
// the first event is always sent, however large, so the cursor cannot stall.
func TestByteBudgetStopsRunAndFirstEventAlwaysGoes(t *testing.T) {
	defer func(old int) { maxBytes = old }(maxBytes)
	f := twoChats()
	big := strings.Repeat("x", 3000)
	f.msgs["oc_1"] = []string{msg("om_1", t0.Add(time.Minute), big, ""), msg("om_2", t0.Add(2*time.Minute), big, ""), msg("om_3", t0.Add(3*time.Minute), big, "")}
	in := func(cur string) string { return input(`{"chats":["oc_1"]}`, cur, t0, t0.Add(time.Hour)) }

	maxBytes = 1 // smaller than any event
	var seen []string
	cur := ""
	for i := 0; i < 5 && len(seen) < 3; i++ {
		r := run(t, f, in(cur), t0.Add(time.Hour))
		if len(r.events) != 1 {
			t.Fatalf("run %d: %d events, want exactly the first one", i, len(r.events))
		}
		seen, cur = append(seen, ids(r.events)...), r.cursor
	}
	if want := []string{"feishu-om_1", "feishu-om_2", "feishu-om_3"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("runs emitted %v, want %v", seen, want)
	}

	maxBytes = 1 << 30
	each := len(run(t, f, in(""), t0.Add(time.Hour)).raw) / 3
	maxBytes = 2*each + each/2 // two events fit, the third waits
	r := run(t, f, in(""), t0.Add(time.Hour))
	if got := ids(r.events); !reflect.DeepEqual(got, []string{"feishu-om_1", "feishu-om_2"}) {
		t.Fatalf("budget run = %v", got)
	}
	if got := ids(run(t, f, in(r.cursor), t0.Add(time.Hour)).events); !reflect.DeepEqual(got, []string{"feishu-om_3"}) {
		t.Fatalf("next run = %v", got)
	}
}

// Mentions: an unnamed mention falls back to its id, one with neither is left out, and the text shows names.
func TestMentionsNeverEmpty(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{
		msg("om_1", t0.Add(time.Minute), "@_user_1 @_user_2 @_user_3 hi", `,"mentions":[{"key":"@_user_1","id":"ou_b","name":"Bob"},{"key":"@_user_2","id":"ou_c","name":" "},{"key":"@_user_3","id":"","name":""}]`)}
	r := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if got, want := r.events[0].Headers["Mentions"], []any{"Bob", "ou_c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mentions %v, want %v", got, want)
	}
	if got := r.events[0].Detail; !strings.HasPrefix(got, "@Bob ") {
		t.Errorf("detail %q", got)
	}
}

// Rich text is flattened to its text.
func TestPostMessageIsFlattened(t *testing.T) {
	f := twoChats()
	post := `{"message_id":"om_p","msg_type":"post","create_time":"` + fmt.Sprint(t0.Add(time.Minute).UnixMilli()) + `","sender":{"id":"ou_a","sender_type":"user"},` +
		`"body":{"content":"{\"title\":\"Plan\",\"content\":[[{\"tag\":\"text\",\"text\":\"line one \"},{\"tag\":\"at\",\"user_name\":\"Bob\"}],[{\"tag\":\"a\",\"text\":\"link\"}]]}"}}`
	f.msgs["oc_1"] = []string{post}
	r := run(t, f, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if got := r.events[0].Detail; got != "Plan\nline one @Bob\nlink" {
		t.Errorf("detail %q", got)
	}
}

// Errors: nothing is printed and the cursor does not move; the exit code says whether to retry or ask the owner.
func TestFailuresMapToExitCodes(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{msg("om_1", t0.Add(time.Minute), "one", "")}
	cases := []struct {
		name string
		mod  func(*fake)
		in   string
		want int
	}{
		{"chat list auth", func(f *fake) { f.chatsErr = &Error{Exit: ExitAuth, Msg: "missing scope"} }, `{}`, ExitAuth},
		{"chat list network", func(f *fake) { f.chatsErr = fmt.Errorf("connection reset") }, `{}`, ExitTemporary},
		{"messages temporary", func(f *fake) { f.msgErr = map[string]error{"oc_1": &Error{Exit: ExitTemporary, Msg: "timeout"}} }, `{}`, ExitTemporary},
		{"messages auth", func(f *fake) { f.msgErr = map[string]error{"oc_1": &Error{Exit: ExitAuth, Msg: "forbidden"}} }, `{}`, ExitAuth},
		{"bot not in the chat", func(*fake) {}, `{"chats":["oc_404"]}`, ExitAuth},
		{"bad chat id", func(*fake) {}, `{"chats":["not-a-chat"]}`, ExitAuth},
	}
	for _, c := range cases {
		g := *f
		c.mod(&g)
		r := run(t, &g, input(c.in, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
		if r.code != c.want || r.stderr == "" {
			t.Errorf("%s: exit %d (stderr %q), want %d", c.name, r.code, r.stderr, c.want)
		}
	}
	for _, bad := range []string{`not json`, input(`{}`, "{broken", t0, t0), `{"config":{},"window":{"to":"yesterday"}}`} {
		if r := run(t, f, bad, t0); r.code != ExitAuth {
			t.Errorf("%q: exit %d", bad, r.code)
		}
	}
	// A bad message (no id, unreadable time) fails the run instead of being skipped silently, so the cursor stays put.
	g := *f
	g.msgs = map[string][]string{"oc_1": {`{"message_id":"om_x","create_time":"nope"}`}}
	if r := run(t, &g, input(`{"chats":["oc_1"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour)); r.code != ExitTemporary {
		t.Errorf("bad message: exit %d", r.code)
	}
}

func TestRunStdinNeedsCredentials(t *testing.T) {
	newAPI := func(string) API { t.Fatal("must not build an API"); return nil }
	for _, in := range []string{`{"config":{}}`, `x`} {
		var out, errb bytes.Buffer
		if code := RunStdin(context.Background(), strings.NewReader(in), &out, &errb, newAPI, time.Now); code != ExitAuth {
			t.Errorf("%q: exit %d", in, code)
		}
	}
	var got string
	f := twoChats()
	var out, errb bytes.Buffer
	code := RunStdin(context.Background(), strings.NewReader(`{"config":{},"credentials_path":"/c"}`), &out, &errb,
		func(dir string) API { got = dir; return f }, func() time.Time { return t0 })
	if code != ExitOK || got != "/c" {
		t.Fatalf("exit %d, got %v, stderr %s", code, got, errb.String())
	}
}

// A direct mention of the bot itself, of a configured open_id (string or id object) or of a configured display name
// (case-insensitive) makes the message chat.mention; @all, other people and plain messages stay chat.message.
// The bot's open_id is read once per run, across chats.
func TestDirectMentionsBecomeChatMention(t *testing.T) {
	f := twoChats()
	f.bot = "ou_bot"
	mention := func(id, key, idJSON, name string) string {
		return msg(id, t0.Add(time.Minute), key+" please look", fmt.Sprintf(`,"mentions":[{"key":%q,"id":%s,"name":%q}]`, key, idJSON, name))
	}
	f.msgs["oc_1"] = []string{
		mention("om_bot", "@_user_1", `"ou_bot"`, "Helper"),
		mention("om_owner", "@_user_1", `{"open_id":"ou_owner","user_id":"u1"}`, "Owner"),
		mention("om_name", "@_user_1", `""`, "Helper-AGENT"),
		mention("om_all", "@_all", `"all"`, "所有人"),
		mention("om_other", "@_user_1", `"ou_carol"`, "Carol"),
		msg("om_plain", t0.Add(time.Minute), "no mention", ""),
	}
	f.msgs["oc_2"] = []string{mention("om_bot2", "@_user_1", `"ou_bot"`, "Helper")}
	r := run(t, f, input(`{"mention_ids":["ou_owner"],"mention_names":["helper-agent"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := map[string]string{"feishu-om_bot": "chat.mention", "feishu-om_owner": "chat.mention", "feishu-om_name": "chat.mention",
		"feishu-om_all": "chat.message", "feishu-om_other": "chat.message", "feishu-om_plain": "chat.message", "feishu-om_bot2": "chat.mention"}
	got := map[string]string{}
	for _, e := range r.events {
		got[e.ID] = e.Type
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("types %v, want %v", got, want)
	}
	if f.botCalls != 1 {
		t.Fatalf("the bot's open_id is read once per run, got %d calls", f.botCalls)
	}
}

// When the bot's open_id cannot be read, the run still reads every message: configured mentions still count, mentions
// of the bot are plain messages this time, and the cursor moves.
func TestBotOpenIDFailureDoesNotBlockThePull(t *testing.T) {
	f := twoChats()
	f.botErr = &Error{Exit: ExitTemporary, Msg: "rate limited"}
	f.msgs["oc_1"] = []string{
		msg("om_bot", t0.Add(time.Minute), "@_user_1 hi", `,"mentions":[{"key":"@_user_1","id":"ou_bot","name":"Helper"}]`),
		msg("om_owner", t0.Add(2*time.Minute), "@_user_1 hi", `,"mentions":[{"key":"@_user_1","id":"ou_owner","name":"Owner"}]`),
	}
	r := run(t, f, input(`{"mention_ids":["ou_owner"]}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if r.code != ExitOK || len(r.events) != 2 || r.cursor == "" {
		t.Fatalf("exit %d events %v stderr %s", r.code, ids(r.events), r.stderr)
	}
	if r.events[0].Type != "chat.message" || r.events[1].Type != "chat.mention" {
		t.Fatalf("types %s %s", r.events[0].Type, r.events[1].Type)
	}
	if !strings.Contains(r.stderr, "bot open_id unknown") {
		t.Fatalf("the degraded run says why: %q", r.stderr)
	}
}

// fakeCLI writes a lark-cli stand-in that records its arguments and environment and prints the given output.
func fakeCLI(t *testing.T, body string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "lark-cli")
	script := "#!/bin/sh\necho \"$@\" >> \"" + dir + "/args\"\nenv >> \"" + dir + "/env\"\n" + body
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

// The real Lark type: bot identity, own config directory, no leaking of the caller's app or token variables, parsed envelopes.
func TestLarkBuildsCommandsAndParsesEnvelope(t *testing.T) {
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "must-not-leak")
	t.Setenv("LARKSUITE_CLI_PROFILE", "alma")
	t.Setenv("LARK_CHANNEL", "1")
	t.Setenv("SOME_OTHER_TOOL_VAR", "x")
	bin, dir := fakeCLI(t, `case "$*" in
*+chat-list*) echo '{"ok":true,"data":{"chats":[{"chat_id":"oc_1","name":"Ops","chat_status":"normal"}],"has_more":false}}';;
*bot/v3/info*) echo '{"ok":true,"identity":"bot","data":{"activate_status":2,"app_name":"Helper","open_id":"ou_bot"}}';;
*) echo '{"ok":true,"data":{"items":[{"message_id":"om_1","create_time":"1764583205123","msg_type":"text"}],"has_more":true,"page_token":"tok2"}}';;
esac`)
	l := Lark{Bin: bin, ConfigDir: "/creds/feishu"}
	chats, err := l.Chats(context.Background())
	if err != nil || len(chats) != 1 || chats[0].Name != "Ops" {
		t.Fatalf("chats %v %v", chats, err)
	}
	p, err := l.Messages(context.Background(), "oc_1", t0, "tok1")
	if err != nil || len(p.Messages) != 1 || p.Next != "tok2" {
		t.Fatalf("page %+v %v", p, err)
	}
	if bot, err := l.BotOpenID(context.Background()); err != nil || bot != "ou_bot" {
		t.Fatalf("bot open_id %q %v", bot, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{"im +chat-list --as bot", "api GET /open-apis/bot/v3/info --as bot --format json", "api GET /open-apis/im/v1/messages --as bot --params", `"container_id":"oc_1"`, `"container_id_type":"chat"`,
		`"sort_type":"ByCreateTimeAsc"`, fmt.Sprintf(`"start_time":"%d"`, t0.Unix()), `"page_token":"tok1"`, "--format json"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args lack %q:\n%s", want, args)
		}
	}
	env, _ := os.ReadFile(filepath.Join(dir, "env"))
	if !strings.Contains(string(env), "LARKSUITE_CLI_CONFIG_DIR=/creds/feishu") {
		t.Error("the config directory is not set")
	}
	for _, bad := range []string{"must-not-leak", "LARKSUITE_CLI_PROFILE=alma", "LARK_CHANNEL", "SOME_OTHER_TOOL_VAR"} {
		if strings.Contains(string(env), bad) {
			t.Errorf("environment leaks %s", bad)
		}
	}
}

// The raw listing exactly as the platform returns it, through the real Lark type: millisecond time, parent/root/thread ids,
// sender without a name, JSON text in body.content. Nothing of it may be lost or turned into a minute-precision time.
func TestRealListingFormatEndToEnd(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 0, 50, 321e6, time.UTC)
	item := fmt.Sprintf(`{"message_id":"om_2","root_id":"om_1","parent_id":"om_1","thread_id":"omt_1","msg_type":"text","create_time":"%d","update_time":"%d",`+
		`"deleted":false,"updated":false,"chat_id":"oc_1","sender":{"id":"ou_a","id_type":"open_id","sender_type":"user","tenant_key":"t"},`+
		`"body":{"content":"{\"text\":\"@_user_1 ok\"}"},"mentions":[{"key":"@_user_1","id":"ou_b","id_type":"open_id","name":"Bob","tenant_key":"t"}]}`, at.UnixMilli(), at.UnixMilli())
	bin, _ := fakeCLI(t, `case "$*" in
*+chat-list*) echo '{"ok":true,"data":{"chats":[{"chat_id":"oc_1","name":"Ops","chat_status":"normal"}],"has_more":false}}';;
*bot/v3/info*) echo '{"ok":true,"identity":"bot","data":{"open_id":"ou_b"}}';;
*) echo '{"ok":true,"data":{"items":[`+item+`],"has_more":false}}';;
esac`)
	from := time.Date(2026, 12, 3, 10, 0, 35, 0, time.UTC)
	r := run(t, Lark{Bin: bin, ConfigDir: t.TempDir()}, input(`{}`, "", from, from.Add(time.Hour)), from.Add(time.Hour))
	if r.code != ExitOK || len(r.events) != 1 {
		t.Fatalf("exit %d %s events %v", r.code, r.stderr, ids(r.events))
	}
	e := r.events[0]
	if e.Type != "chat.mention" || e.OccurredAt != "2026-12-03T10:00:50.321Z" || e.Detail != "@Bob ok" || e.Headers["Thread-Id"] != "omt_1" || e.Headers["Parent-Id"] != "om_1" || e.Headers["Root-Id"] != "om_1" ||
		!reflect.DeepEqual(e.CorrelationKeys, []string{"feishu:msg:om_2", "feishu:msg:om_1", "feishu:thread:omt_1"}) {
		t.Errorf("event %+v", e)
	}
}

func TestLarkErrorClassification(t *testing.T) {
	cases := []struct {
		name, script string
		want         int
		contains     string
	}{
		{"missing scope", `echo '{"ok":false,"error":{"type":"authorization","subtype":"missing_scope","code":99991672,"message":"no scope","hint":"enable im:message in the console","console_url":"https://open.example/app"}}' >&2; exit 3`, ExitAuth, "https://open.example/app"},
		// lark-cli reports a rejected identity as type "authentication"; the owner has to act, so it is not retried.
		{"authentication", `echo '{"ok":false,"error":{"type":"authentication","subtype":"app_not_found","message":"app credentials are not valid"}}' >&2; exit 3`, ExitAuth, "credentials are not valid"},
		{"not configured", `echo 'not configured, run lark-cli config init' >&2; exit 1`, ExitAuth, "config init"},
		{"rate limit", `echo '{"ok":false,"error":{"type":"api_error","code":99991400,"message":"request trigger frequency limit"}}' >&2; exit 1`, ExitTemporary, "frequency"},
		{"unknown", `echo 'dial tcp: i/o timeout' >&2; exit 1`, ExitTemporary, "timeout"},
		{"warning before envelope", `echo 'warning: update available' >&2; echo '{"ok":false,"error":{"type":"authorization","message":"no scope"}}' >&2; exit 3`, ExitAuth, "no scope"},
		{"warning before pretty envelope", `printf 'warning: x\n{\n"ok": false,\n"error": {"type": "rate_limit", "message": "slow down"}\n}\n' >&2; exit 3`, ExitTemporary, "slow down"},
		{"not ok", `echo '{"ok":false}'`, ExitTemporary, "ok is not true"},
		{"garbage", `echo 'hello'`, ExitTemporary, "unexpected lark-cli output"},
	}
	for _, c := range cases {
		bin, _ := fakeCLI(t, c.script)
		_, err := Lark{Bin: bin, ConfigDir: t.TempDir()}.Chats(context.Background())
		var e *Error
		code := ExitTemporary
		if ee, ok := err.(*Error); ok {
			e, code = ee, ee.Exit
		}
		if err == nil || code != c.want || !strings.Contains(err.Error(), c.contains) {
			t.Errorf("%s: %v (exit %d, %v), want exit %d containing %q", c.name, err, code, e, c.want, c.contains)
		}
	}
	if _, err := (Lark{Bin: "/nonexistent/lark-cli", ConfigDir: t.TempDir()}).Chats(context.Background()); err == nil || err.(*Error).Exit != ExitAuth {
		t.Errorf("missing binary: %v", err)
	}
}

func TestLarkTimeoutIsTemporary(t *testing.T) {
	bin, _ := fakeCLI(t, `sleep 5`)
	start := time.Now()
	_, err := Lark{Bin: bin, ConfigDir: t.TempDir(), Timeout: 200 * time.Millisecond}.Chats(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Exit != ExitTemporary || !strings.Contains(e.Msg, "timed out") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("the call was not cut off")
	}
}

func TestChatListPaging(t *testing.T) {
	bin, dir := fakeCLI(t, `case "$*" in
*--page-token\ p2*) echo '{"ok":true,"data":{"chats":[{"chat_id":"oc_2"}],"has_more":false}}';;
*) echo '{"ok":true,"data":{"chats":[{"chat_id":"oc_1"}],"has_more":true,"page_token":"p2"}}';;
esac`)
	chats, err := Lark{Bin: bin, ConfigDir: t.TempDir()}.Chats(context.Background())
	if err != nil || len(chats) != 2 {
		t.Fatalf("%v %v", chats, err)
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); strings.Count(string(args), "+chat-list") != 2 {
		t.Fatalf("args %s", args)
	}
}

// Source targets (main document §9.2, Appendix D): every chat read is reported; a chat whose page the platform refuses
// with a reason is reported transient with that code while the others go on; quarantined chats are skipped unless the
// kernel asks for a probe.
func TestChatsAreReportedAsSourceTargets(t *testing.T) {
	f := twoChats()
	f.msgs["oc_1"] = []string{msg("om_1", t0.Add(time.Minute), "one", "")}
	f.msgs["oc_2"] = []string{msg("om_2", t0.Add(time.Minute), "two", "")}
	f.msgErr = map[string]error{"oc_1": &Error{Exit: ExitTemporary, Msg: "api_error: PAGE_NOT_READY", Code: "PAGE_NOT_READY"}}
	r := run(t, f, input(`{}`, "", t0, t0.Add(time.Hour)), t0.Add(time.Hour))
	if r.code != ExitOK {
		t.Fatalf("one unreadable chat must not fail the run: exit %d %s", r.code, r.stderr)
	}
	want := []target{{ID: "oc_1", Status: "transient", Code: "PAGE_NOT_READY"}, {ID: "oc_2", Status: "ok"}}
	if !reflect.DeepEqual(r.targets, want) || !reflect.DeepEqual(ids(r.events), []string{"feishu-om_2"}) {
		t.Fatalf("targets %+v events %v", r.targets, ids(r.events))
	}
	var cur map[string]stream
	if err := json.Unmarshal([]byte(r.cursor), &cur); err != nil || !cur["oc_1"].At.Equal(t0) {
		t.Errorf("the unreadable chat keeps its position: %s", r.cursor)
	}

	skip := func(probe string) string {
		return fmt.Sprintf(`{"source_id":"src_f","config":{},"cursor":"","window":{"from":%q,"to":%q},"credentials_path":"/c","skip_targets":["oc_1"],"probe_targets":[%s]}`,
			t0.Format(time.RFC3339), t0.Add(time.Hour).Format(time.RFC3339), probe)
	}
	f.msgErr = nil
	f.calls = nil
	if r := run(t, f, skip(""), t0.Add(time.Hour)); !reflect.DeepEqual(r.targets, []target{{ID: "oc_2", Status: "ok"}}) {
		t.Errorf("a quarantined chat is skipped: %+v", r.targets)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "oc_1") {
			t.Errorf("skipped chat was read: %v", f.calls)
		}
	}
	if r := run(t, f, skip(`"oc_1"`), t0.Add(time.Hour)); len(r.targets) != 2 || r.targets[0] != (target{ID: "oc_1", Status: "ok"}) {
		t.Errorf("a probed chat is read and reported: %+v", r.targets)
	}
}

func TestReasonCodeOfPlatformErrors(t *testing.T) {
	e := classify(`{"ok":false,"error":{"type":"api_error","message":"chat page PAGE_NOT_READY, retry later"}}`, "")
	if e.Exit != ExitTemporary || e.Code != "PAGE_NOT_READY" {
		t.Errorf("page error: %+v", e)
	}
	if e := classify(`{"ok":false,"error":{"type":"rate_limit","message":"too many requests"}}`, ""); e.Code != rateLimit {
		t.Errorf("rate limit: %+v", e)
	}
	if e := classify("", "connection reset"); e.Code != "" {
		t.Errorf("an error without an envelope has no code: %+v", e)
	}
}
