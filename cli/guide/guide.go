// Package guide 实现 `apa guide`：agent 不读文档即可上手的自述与常驻指令模板（设计 §11.2、§14.10、附录 A.1）。
// 自述是编译进二进制的命令与退出码说明，不需要凭据，也绝不含账本里的用户内容；常驻说明（--template）的正文在内置能力包
// injection 里，由内核渲染（GET /instructions，kernel/inject），读不到时在本地按内置正文渲染。有凭据时另附调用者的权限卡
// （读 GET /agents/me/limits，§14.5），读不到就只给静态部分，不报错。
package guide

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
)

func init() { client.Register("guide", "usage: apa guide [--template]", run) }

// 含义与退出码表以设计 §17.3 为准。
const guideText = `APA: personal agent ledger. The ledger is the only source of truth; this CLI is a thin client of the kernel.

Setup: apa login --url <url> --token <token|-> [--as <name>]   (default login, or one key per Agent under APA_HOME/keys)
Identity: apa [--as <name>] [--session <id>] <command> ... ; without --as the key named by APA_AGENT, else the default login.
          One source only, never merged; a missing key is exit 3. APA_URL / APA_TOKEN in the environment are refused (exit 2).
          apa whoami shows which key file, address, Agent and session this call uses.
Output: JSON on stdout (--pretty to indent). Errors: JSON {code, why, next} on stderr; follow "next".

Commands:
  onboarding   init, serve, login, guide, declare
  context      context, inbox
  items        search, item, propose
  decisions    ask, decide, accept, dismiss
  delegation   executors, delegate, dispatch, report, handback   (run apa delegate before handing work to anyone)
  who runs     every background run uses one executor: apa executors --runner task|main_session|source_batch previews which;
               apa executors set <id> --model <m> sets its defaults; apa executors use <id> --as daily|main|source (or --rule <rule>) chooses it
  projects     project, material, blob, agents sync|check
  sources      source (event, propose, attach, remind = mentioned to the user only, ignore, results, auth, webhook, ingests, replay)
  reminders    reminder list = what the user has not seen yet; reminder read <id> --reason R marks one read for the user
               (handle source events group); reminder unread <id> undoes it
  pending      pending list = what waits for the user (proposals, questions, unread reminders, confirmations), whether you may
               handle each and which to raise; pending told <key>... records that you told the user
  outward      events --follow, ext run|check, connection
  automation   instance, pack
  settings     settings get|put|post|delete, purge
  observe      why, why activity, why denied, health, run (list, show, active = running now, trace <run> = what it did)
  stop a run   apa run stop <run>: queued ones leave the queue, running ones end; the item stays as it is (change everyday rules group)
  add to a run apa run steer <run> --text <t>: hands more instructions to a running executor and records them as a comment in the
               discussion (queued runs get it once they start; same group as stop). delivered:false means it did not arrive;
               the run goes on. Only runs whose declaration has headless.steer can take it; otherwise comment with apa item comment
  interrupted  a run whose executor process went away (host or APA restart) or stayed unreachable ends as "interrupted", not failed:
               the item stays as it is, no "blocked" receipt; rerun or reassign by @-mentioning an executor in the thread, or drop. When you are the
               rerun of an interrupted run, check the item and its thread first: earlier work may already be pushed

Exit codes:
  0 ok
  1 unclassified: read "why"
  2 usage: read "next" or run apa guide
  3 unauthenticated: tell the user
  4 out of scope: this key cannot reach that object; do not retry
  5 not found
  6 conflict: re-read, then decide again
  7 kernel unreachable: retry later
  10 agents stale: apa agents sync
  11 agents drift: wait for the user
  20 hard line: only the user can do this (permission cards, keys, password and sessions, channel answerers); hand the Web link over and stop
  21 executor not allowed: pick an allowed one
  23 group closed: not applied; your permission card does not allow this group. Do not retry; pass group, settings_url and web_url to the user

Permission card: every command belongs to one group; the user allows or disallows each group for you, in the Web UI:
  view, organize items, handle source events, decide for me, change everyday rules and reminders,
  connect sources, data outbound, channels, agents and executors, physical delete.
  Background runs have the same card as your main session. apa why denied lists what was refused and why.
  What the user said in chat is not a basis for anything; there is no --evidence or --grant.

Finding things: the ledger is the user's work context. Read it in steps; every read is bounded and says what it left out.
  When to look here first: anything about the user's work, past or present (projects, items, progress, decisions, project
  conventions, materials). Search APA before your own memory; what APA says is current. Your memory keeps what APA does not:
  the user's personal preferences and habits, and your own lessons. Do not copy item state into memory.
  apa search <words>          ranked across projects: items with their progress and decisions, materials, projects. Chinese or
                              English; a whole sentence works; "quoted words" is a phrase; filters: --project --phase --kind
                              --tag --after --before --type; --type source adds message titles and summaries.
  apa item show <id>          summary, first 2000 characters of the body, latest 5 comments, and how much there is;
                              --part body|messages --offset <n> reads the rest, --full reads everything.
  apa item thread <id>        the discussion, newest last; --before pages back.    apa why <id>: who changed what, and why.
  apa item list [filters]     30 short rows by default (--limit up to 200); total and next_cursor tell what is left.
  apa project list | show     item counts per project; show adds the latest items and the project's guideline.
  apa material show <id>      first 2000 characters; --offset <n> reads on.
  Each read prints "next": commands one level deeper. Dropped items are left out unless asked for; "withheld" counts them.
  apa inbox and apa today omit body, spec, ext and proposal; pass --full only when you need those fields for every row.
  A lasting convention the user confirms for a project (how it is built, a rule to keep) belongs in that project's guideline,
  not in memory: apa material commit <guideline id> --from - --reason <why> (no guideline yet: --kind guideline --title <t>
  --project <id>). The user confirms it in the Web UI before it applies.
  The guideline is the project description: apa context gives it in the project block, only a pointer when the checkout's
  AGENTS.md is already the current rendering, the text otherwise (over 64KB: apa material show <id>). AGENTS.md is rendered
  from it, so never edit that file by hand: commit a guideline revision naming the PR in --reason, and once the user confirms
  it run apa agents sync on the PR branch and commit the rendered file.

Interests: when the user, in chat, wants a topic kept up with (not a to-do), search first (apa search); the same title open or
  proposed is refused (exit 6, duplicate_interest, also for apa item add --phase open) with that interest's id — renew it
  instead (apa item update <id> --spec '{...,"expires_at":...}', at most 14 days out). --spec replaces the whole spec: run
  apa item show <id> first, copy the existing spec (focus, avoid, expires_at), change only what you mean to, and pass the
  merged object, or the old focus and avoid are lost. No match: with "decide for me" open, apa item add --kind interest
  --phase open; otherwise apa propose --kind interest. --title is the public search term sent to the research executor;
  private context goes in --body, never sent. "less of this"/"stop following" about an interest appends their words to its
  spec.avoid (apa item show, then apa item update --spec with the merged spec) or moves it to dropped. Acceptance starts a
  14-day expiry.
Phases: proposed, open, waiting, needs_input (a question for the user), review (done, waiting for the user's acceptance:
  accepted -> done, sent back -> open with the user's notes), done, dropped. When the last delegated child ends, its parent
  moves to review for the user to wrap up.

Scheduling: --planned-for <YYYY-MM-DD> is the day to do it; --planned-slot "HH:MM - HH:MM" (same day, no midnight crossing, needs a date) is when.
  A date without a slot means that day, no fixed time. Neither sets a reminder; --deadline does. What is planned next week: apa item list --from <Mon> --to <Sun>.

Print the standing-instruction template: apa guide --template
`

