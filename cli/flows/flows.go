// Package flows is apa's flow commands (Appendix B.1, design §7.3, W29): flow start|show|list|units|amend|obligations|
// report|validate-turn|turn-ended|permit|pause|resume|stop|budget|failover|roles and permit revoke. It only maps arguments onto the /v1/flows, /v1/turns and /v1/permits
// routes; every rule (the turn's executor 4, allowed executors 21, result contract 6) is the kernel's.
// validate-turn alone calls no route: it runs the kernel's pure offline check of a turn result (flow.ValidateOffline).
package flows

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

func init() {
	client.Register("flow", "usage: "+flowUsage, flowCmd)
	client.Register("permit", "usage: "+permitUsage, permitCmd)
}

var bg = context.Background()

const (
	flowUsage = "apa flow start <item> (--playbook <id> | --coordinator <executor> --until <criterion>) [--budget <key=value>]... [--autonomy <row>=owner]... [--subject <correlation key>]... [--cadence <schedule>] [--base <branch>|<repo>=<branch>]... " + roleUsage + " [--reason <r>]" +
		" | show <id> | list [--project <id>] [--phase <phase>] | units <flow> [--state <state>] [--repo <repo>] [--limit <n>] [--cursor <c>]" +
		" | amend <flow> --base-rev <n> [--ops <file or ->] [--abandon <unit>]... [--hold <unit>]... [--release <unit>]... [--add-dep <from>:<to>]... [--complexity <unit>=light|standard|heavy]... [--reason <r>]" +
		" | obligations <turn> | report <turn> --file <result file or -> [--plan <file>] [--plan-delta <file>] [--artifact <kind>=<file>]... [--artifact-rev <kind>=<revision>]... [--obligations <file>]" +
		" | validate-turn --context <validation context file> [--report <result file or ->] | turn-ended <turn>" +
		" | permit <flow> --effect <effect> --subject <correlation key> [--version <subject version>] | pause <id> [--reason <r>] | resume <id> [--reason <r>]" +
		" | stop <id> [--reason <r>] | budget <id> [--add-turns <n>] [--add-fixes <n>] [--add-fixes-per-unit <n>] | failover <id> [--turn <turn>] [--reason <r>]" +
		" | roles <id> " + roleUsage + " [--reason <r>] (an empty value removes a setting; <role>@light, @standard or @heavy: units of that complexity)"
	roleUsage   = "[--role <role>=<executor>[,<executor>...]]... [--model <role>=<model>]... [--thinking <role>=<level>]..."
	permitUsage = "apa permit revoke <id>"
)

func usage(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "usage: "+flowUsage)
}

type kv []string

func (k *kv) String() string     { return strings.Join(*k, ",") }
func (k *kv) Set(v string) error { *k = append(*k, v); return nil }

// given returns the flags set on the command line of a parsed fs.
func given(fs *flag.FlagSet) map[string]bool {
	m := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}

// parse takes the first positional argument as the id and the rest as flags.
func parse(name string, args []string, define func(*flag.FlagSet)) (string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if define != nil {
		define(fs)
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", usage("an id is required first for flow " + name)
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return "", usage("invalid arguments for flow " + name)
	}
	return args[0], nil
}

