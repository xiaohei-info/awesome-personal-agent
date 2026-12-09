// Package sources 是 apa 的来源命令组（附录 B.1「来源」）：list/show/add/enable/disable、webhook create|rotate|revoke、ingests、rejects、replay，
// 以及本机的 `apa source auth <id>`（设计 §4.2：启动附带拉取程序的认证模式，凭据写入来源自己的目录，内核不读）。
// 除 auth 外只是内核 /v1/sources 的薄客户端：授权、校验、可执行命令只 Web（退出码 20）都由内核判定。
package sources

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

const usageText = "usage: apa source list | show <id> | add --id ID [--name N] [--type pull|webhook|script] [--command C] [--schedule D] [--timeout S] [--source-type T] [--credentials-path P] [--dedupe-domain D] [--default-project P] [--config JSON] [--enabled=false] | " +
	"rename <id> <name> | enable <id> | disable <id> | webhook create|rotate|revoke <id> | ingests <id> | event <event-id> [--part body|original|headers|attachments|messages] | daily-queue [--source ID] [--state running|queued] [--after N] [--limit N] | propose <event-id> [--into ITEM | --related ITEM] | ignore <event-id> [--reason R] | remind <event-id> [--reason R] | attach <event-id> --to ITEM [--reason R] | results [--date YYYY-MM-DD] | rejects <id> [--after N] [--limit N] | replay <ingest-id> | backlog list [--source ID] [--sort score] | backlog rules|score [--source ID] | backlog rejudge [--source ID] [--limit N] | backlog restore --from T --to T [--source ID] [--dry-run] | auth <id>"

func init() { client.Register("source", usageText, source) }

func usage(why, next string) error { return domain.NewError(domain.CodeInvalidRequest, why, next) }

func source(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no source subcommand given", usageText)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		if len(rest) != 0 {
			return usage("list takes no arguments", usageText)
		}
		return call(c, "GET", "/sources", nil)
	case "show":
		id, err := oneID(rest, "show")
		if err != nil {
			return err
		}
		return call(c, "GET", "/sources/"+url.PathEscape(id), nil)
	case "add":
		body, err := addBody(rest)
		if err != nil {
			return err
		}
		return call(c, "POST", "/sources", body)
	case "rename":
		if len(rest) != 2 {
			return usage("rename needs <id> and <name>", usageText)
		}
		return call(c, "PATCH", "/sources/"+url.PathEscape(rest[0]), map[string]any{"name": rest[1]})
	case "enable", "disable":
		id, err := oneID(rest, sub)
		if err != nil {
			return err
		}
		return call(c, "PATCH", "/sources/"+url.PathEscape(id), map[string]any{"enabled": sub == "enable"})
	case "webhook":
		if len(rest) == 0 || (rest[0] != "create" && rest[0] != "rotate" && rest[0] != "revoke") {
			return usage("webhook needs create, rotate or revoke", usageText)
		}
		id, err := oneID(rest[1:], "webhook "+rest[0])
		if err != nil {
			return err
		}
		method := "POST"
		if rest[0] == "revoke" {
			method = "DELETE"
		}
		return call(c, method, "/sources/"+url.PathEscape(id)+"/webhook", nil)
	case "ingests":
		id, err := oneID(rest, "ingests")
		if err != nil {
			return err
		}
		return call(c, "GET", "/sources/"+url.PathEscape(id)+"/ingests", nil)
	case "event":
		path, err := eventPath(rest)
		if err != nil {
			return err
		}
		return readEvent(c, path)
	case "daily-queue":
		path, err := dailyQueuePath(rest)
		if err != nil {
			return err
		}
		return call(c, "GET", path, nil)
	case "propose":
		return proposeEvent(c, rest)
	case "ignore", "remind":
		return settleEvent(c, sub, rest)
	case "attach":
		return attachEvent(c, rest)
	case "results":
		fs := flag.NewFlagSet("source results", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		date := fs.String("date", "", "")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
			return usage("invalid arguments for source results", usageText)
		}
		path := "/source-results"
		if *date != "" {
			path += "?" + url.Values{"date": {*date}}.Encode()
		}
		return call(c, "GET", path, nil)
	case "rejects":
		path, err := rejectsPath(rest)
		if err != nil {
			return err
		}
		return call(c, "GET", path, nil)
	case "replay":
		id, err := oneID(rest, "replay")
		if err != nil {
			return err
		}
		return call(c, "POST", "/ingests/"+url.PathEscape(id)+"/replay", nil)
	case "backlog":
		return backlog(c, rest)
	case "auth":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			return usage("exactly one source id is required", usageText)
		}
		return auth(c, rest[0])
	}
	return usage("unknown source subcommand "+sub, usageText)
}

func call(c *client.Ctx, method, path string, body any) error {
	var out any
	if err := c.Do(context.Background(), method, path, body, &out); err != nil {
		return err
	}
	return c.Print(out)
}

func oneID(args []string, sub string) (string, error) {
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return "", usage(sub+" takes exactly one id", usageText)
	}
	return args[0], nil
}

