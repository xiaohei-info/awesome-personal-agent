# 飞书群聊：`feishu-source`

English version: [English](README.md)

`feishu-source` 是随包附带的拉取程序，把机器人所在的飞书 / Lark 群里的消息作为来源事件带进 APA。它只读：不往飞书发任何东西。回复消息是另外一步，要先经你同意（见下文）。

程序读什么、回复要哪些标识、有哪些边界，以[设计文档附录 D.10](../../docs/appendix-d-adapters.md#d10-feishu--lark-group-chats-feishu-source)为准。这一页是怎么做：按顺序的每一步，命令直接照抄。

## 需要什么

- 跑着 `apa serve`、能上外网的一台机器，数据目录是 `~/.apa`。
- 一个可以在飞书开放平台创建应用、并有发布版本权限的飞书账号（敏感权限可能要管理员审批）。
- 要读的群，以及往群里加机器人的权限。
- 这台机器上的官方 `lark-cli`，以及服务 `PATH` 上的 `feishu-source`（都在下面）。

## 1. 安装 `lark-cli`

`lark-cli` 是飞书官方 CLI，也是 `feishu-source` 唯一打交道的工具。

```sh
npx @larksuite/cli@latest install     # 一般装到 ~/.local/bin
lark-cli --version                    # 能打印版本号即可
```

**npm 连不上源时**（内网、公司代理），不要走 npm，直接下官方 release 的包：

```sh
# 版本号取 https://github.com/larksuite/cli/releases 上的最新一行
ver=1.0.100
arch=darwin-arm64        # darwin-amd64 | linux-amd64 | linux-arm64
curl -fL -o /tmp/lark-cli.tgz "https://github.com/larksuite/cli/releases/download/v${ver}/lark-cli-${ver}-${arch}.tar.gz"
tar -xzf /tmp/lark-cli.tgz -C /tmp lark-cli
install -m 755 /tmp/lark-cli ~/.local/bin/lark-cli
lark-cli --version
```

要放在服务能找到的地方：launchd / systemd 起的服务不继承你终端里的 `PATH`。`~/.local/bin` 是发布包装 `apa` 的位置，也最常用；systemd 服务请在单元里加一行 `Environment=PATH=/home/<user>/.local/bin:/usr/local/bin:/usr/bin:/bin`，或把 `lark-cli` 装到 `/usr/local/bin`。

## 2. 把 `feishu-source` 放到服务的 `PATH` 上

发布包里的程序在 `sources/feishu-source`，装到这台机器别的来源程序旁边：

```sh
install -m 755 sources/feishu-source ~/.apa/bin/feishu-source
```

`$APA_HOME/bin`（默认 `~/.apa/bin`）是本机别的来源程序通常待的地方；确认服务的 `PATH` 含它（LaunchAgent 的 `EnvironmentVariables.PATH`，或 systemd 的 `Environment=PATH`），否则登记时写绝对路径，而不是命令名 `feishu-source`。两种写法都要求登记的命令服务跑得起来：挪了文件就重新登记一次。

## 3. 登记来源

在 Web 的「来源」页新建拉取来源，或直接用命令行：

```sh
apa source add --id src_feishu --name 飞书群聊 --type pull --command feishu-source \
  --source-type chat --schedule 10m --credentials-path ~/.apa/sources/src_feishu
```

- `--command feishu-source` 要和第 2 步装的程序一致。登记时会按程序的接入声明（`sources/feishu/source.yaml`）校验，显示名「飞书群聊 / Feishu chats」与"发送者可信"也来自这份声明。
- `--credentials-path` 是这个来源**自己的**目录：一个来源、一个目录、一个飞书应用，不与别的工具共用。`apa source auth` 要求绝对路径（`~` 由 shell 展开；含空格的路径要加引号）。
- `--schedule 10m` 是个合适的起点：消息多的群可以更短，安静的群可以更长。
- `config` 留空就读机器人所在的每个群，也可以只列指定群：

```sh
apa source add --id src_feishu --name 飞书群聊 --type pull --command feishu-source \
  --source-type chat --schedule 10m --credentials-path ~/.apa/sources/src_feishu \
  --config '{"chats":["oc_xxxxxxxxxxxxxxxx"],"exclude_chats":["oc_yyyyyyyyyyyyyyyy"]}'
```

## 4. 授权：建应用或绑应用

```sh
apa source auth src_feishu
```

它会对着这个来源的目录跑 `lark-cli config init --new`。`lark-cli` 打印一个链接和二维码，用飞书扫，新建一个自建应用（或绑到已有应用）。建完命令自己结束，应用配置落在 `~/.apa/sources/src_feishu` 里——这是**独立的应用**，刻意不与别的工具共用。

**macOS**：`lark-cli` 把应用密钥存进系统钥匙串（条目 `appsecret:<app id>`），不落在目录里；`config.json` 只记密钥在钥匙串。由此有两条后果：

- 只复制或恢复 `~/.apa/sources/src_feishu` 会丢密钥，换机器后要重新跑 `apa source auth src_feishu`。
- 没有登录会话的服务（daemon，而不是你会话里的 LaunchAgent）可能读不到那条钥匙串记录。把 `apa serve` 跑在你的登录会话里，或用第 7 步的命令在同样的上下文里确认。

## 5. 在飞书开放平台后台配置应用

打开 <https://open.feishu.cn/app>（Lark：<https://open.larksuite.com/app>），然后：

1. **加机器人能力**：「添加应用能力」→「机器人」→ 开启。没有它，应用根本进不了群。
2. **权限**：「权限管理」→ 切到**「应用身份权限」**（租户 / 机器人权限），不要勾「用户身份权限」。勾上：
   - `im:chat:read`：读群信息；
   - `im:message.group_msg`：读机器人所在群的消息。这是**敏感**权限，需要管理员审批（状态会显示"待审批"，批了才生效）；
   - `im:message:readonly`：读消息内容，与上面两条一起才够；
   - 可选，只有在要让主会话以机器人代回复时才勾：`im:message:send_as_bot`。
3. **发版**：「版本管理与发布」→「创建版本」→ 填版本号 → 「申请发布」。权限只对**已发布**的版本生效；只在草稿里勾选不会生效，这也是 230027 最常见的原因。企业里可能还要管理员审批发布。

## 6. 把机器人拉进群

在飞书里打开目标群 →「设置」→「群机器人」→「添加机器人」→ 选这个应用对应的机器人。机器人不在的群既不会被列出也不会被读。要读几个群就拉几个；`config.chats` 留空时这是唯一的加群步骤。

## 7. 自检

```sh
# 机器人看得到哪些群？用来源自己的目录、机器人身份：
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu lark-cli im +chat-list --as bot

# APA 里这个来源登记成什么样（命令、周期、游标、上次运行）：
apa source show src_feishu
```

`apa source show` 打印登记信息的 JSON：`stats.runs`、`stats.events`、`stats.last_success_at`、`stats.last_failure_at`，失败过还有 `stats.last_error`。游标按群记（`{"oc_…":{"at":"…","seen":[…]}}`）。来源按 `--schedule` 跑。想立刻看到第一次结果，就用短周期登记（`--schedule 2m`），跑通后再改长；要从程序里立即拉一次，用 `POST /v1/sources/src_feishu/pull`（需要能处理来源事件的钥匙）。

**首次运行只种游标，不回填旧消息。** 第一次见到的群从当时开始读（或从调用方给的 `window.from` 开始），登记之前的历史不会灌进来；之后到达的消息才会成为事件。需要某条旧消息，就手工把内容带进 APA，别指望来源重放。

正常应该看到：每条新的群消息在「来源」页成为一个事件——直接 @ 机器人（或 `mention_ids` / `mention_names` 里的人）的是 `chat.mention`，其余是 `chat.message`——标题是群名，发送者是发送者 `open_id`（可信），正文不截断，群 / 消息 / 话题 / 发送者标识在 headers 里。图片、文件、语音、视频和卡片变成占位符，事件自报 `partial`。

## 以机器人身份回复消息

APA 不会自己写回。你同意之后，由主会话（或你手工）用事件里带的标识（`Chat-Id`、`Message-Id`、`Parent-Id`、`Thread-Id`）调 `lark-cli`：

```sh
# 回复某条消息（引用回复 / 话题内回复）
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu \
  lark-cli im +messages-reply --as bot --message-id om_xxxxxxxx --text "收到，我看一下"

# 或直接往群里发
LARKSUITE_CLI_CONFIG_DIR=~/.apa/sources/src_feishu \
  lark-cli im +messages-send --as bot --chat-id oc_xxxxxxxxxxxxxxxx --text "今天 18:00 前给结论"
```

`--as bot` 与 `LARKSUITE_CLI_CONFIG_DIR` 两个都要：少了变量，`lark-cli` 会退回它自己的默认配置目录，那是另一个应用。发送要求已发布版本上有 `im:message:send_as_bot`，且机器人在群里。机器人自己发的消息不会再被读成事件（除非开了 `config.include_bots`），不会自问自答。

## 配置

| 键 | 默认 | 含义 |
|---|---|---|
| `chats` | 空 | 要读的群 id（`oc_…`）。空即读机器人所在的每个群 |
| `exclude_chats` | 空 | 永不读取的群 id，在 `chats` 之后生效 |
| `include_bots` | `false` | 是否也把应用和机器人发的消息变成事件 |
| `mention_ids` | 空 | 被直接 @ 时让消息成为 `chat.mention` 的 `open_id`（`ou_…`）；把你自己的 `open_id` 写进来，群里「@你」就不会漏。`mention_ids` 与 `mention_names` 的值也会作为你的本人标识告诉读消息的模型，让它分清「@你」和「@别人」（只写你自己或由你负责应答的账号）。机器人自己的 `open_id` 总是算数：来源每轮读一次（`lark-cli api GET /open-apis/bot/v3/info --as bot`），这一步失败时照常读完所有消息，只是这一轮认不出「@机器人」 |
| `mention_names` | 空 | 按 @ 的显示名匹配（不区分大小写），不知道 `open_id` 时的兜底 |

点名：直接 @ 机器人或上面配置的 id、名字的消息成为 `chat.mention`，内置规则不问模型、直接按急件进队列；「@所有人」（`@_all`）不算。其余消息是 `chat.message`，照常过判断。引用回复的原消息已建成事项时，不论类型都先挂到那个事项上。

话题：普通群消息和引用回复都会读。话题内的回复只有群消息列表返回时才读得到，平台不保证——来源不做按话题的单列拉取。列表里带话题的消息会带 `Thread-Id` 与关联键 `feishu:thread:<thread_id>`；完整的事件契约见附录 D.10。

## 排查

| 现象 | 原因与处理 |
|---|---|
| 报 `230027`、"no permission" / `last_error` 说机器人缺权限 | 应用缺**应用身份权限**，或勾了但没发版。回到第 5 步：「应用身份权限」里要有 `im:chat:read`、`im:message.group_msg`（已审批）、`im:message.readonly`，然后「创建版本」→「申请发布」。权限改动对还停在旧发布版本的应用不生效。`lark-cli` 的报错会带上缺哪条权限和后台链接 |
| `lark-cli im +chat-list --as bot` 返回空 | 机器人不在任何群里（第 6 步），或用的不是这个应用（检查 `~/.apa/sources/src_feishu/config.json`，以及 `LARKSUITE_CLI_CONFIG_DIR` 有没有带上） |
| 群存在但没有事件进来 | 群被 `exclude_chats` 排除或不在 `chats` 里；或消息在首次运行之前——首次运行只种游标，不回填 |
| `apa source show` 里 `last_error` 是 `lark-cli: command not found` | `lark-cli` 不在服务的 `PATH` 上。launchd / systemd 服务看不到你终端的 `PATH`：装到 `~/.local/bin`（或 `~/.apa/bin`），或给服务单元补 `PATH` |
| 退出码 2 报认证失败，但后台看着没问题 | macOS 上服务上下文读不到钥匙串（没有登录会话），或目录是从备份恢复的、钥匙串里没有那条记录。在你的登录会话里重新跑 `apa source auth src_feishu` |
| `apa source auth` 对相对路径的 `--credentials-path` 报错 | 路径必须是绝对路径：`apa source auth` 把它原样传给 `feishu-source auth <绝对路径>` |
| 消息来得慢 | 来源按 `--schedule`（上面是 10m）拉；想马上验证就把周期改短（或用钥匙调 `POST /v1/sources/src_feishu/pull`） |

每次失败的运行都会在「来源」页显示诊断，并且游标留在原地，修好原因后不会丢消息。退出码 1（网络、限流、超时）按退避重试；退出码 2 表示要你本人处理。
