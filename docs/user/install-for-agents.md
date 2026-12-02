# Installing APA: a guide for your Agent

Chinese version: [简体中文](install-for-agents.zh-CN.md)

This page is written for an Agent (Claude Code, Codex CLI, Hermes, Pi or any other command-line Agent) that a person
has asked to install APA. A person can hand it over with one sentence:

> Install APA for me by following
> https://raw.githubusercontent.com/xiaohei-info/awesome-personal-agent/main/docs/user/install-for-agents.md

You are installing APA for your user. APA (Awesome Personal Agent) is a self-hosted workbench behind their personal
Agent: one ledger of projects, items and decisions, a clock that follows things up, and a queue of decisions that only
the user makes. It is a single binary (`apa`) with a Web console; you will work with it through the same `apa` CLI.

Supported platforms: macOS and Linux on x86-64 or arm64.

## Ground rules

- **Never invent, store or repeat the Web password.** The user types it themselves (step 4).
- **Never print or store a key in your transcript.** The user pastes it into a command they run (step 6). If a key
  appears in your conversation anyway, tell the user to void it in the Web console and create a new one.
- **Stop and hand over at the steps marked "User".** Only the user can set the password, sign in to the Web console,
  connect an Agent and create its key, set its permission card, and allow APA to start it in the background. APA
  enforces this: the CLI answers those requests with exit code 20.
- Use the default data directory `~/.apa` unless the user asks otherwise. If you set `APA_HOME`, use the same value in
  every later step and in the service definition.
- Do not stop or replace an APA that is already running. If `apa version` already works and `~/.apa/ledger.db` exists,
  this is an upgrade: follow [upgrade.md](upgrade.md) instead.
- Every step below has a success check. If a check fails, stop, show the user the error, and look it up in
  [troubleshooting.md](troubleshooting.md).

## 1. Detect the platform

```sh
REPO=xiaohei-info/awesome-personal-agent
TAG=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p')
VER=${TAG#v}
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in x86_64|amd64) ARCH=amd64 ;; arm64|aarch64) ARCH=arm64 ;; *) echo "unsupported CPU: $(uname -m)"; exit 1 ;; esac
PKG="apa-$VER-$OS-$ARCH"
echo "$PKG"
```

