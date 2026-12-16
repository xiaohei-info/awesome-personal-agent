# APA plugin for Hermes

![APA for Hermes](assets/cover.png)

One Hermes plugin, named `apa`, connects a Hermes Agent to APA. It is self-contained (`plugin.yaml` + `__init__.py`
at this directory's root, a single `register(ctx)`), passes `hermes plugins validate`, and needs Hermes Agent
v0.23.0 or later.

| Part (directory) | What it does |
|---|---|
| `core` | Adds APA's standing instructions to the system prompt, and a one-line notice when Hermes has no APA key |
| `tools` | The `apa` CLI as 37 native Hermes tools (38 with `apa_declare_headless`), plus delegation records; the flow tools `apa_flow_start`, `apa_flow_report` (turn result on stdin to `apa flow report <turn> --file -`), `apa_flow_permit` and `apa_flow_show` among them. Hermes runs coordinator flow turns headless (Appendix A.4 confirms only the session-end hook), so a turn without a result is detected when its process exits |
| `inject` | Injects the workbench overview at session start, then only what changed, before each message |
| `receipt` | Records dispatches and forwards results of work Hermes hands to other agents through paseo (its own `delegate_task` sub-agents record their work themselves) |
| `wake` | Gateway only, optional: lets APA continue work in your main Hermes chat |
| `headless` | Submits how APA may start Hermes in the background; you allow it on the Web |
| `export` | Not a plugin part: `hermes-apa-export`, the daily review exporter, an APA source program that reads your Hermes sessions read-only (see [Daily review export](#daily-review-export)) |

Everything beyond the plugin's own code is disclosed here, in `plugin.yaml` and in each part's `README.md`:

- **External prerequisite:** the `apa` command-line client from an APA release and a running APA kernel. The plugin
  runs `apa` as a subprocess and talks to the kernel's HTTP API (`/deliveries/next`) with the same key; it
  contacts nothing else and ships no binaries.
- **Credentials:** the plugin holds none. It uses the Agent key you save with `apa login --as hermes --url <APA address> --token -`
  (issued in APA Web, **Settings › Agents**), stored by `apa` in `<APA_HOME>/keys/hermes.json` (mode 0600). Without that
  key every call is refused and Hermes tells you so in the session.
- **What leaves the machine:** only to your own APA kernel. The plugin sends no conversation turns; the daily review reads
  them once a day through the exporter, which you register as a source yourself.

## Prerequisites

- APA is installed and running, and `apa doctor` reports no error-level findings
  ([install guide](../../docs/user/install-for-agents.md), steps 1–5).
- Hermes Agent v0.23.0 or later, run by the same account that runs `apa`.
- `apa` is on the `PATH` that the Hermes gateway sees (or set `plugins.entries.apa.settings.apa_bin`, below).
- The release package stays unpacked in a fixed place, for example `~/.local/share/apa/apa-<version>-<os>-<arch>`:
  the plugin is linked from it, not copied.

If you use a Hermes profile or a non-default `HERMES_HOME`, replace `~/.hermes` below with that directory.

## 1. Give Hermes a key

On the Web console, **Settings › Agents**:

1. If Hermes is not listed, choose **+ Connect a new program**, then **Edit directly**, paste the content of
   `plugins/hermes/headless/declaration.json`, and choose **Connect**.
2. Open **Hermes**. Under **Keys**, pick **The Agent itself** and **Inside APA**, then **Create key**. It is shown
   once.
3. In a terminal of the account that runs Hermes, save it as Hermes' own key; paste it when the command waits (then
   Enter and Ctrl-D):

   ```sh
   apa login --as hermes --url http://127.0.0.1:7777 --token -
   ```

   It goes to `<APA_HOME>/keys/hermes.json` (mode 0600). Every call the plugins make names it (`apa --as hermes …`);
   nothing else is tried.
4. So that an `apa` the model runs in Hermes' terminal also uses this key, add one line to Hermes' `.env` (the file
   `hermes config env-path` prints):

   ```sh
   APA_AGENT=hermes
   ```

   It is a name, not a key or an address. Without it, a terminal `apa` uses the account's default login
   (`apa login` without `--as`).

Check: `apa --as hermes whoami` names `keys/hermes.json` and the Hermes Agent. `apa doctor` warns when an Agent with a confirmed declaration has no key issued, no key file on this host, or a key file holding another Agent's key. Until the key file is saved, every Hermes session gets a one-line `[APA plugin]` note in its system prompt asking the model to tell you, and the gateway log has a warning.

Hermes needs no other APA variable. The `apa` CLI refuses to run while `APA_URL` or `APA_TOKEN` is set (exit 2), so
remove them from Hermes' `.env`, service unit or shell profile if an older setup put them there.

The key name and the executable are plugin settings, in `${HERMES_HOME:-$HOME/.hermes}/config.yaml`; set them only if
the defaults (`hermes`, `apa` on `PATH`) do not fit:

```yaml
plugins:
  entries:
    apa:
      settings:
        agent: hermes            # the name given to `apa login --as`
        apa_bin: /usr/local/bin/apa
```

## 2. Link and enable the plugin

```sh
APA_PKG=~/.local/share/apa/apa-<version>-<os>-<arch>    # the unpacked release package
sh "$APA_PKG/plugins/hermes/install.sh"                 # links it as ~/.hermes/plugins/apa, and the exporter as ~/.local/bin/hermes-apa-export
hermes plugins enable apa
```

`enable` prints `✓ Plugin apa enabled.` To check the package against Hermes' admission gate first:
`hermes plugins validate "$APA_PKG/plugins/hermes"`.

Coming from the older seven-plugin layout (`apa-core`, `apa-tools`, …)? `install.sh` removes those links and sets the one
`apa` link; then move your settings from `plugins.entries.apa-core` / `apa-wake` to `plugins.entries.apa`, run
`hermes plugins enable apa` and `hermes plugins disable` for each old `apa-*` entry.

If you only want headless background runs and do not need main-session wake/notices, leave the wake settings unset;
the headless part reports the missing wake items cleanly in `main_session.wake_missing`.

## Daily review export

APA looks back over your conversations once a day instead of capturing them turn by turn (main document §9.3).
`export/hermes-apa-export` (Python 3, standard library only) is the source program for that. The plugin's declaration
names it (`conversation_export`: command `hermes-apa-export`, schedule `1h`, Appendix A.2), and `install.sh` links it
as `${APA_HERMES_BIN_DIR:-$HOME/.local/bin}/hermes-apa-export` (that directory must be on the APA service's `PATH`). Once
you have confirmed the Hermes declaration in **Settings › Agents**, APA automatically registers and enables
`src_hermes_conversations`, and its `conversation.window` events flow into the built-in **Daily conversation review**
on the **Schedules** page by default. To register it by hand instead, use **Sources › Advanced › Custom command source**
with the command `hermes-apa-export` (or `python3 <this directory>/export/hermes-apa-export`) and a schedule of at most
an hour. Each run reads `state.db` of Hermes'
home and of every profile read-only from the cursor on, and prints one `conversation.window` per session and stretch of
time, with the session id in the `Session-Id` header.

It reads `messages.content` (what was said), never `api_content` (what was sent to the model). It leaves out sessions
whose `sessions.source` is in `exclude_sources` (default `oneshot`, `cron`, `subagent`; a session without a source is
kept) and sessions the headless wrapper
marked as APA's own runs (`apa-state/headless/<session id>`); user rows whose `display_kind` is `internal_notification`,
`process_complete` or `steer`, compaction summaries, and turns that start with one of `drop_prefixes` (system and APA
background prompts), with the assistant answers to those left-out turns; tool rows and reasoning. Each turn keeps only
its last assistant message, and a long one keeps its
beginning and end (`assistant_chars`, default 400); a window holds at most `max_items` (40) messages and `max_chars`
(24000) characters. APA's own injected blocks are removed by the kernel when it records the window. Settings go in the
source's `config`: `home` (default `~/.hermes`), `backfill_hours` (first run, default 24), `settle_minutes` (default 5),
`assistant_chars`, `max_items`, `max_chars`, `exclude_sources`, `drop_prefixes`.

## 3. Optional: continue in your main chat

The wake part lets APA continue work in your main Hermes chat instead of a separate background session. It uses Hermes'
key from step 1 and needs two settings:

```sh
hermes config set plugins.entries.apa.settings.session_key '<the Hermes session to continue in>'
hermes config set plugins.entries.apa.allow_gateway_injection true
```

Or in `config.yaml`:

```yaml
plugins:
  entries:
    apa:
      allow_gateway_injection: true
      settings:
        session_key: <the Hermes session to continue in>
```

Without these, the plugin stays idle and the Web console lists what is missing.

## 4. Restart the gateway and allow background runs

```sh
hermes gateway restart
```

At start, the headless part submits Hermes' launch declaration (`declaration.json` with its command run through the
plugin's `run.py` wrapper, `headless.check`, and live wake readiness) via `apa declare -` (you can also trigger it inside a Hermes session with the `apa_declare_headless` tool).
On **Settings › Agents › Hermes**, choose **Review and allow**; if wake is configured, you can also enable
**Continue in your chat**. Then open **Executors** and choose Hermes as your daily / main executor. From then on, APA
can start Hermes for delegated work, briefs and source handling, at the tool level its permission card allows.

## Check

- `hermes plugins list` shows `apa` as `enabled`.
- A new `hermes chat` session opens with the APA overview (the injection), and Hermes can call the `apa_*` tools.
- On **Settings › Agents**, Hermes reads **Ready**.
- From a terminal logged into APA:

  ```sh
  apa doctor          # Verifies kernel health, Agent declaration, and harness readiness
  apa executors       # Lists confirmed executors (Hermes should appear as startable)
  ```

## Upgrade

The plugin must match the `apa` version. Link it from a release package or a per-version install, never from a
source checkout: Hermes loads whatever the link points to, so a link into a checkout changes the plugin whenever the
checkout switches branches, without the binary changing.

After installing a new package, point the existing link at it (`install.sh --if-linked` re-points the `apa` link when
there is one, and prints it), then restart:

```sh
APA_PKG=~/.local/share/apa/apa-<new version>-<os>-<arch>
sh "$APA_PKG/plugins/hermes/install.sh" --if-linked
hermes gateway restart
```

On macOS, `deploy/launchd/update.sh` does this on every binary upgrade: it copies the build's `plugins/` to
`~/.local/share/apa/plugins/<version>-<short commit>/` (beside the install directory of `apa`), runs
`install.sh --if-linked` from there, records the switched links in `links` in the same parent directory, and keeps the
newest 3 installs for rollback. A host without the Hermes plugin links is left untouched.

Hermes reads plugins only when it starts: restart the gateway **and the Dashboard** after the link changes, or they
keep running the old plugin. `apa doctor` warns (`host_plugins_stale` under `host_plugin`) when a recorded link does
not point to the plugin of the running `apa`, and prints the `install.sh --if-linked` command that fixes it.

The headless declaration names the plugin files by that link (`<Hermes home>/plugins/apa/tools/check.py`,
`<Hermes home>/plugins/apa/headless/run.py`), not by
the version directory it points to, so re-pointing the link leaves it unchanged and the owner is not asked to allow
it again. If the declaration did change (a new plugin version declares something new), allow it again on the Web.

## Uninstall

```sh
hermes plugins disable apa
rm ~/.hermes/plugins/apa ~/.local/bin/hermes-apa-export
hermes gateway restart
```

Then remove `APA_AGENT=hermes` from Hermes' `.env`, delete `<APA_HOME>/keys/hermes.json`, and void Hermes' key on the Web.

## Integration checklist

Lessons for building or reviewing a harness plugin: [Appendix A §A.7](../../docs/appendix-a-harness.md#a7-harness-integration-checklist-best-practices) ([中文](../../docs/appendix-a-harness-checklist.zh-CN.md)).
