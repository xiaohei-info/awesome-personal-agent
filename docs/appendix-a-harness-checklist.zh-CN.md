# 附录 A.7：Harness 接入清单（最佳实践，中文版）

英文正文见 [appendix-a-harness.md §A.7](appendix-a-harness.md#a7-harness-integration-checklist-best-practices)，两份保持一致。对接新 harness 时逐条对照。每条写现象、根因、插件侧做法、Hermes/Alma 的现成做法。内核已解决的问题（运行级凭据与身份跨进程传递、主会话 ID 设置项、交差判定）不在此列。

## A.7.1 只导出本人的对话：跳过后台会话、系统轮与宿主包装
- **现象**：每日回看把定时任务回显、后台整理器、异步委派完成通知、APA 自己的后台提示词当成本人说的话，或读到宿主每轮塞的样板。
- **根因**：宿主把系统轮也放在用户通道，后台与定时会话和本人的会话存在同一个库里，转发或引用的轮次外面还包着宿主自己的段落；回看 APA 自己的运行还会成环（主文档 §9.3）。
- **导出器**：读存下来的原话，不读送给模型的内容。整会话跳过不是本人在说话的（插件的无头运行包装标记过的、定时、一次性与子 Agent 会话）；按宿主自己的标记（display kind、metadata 标志、已知前缀）跳过单条系统轮；去掉宿主的包装。APA 自己的资料外壳与推送交给内核在入账时统一剥离。宁缺毋滥：认不出是本人的不导出。会话 id 放进 `Session-Id`，内核据它略过 APA 自己运行的会话。
- **现成**：Hermes `plugins/hermes/export/hermes-apa-export`（`DROP_KINDS`、`DROP_PREFIXES`、`exclude_sources`、`apa-state/headless` 标记）。Alma `plugins/alma/export/alma-apa-export`（`DROP_FLAGS`、`human_sources`、`REPLY_WRAPPER`、`SYSTEM_REMINDER`，跳过无头运行、定时与无痕对话）。

## A.7.2 系统提示进不去时常驻说明的落点
- **现象**：常驻说明到不了模型，或只在部分轮次到。
- **根因**：有的宿主不开放系统提示钩子（Alma 的 `chat.system.transform` 不触发）；全局规则文件和 shell hook 也改不了系统提示。
- **插件**：改写宿主载入系统提示的用户档案文件里的受管区块，只写标记之间，其余逐字节保留；标记不成对就不动；原子写，保留软链；每次启动与每条消息按需重渲染。兜底：写在线程首条消息，已写记录落盘。
- **现成**：Alma `plugins/alma/lib/standing.mjs`（`USER.md` 的 `<!-- apa-alma:begin -->` 区块）、`inject.mjs` 兜底。Hermes 用系统提示钩子（`plugins/hermes/inject`）。

## A.7.3 推送（wake）投递方式必须由用户显式选择
- **现象**：推送只剩一句摘要，超时时只有空标题，或主会话收不到。
- **根因**：宿主自己的外来消息分拣会先过小模型，判成通知时主会话收不到正文，wake 的后续动作丢失。
- **插件**：三选一：直推主会话（推荐）、走宿主分拣、关闭。默认留占位；未选择时声明与健康检查提示、启动告警、首次推送失败并说明原因，不静默选一个。通知回原会话由 APA 内核投递矩阵按类控制，插件不设专用开关（A.7.10）。
- **格式**：推送正文是内核渲染好的一个闭合块（提醒、决策、简报与健康告警是 `<apa-push kind="…">`…`</apa-push>`，唤醒是 `<apa-wake run="…" item="…">`…`</apa-wake>`，决定 134），插件整段原样注入，不拆、不改、不加前缀。
- **现成**：Alma `plugins/alma/lib/wake.mjs`（`wakeMode`、`WAKE_MODES`、`WAKE_THREAD_PLACEHOLDER`）。Hermes `plugins/hermes/wake`。

## A.7.4 别跟宿主自己的硬规则打架
- **现象**：写代码的活没走 APA 委派，或命令被拦。
- **根因**：宿主系统提示写死规则（Alma：写代码一律交 herdr），且有按命令文本匹配的闸门；插件做工具硬拦截或往命令里加放行标记会撞上。
- **插件**：只在提示词里软引导；不拦工具调用，不往命令里加放行标记。`prefer-delegate` 硬拦截已在 PR #585 删除。
- **现成**：Alma `plugins/alma/lib/prefer_delegate.mjs`（`DELEGATE_GUIDANCE`，仅提示词）。

## A.7.5 提示词缓存
- **现象**：装插件后缓存命中率降、费用升。
- **根因**：系统提示或更早轮次一变，从变处起缓存失效。
- **插件**：注入只放最新一轮消息末尾，不改系统提示中段；不加每轮会变的文字（时间、计数、随机 id）。插件升级会改工具定义，整段缓存失效一次属预期。宿主自发轮次工具集变少、提示里的时间线索与引用对象会变，属宿主问题，插件别再叠加会变的段落。
- **现成**：两个插件都只注入内核 `apa context --format inject` 的输出，工具定义保持静态（`plugins/alma/lib/inject.mjs`、`tool_defs.mjs`，`plugins/hermes/inject`）。

## A.7.6 宿主对后台结果的长度限制
- **现象**：后台运行的结论回到主会话时被截断。
- **根因**：Alma 对后台 run 回主会话的文本超 1500 字截断。
- **插件**：回传内容保持简短，长结论落文件、回传链接。
- **现成**：代码里没有强制，写进该宿主的运行说明。

## A.7.7 插件加载与上线
- **现象**：宿主不加载插件，或升级后插件掉线。
- **根因**：Alma 不认插件顶层目录是软链；链到代码仓的插件会随检出变动；热加载失败会让插件掉线。
- **做法**：装成真实目录，目录里的条目链到随 APA 二进制版本安装的插件目录（`~/.local/share/apa/plugins/<版本>/<宿主>/`），不要链到代码仓。升级用 `install.sh --if-linked` 重指，`apa doctor` 在链接指向别处时告警。上线后要求重启宿主并提示用户，不要自己尝试不重启热载。
- **现成**：`plugins/alma/install.sh`、`plugins/hermes/install.sh`、`deploy/launchd/update.sh`、doctor 的插件链接检查。

## A.7.8 先定义认哪些派活，并给每条拿到句柄
- **现象**：派活一直显示「正在跑」；或普通命令（比如搜代码时提到某个工具名）也留下派活记录。Alma 上见过：按字样匹配、没有句柄的幽灵记录（事项 `itm_caf47f3169b4692b`）。
- **根因**：插件靠猜（例如按命令文本里的字样）认派活，又没有句柄；没有事项也没有句柄，结果回报、续接和对账判失联都无处挂。
- **插件**：harness 若有调外部 agent 的命令，插件必须自己定义怎么识别：只认插件明确定义了形状（工具名/命令形状）的调用，逐参数校验，不按命令文本里出现某些字样去模糊匹配。识别出的每条派活都要能拿到可回查的句柄（会话号、agent 名等，由插件按自身机制定义），结果回报、续接和对账判失联都靠它。识别不了或拿不到句柄的不自动记，交给模型显式用 `apa dispatch add` 记录。
- **原生子 agent 不捕获**：宿主自己的子 agent/子任务工具拿不到在父回合之外还能回查的句柄，完成钩子也不带事项，捕获只能按提示词文本猜记录和回报。插件对它不记也不回报（后台运行里子 agent 的 token 用量照常累加进运行用量）。改由常驻说明约定：一次性的只读检索不记；要跟踪的工作由父级先建子事项、在任务里写明事项 id 并要求子 agent 自己维护 APA；在事项上干活的子 agent 自己写进度、派活和 `apa report`。
- **正例**：Hermes 的 receipt 部分只认 paseo 命令形状，带 paseo agent 名作句柄；不挂 `delegate_task` 与 `subagent_stop`：`plugins/hermes/receipt/__init__.py`，形状定义在 `plugins/hermes/tools/dispatch.py`。
- **现成（Alma）**：`extractDispatchFromTool` 把命令拆成简单命令，只认真正执行的 `alma herdr new|send` 与 `paseo run|send`（含 `paseo-profile-run`），选项一遍读完，`--host <H>` 这类选项的值不会被当成 profile 或会话；句柄取输出里的 pane/agent id（`send` 取 `--pane` 或 agent id 参数），拿不到或参数不合 Alma 的形状就不记。新会话一次 `apa dispatch add`，带点名的事项与执行者：该事项不是这个执行者未关闭的委派子事项时，内核记成未挂事项的派活、把该事项记作 `about`，插件再以该事项为父 attach 上去，由内核建委派子事项。`send` 与 Hermes 一样只带会话，内核续接到该会话之前所在的事项。`Task` 不捕获，`chat.subagent.didComplete` 只累加用量：`plugins/alma/lib/receipt.mjs`。

## A.7.9 Hermes 接入方运维注意（非插件代码要求）
- ACP 只是客户端，回合跑在网关。
- 网关只在无消息平台、无待跑定时任务、无客户端连接时才闲置自退；不要指望关掉一个客户端它就退出。
- 外置卷以 `noowners` 挂载时，launchd 拒读其上的临时 plist，冷启动失败；launchd 文件与网关工作文件放系统卷。

## A.7.10 通知回原会话：内核按类控制，插件只在目标已不存在时降级
- **现象**：在旁支会话里发起的流程或委派，决定卡或结果回到了主会话，脱离上下文；或开了回原会话后，因原会话一时忙而把同一件事的通知散落到主会话，或同一条投递了两次。
- **根因**：发起写入上不带会话标识时，内核只能指向主会话的 wake 路由；若插件对任何错误都降级，原会话只是一时忙，通知也会被挪到主会话。
- **插件**：发起写入（`apa_flow_start` / `apa flow start`、`apa_propose` / `apa_source_propose`、`apa_delegate`、`apa_dispatch` `attach`、带 `--mention` 的评论）都用 `--session` 传当前会话标识（Hermes 用 gateway `HERMES_SESSION_KEY`），不经环境变量传。插件不设专用开关：哪类通知回原会话由内核投递矩阵（`disturb.delivery.rows.<行>.session`，默认主会话）统一控制。领取到的投递带非空 `origin_session` 时一律先投 `origin_session`；只有目标永久不存在（如 404/410 或宿主拒绝）或校验不通过时才带 warning 降级回默认 wake 目标；瞬时失败（409 忙、5xx、网络错误或超时）调用 `POST /deliveries/{id}/fail` 交内核退避重试。拼进 URL 或路径前校验 `origin_session`（拒绝空值、`.`、`..`、`/`、`\`、控制字符，其余做 URL 编码）。`ack` 的 `external_ref` 记实际收到的会话；进程内保存「投递 id → `external_ref`」，`ack` 丢失时不重复投递。契约细节见英文版 §A.1「Standard plugin configuration and delivery parameters」。
- **现成**：Alma `plugins/alma/lib/tool_defs.mjs`（`apa_flow_start`）、`plugins/alma/lib/wake.mjs`（`isSafeThreadId`、`deliverToAlma`、`postToThread`、`injectedNotices`）。Hermes `plugins/hermes/tools/__init__.py`（`apa_flow_start` 与所有发起写入工具统一用 `_origin_session` / `current_session_key`）、`plugins/hermes/wake/__init__.py`（`_is_safe_session`、按 `MEAS-HOST-INJECT-UNKNOWN` 拦截非 gateway 键回退、`_inject`、`handle_notice`、`_injected`）。两个插件均已按上述规则收紧。
- **活跃流程管辖下**（W29，尚未实现；主文档 §7.4、§13.6）：子事项自身或父链上有未结束的流程时，内核根本不入队 `delegation:` 投递，插件没有可路由的东西；结果由推进器带进下一回合说明，只唤醒协调者一次。已启动委派与流程自身回合运行的停止、中断通知同理。插件不得从事件或讨论流里自行拼出这类通知，否则同一个结果会唤醒会话两次。流程外的委派照上面的规则办。
