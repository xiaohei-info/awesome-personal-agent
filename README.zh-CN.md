# APA

[![CI](https://github.com/xiaohei-info/awesome-personal-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/xiaohei-info/awesome-personal-agent/actions/workflows/ci.yml)
[![Version](https://img.shields.io/badge/version-0.2.10-blue)](https://github.com/xiaohei-info/awesome-personal-agent/releases)
[![License](https://img.shields.io/badge/license-MIT-green)](./LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | [官网](https://xiaohei-info.github.io/awesome-personal-agent/?lang=zh) | [快速上手](#快速上手) | [场景与对比](https://xiaohei-info.github.io/awesome-personal-agent/?lang=zh#guides)

**让 agent harness 具备主观能动性，成为你真正的个人助手。**

APA（Awesome Personal Agent）是架在 Agent（Hermes、Alma、Claude Code、Codex CLI、Pi 或其他命令行 harness）之上的开源、自部署工作台。它盯着进来的消息和到期的事，把项目、工作与决定记在一本 SQLite 账上，在内核强制执行每个 Agent 的权限卡，只在真正需要你拍板时才来问一个具体问题。不是又一个聊天窗口——工具链、Agent 和模型都不用换。

**Agent 管怎么把活干完，APA 管事情有没有人盯、什么时候该找你。**

![APA 工作台 43 秒演示：「今天」总览、单键回答待决定问题、验收并行内回复 Agent 过夜修复、回溯原始来信与完整审计记录、`@` 执行者委派后台运行，以及内核强制权限卡](docs/screenshots/demo-workbench.gif)

## 快速上手

> 单个 Go 二进制（内含内核、CLI、Web 控制台与内置能力包），默认只监听 `127.0.0.1:7777`，提供 macOS / Linux（`amd64` / `arm64`）发布包。要时钟在你离开时也不停，可放在常开的主机上（见[部署与数据](#部署与数据)）。

### 交给你的 Agent 安装

在目标机器上，把下面这句话发给 Claude Code、Codex CLI、Hermes、Pi 或其他命令行 Agent：

```text
按这份指南帮我安装 APA：
https://raw.githubusercontent.com/xiaohei-info/awesome-personal-agent/main/docs/user/install-for-agents.zh-CN.md
```

[给 Agent 的安装指南](docs/user/install-for-agents.zh-CN.md)会带它下载并校验发布包、把 `apa` 放进 `PATH`、后台启动 APA、运行 `apa doctor` 自检并接入自己；凡是只有你能做的步骤，它都会停下来交给你：

1. 在你自己的终端里运行 `apa init` 设置 Web 控制台口令（至少 12 个字符；Agent 看不到口令）。
2. 打开 `http://127.0.0.1:7777` 登录，在「设置 › Agent」里接入该 Agent 并生成钥匙（只显示一次，粘贴到 `apa login`，不要贴进对话）。
3. 看 Agent 的汇报，在 Web 上确认它的权限卡、是否允许后台运行，以及可选的模型端点和来源。

### 手动安装

从 [Releases](https://github.com/xiaohei-info/awesome-personal-agent/releases) 下载 `apa-0.2.10-<os>-<arch>.tar.gz` 与 `SHA256SUMS`（覆盖 Linux 与 macOS 的 `amd64` / `arm64`）。包内自带 `bin/apa`、来源程序、Telegram ext、Hermes 与 Alma 插件、部署样例和用户文档：

```bash
grep " apa-0.2.10-darwin-arm64.tar.gz\$" SHA256SUMS | shasum -a 256 -c -   # 校验发布包（Linux 用 sha256sum -c）
tar -xzf apa-0.2.10-darwin-arm64.tar.gz && cd apa-0.2.10-darwin-arm64
shasum -a 256 -c SHA256SUMS                                               # 校验包内文件
export PATH="$PWD/bin:$PATH"                                              # 或把 bin/apa 拷到 PATH 目录
apa version
apa init      # 建立数据目录（默认 ~/.apa，可用 APA_HOME 改写）并设置 Web 口令（>=12 字符）
apa serve     # 启动内核与 Web 控制台（默认 http://127.0.0.1:7777）
```

另开终端运行 `apa doctor` 做只读自检并查看当前[运行形态](docs/user/run-tiers.zh-CN.md)。不配模型端点、不接 Agent 时，只靠内核也能盯住到期和跟进。下一步：

1. 打开 `http://127.0.0.1:7777` 登录，按需配置模型端点（「设置 › 模型」）。
2. 在「设置 › Agent」里接入 Agent 并配置权限卡：原生插件已提供 [Hermes](plugins/hermes/README.md) 与 [Alma](plugins/alma/README.zh-CN.md)；其他命令行 Agent 经 `apa login` 与 `apa guide` 即可使用。
3. 登记消息来源（「消息来源」）；分步说明见[快速开始](docs/user/quickstart.zh-CN.md)，作为常驻服务运行见 [`deploy/`](deploy/README.md)。

<details>
<summary><b>从源码构建</b></summary>

需要 `go.mod` 指定版本的 Go 和 Node.js 22，在 `dist/` 下构建同款发布包：

```bash
git clone https://github.com/xiaohei-info/awesome-personal-agent.git
cd awesome-personal-agent
npm --prefix web ci
go run ./tools/release -pack dist/
```

</details>

### Agent 要做的

接入之后，插件和 `apa guide` 会告诉 agent 怎么用 APA，不用读文档：

```bash
apa login --as <名字> --url http://127.0.0.1:7777 --token -   # 保存到 ~/.apa/keys/<名字>.json（0600）
export APA_AGENT=<名字>                                       # 仅指定钥匙名；残留 APA_URL/APA_TOKEN 会被拒绝（退出码 2）
apa whoami
apa guide                                                     # 工作台用法、退出码和自己的权限卡
```

- 上下文：插件注入 + `apa context`；按需用 `apa search <词>`、`apa item show <id>`、`apa item thread <id>` 逐级展开。
- 决策：`apa ask <id> --question <问题> --option <id=选项>...`（权限卡没开「替我拍板」时不替本人决定）。
- 进展与委派：`apa item comment <id> --text <内容>`、`apa delegate --parent <事项> --assignee <执行者> [--start]`（或 `apa dispatch add`）、`apa report <id> --outcome done|blocked|progress --summary <结果>`。
- 退出码 `23`（组未开）或 `20`（仅本人可做）：不要重试，把错误里的 Web 链接交给本人。

## 为什么需要 APA

Agent 已经很会干活：能写代码、查资料、操作工具、调用子 agent，模型和权限也由你自己配。困难出现在两次调用之间。它不知道你在等什么，不会自己醒来，也不会因为一件事到期了就来找你。

它有能力，但没有主动性。主动性只好由人来补，人就成了 agent 之间的调度员和传话筒。这样做的代价是：

- **每个 session 都在等你。** 三个终端开着三个 agent：一个问要不要改接口，一个等确认清理脚本，一个卡在权限提示上。你逐个切过去重读上下文；漏看一个，它就一直等下去。这些请求随进程消失，事后查不到谁同意了什么。
- **每次开工都要从头交代。** 新会话再说一遍项目是什么、按什么规范做、上次定了什么。换 Agent 或换机器，再来一遍。
- **事情过去了，没人替你记着。** 任务跑完，结果停在某个终端里；发出去的问题三天没回音；约好下周复查的事，只有你可能还记得。漏掉的常常是对别人的承诺。
- **外面的事，要么进不来，要么全涌进来。** 续保通知躺在邮箱里，Issue 和报价回复各在各处。全接进来又要你自己筛，里面还可能夹着诱导 agent 的内容。
- **没有一处能回答"我手上现在有哪些事"。** 周一在会话里让 agent 调研，周二在群里答应周五给结论，周三来了续保通知。窗口一关，只能翻历史。

根因是：Agent 的生命周期是一次会话，事情的生命周期不是。

多开 session 只会让等待翻倍。定时脚本能把 agent 叫醒，但记不住事项，也问不到人。Agent 自带的定时、网关和记忆能力差异很大，状态留在各自内部，无法跨 Agent 查询和审计。

## APA 在 Agent 之上补了什么

APA 只提供这一样东西：不等你开口，它自己发现事情、记着事情、推进事情，轮到你拿主意时才来找你。其他能力都围绕它构建。

| 能力 | APA 怎么做 | 解决的问题 |
| --- | --- | --- |
| 了解你的工作现场 | 工作和生活里的项目、事项、讨论、材料、决定和偏好规则都记在账上，新会话不用重新交代，需要时按词检索、逐级展开。这些是你可查、可改、可撤销的记录，不是从对话里推断的画像 | 每次开工从头交代；说不清手上有哪些事 |
| 有条不紊地安排和推进 | 事情不因会话关闭而停。到期的事、等别人的回复、派出去的工作都有系统盯着，到点给出该催、再等或建议放弃 | 会话结束后事情没人跟 |
| 重复的事自己处理 | 你开启过的规则直接照做。会改状态、建事项或起运行的规则先只观察（界面上叫"试运行"），看过它"本来会做什么"再打开；只提醒你的规则开箱生效 | 同样的筛选反复手工做 |
| 只在需要你决策时才打扰 | 要决定的事进一个队列，一次一个具体问题，回一句话或选一个选项，事情就继续。新建议不触发提醒；其余提醒按静默、合并、阈值控制 | 人成了每个 session 的调度员 |
| 一个工作台 | 工作、生活和日常事务进一本账。你和各个 Agent 在 Web、CLI 和渠道看到同一份状态，在事项上讨论、派活 | 状态散在各个终端和聊天里 |

接入之后，你主要只做三件事：说清要什么、决定放开给 Agent 多少、回答只能由你拿主意的问题。

### 主动的边界

主动不等于替你做主。下面这些边界是敢把事情交出去的前提：

- **每个 Agent 一张权限卡。** 动作分十组：查看、整理事项、处理来源事件、替我拍板、改日常规则与提醒、接入来源、数据去向、渠道、Agent 与执行者配置、物理删除。每组由你选"不允许"或"允许"，后果较大的可以限时开放，物理删除只能限时。新 Agent 默认只有前三组。
- **有几件事只有你能做。** 改权限卡、签发和吊销钥匙、口令与会话、指定渠道里谁能回答，任何设置都开放不给 Agent。在 Web 上做这些和更改接入与配置类设置时，要在 10 分钟内输过口令。
- **替你做决定要先放开。** 没开"替我拍板"时，Agent 只能提建议、提问题，等你在 Web 或已配对的渠道里回答；开了之后（可限定项目），它替你回答的每一条都可见、会另推提醒、可以撤回（已经触发的运行和外部动作撤不回）。对话内容和提示词越不过权限卡，问题也不会超时自动按默认值处理。
- **后台运行不另开后门。** 它和主会话按同一张权限卡判定，能用的工具（只读、可编辑、完全）由卡决定；默认只看你信任的发件人发来的消息。
- **动手的规则默认只观察。** 由你或你放开了"改日常规则与提醒"的 Agent 切到自动；动作类规则内容一变，自动退回观察。
- **外部内容只是资料。** 邮件、Issue 正文不会被当成指令。
- **每一步都能回放。** `apa why <id>` 显示来源、命中的规则、判断结果、回执和谁作的决定；被拦下时说明是哪一组没开、去哪开。

这些规则由 APA 的内核判定，不写在提示词里靠 agent 自律。

它们也有范围：APA 管的是经过它流转的事项和决定。工具级权限和主机隔离仍归 Agent，agent 绕开 APA 直接调用工具时，APA 拦不住；能用终端的 Agent 如果和 APA 用同一个系统账号，也能直接碰到数据文件。所以 Agent 自己的权限要照常配好。

### 和其他做法的区别

| | 只用 Agent | 商业个人 agent（Grok、Meta 的 Muse） | Agent + APA |
| --- | --- | --- | --- |
| 谁盯着事情 | 你。部分 Agent 带定时、网关或记忆，能力差异很大 | agent。Grok Automations 按计划或收到符合条件的邮件时运行；Grok Bot 在合上电脑后继续工作；Muse 在关闭应用后继续，情况变化或需要批准时回来找你 | APA 的时钟和来源事件，再叫起你的 Agent |
| 在哪运行 | 你的机器 | 厂商托管的云端 | 你自己的主机 |
| 模型和工具 | 你选 | 厂商定。Grok Bot 不提供模型选择；Muse 用 Muse Spark | 你选，沿用 Agent 的配置 |
| 了解你什么 | 各 Agent 的记忆和指令文件 | 你的偏好和对你重要的事 | 工作现场，都是可查、可改、可撤销的记录；个人记忆仍归 Agent |
| 敏感操作 | 取决于 Agent 的工具权限 | 执行前请你批准，如 Muse 在发邮件或购买前询问，Grok Bot 显示批准卡片 | 经 APA 的动作按你设的权限卡判定，由内核强制；授权类设置只有你能改 |
| 部署 | 已经在用 | 厂商托管，不用部署 | 自部署单个二进制，几分钟跑起来；另需接入你的 Agent 和来源 |

差别主要在谁拥有运行环境和事项状态。商业产品开箱即用，也能操作电脑和网页；APA 不提供执行环境，能做的动作取决于你接入的 Agent 和执行者。

资料来源：[Grok Automations](https://x.ai/news/grok-automations)、[Grok Bot FAQ](https://docs.x.ai/grok-bot/faq)、[Grok Bot 批准与安全](https://docs.x.ai/grok-bot/approvals-security-and-privacy)、[Muse 发布说明](https://about.fb.com/news/2026/09/introducing-muse-personal-ai-agent/)、[Muse 批准说明](https://www.meta.com/help/superintelligence/1385290430137537/)。

APA 是独立的开源项目，与上述产品及其厂商没有关联。

## 适合谁

- 已经在用 Agent（Hermes、Alma、Claude Code、Codex CLI、Pi 或其他命令行 Agent），想要一个能替你盯事、推进事情的个人助手，同时要把工具链、模型选择和数据都留在自己主机上的人。
- 任何命令行 Agent 今天就能用 APA：经 `apa` CLI 使用工作台（`apa guide` 会告诉它怎么用），也能作为执行者，由 APA 拉起来承接委派的活。往每个会话里注入工作台的插件按 harness 提供：[Hermes](plugins/hermes/README.md) 与 [Alma](plugins/alma/README.md) 现已提供；[Claude Code（#568）](https://github.com/xiaohei-info/awesome-personal-agent/issues/568)、[Codex CLI（#569）](https://github.com/xiaohei-info/awesome-personal-agent/issues/569)、[Pi（#570）](https://github.com/xiaohei-info/awesome-personal-agent/issues/570)正在征集贡献。

以下情况不适合：

- 想要一个更好的聊天窗口或编码工具。这些是 Agent 的事，APA 不增强。
- 没有在用 Agent，希望托管、开箱即用。直接用商业产品更合适。
- 团队协作。APA 是单用户系统。
- 想要不问你就替你拿重要主意的 agent。APA 默认总是先问你；你给部分项目放开"替我拍板"后，Agent 替你作的每个回答都有标记、会告诉你，也能撤回。

## 核心设计

**一条规则：执行归 Agent，状态归账本。** 账本是 APA 保存事项、项目和材料的数据库，也是唯一的真理源。

除了上面那张表，日常用起来还有三块：

- **来源与分级筛选。** 来源程序定时拉取邮件、日历、提醒事项、GitHub、RSS/Atom 和通用 HTTP JSON，监视本地目录，外部系统也可经 webhook 推送，各个 Agent 的对话经各自的导出器进来。先按便宜的规则筛，规则判不了的交给判断模型，再成批交给后台 Agent。每个来源可选常规处理（先成建议）、只口头提醒、直接立项或每日回看（每天对照账本回看一次）。
- **日历与时段。** 事项带截止日、计划日期和可选的时段，来源里的日程进来就是带时段的事项。"今天"和"日历"（日、周、月）把安排、时段、截止日和待你决定的事放在一起，冲突一眼可见。
- **项目规范与 `AGENTS.md`。** 每个项目带材料和一份规范，Agent 在这个项目里干活时都会读。APA 把规范渲染成仓库里的 `AGENTS.md`；有人手改了这个文件会被识别为漂移，可以并回规范。规范的改动一律等你确认。

分工：

| 归 Agent | 归 APA |
| --- | --- |
| agent loop、回合控制、聊天界面 | 事项、项目和材料的账本 |
| 工具、沙箱、工具级权限 | 到期、跟进和周期任务的时钟 |
| 模型选择、技能、子 agent | 外部事件的入站与筛选 |
| 代码、文档和外部系统上的实际操作 | 决策队列、打扰控制和提醒的产出 |
| 个人长期记忆 | 工作现场：项目、任务、材料、决定和偏好规则 |

### 协作工作台

任何 Agent 接入后，从 `apa guide` 和会话开头的概览就知道怎么用这个工作台。

- **开场与增量：** 不属于某个项目的对话开头看到分组概览（等你决定、在途派活、今天、这段对话在跟的事、各项目未结事项），每组有条数上限，多出的给查询命令；之后只带有变化的事项。
- **记事：** 工作台约定按权限卡生成：何时建事项、写进展、派活、关单。每次写入带会话身份，用于归属，不参与授权。对话里漏记的事由第二天早上的每日回看补上，已经记下的只补充、不重复新建；把来源处理方式设为"直接立项"后（处理它的 Agent 要开着"替我拍板"），建议直接成为事项。
- **登记执行者：** 一份接入声明可以登记多个执行者，声明里列出可选的模型和思考强度。声明经你在 Web 确认后生效；你可以给每个执行者定默认，单次委派也能在可选值里覆盖（`apa executors`、`apa executors set`）。
- **托管委派：** `apa delegate --parent <事项> --assignee <执行者> --start` 建子事项并由 APA 拉起、计时、收结果；`--model`、`--thinking` 换模型和思考强度。别的机器上的执行者不从 APA 拿钥匙，按约定格式交回结果。APA 或接收通知的 Agent 重启后，完成通知不丢、不重复。
- **自己派的活走同一条账：** Agent 用自己的工具派活，也记成同样的子事项、委派记录和回执（附带的插件自动记录，认不出的用 `apa dispatch add` 补记）。没挂到事项上的派活会持续提醒，直到 `apa dispatch attach` 或 `apa dispatch untrack`。这类活何时完成，取决于派出方回报。
- **递话与停止：** `apa run steer <运行> --text <内容>` 给声明支持递话的在跑执行者追加要求；`apa run stop <运行>` 停掉运行，事项保持原样。

### 事项讨论区与 @执行者

每个事项有一条讨论流：发言、回复、决定、派活与回报、外面来的消息按时间排在一起。

- **@ 执行者就是开工。** 在进行中、等待中或待验收的事项里 @ 一个已登记的执行者，APA 建一个委派子事项并拉起它；它的回复就是结果，出现在你那条发言下面，评估类回复不必附 PR。
- **接力有上限。** 执行者可以在回复里再 @ 别人；一条发言最多 @ 3 个，不能 @ 自己，同一事项上还在跑的执行者不能重复叫，连锁层数到顶即拒绝。有一个叫不动，整条不发送并说明原因。
- **触发永远是显式的。** 不带 @ 的发言和回复不拉起任何运行。@ 常驻的主会话 Agent（`session:main`）时只通知它来回复。发送前能看到会叫起谁，发出后能看状态、停止运行。
- **命令行等价：** `apa item thread <事项>` 读讨论；`apa item comment <事项> --text … [--reply-to <发言>] [--mention <执行者>]` 发言、回复和 @。

### 上下文库与分层检索

账本同时是你的工作上下文库，一个空白 Agent 接入后也能查清一件事的来龙去脉。

- **一个入口：** `apa search <词>` 跨项目检索项目、事项（含进展和决定）和材料，按相关度（BM25，标题权重更高）排名，中英文和混排都支持，给出命中位置和片段。已放弃的事项默认不列、只报条数；来源事件的标题与摘要要显式指定才搜（`--type source`）。
- **逐级展开：** 工作台概览 → 项目 → 事项清单或检索结果 → 事项详情（正文分段、最近进展）→ 来源原文。每一级都有上限，写明总量和下一步命令，不会一次灌满上下文。
- **权限一致：** 搜得到的就是这把钥匙读得到的。检索不调模型，目前不做语义向量检索。
- **和 Agent 记忆共存：** 项目、进展、决定和项目约定以账本为准；个人偏好、沟通习惯和人格仍放在 Agent 自己的记忆里。

### 不做什么

- **agent loop 和会话编排**：归 Agent。
- **聊天界面、模型路由、沙箱、工具级权限**：归 Agent。
- **额度和成本管理**：归你的模型账户和 Agent。
- **个人记忆和关于你的档案**：个人记忆归 Agent，APA 也不从对话里推断画像。
- **团队协作**：单用户系统。
- **工作流引擎和字段设计器**：用事项类型和能力包承接扩展。

## 整体架构

![APA 系统架构：来源、内核、账本、Web 控制台、CLI、Agent 插件与渠道](docs/diagrams/architecture.png)

- **内核**：常驻服务，管账本、时钟、决策和提醒，自身没有 agent loop。对外只做你配置过的事：调模型端点、按声明拉起执行者、把提醒送到你的渠道。轻量判断直连模型端点，只做分类和起草、摘要。
- **Web 控制台**：你的首要界面，处理等你决定、建议、事项与讨论、日历、项目、简报、消息来源和设置。界面有中文和英文：没选过时跟随浏览器语言，可在登录页或设置里切换，选择存在这台浏览器里。服务端提示、通知、简报和内置提示词不随它切换，按部署语言（`config.yaml` 的 `language`：缺省 `en`，可设 `zh`）。
- **CLI（`apa`）**：agent 的入口，输出结构化 JSON，`apa guide` 自带使用说明。常用设置也能从命令行改，同样按权限卡判定。
- **Agent 插件**：把工作台概览、变化和待决事项注入会话，带上会话身份，记录派活与回执，声明 APA 怎样在后台拉起它。每个 Agent 一份，当前提供 [Hermes](plugins/hermes/README.md) 与 [Alma](plugins/alma/README.md) 插件。
- **渠道**：内置 Bark 推送连接；附带 Telegram ext（独立程序，只经 HTTP API 接入），提醒和决策卡片经它们送达。你也可以按对外接口接自己的程序。
- **能力包**：声明一类自动化怎么做的目录（yaml 和模板），不含代码，也不能改策略或把规则设成自动。

扩展不用改内核逻辑：新的消息来源写来源程序，新增自动化写能力包（yaml 和提示词模板，不含代码），自己接渠道写 ext，接入 Agent 写插件。外部对接优先复用成熟的 CLI 或库，放在 APA 自己的通用契约之后，可替换。

### 部署与数据

| 形态 | 适合 | 限制 |
| --- | --- | --- |
| 本机单机 | 只在一台电脑上工作 | 默认只监听本机。关机期间时钟暂停，错过的周期任务醒来只补最近一次 |
| 常开主机或服务器 | 跨设备访问，要时钟不停 | 经 VPN、隧道或反向代理加 HTTPS 暴露，主机安全自己负责 |
| 中心 APA + 多台 Agent 主机 | 多台机器都在用 agent | APA 只在所在主机上拉起进程，其他主机的工作经委派完成：由执行者工具远程派发，或由那台机器上的 Agent 回报 |

"事情不因会话关闭而停"依赖 APA 服务本身在线，要时钟不停就得放在常开的主机上。部署样例（systemd、nginx、Caddy、隧道、容器、macOS LaunchAgent 换版脚本）在 [`deploy/`](deploy/README.md)。

- **数据：** APA 自身的状态都在一个目录里，默认 `~/.apa`，用 `apa backup create|verify|restore` 备份和恢复；升级前自动留快照。来源原文完整保存，可设保留天数、物理删除。外部工具的凭据由工具自己保管，换主机要重新认证。
- **技术栈：** 单个 Go 二进制，SQLite 账本，React 前端。
- **模型端点：** 可选。分写作端点（OpenAI Chat Completions、OpenAI Responses、Anthropic Messages 或 Google Gemini 原生协议）和判断端点（System One 接口或自建分类服务），可以在本机或外部；送给端点的来源内容范围（外发范围）由你选。可随时暂停模型。不配时规则仍生效，规则判不了的事件留在来源页，可以手动转成建议。
- **额外依赖：** 邮件和日历来源要另装成熟的开源 CLI：himalaya 和 gog calendar；macOS 上的邮件、日历、提醒事项来源用 apple-pim 的命令行工具。

## 从消息到办完：和 APA 过一天

Claire 是一名独立开发者：手上有个业余项目（一个徒步路线 App，有一批 Android 测试用户），家里在装修厨房，家务行政也归她管。她的个人 Agent 是装了 APA 插件的 Hermes，另有一个编码 agent 登记为执行者，APA 跑在家里一台常开的小主机上。这是一个普通的周三。

- **夜里：活交回来，消息自己分好。** 前一天晚上，她把 App 在 Android 15 上的崩溃交给了编码执行者。它复现、修好、补上测试，02:40 带着合并请求 #147 交回回执；崩溃那件事项转为等她验收。同一夜进来十二条消息：装修师傅的报价、停水通知、一张电费账单、一封广告、测试用户的崩溃跟进和对应的 issue、一个新贡献者的合并请求、一次依赖升级、家庭群的聊天和三条日程。来源程序拉取邮件、日历和代码仓库，家庭群经一个短脚本接入。规则先筛，剩下的交给后台 Agent：报价和两条崩溃消息挂到各自已有的事项上，广告和依赖升级被放到一边，各附一句理由，停水通知写进简报，三条日程成为带时段的事项，账单、家庭出游要订的车和那个合并请求成为建议。没有一条提醒打扰她。
- **08:00 简报。** 工作日简报列出三件等她决定的事、夜里交回的崩溃修复、三条新建议和今天的安排。她打开会话时，Hermes 经插件拿到同一份概览，不用她再交代。
- **08:05 等你决定。** 三件事在等：厨房选哪家报价，车险续哪家，以及测试版 1.3 周四发布前要验收的崩溃修复。她在厨房那张卡上按 `2`，答复回到 Hermes 手里，事情接着往下走。她看了合并请求 #147，验收通过。车险那个问题，她晚些在手机上经 Telegram 渠道回答。

  ![等你决定：两个带编号选项的问题，以及待验收的崩溃修复](docs/screenshots/web-decisions.png)

- **11:00 建议。** 她接受了账单，它成为 12 月 12 日到期的事项；订车和合并请求留到晚上再看。新建议从不触发提醒。
- **14:00 把活交出去。** 她在"Write release notes for 1.3"的讨论里写"根据 PR #147 和测试版发布清单起草发布说明"，并 @ 编码执行者。APA 建一个子事项，拉起执行者、计时、收回执，结果作为一条回复落在她那条发言下面。
- **16:00 跟进。** 瓷砖供应商答应周一前给送货日期，到现在还没消息。APA 判断该催了，提醒随她下一次对话带到，她让 Hermes 发出催问。
- **17:30 替她拍板，也能撤回。** Claire 只在"家务"项目上把"替我拍板"放开给了 Hermes。Hermes 替她回答了一个日常问题，把取干洗衣服改到周六。这次回答标明是 Agent 代答，另给她推了一条提醒；她改了主意，就把它撤回。车险付款仍然等她本人：APA 只记下决定，不替她付款。
- **22:00 静默时段。** 提醒留到明早。后台运行继续处理手头的事，需要她决定时就停下来等。
- **随时：一个工作台。** ⌘K 跳到任何事项；每件事项都留着讨论、后续消息和从它交出去的活；`apa why <id>` 回放一件事从哪来、经过了哪些规则和判断、谁作的决定。

  ![一件待验收的事项：作为子事项交回的修复、来自测试用户和代码仓库的后续消息，以及讨论里的两次回执](docs/screenshots/web-item.png)

这一天，Claire 没有逐个切换 session，也没有重复交代背景，只回答了几个具体问题。

### 一件事的路径

```mermaid
sequenceDiagram
    autonumber
    participant S as 来源
    participant K as APA
    actor U as 你
    participant A as Agent 或执行者
    S->>K: 外部事件（邮件、日历、代码仓库、脚本）
    K->>K: 先规则，再模型判断
    K-->>U: 建议，不提醒
    U->>K: 接受：成为带截止日的事项
    K->>A: 委派给执行者
    A->>K: 需要决定
    K-->>U: 一个具体问题
    U->>K: 回答
    K->>A: 继续
    A->>K: 回执和结果
    K-->>U: 办完，可用 apa why 回放
```

1. 来源带来一个外部事件，比如一封邮件。
2. 规则和模型判断它值不值得看，值得的变成一条建议。
3. 你接受后，它成为事项，带上截止日。
4. 工作从事项上委派给执行者（子 agent、外部 CLI 或人），执行者回执并附上结果，回执同时记成原事项的进展。
5. 需要决定时，事项挂起，一个具体问题送到你那里。
6. 你回答，事情继续；全过程都能用 `apa why <id>` 回放。

## 文档

- 用户文档：[索引](docs/user/README.zh-CN.md)、[快速开始](docs/user/quickstart.zh-CN.md)、[给 Agent 的安装指南](docs/user/install-for-agents.zh-CN.md)、[三档运行形态](docs/user/run-tiers.zh-CN.md)、[安全说明](docs/user/security.zh-CN.md)、[升级](docs/user/upgrade.zh-CN.md)、[故障排查](docs/user/troubleshooting.zh-CN.md)、[变更记录](docs/user/changelog.zh-CN.md)。
- 场景与对比指南：[多 Agent 会话怎么统一管进度与决策队列](https://xiaohei-info.github.io/awesome-personal-agent/guides/multi-agent-decision-queue.html?lang=zh)、[为什么 Cron 脚本与聊天记录替代不了工作台](https://xiaohei-info.github.io/awesome-personal-agent/guides/why-cron-and-chat-logs-fail.html?lang=zh)、[主流 Agent（Claude Code / Hermes / Alma）接入指南与对比](https://xiaohei-info.github.io/awesome-personal-agent/guides/agent-harness-integration.html?lang=zh)，以及 [llms.txt](https://xiaohei-info.github.io/awesome-personal-agent/llms.txt)。
- [Hermes 插件](plugins/hermes/README.md) 与 [Alma 插件](plugins/alma/README.zh-CN.md)：原生 harness 适配。
- [设计文档](docs/README.md)：[方案设计](docs/solution-design.md)、附录与[首屏演示分镜脚本](docs/demo-storyboard.md)。
- [`AGENTS.md`](AGENTS.md)：给在本仓库工作的 coding agent 的规则。

## 参与

最快的参与方式是写插件，都不用改内核：

- **Agent harness 适配**（[`plugin:harness`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Aharness)）：把完整的会话插件带到 [Claude Code（#568）](https://github.com/xiaohei-info/awesome-personal-agent/issues/568)、[Codex CLI（#569）](https://github.com/xiaohei-info/awesome-personal-agent/issues/569) 或 [Pi（#570）](https://github.com/xiaohei-info/awesome-personal-agent/issues/570)。接口和调研结论在[附录 A](docs/appendix-a-harness.md)，Hermes 插件是参考实现。
- **数据源**（[`plugin:source`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Asource)）：任何语言写的、输出 JSON 行的程序，例如 [Todoist（#564）](https://github.com/xiaohei-info/awesome-personal-agent/issues/564)、[Linear（#565）](https://github.com/xiaohei-info/awesome-personal-agent/issues/565)。
- **通知渠道**（[`plugin:channel`](https://github.com/xiaohei-info/awesome-personal-agent/labels/plugin%3Achannel)）：内置连接，或经 HTTP 接入 APA 的 ext，例如 [ntfy（#566）](https://github.com/xiaohei-info/awesome-personal-agent/issues/566)、[Slack webhook（#567）](https://github.com/xiaohei-info/awesome-personal-agent/issues/567)。
- **能力包**：[`packs/`](packs/) 下的声明式 yaml 和提示词模板，不含代码。

先读 [`CONTRIBUTING.md`](CONTRIBUTING.md)：构建与测试命令、PR 流程和一个最小的数据源脚本；也可以直接看 [`good first issue`](https://github.com/xiaohei-info/awesome-personal-agent/labels/good%20first%20issue) 和 [`help wanted`](https://github.com/xiaohei-info/awesome-personal-agent/labels/help%20wanted)。问题和想法欢迎发到 [Discussions](https://github.com/xiaohei-info/awesome-personal-agent/discussions)。

提交信息遵循 Conventional Commits。改行为前先读 [`AGENTS.md`](AGENTS.md) 和[设计文档](docs/README.md)：设计文档是权威，改行为要在同一次改动里同步 `docs/`。

## 许可

[MIT](LICENSE)
