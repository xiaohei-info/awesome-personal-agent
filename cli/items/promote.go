package items

import (
	"flag"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
)

const promoteUsage = "usage: apa item promote <id> [--mode watch|drive] [--watch <what to keep an eye on>] [--until <end condition>] [--standing] " +
	"[--idle-limit <rounds without progress before asking, 0 never>] [--max-rounds <n, drive mode, default 10, 0 unlimited>] " +
	"[--cooldown <duration or seconds, drive mode, default 2m, min 15s>] [--cwd project_checkout|run_dir] " +
	"[--deadline <RFC 3339|YYYY-MM-DD>] [--every <schedule: duration like 24h, 5-field cron, optionally CRON_TZ=…>] " +
	"[--executor <executor id>] [--instruction <text>] [--start-now] [--reason <r>]; " +
	"watch mode requires --watch (and --every binds a schedule); drive mode requires --until, binds a goal instance without needing --every, and --start-now launches round 1 immediately"

// promote is `apa item promote`: POST /items/{id}/promote turns the item into a goal; in watch mode with --every,
// or always in drive mode, it then creates the goal's bound instance (POST /instances, pack goal), and with
// --start-now triggers POST /instances/{id}/run right away. Each write is a separate command so a later failure
// keeps earlier state intact.
func promote(c *client.Ctx, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("an item id is required first", promoteUsage)
	}
	id := args[0]
	fs := flag.NewFlagSet("item promote", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "watch", "")
	watch := fs.String("watch", "", "")
	until := fs.String("until", "", "")
	standing := fs.Bool("standing", false, "")
	idle := fs.String("idle-limit", "", "")
	maxRounds := fs.String("max-rounds", "", "")
	cooldown := fs.String("cooldown", "", "")
	cwd := fs.String("cwd", "", "")
	deadline := fs.String("deadline", "", "")
	every := fs.String("every", "", "")
	executor := fs.String("executor", "", "")
	instruction := fs.String("instruction", "", "")
	startNow := fs.Bool("start-now", false, "")
	reason := fs.String("reason", "", "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments", promoteUsage)
	}
	m := strings.TrimSpace(*mode)
	if m == "" {
		m = "watch"
	}
	if m != "watch" && m != "drive" {
		return usage("--mode must be watch or drive", promoteUsage)
	}
	spec := map[string]any{}
	if m == "drive" {
		spec["mode"] = "drive"
		if strings.TrimSpace(*until) == "" {
			return usage("--until is required in drive mode", promoteUsage)
		}
		spec["until"] = strings.TrimSpace(*until)
		if strings.TrimSpace(*watch) != "" {
			spec["watch"] = strings.TrimSpace(*watch)
		}
		drive := map[string]any{}
		if *maxRounds != "" {
			n, err := strconv.Atoi(*maxRounds)
			if err != nil || n < 0 {
				return usage("--max-rounds must be a whole number, 0 or more", promoteUsage)
			}
			drive["max_rounds"] = n
		}
		if *cooldown != "" {
			sec, err := parseCooldownSeconds(*cooldown)
			if err != nil || sec < 15 {
				return usage("--cooldown must be a duration or number of seconds of at least 15s", promoteUsage)
			}
			drive["cooldown_sec"] = sec
		}
		if *cwd != "" {
			if *cwd != "project_checkout" && *cwd != "run_dir" {
				return usage("--cwd must be project_checkout or run_dir", promoteUsage)
			}
			drive["cwd_mode"] = *cwd
		}
		if len(drive) > 0 {
			spec["drive"] = drive
		}
	} else {
		if *maxRounds != "" || *cooldown != "" || *cwd != "" {
			return usage("--max-rounds, --cooldown and --cwd only apply to --mode drive", promoteUsage)
		}
		if strings.TrimSpace(*watch) == "" {
			return usage("--watch is required", promoteUsage)
		}
		if *every == "" && (*executor != "" || *instruction != "" || *startNow) {
			return usage("--executor, --instruction and --start-now belong to the follow-up schedule and need --every", promoteUsage)
		}
		spec["watch"] = *watch
		if *until != "" {
			spec["until"] = *until
		}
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
	bind := m == "drive" || *every != ""
	if !bind {
		return c.Print(out)
	}
	params := map[string]any{"goal": id}
	if *every != "" {
		params["schedule"] = *every
	}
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
	if *startNow {
		if insID, _ := inst["id"].(string); insID != "" {
			var ran map[string]any
			if err := c.Do(bg, "POST", "/instances/"+url.PathEscape(insID)+"/run", map[string]any{}, &ran); err != nil {
				return err
			}
			out["started"] = true
		}
	}
	return c.Print(out)
}

func parseCooldownSeconds(s string) (int, error) {
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	return int(d / time.Second), nil
}
