// Package packs 实现 `apa pack list/validate` 与 `apa instance add/list/update/enable/disable`（附录 B.1、附录 C.10/C.11）。
// list 与 instance 是内核 /v1/packs、/v1/instances 的薄客户端：授权、参数校验与事件都在内核。
// validate 不连内核：直接调用内核的包校验函数在本地预检，与加载器同一套规则，因此可离线运行。
// 本包没有切规则模式的命令——规则切 auto 只走 Web 会话（§14.8）。
package packs

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	kp "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

func init() {
	client.Register("pack", packUsage, runPack)
	client.Register("instance", instanceUsage, runInstance)
	client.Register("review-eval", reviewEvalUsage, runReviewEval)
}

func usage(why, next string) error { return domain.NewError(domain.CodeInvalidRequest, why, next) }

const (
	packUsage     = "usage: apa pack list | validate <dir>"
	instanceUsage = "usage: apa instance list | add <pack> --param k=v [--param k=v]... [--project P] [--disabled] | update <id> --param k=v [--param k=v]... | enable <id> | disable <id>"
)

const reviewEvalUsage = "usage: apa review-eval replay --project <id> [--executor <id>] [--limit 5] [--clean 3]"

// runReviewEval is `apa review-eval replay`: a thin client of POST /review-eval/replay, a read-only replay check
// that writes only one one-time brief item (main document §7.3).
func runReviewEval(c *client.Ctx, args []string) error {
	if len(args) == 0 || args[0] != "replay" {
		return usage("unknown or missing review-eval subcommand", reviewEvalUsage)
	}
	fs := flag.NewFlagSet("review-eval replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	project := fs.String("project", "", "")
	executor := fs.String("executor", "", "")
	limit := fs.Int("limit", 5, "")
	clean := fs.Int("clean", 3, "")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || *project == "" {
		return usage("replay needs --project and takes no other arguments", reviewEvalUsage)
	}
	body := map[string]any{"project": *project, "limit": *limit, "clean": *clean}
	if *executor != "" {
		body["executor"] = *executor
	}
	return call(c, "POST", "/review-eval/replay", body)
}

func runPack(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no pack subcommand given", packUsage)
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage("list takes no arguments", packUsage)
		}
		return call(c, "GET", "/packs", nil)
	case "validate":
		if len(args) != 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
			return usage("validate takes exactly one pack directory", packUsage)
		}
		return validate(c, args[1])
	}
	return usage("unknown pack subcommand "+args[0], packUsage)
}

// validate 预检本地包目录。被拒绝时退出码 2，why 带加载器给出的拒绝原因（来自包内容，不含账本数据）。
func validate(c *client.Ctx, dir string) error {
	p, err := kp.Validate(dir, items.NewKinds().CheckSchema)
	if err != nil {
		return usage("pack rejected: "+err.Error(), "fix the pack as described, then run `apa pack validate` again")
	}
	return c.Print(map[string]any{"ok": true, "name": p.Name, "version": p.Version, "hash": p.Hash})
}

func runInstance(c *client.Ctx, args []string) error {
	if len(args) == 0 {
		return usage("no instance subcommand given", instanceUsage)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		if len(rest) != 0 {
			return usage("list takes no arguments", instanceUsage)
		}
		return call(c, "GET", "/instances", nil)
	case "enable", "disable":
		if len(rest) != 1 || rest[0] == "" || strings.HasPrefix(rest[0], "-") {
			return usage(sub+" takes exactly one instance id", instanceUsage)
		}
		return call(c, "PATCH", "/instances/"+url.PathEscape(rest[0]), map[string]any{"enabled": sub == "enable"})
	case "add":
		body, err := addBody(rest)
		if err != nil {
			return err
		}
		return call(c, "POST", "/instances", body)
	case "update":
		return update(c, rest)
	}
	return usage("unknown instance subcommand "+sub, instanceUsage)
}

// update is `apa instance update <id> --param k=v ...`: the given parameters replace the same keys of the current
// parameters (read from GET /instances) and the result is sent whole with PATCH /instances/{id}, because
// instance.update replaces params as a whole. `--param k=` with an empty value removes k. Changing schedule
// re-arms the timer; other parameters keep the current period.
func update(c *client.Ctx, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage("update needs an instance id first", instanceUsage)
	}
	id := args[0]
	set := map[string]json.RawMessage{}
	fs := flag.NewFlagSet("instance update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Func("param", "", func(kv string) error {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return errors.New("param must be k=v")
		}
		if v != "" && !json.Valid([]byte(v)) {
			b, _ := json.Marshal(v)
			v = string(b)
		}
		set[k] = json.RawMessage(v)
		return nil
	})
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || len(set) == 0 {
		return usage("update takes one or more --param k=v", instanceUsage)
	}
	var list struct {
		Instances []struct {
			ID     string                     `json:"id"`
			Params map[string]json.RawMessage `json:"params"`
		} `json:"instances"`
	}
	if err := c.Do(context.Background(), "GET", "/instances", nil, &list); err != nil {
		return err
	}
	for _, in := range list.Instances {
		if in.ID != id {
			continue
		}
		params := in.Params
		if params == nil {
			params = map[string]json.RawMessage{}
		}
		for k, v := range set {
			if len(v) == 0 {
				delete(params, k)
			} else {
				params[k] = v
			}
		}
		return call(c, "PATCH", "/instances/"+url.PathEscape(id), map[string]any{"params": params})
	}
	return domain.NewError(domain.CodeNotFound, "instance "+id+" does not exist", "list instances with apa instance list")
}

// addBody 解析 `<包> --param k=v ...`。值按 JSON 解读（3、true、"x"、[1]），不是合法 JSON 时按字符串；
// 是否合乎包的 instance_params 由内核判定。
func addBody(args []string) (map[string]any, error) {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return nil, usage("add needs a pack name first", instanceUsage)
	}
	params := map[string]json.RawMessage{}
	fs := flag.NewFlagSet("instance", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	project := fs.String("project", "", "")
	disabled := fs.Bool("disabled", false, "")
	fs.Func("param", "", func(kv string) error {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return errors.New("param must be k=v")
		}
		if !json.Valid([]byte(v)) {
			b, _ := json.Marshal(v)
			v = string(b)
		}
		params[k] = json.RawMessage(v)
		return nil
	})
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return nil, usage("invalid arguments for add", instanceUsage)
	}
	body := map[string]any{"pack": args[0], "params": params}
	if *project != "" {
		body["project"] = *project
	}
	if *disabled {
		body["enabled"] = false
	}
	return body, nil
}

func call(c *client.Ctx, method, path string, body map[string]any) error {
	var in, out any
	if body != nil {
		in = body
	}
	if err := c.Do(context.Background(), method, path, in, &out); err != nil {
		return err
	}
	return c.Print(out)
}