func flowCmd(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no flow subcommand given")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "start":
		return start(c, args)
	case "show":
		id, err := parse(sub, args, nil)
		if err != nil {
			return err
		}
		return get(c, "/flows/"+url.PathEscape(id))
	case "list":
		fs := flag.NewFlagSet("list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		project := fs.String("project", "", "")
		phase := fs.String("phase", "", "")
		if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
			return usage("invalid arguments for flow list")
		}
		q := url.Values{}
		if *project != "" {
			q.Set("project", *project)
		}
		if *phase != "" {
			q.Set("phase", *phase)
		}
		p := "/flows"
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return get(c, p)
	case "units":
		var state, repo, cursor string
		var limit int
		var fset *flag.FlagSet
		id, err := parse(sub, args, func(fs *flag.FlagSet) {
			fset = fs
			fs.StringVar(&state, "state", "", "")
			fs.StringVar(&repo, "repo", "", "")
			fs.StringVar(&cursor, "cursor", "", "")
			fs.IntVar(&limit, "limit", 0, "")
		})
		if err != nil {
			return err
		}
		q := url.Values{}
		for k, v := range map[string]string{"state": state, "repo": repo, "cursor": cursor} {
			if v != "" {
				q.Set(k, v)
			}
		}
		if given(fset)["limit"] {
			if limit < 1 {
				return usage("--limit must be 1 or more")
			}
			q.Set("limit", strconv.Itoa(limit))
		}
		p := "/flows/" + url.PathEscape(id) + "/plan"
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return get(c, p)
	case "amend":
		return amend(c, args)
	case "obligations":
		id, err := parse(sub, args, nil)
		if err != nil {
			return err
		}
		return get(c, "/turns/"+url.PathEscape(id)+"/obligations")
	case "report":
		return report(c, args)
	case "validate-turn":
		return validateTurn(c, args)
	case "turn-ended":
		id, err := parse(sub, args, nil)
		if err != nil {
			return err
		}
		return post(c, "/turns/"+url.PathEscape(id)+"/ended", map[string]any{})
	case "permit":
		var effect, subject, version string
		id, err := parse(sub, args, func(fs *flag.FlagSet) {
			fs.StringVar(&effect, "effect", "", "")
			fs.StringVar(&subject, "subject", "", "")
			fs.StringVar(&version, "version", "", "")
		})
		if err != nil {
			return err
		}
		if effect == "" || subject == "" {
			return usage("--effect and --subject are required")
		}
		body := map[string]any{"effect": effect, "subject": subject}
		if version != "" {
			body["version"] = version
		}
		return post(c, "/flows/"+url.PathEscape(id)+"/permits", body)
	case "pause", "resume", "stop":
		var reason string
		id, err := parse(sub, args, func(fs *flag.FlagSet) { fs.StringVar(&reason, "reason", "", "") })
		if err != nil {
			return err
		}
		body := map[string]any{}
		if reason != "" {
			body["reason"] = reason
		}
		return post(c, "/flows/"+url.PathEscape(id)+"/"+sub, body)
	case "failover":
		var turn, reason string
		id, err := parse(sub, args, func(fs *flag.FlagSet) {
			fs.StringVar(&turn, "turn", "", "")
			fs.StringVar(&reason, "reason", "", "")
		})
		if err != nil {
			return err
		}
		body := map[string]any{}
		if turn != "" {
			body["turn"] = turn
		}
		if reason != "" {
			body["reason"] = reason
		}
		return post(c, "/flows/"+url.PathEscape(id)+"/failover", body)
	case "roles":
		var set roleFlags
		var reason string
		id, err := parse(sub, args, func(fs *flag.FlagSet) {
			set.define(fs)
			fs.StringVar(&reason, "reason", "", "")
		})
		if err != nil {
			return err
		}
		body := map[string]any{}
		if err := set.into(body, true); err != nil {
			return err
		}
		if len(body) == 0 {
			return usage("give --role, --model or --thinking")
		}
		if reason != "" {
			body["reason"] = reason
		}
		return post(c, "/flows/"+url.PathEscape(id)+"/roles", body)
	case "budget":
		adds := map[string]*int{"add_turns": new(int), "add_fixes": new(int), "add_fixes_per_unit": new(int)}
		var fset *flag.FlagSet
		id, err := parse(sub, args, func(fs *flag.FlagSet) {
			fset = fs
			for k, p := range adds {
				fs.IntVar(p, strings.ReplaceAll(k, "_", "-"), 0, "")
			}
		})
		if err != nil {
			return err
		}
		body, set := map[string]any{}, given(fset)
		for k, p := range adds {
			name := strings.ReplaceAll(k, "_", "-")
			if !set[name] {
				continue
			}
			if *p < 1 {
				return usage("--" + name + " must be 1 or more")
			}
			body[k] = *p
		}
		if len(body) == 0 {
			return usage("give --add-turns, --add-fixes or --add-fixes-per-unit")
		}
		return post(c, "/flows/"+url.PathEscape(id)+"/budget", body)
	}
	return usage("unknown flow subcommand " + sub)
}