Success: it prints a name such as `apa-0.2.0-darwin-arm64` or `apa-0.2.0-linux-amd64`. `OS` must be `darwin` or
`linux`; on anything else, stop and tell the user that only macOS and Linux are packaged (other platforms build from
source, see the [README](../../README.md#manual-installation)).

## 2. Download and verify

Keep the unpacked package: the Hermes and Alma plugins, source programs and deployment samples are used from it later.

```sh
mkdir -p ~/.local/share/apa && cd ~/.local/share/apa
curl -fsSLO "https://github.com/$REPO/releases/download/$TAG/$PKG.tar.gz"
curl -fsSLO "https://github.com/$REPO/releases/download/$TAG/SHA256SUMS"
if command -v sha256sum >/dev/null 2>&1; then SHA="sha256sum"; else SHA="shasum -a 256"; fi
grep " $PKG.tar.gz\$" SHA256SUMS | $SHA -c -
tar -xzf "$PKG.tar.gz"
(cd "$PKG" && $SHA -c SHA256SUMS | grep -v ': OK$' || echo "all files OK")
```

There are two hash lists:

- The release's `SHA256SUMS` lists every platform's archive. Check only the line for the archive you downloaded, as
  above; running `-c` on the whole file reports the other platforms as missing.
- The `SHA256SUMS` inside the package lists every file in it.

Success: the first check prints `apa-<version>-<os>-<arch>.tar.gz: OK` and the second prints `all files OK`. Any
`FAILED` line means the download is damaged or altered: delete it and stop.

## 3. Put `apa` on the PATH

```sh
mkdir -p ~/.local/bin
cp "$PKG/bin/apa" ~/.local/bin/apa
command -v apa || echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.profile   # ask the user which shell profile to use
~/.local/bin/apa version
```

Success: `apa version` prints JSON with `"version"`, `"commit"` and the data-structure and protocol versions.
`~/.local/bin/apa` is also the path the macOS update script expects ([upgrade.md](upgrade.md)).

## 4. Initialize (user)

`apa init` creates `~/.apa` and asks for the Web console password twice (at least 12 characters, not echoed). Ask the
user to run it in their own terminal:

```sh
apa init
```

Wait until they confirm it printed `"ok":true`. Then check, without reading any secret:

```sh
test -f ~/.apa/config.yaml && test -f ~/.apa/ledger.db && echo initialized
grep '^listen:' ~/.apa/config.yaml
```

Success: `initialized`, and `listen: 127.0.0.1:7777`. If port 7777 is already taken on this machine
(`lsof -nP -iTCP:7777 -sTCP:LISTEN` prints a process), change the `listen:` line to another loopback port and use that
port below.

APA listens on this machine only. Reaching it from a phone or another computer needs HTTPS and a `public_url`; leave
that for later and point the user to [security.md](security.md).

## 5. Run APA in the background

APA's clock only runs while `apa serve` runs, so install it as a service.

**macOS (LaunchAgent):**

```sh
cat > ~/Library/LaunchAgents/info.xiaohei.apa.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>info.xiaohei.apa</string>
  <key>ProgramArguments</key>
  <array><string>$HOME/.local/bin/apa</string><string>serve</string></array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>APA_HOME</key><string>$HOME/.apa</string>
    <key>PATH</key><string>$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>WorkingDirectory</key><string>$HOME/.apa</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$HOME/.apa/logs/serve.log</string>
  <key>StandardErrorPath</key><string>$HOME/.apa/logs/serve.log</string>
</dict>
</plist>
EOF
plutil -lint ~/Library/LaunchAgents/info.xiaohei.apa.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/info.xiaohei.apa.plist
```

The label `info.xiaohei.apa` is the one the update script uses by default. The `PATH` entry is what source programs
(mail and calendar tools) will find.

**Linux (systemd user service):**

```sh
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/apa.service <<EOF
[Unit]
Description=Awesome Personal Agent (apa serve)

[Service]
Environment=APA_HOME=$HOME/.apa
ExecStart=$HOME/.local/bin/apa serve
Restart=on-failure
KillSignal=SIGTERM

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now apa
loginctl enable-linger "$USER"   # keep it running after the user logs out; ask the user first
```

For a system-wide service under a dedicated account, use `deploy/systemd/apa.service` from the package instead.

**Only trying it out:** `nohup apa serve > ~/.apa/logs/serve.log 2>&1 &`, and note the printed process id so you can
stop it with `kill -TERM <pid>`.

Check:

```sh
sleep 3
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7777/
apa doctor
```

Success: `200`, and `apa doctor` ends with `no error-level findings` (exit code 0). It reports
`tier 1 (kernel only)` at this point; that is a complete mode, not an error. A warning that no backup exists yet is
expected on a new install. If the request fails, read `~/.apa/logs/serve.log`.

## 6. Connect your Agent and log in (user, then you)

Ask the user to open `http://127.0.0.1:7777` in a browser and sign in with their password. Then, on
**Settings › Agents**:

1. If you are not listed yet, choose **+ Connect a new program**.
   - Hermes: choose **Edit directly** and paste the content of
     `~/.local/share/apa/apa-<version>-<os>-<arch>/plugins/hermes/headless/declaration.json` (you may print that file for the user; it
     holds no secret). The Hermes plugin later submits a fuller version for the user to review.
   - Alma: choose **Edit directly** and paste the content of
     `~/.local/share/apa/apa-<version>-<os>-<arch>/plugins/alma/headless/declaration.json`. The Alma plugin later submits
     a fuller version with the resolved runner path on startup.
   - Any other command-line Agent: fill in the names, an ID (for example `claude-code`, `codex`, `pi`) and the command
     that runs you headless with `{prompt}` where the task goes (for example `claude -p {prompt}`), and tick the
     levels it may run at. This also creates an executor with the same ID.
   - Choose **Connect**.
2. Open the new Agent. Under **Keys**, pick **The Agent itself** and **Inside APA**, then **Create key**. The key is
   shown once.
3. In a terminal, the user runs the login and pastes the key when it waits for input (then Enter and Ctrl-D):

   ```sh
   apa login --url http://127.0.0.1:7777 --token -
   ```

   It prints `{"ok":true,"url":"http://127.0.0.1:7777"}` and saves the credential in `~/.apa/credentials.json`.

Check from your side:

```sh
apa guide --template | tail -n 1
apa today
```

Success: the last line of the template starts with `Your card:` and lists what you are allowed (by default: view,
organize items, handle source events), and `apa today` prints JSON. Exit code 3 means the login did not take; ask the
user to repeat it.

## 7. Connect the harness

**Hermes:** follow [plugins/hermes/README.md](../../plugins/hermes/README.md). It links the single `apa` plugin from the
package you unpacked, saves the Agent's key with `apa login --as hermes`, adds `APA_AGENT=hermes` to Hermes's `.env`,
and restarts the gateway.

**Alma:** follow [plugins/alma/README.md](../../plugins/alma/README.md). It links the plugin and headless runner from
the package you unpacked, saves the Agent's key with `apa login --as alma`, sets `APA_AGENT=alma` in Alma's environment,
and enables the plugin in Alma. Check each entry with `apa whoami`.

**Claude Code, Codex CLI, Pi or another command-line Agent:** you can already use APA through the CLI. A full session
plugin (context injection, report capture) is not packaged yet for these; the work is tracked in
[#568 Claude Code](https://github.com/xiaohei-info/awesome-personal-agent/issues/568),
[#569 Codex CLI](https://github.com/xiaohei-info/awesome-personal-agent/issues/569) and
[#570 Pi](https://github.com/xiaohei-info/awesome-personal-agent/issues/570). Until then:

1. Ask the user whether you may add a short APA section to your user-level instructions file (for example
   `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md` or Pi's `AGENTS.md`). Suggested text:

   ```markdown
   ## APA
   APA is my workbench: projects, items, decisions and materials. At the start of a session run
   `apa guide --template` and `apa context --scope cwd`, and follow them. Search APA (`apa search <words>`) before
   your own memory. When a decision is mine, use `apa ask`; never decide for me unless my permission card allows it.
   ```

2. Check that APA can start you for delegated work:

   ```sh
   apa executors
   ```

   Success: your ID from step 6 is listed with `"startable": true`. Your headless command may still need flags for
   structured output and resuming sessions; [Appendix A](../appendix-a-harness.md) lists them per harness.

## 8. What the user confirms on the Web

Tell the user these are theirs to decide, and where:

| What | Where |
|---|---|
| What you may do for them (the permission card: by default viewing, organizing items and handling source events; every other group stays off until they turn it on) | Settings › Agents › your Agent › Permissions |
| Letting APA start you in the background (a declaration your plugin submits) | Settings › Agents › your Agent › Review and allow |
| Who does the daily work and who acts as their main Agent | Executors |
| Model endpoints (optional; reaches tier 2) | Settings › Models |
| Sources such as mail and calendar (optional) | Sources; see [quickstart.md](quickstart.md) |

## 9. Report back

Finish with a short report to the user, filled in from real output:

```text
APA <version> (commit <short commit>) is installed.
- Web console: http://127.0.0.1:<port>  (sign in with the password you set)
- Runs as: <LaunchAgent info.xiaohei.apa | systemd user service apa | a test process, pid N>
- Self-check: apa doctor reports <tier line>, no error-level findings
- Connected Agent: <name>, logged in; permission card allows: <groups from `apa guide --template`>
- Left for you: <the rows of step 8 still open>
- Docs: run tiers (docs/user/run-tiers.md), upgrades (docs/user/upgrade.md)
```

See [run-tiers.md](run-tiers.md) for what each tier adds, and [quickstart.md](quickstart.md) for the first things to
try in the Web console.
