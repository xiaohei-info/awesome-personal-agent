# 安装 APA：给 Agent 的指南

English version: [English](install-for-agents.md)

本页写给受本人委托来安装 APA 的 Agent（Claude Code、Codex CLI、Hermes、Pi 或其他命令行 Agent）。本人只需交给它一句话：

> 按 https://raw.githubusercontent.com/xiaohei-info/awesome-personal-agent/main/docs/user/install-for-agents.zh-CN.md 帮我安装 APA

你在替本人安装 APA。APA（Awesome Personal Agent）是本人的个人 Agent 背后的自托管工作台：一本记着项目、事项与决定的账本，一只负责跟进的时钟，一条只由本人拍板的决定队列。它是一个二进制（`apa`）加一个 Web 控制台；你之后也通过同一个 `apa` 命令行使用它。

支持的平台：macOS 与 Linux，x86-64 或 arm64。

## 基本规则

- **不编造、不保存、不复述 Web 口令。** 口令由本人自己输入（第 4 步）。
- **不在对话里打印或保存钥匙。** 钥匙由本人粘进他自己运行的命令（第 6 步）。如果钥匙还是出现在了对话里，请本人在 Web 控制台作废它并重新生成。
- **标着"本人"的步骤，停下来交给本人。** 设置口令、登录 Web 控制台、接入 Agent 并生成钥匙、设置权限卡、允许 APA 在后台启动它，都只有本人能做。APA 在内核里强制这一点：命令行对这些请求返回退出码 20。
- 除非本人另有要求，数据目录用默认的 `~/.apa`。如果设置了 `APA_HOME`，之后每一步和服务定义里都用同一个值。
- 不要停掉或替换已在运行的 APA。如果 `apa version` 已能运行且 `~/.apa/ledger.db` 已存在，这是升级：改按 [upgrade.md](upgrade.zh-CN.md) 做。
- 下面每一步都有成功判据。判据不满足时停下，把错误给本人看，并在 [troubleshooting.md](troubleshooting.zh-CN.md) 里查。

## 1. 判断平台

```sh
REPO=xiaohei-info/awesome-personal-agent
TAG=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p')
VER=${TAG#v}
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in x86_64|amd64) ARCH=amd64 ;; arm64|aarch64) ARCH=arm64 ;; *) echo "unsupported CPU: $(uname -m)"; exit 1 ;; esac
PKG="apa-$VER-$OS-$ARCH"
echo "$PKG"
```

