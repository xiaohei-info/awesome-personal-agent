package items

import (
	"flag"
	"io"
	"net/url"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
)

const promoteUsage = "usage: apa item promote <id> [--deadline <RFC 3339|YYYY-MM-DD>] [--reason <r>]; " +
	"the kind becomes goal and everything else stays; to move it forward use apa flow start <id> --coordinator <executor> --until <criterion> [--cadence <schedule>]"

// promote is `apa item promote`: POST /items/{id}/promote changes the item's kind to goal (§6.3, §7.1). What moves a
// goal forward is a flow (apa flow start).
func promote(c *client.Ctx, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("an item id is required first", promoteUsage)
	}
	id := args[0]
	fs := flag.NewFlagSet("item promote", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	deadline := fs.String("deadline", "", "")
	reason := fs.String("reason", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments", promoteUsage)
	}
	body := map[string]any{}
	if *deadline != "" {
		t, err := parseDeadline(*deadline)
		if err != nil {
			return usage("--deadline must be an RFC 3339 time or YYYY-MM-DD", promoteUsage)
		}
		body["deadline"] = t
	}
	if *reason != "" {
		body["reason"] = *reason
	}
	var out map[string]any
	if err := c.Do(bg, "POST", "/items/"+url.PathEscape(id)+"/promote", body, &out); err != nil {
		return err
	}
	return c.Print(out)
}
