// Package context 实现 `apa context`（附录 B.1、设计 §7.6）。
// 薄客户端：增量、游标、注入渲染、目录到项目的映射都在内核（GET /v1/context）。
// 这里只把明确给出的 session、scope、project 与当前目录/主机名搬进请求，不猜；
// 另读当前目录所在检出的 AGENTS.md，把 origin 与文件 hash 报给内核判定项目规范要不要重复给（§12.5）。
package context

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

func init() {
	client.Register("context", contextUsage, run)
}

func usage(why, usageText string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, usageText)
}

const contextUsage = "usage: apa context [--session ID] [--scope project|cwd|item|all] [--item ID] [--project ID] [--path DIR] [--host H] [--instruction N] [--in-flight] [--format json|inject]"

func run(c *client.Ctx, args []string) error {
	fs := flag.NewFlagSet("context", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.String("session", "", "")
	scope := fs.String("scope", "", "")
	item := fs.String("item", "", "")
	project := fs.String("project", "", "")
	path := fs.String("path", "", "")
	host := fs.String("host", "", "")
	format := fs.String("format", "", "")
	instruction := fs.Int("instruction", 0, "")
	inFlight := fs.Bool("in-flight", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *instruction < 0 {
		return usage("invalid arguments for context", contextUsage)
	}
	switch *format {
	case "", "json", "inject":
	default:
		return usage("format must be json or inject", contextUsage)
	}

	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("scope", *scope)
	set("item", *item)
	set("format", *format)
	if *instruction > 0 {
		q.Set("instruction", strconv.Itoa(*instruction))
	}
	if *inFlight {
		q.Set("in_flight", "1")
	}
	// 项目：--project 优先；没有才用当前目录交给内核映射。事项作用域不需要项目。
	if *project != "" {
		q.Set("project", *project)
	} else if *scope != "item" {
		cwd := *path
		if cwd == "" {
			cwd, _ = os.Getwd() // 取不到就不带目录：内核按无项目作用域处理，不猜
		}
		if cwd != "" {
			h := *host
			if h == "" {
				h, _ = os.Hostname()
			}
			if h == "" {
				return usage("cannot determine this machine's host name; pass --host", contextUsage)
			}
			q.Set("path", cwd)
			q.Set("host", h)
		}
	}

	if *scope != "item" {
		dir := *path
		if dir == "" {
			dir, _ = os.Getwd()
		}
		reportAgentsMD(q, dir)
	}

	cc := c
	if *session != "" { // 子命令的 --session 与全局 --session 同义，在这里覆盖；内核用同一个头记游标
		cp := *c
		cp.Session = *session
		cc = &cp
	}

	if *format == "inject" || !c.Pretty {
		var raw []byte
		if err := cc.Do(context.Background(), "GET", "/context?"+q.Encode(), nil, &raw); err != nil {
			return err
		}
		if *format != "inject" {
			return c.PrintRaw(raw)
		}
		_, err := c.Env.Stdout.Write(raw)
		return err
	}
	var out any
	if err := cc.Do(context.Background(), "GET", "/context?"+q.Encode(), nil, &out); err != nil {
		return err
	}
	return c.Print(out)
}

// reportAgentsMD 读 dir 所在 git 检出根目录的 AGENTS.md：带上 origin 与 FileHash，文件不存在报 missing。
// 不在检出里、没有 origin 或读不了文件时什么都不带，内核按"不在检出里"给规范正文。
func reportAgentsMD(q url.Values, dir string) {
	if dir == "" {
		return
	}
	root, ok := checkoutRoot(dir)
	if !ok { // outside a checkout: no git process at all
		return
	}
	origin, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil || strings.TrimSpace(string(origin)) == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(root, agentsmd.FileName))
	switch {
	case errors.Is(err, os.ErrNotExist):
		q.Set("agents_md_missing", "1")
	case err != nil:
		return
	default:
		q.Set("agents_md_hash", agentsmd.FileHash(string(b)))
	}
	q.Set("agents_md_repo", strings.TrimSpace(string(origin)))
}

// checkoutRoot finds the root of the checkout dir is in: the nearest directory, dir or above, with a .git entry (a
// directory, or a file in a linked worktree or submodule), found without starting git. With GIT_DIR set, or when the
// path cannot be made absolute, git decides (git rev-parse --show-toplevel).
func checkoutRoot(dir string) (string, bool) {
	d, err := filepath.Abs(dir)
	if err != nil || os.Getenv("GIT_DIR") != "" {
		root, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
		return strings.TrimSpace(string(root)), err == nil
	}
	for {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, true
		}
		up := filepath.Dir(d)
		if up == d {
			return "", false
		}
		d = up
	}
}
