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
| `lib/prefer_delegate.mjs` | Opt-in switch (`APA_ALMA_PREFER_DELEGATE=1`, **off by default**) to steer Alma coding work from `herdr` to `apa delegate --start` via guidance and hard interception (`tool.willExecute`) of commands that actually run `alma herdr new` / `send` (shell-parsed, not text matching). |
| `lib/capture.mjs` | Human-turn conversation capture (`chat.message.didReceive` -> `POST /v1/capture` with `capture_schema: 1`, session and harness in the `X-APA-Session` / `X-APA-Harness` headers, dropping APA runs/notices locally) and per-run `<run_dir>/usage.json` accumulation. |
| `lib/receipt.mjs` | Dispatch & completion receipt capture (`tool.didExecute`, `chat.subagent.didComplete`): `apa dispatch add` on the `itm_` item named in the task (or `--assignee` + `--executor` when none), and `apa report --session <taskId> --outcome done|blocked` with evidence taken from the result. Runs only under the calling thread's identity. |
| `lib/tools.mjs`, `lib/tool_defs.mjs` | The 35 native `apa_*` tools ([table](#tools)) and `tool.willExecute` access gating. Each `apa_*` call carries its own one-time key naming the calling thread; a call whose thread is unknown is refused, never run with the host key. Background runs get an allowlist per tier: `read` = the APA tools only; `edit`/`full` add files (`Read`, `Write`, `Edit`, `MultiEdit`, `EditHashline`, `NotebookEdit`, `Glob`, `Grep`) and terminal (`Bash`, `BashOutput`, `KillShell`, `run_script`); MCP, browser, `send_file`, `Skill`, `Task`, other plugins, `apa_wake_cli` and `apa_declare_headless` are refused in every tier. |
| `lib/dispatch.mjs`, `lib/materials.mjs` | Executor ids, handle shapes and resume hints for Alma's ways of delegating; targeted reads of a run's materials file. |
| `lib/run_context.mjs` | Per-thread `threadId -> APA_RUN_CONTEXT` binding store (under `${APA_ALMA_STATE_DIR:-~/.config/alma/apa-state}/bindings/`) for cross-thread credential isolation and fail-closed background runs. |
| `lib/wake.mjs` | Opt-in poller (`GET /v1/deliveries/next`) that exchanges run credentials (`POST /v1/runs/{id}/credential`), routes wake/notice turns into Alma (`POST /api/personal/inbound` with `source: "apa"`, equivalent to `alma personal inbound --source apa`, or `POST /api/threads/<APA_WAKE_THREAD_ID>/send`), and exposes `apa_wake_cli`, usable only for a run this poller claimed, from the thread it woke, and never from a background run. |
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

### Optional: Enable Proactive Wake / Notices

To allow APA to wake Alma's main conversation or push proactive notices:

```sh
# Route through Alma Personal Agent inbound (`source: "apa"`, same as `alma personal inbound --source apa`):
export APA_ALMA_WAKE=1

# Or target a specific Alma thread directly:
# export APA_WAKE_THREAD_ID="your-alma-thread-id"
```

### Optional: Prefer `apa delegate --start` Over `herdr` (Default Off)

By default, `apa-alma` leaves Alma's built-in `herdr` coding rules untouched and does not intercept `alma herdr` or the `herdr` skill.

If you want Alma to route coding work through APA (`apa delegate --start`) instead of `herdr`, enable the opt-in switch via environment variable (or the plugin setting `preferDelegate`, which wins over the variable):

```sh
export APA_ALMA_PREFER_DELEGATE=1
```

When enabled:
- **Soft guidance (in the USER.md block, or else on a thread's first message)**: guidance that overrides Alma's built-in "Coding work always goes to herdr" rule so coding tasks pick or create an APA `--parent` item and a startable `--assignee` executor, then launch via `apa delegate --start`. Alma does not let plugins rewrite its system prompt, so the built-in rule text itself stays.
- **Hard interception (`tool.willExecute`)**: cancels `Bash` calls that actually run `alma herdr new` / `alma herdr send` and `Skill` calls loading `herdr`, returning a clear guidance message pointing to `apa delegate --start` (without rewriting command arguments).

How a `Bash` command is judged:

- The command is shell-tokenized and split into simple commands at `;` `&&` `||` `|` `&` and newlines, and inside `( )` subshells, `{ }` groups, `$( )` (also inside double quotes), backticks and `<( )`.
- A simple command matches only when its program words are `alma herdr new` or `alma herdr send` (`alma` may be a path), after any leading `NAME=value` assignments, `env` (with options and assignments), `command`, `sudo`, `exec` and `nohup` (with options) prefixes, and shell keywords such as `if` / `then` / `do`.
- Strings handed to `bash` / `sh` / `zsh` (and `dash` / `ksh`) `-c`, and the arguments of `eval`, are parsed again the same way, so a real call nested there is still blocked.
- Text that is only an argument never matches: quoted strings, `alma personal dispatch "..."`, `apa item add --body "..."`, `echo ...`, `git commit -m "..."`, `grep "alma herdr new"`, heredoc bodies and `#` comments.
- A command that cannot be parsed (unbalanced quotes, unclosed `$(`, backtick or `(`) is let through, never blocked.
- Other `alma herdr` subcommands (`workspaces`, `list`, `read`, ...) and `command -v alma` are not blocked.

Known gaps (not blocked): calls made from a script file or another program (`bash run.sh`, `python -c`, `xargs`, `timeout`, `find -exec`, Makefiles), commands assembled at run time (`$cmd`, `alma herdr "$sub"`, aliases, functions), heredocs fed to a shell (`bash <<EOF`), and `alma` global options placed before `herdr`.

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
