# APA plugins for Hermes

Seven Hermes plugins connect a Hermes Agent to APA. Install all seven; each directory's `README.md` has the details.

| Directory | Hermes plugin | What it does |
|---|---|---|
| `core` | `apa-core` | Adds APA's standing instructions to the system prompt; its settings name the key and `apa` executable all seven use |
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
- `apa` is on the `PATH` that the Hermes gateway sees (or set `plugins.entries.apa-core.settings.apa_bin`, below).
- The release package stays unpacked in a fixed place, for example `~/.local/share/apa/apa-<version>-<os>-<arch>`:
  the plugins are linked from it, not copied.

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
    apa-core:
      settings:
        agent: hermes            # the name given to `apa login --as`
        apa_bin: /usr/local/bin/apa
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

## 3. Optional: continue in your main chat

`apa-wake` lets APA continue work in your main Hermes chat instead of a separate background session. It uses Hermes'
key from step 1 and needs two settings:

```sh
hermes config set plugins.entries.apa-wake.settings.session_key '<the Hermes session to continue in>'
hermes config set plugins.entries.apa-wake.allow_gateway_injection true
```

Or in `config.yaml`:

```yaml
plugins:
  entries:
    apa-wake:
      allow_gateway_injection: true
      settings:
        session_key: <the Hermes session to continue in>
```

Without these, the plugin stays idle and the Web console lists what is missing.

## 4. Restart the gateway and allow background runs

```sh
hermes gateway restart
```

At start, `apa-headless` submits Hermes' launch declaration (`declaration.json` with its command run through the
plugin's `run.py` wrapper, `headless.check`, and live wake readiness) via `apa declare -` (you can also trigger it inside a Hermes session with the `apa_declare_headless` tool).
On **Settings › Agents › Hermes**, choose **Review and allow**; if `apa-wake` is configured, you can also enable
**Continue in your chat**. Then open **Executors** and choose Hermes as your daily / main executor. From then on, APA
can start Hermes for delegated work, briefs and source handling, at the tool level its permission card allows.

## Check

- `hermes plugins list` shows the seven `apa-*` plugins as `enabled`.
- A new `hermes chat` session opens with the APA overview (the injection), and Hermes can call the `apa_*` tools.
- On **Settings › Agents**, Hermes reads **Ready**.
- From a terminal logged into APA:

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

The headless declaration names the plugin files by these links (`<Hermes home>/plugins/apa-tools/check.py`,
`<Hermes home>/plugins/apa-headless/run.py`), not by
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

Then remove `APA_AGENT=hermes` from Hermes' `.env`, delete `<APA_HOME>/keys/hermes.json`, and void Hermes' key on the Web.

## Integration checklist

Lessons for building or reviewing a harness plugin: [Appendix A §A.7](../../docs/appendix-a-harness.md#a7-harness-integration-checklist-best-practices) ([中文](../../docs/appendix-a-harness-checklist.zh-CN.md)).
