# APA Alma Plugin

Step-by-step setup guide for connecting [Alma](https://alma.now) to APA using the native Alma plugin and headless runner in this directory.

No wrapper installer is required: symlink this directory into `~/.config/alma/plugins/apa-alma`, put `alma-headless-run` on `PATH` (or let `apa_declare_headless` submit its absolute path), set the APA environment variables, and confirm the declaration in APA Web.

## Prerequisites

- `apa` CLI installed on `PATH` (or set `APA_BIN=/path/to/apa`), and APA kernel running (`apa serve`).
- An APA key for this Agent, issued by you in APA Web under **Settings › Agents** (keys are only issued in the web console; there is no CLI command for it).
- Alma desktop app / local server running (default `http://127.0.0.1:23001`) and Node.js 20+ on `PATH`.

## What Is Included

| File / Directory | Role |
|---|---|
| `manifest.json` + `main.mjs` | Native Alma plugin (`id: "apa-alma"`). Registers APA tools and hooks on activation. |
| `lib/inject.mjs` | Standing instructions (`apa guide --template`, prepended to the first turn of each thread; Alma does not emit `chat.system.transform` to plugins) and per-turn incremental ledger injection (`chat.message.willSend` -> `apa context --session <threadId> --scope cwd --format inject`). |
| `lib/prefer_delegate.mjs` | Opt-in switch (`APA_ALMA_PREFER_DELEGATE=1`, **off by default**) to steer Alma coding work from `herdr` to `apa delegate --start` via first-turn guidance and hard interception (`tool.willExecute`). |
| `lib/capture.mjs` | Human-turn conversation capture (`chat.message.didReceive` -> `POST /v1/capture` with `capture_schema: 1`, session and harness in the `X-APA-Session` / `X-APA-Harness` headers, dropping APA runs/notices locally) and per-run `<run_dir>/usage.json` accumulation. |
| `lib/receipt.mjs` | Dispatch & completion receipt capture (`tool.didExecute`, `chat.subagent.didComplete`): `apa dispatch add` on the `itm_` item named in the task (or `--assignee` + `--executor` when none), and `apa report --session <taskId> --outcome done|blocked` with evidence taken from the result. Runs only under the calling thread's identity. |
| `lib/tools.mjs` | Native `apa_*` tools (`apa_propose`, `apa_ask`, `apa_decide`, `apa_accept`, `apa_dismiss`, `apa_executors`, `apa_delegate`, `apa_report`, `apa_attach`, `apa_proposals_apply`, `apa_item_comment`, `apa_item_thread`, `apa_dispatch`, `apa_item_history`, `apa_read_file`, `apa_list_dir`, `apa_item_update`, `apa_material_commit`, `apa_declare_headless`, `apa_wake_cli`) and `tool.willExecute` access gating. Each `apa_*` call carries its own one-time key naming the calling thread; a call whose thread is unknown is refused, never run with the host key. Background runs get an allowlist per tier: `read` = the APA tools only; `edit`/`full` add files (`Read`, `Write`, `Edit`, `MultiEdit`, `EditHashline`, `NotebookEdit`, `Glob`, `Grep`) and terminal (`Bash`, `BashOutput`, `KillShell`, `run_script`); MCP, browser, `send_file`, `Skill`, `Task`, other plugins, `apa_wake_cli` and `apa_declare_headless` are refused in every tier. |
| `lib/run_context.mjs` | Per-thread `threadId -> APA_RUN_CONTEXT` binding store (under `${APA_ALMA_STATE_DIR:-~/.config/alma/apa-state}/bindings/`) for cross-thread credential isolation and fail-closed background runs. |
| `lib/wake.mjs` | Opt-in poller (`GET /v1/deliveries/next`) that exchanges run credentials (`POST /v1/runs/{id}/credential`), routes wake/notice turns into Alma (`POST /api/personal/inbound` with `source: "apa"`, equivalent to `alma personal inbound --source apa`, or `POST /api/threads/<APA_WAKE_THREAD_ID>/send`), and exposes `apa_wake_cli`, usable only for a run this poller claimed, from the thread it woke, and never from a background run. |
| `headless/alma-headless-run` | Thin Node.js headless runner talking directly to Alma's local REST/WebSocket API (`localhost:23001`): thread create/resume, `threadId -> APA_RUN_CONTEXT` binding, structured JSON terminal output, fallback `usage.json`, and timeout/WebSocket `stop_generation` cancellation. |
| `headless/declaration.json` | Native APA harness declaration for Alma (`harness: "alma"`). |

## 1. Install (Symlink) the Plugin

From the directory containing this README (either your APA repo `plugins/alma/` or the extracted release package `plugins/alma/`):

```sh
ALMA_PLUGINS_DIR="${ALMA_CONFIG_DIR:-$HOME/.config/alma}/plugins"
mkdir -p "$ALMA_PLUGINS_DIR"
ln -sfn "$PWD" "$ALMA_PLUGINS_DIR/apa-alma"
```

Optionally symlink `headless/alma-headless-run` onto your `PATH` (for example `/usr/local/bin` or `~/.local/bin`):

```sh
ln -sfn "$PWD/headless/alma-headless-run" "$HOME/.local/bin/alma-headless-run"
```

> When you submit the declaration via the plugin (`apa_declare_headless` or `app.ready`), the plugin automatically resolves `headless/alma-headless-run` to its absolute path so APA can launch it even if `~/.local/bin` is not on the kernel's `PATH`.

## 2. Configure Environment Variables

Expose these variables to Alma's server environment (e.g. shell profile / launchctl / Alma startup environment):

```sh
export APA_URL="http://127.0.0.1:7777"          # Your APA kernel base URL
export APA_TOKEN="apa_your_agent_key_here"      # The key issued in APA Web
# Optional: set if `apa` is not on Alma's PATH
# export APA_BIN="/usr/local/bin/apa"
# Optional: override Alma local API URL (default http://127.0.0.1:23001)
# export ALMA_API_URL="http://127.0.0.1:23001"
```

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

If you want Alma to route coding work through APA (`apa delegate --start`) instead of `herdr`, enable the opt-in switch via environment variable (or plugin config `{ "preferDelegate": true }`):

```sh
export APA_ALMA_PREFER_DELEGATE=1
```

When enabled:
- **Soft guidance (first turn of each thread)**: guidance that overrides Alma's built-in "Coding work always goes to herdr" rule so coding tasks pick or create an APA `--parent` item and a startable `--assignee` executor, then launch via `apa delegate --start`. Alma does not let plugins rewrite its system prompt, so the built-in rule text itself stays.
- **Hard interception (`tool.willExecute`)**: cancels `Bash` calls invoking `alma herdr new` / `alma herdr send` and `Skill` calls loading `herdr`, returning a clear guidance message pointing to `apa delegate --start` (without rewriting command arguments).

## 3. Enable the Plugin in Alma

1. Restart Alma (or refresh plugins via `POST http://127.0.0.1:23001/api/plugins/refresh`).
2. In Alma **Settings › Plugins**, verify **APA for Alma** (`apa-alma`) is enabled and its permissions (`tools:register`, `chat:read`, `chat:write`, `notifications`) are granted.

## 4. Declare & Confirm in APA Web

1. On Alma startup (`app.ready`), `apa-alma` automatically submits `declaration.json` (with the resolved `alma-headless-run` path and live wake readiness) via `apa declare -`.
   - You can also run the `apa_declare_headless` tool inside an Alma chat, or submit manually from the shell:
     ```sh
     apa declare plugins/alma/headless/declaration.json
     ```
2. Open APA Web → **Settings › Agents**, review the pending **Alma** declaration, and confirm it.
3. Open **Executors** in APA Web and select **Alma** as your daily / main executor.

## 5. Verify Setup

Run these read-only checks from a terminal with `APA_URL` and `APA_TOKEN` set:

```sh
apa doctor                       # Verifies kernel health, Agent declaration, and harness readiness
apa guide --template | tail -n 1 # Confirms connectivity and permission card (`Your card: ...`)
apa executors                    # Lists confirmed executors (Alma should appear as startable)
```

## Running Tests (Developers)

All tests use temporary directories and never touch `~/.apa/`, `~/.hermes/`, or `~/.config/alma/`. `real_kernel.test.mjs` builds `apa` from this repo (needs `web/dist`, or set `APA_TEST_BIN`) and runs a throwaway `apa serve` on a free loopback port to check capture and receipt calls against the real kernel and CLI:

```sh
go test ./plugins/alma/headless/...
node --test plugins/alma/tests/*.test.mjs
```