// readEvent 输出一条来源事件。顶层已带正文或原文清单时，event 里的正文预览与清单副本不再重复输出。
func readEvent(c *client.Ctx, path string) error {
	var out map[string]any
	if err := c.Do(context.Background(), "GET", path, nil, &out); err != nil {
		return err
	}
	if ev, ok := out["event"].(map[string]any); ok {
		if _, ok := out["body"]; ok {
			delete(ev, "detail")
		}
		if _, ok := out["content"]; ok {
			delete(ev, "content")
		}
	}
	return c.Print(out)
}

// eventPath 解析 `event <事件 id> [--part 部分]`：读单条来源事件及其原文。范围（scope）与裁剪量（trimmed）在响应里，原样输出；
// token 读到的内容按来源的外发范围裁剪，运行凭据由内核拒绝（退出码 4）。部分名由内核校验。
func eventPath(args []string) (string, error) {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return "", usage("event takes an event id first", usageText)
	}
	fs := flag.NewFlagSet("source event", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	part := fs.String("part", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return "", usage("invalid arguments for source event", usageText)
	}
	path := "/source-events/" + url.PathEscape(args[0])
	if *part != "" {
		path += "?part=" + url.QueryEscape(*part)
	}
	return path, nil
}

// settleEvent 解析 `ignore|remind <事件 id> [--reason <理由>]`。Agent 不带理由时由内核拒绝。
func settleEvent(c *client.Ctx, sub string, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(sub+" takes an event id first", usageText)
	}
	fs := flag.NewFlagSet("source "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	reason := fs.String("reason", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments for source "+sub, usageText)
	}
	var body any
	if r := strings.TrimSpace(*reason); r != "" {
		body = map[string]string{"reason": r}
	}
	return call(c, "POST", "/source-events/"+url.PathEscape(args[0])+"/"+sub, body)
}

// proposeEvent 解析 `propose <事件 id> [--into <建议 id> | --related <事项 id>]`。
func proposeEvent(c *client.Ctx, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage("propose takes an event id first", usageText)
	}
	fs := flag.NewFlagSet("source propose", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	into := fs.String("into", "", "")
	related := fs.String("related", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments for source propose", usageText)
	}
	if strings.TrimSpace(*into) != "" && strings.TrimSpace(*related) != "" {
		return usage("source propose takes --into or --related, not both", usageText)
	}
	var body any
	switch {
	case strings.TrimSpace(*into) != "":
		body = map[string]string{"into": strings.TrimSpace(*into)}
	case strings.TrimSpace(*related) != "":
		body = map[string]string{"related": strings.TrimSpace(*related)}
	}
	return call(c, "POST", "/source-events/"+url.PathEscape(args[0])+"/propose", body)
}

// attachEvent 解析 `attach <事件 id> --to <事项 id> [--reason R]`。
func attachEvent(c *client.Ctx, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage("attach takes an event id first", usageText)
	}
	fs := flag.NewFlagSet("source attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	to := fs.String("to", "", "")
	reason := fs.String("reason", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || strings.TrimSpace(*to) == "" {
		return usage("attach needs <event-id> --to <item-id>", usageText)
	}
	body := map[string]string{"item": strings.TrimSpace(*to)}
	if strings.TrimSpace(*reason) != "" {
		body["reason"] = strings.TrimSpace(*reason)
	}
	return call(c, "POST", "/source-events/"+url.PathEscape(args[0])+"/attach", body)
}

// dailyQueuePath parses `daily-queue [--source ID] [--state running|queued] [--after N] [--limit N]`.
func dailyQueuePath(args []string) (string, error) {
	fs := flag.NewFlagSet("source daily-queue", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	q := url.Values{}
	for _, k := range []string{"source", "state", "after", "limit"} {
		fs.Func(k, "", func(v string) error { q.Set(k, v); return nil })
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return "", usage("invalid arguments for source daily-queue", usageText)
	}
	path := "/source-events/daily-queue"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path, nil
}

// rejectsPath 解析 `rejects <id> [--after N] [--limit N]`；分页取值由内核校验，next_after 原样给下一次的 --after。
func rejectsPath(args []string) (string, error) {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return "", usage("rejects takes an id first", usageText)
	}
	fs := flag.NewFlagSet("source rejects", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	q := url.Values{}
	for _, k := range []string{"after", "limit"} {
		fs.Func(k, "", func(v string) error { q.Set(k, v); return nil })
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return "", usage("invalid arguments for source rejects", usageText)
	}
	path := "/sources/" + url.PathEscape(args[0]) + "/rejects"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path, nil
}

// addBody 只带命令行上出现过的字段。带 --command 而没写 --type 视为自定义命令（script）：
// 内核对 delegate 返回 web_only（20）；附带的拉取程序要显式写 --type pull。
func addBody(args []string) (map[string]any, error) {
	fs := flag.NewFlagSet("source add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	body := map[string]any{}
	str := func(flagName, key string) {
		fs.Func(flagName, "", func(v string) error { body[key] = v; return nil })
	}
	str("id", "id")
	str("name", "name")
	str("type", "type")
	str("command", "command")
	str("schedule", "schedule")
	str("source-type", "source_type")
	str("credentials-path", "credentials_path")
	str("dedupe-domain", "dedupe_domain")
	str("default-project", "default_project")
	fs.Func("timeout", "", func(v string) error {
		n, err := strconv.Atoi(v)
		body["timeout"] = n
		return err
	})
	fs.Func("config", "", func(v string) error {
		if !json.Valid([]byte(v)) {
			return strconv.ErrSyntax
		}
		body["config"] = json.RawMessage(v)
		return nil
	})
	fs.Func("enabled", "", func(v string) error {
		b, err := strconv.ParseBool(v)
		body["enabled"] = b
		return err
	})
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return nil, usage("invalid arguments for source add", usageText)
	}
	if body["id"] == nil {
		return nil, usage("source add needs --id", usageText)
	}
	if body["type"] == nil && body["command"] != nil {
		body["type"] = string(domain.SourceScript)
	}
	return body, nil
}

// auth 经 API 读来源登记（CLI 不碰存储），在本机运行 `<命令> auth <credentials_path>`，凭据写在登记的路径里（§9.2）。
// 程序失败时退出码是 1，详情在它自己的输出里。
func auth(c *client.Ctx, id string) error {
	ctx := context.Background()
	var s domain.Source
	if err := c.Do(ctx, "GET", "/sources/"+url.PathEscape(id), nil, &s); err != nil {
		return err
	}
	argv := strings.Fields(s.Command)
	if s.Type != domain.SourcePull || len(argv) == 0 {
		return usage("source "+id+" is not a bundled pull program", "tool-adapted sources use the tool's own auth command; webhook sources use `apa source webhook`")
	}
	if s.CredentialsPath == "" {
		return usage("source "+id+" has no credentials_path", "register the source with a credentials_path, then run `apa source auth` again")
	}
	if err := os.MkdirAll(s.CredentialsPath, 0o700); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], "auth", s.CredentialsPath)...)
	cmd.Dir = s.CredentialsPath
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Env.Stdin, c.Env.Stdout, c.Env.Stderr
	return cmd.Run()
}

