# APA plugins for Hermes

Seven Hermes plugins connect a Hermes Agent to APA. Install all seven; each directory's `README.md` has the details.

| Directory | Hermes plugin | What it does |
|---|---|---|
| `core` | `apa-core` | Adds APA's standing instructions to the system prompt and gives every terminal command the session identity |
| `tools` | `apa-tools` | The `apa` CLI as native Hermes tools, plus delegation records |
| `inject` | `apa-inject` | Injects the workbench overview at session start, then only what changed, before each message |
| `capture` | `apa-capture` | Sends finished conversation turns to APA as candidate items (the kernel decides what to keep) |
| `receipt` | `apa-receipt` | Records dispatches and forwards results of work Hermes hands to sub-agents or other agents |
| `wake` | `apa-wake` | Gateway only, optional: lets APA continue work in your main Hermes chat |
| `headless` | `apa-headless` | Submits how APA may start Hermes in the background; you allow it on the Web |

## Prerequisites

- APA is installed and running, and `apa doctor` reports no error-level findings
  ([install guide](../../docs/user/install-for-agents.md), steps 1–5).
- Hermes Agent v0.23.0 or later, run by the same account that runs `apa`.
- `apa` is on the `PATH` that the Hermes gateway sees (or set `APA_BIN` to its full path).
- The release package stays unpacked in a fixed place, for example `~/.local/share/apa/apa-<version>-<os>-<arch>`:
  the plugins are linked from it, not copied.

If you use a Hermes profile or a non-default `HERMES_HOME`, replace `~/.hermes` below with that directory.

## 1. Give Hermes a key

On the Web console, **Settings › Agents**:

1. If Hermes is not listed, choose **+ Connect a new program**, then **Edit directly**, paste the content of
   `plugins/hermes/headless/declaration.json`, and choose **Connect**.
2. Open **Hermes**. Under **Keys**, pick **The Agent itself** and **Inside APA**, then **Create key**. It is shown
   once.
3. In a terminal of the account that runs Hermes, paste the key when the command waits (then Enter and Ctrl-D):

   ```sh
   apa login --url http://127.0.0.1:7777 --token -
   ```

Check: `apa guide --template | tail -n 1` starts with `Your card:`.

If the Hermes gateway or a profile reads credentials from environment variables (for example in the file printed by
`hermes config env-path`, a systemd unit, or a shell profile) instead of `~/.apa/credentials.json`, expose:

```sh
APA_URL=http://127.0.0.1:7777
APA_TOKEN=<the key from step 1>
# Optional: set if `apa` is not on the gateway's PATH
# APA_BIN=/usr/local/bin/apa
```

## 2. Link and enable the plugins

```sh
APA_PKG=~/.local/share/apa/apa-<version>-<os>-<arch>    # the unpacked release package
mkdir -p ~/.hermes/plugins
for p in core tools inject capture receipt wake headless; do
  ln -sfn "$APA_PKG/plugins/hermes/$p" ~/.hermes/plugins/apa-$p
  hermes plugins enable apa-$p
done
```

Each `enable` prints `✓ Plugin apa-<name> enabled.`

If you only want headless background runs and do not need main-session wake/notices, you may leave `apa-wake` disabled;
`apa-headless` will report the missing wake items cleanly in `main_session.wake_missing`.

## 3. Pass the run identity through

Background runs that APA starts carry their own identity in `APA_RUN_CONTEXT` and `APA_RUN`. Hermes must pass both
to its tools:

```sh
hermes config get terminal.client_env_passthrough
hermes config set terminal.client_env_passthrough '[APA_RUN_CONTEXT, APA_RUN]'
```

