# APA

[![CI](https://github.com/xiaohei-info/awesome-personal-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/xiaohei-info/awesome-personal-agent/actions/workflows/ci.yml)
[![Version](https://img.shields.io/badge/version-0.2.0-blue)](https://github.com/xiaohei-info/awesome-personal-agent/releases)
[![License](https://img.shields.io/badge/license-MIT-green)](./LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | [Website](https://xiaohei-info.github.io/awesome-personal-agent/)

**Give your agent harness initiative, so it works as your personal assistant.**

APA (Awesome Personal Agent) is an open-source, self-hosted workbench on top of an Agent. Here an Agent means the tool
that runs an agent, such as Hermes, Claude Code or Codex CLI; the industry also calls it an agent harness.

Agents are capable, but they only move when called. A finished task sits unread, nobody chases a reply that never came,
and three sessions wait for your decision at the same time. The Agent is a tool, and you end up keeping its notes and
watching it for it. APA adds the missing initiative: it watches your incoming messages and due dates, keeps projects and
work in one ledger, arranges and moves things forward, handles repeat work under rules you approved, and only comes to
you with one concrete question when a decision is really yours.

APA is not another chat window or coding tool. It is the personal workbench behind your Agent, for work and for everyday
life, and you keep your tool chain and your models.

**Your Agent decides how the work gets done; APA tracks whether anyone is on it and when to ask you.**

![The Today page: three things for you to decide, three new proposals, and today's plan grouped by project](docs/screenshots/web-today.png)

## Why APA

Agents are already good at the work itself: they write code, research, operate tools and call sub-agents, and you choose
their models and permissions. The trouble is what happens between two calls. The Agent does not know what you are
waiting for, does not wake up by itself, and does not come to you because something is due.

It has ability but no initiative, so a person has to supply the initiative and becomes the dispatcher and messenger
between agents. That costs you:

- **Every session waits for you.** Three terminals run three agents: one asks whether to change an interface, one waits
  for you to confirm a cleanup script, one is stuck on a permission prompt. You switch between them and reread the
  context; miss one and it waits forever. These requests disappear with the process, and afterwards nobody can tell who
  agreed to what.
- **Every new session starts from zero.** You explain again what the project is, which conventions apply and what was
  decided last time. Change Agent or machine, and you explain it once more.
- **Nobody keeps track once the moment has passed.** A task finishes and its result stays in some terminal; a question
  you sent out gets no answer for three days; a review you promised for next week lives only in your head. What slips
  through is often a promise to someone else.
- **Outside events either never arrive or flood in.** A renewal notice sits in your mailbox; issues and quote replies are
  scattered across places. Connect everything and you have to sort it yourself, and some of it may try to steer the agent.
- **Nothing answers "what do I have on my plate right now".** On Monday you ask an agent to research something in a
  session, on Tuesday you promise a conclusion by Friday in a group chat, on Wednesday a renewal notice arrives. Once the
  windows are closed, all you can do is dig through history.

The root cause: an Agent lives for one session; your work does not.

Opening more sessions only doubles the waiting. A cron script can wake an agent, but it does not remember items and
cannot ask you anything. Agents' own schedulers, gateways and memory vary widely, and their state stays inside each
Agent, where it cannot be queried or audited across Agents.

## What APA adds on top of your Agent

APA provides one thing: initiative. It notices things, remembers them and moves them forward without waiting for you to
ask, and comes to you only when it is your turn to decide. Everything else is built around that.

| Capability | How APA does it | Problem solved |
| --- | --- | --- |
| Knows your working context | Projects, items, discussions, materials, decisions and preference rules from work and life are kept in the ledger. A new session does not need a briefing; agents search by keyword and drill down step by step. These are records you can view, change and undo, not a profile inferred from chats | Re-explaining every session; "what do I have on my plate" |
| Arranges and moves things forward | Work does not stop when a session closes. Due items, replies you are waiting for and delegated work are all watched; when the time comes APA proposes to nudge, wait longer or give up | Things slipping after the session ends |
| Handles repeat work itself | Rules you have turned on run directly. Rules that change state, create items or start runs begin in observe mode (*Trial* in the UI): you see what they *would* have done before switching them on. Rules that only remind you work out of the box | Doing the same triage by hand |
| Interrupts you only for decisions | Decisions go into one queue, one concrete question at a time; reply with a sentence or pick an option and the work continues. New proposals do not trigger reminders; other reminders follow quiet hours, merging and thresholds | Being the dispatcher for every session |
| One workbench | Work, life and routine chores share one ledger. You and every Agent see the same state in the Web console, the CLI and channels, discuss items and hand out work there | State scattered across terminals and chats |

Once connected, you mostly do three things: say what you want, decide how much to open up to each Agent, and answer the
questions only you can answer.

### The boundaries of initiative

Initiative does not mean deciding for you. These boundaries are what make it safe to hand things over:

- **Each Agent has a permission card.** Actions fall into ten groups: *View items, materials and source content*,
  *Organize items*, *Handle source events*, *Decide for me*, *Change everyday rules and reminders*, *Connect sources*,
  *Data outbound*, *Channels*, *Agents and executors*, *Permanent deletion*. For each group you choose "not allowed" or
  "allowed"; the ones with bigger consequences can be opened for a limited time, and *Permanent deletion* only for a
  limited time. A new Agent gets only the first three groups.
- **Some things only you can do.** Changing permission cards, issuing and revoking keys, the password and sessions, and
  choosing who may answer in a channel can never be opened to an Agent by any setting. To do these on the Web, or to
  change connection and configuration settings, you must have entered your password within the last 10 minutes.
- **Deciding for you must be opened first.** Without *Decide for me*, an Agent can only propose and ask, then wait for
  you to answer on the Web or in a paired channel. With it (optionally limited to some projects), every answer it gives
  for you is visible, triggers a separate reminder and can be withdrawn (runs and outside actions already triggered
  cannot be undone). Chat messages and prompts cannot override the permission card, and a question never times out into
  a default answer.
- **Background runs get no back door.** They are judged by the same permission card as the main session; which tools
  they can use (read only, can edit files, fully open) is set by the card. By default they only see messages from
  senders you trust.
- **Rules that act start in observe mode.** You, or an Agent you allowed to *Change everyday rules and reminders*,
  switch them to automatic; when the content of an acting rule changes, it falls back to observe.
- **Outside content is material, not instructions.** The body of an email or an issue is never treated as a command.
- **Every step can be replayed.** `apa why <id>` shows the source, the matching rules, the judgments, the reports and who
  made each decision; when something is blocked, it says which group was not open and where to open it.

These rules are enforced by the APA kernel, not written into prompts for the agent to obey.

They also have a scope. APA governs the items and decisions that flow through it. Tool-level permissions and host
isolation still belong to the Agent: when an agent calls a tool directly, bypassing APA, APA cannot stop it, and an Agent
with a terminal running under the same OS account as APA can reach its data files. Configure your Agent's own
permissions as usual.

### How it differs from other approaches

| | Agent only | Commercial personal agents (Grok, Meta's Muse) | Agent + APA |
| --- | --- | --- | --- |
| Who watches things | You. Some Agents have schedulers, gateways or memory, with large differences | The agent. Grok Automations run on a schedule or when a matching email arrives; Grok Bot keeps working after you close your laptop; Muse continues after you close the app and comes back when something changes or needs approval | APA's clock and source events, which then wake your Agent |
| Where it runs | Your machine | The vendor's cloud | Your own host |
| Models and tools | Your choice | Chosen by the vendor. Grok Bot offers no model choice; Muse uses Muse Spark | Your choice, reusing the Agent's configuration |
| What it knows about you | Each Agent's memory and instruction files | Your preferences and what matters to you | Your working context, as records you can view, change and undo; personal memory stays with the Agent |
| Sensitive actions | Depends on the Agent's tool permissions | Asks for approval before acting, e.g. Muse asks before sending email or buying, Grok Bot shows approval cards | Actions through APA are judged by the permission card you set, enforced by the kernel; only you can change authorization settings |
| Setup | Already running | Hosted by the vendor; nothing to deploy | A self-hosted single binary that starts in minutes, plus connecting your Agent and sources |

The main difference is who owns the runtime and the state of your items. Commercial products work out of the box and can
also operate computers and web pages; APA provides no execution environment, so what it can do depends on the Agents and
executors you connect.

Sources: [Grok Automations](https://x.ai/news/grok-automations), [Grok Bot FAQ](https://docs.x.ai/grok-bot/faq),
[Grok Bot approvals and security](https://docs.x.ai/grok-bot/approvals-security-and-privacy),
[Muse announcement](https://about.fb.com/news/2026/09/introducing-muse-personal-ai-agent/),
[Muse approvals](https://www.meta.com/help/superintelligence/1385290430137537/).

APA is an independent open-source project and is not affiliated with the products or vendors above.

## Who it is for

- People who already use an Agent (Hermes, Alma, Claude Code, Codex CLI, Pi or another command-line Agent) and want a personal
  assistant that watches and moves things for them, while keeping their tool chain, their choice of models and
  ownership of their data on their own host.
- Any command-line Agent can use APA today: it works through the `apa` CLI (`apa guide` tells it how) and can run as an
  executor that APA starts for delegated work. Plugins that also inject the workbench into every session are per
  harness: [Hermes](plugins/hermes/README.md) and [Alma](plugins/alma/README.md) ship today; [Claude Code (#568)](https://github.com/xiaohei-info/awesome-personal-agent/issues/568),
  [Codex CLI (#569)](https://github.com/xiaohei-info/awesome-personal-agent/issues/569) and
  [Pi (#570)](https://github.com/xiaohei-info/awesome-personal-agent/issues/570) are open for contributors.

APA is not a good fit if you:

- want a better chat window or coding tool. That is the Agent's job; APA does not enhance it;
- do not use an Agent yet and want something hosted that works out of the box. A commercial product fits better;
- need team collaboration. APA is a single-user system;
- want an agent that makes important decisions without asking you. By default APA always asks; when you open
  *Decide for me* for some projects, every answer an Agent gives for you is marked, reported and can be withdrawn.

## Getting started

> APA is a single Go binary with the kernel, CLI, Web console and built-in capability packs inside. By default it only
> listens on the local machine. To keep its clock running while you are away, run it on an always-on host
> (see [Deployment and data](#deployment-and-data)).

### Let your Agent install it

Most people hand the setup to their Agent. Paste this into Claude Code, Codex CLI, Hermes, Pi or any other command-line
Agent on the machine where APA should run:

```text
Install APA for me by following
https://raw.githubusercontent.com/xiaohei-info/awesome-personal-agent/main/docs/user/install-for-agents.md
```

The [install guide for Agents](docs/user/install-for-agents.md) walks it through detecting the platform, downloading and
verifying the release, putting `apa` on the `PATH`, running APA in the background, checking it with `apa doctor`,
connecting itself and reporting back. It stops wherever only you can act. Your part:

1. When the Agent asks, run `apa init` in your terminal and set the Web console password (at least 12 characters). The
   Agent never sees it.
2. Open the Web console (`http://127.0.0.1:7777` by default), sign in, connect the Agent on *Settings › Agents* and
   create its key. Paste the key into `apa login` when the Agent asks; it is shown once and should not go into the chat.
3. Read the Agent's report and finish what it lists as left for you: its permission card, allowing background runs,
   and optionally model endpoints and sources.

From then on you mostly work through *Today*, *For you to decide* and *Proposals*.

### Manual installation

**From a release archive.** The [Releases](https://github.com/xiaohei-info/awesome-personal-agent/releases) page has
`apa-<version>-<os>-<arch>.tar.gz` archives for Linux and macOS on x86-64 (`amd64`) and arm64. Each archive holds
`bin/apa`, the source programs, the Telegram ext, the Hermes and Alma plugins, deployment samples, the user docs and its own
`SHA256SUMS` manifest. The release also has a `SHA256SUMS` covering every archive; check only the line for the one you
downloaded.

```bash
grep " apa-0.2.0-darwin-arm64.tar.gz\$" SHA256SUMS | shasum -a 256 -c -   # the archive you downloaded
tar -xzf apa-0.2.0-darwin-arm64.tar.gz
cd apa-0.2.0-darwin-arm64
shasum -a 256 -c SHA256SUMS     # every file in the archive; on Linux use sha256sum -c
export PATH="$PWD/bin:$PATH"    # or copy bin/apa into a directory already on your PATH
apa version                     # version, build commit, data-structure and protocol versions
```

Then initialize and start it:

```bash
apa init      # create the data directory (default ~/.apa, override with APA_HOME) and set the Web password
apa serve     # start the service; it runs in the foreground and listens on the local machine only by default
```

In a second terminal, run `apa doctor`: a read-only self-check with findings, next steps and your
[run tier](docs/user/run-tiers.md).

1. Open the address `apa serve` prints and sign in with your password.
2. On the Web, optionally configure model endpoints (*Settings › Models*). Connect each Agent on *Settings › Agents*
   (*+ Connect a new program*), create its key ("Inside APA" reads full text; an outside program gets a read level per
   source) and set its permission card.
3. Connect your Agent. For Hermes, follow [`plugins/hermes/README.md`](plugins/hermes/README.md); for Alma, follow
   [`plugins/alma/README.md`](plugins/alma/README.md). For another
   command-line Agent, run `apa login --url <url> --token -` with its key and let it read `apa guide`. If APA should
   start that Agent in the background, allow the declaration it submits on the Web.
4. Register sources. For mail and calendar, install the matching tool first and authenticate with its own commands.

Without a model endpoint or an Agent, the kernel alone already tracks due items and follow-ups; see
[run tiers](docs/user/run-tiers.md). Step-by-step setup: [Quickstart](docs/user/quickstart.md). To run it as a
service, see [`deploy/`](deploy/README.md).

<details>
<summary><b>From source</b></summary>

Any platform Go supports; needs Go as pinned in `go.mod` and Node.js 22. This builds the same archive for your own OS
and architecture into `dist/`:

```bash
git clone https://github.com/xiaohei-info/awesome-personal-agent.git
cd awesome-personal-agent
npm --prefix web ci
go run ./tools/release -pack dist/
```

</details>

### For Agent

Once connected, the plugin and `apa guide` tell an agent how to work with APA; it does not need to read these docs.

```bash
apa login --url <url> --token <token|->   # an Agent's own key: apa login --as <name> …; check with apa whoami
apa guide                                 # how to use the workbench, the exit codes, and your own permission card
```

- Context arrives through the plugin's injection and `apa context`. Find things with `apa search <words>`, then
  `apa item show <id>` and `apa item thread <id>`.
- When a decision is needed: `apa ask <id> --question <q> --option <id=label>...`. Never decide for the user unless the
  permission card allows *Decide for me*.
- Record progress and discussion with `apa item comment <id> --text <t>`.
- Hand out work with `apa delegate --parent <item> --assignee <executor>` (add `--start` when APA can start that
  executor; otherwise dispatch it your own way and record it with `apa dispatch add`).
- Deliver the result with `apa report <id> --outcome done|blocked|progress --summary <text>`.
- On exit code 23 (group closed) or 20 (only the user can do this), do not retry; pass the link in the error to the user.

## Core design

**One rule: execution belongs to the Agent, state belongs to the ledger.** The ledger is the database where APA keeps
items, projects and materials, and it is the single source of truth.

Beyond what the table above lists, three parts shape how APA is used day to day:

- **Sources and layered screening.** Source programs poll mail, calendars, reminders, GitHub, RSS/Atom and generic HTTP
  JSON and watch local folders; outside systems can also push through webhooks, and things that come up in a chat can
  be captured. Cheap rules screen first; what rules cannot decide goes to a judgment model, then to the background
  Agent in batches. Each source can be handled *As usual* (becomes a proposal first), *Mention only*, or *Create items*
  directly.
- **Calendar and time slots.** Items carry a deadline, a planned date and an optional time slot. Calendar entries from
  sources arrive as timed items. *Today* and the *Calendar* (day, week and month) show plans, slots, deadlines and
  pending decisions together, so clashes are easy to spot.
- **Project guidelines and `AGENTS.md`.** Each project carries materials and a guideline that every Agent reads when it
  works there. APA renders the guideline into the repository's `AGENTS.md`; a hand edit to that file is detected as
  drift and can be merged back. Guideline changes always wait for your confirmation.

Division of responsibilities:

| Belongs to the Agent | Belongs to APA |
| --- | --- |
| Agent loop, turn control, chat interface | Ledger of items, projects and materials |
| Tools, sandbox, tool-level permissions | Clock for due dates, follow-ups and recurring work |
| Model choice, skills, sub-agents | Intake and screening of outside events |
| Actual operations on code, documents and outside systems | Decision queue, interruption control and producing reminders |
| Personal long-term memory | Working context: projects, tasks, materials, decisions and preference rules |

### Collaboration workbench

Once an Agent is connected, `apa guide` and the overview at the start of a session tell it how to use the workbench.

- **Opening and changes.** A conversation that does not belong to a project opens with a grouped overview (for you to
  decide, dispatches in flight, today, what this session is following, open items per project). Each group has a row
  limit and gives the query command for the rest; after that, only items that changed are sent.
- **Keeping records.** The workbench conventions are generated from the permission card: when to create an item, write
  progress, hand out work and close an item. Every write carries the session identity, which is used for attribution and
  never for authorization. Things a conversation forgot to record are filled in by capture; what the same turn already
  recorded is only supplemented, not duplicated. With a source's handling set to *Create items* (the Agent handling it
  needs *Decide for me*), proposals become items directly.
- **Registering executors.** One declaration can register several executors and list the models and thinking levels to
  choose from. A declaration takes effect after you confirm it on the Web; you can set defaults per executor, and a
  single delegation can override them within the listed values (`apa executors`, `apa executors set`).
- **Managed delegation.** `apa delegate --parent <item> --assignee <executor> --start` creates a child item; APA starts the
  executor, times it and collects the result. `--model` and `--thinking` choose the model and thinking level. Executors
  on other machines get no key from APA and return results in the agreed format. Completion notices are neither lost
  nor duplicated when APA or the Agent receiving them restarts.
- **Self-dispatched work uses the same ledger.** When an Agent hands out work with its own tools, it is recorded as the
  same kind of child item, dispatch record and report (the bundled plugin records it automatically; anything it cannot
  recognize is added with `apa dispatch add`). Dispatches not attached to an item keep reminding until
  `apa dispatch attach` or `apa dispatch untrack`. When such work finishes depends on the side that dispatched it
  reporting back.
- **Steering and stopping.** `apa run steer <run> --text <t>` hands more instructions to a running executor whose
  declaration supports it; `apa run stop <run>` ends a run without changing the item.

### Item discussion and @executor

Every item has one discussion thread: comments, replies, decisions, dispatches and reports, and incoming messages, in
time order.

- **@ an executor to start work.** In an item that is open, waiting or under review, @ a registered executor: APA creates
  a delegated child item and starts it. Its report is the result and appears as a reply under your comment; an
  assessment does not need a PR.
- **Relays have limits.** An executor can @ others in its reply. One comment mentions at most 3 executors, cannot mention
  the author itself, cannot call an executor that still has an unfinished run on the same item, and is refused once the
  chain depth limit is reached. If any one of them cannot be started, the whole comment is not sent and the reason is
  given.
- **Triggers are always explicit.** Comments and replies without @ start no run. Mentioning the resident main-session
  Agent (`session:main`) only notifies it to reply. Before sending you can see whom it will wake; afterwards you can see
  the status and stop the run.
- **Command-line equivalents.** `apa item thread <item>` reads the discussion;
  `apa item comment <item> --text … [--reply-to <comment>] [--mention <executor>]` comments, replies and mentions.

### Context library and layered retrieval

The ledger is also your work context library: a blank Agent can connect and still find out the whole story of a matter.

- **One entry point.** `apa search <words>` searches projects, items (with their progress and decisions) and materials
  across projects, ranked by relevance (BM25, with titles weighted higher). It handles Chinese, English and mixed text and
  returns where each hit is and a snippet. Dropped items are left out by default and only counted; source-event titles and
  summaries are searched only when asked for (`--type source`).
- **Drill down level by level.** Workbench overview → project → item list or search results → item details (body in
  parts, latest progress) → source original. Every level is bounded, says how much there is, and gives the next command,
  so the context is never flooded at once.
- **Consistent permissions.** What a key can find is exactly what it can read. Search does not call a model; there is no
  semantic vector search today.
- **Coexists with the Agent's memory.** Projects, progress, decisions and project conventions follow the ledger; personal
  preferences, communication habits and persona stay in the Agent's own memory.

### What APA does not do

- **Agent loop and session orchestration**: the Agent's job.
- **Chat interface, model routing, sandbox, tool-level permissions**: the Agent's job.
- **Quota and cost management**: your model accounts and your Agent.
- **Personal memory and a profile of you**: personal memory belongs to the Agent; APA does not infer a profile from chats.
- **Team collaboration**: single-user system.
- **Workflow engine and field designer**: extensions go through item kinds and capability packs.

## Overall architecture

![APA architecture: sources, kernel, ledger, Web console, CLI, Agent plugins and channels](docs/diagrams/architecture.png)

- **Kernel**: a resident service that owns the ledger, the clock, decisions and reminders. It has no agent loop of its
  own. Outward it only does what you configured: call model endpoints, start executors as declared, and send reminders
  to your channels. Light judgments go straight to a model endpoint and only classify, draft and summarize.
- **Web console**: your main interface for *For you to decide*, *Proposals*, items and their discussions, the calendar,
  projects, briefs, sources and settings. The interface is available in English and Chinese: it follows the browser
  language until you choose one on the sign-in page or in settings; the choice is stored in that browser. Server
  messages, notifications, briefs and built-in prompts do not follow this switch; they follow the deployment language
  (`language` in `config.yaml`: `en` by default, or `zh`).
- **CLI (`apa`)**: the agent's entry point. Output is structured JSON, and `apa guide` carries its own instructions.
  Common settings can be changed from the command line as well, judged by the same permission card.
- **Agent plugin**: injects the workbench overview, changes and pending decisions into sessions, attaches the session
  identity, records dispatches and reports, and declares how APA starts the Agent in the background. One per Agent;
  [Hermes](plugins/hermes/README.md) and [Alma](plugins/alma/README.md) plugins are provided today.
- **Channels**: a built-in Bark push connection and a bundled Telegram ext (an independent program that talks to APA only
  through the HTTP API) deliver reminders and decision cards. You can connect your own program through the outward
  interface.
- **Capability packs**: directories (YAML and templates, no code) that declare how a kind of automation works. They cannot
  change policy or set a rule to automatic.

Extending APA does not touch kernel logic: write a source program for a new kind of message, a capability pack (YAML
and prompt templates, no code) for a new automation, an ext for your own channel, a plugin for a new Agent. Outside integrations reuse mature CLIs or libraries, placed behind APA's own generic contracts so
they can be replaced.

### Deployment and data

| Form | Fits | Limits |
| --- | --- | --- |
| Single local machine | You work on one computer | Listens on the local machine only by default. The clock pauses while the machine is off; missed recurring work only catches up the most recent run on wake |
| Always-on host or server | Access from several devices, a clock that never stops | Expose it through a VPN, a tunnel or a reverse proxy with HTTPS; host security is yours |
| Central APA + several Agent hosts | Agents on several machines | APA only starts processes on its own host; work on other hosts goes through delegation, dispatched remotely by an executor tool or reported by the Agent on that machine |

"Work does not stop when a session closes" depends on the APA service being online; to keep the clock running, put it on
an always-on host. Deployment samples (systemd, nginx, Caddy, tunnel, container, macOS LaunchAgent update script) are in
[`deploy/`](deploy/README.md).

- **Data.** All of APA's own state lives in one directory, `~/.apa` by default. Back up and restore with
  `apa backup create|verify|restore`; a snapshot is taken automatically before an upgrade. Source originals are kept in
  full; you can set retention days and delete permanently. Credentials of outside tools stay with those tools; on a new
  host you authenticate again.
- **Stack.** A single Go binary, a SQLite ledger, a React front end.
- **Model endpoints (optional).** A writing endpoint (OpenAI Chat Completions, OpenAI Responses, Anthropic Messages or
  the native Google Gemini protocol) and a judgment endpoint (the System One interface or a self-hosted classification
  service), local or remote. You choose how much source content may be sent to them (the outbound scope), and you can
  pause models at any time. Without them rules still work, and events rules cannot decide stay on the Sources page, where
  you can turn them into proposals by hand.
- **Extra dependencies.** Mail and calendar sources need mature open-source CLIs installed separately: himalaya and gog
  calendar; on macOS, mail, calendar and reminders sources use the apple-pim command-line tools.

## From message to done: a day with APA

Claire is an independent developer. She runs a side project (a trail-map app with Android beta testers), is having her
kitchen renovated, and handles the household paperwork. Her personal Agent is Hermes with the APA plugin, a coding agent
is registered as an executor, and APA runs on a small always-on machine at home. It is an ordinary Wednesday.

- **Overnight: work comes back, messages sort themselves.** The evening before, she handed the Android 15 crash in her
  app to the coding executor. It reproduces the crash, fixes it, adds a test and reports back at 02:40 with pull
  request #147; the crash item now waits for her review. Meanwhile twelve messages arrive: a contractor's quote, a
  water shut-off notice, an electricity bill, a newsletter, a tester's crash follow-up and the crash issue, a pull
  request from a new contributor, a dependency bump, the family group chat and three calendar entries. Sources pull
  mail, the calendar and the code repository; the family chat comes in through a short script. Rules screen first and
  the background Agent takes the rest. The quote and the two crash messages attach to the items they belong to, the
  newsletter and the dependency bump are set aside with a reason each, the shut-off notice goes into the brief, the
  calendar entries become timed items, and the bill, a car to book for a family trip and the pull request become
  proposals. Nothing pings her.
- **08:00 The brief.** The weekday brief lists three things for her to decide, the crash fix that came back overnight,
  three new proposals and today's plan. When she opens a session, Hermes starts from the same overview through the
  plugin, so she explains nothing.
- **08:05 For you to decide.** Three things wait: which kitchen quote to book, which insurer to renew the car with, and
  the crash fix to review before beta 1.3 ships on Thursday. She presses `2` on the kitchen card; the answer goes back
  to Hermes and the item moves on. She reads pull request #147 and accepts the fix. The insurance question she answers
  later from her phone through the Telegram channel.

  ![For you to decide: two questions with numbered options, and the crash fix to review](docs/screenshots/web-decisions.png)

- **11:00 Proposals.** She accepts the bill, which becomes an item due on 12 December, and leaves the car and the pull
  request for the evening. New proposals never trigger a reminder.
- **14:00 Hand the work out.** In the discussion of "Write release notes for 1.3" she writes "Draft the notes from PR
  #147 and the beta checklist" and mentions the coding executor. APA creates a child item, starts the executor, times it
  and collects its report, which comes back as a reply under her comment.
- **16:00 Follow-up.** The tile supplier promised a delivery date by Monday and has not sent it. APA judges it is time
  to nudge; the reminder arrives with her next conversation and she has Hermes send a follow-up.
- **17:30 Acting for her, and taking it back.** Claire has opened *Decide for me* to Hermes for the Household project
  only. Hermes answers a routine question for her, moving the dry-cleaning pickup to Saturday. The answer is marked as
  given by an Agent, she gets a separate reminder, and she withdraws it when she changes her mind. The insurance payment
  still waits for her: APA records the decision and does not pay for her.
- **22:00 Quiet hours.** Reminders wait until morning. Background runs keep working and stop to wait when they need her.
- **Any time: one workbench.** ⌘K jumps to any item; each item keeps its discussion, the messages that followed it and
  the work handed off from it; `apa why <id>` replays where something came from, which rules and judgments touched it
  and who decided.

  ![An item to review: the fix that came back as a sub-item, follow-up messages from the tester and the repository, and the two reports in the discussion](docs/screenshots/web-item.png)

That day Claire switched between no sessions and re-explained nothing; she answered a few concrete questions.

### The path of one item

```mermaid
sequenceDiagram
    autonumber
    participant S as Source
    participant K as APA
    actor U as You
    participant A as Agent or executor
    S->>K: Outside event (mail, calendar, repository, script)
    K->>K: Rules, then model judgment
    K-->>U: Proposal, without a reminder
    U->>K: Accept: an item with a deadline
    K->>A: Delegate to an executor
    A->>K: A decision is needed
    K-->>U: One concrete question
    U->>K: Answer
    K->>A: Work continues
    A->>K: Report with the result
    K-->>U: Done, replayable with apa why
```

1. A source brings in an outside event, for example an email.
2. Rules and a model judge whether it is worth looking at; if so, it becomes a proposal.
3. You accept it, and it becomes an item with a deadline.
4. Work on the item is delegated to an executor (a sub-agent, an outside CLI or a person); the executor reports back with
   the result, and the report is also recorded as progress on the original item.
5. When a decision is needed, the item is suspended and one concrete question is sent to you.
6. You answer and the work continues; the whole path can be replayed with `apa why <id>`.

## Documentation

- [User guide](docs/user/README.md): [quickstart](docs/user/quickstart.md),
  [install guide for Agents](docs/user/install-for-agents.md), [run tiers](docs/user/run-tiers.md),
  [security](docs/user/security.md), [upgrade](docs/user/upgrade.md), [troubleshooting](docs/user/troubleshooting.md),
  [changelog](docs/user/changelog.md).
- [Hermes plugins](plugins/hermes/README.md): what each plugin does and how to install it.
- [Design documents](docs/README.md): the [solution design](docs/solution-design.md) and its appendices.
- [`AGENTS.md`](AGENTS.md): rules for coding agents working in this repository.

## Contributing

The quickest way in is a plugin; none of these touch the kernel:

- **Agent harness adapters**
  ([`plugin:harness`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Aharness)): bring the full
  session plugin to [Claude Code (#568)](https://github.com/xiaohei-info/awesome-personal-agent/issues/568),
  [Codex CLI (#569)](https://github.com/xiaohei-info/awesome-personal-agent/issues/569) or
  [Pi (#570)](https://github.com/xiaohei-info/awesome-personal-agent/issues/570). The interface and research notes are
  in [Appendix A](docs/appendix-a-harness.md); the Hermes plugins are the reference.
- **Data sources** ([`plugin:source`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Asource)): a
  program in any language that prints JSON lines, for example
  [Todoist (#564)](https://github.com/xiaohei-info/awesome-personal-agent/issues/564) or
  [Linear (#565)](https://github.com/xiaohei-info/awesome-personal-agent/issues/565).
- **Notification channels**
  ([`plugin:channel`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Achannel)): a built-in
  connection or an ext that talks to APA over HTTP, for example
  [ntfy (#566)](https://github.com/xiaohei-info/awesome-personal-agent/issues/566) or
  [Slack webhooks (#567)](https://github.com/xiaohei-info/awesome-personal-agent/issues/567).
- **Capability packs**: declarative YAML and prompt templates under [`packs/`](packs/), no code.

Start with [`CONTRIBUTING.md`](CONTRIBUTING.md) for build and test commands, the pull request flow and a minimal source
script, or browse [`good first issue`](https://github.com/xiaohei-info/awesome-personal-agent/labels/good%20first%20issue)
and [`help wanted`](https://github.com/xiaohei-info/awesome-personal-agent/labels/help%20wanted). Questions and ideas are
welcome in [Discussions](https://github.com/xiaohei-info/awesome-personal-agent/discussions).

Commit messages follow Conventional Commits. Read [`AGENTS.md`](AGENTS.md) and the [design documents](docs/README.md)
before changing behavior: the design documents are authoritative, and behavior changes update `docs/` in the same change.

## License

[MIT](LICENSE)
