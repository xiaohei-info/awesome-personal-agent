English version: [English](troubleshooting.md)

# 故障排查

第一步永远是 `apa doctor`：它只读、不改配置，覆盖数据目录与版本、运行配置、运行形态、模型端点、来源、能力包、Agent 插件、重复提醒、渠道与导出。`apa doctor --json` 给出结构化结果。Web 健康页能看到内核一侧的同一份检查。

## 症状与处理

| 症状 | 原因 | 处理 |
|---|---|---|
| 每条 `apa` 命令都以退出码 2 结束并提到 `APA_URL` 或 `APA_TOKEN` | 环境里还留着旧的地址或 token；CLI 不再读取它们，所以拒绝而不是猜 | 从终端或 harness 的配置里删掉（常驻网关要重启才会忘掉），再用 `apa login` 或 `apa login --as <名字>` 保存钥匙 |
| `apa` 提示没有凭据，或 `apa whoami` 显示的 Agent 不对 | 选中的钥匙文件不存在：`--as <名字>` 或 `APA_AGENT=<名字>` 指向一把从没保存过的钥匙；CLI 不会退回别的钥匙 | 在那台主机上执行 `apa login --as <名字> --url <地址> --token -`，或改正名字 |
| `apa` 在 stderr 打出 `apa: warning: ... uses the default login` | 没给 `--as` 也没设 `APA_AGENT`，这次用的是 `<APA_HOME>/credentials.json`，而它是别的 Agent 的钥匙；账本会记在那个 Agent 名下 | 在 harness 里于其配置写 `APA_AGENT=<名字>`，并用 `apa login --as <名字>` 保存它自己的钥匙；自己用时换一把不属于任何 Agent 的钥匙登录。`apa doctor` 会列出缺钥匙或钥匙存错名字的 Agent |
| `apa serve` 拒绝启动，提示 `public_url` | 监听地址不是本机，但没有配置 https 的 `public_url` | 在 `config.yaml` 写上 https 的 `public_url`，或改回只监听本机 |
| `apa serve` 拒绝启动，提示数据结构版本 | 二进制比账本旧；旧版本拒绝打开版本更高的账本 | 换用匹配的新版本二进制；需要退回旧版本见[升级与回退](upgrade.zh-CN.md) |
| 登录返回 429 | 同一来源地址连续失败 5 次后锁定 15 分钟 | 等待 15 分钟；忘记口令时在主机上运行 `apa init --reset-password`，账本不动 |
| 升级后要重新登录 | 升级后已有登录会话全部失效 | 用原口令重新登录一次 |
| 事件停在“未判定”，原因 `outbound_unset` | 来源还没有为外部端点选外发范围 | 在 Web 的“设置 › 模型”为该来源选一次外发范围，选定后自动重判 |
| Agent 或脚本读到的事项正文为空、带 `content_scope`，或读来源返回 403 `out_of_scope` | 它用的是外部钥匙，没给这个来源或只给了“只有标题”；升级后旧钥匙一律是外部的 | APA 内部用的钥匙在 Web 改成“APA 内部”；外部程序的钥匙按需给来源 |
| 事件停在“未判定”，原因 `model_unavailable` | 没有可用的模型端点，或端点暂时不可用 | 查 `apa doctor` 的“模型端点”；端点恢复后自动重判（受 `unjudged_rejudge_days` 控制） |
| 起草建议逐条失败，“测试连接”或 `apa doctor` 报 `draft_schema`（“起草建议的输出不合格”） | 生成端点没有守结构化输出约束；常见于网关把一种接口转成另一种（如对话补全转成消息接口）时丢掉约束 | 在“设置 › 模型 › 写作模型”按端点实际讲的接口换协议（经网关接 Claude 模型选“Anthropic Messages”，接 Gemini 模型选“Google Gemini 原生”），再点“测试连接”；结果里的形态说明端点返回了什么（附录 D.7） |
| 事件停在“未判定”，原因 `models_paused` | 你在“设置 › 模型”暂停了模型 | 拨回“运行中”；之后的新事件立即被判断，这些事件按 `unjudged_rejudge_days` 自动重判，或按积压放开处理 |
| 影子打分或放开重判返回退出码 6，`models_paused` | 模型已暂停，这两步需要调用模型 | 先在“设置 › 模型”恢复，再执行；只跑规则不受影响 |
| Agent 的操作被拒，退出码 23，`tier_closed` | 这个 Agent 的档位没放开这一档（默认只整理） | 点错误里的链接自己处理；想长期放开，在“设置 › Agent”的卡片上改档位 |
| Agent 的操作被拒，退出码 20，`hard_line` | 这是造新权力的事（发钥匙、填凭据、改工具权限等），只有你能在 Web 做 | 点错误里的链接到设置页自己做 |
| Web 上弹出“再输一次口令” | 造新权力的操作要求 10 分钟内输过口令 | 输入登录口令后操作自动重试 |
| 提醒比以前少 | 日上限 `disturb.daily_cap`（默认 20）生效，超出的提醒只留 Web 未读；或设置了静音 | 在 Web 查看未读；不想要上限时把 `disturb.daily_cap` 设为 `0` |
| 用户能力包没有生效 | 包里用了已移除字段（如 `confidence_threshold`、`escalate_to`）或判断型模板缺 `on_undecided`，整包被拒绝，同名内置包生效 | 按健康视图或 `apa doctor` 列出的字段改写 |
| 来源认证失败（退出码 2） | 来源凭据过期 | `apa source auth <id>` 重新认证；外部工具的登录用工具自己的命令 |
| 任务型运行拉不起来 | Agent 未安装、未登录或不可执行，或还没在“设置 › Agent”允许它在后台运行 | 事项会转 `needs_input`；查 `apa doctor` 的“Agent 插件” |

## 看一件事为什么是这样

在 Web 上：消息来源里展开一个来源，"最近的消息"点一行就是这条消息的处理经过——从哪进来、发件人是否已核实、命中哪条规则或判断模型给了多大把握、结果、起草成败、后来你和 Agent 做了什么；“原文”一栏显示这条消息入账的完整原文，并标出送给模型的字符数与是否被裁剪。事项详情的"经过"开头接着它来自的消息。打开"设置 › 通用 › 显示原始值"可以看到每行背后的原始记录。

命令行：`apa why <事项或运行 id>` 按 Event 回放来龙去脉：来源事件、命中规则、每一级判断的结果与定案者、接受人、最终决定。入站判断是否“把握低”也在这里看。

## 反馈问题时附上什么

`apa version` 的输出和 `apa doctor --json` 的结果。它们不含账本里的用户内容。不要附上 `config.yaml` 之外的数据目录文件：`sources/` 与 `webhook-keys/` 含凭据。
