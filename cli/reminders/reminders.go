// Package reminders 是 apa 的提醒命令组（附录 B.1「提醒」）：列出今天页上本人还没看的提醒，替本人标已读与撤销。
// 只是内核 /v1/deliveries 的薄客户端：哪些能标、要不要理由、权限卡的组都由内核判定。
package reminders

import (
	"context"
	"flag"
	"io"
	"net/url"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

const usageText = "usage: apa reminder list | read <id> --reason R | unread <id> [--reason R]"

func init() { client.Register("reminder", usageText, reminder) }

func usage(why string) error { return domain.NewError(domain.CodeInvalidRequest, why, usageText) }

func reminder(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no reminder subcommand given")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		if len(rest) != 0 {
			return usage("list takes no arguments")
		}
		return call(c, "GET", "/deliveries/unread?class=reminder", nil)
	case "read", "unread":
		if len(rest) == 0 || rest[0] == "" || strings.HasPrefix(rest[0], "-") {
			return usage(sub + " needs a reminder id first")
		}
		fs := flag.NewFlagSet("reminder "+sub, flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		reason := fs.String("reason", "", "")
		if err := fs.Parse(rest[1:]); err != nil || fs.NArg() != 0 {
			return usage("invalid arguments for reminder " + sub)
		}
		return call(c, "POST", "/deliveries/"+url.PathEscape(rest[0])+"/"+sub, map[string]string{"reason": *reason})
	}
	return usage("unknown reminder subcommand " + sub)
}

func call(c *client.Ctx, method, path string, body any) error {
	var out any
	if err := c.Do(context.Background(), method, path, body, &out); err != nil {
		return err
	}
	return c.Print(out)
}
