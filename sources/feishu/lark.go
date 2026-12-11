package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Lark is the API implemented with the official lark-cli. The bot (application) identity is always used:
// reading a group the bot is in needs no per-user OAuth. Credentials live only in ConfigDir (the source's
// credentials_path, exported as LARKSUITE_CLI_CONFIG_DIR); the child gets a fixed set of system variables only (passEnv), so app,
// token, profile and workspace variables of the surrounding environment are dropped, so the source never shares a profile with another tool.
type Lark struct {
	Bin       string // default "lark-cli"
	ConfigDir string
	Timeout   time.Duration // per call; default 60s
}

func (l Lark) bin() string {
	if l.Bin != "" {
		return l.Bin
	}
	return "lark-cli"
}

// passEnv is the environment lark-cli inherits: what it needs to run, reach the network and use the system keychain.
// Everything else (app ids, tokens, profile and workspace selectors of other tools) is not passed on.
var passEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "TMPDIR": true, "TZ": true, "TERM": true,
	"LANG": true, "LC_ALL": true, "HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true, "all_proxy": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_RUNTIME_DIR": true, "DBUS_SESSION_BUS_ADDRESS": true,
}

func (l Lark) env() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); passEnv[k] {
			env = append(env, kv)
		}
	}
	return append(env, "LARKSUITE_CLI_CONFIG_DIR="+l.ConfigDir, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1")
}

func (l Lark) run(ctx context.Context, rest ...string) ([]byte, error) {
	d := l.Timeout
	if d <= 0 {
		d = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.bin(), rest...)
	cmd.Env = l.env()
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), nil
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, &Error{Exit: ExitAuth, Msg: "lark-cli not found in PATH"}
	}
	if ctx.Err() != nil {
		return nil, &Error{Exit: ExitTemporary, Msg: fmt.Sprintf("lark-cli timed out after %s", d)}
	}
	return nil, classify(errb.String(), out.String())
}

// envelope is lark-cli's JSON output contract: success is {"ok":true,"data":…}, failure is
// {"ok":false,"error":{…}} on stderr. Success is judged by ok, never by a numeric code.
type envelope struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Type       string `json:"type"`
		Subtype    string `json:"subtype"`
		Code       int    `json:"code"`
		Message    string `json:"message"`
		Hint       string `json:"hint"`
		ConsoleURL string `json:"console_url"`
	} `json:"error"`
}

var (
	rateRe = regexp.MustCompile(`(?i)rate.?limit|too many requests|frequency|\b429\b|\b99991400\b`)
	authRe = regexp.MustCompile(`(?i)not configured|config init|not logged in|app ?secret|invalid app|permission|scope|unauthori[sz]ed|forbidden`)
)

// authTypes are lark-cli error types that mean "fix the setup", not "retry later".
var authTypes = map[string]bool{"authorization": true, "authentication": true, "permission": true, "auth": true, "config": true, "configuration": true, "validation": true}

// findEnvelope reads the JSON envelope out of a stream that may carry warning lines before it: the whole text first,
// then the text from each line that starts an object.
func findEnvelope(raw string) (envelope, bool) {
	raw = strings.TrimSpace(raw)
	var env envelope
	if json.Unmarshal([]byte(raw), &env) == nil {
		return env, true
	}
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		env = envelope{}
		if json.Unmarshal([]byte(strings.Join(lines[i:], "\n")), &env) == nil {
			return env, true
		}
	}
	return envelope{}, false
}

// classify maps a failed lark-cli run to the §9.2 exit codes: setup, authorization, scope and bot-capability
// problems → 2 (the owner has to act); rate limits, network and everything unknown → 1 (retry with backoff).
func classify(stderr, stdout string) *Error {
	for _, raw := range []string{stderr, stdout} {
		env, ok := findEnvelope(raw)
		if !ok || env.Error == nil {
			continue
		}
		e := env.Error
		msg := strings.TrimSpace(fmt.Sprintf("%s %s: %s", e.Type, e.Subtype, e.Message))
		if e.Hint != "" {
			msg += " (" + e.Hint + ")"
		}
		if e.ConsoleURL != "" {
			msg += " " + e.ConsoleURL
		}
		switch {
		case rateRe.MatchString(msg) || e.Type == "rate_limit":
			return &Error{Exit: ExitTemporary, Msg: msg, Code: rateLimit}
		case authTypes[e.Type] || e.Code == 99991672 || e.Code == 99991679 || e.Code == 232025 || authRe.MatchString(msg):
			return &Error{Exit: ExitAuth, Msg: msg}
		}
		return &Error{Exit: ExitTemporary, Msg: msg, Code: reasonCode(e.Subtype, e.Type, e.Message)}
	}
	msg := strings.TrimSpace(stderr + " " + stdout)
	if rateRe.MatchString(msg) {
		return &Error{Exit: ExitTemporary, Msg: msg, Code: rateLimit}
	}
	if authRe.MatchString(msg) {
		return &Error{Exit: ExitAuth, Msg: msg}
	}
	return &Error{Exit: ExitTemporary, Msg: msg}
}

