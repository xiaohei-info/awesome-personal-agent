// Package client 是 apa CLI 的薄客户端骨干（设计 §4.2、§17.3、§17.4、§11.5）：
// 命令分发、凭据解析、HTTP 调用、JSON 输出与稳定退出码。不含业务逻辑，不访问存储。
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// EnvAgent is the only identity-related variable the CLI reads (§17.4): a static key name, not a credential.
// It selects <APA_HOME>/keys/<name>.json when the command line has no --as.
const EnvAgent = "APA_AGENT"

// refusedEnv are variables that once carried the address and token. They are not read any more; seeing one means a host
// still exports them, so the CLI stops before sending anything instead of quietly connecting with something else (§17.4).
var refusedEnv = []string{"APA_URL", "APA_TOKEN"}

const apiPrefix = "/v1"

// Env 注入进程环境，测试可替换。
type Env struct {
	Getenv   func(string) string
	UserHome string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	HTTP     *http.Client
}

// OSEnv 返回真实进程环境。
func OSEnv() Env {
	home, _ := os.UserHomeDir()
	return Env{Getenv: os.Getenv, UserHome: home, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		HTTP: &http.Client{Timeout: 60 * time.Second}}
}

// Command 是一条子命令；args 不含子命令名自身。
type Command func(c *Ctx, args []string) error

var (
	registry = map[string]Command{}
	helps    = map[string]string{}
)

// Register 登记顶层子命令与它的用法（-h / --help 由入口统一应答）。各命令组在自己的文件 init() 里调用，入口不改。重名是编程错误。
func Register(name, usage string, cmd Command) {
	if _, dup := registry[name]; dup {
		panic("client: duplicate command " + name)
	}
	registry[name], helps[name] = cmd, usage
}

// Ctx 是命令执行上下文。
type Ctx struct {
	Env    Env
	Pretty bool
	// Note 是全局 --evidence 的值：只作为说明或结果证据随 item add/transition 进请求体（委派完成须带证据），不参与任何权限判定（§14.3）。
	Note string
	// Notes are all the --evidence values in order: closing by evidence sends them as references (W29).
	Notes []string
	// Session is the global --session value, sent as X-APA-Session. It is the only source of the session header.
	Session string
	as      string       // global --as: key name under <APA_HOME>/keys
	creds   *Credentials // 懒解析
}

// Print 把值输出为 JSON（默认紧凑，--pretty 缩进）。
func (c *Ctx) Print(v any) error { return c.emit(c.Env.Stdout, v) }