`set` replaces the list. If `get` showed other names, include them in the list you set. Equivalently, in
`${HERMES_HOME:-$HOME/.hermes}/config.yaml` (or your active profile's `config.yaml`):

```yaml
terminal:
  client_env_passthrough: [APA_RUN_CONTEXT, APA_RUN]
```

Without both names, `apa-headless` refuses to submit, and runs fail closed instead of acting under the gateway's own key.

## 4. Optional: continue in your main chat

`apa-wake` lets APA continue work in your main Hermes chat instead of a separate background session. It needs, in
the file printed by `hermes config env-path` (or your Hermes profile `.env` / service environment):

```sh
APA_URL=http://127.0.0.1:7777
APA_TOKEN=<the key from step 1>
APA_WAKE_SESSION_KEY=<the Hermes session to continue in>
```

and:

```sh
hermes config set plugins.entries.apa-wake.allow_gateway_injection true
```

Or in `config.yaml`:

```yaml
plugins:
  entries:
    apa-wake:
      allow_gateway_injection: true
```

Without these, the plugin stays idle and the Web console lists what is missing.

## 5. Restart the gateway and allow background runs

```sh
hermes gateway restart
```

At start, `apa-headless` submits Hermes' launch declaration (`declaration.json`, `headless.check`, and live wake
readiness) via `apa declare -` (you can also trigger it inside a Hermes session with the `apa_declare_headless` tool).
On **Settings › Agents › Hermes**, choose **Review and allow**; if `apa-wake` is configured, you can also enable
**Continue in your chat**. Then open **Executors** and choose Hermes as your daily / main executor. From then on, APA
can start Hermes for delegated work, briefs and source handling, at the tool level its permission card allows.

## Check

- `hermes plugins list` shows the seven `apa-*` plugins as `enabled`.
- A new `hermes chat` session opens with the APA overview (the injection), and Hermes can call the `apa_*` tools.
- On **Settings › Agents**, Hermes reads **Ready**.
- From a terminal logged into APA (or with `APA_URL` and `APA_TOKEN` set):

  ```sh
  apa doctor          # Verifies kernel health, Agent declaration, and harness readiness
  apa executors       # Lists confirmed executors (Hermes should appear as startable)
  ```

## Upgrade

The plugins must match the `apa` version. Link them from a release package or a per-version install, never from a
source checkout: Hermes loads whatever the links point to, so links into a checkout change the plugins whenever the
checkout switches branches, without the binary changing.

After installing a new package, point the existing links at it (`install.sh --if-linked` re-points only the `apa-*`
links that exist and prints each one), then restart:

```sh
APA_PKG=~/.local/share/apa/apa-<new version>-<os>-<arch>
sh "$APA_PKG/plugins/hermes/install.sh" --if-linked
hermes gateway restart
```

On macOS, `deploy/launchd/update.sh` does this on every binary upgrade: it copies the build's `plugins/` to
`~/.local/share/apa/plugins/<version>-<short commit>/` (beside the install directory of `apa`), runs
`install.sh --if-linked` from there, records the switched links in `links` in the same parent directory, and keeps the
newest 3 installs for rollback. A host without the Hermes plugin links is left untouched.

Hermes reads plugins only when it starts: restart the gateway **and the Dashboard** after the links change, or they
keep running the old plugins. `apa doctor` warns (`host_plugins_stale` under `host_plugin`) when a recorded link does
not point to the plugins of the running `apa`, and prints the `install.sh --if-linked` command that fixes it.

The headless declaration names the plugin files by these links (`<Hermes home>/plugins/apa-tools/check.py`), not by
the version directory they point to, so re-pointing the links leaves it unchanged and the owner is not asked to allow
it again. If the declaration did change (a new plugin version declares something new), allow it again on the Web.

## Uninstall

```sh
for p in core tools inject capture receipt wake headless; do
  hermes plugins disable apa-$p
  rm ~/.hermes/plugins/apa-$p
done
hermes gateway restart
```

Then remove `APA_RUN_CONTEXT` and `APA_RUN` from `terminal.client_env_passthrough`, and void Hermes' key on the Web.

## Integration checklist

Lessons for building or reviewing a harness plugin: [Appendix A §A.7](../../docs/appendix-a-harness.md#a7-harness-integration-checklist-best-practices) ([中文](../../docs/appendix-a-harness-checklist.zh-CN.md)).
