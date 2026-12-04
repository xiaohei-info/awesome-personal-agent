// Package why 实现 `apa why <id>`（设计 §15.1、附录 B.1）：回放事项或运行的来龙去脉。
// 薄客户端：只调 GET /v1/why/{id}（带 include_payload=1：命令行照旧给出载荷），内容按凭据裁剪由内核完成，这里不做任何裁剪或推断。
package why

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/cli/judgment"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	kwhy "github.com/xiaohei-info/awesome-personal-agent/kernel/why"
)

const whyUsage = "usage: apa why <id> [--pretty] | denied [--agent <id>] | activity [--view agents|rules|rejected] [--agent <id>] [--actor <principal>] [--object <id>] [--run <id>] [--type <event type>] [--before <n>] [--limit <n>]"

func init() { client.Register("why", whyUsage, run) }

func run(c *client.Ctx, args []string) error {
	if len(args) >= 1 && args[0] == "denied" {
		return denied(c, args[1:])
	}
	if len(args) >= 1 && args[0] == "activity" {
		return activity(c, args[1:])
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return domain.NewError(domain.CodeInvalidRequest, "apa why takes exactly one item or run id", whyUsage)
	}
	var tl kwhy.Timeline
	if err := c.Do(context.Background(), "GET", "/why/"+url.PathEscape(args[0])+"?include_payload=1", nil, &tl); err != nil {
		return err
	}
	if !c.Pretty {
		return c.Print(tl)
	}
	_, err := fmt.Fprint(c.Env.Stdout, render(tl))
	return err
}

// render 是 --pretty 的人读格式：每步一行信封，正文（原因、载荷、证据）缩进其后；被裁掉的内容只标注，不猜测。
func render(tl kwhy.Timeline) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", tl.ID)
	for _, s := range tl.Steps {
		fmt.Fprintf(&b, "  #%d %s  %s  %s/%s via %s", s.Seq, s.At, s.Type, s.Actor.Type, s.Actor.Principal, s.Actor.Via)
		if s.Actor.OnBehalfOf != "" {
			fmt.Fprintf(&b, " on behalf of %s", s.Actor.OnBehalfOf)
		}
		if s.Basis != nil {
			fmt.Fprintf(&b, "  policy v%d", s.Basis.PolicyVersion)
			if s.Basis.RuleID != "" {
				fmt.Fprintf(&b, " rule %s", s.Basis.RuleID)
			}
			if s.Basis.Via != "" { // 凭什么：一档 / 档位放开 / 本人在 Web 或渠道 / 规则（§14.3）
				fmt.Fprintf(&b, " basis %s", s.Basis.Via)
				if s.Basis.Tier != "" {
					fmt.Fprintf(&b, " tier %s", s.Basis.Tier)
				}
			}
		}
		if s.ChainDepth > 0 {
			fmt.Fprintf(&b, "  depth %d", s.ChainDepth)
		}
		if s.ResolvedVia != "" {
			fmt.Fprintf(&b, "  resolved via %s", s.ResolvedVia)
		}
		if s.Grant != "" {
			fmt.Fprintf(&b, "  grant %s", s.Grant)
		}
		if s.Tombstone {
			b.WriteString("  [erased]")
		}
		if s.Redacted {
			b.WriteString("  [redacted]")
		}
		b.WriteByte('\n')
		if s.Reason != "" {
			fmt.Fprintf(&b, "      reason: %s\n", s.Reason)
		}
		if len(s.Payload) > 0 && string(s.Payload) != "null" {
			fmt.Fprintf(&b, "      payload: %s\n", s.Payload)
		}
		if s.Evidence != "" {
			fmt.Fprintf(&b, "      evidence: %s\n", s.Evidence)
		}
		if j := s.Judgment; j != nil {
			renderJudgment(&b, j)
		}
	}
	for _, a := range tl.Alerts {
		fmt.Fprintf(&b, "  alert rule %s → %s\n", a.Rule, a.Disposition)
		var cs []struct {
			Condition string   `json:"condition"`
			Previous  *float64 `json:"previous"`
			Current   float64  `json:"current"`
		}
		if json.Unmarshal(a.Conditions, &cs) == nil {
			for _, c := range cs {
				prev := "none (first appearance of the series)"
				if c.Previous != nil {
					prev = fmt.Sprint(*c.Previous)
				}
				fmt.Fprintf(&b, "      condition %s: previous %s, current %v\n", c.Condition, prev, c.Current)
			}
		}
		if d := a.Delivery; d != nil {
			fmt.Fprintf(&b, "      delivery %s (%s via %s): %s\n", d.ID, d.Class, d.Route, d.State)
		}
	}
	return b.String()
}