func (c *Ctx) emit(w io.Writer, v any) error {
	var b []byte
	var err error
	if c.Pretty {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

// PrintRaw prints a JSON response body as the kernel sent it, compacted, without decoding it into Go values and encoding it
// again (read commands that pass the response through use it when --pretty is not given). The body is still checked:
// one that is not valid JSON is the same error as in Do; an empty body prints null.
func (c *Ctx) PrintRaw(data []byte) error {
	var b bytes.Buffer
	if len(bytes.TrimSpace(data)) == 0 {
		b.WriteString("null")
	} else if err := json.Compact(&b, data); err != nil {
		return errNotJSON
	}
	b.WriteByte('\n')
	_, err := c.Env.Stdout.Write(b.Bytes())
	return err
}

var errNotJSON = domain.NewError(domain.CodeInternal, "the kernel returned a response that is not valid JSON", "check that the saved address points at an APA kernel (`apa whoami`)")

// usage 构造用法错误（退出码 2）。
func usage(why, next string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, next)
}

// errUnreachable 是 CLI 侧独有的"内核不可达"（退出码 7），没有 HTTP 响应。
const codeUnreachable domain.Code = "unreachable"

func exitOf(err error) int {
	var de *domain.Error
	if errors.As(err, &de) {
		if de.Code == codeUnreachable {
			return domain.ExitUnreachable
		}
		return de.ExitCode()
	}
	return domain.ExitUnclassified
}

// ExitStatus 让命令在成功输出之后仍以非零退出码结束（如 agents check 的 10、11）；它不是错误体，Main 不向 stderr 写任何东西。
type ExitStatus int

func (e ExitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Main 运行 CLI 并返回退出码。成功输出到 stdout，错误体（code/why/next）输出到 stderr。
// Global --as and --session are taken only before the command name, so subcommand flags of the same name keep their meaning;
// --pretty and --evidence are accepted anywhere.
func Main(args []string, env Env) int {
	c := &Ctx{Env: env}
	err := refuseEnv(env)
	if err == nil {
		err = buildLock(env)
	}
	rest := make([]string, 0, len(args))
	lead := true
	for i := 0; i < len(args) && err == nil; i++ {
		a := args[i]
		if lead {
			if name, val, ok := globalFlag(args, &i); ok {
				switch {
				case val == nil:
					err = usage("--"+name+" needs a value", "usage: apa [--as <name>] [--session <id>] <command> ...")
				case name == "as":
					c.as = *val
				default:
					c.Session = *val
				}
				continue
			}
		}
		switch {
		case a == "--pretty":
			c.Pretty = true
		// 本人原话与授权单已取消（§14.3）：--grant 拿掉不发；--evidence 只留作说明/结果证据（Note），不发任何头。
		case a == "--evidence" && i+1 < len(args):
			i++
			c.Note = args[i]
			c.Notes = append(c.Notes, c.Note)
		case strings.HasPrefix(a, "--evidence="):
			c.Note = strings.TrimPrefix(a, "--evidence=")
			c.Notes = append(c.Notes, c.Note)
		case a == "--grant" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "--grant="):
		default:
			lead = false
			rest = append(rest, a)
		}
	}
	if err == nil {
		err = c.dispatch(rest)
	}
	if err == nil {
		return domain.ExitOK
	}
	var xs ExitStatus
	if errors.As(err, &xs) {
		return int(xs)
	}
	var de *domain.Error
	if !errors.As(err, &de) {
		// 本地错误（文件系统等）不带账本内容，但细节可能含路径；只给机制性说明。
		de = domain.NewError(domain.CodeInternal, "the command failed locally", "check the APA_HOME directory permissions and retry")
	}
	_ = c.emit(env.Stderr, de)
	return exitOf(de)
}

// globalFlag reads --as / --session (also --as=x) at args[*i]. ok is false for anything else; val is nil when the value is missing.
func globalFlag(args []string, i *int) (name string, val *string, ok bool) {
	for _, n := range []string{"as", "session"} {
		switch a := args[*i]; {
		case a == "--"+n:
			if *i+1 >= len(args) {
				return n, nil, true
			}
			*i++
			v := args[*i]
			return n, &v, true
		case strings.HasPrefix(a, "--"+n+"="):
			v := strings.TrimPrefix(a, "--"+n+"=")
			return n, &v, true
		}
	}
	return "", nil, false
}

// refuseEnv stops on APA_URL / APA_TOKEN before any command runs (exit 2, nothing sent).
func refuseEnv(env Env) error {
	for _, k := range refusedEnv {
		if env.Getenv(k) != "" {
			return usage(k+" is set in the environment; the CLI no longer reads the address or token from environment variables",
				"unset APA_URL and APA_TOKEN; save the key with `apa login --url <url> --token -` (or `apa login --as <name> ...`) and pick it with --as <name> or APA_AGENT")
		}
	}
	return nil
}

func (c *Ctx) dispatch(args []string) error {
	if len(args) == 0 {
		return usage("no command given", "run `apa guide`; available commands: "+strings.Join(commandNames(), ", "))
	}
	cmd, ok := registry[args[0]]
	if !ok {
		return usage("unknown command", "run `apa guide`; available commands: "+strings.Join(commandNames(), ", "))
	}
	if wantsHelp(args[1:]) { // 在任何命令代码之前应答：不读凭据、不连内核、不写任何东西
		_, err := fmt.Fprintln(c.Env.Stdout, helps[args[0]])
		return err
	}
	return cmd(c, args[1:])
}

func isHelp(a string) bool { return a == "-h" || a == "--help" }

// wantsHelp：出现单独的 -h / --help。紧跟在不带 "=" 的 --flag 之后的可能是它的值（如 --text -h），不算帮助，
// 免得一条写命令什么都没做却以 0 退出。
func wantsHelp(args []string) bool {
	for i, a := range args {
		if isHelp(a) && (i == 0 || !strings.HasPrefix(args[i-1], "--") || strings.Contains(args[i-1], "=")) {
			return true
		}
	}
	return false
}

func commandNames() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Raw 作为 Do 的 body 时原样发送（不做 JSON 编码），用于附件上传。
type Raw []byte

// Do 向内核发一次 JSON 请求（path 省略 /v1 前缀）。body 为 nil 则无请求体；
// out 为 nil 时丢弃响应；为 *[]byte 时原样返回响应体而不按 JSON 解码。非 2xx 按附录 B.3 还原为 *domain.Error。
func (c *Ctx) Do(ctx context.Context, method, path string, body, out any) error {
	return c.DoHeaders(ctx, nil, method, path, body, out)
}

// DoHeaders 同 Do，并附加请求头（如 If-Match、Idempotency-Key、X-APA-Evidence、X-APA-Grant）；hdr 不能覆盖认证头。
func (c *Ctx) DoHeaders(ctx context.Context, hdr map[string]string, method, path string, body, out any) error {
	cr, err := c.Credentials()
	if err != nil {
		return err
	}
	return c.doWith(ctx, cr, hdr, method, path, body, out)
}

func (c *Ctx) doWith(ctx context.Context, cr Credentials, hdr map[string]string, method, path string, body, out any) error {
	var rdr io.Reader
	raw, isRaw := body.(Raw)
	if isRaw {
		rdr = bytes.NewReader(raw)
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return usage("request body is not encodable as JSON", "check the command arguments")
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(cr.URL, "/")+apiPrefix+path, rdr)
	if err != nil {
		return usage("the saved kernel address is not a valid URL", "run `apa login --url <url> --token -` again with the kernel address, e.g. http://127.0.0.1:7777")
	}
	if err := urlLock(cr.URL); err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+cr.Token)
	req.Header.Set("Accept", "application/json")
	if isRaw {
		if req.Header.Get("Content-Type") == "" { // 调用方可经 hdr 指定媒体类型（如导入的 application/x-ndjson）
			req.Header.Set("Content-Type", "application/octet-stream")
		}
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Session != "" {
		req.Header.Set("X-APA-Session", c.Session)
	}
	if testBuild {
		req.Header.Set(headerBuild, "test")
	}
	resp, err := c.Env.HTTP.Do(req)
	if err != nil {
		return domain.NewError(codeUnreachable, "the APA kernel is not reachable", "check that `apa serve` is running and the saved address is correct (`apa whoami`), then retry later")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return domain.NewError(codeUnreachable, "the connection to the APA kernel broke while reading the response", "retry later")
	}
	if resp.StatusCode/100 != 2 {
		return decodeError(resp.StatusCode, data)
	}
	if raw, ok := out.(*[]byte); ok { // 纯文本响应（如 format=inject）原样交回
		*raw = data
		return nil
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errNotJSON
	}
	return nil
}

// decodeError 还原错误体。只信任 code/why/next/allowed/web_url 这些机制字段；
// 体不是合法错误体时（如代理页面）不回显原文，按 HTTP 状态归类。
func decodeError(status int, data []byte) error {
	var e domain.Error
	if json.Unmarshal(data, &e) == nil && e.Code != "" && e.Why != "" {
		if _, known := knownCodes[e.Code]; known {
			return &e
		}
		e.Code = domain.CodeFromHTTP(status) // 未登记的码按状态归类，退出码不被服务端任意指定
		return &e
	}
	code := domain.CodeFromHTTP(status)
	return domain.NewError(code, fmt.Sprintf("the kernel answered HTTP %d without a standard error body", status),
		"check that the saved address points at an APA kernel (`apa whoami`)")
}

var knownCodes = map[domain.Code]struct{}{
	domain.CodeInvalidRequest: {}, domain.CodeUnauthenticated: {}, domain.CodePermissionDenied: {},
	domain.CodeWebOnly: {}, domain.CodeReauthRequired: {}, domain.CodeTierClosed: {}, domain.CodeExecutorNotAllowed: {},
	domain.CodeNotFound: {}, domain.CodeConflict: {}, domain.CodeInternal: {},
}