// backlog 是积压放开的入口（附录 B.1）：list 读积压（未判定与已到期），rules、score、rejudge 是第 1、2、4 步（只跑规则、影子打分、
// 放开重判；需本人原话，授权在内核）。
func backlog(c *client.Ctx, args []string) error {
	if len(args) == 0 || (args[0] != "list" && args[0] != "rules" && args[0] != "score" && args[0] != "rejudge" && args[0] != "restore") {
		return usage("backlog needs list, rules, score, rejudge or restore", usageText)
	}
	fs := flag.NewFlagSet("source backlog "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	src := fs.String("source", "", "")
	sortBy := fs.String("sort", "", "")
	limit := fs.Int("limit", 0, "")
	from := fs.String("from", "", "")
	to := fs.String("to", "", "")
	dry := fs.Bool("dry-run", false, "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || (*sortBy != "" && (args[0] != "list" || *sortBy != "score")) ||
		(*limit != 0 && args[0] != "rejudge") || *limit < 0 ||
		((*from != "" || *to != "" || *dry) && args[0] != "restore") || (args[0] == "restore" && (*from == "" || *to == "")) {
		return usage("invalid arguments for source backlog "+args[0], usageText)
	}
	if args[0] == "restore" { // 预览是只读的 GET，observer 即可；执行需要本人原话（授权在内核）
		if *dry {
			q := url.Values{"from": {*from}, "to": {*to}}
			if *src != "" {
				q.Set("source", *src)
			}
			return call(c, "GET", "/source-events/restorable?"+q.Encode(), nil)
		}
		body := map[string]any{"from": *from, "to": *to}
		if *src != "" {
			body["source"] = *src
		}
		return call(c, "POST", "/source-events/restore", body)
	}
	if args[0] != "list" {
		body := map[string]any{}
		if *src != "" {
			body["source"] = *src
		}
		if *limit > 0 {
			body["limit"] = *limit
		}
		return call(c, "POST", "/source-events/"+args[0], body)
	}
	// One read across every source, by the same disposition the health view counts: chat capture is not in GET /sources.
	q := url.Values{"limit": {"500"}}
	if *src != "" {
		q.Set("source", *src)
	}
	if *sortBy != "" {
		q.Set("sort", *sortBy)
	}
	out := []json.RawMessage{}
	for {
		var page struct {
			Events    []json.RawMessage `json:"events"`
			NextAfter int64             `json:"next_after"`
		}
		if err := c.Do(context.Background(), "GET", "/source-events/backlog?"+q.Encode(), nil, &page); err != nil {
			return err
		}
		out = append(out, page.Events...)
		if page.NextAfter == 0 {
			break
		}
		q.Set("after", strconv.FormatInt(page.NextAfter, 10))
	}
	return c.Print(map[string]any{"events": out, "total": len(out)})
}