// renderJudgment 写"判断"一行：记录在就逐级列出；过了保留期只写命令 Event 里的结论。
func renderJudgment(b *strings.Builder, j *kwhy.Judgment) {
	if j.Record == nil {
		fmt.Fprintf(b, "      judgment %s: %s, decided by %s (record past retention, only the event's conclusion remains)\n", j.ID, j.Answer, j.DecidedBy)
		return
	}
	r := j.Record
	fmt.Fprintf(b, "      judgment %s: %s → %s, decided by %s\n", r.ID, r.Template, r.Answer, r.DecidedBy)
	for i, l := range r.Levels {
		fmt.Fprintf(b, "        %d. %s\n", i+1, judgment.LevelLine(l, r.Band))
	}
}

// denied 是 `apa why denied`（§14.5）：读这个 Agent 最近被拦下的记录，每条四行说明——没做成什么、哪条限制、在哪看、谁能改。
// 数据来自 GET /agents/{agent}/limits（与 Agent 页同一份）；--agent 只给本人在本机看别的 Agent，缺省是调用者自己。
func denied(c *client.Ctx, args []string) error {
	agent := "me"
	switch {
	case len(args) == 2 && args[0] == "--agent":
		agent = args[1]
	case len(args) != 0:
		return domain.NewError(domain.CodeInvalidRequest, "invalid arguments for apa why denied", "usage: apa why denied [--agent <id>]")
	}
	var l struct {
		DeniedWeek int `json:"denied_week"`
		Denied     []struct {
			At          string `json:"at"`
			Object      string `json:"object"`
			Action      string `json:"action"`
			Group       string `json:"group"`
			Reason      string `json:"reason"`
			Exit        int    `json:"exit"`
			WebURL      string `json:"web_url"`
			SettingsURL string `json:"settings_url"`
			OwnerOnly   bool   `json:"owner_only"`
		} `json:"denied"`
	}
	if err := c.Do(context.Background(), "GET", "/agents/"+url.PathEscape(agent)+"/limits", nil, &l); err != nil {
		return err
	}
	if !c.Pretty {
		return c.Print(l)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "denied in the last 7 days: %d\n", l.DeniedWeek)
	for _, d := range l.Denied {
		limit, where, who := "permission card group "+d.Group+" is not allowed", d.SettingsURL, "the owner, on this Agent's permission card"
		switch {
		case d.OwnerOnly:
			limit, where, who = "only the owner can do this", d.WebURL, "nobody: no setting opens it"
		case d.Exit != 23:
			limit, where, who = "this key cannot reach the object ("+d.Reason+")", "/settings/agents", "the owner, by issuing a different key"
		}
		fmt.Fprintf(&b, "%s\n  not done: %s on %s\n  limit: %s\n  see: %s\n  who can change it: %s\n", d.At, d.Action, d.Object, limit, where, who)
	}
	_, err := fmt.Fprint(c.Env.Stdout, b.String())
	return err
}

// activity 是 `apa why activity`（§15.3）：操作记录一页，与 Web 诊断 › 操作记录同一份（GET /audit/activity）。
func activity(c *client.Ctx, args []string) error {
	fs := flag.NewFlagSet("why activity", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	vals := map[string]*string{}
	for _, n := range []string{"view", "agent", "actor", "object", "run", "type", "before", "limit"} {
		vals[n] = fs.String(n, "", "")
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return domain.NewError(domain.CodeInvalidRequest, "invalid arguments for apa why activity", whyUsage)
	}
	q := url.Values{}
	fs.Visit(func(f *flag.Flag) { q.Set(f.Name, *vals[f.Name]) })
	var out json.RawMessage
	if err := c.Do(context.Background(), "GET", "/audit/activity?"+q.Encode(), nil, &out); err != nil {
		return err
	}
	return c.Print(out)
}
