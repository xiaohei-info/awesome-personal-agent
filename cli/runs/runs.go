// Package runs 是 apa 的运行记录命令组（附录 B.1「可观测」，设计 §6.11、§13.6、§15.3）：run list、run show、
// run active（正在跑）、run trace（一次运行的轨迹）、run stop（中途停止）、run steer（给在跑的运行递话）、run reattach（重新接管外部运行）。
//
// 薄客户端：只调 GET /v1/runs、GET /v1/runs/{id}、GET /v1/runs/active、GET /v1/runs/{id}/trace、POST /v1/runs/{id}/stop、POST /v1/runs/{id}/steer 与 POST /v1/runs/{id}/reattach，
// 筛选、授权与字段裁剪（不含命令规格）全由内核完成；
// 这里不做业务判定，也不直接访问存储。
package runs

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

func init() { client.Register("run", usageHint, run) }

const usageHint = "usage: apa run list [--state <s>] [--category <c>] [--target <id>] [--agent <id>] [--executor <id>] [--limit <n>] | show <id> [--pretty] | active | trace <id> | stop <id> | steer <id> --text <t> [--reply-to <comment>] | reattach <id>"

func usage(why string) error { return domain.NewError(domain.CodeInvalidRequest, why, usageHint) }

func run(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no run subcommand given")
	}
	switch args[0] {
	case "list":
		return list(c, args[1:])
	case "show":
		return show(c, args[1:])
	case "active":
		if len(args) != 1 {
			return usage("apa run active takes no arguments")
		}
		var out json.RawMessage
		if err := c.Do(context.Background(), "GET", "/runs/active", nil, &out); err != nil {
			return err
		}
		return c.Print(out)
	case "steer":
		return steer(c, args[1:])
	case "trace", "stop", "reattach":
		if len(args) != 2 || strings.HasPrefix(args[1], "-") {
			return usage("apa run " + args[0] + " takes exactly one run id")
		}
		method, path := "GET", "/runs/"+url.PathEscape(args[1])+"/trace"
		var body any
		if args[0] == "stop" || args[0] == "reattach" {
			method, path, body = "POST", "/runs/"+url.PathEscape(args[1])+"/"+args[0], map[string]any{}
		}
		var out json.RawMessage
		if err := c.Do(context.Background(), method, path, body, &out); err != nil {
			return err
		}
		return c.Print(out)
	}
	return usage("unknown run subcommand " + args[0])
}

func list(c *client.Ctx, args []string) error {
	fs := flag.NewFlagSet("run list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	vals := map[string]*string{}
	for _, n := range []string{"state", "category", "target", "agent", "executor", "limit"} {
		vals[n] = fs.String(n, "", "")
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments")
	}
	q := url.Values{}
	fs.Visit(func(f *flag.Flag) { q.Set(f.Name, *vals[f.Name]) })
	path := "/runs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Runs []domain.Run `json:"runs"`
	}
	if err := c.Do(context.Background(), "GET", path, nil, &out); err != nil {
		return err
	}
	if !c.Pretty {
		return c.Print(out)
	}
	if len(out.Runs) == 0 {
		_, err := fmt.Fprintln(c.Env.Stdout, "no runs")
		return err
	}
	var b strings.Builder
	for _, r := range out.Runs {
		b.WriteString(line(r))
		b.WriteByte('\n')
	}
	_, err := fmt.Fprint(c.Env.Stdout, b.String())
	return err
}

func show(c *client.Ctx, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("a run id is required")
	}
	if len(args) != 1 {
		return usage("apa run show takes exactly one run id")
	}
	var r domain.Run
	if err := c.Do(context.Background(), "GET", "/runs/"+url.PathEscape(args[0]), nil, &r); err != nil {
		return err
	}
	if !c.Pretty {
		return c.Print(r)
	}
	_, err := fmt.Fprint(c.Env.Stdout, detail(r))
	return err
}

// line 是 list --pretty 的一行：id、类别（后台运行带 runner）、状态、目标。
func line(r domain.Run) string {
	cat := string(r.Category)
	if r.Runner != "" {
		cat += "/" + r.Runner
	}
	s := fmt.Sprintf("%s  %-9s %-10s %s", r.ID, r.State, cat, r.Target)
	if r.ExitCode != nil {
		s += fmt.Sprintf("  exit %d", *r.ExitCode)
	}
	return s
}

// detail 是 show --pretty：首行同 list，其后缩进列出执行者、授权依据和时间；缺失的字段不打印，不猜测。
func detail(r domain.Run) string {
	var b strings.Builder
	b.WriteString(line(r) + "\n")
	add := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "  %s: %s\n", k, v)
		}
	}
	add("harness", r.Harness)
	add("session", r.SessionID)
	add("access", r.Access)
	add("launch", r.Launch)
	if r.Basis != nil {
		basis := fmt.Sprintf("policy v%d", r.Basis.PolicyVersion)
		if r.Basis.RuleID != "" {
			basis += " rule " + r.Basis.RuleID
		}
		add("basis", basis)
	}
	if r.ChainDepth > 0 {
		add("depth", fmt.Sprint(r.ChainDepth))
	}
	add("timeout", map[bool]string{true: fmt.Sprintf("%ds", r.TimeoutSec)}[r.TimeoutSec > 0])
	if r.StartedAt != nil {
		add("started", r.StartedAt.Format(time.RFC3339))
	}
	if r.FinishedAt != nil {
		add("finished", r.FinishedAt.Format(time.RFC3339))
	}
	return b.String()
}

// steer 给在跑的运行递一段话：记成讨论里的一条发言，运行在跑时当场递，排队中的拉起后递；没送达时 delivered 为 false 并带类别码。
func steer(c *client.Ctx, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("apa run steer takes a run id first")
	}
	fs := flag.NewFlagSet("run steer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	text, reply := fs.String("text", "", ""), fs.String("reply-to", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || strings.TrimSpace(*text) == "" {
		return usage("apa run steer <id> needs --text")
	}
	body := map[string]string{"text": *text}
	if *reply != "" {
		body["reply_to"] = *reply
	}
	var out json.RawMessage
	if err := c.Do(context.Background(), "POST", "/runs/"+url.PathEscape(args[0])+"/steer", body, &out); err != nil {
		return err
	}
	return c.Print(out)
}
