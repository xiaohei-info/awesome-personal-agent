// Package projects 实现 `apa project list/show/create/update/repos/notify-session/automation propose`（附录 B.1、设计 §6.5、§12.1、§14.7）。
// 只是内核 /v1/projects 的薄客户端：授权、校验与事件都在内核。
// allowed_executors 没有成功路径：带上该字段时原样交给内核，由内核按调用者级别返回 20 或 4。
package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

func init() { client.Register("project", usageText, run) }

const usageText = "usage: apa project list [--cursor <c>] [--full] | show <id> | create --name N [--intro T] [--tag T]... [--status S] | " +
	"update <id> [--name N] [--intro T] [--tag T]... [--status S] | " +
	"repos add <id> --remote URL [--base BRANCH] | repos update <id> --remote URL --base BRANCH (\"\" for the default branch) | repos remove <id> --remote URL | " +
	"repos add|remove <id> --path DIR [--host H] | " +
	"notify-session <id> --set <session>|--clear | " +
	"automation propose <id> --file <path|-> --reason <text>"

func usage(why string) error { return domain.NewError(domain.CodeInvalidRequest, why, usageText) }

func run(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no project subcommand given")
	}
	sub, rest := args[0], args[1:]
	ctx := context.Background()
	switch sub {
	case "list":
		fs := newFlags()
		full := fs.Bool("full", false, "")
		cursor := fs.String("cursor", "", "")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
			return usage("list takes only --cursor and --full")
		}
		offset, err := strconv.Atoi(*cursor)
		if *cursor == "" {
			offset, err = 0, nil
		}
		if err != nil || offset < 0 {
			return usage("--cursor takes the next_cursor of the previous page")
		}
		return list(ctx, c, *full, offset)
	case "show":
		id, rest, err := splitID(rest)
		if err != nil || len(rest) != 0 {
			return usage("show takes exactly one project id")
		}
		// 逐级往下：这个项目的未结事项、在项目内检索、项目规范（没有时是项目材料）（§17.2）。
		var out map[string]any
		if err := c.Do(ctx, "GET", "/projects/"+url.PathEscape(id), nil, &out); err != nil {
			return err
		}
		last := "apa material list --project " + id
		if card, _ := out["card"].(map[string]any); card != nil {
			if g, _ := card["guideline"].(string); g != "" {
				last = "apa material show " + g
			}
		}
		out["next"] = []string{"apa item list --project " + id + " --phase open", "apa search <words> --project " + id, last}
		return c.Print(out)
	case "create":
		body, err := fields(rest, true)
		if err != nil {
			return err
		}
		return call(ctx, c, "POST", "/projects", body)
	case "update":
		id, rest, err := splitID(rest)
		if err != nil {
			return usage("update needs a project id first")
		}
		body, err := fields(rest, false)
		if err != nil {
			return err
		}
		return call(ctx, c, "PATCH", "/projects/"+url.PathEscape(id), body)
	case "repos":
		return repos(ctx, c, rest)
	case "notify-session":
		return notifySession(ctx, c, rest)
	case "automation":
		return automation(ctx, c, rest)
	}
	return usage("unknown project subcommand " + sub)
}

// listKeys 是项目清单默认每行留下的字段；仓库、执行者与采集设置用 project show 或 --full。
var listKeys = []string{"id", "name", "intro", "tags", "status", "system_role"}

// list 是项目清单：默认每行只留 listKeys、简介截到 60 字，从第 offset 个起放到一次读取的上限为止，写明总数；
// 放不下的给 next_cursor 与续页命令，口径与 item list 一致。--full 原样给完整的行。
func list(ctx context.Context, c *client.Ctx, full bool, offset int) error {
	var out map[string]any
	if err := c.Do(ctx, "GET", "/projects", nil, &out); err != nil {
		return err
	}
	next := []string{"apa project show <id>", "apa search <words> --type project"}
	if full {
		out["next"] = next
		return c.Print(out)
	}
	rows, _ := out["projects"].([]any)
	out["total"] = len(rows)
	rows = rows[min(offset, len(rows)):]
	for i, r := range rows {
		if p, ok := r.(map[string]any); ok {
			slim := map[string]any{}
			for _, k := range listKeys {
				if v, ok := p[k]; ok {
					slim[k] = v
				}
			}
			if intro, _ := slim["intro"].(string); len([]rune(intro)) > 60 {
				slim["intro"] = string([]rune(intro)[:60]) + "…"
			}
			rows[i] = slim
		}
	}
	out["projects"] = rows
	cards, _ := out["cards"].(map[string]any)
	client.Fit(out, "projects", kcontext.InjectBudget, func(kept int) {
		kc := map[string]any{}
		for _, r := range rows[:kept] {
			if p, ok := r.(map[string]any); ok {
				id, _ := p["id"].(string)
				kc[id] = cards[id]
			}
		}
		out["cards"] = kc
		out["next"] = next
		delete(out, "next_cursor")
		if kept < len(rows) {
			cur := strconv.Itoa(offset + kept)
			out["next_cursor"] = cur
			out["next"] = append([]string{"apa project list --cursor " + cur}, next...)
		}
	})
	return c.Print(out)
}

func call(ctx context.Context, c *client.Ctx, method, path string, body map[string]any) error {
	var out any
	var in any
	if body != nil {
		in = body
	}
	if err := c.Do(ctx, method, path, in, &out); err != nil {
		return err
	}
	return c.Print(out)
}