成功判据：打印出 `apa-0.2.0-darwin-arm64` 或 `apa-0.2.0-linux-amd64` 这样的名字。`OS` 必须是 `darwin` 或 `linux`；其他系统请停下，告诉本人只有 macOS 与 Linux 有发布包（其他平台从源码构建，见 [README](../../README.zh-CN.md#手动安装)）。

## 2. 下载并校验

解开的包要留着：之后要从里面使用 Hermes 与 Alma 插件、来源程序和部署样例。

```sh
mkdir -p ~/.local/share/apa && cd ~/.local/share/apa
curl -fsSLO "https://github.com/$REPO/releases/download/$TAG/$PKG.tar.gz"
curl -fsSLO "https://github.com/$REPO/releases/download/$TAG/SHA256SUMS"
if command -v sha256sum >/dev/null 2>&1; then SHA="sha256sum"; else SHA="shasum -a 256"; fi
grep " $PKG.tar.gz\$" SHA256SUMS | $SHA -c -
tar -xzf "$PKG.tar.gz"
(cd "$PKG" && $SHA -c SHA256SUMS | grep -v ': OK$' || echo "all files OK")
```

有两份哈希清单：

- Release 页的 `SHA256SUMS` 列出所有平台的压缩包。像上面那样只校验你下载的那一行；对整个文件运行 `-c` 会把其他平台报成缺失。
- 包内的 `SHA256SUMS` 列出包里的每个文件。

成功判据：第一次校验打印 `apa-<版本>-<系统>-<架构>.tar.gz: OK`，第二次打印 `all files OK`。出现任何 `FAILED` 行，说明下载损坏或被改动：删掉并停下。

## 3. 把 `apa` 放进 PATH

```sh
mkdir -p ~/.local/bin
cp "$PKG/bin/apa" ~/.local/bin/apa
command -v apa || echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.profile   # 写进哪个 shell 配置文件，先问本人
~/.local/bin/apa version
```

成功判据：`apa version` 打印 JSON，含 `"version"`、`"commit"` 以及数据结构与协议版本。`~/.local/bin/apa` 也是 macOS 升级脚本默认的位置（[upgrade.md](upgrade.zh-CN.md)）。

## 4. 初始化（本人）

`apa init` 建立 `~/.apa`，并要求输入两遍 Web 控制台口令（至少 12 个字符，输入时不回显）。请本人在自己的终端里运行：

```sh
apa init
```

等本人确认它打印了 `"ok":true`。然后在不读取任何机密的前提下核对：

```sh
test -f ~/.apa/config.yaml && test -f ~/.apa/ledger.db && echo initialized
grep '^listen:' ~/.apa/config.yaml
```

成功判据：打印 `initialized`，以及 `listen: 127.0.0.1:7777`。如果本机 7777 端口已被占用（`lsof -nP -iTCP:7777 -sTCP:LISTEN` 打印出进程），把 `listen:` 一行改成另一个回环端口，下文都用这个端口。

APA 只在本机监听。要从手机或别的电脑访问，需要 HTTPS 和 `public_url`；这一步留到以后，请本人看 [security.md](security.zh-CN.md)。

## 5. 在后台运行 APA

`apa serve` 在跑，APA 的时钟才在走，所以要把它装成服务。

**macOS（LaunchAgent）：**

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

标识 `info.xiaohei.apa` 是升级脚本默认用的那个。`PATH` 一项决定来源程序（邮件、日历工具）能找到什么。

**Linux（systemd 用户服务）：**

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
loginctl enable-linger "$USER"   # 本人登出后继续运行；先问本人
```

要用专用账号做全系统服务，改用包里的 `deploy/systemd/apa.service`。

**只是试一试：** `nohup apa serve > ~/.apa/logs/serve.log 2>&1 &`，记下打印出的进程号，停止时用 `kill -TERM <进程号>`。

核对：

```sh
sleep 3
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7777/
apa doctor
```

成功判据：打印 `200`，`apa doctor` 以 `no error-level findings` 结尾（退出码 0）。这时它报 `tier 1 (kernel only)`，这是完整可用的形态，不是错误。新装时提示还没有备份的警告是正常的。请求失败时看 `~/.apa/logs/serve.log`。

## 6. 接入你的 Agent 并登录（先本人，后你）

请本人在浏览器打开 `http://127.0.0.1:7777`，用口令登录。然后在 **设置 › Agent** 页：

1. 如果列表里还没有你，选 **＋ 接入新的程序**。
   - Hermes：选 **改为直接编辑**，粘贴 `~/.local/share/apa/apa-<版本>-<系统>-<架构>/plugins/hermes/headless/declaration.json` 的内容（这个文件不含机密，可以打印给本人）。Hermes 插件之后会提交一份更完整的版本，由本人查看后允许。
   - Alma：选 **改为直接编辑**，粘贴 `~/.local/share/apa/apa-<版本>-<系统>-<架构>/plugins/alma/headless/declaration.json` 的内容。Alma 插件启动后会提交带完整运行器路径的版本。
   - 其他命令行 Agent：填名字、标识（如 `claude-code`、`codex`、`pi`）和无头运行你的命令，任务放在 `{prompt}` 处（如 `claude -p {prompt}`），勾选允许的档位。这一步也会建一个同名的执行者。
   - 选 **接入**。
2. 打开新接入的 Agent。在 **钥匙** 下，"给谁"选 **Agent 本人**，读取范围选 **APA 内部**，再点 **生成钥匙**。钥匙只显示一次。
3. 本人在终端运行登录命令，命令等待输入时粘贴钥匙（然后回车，再按 Ctrl-D）：

   ```sh
   apa login --url http://127.0.0.1:7777 --token -
   ```

   它打印 `{"ok":true,"url":"http://127.0.0.1:7777"}`，凭据存进 `~/.apa/credentials.json`。

你这一侧核对：

```sh
apa guide --template | tail -n 1
apa today
```

成功判据：模板最后一行以 `Your card:` 开头，列出你被允许的组（默认是查看、整理事项、处理来源事件）；`apa today` 打印 JSON。退出码 3 表示登录没有生效，请本人重做一遍。

## 7. 接入宿主

**Hermes：** 按 [plugins/hermes/README.md](../../plugins/hermes/README.md) 做。它从你解开的包里链接 `apa` 这一个插件，用 `apa login --as hermes` 保存该 Agent 的钥匙，在 Hermes 的 `.env` 里加一行 `APA_AGENT=hermes`，再重启网关。

**Alma：** 按 [plugins/alma/README.md](../../plugins/alma/README.md) 做。它从你解开的包里链接插件与无头运行器，用 `apa login --as alma` 保存该 Agent 的钥匙，在 Alma 的环境里设 `APA_AGENT=alma`，并在 Alma 中启用插件。每个入口都可以用 `apa whoami` 核对。

**Claude Code、Codex CLI、Pi 或其他命令行 Agent：** 现在就能经命令行使用 APA。这些宿主的完整会话插件（上下文注入、回执捕获）还没有打包，进展见 [#568 Claude Code](https://github.com/xiaohei-info/awesome-personal-agent/issues/568)、[#569 Codex CLI](https://github.com/xiaohei-info/awesome-personal-agent/issues/569) 和 [#570 Pi](https://github.com/xiaohei-info/awesome-personal-agent/issues/570)。在那之前：

1. 先问本人：能否在你的用户级指令文件（如 `~/.claude/CLAUDE.md`、`~/.codex/AGENTS.md` 或 Pi 的 `AGENTS.md`）里加一小节 APA 说明。建议内容：

   ```markdown
   ## APA
   APA 是我的工作台：项目、事项、决定和材料都在里面。每次会话开始时运行 `apa guide --template` 和
   `apa context --scope cwd`，并照做。先查 APA（`apa search <词>`），再查你自己的记忆。需要我拍板的事用
   `apa ask`；除非我的权限卡允许，不替我做决定。
   ```

2. 核对 APA 能否为委派的工作启动你：

   ```sh
   apa executors
   ```

   成功判据：第 6 步的标识出现在列表里，且 `"startable": true`。你的无头运行命令可能还要补结构化输出与续接会话的参数，各宿主的参数见 [附录 A](../appendix-a-harness.md)。

## 8. 本人要在 Web 上确认的事

告诉本人：下面这些由他决定，在哪里改：

| 事情 | 位置 |
|---|---|
| 你能替他做什么（权限卡：默认允许查看、整理事项与处理来源事件，其他组在他打开之前一律关着） | 设置 › Agent › 你的 Agent › 权限 |
| 允许 APA 在后台启动你（你的插件提交的声明） | 设置 › Agent › 你的 Agent › 查看并允许 |
| 谁做日常的活，谁作为他的主 Agent | 执行者 |
| 判断端点（可选，到第 2 档） | 设置 › 模型 |
| 邮件、日历等来源（可选） | 消息来源；见 [quickstart.md](quickstart.zh-CN.md) |

## 9. 向本人汇报

最后用真实输出填好一份简短汇报：

```text
APA <版本>（提交 <短提交号>）已安装。
- Web 控制台：http://127.0.0.1:<端口>（用你设置的口令登录）
- 运行方式：<LaunchAgent info.xiaohei.apa | systemd 用户服务 apa | 试用进程，进程号 N>
- 自检：apa doctor 报 <档位那一行>，没有 error 级结论
- 已接入的 Agent：<名字>，已登录；权限卡允许：<`apa guide --template` 里的组>
- 留给你的：<第 8 步里还没做的几项>
- 文档：运行档位（docs/user/run-tiers.zh-CN.md）、升级（docs/user/upgrade.zh-CN.md）
```

各档位能做什么见 [run-tiers.md](run-tiers.zh-CN.md)；在 Web 控制台里先试什么见 [quickstart.md](quickstart.zh-CN.md)。