func start(c *client.Ctx, args []string) error {
	var coordinator, playbook, until, cadence, reason string
	var budgets, rows, subjects, bases kv
	var roles roleFlags
	item, err := parse("start", args, func(fs *flag.FlagSet) {
		fs.StringVar(&coordinator, "coordinator", "", "")
		fs.StringVar(&playbook, "playbook", "", "")
		fs.StringVar(&until, "until", "", "")
		fs.StringVar(&cadence, "cadence", "", "")
		fs.Var(&bases, "base", "")
		fs.StringVar(&reason, "reason", "", "")
		fs.Var(&budgets, "budget", "")
		fs.Var(&rows, "autonomy", "")
		fs.Var(&subjects, "subject", "")
		roles.define(fs)
	})
	if err != nil {
		return err
	}
	body := map[string]any{"item": item}
	for k, v := range map[string]string{"coordinator": coordinator, "playbook": playbook, "until": until, "cadence": cadence, "reason": reason} {
		if v != "" {
			body[k] = v
		}
	}
	if len(bases) == 1 && !strings.Contains(bases[0], "=") {
		body["base"] = bases[0]
	} else if len(bases) > 0 {
		m := map[string]string{}
		for _, p := range bases {
			repo, branch, ok := strings.Cut(p, "=")
			if _, dup := m[repo]; !ok || repo == "" || dup {
				return usage("--base takes one <branch>, or <repo>=<branch> once per repository (got " + strconv.Quote(p) + ")")
			}
			m[repo] = branch
		}
		body["bases"] = m
	}
	if len(budgets) > 0 {
		b := map[string]any{}
		for _, p := range budgets {
			k, v, ok := strings.Cut(p, "=")
			if !ok {
				return usage("--budget takes key=value")
			}
			if k == "deadline" {
				t, err := time.Parse(time.RFC3339, v)
				if err != nil {
					return usage("--budget deadline must be an RFC 3339 time")
				}
				b[k] = t
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return usage("--budget " + k + " must be a whole number")
			}
			b[k] = n
		}
		body["budget"] = b
	}
	if len(rows) > 0 {
		m := map[string]string{}
		for _, p := range rows {
			k, v, ok := strings.Cut(p, "=")
			if !ok {
				return usage("--autonomy takes row=owner")
			}
			m[k] = v
		}
		body["autonomy"] = m
	}
	if len(subjects) > 0 {
		body["subjects"] = []string(subjects)
	}
	if err := roles.into(body, false); err != nil {
		return err
	}
	return post(c, "/flows", body)
}

// roleFlags are the role settings of flow start and flow roles: --role, --model and --thinking, each <role>=<value>.
type roleFlags struct{ roles, models, thinking kv }

func (f *roleFlags) define(fs *flag.FlagSet) {
	fs.Var(&f.roles, "role", "")
	fs.Var(&f.models, "model", "")
	fs.Var(&f.thinking, "thinking", "")
}

// into adds role_executor and role_override to body; remove allows an empty value, which removes the setting.
func (f *roleFlags) into(body map[string]any, remove bool) error {
	split := func(name, form, p string) (role, value string, err error) {
		role, value, ok := strings.Cut(p, "=")
		if role, value = strings.TrimSpace(role), strings.TrimSpace(value); !ok || role == "" || value == "" && !remove {
			return "", "", usage("--" + name + " takes <role>=" + form + ", both non-empty (got " + strconv.Quote(p) + ")")
		}
		return role, value, nil
	}
	pools := map[string][]string{}
	for _, p := range f.roles {
		role, raw, err := split("role", "<executor>[,<executor>...]", p)
		if err != nil {
			return err
		}
		for _, part := range strings.Split(raw, ",") {
			executor := strings.TrimSpace(part)
			if executor == "" && (raw != "" || len(pools[role]) > 0) {
				return usage("--role " + role + " has an empty executor (got " + strconv.Quote(p) + ")")
			}
			if slices.Contains(pools[role], executor) {
				return usage("--role " + role + " lists executor " + executor + " twice")
			}
			pools[role] = append(pools[role], executor)
		}
	}
	if len(pools) > 0 {
		m := map[string]any{}
		for role, pool := range pools {
			if len(pool) == 1 {
				m[role] = pool[0]
			} else {
				m[role] = pool
			}
		}
		body["role_executor"] = m
	}
	overrides := map[string]map[string]string{}
	for _, o := range []struct {
		name string
		vals kv
	}{{"model", f.models}, {"thinking", f.thinking}} {
		for _, p := range o.vals {
			role, v, err := split(o.name, "<"+o.name+">", p)
			if err != nil {
				return err
			}
			if overrides[role] == nil {
				overrides[role] = map[string]string{}
			}
			if _, dup := overrides[role][o.name]; dup {
				return usage("--" + o.name + " is given twice for " + role)
			}
			overrides[role][o.name] = v
		}
	}
	if len(overrides) > 0 {
		body["role_override"] = overrides
	}
	return nil
}