// rateLimit is the Error code of a rate limit: it affects every chat, so the run fails and is retried.
const rateLimit = "rate_limit"

var upperCode = regexp.MustCompile(`\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+\b`)

// reasonCode is one word for why a call failed: an upper-case platform code in the message (PAGE_NOT_READY), else the
// error's subtype or type; only letters, digits, '_', '.' and '-' are kept.
func reasonCode(subtype, typ, message string) string {
	c := upperCode.FindString(message)
	if c == "" {
		c = subtype
	}
	if c == "" {
		c = typ
	}
	c = strings.Map(func(r rune) rune {
		if r == '_' || r == '.' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return -1
	}, c)
	if len(c) > 64 {
		c = c[:64]
	}
	return c
}

// data unwraps a success envelope.
func data(out []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, fmt.Errorf("unexpected lark-cli output: %w", err)
	}
	if !env.OK {
		return nil, errors.New("unexpected lark-cli output: ok is not true")
	}
	return env.Data, nil
}

// Chats lists the groups the bot is a member of (p2p chats are not visible to a bot).
func (l Lark) Chats(ctx context.Context) ([]Chat, error) {
	var all []Chat
	token := ""
	for page := 0; page < maxChatPages; page++ {
		args := []string{"im", "+chat-list", "--as", "bot", "--page-size", "100", "--format", "json"}
		if token != "" {
			args = append(args, "--page-token", token)
		}
		out, err := l.run(ctx, args...)
		if err != nil {
			return nil, err
		}
		d, err := data(out)
		if err != nil {
			return nil, err
		}
		var p struct {
			Chats     []Chat `json:"chats"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		if err := json.Unmarshal(d, &p); err != nil {
			return nil, fmt.Errorf("unexpected chat list: %w", err)
		}
		all = append(all, p.Chats...)
		if !p.HasMore || p.PageToken == "" {
			return all, nil
		}
		token = p.PageToken
	}
	return nil, fmt.Errorf("the bot is in more than %d chats", maxChatPages*100)
}

// Messages reads one page of a chat, oldest first, from start (whole seconds) with the raw platform call; the
// result is the platform's own listing: millisecond create_time, parent_id, root_id and thread_id as the platform sets them.
func (l Lark) Messages(ctx context.Context, chatID string, start time.Time, pageToken string) (Page, error) {
	params := map[string]any{"container_id_type": "chat", "container_id": chatID, "sort_type": "ByCreateTimeAsc",
		"page_size": 50, "start_time": strconv.FormatInt(start.Unix(), 10)}
	if pageToken != "" {
		params["page_token"] = pageToken
	}
	b, err := json.Marshal(params)
	if err != nil {
		return Page{}, err
	}
	out, err := l.run(ctx, "api", "GET", "/open-apis/im/v1/messages", "--as", "bot", "--params", string(b), "--format", "json")
	if err != nil {
		return Page{}, err
	}
	d, err := data(out)
	if err != nil {
		return Page{}, err
	}
	var p struct {
		Items     []json.RawMessage `json:"items"`
		HasMore   bool              `json:"has_more"`
		PageToken string            `json:"page_token"`
	}
	if err := json.Unmarshal(d, &p); err != nil {
		return Page{}, fmt.Errorf("unexpected message list: %w", err)
	}
	page := Page{Messages: p.Items}
	if p.HasMore {
		page.Next = p.PageToken
	}
	return page, nil
}

// BotOpenID reads the open_id of the bot (application) this source reads as (GET /open-apis/bot/v3/info).
func (l Lark) BotOpenID(ctx context.Context) (string, error) {
	out, err := l.run(ctx, "api", "GET", "/open-apis/bot/v3/info", "--as", "bot", "--format", "json")
	if err != nil {
		return "", err
	}
	d, err := data(out)
	if err != nil {
		return "", err
	}
	var bot struct {
		OpenID string `json:"open_id"`
	}
	if err := json.Unmarshal(d, &bot); err != nil {
		return "", fmt.Errorf("unexpected bot info: %w", err)
	}
	if bot.OpenID == "" {
		return "", errors.New("unexpected bot info: no open_id")
	}
	return bot.OpenID, nil
}

// Auth runs lark-cli's guided app setup (a QR code or link to open in the browser) against this source's own
// config directory, which is what `apa source auth <id>` calls. The app secret stays in lark-cli's store.
func Auth(ctx context.Context, l Lark, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := os.MkdirAll(l.ConfigDir, 0o700); err != nil {
		fmt.Fprintln(stderr, "feishu source:", err)
		return ExitAuth
	}
	cmd := exec.CommandContext(ctx, l.bin(), "config", "init", "--new")
	cmd.Env = l.env()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(stderr, "feishu source: auth failed:", err)
		return ExitAuth
	}
	return ExitOK
}
