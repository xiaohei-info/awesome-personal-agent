package items

import (
	"flag"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
)

const promoteUsage = "usage: apa item promote <id> --watch <what to keep an eye on> [--until <end condition>] [--standing] " +
	"[--idle-limit <rounds without progress before asking, default 3, 0 never>] [--deadline <RFC 3339|YYYY-MM-DD>] " +
	"[--every <schedule: duration like 24h, 5-field cron, optionally CRON_TZ=…>] [--executor <executor id>] [--instruction <text>] [--reason <r>]; " +
	"--every also binds a follow-up schedule (instance of the goal pack); change it later with apa instance update/enable/disable"

// promote is `apa item promote`: POST /items/{id}/promote turns the item into a goal; with --every it then creates
// the goal's follow-up schedule (POST /instances, pack goal). The two writes are separate commands: if the second
// one fails, the goal stays promoted and the schedule can be added with `apa instance add goal`.
func promote(c *client.Ctx, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("an item id is required first", promoteUsage)
	}
	id := args[0]
	fs := flag.NewFlagSet("item promote", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	watch := fs.String("watch", "", "")
	until := fs.String("until", "", "")
	standing := fs.Bool("standing", false, "")
	idle := fs.String("idle-limit", "", "")
	deadline := fs.String("deadline", "", "")
	every := fs.String("every", "", "")
	executor := fs.String("executor", "", "")
	instruction := fs.String("instruction", "", "")
	reason := fs.String("reason", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments", promoteUsage)
	}
	if strings.TrimSpace(*watch) == "" {
		return usage("--watch is required", promoteUsage)
	}
	if *every == "" && (*executor != "" || *instruction != "") {
		return usage("--executor and --instruction belong to the follow-up schedule and need --every", promoteUsage)
	}
	spec := map[string]any{"watch": *watch}
	if *until != "" {
		spec["until"] = *until
	}
	if *standing {
		spec["standing"] = true
	}
	if *idle != "" {
		n, err := strconv.Atoi(*idle)
		if err != nil || n < 0 {
			return usage("--idle-limit must be a whole number, 0 or more", promoteUsage)
		}
		spec["idle_limit"] = n
	}
	body := map[string]any{"spec": spec}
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
	if *every == "" {
		return c.Print(out)
	}
	params := map[string]any{"goal": id, "schedule": *every}
	if *executor != "" {
		params["executor"] = *executor
	}
	if *instruction != "" {
		params["instruction"] = *instruction
	}
	var inst map[string]any
	if err := c.Do(bg, "POST", "/instances", map[string]any{"pack": "goal", "params": params}, &inst); err != nil {
		return err
	}
	out["schedule"] = inst
	return c.Print(out)
}
