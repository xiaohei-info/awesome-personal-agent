# Feishu / Lark group chats: `feishu-source`

Chinese version: [简体中文](README.zh-CN.md)

`feishu-source` is the bundled pull program that brings the messages of the Feishu / Lark groups a bot is in into APA as source events. It is read-only: it never sends anything to Feishu. Answering a message is a separate, confirmed step (below).

The reference for what the program reads, which headers a reply needs and where its limits are is [Appendix D.10 of the design document](../../docs/appendix-d-adapters.md#d10-feishu--lark-group-chats-feishu-source). This page is the how-to: every step in order, with the commands to copy.

## What you need

- APA served from a host that can reach the internet (`apa serve`), with `~/.apa` as its data directory.
- A Feishu (or Lark) account that may create an application in the developer console, and the developer-console permission to publish a version (an admin may have to approve the sensitive scopes).
- The group(s) you want to read, and permission to add a bot to them.
- The official `lark-cli` on that host, and `feishu-source` on the service's `PATH` (both below).

## 1. Install `lark-cli`

`lark-cli` is the official CLI of the platform and the only thing `feishu-source` talks to.

```sh
npx @larksuite/cli@latest install     # usually installs into ~/.local/bin
lark-cli --version                    # must print a version
```

**If npm cannot reach the registry** (an internal network, a corporate proxy), download the release for your platform instead of using npm:

```sh
# take the newest release number from https://github.com/larksuite/cli/releases
ver=1.0.100
arch=darwin-arm64        # darwin-amd64 | linux-amd64 | linux-arm64
curl -fL -o /tmp/lark-cli.tgz "https://github.com/larksuite/cli/releases/download/v${ver}/lark-cli-${ver}-${arch}.tar.gz"
tar -xzf /tmp/lark-cli.tgz -C /tmp lark-cli
install -m 755 /tmp/lark-cli ~/.local/bin/lark-cli
lark-cli --version
```

Keep `lark-cli` where the service can run it: a launchd or systemd service does not inherit your shell's `PATH`. `~/.local/bin` is where the release package puts `apa`, and it is the usual place; for a systemd service, either add `Environment=PATH=/home/<user>/.local/bin:/usr/local/bin:/usr/bin:/bin` to the unit or install `lark-cli` into `/usr/local/bin`.

## 2. Put `feishu-source` on the service's `PATH`

The release package contains the program at `sources/feishu-source`. Install it next to the other source programs of the host:

```sh
install -m 755 sources/feishu-source ~/.apa/bin/feishu-source
```

`$APA_HOME/bin` (`~/.apa/bin` by default) is where the host's other source programs usually live; make sure the service's `PATH` includes it (a LaunchAgent's `EnvironmentVariables.PATH` or the systemd `Environment=PATH` line), otherwise register the absolute path instead of the bare command `feishu-source`. Either way the registration must point at an executable the service can run: after moving the file, register the source again.

## 3. Register the source

On the Web UI ("Sources" → new pull source) or with the CLI:

```sh
apa source add --id src_feishu --name 飞书群聊 --type pull --command feishu-source \
  --source-type chat --schedule 10m --credentials-path ~/.apa/sources/src_feishu
```

- `--command feishu-source` must match the executable installed in step 2. The registration is validated against the program's declaration (`sources/feishu/source.yaml`), which is where the display name "飞书群聊 / Feishu chats" and the trusted-sender rule come from.
- `--credentials-path` is the source's **own** directory: one source, one directory, one Feishu application. Nothing in it is shared with another tool. The path must be absolute for `apa source auth` (the shell expands `~` for you; quote it if you pass a path with spaces).
- `--schedule 10m` is a reasonable starting point; a group with a lot of traffic can use a shorter one, a quiet one a longer one.
- Leave `config` empty to read every group the bot is in, or list chats explicitly:

```sh
apa source add --id src_feishu --name 飞书群聊 --type pull --command feishu-source \
  --source-type chat --schedule 10m --credentials-path ~/.apa/sources/src_feishu \
  --config '{"chats":["oc_xxxxxxxxxxxxxxxx"],"exclude_chats":["oc_yyyyyyyyyyyyyyyy"]}'
```

## 4. Authorize: create or bind the application

```sh
apa source auth src_feishu
```

This runs `lark-cli config init --new` against the source's directory. `lark-cli` prints a link and a QR code; scan it with Feishu and create a new self-built application (or bind an existing one). The command ends when the setup is done, and the application configuration lands in `~/.apa/sources/src_feishu` — a **separate application** from any other tool's, deliberately.

**macOS:** `lark-cli` keeps the application secret in the system keychain (item `appsecret:<app id>`), not in the directory. `config.json` only records that the secret lives in the keychain. Consequences:

- Copying or restoring only `~/.apa/sources/src_feishu` loses the secret; run `apa source auth src_feishu` again on the new machine.
- A service without a login session (a launchd daemon, not a LaunchAgent in your session) may not be able to read that keychain item. Run `apa serve` in your login session, or check with the command in step 7 from the same context.

## 5. Configure the application in the developer console

Open the application at <https://open.feishu.cn/app> (Lark: <https://open.larksuite.com/app>), then:

1. **Add the bot capability**: 「添加应用能力」→「机器人」→ enable. Without it the application cannot be in a group at all.
2. **Permissions**: 「权限管理」→ switch to **「应用身份权限」** (tenant / bot permissions) — *not* 「用户身份权限」. Tick:
   - `im:chat:read` — read group information;
   - `im:message.group_msg` — read messages in groups the bot is in. This is a **sensitive** permission: it needs an administrator's approval (「需管理员审批」/ it shows as pending until approved);
   - `im:message:readonly` — read message content (needed in addition to the two above);
   - optional, only if the main session should answer as the bot: `im:message:send_as_bot`.
3. **Publish a version**: 「版本管理与发布」→「创建版本」→ fill in a version number → 「申请发布」. Permissions only take effect for a **published** version; ticking them in a draft changes nothing, and this is the most common reason for 230027 (below). An enterprise may need an admin to approve the release.

## 6. Add the bot to the group

In Feishu, open the target group → 「设置」→「群机器人」→ 「添加机器人」→ pick the application's bot. A group without the bot is not listed and not read. Repeat for every group you want to read; with `config.chats` empty this is the only membership step needed.

## 7. Check it works

```sh
# Does the bot see the groups? Same directory as the source, bot identity:
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu lark-cli im +chat-list --as bot

# What APA recorded for the source (command, schedule, cursor, last run):
apa source show src_feishu
```

`apa source show` prints the registration as JSON: `stats.runs`, `stats.events`, `stats.last_success_at`, `stats.last_failure_at` and, when a run failed, `stats.last_error`. The cursor is per chat (`{"oc_…":{"at":"…","seen":[…]}}`). The source runs on its `--schedule`. To see the first result within a minute or two, register it with a short schedule (`--schedule 2m`) and raise it afterwards; a programmatic pull is `POST /v1/sources/src_feishu/pull` with a key that may handle source events.

**The first run seeds the cursor and does not backfill.** A chat seen for the first time starts at the current time (or at the `window.from` the caller passed), so history from before the registration is not poured in; only messages that arrive afterwards become events. If you need an older message, pull it into APA by hand rather than expecting the source to replay it.

What you should see: each new group message becomes one event on the Sources page — `chat.mention` when it directly @-mentions the bot (or someone in `mention_ids` / `mention_names`), otherwise `chat.message` — with the group name as its subject, the sender's `open_id` as its sender (trusted), the message text untruncated, and the group / message / thread / sender ids in its headers. Images, files, audio, video and cards arrive as a placeholder with the event marked `partial`.

## Answering a message as the bot

APA never writes back on its own. After you agree, the main session (or you, by hand) answers with `lark-cli`, using the identifiers the event carries (`Chat-Id`, `Message-Id`, `Parent-Id`, `Thread-Id`):

```sh
# answer a specific message (quoted reply / thread reply)
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu \
  lark-cli im +messages-reply --as bot --message-id om_xxxxxxxx --text "收到，我看一下"

# or post into the group
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu \
  lark-cli im +messages-send --as bot --chat-id oc_xxxxxxxxxxxxxxxx --text "今天 18:00 前给结论"
```

`--as bot` and `LARKSUITE_CLI_CONFIG_DIR` are both required: without the variable `lark-cli` falls back to its default configuration directory, which is a different application. Sending needs `im:message:send_as_bot` on the published version and the bot in the group. The bot's own messages are not read back as events (unless `config.include_bots` is set), so an answer does not loop.

## Configuration

| Key | Default | Meaning |
|---|---|---|
| `chats` | empty | Chat ids (`oc_…`) to read. Empty reads every group the bot is in |
| `exclude_chats` | empty | Chat ids never read, applied after `chats` |
| `include_bots` | `false` | Also emit messages sent by applications and bots |
| `mention_ids` | empty | `open_id`s (`ou_…`) whose direct @-mention makes a message `chat.mention`; put your own `open_id` here so that "@you" in a group is not missed. The values of `mention_ids` and `mention_names` are also told to the models that read the messages as your identifiers, so they can tell "@you" from "@someone else" (list yourself, or accounts you answer for). The bot's own `open_id` always counts: the source reads it once per run (`lark-cli api GET /open-apis/bot/v3/info --as bot`); if that call fails, the run still reads every message and only "@bot" is not recognized that time |
| `mention_names` | empty | Display names matched case-insensitively against the @-mention's name, a fallback when you do not know the `open_id` |

Mentions: a message that directly @-mentions the bot or a configured id or name becomes `chat.mention`, which the built-in rule queues as urgent without asking a model; "@all" (`@_all`) does not count. Every other message is `chat.message` and goes through the usual judge. A quoted reply whose original became an item is attached to that item first, whatever its type.

Topics: ordinary group messages and quoted replies are read. A reply inside a topic thread is read only if the group message listing returns it, which the platform does not guarantee — the source makes no per-thread listing. A message that the listing marks with a thread carries `Thread-Id` and the correlation key `feishu:thread:<thread_id>`; see Appendix D.10 for the full event contract.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Error `230027`, "no permission" / `last_error` says the bot lacks a scope | The application is missing a **tenant (application-identity)** scope, or the scopes were ticked but no version was published. Re-check step 5: 「应用身份权限」must include `im:chat:read`, `im:message.group_msg` (approved) and `im:message.readonly`, then 「创建版本」→「申请发布」. Permission changes never apply to an application that is still on the old published version. The `lark-cli` error carries the console link for the missing scope |
| `lark-cli im +chat-list --as bot` returns an empty list | The bot is not in any group (step 6), or it is the wrong application (check `~/.apa/sources/src_feishu/config.json` and that `LARKSUITE_CLI_CONFIG_DIR` is set) |
| The group exists but no events appear | The chat is excluded (`exclude_chats`) or not listed (`chats`); or the message predates the first run — the first run only seeds the cursor and does not backfill |
| `apa source show` shows `last_error: "lark-cli: command not found"` | `lark-cli` is not on the service's `PATH`. A launchd/systemd service does not see your shell's `PATH`: install it in `~/.local/bin` (or `~/.apa/bin`) or extend the unit's `PATH` |
| Exit-code 2 with an authentication message, but the console looks right | On macOS, the keychain item is unreadable from the service's context (no login session), or the directory was restored from a backup without the keychain item. Run `apa source auth src_feishu` again in the owner's session |
| `apa source auth` fails for a `--credentials-path` given as a relative path | The path must be absolute; `apa source auth` passes it to `feishu-source auth <absolute path>` |
| Messages appear late | The source reads on its `--schedule` (10m above); to test right away, shorten the schedule (or `POST /v1/sources/src_feishu/pull` with a key) |

Every failed run is shown on the Sources page with the diagnosis and leaves the cursor where it was, so nothing is skipped after the cause is fixed. A run that fails with exit code 1 (network, rate limit, timeout) is retried with backoff; exit code 2 means the owner has to act.