// opList collects plan revision ops from several flags in the order they are given.
type opList struct {
	ops  *[]map[string]any
	make func(string) (map[string]any, error)
}

func (o opList) String() string { return "" }
func (o opList) Set(v string) error {
	op, err := o.make(strings.TrimSpace(v))
	if err == nil {
		*o.ops = append(*o.ops, op)
	}
	return err
}

// amend builds a flow.amend batch: the ops of --ops first, then the shortcut flags in the order given.
func amend(c *client.Ctx, args []string) error {
	var file, reason string
	baseRev := -1
	var ops []map[string]any
	unitOp := func(op string, extra map[string]any) func(string) (map[string]any, error) {
		return func(u string) (map[string]any, error) {
			if u == "" {
				return nil, usage("--" + op + " takes a unit id")
			}
			m := map[string]any{"unit": u}
			for k, v := range extra {
				m[k] = v
			}
			return m, nil
		}
	}
	id, err := parse("amend", args, func(fs *flag.FlagSet) {
		fs.IntVar(&baseRev, "base-rev", -1, "")
		fs.StringVar(&file, "ops", "", "")
		fs.StringVar(&reason, "reason", "", "")
		fs.Var(opList{&ops, unitOp("abandon", map[string]any{"op": "abandon_unit"})}, "abandon", "")
		fs.Var(opList{&ops, unitOp("hold", map[string]any{"op": "hold_unit", "held": true})}, "hold", "")
		fs.Var(opList{&ops, unitOp("release", map[string]any{"op": "hold_unit", "held": false})}, "release", "")
		fs.Var(opList{&ops, func(v string) (map[string]any, error) {
			from, to, ok := strings.Cut(v, ":")
			if from, to = strings.TrimSpace(from), strings.TrimSpace(to); !ok || from == "" || to == "" {
				return nil, usage("--add-dep takes <from>:<to> (to comes to depend on from)")
			}
			return map[string]any{"op": "add_dep", "from": from, "to": to}, nil
		}}, "add-dep", "")
		fs.Var(opList{&ops, func(v string) (map[string]any, error) {
			unit, level, ok := strings.Cut(v, "=")
			if unit = strings.TrimSpace(unit); !ok || unit == "" {
				return nil, usage("--complexity takes <unit>=light|standard|heavy (empty: none)")
			}
			return map[string]any{"op": "set_complexity", "unit": unit, "complexity": strings.TrimSpace(level)}, nil
		}}, "complexity", "")
	})
	if err != nil {
		return err
	}
	if baseRev < 0 {
		return usage("--base-rev is required (the plan revision read with apa flow units)")
	}
	if file != "" {
		var fileOps []map[string]any
		if err := readJSON(c, file, &fileOps); err != nil {
			return usage("--ops must be a JSON array of ops: " + err.Error())
		}
		ops = append(fileOps, ops...)
	}
	if len(ops) == 0 {
		return usage("give --ops or at least one of --abandon, --hold, --release, --add-dep, --complexity")
	}
	body := map[string]any{"base_rev": baseRev, "ops": ops}
	if reason != "" {
		body["reason"] = reason
	}
	return post(c, "/flows/"+url.PathEscape(id)+"/amend", body)
}