// splitID 取第一个位置参数作为项目 id（flag 包在首个非 flag 参数处停止，所以先摘出来）。
func splitID(args []string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || args[0] == "" {
		return "", nil, usage("missing project id")
	}
	return args[0], args[1:], nil
}

func newFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("project", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// fields 把命令行解析为请求体；只携带用户显式给出的字段，PATCH 因此是部分更新。
func fields(args []string, create bool) (map[string]any, error) {
	fs := newFlags()
	body := map[string]any{}
	str := func(name string) {
		fs.Func(name, "", func(v string) error { body[name] = v; return nil })
	}
	str("name")
	str("intro")
	str("status")
	fs.Func("tag", "", func(v string) error {
		tags, _ := body["tags"].([]string)
		body["tags"] = append(tags, v)
		return nil
	})
	fs.Func("allowed-executors", "", func(v string) error {
		ids := []string{}
		for _, id := range strings.Split(v, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
		body["allowed_executors"] = ids
		return nil
	})
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return nil, usage("invalid arguments for project")
	}
	if create && body["name"] == nil {
		return nil, usage("create needs --name")
	}
	if !create && len(body) == 0 {
		return nil, usage("update needs at least one field to change")
	}
	return body, nil
}

// repos：给了 --path 就是本机检出（worker 可写），否则是远程地址（需要 delegate）。谁能做由内核判定。
// --base is the repository's base branch for the project's flows (§6.5): optional with add, what update sets.
func repos(ctx context.Context, c *client.Ctx, args []string) error {
	if len(args) < 1 || (args[0] != "add" && args[0] != "update" && args[0] != "remove") {
		return usage("repos needs add, update or remove")
	}
	verb := args[0]
	id, rest, err := splitID(args[1:])
	if err != nil {
		return usage("repos " + verb + " needs a project id first")
	}
	fs := newFlags()
	remote := fs.String("remote", "", "")
	host := fs.String("host", "", "")
	path := fs.String("path", "", "")
	body := map[string]any{}
	fs.Func("base", "", func(v string) error { body["base"] = v; return nil })
	if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments for repos")
	}
	if _, base := body["base"]; verb == "update" && (!base || *remote == "" || *path != "") {
		return usage("repos update needs --remote and --base")
	} else if base && (verb == "remove" || *path != "") {
		return usage("--base goes with repos add --remote or repos update")
	}
	var op string
	switch {
	case *path != "":
		h := *host
		if h == "" {
			if h, err = os.Hostname(); err != nil {
				return usage("cannot determine this machine's host name; pass --host")
			}
		}
		body["host"], body["path"] = h, *path
		if *remote != "" {
			body["remote"] = *remote
		}
		op = map[string]string{"add": "set_checkout", "remove": "remove_checkout"}[verb]
	case *remote != "":
		body["remote"] = *remote
		op = map[string]string{"add": "add_remote", "update": "update_remote", "remove": "remove_remote"}[verb]
	default:
		return usage("repos needs --remote or --path")
	}
	body["op"] = op
	return call(ctx, c, "POST", "/projects/"+url.PathEscape(id)+"/repos", body)
}

// notifySession sets the conversation that gets the project's wake notices (§7.4), or clears it (the main conversation).
func notifySession(ctx context.Context, c *client.Ctx, args []string) error {
	id, rest, err := splitID(args)
	if err != nil {
		return usage("notify-session needs a project id first")
	}
	fs := newFlags()
	set := fs.String("set", "", "")
	clearIt := fs.Bool("clear", false, "")
	if err := fs.Parse(rest); err != nil || fs.NArg() != 0 || (*set == "") != *clearIt {
		return usage("notify-session needs exactly one of --set <session> and --clear")
	}
	return call(ctx, c, "PUT", "/projects/"+url.PathEscape(id)+"/notify-session", map[string]any{"session": *set})
}

// automation propose submits a draft of the project's whole automatic-progression settings (§6.5): the file is the JSON
// object of PUT /settings/projects/{id}/automation (autonomy, role_executor, small_change, release_train). It takes effect
// only when the owner confirms it on the project page; checks and authorization are in the kernel.
func automation(ctx context.Context, c *client.Ctx, args []string) error {
	if len(args) < 1 || args[0] != "propose" {
		return usage("automation needs propose")
	}
	id, rest, err := splitID(args[1:])
	if err != nil {
		return usage("automation propose needs a project id first")
	}
	fs := newFlags()
	file := fs.String("file", "", "")
	reason := fs.String("reason", "", "")
	if err := fs.Parse(rest); err != nil || fs.NArg() != 0 || *file == "" || strings.TrimSpace(*reason) == "" {
		return usage("automation propose needs --file and --reason")
	}
	var raw []byte
	if *file == "-" {
		raw, err = io.ReadAll(c.Env.Stdin)
	} else {
		raw, err = os.ReadFile(*file)
	}
	if err != nil {
		return usage("cannot read " + *file + ": give a readable file, or - for standard input")
	}
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body == nil {
		return usage("--file must hold one JSON object with autonomy and optional role_executor, small_change, release_train")
	}
	body["reason"] = *reason
	return call(ctx, c, "PUT", "/projects/"+url.PathEscape(id)+"/automation-draft", body)
}
