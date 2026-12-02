# APA Alma Plugin

[中文](README.zh-CN.md)

Connects [Alma](https://alma.now) to APA with the native Alma plugin and headless runner in this directory. It covers what the [Hermes plugins](../hermes/README.md) cover.

## Prerequisites

- `apa` CLI installed on `PATH` (or set `APA_BIN=/path/to/apa`), and APA kernel running (`apa serve`).
- Alma desktop app / local server running (default `http://127.0.0.1:23001`) and Node.js 20+ on `PATH`.

## 1. Give Alma its own key and set `APA_URL` / `APA_TOKEN`

Do this first. Keys are only issued in the web console; there is no CLI command for it.

1. In APA Web open **Settings › Agents**. If Alma is not listed, choose **+ Connect a new program**, then **Edit directly**, paste the content of `headless/declaration.json`, and choose **Connect**.
2. Open **Alma**. Under **Keys**, pick **The Agent itself** and **Inside APA**, then **Create key**. It is shown once. Use a key issued for Alma, never another program's.
3. Put both variables in the environment of Alma's server (shell profile, `launchctl setenv`, or whatever starts Alma), then restart Alma:

```sh
export APA_URL="http://127.0.0.1:7777"          # Your APA kernel base URL
export APA_TOKEN="apa_your_agent_key_here"      # The key issued for Alma
# Optional: set if `apa` is not on Alma's PATH
# export APA_BIN="/usr/local/bin/apa"
# Optional: override Alma local API URL (default http://127.0.0.1:23001)
# export ALMA_API_URL="http://127.0.0.1:23001"
```

If either variable is missing, the key is refused, or `apa` cannot be run, the plugin says so in Alma: a warning notification at startup, and, when an `apa` call fails for that reason, one `[APA plugin]` note per conversation asking the Agent to tell you. Without the two variables, conversation capture and the startup declaration are off, and the `apa` CLI may fall back to a key saved by `apa login`, which may belong to someone else.

## What Is Included

| File / Directory | Role |
|---|---|
| `manifest.json` + `main.mjs` | Native Alma plugin (`id: "apa-alma"`). Registers APA tools and hooks on activation. |
| `lib/inject.mjs` | Per-message ledger injection (`chat.message.willSend` -> `apa context --session <threadId>~<ms> --scope cwd --format inject`): the full workbench on a thread's first message after startup and after a compaction, only changes otherwise; stale-instruction notice, `apa agents check`, and the first-message fallback for the standing instructions. |
| `lib/standing.mjs` | Keeps `apa guide --template` in a managed block of `~/.config/alma/USER.md`; also the cleanup command (`--remove`). |
| `lib/prefer_delegate.mjs` | Opt-in switch (`APA_ALMA_PREFER_DELEGATE=1`, **off by default**) to steer Alma coding work from `herdr` to `apa delegate --start` by prompt guidance only; no tool call is intercepted. |
| `lib/capture.mjs` | Human-turn conversation capture (`chat.message.didReceive` -> `POST /v1/capture` with `capture_schema: 1`, session and harness in the `X-APA-Session` / `X-APA-Harness` headers, dropping APA runs/notices locally; only the typed text is kept: the known host and plugin segments are cut out first, see [Conversation capture](#conversation-capture)) and per-run `<run_dir>/usage.json` accumulation. |
| `lib/receipt.mjs` | Dispatch & completion receipt capture (`tool.didExecute`, `chat.subagent.didComplete`): `apa dispatch add` on the `itm_` item named in the task (or `--assignee` + `--executor` when none), and `apa report --session <taskId> --outcome done|blocked` with evidence taken from the result. Runs only under the calling thread's identity. |
| `lib/tools.mjs`, `lib/tool_defs.mjs` | The 35 native `apa_*` tools ([table](#tools)) and `tool.willExecute` access gating. Each `apa_*` call carries its own one-time key naming the calling thread; a call whose thread is unknown is refused, never run with the host key. A `Bash` command in a background-run thread is started with that run's `APA_RUN_CONTEXT` (see [Background runs and the terminal](#background-runs-and-the-terminal)). Background runs get an allowlist per tier: `read` = the APA tools only; `edit`/`full` add files (`Read`, `Write`, `Edit`, `MultiEdit`, `EditHashline`, `NotebookEdit`, `Glob`, `Grep`) and terminal (`Bash`, `BashOutput`, `KillShell`, `run_script`); MCP, browser, `send_file`, `Skill`, `Task`, other plugins, `apa_wake_cli` and `apa_declare_headless` are refused in every tier. |
| `lib/dispatch.mjs`, `lib/materials.mjs` | Executor ids, handle shapes and resume hints for Alma's ways of delegating; targeted reads of a run's materials file. |
| `lib/run_context.mjs` | Per-thread `threadId -> APA_RUN_CONTEXT` binding store (under `${APA_ALMA_STATE_DIR:-~/.config/alma/apa-state}/bindings/`) for cross-thread credential isolation and fail-closed background runs. |
| `lib/wake.mjs` | Poller (delivery route chosen in the plugin settings, see [Wake delivery](#wake-delivery-choose-one)) (`GET /v1/deliveries/next`) that exchanges run credentials (`POST /v1/runs/{id}/credential`), routes wake/notice turns into Alma (`POST /api/personal/inbound` with `source: "apa"`, equivalent to `alma personal inbound --source apa`, or `POST /api/threads/<wakeThreadId>/send`), and exposes `apa_wake_cli`, usable only for a run this poller claimed, from the thread it woke, and never from a background run. |
| `headless/alma-headless-run` | Thin Node.js headless runner talking directly to Alma's local REST/WebSocket API (`localhost:23001`): thread create/resume, `threadId -> APA_RUN_CONTEXT` binding, structured JSON terminal output, fallback `usage.json`, and timeout/WebSocket `stop_generation` cancellation. |
| `headless/declaration.json` | Native APA harness declaration for Alma (`harness: "alma"`). |

## 2. Install the Plugin

From the directory containing this README (your APA repo `plugins/alma/`, the extracted release package `plugins/alma/`, or a version installed by `deploy/launchd/update.sh` under `~/.local/share/apa/plugins/<version>/alma/`):

```sh
sh install.sh
```

It creates `${ALMA_CONFIG_DIR:-$HOME/.config/alma}/plugins/apa-alma` as a **real directory** whose entries `manifest.json`, `main.mjs`, `lib` and `headless` are links into this directory (Alma skips a plugin directory that is itself a symlink; an older top-level `apa-alma` link is replaced), and links `${APA_ALMA_BIN_DIR:-$HOME/.local/bin}/alma-headless-run` to `headless/alma-headless-run`. Each link it sets is printed; restart Alma afterwards.

`install.sh --if-linked [<dir>]` only re-points links that already exist and does nothing on a host without them. On macOS, `deploy/launchd/update.sh` runs it for every upgrade, so the Alma plugin follows the kernel version; `apa doctor` warns when the links point elsewhere.

> The declaration the plugin submits (`apa_declare_headless` or `app.ready`) launches `alma-headless-run` through `~/.config/alma/plugins/apa-alma/headless/alma-headless-run` when that link leads to the running plugin, so the command is the same across upgrades and an upgrade does not ask you to confirm a new declaration. Otherwise it uses the plugin's own absolute path.

## 3. Settings

Alma **Settings › Plugins › APA for Alma**. Changes apply from the next message.

| Setting | Default | What it does |
|---|---|---|
| `standingInUserMd` | on | Keep the standing instructions in USER.md. Off: the block is removed and the instructions are prepended to each thread's first message instead. |
| `reinjectAfterCompaction` | on | Pull the full workbench again after Alma compacts a thread. |
| `preferDelegate` | off | Route coding work through APA (below). A value saved here wins over `APA_ALMA_PREFER_DELEGATE`. |

### Standing instructions in USER.md

Alma does not let plugins change the system prompt, but it puts `~/.config/alma/USER.md` into it. The plugin keeps the output of `apa guide --template` there, between two marker lines:

```markdown
<!-- apa-alma:begin -->
...
<!-- apa-alma:end -->
```

- Only the marker lines and what is between them are written; the rest of the file stays byte for byte. A new block is appended at the end, so your frontmatter stays first. A missing USER.md is created. Do not edit inside the block: it is overwritten.
- It is compared at startup and with every message, and rewritten (atomically, keeping the file mode and a symlink) only when the text differs, so a new APA version or template arrives by itself.
- It is written only when the kernel accepted the key. An unreachable kernel or a refused key keeps the block that is there.
- If the markers do not pair up, the file is not touched and the plugin logs a warning.
- While the block is there, no message repeats the instructions. When it cannot be written, they are prepended to the thread's first message once; which threads had them is recorded under `${APA_ALMA_STATE_DIR:-~/.config/alma/apa-state}/threads/`, so a restart does not repeat them.
- USER.md reaches every Alma conversation, group chats included.
- Limit: in a workspace that has its own `USER.md`, Alma uses that file instead of the global one, so those threads do not get the instructions. Turn `standingInUserMd` off if you work in such a workspace.

### What each message carries

- A thread's first message after Alma starts: the full workbench on a new context cursor, `--in-flight` (dispatches without a result), `--instruction <version>` (the kernel adds a notice when the plugin's standing-instruction version is stale; override with `APA_INSTRUCTION_VERSION`), and `apa agents check`, whose output is not injected.
- Later messages: only what changed.
- Alma adds these blocks to what is sent to the model; with Alma 0.4.1414 we did not find them saved in the thread history. The first-message form of the standing instructions may therefore last only one turn, which is why USER.md is the default.
- Alma does not tell the plugin a thread's workspace, so `--scope cwd` and `apa agents check` run against the Alma server's working directory.

### After a compaction

**This is a workaround that depends on an Alma internal.** When Alma compacts a thread it writes an archive under `~/.config/alma/compaction-archive/<threadId>/` (`0001-<time>.md`, ...). Before sending a message the plugin looks for a newer one and, if there is one, pulls the full workbench again (and repeats the first-message instructions when USER.md is not used). If a future Alma moves or renames these files, the plugin silently stops detecting compactions; nothing else breaks.

### Wake delivery: choose one

APA pushes (wakes, reminders, briefs) reach Alma only after you choose a route in the plugin settings. There is no default and no environment variable: while nothing is chosen the plugin reports it in the startup declaration and a warning, and the first push is failed with the reason, so it is never lost silently.

| `wakeMode` | What happens | Cost |
|---|---|---|
| `thread` (recommended) | The full text is sent straight to the main thread whose ID is in `wakeThreadId` (`POST /api/threads/<id>/send`). | None: the main session always receives the whole message. |
| `inbound` | Sent to Alma personal inbound (`source: "apa"`). Alma's triage model decides first. | If it judges *notify*, you get a one-line summary and the main session never sees the text, so a wake's follow-up is lost. |
| `off` | APA pushes are not received. | No proactive push. |
| `choose` (initial) | Nothing is delivered. | Pick one of the above. |

```
wakeMode: thread
wakeThreadId: <main thread ID>     # placeholder "<主会话线程ID>" until you replace it
```

`APA_ALMA_WAKE` and `APA_WAKE_THREAD_ID` are no longer read. `APA_URL` and `APA_TOKEN` are still required. The settings apply without restarting Alma, but the poller starts only if `APA_URL` and `APA_TOKEN` were set when the plugin loaded.

### Conversation capture

Alma and this plugin put segments around what you typed. Before a turn is reported, `lib/capture.mjs:stripInjected` cuts these out by fixed marker: `[How to talk here]` / `[Main conversation]` (the header and its `- ` lines), `[APA …]` blocks up to `[资料结束]` / `[End of material]` (ledger delta, follow-up message), `[Context: …]`, `[Message sent-at: …]`, `[System: Your last message told …]`, `EMOTION SYSTEM …` and `## Relevant Memories …`. A turn that is empty afterwards (a system-only turn) is not reported. A new Alma segment is captured as text until its marker is added to the list.

### Optional: Prefer `apa delegate --start` Over `herdr` (Default Off)

By default, `apa-alma` leaves Alma's built-in `herdr` coding rules untouched.

If you want Alma to route coding work through APA (`apa delegate --start`) instead of `herdr`, enable the opt-in switch via environment variable (or the plugin setting `preferDelegate`, which wins over the variable):

```sh
export APA_ALMA_PREFER_DELEGATE=1
```

When enabled, the plugin adds guidance (in the USER.md block, or else on a thread's first message) that overrides Alma's built-in "Coding work always goes to herdr" rule: coding tasks pick or create an APA `--parent` item and a startable `--assignee` executor, then launch via `apa delegate --start`. Alma does not let plugins rewrite its system prompt, so the built-in rule text itself stays.

The switch only guides the prompt. It does not block or rewrite any tool call: `alma herdr new` / `send` and the `herdr` skill keep working.

## 4. Enable the Plugin in Alma

1. Restart Alma (or refresh plugins via `POST http://127.0.0.1:23001/api/plugins/refresh`).
2. In Alma **Settings › Plugins**, verify **APA for Alma** (`apa-alma`) is enabled and its permissions (`tools:register`, `chat:read`, `chat:write`, `notifications`) are granted.

## 5. Declare & Confirm in APA Web

1. On Alma startup (`app.ready`), `apa-alma` automatically submits `declaration.json` (with the resolved `alma-headless-run` path and live wake readiness) via `apa declare -`.
   - You can also run the `apa_declare_headless` tool inside an Alma chat, or submit manually from the shell:
     ```sh
     apa declare plugins/alma/headless/declaration.json
     ```
2. Open APA Web → **Settings › Agents**, review the pending **Alma** declaration, and confirm it.
   - **Model choice (`overrides.model`).** The submitted declaration lists the models you can pick per executor: `ALMA_MODEL_CHOICES` (comma-separated, e.g. `magpie:claude-haiku-5-5,magpie:claude-opus-5-5`) or the plugin setting `modelChoices` when set; otherwise the enabled models of the enabled providers from Alma's `GET ${ALMA_API_URL:-http://127.0.0.1:23001}/api/providers`, as `<provider>:<model>`. Values outside `[A-Za-z0-9][A-Za-z0-9._:/@+-]*` are dropped. When Alma does not answer within 2 seconds the declaration has no model override. A changed model list is a new declaration to confirm; after confirming, choose the model on the executor in **Executors** (passed to `alma-headless-run --model`).
3. Open **Executors** in APA Web and select **Alma** as your daily / main executor.

## 6. Verify Setup

Run these read-only checks from a terminal with `APA_URL` and `APA_TOKEN` set:

```sh
apa doctor                       # Verifies kernel health, Agent declaration, and harness readiness
apa guide --template | tail -n 1 # Confirms connectivity and permission card (`Your card: ...`)
apa executors                    # Lists confirmed executors (Alma should appear as startable)
```

## Tools

The same 35 tools as the Hermes plugins, with the same names, parameters, descriptions and `apa` commands (`tests/parity.test.mjs` compares them with `plugins/hermes/tools`). As in Hermes, all of the ledger tools are available to an APA background run in every tool tier, `read` included; what a call may change is decided by the kernel from the key's permission card. "Decides" means it acts for the owner: it answers exit 23 unless the card allows it.

| Tool (Hermes and Alma) | `apa` command | Effect | In a background run |
|---|---|---|---|
| `apa_read_file` | local read (run and working directory) | read | yes |
| `apa_list_dir` | local read (run and working directory) | read | yes |
| `apa_item_list` | `item list` | read | yes |
| `apa_item_show` | `item show` | read | yes |
| `apa_item_thread` | `item thread` | read | yes |
| `apa_item_history` | `context --scope item` | read | yes |
| `apa_project_list` | `project list` | read | yes |
| `apa_project_show` | `project show` | read | yes |
| `apa_material_list` | `material list` | read | yes |
| `apa_material_show` | `material show` | read | yes |
| `apa_search` | `search` | read | yes |
| `apa_source_event` | `source event` | read | yes |
| `apa_reminder_list` | `reminder list` | read | yes |
| `apa_executors` | `executors` | read | yes |
| `apa_propose` | `propose` | write | yes |
| `apa_ask` | `ask` | write | yes |
| `apa_report` | `report` | write | yes |
| `apa_item_update` | `item update` | write | yes |
| `apa_item_comment` | `item comment` | write | yes |
| `apa_material_commit` | `material commit` | write | yes |
| `apa_delegate` | `delegate` | write | yes |
| `apa_dispatch` | `dispatch add / update / attach / untrack` | write | yes |
| `apa_source_propose` | `source propose` | write | yes |
| `apa_source_ignore` | `source ignore` | write | yes |
| `apa_source_remind` | `source remind` | write | yes |
| `apa_source_attach` | `source attach` | write | yes |
| `apa_decide` | `decide` | decides | yes |
| `apa_accept` | `accept` | decides | yes |
| `apa_dismiss` | `dismiss` | decides | yes |
| `apa_attach` | `attach` | decides | yes |
| `apa_proposals_apply` | `proposals apply` | decides | yes |
| `apa_item_transition` | `item transition` | decides when leaving a proposal, question or review | yes |
| `apa_reminder_read` | `reminder read` | decides | yes |
| `apa_declare_headless` | `declare -` | host setup | no |
| `apa_wake_cli` | any, as the wake run | wake turn | no |

Where Alma differs from Hermes:

- `apa_delegate` and `apa_dispatch` describe Alma's ways of delegating: `mech` is `alma_task` (with `agent`), `herdr` or `paseo`; handles are `{mech, host?, agent?, pane?, target?, agent_id?, profile?, provider?, model?}`.
- `apa_item_history` puts its resume hint under `alma`.
- `apa_declare_headless` and `apa_wake_cli` are refused in background runs.
- `apa_list_dir` returns `{name, type}` entries, and tool results carry `apa`'s output as text.
- There is no `apa_env` tool in either plugin: `apa_env` is the internal function that builds the environment of each `apa` call (`run_context`).

## Background runs and the terminal

Alma starts its `Bash` tool in the Alma server's environment, which carries the host's standing `APA_TOKEN` and `APA_SESSION`. So that an `apa` command typed in the terminal by an APA background run is written under the run's credential and not the host key, the plugin prefixes every `Bash` command of a thread bound to a run (`tool.willExecute`) with:

```sh
unset APA_TOKEN APA_URL APA_PROJECT APA_RUN_CREDENTIAL_FILE; export APA_RUN_CONTEXT=<run context file> APA_HARNESS=alma APA_SESSION=<threadId> APA_RUN=<run id>;
```

- Only the `Bash` call of that thread is changed, the Alma server's own environment is not. Ordinary chats are left as they are.
- If the run's context file is gone, the command is cancelled instead of running with the host key.
- The `apa_*` tools and the terminal therefore write under the same run credential; either works in a run.
- `run_script` is not rewritten (its arguments are not a shell line); a run that calls `apa` from a script should use the `apa_*` tools.

## Disable or Uninstall

Alma gives a plugin no way to tell "disabled" from "Alma is quitting", so disabling the plugin leaves the block in USER.md. Either turn `standingInUserMd` off and send one message before disabling, or disable the plugin and then remove the block:

```sh
node ~/.config/alma/plugins/apa-alma/lib/standing.mjs --remove
```

Set `ALMA_CONFIG_DIR` for this command if you set it for Alma. It removes only the managed block. To uninstall, run it first, then:

```sh
rm -r ~/.config/alma/plugins/apa-alma ~/.local/bin/alma-headless-run
rm -r ~/.config/alma/apa-state        # the plugin's own records
```

Then void Alma's key on the Web and remove `APA_URL` / `APA_TOKEN` from Alma's environment.

## Running Tests (Developers)

All tests use temporary directories and never touch `~/.apa/`, `~/.hermes/`, or `~/.config/alma/`. `real_kernel.test.mjs` builds `apa` from this repo (needs `web/dist`, or set `APA_TEST_BIN`) and runs a throwaway `apa serve` on a free loopback port to check capture and receipt calls against the real kernel and CLI:

```sh
go test ./plugins/alma/headless/...
node --test plugins/alma/tests/*.test.mjs
```

## Integration checklist

Lessons for building or reviewing a harness plugin: [Appendix A §A.7](../../docs/appendix-a-harness.md#a7-harness-integration-checklist-best-practices) ([中文](../../docs/appendix-a-harness-checklist.zh-CN.md)).