func run(c *client.Ctx, args []string) error {
	switch {
	case len(args) == 0:
		l, ok := limits(c)
		return write(c.Env.Stdout, guideText+cardSection(l, ok))
	case len(args) == 1 && args[0] == "--template":
	default:
		return domain.NewError(domain.CodeInvalidRequest, "invalid arguments for guide", "usage: apa guide [--template]")
	}
	l, ok := limits(c)
	return write(c.Env.Stdout, standing(c, l, ok)+cardSection(l, ok))
}

// standing 是常驻说明：由内核按调用者的权限卡渲染（GET /instructions，设置里自定义了就是自定义的）；
// 没有凭据或内核不可达时按内置正文与卡（读不到卡取默认卡）在本地渲染，不报错——插件每个新会话都要拿到一份。
func standing(c *client.Ctx, l cardLimits, ok bool) string {
	if _, err := c.Credentials(); err == nil {
		var out struct {
			Text string `json:"text"`
		}
		if c.Do(context.Background(), "GET", "/instructions", nil, &out) == nil && out.Text != "" {
			return out.Text
		}
	}
	card := policy.DefaultCard()
	if ok {
		card = l.Card
	}
	return inject.RenderStanding(inject.Template(inject.Standing), card, clock.Now())
}

// groupNames 是十组在说明里的叫法，按权限卡上的顺序（§14.3）。
var groupNames = map[string]string{policy.GroupView: "view", policy.GroupOrganize: "organize items", policy.GroupSourceEvents: "handle source events",
	policy.GroupDecide: "decide for me", policy.GroupRules: "everyday rules and reminders", policy.GroupConnect: "connect sources",
	policy.GroupOutbound: "data outbound", policy.GroupChannels: "channels", policy.GroupAgents: "agents and executors", policy.GroupPurge: "physical delete"}

// cardSection 是调用者自己的权限卡：哪些组开着（到期的写明到何时）、哪些没开、工具档位与后台运行看哪些消息。
// 没有凭据或读不到时为空：guide 不因内核不可达而失败。
type cardLimits struct {
	Card        policy.Card `json:"card"`
	TrustedOnly bool        `json:"trusted_only"`
}

// limits 读调用者的权限卡；没有凭据或读不到时 ok 为假。
func limits(c *client.Ctx) (l cardLimits, ok bool) {
	if _, err := c.Credentials(); err != nil {
		return l, false
	}
	return l, c.Do(context.Background(), "GET", "/agents/me/limits", nil, &l) == nil
}

func cardSection(l cardLimits, ok bool) string {
	if !ok {
		return ""
	}
	var on, off []string
	for _, g := range policy.Groups {
		gr, ok := l.Card.Groups[g]
		switch {
		case !ok:
			off = append(off, groupNames[g])
		case gr.Until != nil:
			on = append(on, groupNames[g]+" (until "+gr.Until.UTC().Format(time.RFC3339)+")")
		default:
			on = append(on, groupNames[g])
		}
	}
	msgs := "all"
	if l.TrustedOnly {
		msgs = "trusted senders only"
	}
	return fmt.Sprintf("\nYour card: allowed: %s. Not allowed: %s. Tools: %s. Messages in background runs: %s.\n",
		strings.Join(on, ", "), strings.Join(off, ", "), l.Card.Tool, msgs)
}

func write(w io.Writer, s string) error {
	_, err := fmt.Fprint(w, s)
	return err
}