// readJSON decodes a JSON file (- reads standard input) into v.
func readJSON(c *client.Ctx, file string, v any) error {
	data, err := readFile(c, file)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func readFile(c *client.Ctx, file string) ([]byte, error) {
	if file == "-" {
		return io.ReadAll(c.Env.Stdin)
	}
	return os.ReadFile(file)
}

// report writes a turn result: --file, with the attachments the other flags give merged in (each only where the result
// file does not carry the same field).
func report(c *client.Ctx, args []string) error {
	var file, planFile, deltaFile, obligationsFile string
	var artifacts, revisions kv
	id, err := parse("report", args, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "file", "", "")
		fs.StringVar(&planFile, "plan", "", "")
		fs.StringVar(&deltaFile, "plan-delta", "", "")
		fs.StringVar(&obligationsFile, "obligations", "", "")
		fs.Var(&artifacts, "artifact", "")
		fs.Var(&revisions, "artifact-rev", "")
	})
	if err != nil {
		return err
	}
	if file == "" {
		return usage("--file is required (a JSON turn result; - reads standard input)")
	}
	files := []string{file, planFile, deltaFile, obligationsFile}
	for _, a := range artifacts {
		_, f, _ := strings.Cut(a, "=")
		files = append(files, f)
	}
	stdin := 0
	for _, f := range files {
		if f == "-" {
			stdin++
		}
	}
	if stdin > 1 {
		return usage("only one of the files can be - (standard input)")
	}
	data, err := readFile(c, file)
	if err != nil {
		return usage("cannot read the result: " + err.Error())
	}
	var res map[string]any
	if err := json.Unmarshal(data, &res); err != nil || res == nil {
		return usage("the result must be one JSON object")
	}
	set := func(field, flagName string, v any) error {
		if _, ok := res[field]; ok {
			return usage("the result file already has " + field + "; drop it or --" + flagName)
		}
		res[field] = v
		return nil
	}
	for _, a := range []struct{ field, flag, file string }{{"plan", "plan", planFile}, {"plan_delta", "plan-delta", deltaFile}, {"obligations", "obligations", obligationsFile}} {
		if a.file == "" {
			continue
		}
		var v any
		if err := readJSON(c, a.file, &v); err != nil {
			return usage("--" + a.flag + " must be a JSON file: " + err.Error())
		}
		if err := set(a.field, a.flag, v); err != nil {
			return err
		}
	}
	var arts []map[string]any
	for _, a := range artifacts {
		kind, f, ok := strings.Cut(a, "=")
		if !ok || kind == "" || f == "" {
			return usage("--artifact takes <kind>=<file>")
		}
		data, err := readFile(c, f)
		if err != nil {
			return usage("cannot read the artifact " + kind + ": " + err.Error())
		}
		arts = append(arts, map[string]any{"kind": kind, "content": string(data)})
	}
	for _, a := range revisions {
		kind, rev, ok := strings.Cut(a, "=")
		if !ok || kind == "" || rev == "" {
			return usage("--artifact-rev takes <kind>=<revision>")
		}
		arts = append(arts, map[string]any{"kind": kind, "revision": rev})
	}
	if len(arts) > 0 {
		if err := set("artifacts", "artifact", arts); err != nil {
			return err
		}
	}
	return post(c, "/turns/"+url.PathEscape(id)+"/result", res)
}

// validateTurn checks a turn result against a cross-host turn's validation context (materials/validation-context.json)
// with the kernel's own checks (flow.ValidateOffline), offline: no request, no key and no configuration are used. It
// prints {"valid", "errors"} with every problem found and exits 1 when there is one.
func validateTurn(c *client.Ctx, args []string) error {
	fs := flag.NewFlagSet("validate-turn", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ctxFile := fs.String("context", "", "")
	reportFile := fs.String("report", "-", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *ctxFile == "" {
		return usage("flow validate-turn needs --context <validation-context.json> (and --report <result file>, or the result on standard input)")
	}
	if *ctxFile == "-" && *reportFile == "-" {
		return usage("only one of --context and --report can be - (standard input)")
	}
	var vc flow.OfflineValidationContext
	if err := readJSON(c, *ctxFile, &vc); err != nil {
		return usage("--context must be a validation context JSON file: " + err.Error())
	}
	raw, err := readFile(c, *reportFile)
	if err != nil {
		return usage("cannot read the result: " + err.Error())
	}
	errs := flow.ValidateOffline(vc, raw)
	if err := c.Print(map[string]any{"valid": len(errs) == 0, "errors": append([]string{}, errs...)}); err != nil {
		return err
	}
	if len(errs) > 0 {
		return client.ExitStatus(1)
	}
	return nil
}

func permitCmd(c *client.Ctx, args []string) error {
	if len(args) < 1 || args[0] != "revoke" {
		return domain.NewError(domain.CodeInvalidRequest, "unknown permit subcommand", "usage: "+permitUsage)
	}
	if len(args) != 2 || strings.HasPrefix(args[1], "-") {
		return domain.NewError(domain.CodeInvalidRequest, "a permit id is required", "usage: "+permitUsage)
	}
	return post(c, "/permits/"+url.PathEscape(args[1])+"/revoke", map[string]any{})
}

func get(c *client.Ctx, path string) error {
	var out any
	if err := c.Do(bg, "GET", path, nil, &out); err != nil {
		return err
	}
	return c.Print(out)
}

func post(c *client.Ctx, path string, body any) error {
	var out any
	if err := c.Do(bg, "POST", path, body, &out); err != nil {
		return err
	}
	return c.Print(out)
}
