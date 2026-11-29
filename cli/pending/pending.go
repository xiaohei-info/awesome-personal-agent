// Package pending 是 apa pending list | told（附录 B.1「等你处理」）：列出现在等本人处理的事与能否替办，记下已向本人提过哪些。
// 只是内核 /v1/pending 与 /v1/context/told 的薄客户端：哪些算等本人处理、能否替办、提醒节奏都由内核判定。
package pending

import (
	"context"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

const usageText = "usage: apa pending list | told <key>..."

func init() { client.Register("pending", usageText, run) }

func run(c *client.Ctx, args []string) error {
	var out any
	switch {
	case len(args) == 1 && args[0] == "list":
		if err := c.Do(context.Background(), "GET", "/pending", nil, &out); err != nil {
			return err
		}
	case len(args) > 1 && args[0] == "told":
		for _, k := range args[1:] {
			if k == "" || strings.HasPrefix(k, "-") {
				return domain.NewError(domain.CodeInvalidRequest, "told takes pending keys", usageText)
			}
		}
		if err := c.Do(context.Background(), "POST", "/context/told", map[string]any{"keys": args[1:]}, &out); err != nil {
			return err
		}
	default:
		return domain.NewError(domain.CodeInvalidRequest, "invalid arguments for pending", usageText)
	}
	return c.Print(out)
}
