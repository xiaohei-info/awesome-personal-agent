# APA Hermes Plugins

Step-by-step setup guide for connecting [Hermes Agent](https://github.com/NousResearch/hermes-agent) to APA using the 7 plugins in this directory.

No wrapper installer is required: symlink the plugins, enable them in Hermes, configure the environment and profile settings below, and confirm the declaration in APA Web.

## Prerequisites

- `apa` CLI installed on `PATH` (or set `APA_BIN=/path/to/apa`), and APA kernel running (`apa serve`).
- An APA key for this Agent, issued by you in APA Web under **Settings › Agents** (keys are only issued in the web console; there is no CLI command for it).
- Hermes Agent v0.23.0 or later (required for `register_system_prompt_section`, `register_session_env`, and `terminal.client_env_passthrough` per-session run context isolation).

## Included Plugins

| Directory | Plugin name | Role |
|---|---|---|
| `core/` | `apa-core` | Injects standing instructions (`apa guide --template`) into the system prompt and passes `APA_SESSION` / `APA_HARNESS=hermes` to terminal subprocesses. |
| `inject/` | `apa-inject` | Per-turn incremental ledger injection (`apa context --session <id> --scope cwd --format inject`) via `pre_llm_call`. |
| `capture/` | `apa-capture` | Captures verified human turns (`POST /capture` with `capture_schema: 1`, `speaker_role: "human"`, `origin_type: "external_chat"`) on `on_session_end`, dropping cron/system/APA echoes locally. |
| `receipt/` | `apa-receipt` | Automatically captures dispatch records (`apa dispatch add`) and completion reports (`apa report`) from tool and sub-agent calls. |
| `tools/` | `apa-tools` | Registers the `apa` toolset (`apa_propose`, `apa_ask`, `apa_decide`, `apa_delegate`, `apa_dispatch`, `apa_report`, read-tier file tools, etc.) with per-session `APA_RUN_CONTEXT` isolation. |
| `headless/` | `apa-headless` | Submits `declaration.json` (plus live wake readiness and `headless.check`) via `apa declare -` on gateway start and records per-run token usage into `<run_dir>/usage.json`. |
| `wake/` | `apa-wake` | Optional gateway loop that polls `GET /deliveries/next`, exchanges run credentials (`POST /runs/{id}/credential`), and injects wake/notice turns into the main session. |

## 1. Install (Symlink) Plugins

From the directory containing this README (either your APA repo `plugins/hermes/` or the extracted release package `plugins/hermes/`):

```sh
HERMES_PLUGINS_DIR="${HERMES_HOME:-$HOME/.hermes}/plugins"
mkdir -p "$HERMES_PLUGINS_DIR"

for name in core inject capture receipt tools headless wake; do
  ln -sfn "$PWD/$name" "$HERMES_PLUGINS_DIR/apa-$name"
done
```

## 2. Enable Plugins in Hermes

```sh
hermes plugins enable apa-core
hermes plugins enable apa-inject
hermes plugins enable apa-capture
hermes plugins enable apa-receipt
hermes plugins enable apa-tools
hermes plugins enable apa-headless
hermes plugins enable apa-wake
```

> If you only want headless background runs and do not need main-session wake/notices, you may leave `apa-wake` disabled; `apa-headless` will report the missing wake items cleanly in `main_session.wake_missing`.

## 3. Configure Environment Variables

Expose these variables to your Hermes gateway and CLI sessions (for example in your Hermes profile `.env`, systemd unit, or shell profile):

```sh
export APA_URL="http://127.0.0.1:7777"          # Your APA kernel base URL
export APA_TOKEN="apa_your_agent_key_here"      # The key issued in APA Web
# Optional: set if `apa` is not on the gateway's PATH
# export APA_BIN="/usr/local/bin/apa"
# Optional (only for apa-wake main-session wake/notices):
# export APA_WAKE_SESSION_KEY="your-hermes-main-session-key"
```

## 4. Configure Hermes Profile (`config.yaml`)

Edit `${HERMES_HOME:-$HOME/.hermes}/config.yaml` (or your active profile's `config.yaml`):

### Required: Per-Session Run Context Passthrough

From Hermes v0.23.0, `hermes chat --oneshot` runs through the shared gateway process. Add both `APA_RUN_CONTEXT` and `APA_RUN` so every APA background run carries its own isolated run credential instead of falling back to the gateway's standing token:

```yaml
terminal:
  client_env_passthrough: [APA_RUN_CONTEXT, APA_RUN]
```

> Without both entries, `apa_declare_headless` refuses to declare and background runs fail closed rather than using the gateway's own credentials.

### Optional: Allow Gateway Message Injection (for `apa-wake`)

If you enabled `apa-wake` and set `APA_WAKE_SESSION_KEY`, also allow the plugin to inject turns into the live gateway session:

```yaml
plugins:
  entries:
    apa-wake:
      allow_gateway_injection: true
```

## 5. Declare & Confirm in APA Web

1. Start or restart the Hermes gateway. On startup, `apa-headless` automatically submits `declaration.json` (plus `headless.check` and live `main_session` wake readiness) via `apa declare -`.
   - You can also trigger submission manually inside a Hermes session with the `apa_declare_headless` tool, or inspect `headless/declaration.json`.
2. Open APA Web → **Settings › Agents**, review the pending **Hermes** declaration, and confirm it.
   - If `apa-wake` is fully configured, you can also enable "Continue in your chat" on the Agent card or per rule.
3. Open **Executors** in APA Web and select Hermes as your daily / main executor.

## 6. Verify Setup

Run these read-only checks from a terminal with `APA_URL` and `APA_TOKEN` set:

```sh
apa doctor          # Verifies kernel health, Agent declaration, and harness readiness
apa agents check    # Verifies Agent connectivity and standing instructions
apa executors       # Lists confirmed executors (Hermes should appear as startable)
```

For per-plugin technical details, see the individual READMEs under `core/`, `inject/`, `capture/`, `receipt/`, `tools/`, `headless/`, and `wake/`.
