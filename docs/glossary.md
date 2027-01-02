# Terminology (Chinese → English)

Source of truth for wording: the Web UI's English copy (`web/src/app/vocab.ts` en block from line 541, `web/src/app/registry.ts` page titles, `web/src/app/strings.ts` header glossary, `web/src/features/*/strings.ts`). Where the UI has no term, the choice follows the CLI / package / field name, otherwise plain English. The English documents are primary; the Chinese terms are listed so that the Chinese UI, the Chinese user documents and older records map onto one vocabulary.

## Conventions

- **Code values stay verbatim** in backticks: phases (`needs_input`), modes (`observe`, `auto`), exit-code names (`tier_closed`), field names (`due_at`), event types, CLI commands. Prose may add the UI label: "`observe` (shown as *Trial* in the UI)".
- **Agent** (capital A) = a connected agent harness / the product concept, as the UI does ("Agent background runs", "Agents and executors", "Agent plugin"). Lowercase **agent** for the generic thing (agent loop, sub-agent, "agent harness"), as in `actorType.agent`.
- Domain nouns are lowercase in prose: item, project, material, guideline, executor, proposal, source, brief, ledger, capability pack, permission card. Capitalize only as UI page names when you mean the page: *Items*, *Proposals*, *For you to decide*, *Executors*, *Sources*, *Schedules*, *Usage*, *Settings*, *Diagnostics*, *Today*, *Running*.
- Entity names already written in English in the design (Item, Project, Material, Revision, Guideline, Event, Actor, Timer, Delivery, Source, Run) keep their capitalized form when referring to the entity type in §6.
- 本人 = **the owner** in design prose; **you** in README/user docs and UI-facing text (UI convention per `web/src/app/strings.ts:19`).
- Section signs `§6.14`, decision numbers ("Decision 94"), `file:function` refs, exit-code numbers are preserved exactly.
- Cancelled items: "~~…~~ **Cancelled (2026-11-20)**: <reason>".
- No marketing tone; prefer short plain verbs.

## Core objects

| 中文 | English | Note / source |
|---|---|---|
| 事项 | item | `app/strings.ts` glossary; page *Items* |
| 子事项 | child item | no UI term; pairs with relation `parent` → "Parent" (`vocab.ts:545`); CLI `--parent` |
| 所属事项 / 上级事项 | parent item | relation `parent` |
| 项目 | project | |
| 材料 | material | |
| 托管型材料 / 自有型材料 / 链接型材料 | hosted material / owned material / link material | `materials-hosted`, material `form: link` |
| 规范 | guideline | "Project guideline", "New guideline" |
| 项目约定 / 协作约定 | project conventions / collaboration conventions | |
| 代办约定 | standing rules (the owner's) | `standing_rules`; what an Agent may handle for the owner without asking (Decision 137); not "standing instructions". **Retired by W29** (Decision 138): the text becomes the supplement of the autonomy policy |
| 承接类别 | handling category | `act` on a push: `yours`, `triage`, `decide`, `inform` |
| 修订 / 材料修订 | revision / material revision | |
| 笔记库 | note vault | "Note vaults" |
| 进展 | progress | "Add progress" |
| 账本 | ledger | single source of truth |
| 唯一真理源 | single source of truth | |
| 工作现场 | working context | README "了解工作现场" → "knows your working context" |
| 工作台 | workbench | |
| 工作台概览 / 概览 | workbench overview / overview | "Overview" |
| 上下文库 | context library | |
| 分层检索 / 逐级展开 | layered retrieval / progressive drill-down | `apa search` = search |
| 检索 | search | "Search" |
| 来源原文 / 原文 | source original / original text | "Source originals", "Original" |
| 事项类型: 任务/笔记/承诺/决策/委派/简报/例行任务/目标/目标跟进/流程回合 | task / note / commitment / decision / delegation / brief / routine / goal / goal check-in / flow turn | `vocab.ts:543`; flow turn = kind `flow_turn` (W29); goal check-in (`goal_round`) is history only after W29 ("Earlier round") |
| 优先级 低/普通/高/紧急 | low / normal / high / urgent | `vocab.ts:542` |
| 关系 相关/上级/阻塞/由此派生/取代/依据/产出/纪要 | relates / parent / blocks / derived from / supersedes / basis / output / minutes | `vocab.ts:545` |
| 截止 / 截止日 | deadline (field) / due (UI short) | "Deadline", "Due today" |
| 计划日期 | planned date | `planned_for` |
| 时段 | time slot | `planned_slot`; UI uses both "Time slot" (items) and "Time block" (proposals) — use "time slot" |
| 日历 | calendar | |
| 安排 / 定时安排 | schedule / Schedules (page) | registry `automation` → "Schedules" |
| 久未推进 | stale | |

## Phases (七个固定阶段)

| 中文 | code | UI label (en) |
|---|---|---|
| 建议 | `proposed` | Proposed |
| 进行中 | `open` | Open ("in progress" in prose is fine) |
| 等待中 / 在等 | `waiting` | Waiting |
| 等你决定 | `needs_input` | phase badge "Needs you"; the decisions page/queue is **For you to decide** |
| 待验收 | `review` | To review |
| 已完成 | `done` | Done |
| 已放弃 | `dropped` | Dropped |
| 正在跑 / 卡住了 (派生状态) | running / stuck | "Running", "Stuck" (`ui/strings.ts:64`) |
| 等待对象 等某人/等执行者/等外部回复/等到某个时间 | waiting on: a person / an executor / an outside reply / a point in time | `vocab.ts:544` |

## Decisions, questions, proposals, reminders

| 中文 | English | Note |
|---|---|---|
| 决策 / 决策待办 | decision / decision queue (page *For you to decide*) | `app/strings.ts` says "Decisions"; registry title is "For you to decide" |
| 问题 | question | "Questions" |
| 提问 (`apa ask`) | ask | |
| 代答 | answer on behalf | `app/strings.ts` glossary; `resolved_via: agent` |
| 替本人回答 | answer for the owner | |
| 拍板 | decide | "Decide for me" |
| 建议 / 建议流 | proposal / proposal stream (page *Proposals*) | |
| 接受 / 丢弃 / 驳回 建议 | accept / dismiss a proposal | "dismissed the proposal" |
| 并入建议 | merge into a proposal | "merged into an existing proposal" |
| 立项 / 直接立项 | create an item / Create items (handling mode) | |
| 提醒 | reminder | |
| 触达 | delivery | kernel/delivery; `deliveryClass` |
| 打扰 / 打扰策略 / 打扰控制 | interruption / interruption policy / interruption control | "Reminders and interruptions" |
| 静默时段 / 安静时段 | quiet hours | "Quiet hours" |
| 日上限 / 每天上限 | daily limit / daily cap | "Over today's limit"; code `daily_cap` |
| 合并窗口 | merge window | |
| 暂停提醒 / 静音 | pause reminders / mute | "Reminders paused" |
| 知会 | digest | `app/strings.ts` glossary |
| 简报 / 工作日简报 | brief / weekday brief | |
| 复盘 / 每周复盘 | review / weekly review | UI "Briefs and reviews"; always say "weekly review" to avoid clash with phase `review` |
| 投递 / 投递队列 | delivery / delivery queue | |
| 送达 / 已确认 / 已作废 | delivered / acknowledged / superseded | `vocab.ts:548` |
| 唤醒 Agent | wake the Agent | route `wake` |
| 下次聊天时告诉我 | tell me next time we chat | route `inject` |
| 健康视图 | health view | §15.2 |
| 告警 | alert | |

## Sources and inbound

| 中文 | English | Note |
|---|---|---|
| 来源 / 消息来源 | source / Sources (page) | |
| 来源事件 | source event | permission group "Handle source events" |
| 来源程序 | source program | Source 执行契约 = Source execution contract |
| 接入口 | intake | "Source intake key" (webhook key) |
| 入站 | inbound | inbound pipeline |
| 定时拉取 / 自定义脚本 / 外部送来 / 对话捕获 | scheduled pull / custom script / pushed in (webhook) / chat capture | `vocab.ts:580` |
| 捕获 | capture (retired; history only) | |
| 每日对话回看 | daily conversation review | built-in scheduled review on Schedules page (`/briefs/schedule`, `/settings/daily-review`), `apa source daily-queue` |
| 对话窗口 | conversation window | `conversation.window` |
| 导出器 | exporter | `plugins/<harness>/export` |
| 处理方式 | handling | "Handling" (`sources/strings.ts`) |
| 常规处理 | As usual | `normal` |
| 只口头提醒 | Mention only | `remind_only` |
| 只上日历 | Calendar only | `calendar_only` |
| 订阅的日历 | Subscribed calendar | A source of the pull program `ics-source` set to `calendar_only` |
| 直接立项 | Create items | |
| 筛 / 初筛 | screen / pre-screen | |
| 积压 | backlog | |
| 抽检 / 该看 / 确实不用 | spot check / should see / not needed | |
| 不确定带 | uncertainty band | UI "uncertain band" in one string; use "uncertainty band" |
| 影子模式 | shadow mode | |
| 保守默认 | safe default | UI "Safe default" (`decidedBy.default`) |
| 外发范围 | outbound scope | `app/strings.ts`; values: full = Everything, excerpt = Summary and opening, meta = Title only, none = Nothing |
| 信任的发件人 | trusted sender | "Trusted senders" |
| 跟进消息 | follow-up message | |
| 处置 已并入事项/已成建议/已跳过/还没筛/只进了简报/已口头提醒 | disposition: added to an item / became a proposal / skipped / not judged yet / brief only / mentioned only | `vocab.ts:581` |

## Judgment and models

| 中文 | English | Note |
|---|---|---|
| 判断 / 判断记录 | judgment / judgment record | |
| 概率判断协议 | probability judgment protocol | `probability-judgment/1` |
| 判断端点 | judge endpoint | UI: "Scoring model"; the only model endpoint the kernel calls |
| 打分模型 / 写作模型 | scoring model / writing model | `judgeBackend`; "writing model" only labels history from before the kernel kept only the judge endpoint |
| 判断模板 | judgment template | |
| 专属 agent | dedicated agent | §8 |
| 暂停模型 | pause models | "Models are paused" |
| 自报置信度 | self-reported confidence | |

## Rules, packs, automation

| 中文 | English | Note |
|---|---|---|
| 规则 | rule | |
| 自动规则 | automatic rule | "Automatic rules" |
| 规则模式 关 / 观察(试运行) / 自动(开) | `off` / `observe` / `auto` | UI labels Off / **Trial** / On (`vocab.ts` ruleMode); docs: "observe mode (Trial in the UI)" |
| 观察模式 | observe mode | |
| 提醒类 / 动作类 规则 | reminder rule ("Remind me") / action rule ("Act for me") | `ruleClass` |
| 定时 / 事件触发 | scheduled / on events | `ruleGroup` |
| 能力包 / 能力包实例 / 内置包 | capability pack / pack instance / built-in pack | |
| 枚举动作 | enumerated action | |
| 例行任务 | routine | |
| 目标 / 升为目标 | goal / make it a goal (promote to a goal) | kind `goal`, command `item.promote`; after W29 promotion only changes the kind, and following a goal up is a flow (Decision 138) |
| 节奏 / 长期常驻 | cadence / keep it running | a coordinator flow's `spec.flow.cadence` (schedule syntax) and `budget.max_idle: 0`; they replace the retired goal follow-up frequency and `standing`; the wrap-up question `goal_wrap_up` is gone (open ones moved to `review` at the migration) |
| 主动服务 | Proactive (module) | kernel/proactive |
| 链路深度 / 连锁 | chain depth / chained triggers | `chain_depth_exceeded` |

## Flows and autonomy (W29, Decision 138)

| 中文 | English | Note |
|---|---|---|
| 流程 / 流程事项 | flow / flow item | any item that carries `spec.flow`; not "workflow" (no workflow engine, main document §2.2) |
| 推进器 | the flow engine | `kernel/proactive/flow`, part of Proactive; replaces goal follow-up |
| 驱动方式 剧本驱动 / 协调者驱动 | driver: playbook-driven / coordinator-driven | `driver: playbook` / `driver: coordinator` |
| 剧本 | playbook | pack field `playbooks`; built-in `pr-review`, `change-delivery`, `design-plan`, `doc-plan`, `plan-units`, `unit-delivery`, `release` |
| 环节 | step | turn step, gate step, wait step, expand step, subflow step |
| 回合 | turn | kind `flow_turn`, a child item of the flow |
| 回合结论 | turn conclusion | `advance`, `again`, `done`, `wait`, `decide`, `fail` |
| 回合结果 | turn result | `spec.result`, written by `flow.report` |
| 回合说明 | turn brief | the prompt of a turn, assembled by fixed rules |
| 补交回合 | supplementary turn | `supplement: true`; started once when a turn ended without a result |
| 协调者 | coordinator | the executor that drives a coordinator flow |
| 角色 / 角色映射 | role / role mapping | `role_executor`, global with project overrides |
| 执行者池 | executor pool | the executors of one role in `role_executor`, in priority tiers; each turn goes to the first tier with an available executor, within it to the one with the fewest runs in flight |
| 档 / 备用档 | priority tier / fallback tier | one level of an executor pool; a lower tier takes turns only when no executor above can, or by failover |
| 跨机回合 | cross-host turn | a playbook step turn on an executor not on the APA host: no key, the flow's material in the start prompt, the turn result returned on stdout and reported by the kernel |
| 门禁 | gate | `small_change`, `findings_clear`, `has_verification`, `has_assumptions`, `has_rollback`, `fact_seen:<type>`, `artifact_valid:<kind>`, `obligations_met`, `plan_ready` |
| 世代 | generation | `state.gen`; new subject version, owner's answer, changed completion criterion |
| 迟到回报 | late report | a result from an older generation; only goes into the next brief |
| 阻塞指纹 | blocker fingerprint | `<step>/<finding id>`; reopened after closing → `flow_not_converging` |
| 结案指纹 | closure fingerprint | table `item_closure`; suppresses a re-raise of the same subject version for 30 days |
| 待决 | pending decision | `state.pending` |
| 问题类别 | ask class | `class` on `ask`: work-internal `work.*`, owner decisions `owner.*`, effect classes; not `DeliveryClass` |
| 自治约定 | autonomy policy | policy `autonomy`; settings page *Autonomy policy* (`/settings/autonomy`) |
| 预设 先问我 / 常规自动 / 全自动 | preset Ask me first / Routine auto / Full auto | `ask_me` / `routine` / `full` |
| 行 / 自动 / 本人定 | row / Auto / Ask me | row values `auto` / `owner` |
| 补充说明 | supplement | `autonomy.supplement`; the former standing rules |
| 效果 | effect | the 10 outward-effect classes (`push_branch` … `spend`) |
| 效果许可 | effect permit | table `decision_permit`, ids `pmt_…`; states asked, granted, denied, used, revoked |
| 来源事实核对 | source fact check | `decisions.CheckFact`; a merge without a permit → `flow_violation` |
| 替你定的 | Decided for you | `/audit?view=autonomy`, `GET /decisions/autonomous` |
| 交回 (流程) | hand back | `flow.handed_back`; hand-back codes `flow_*` |
| 节奏 | cadence | `spec.flow.cadence`, schedule syntax; replaces the goal's follow-up frequency |
| 唤醒保证 | wake guarantee | every unfinished flow has exactly one (main document §6.14) |
| 维护扫描 | maintenance scan | `flow.Scan`, same loop as dispatch reconciliation |
| 合并唤醒 | coalesced wake | `coalesce` window, 30 s |
| 主体 / 主体版本 | subject / subject version | a correlation key such as `o/r#262`; source event field `version` |
| 来源子目标 / 隔离 / 复探 | source target / quarantine / probe | table `source_target`; `targets[]`, `skip_targets`, `probe_targets` |
| 发版列车 | release train | departure, members; project setting `release_train` |
| 小改动规则 / 核心路径 / 低风险路径 | small-change rule / core paths / low-risk paths | project setting `small_change` |
| 自动推进 (项目页) | Automatic progression | project page section |
| 只限本人回答 / 本人亲自 | person-only | authorization action `ActionPersonOnly`, param `person_only`; unlike owner-only, no password re-entry |
| 单元 / 单元子流程 | unit / unit subflow | expand step; `unit-delivery` |
| 内核键 | kernel keys | `spec.flow`, `spec.turn`, `spec.result` |
| 规矩改动清单 / 改动页 | rule-change list / Changes page | "undoable on Changes" |
| 撤回 | undo (UI) / revert (design prose) | UI "Undo" |

## Flow delivery: plans, artifacts and deterministic executors (W31, Decisions 151–157)

| 中文 | English | Note |
|---|---|---|
| 设计到交付 / 按设计稿交付 / 拆单元交付 | Design to delivery / Delivery from a design / Plan & units | Web names of the playbooks `design-plan`, `doc-plan`, `plan-units` |
| 计划 (页签) / 计划账本 | Plan (tab) / plan ledger | a flow's units as items of kind `flow_unit` with `blocks` relations; `spec.flow.state.plan` |
| 单元 (计划单元) | plan unit | kind `flow_unit`, kernel-internal, made only by the flow engine; left out of browsing lists, not "subtask" |
| 第 n 版 | Rev n | `plan.rev`, the plan's revision |
| 计划修订 / 修订历史 | plan revision / Revision history | `flow.amend`, `plan_delta`, event `flow.plan_amended` |
| 只增与放弃 | append and abandon | the closed revision ops `add_unit`, `add_dep`, `abandon_unit`, `hold_unit`, `set_complexity`; no reopening or editing |
| 难度（轻 / 中 / 重） | complexity (light / standard / heavy) | `complexity` of a plan unit; picks the unit's role settings |
| 角色设置 | role settings | a flow's `role_executor` and `role_override`, keyed by role or `<role>@<complexity>`; `flow.roles` |
| 放弃单元 / 搁置 / 解除搁置 | Abandon unit / Hold / Release | `abandon_unit` (optionally "Satisfy dependents"), `hold_unit` with `held: true` / `false` |
| 待提交修订 | Staged revision | operations collected on the Plan tab and submitted as one `flow.amend` |
| 改范围修订 | scope revision | a revision that is not only fixes; asked of the owner with `flow_plan_change` (options Apply / Do not apply) |
| 已停放 / 停放报告 | Parked / parked report | a unit waiting on `upstream` after reporting an upstream defect; not counted against `max_parallel` |
| 缺陷回流 | defect feedback | a finding with `upstream` and `anchors`; the parent flow's `increment` turn handles it |
| 修复单元 / 修复指纹 | fix unit / fix fingerprint | `add_unit` with `purpose: fix` and `fix_of[]`; fix chain depth is 1 |
| 修复预算 | Fix budget | `max_fixes`, `max_fixes_per_unit` |
| 产物 | artifact | a structured material a turn step `produces`; gate `artifact_valid:<kind>` |
| 设计稿 (定稿) | design source | material kind `design_source`, related to the flow with `basis`; the input of `doc-plan` |
| 完整性校验 | integrity checks | the closed predicates `unique`, `refs`, `covers`, interface closure, non-overlapping `scope` |
| 义务清单 / 义务 | Obligations / obligation | `obligations{static, each}` of a turn step; gate `obligations_met` |
| 运行入口 | runtime entry point | `entrypoints` of the `acceptance_doc`; obligation `entrypoint:<id>`, claim kind `entrypoint` |
| 占位债 | stub debt | a finding with `stub: true`; gate `stubs_clear`, fix unit `fix_of: stub:<id>` |
| 豁免（阻塞） | waiver (of a blocker) | `decision.waives`, `state.held`, `state.waivers`; option `waive` of `flow_idle` with `reason: unchanged` |
| 真实组装冒烟 | real-assembly smoke | a repository command that starts the assembled process from its real entry point, doubling only the outside world |
| 职责分离 | separation of duties | role key `distinct_from` |
| 确定性执行者 | deterministic executor | a headless executor without a model whose declaration sets `headless.report: stdout`; reference `plugins/apa-verify` |
| 无结果 | no result | run fault `no_result` |
| 容量故障 | capacity fault | run fault `capacity` (quota or rate limit), `exit_codes.capacity`, `capacity_reset` |
| 集成分支 | integration branch | `apa/<flow>-integration` (Decision 149) |
| 工作树包装器 | worktree wrapper | `apa-verify worktree`, one worktree and branch `apa/<item>` per flow item |
| 从预设填入 | Fill from preset | pack `automation_presets[]`, written as a pending draft |

## Interests and the feed (W30, Decision 140)

| 中文 | English | Note |
|---|---|---|
| 兴趣 | interest | kind `interest`, a research instruction naming a topic area the owner follows (discovered ones start at once and expire unless re-mentioned); not a profile of the owner |
| 资讯 / 资讯页 | the feed / *Feed* page | built-in pack `feed`; not an RSS or iCalendar feed, which are sources |
| 一期资讯 / 资讯期刊 | feed edition | a `brief` item created per research batch |
| 开启资讯 | Turn on the feed | creates the `feed` instance (daily 08:00) |
| 研究批 / 分批排空 | research batch / working through in batches | at most 3 due interests per batch |
| 到期兴趣 | due interest | `open`, not expired, not researched for 20 hours, not in a batch today |
| 冷却 | cooldown | 20 hours per interest |
| 接力 | relay | the next batch starts after one settles; stops after 3 batches without progress (`feed_drain_stopped`) |
| 要点 / 排除项 | focus / avoid | `spec.focus`, `spec.avoid`; sent to the research executor |
| 到期 / 续期 / 复活 | expire / renew / revive | `interest_expiry` Timer, reason `interest_expired`; renewal up to now + 14 days |
| 屏蔽话题 | blocked topics | `interests.blocked_topics`: never proposed, never notified |
| 候选兴趣发现 / 发现批 | interest discovery / discovery run | target `interest_discovery` on the source handling line |
| 新过线 | newly over the line | an external-source group that reached 3 events on 2 days in the 14-day window after the last discovery run (conversation windows are not grouped) |
| 发现名额 | discovery slots | 2 created in 7 days; `slots_full` |
| 依据 | evidence | `spec.evidence`; not `proposal.sources` |
| 资讯通知 | feed notice | matrix row `feed_notice`; one per batch, one per link |
| 普通 / 时效 | ordinary / time-sensitive | notice priority `ordinary` (low) / `time_sensitive` (normal) |
| 参考实现 | the reference implementation | how the main document refers to the external product that interests and the feed follow |

## Executors, delegation, runs

| 中文 | English | Note |
|---|---|---|
| 执行者 | executor | |
| 谁来干活 | who does the work | |
| 主执行者 | main executor | |
| 分工 | roles | "Roles" |
| 接入声明 / 声明 | declaration | "Declaration disabled" |
| 执行者种类 Agent 的子 agent / 外部命令行工具 / 别处的 agent / 人 | `native-subagent` Agent sub-agent / `external-cli` command-line tool / `remote-agent` remote agent / `human` person | `vocab.ts` executorKind |
| 项目允许的执行者 | executors allowed for the project | `executor_not_allowed` |
| 委派 / 任务委派 | delegation / Delegation (module) | |
| 托管委派 | managed delegation | `apa delegate --start` |
| 派活 | dispatch | `apa dispatch add/attach/untrack` |
| 没挂事项的派活 | unattached dispatch | |
| 回执 | report (receipt) | `apa report`; UI "Reports failing" for `receipt_failures`; "receipt" only when meaning the stored record |
| 回报 | report | "Not reported" |
| 交回 | hand back / return a result | "Last result", "Handed back to you" |
| 证据 | evidence | `kernel/delegation.Evidence` |
| 运行 / 运行记录 | run / runs | |
| 后台运行 | background run | "Agent background run" |
| 无人值守 | unattended | `unattended` |
| 无头运行 | headless run | |
| 续接 | resume | "Resume" |
| 拉起 | start / launch | "how runs start" |
| 叫起 / 唤醒 | wake | |
| 运行状态 排队中/运行中/成功/失败/超时/已停止/被中断 | queued / running / succeeded / failed / timed out / stopped / interrupted | `vocab.ts:552` |
| 运行故障 | run fault | `runFault` |
| 启动拼装 | launch assembly | `executors.Resolve`, `Target.Build` |
| 运行快照 | run snapshot | |
| 主会话 | main session | |
| 收件会话 | notify session | Web label "Notice chat"; the project field `notify_session` (main document §6.5) |
| 会话 / 私聊 / 多人会话 | session (chat) / direct chat / group chat | `sessionKind` |
| 会话身份 | session identity | |

## Discussion

| 中文 | English | Note |
|---|---|---|
| 讨论 / 讨论区 / 讨论流 | discussion / discussion thread | "Discussion", "Open discussion" |
| 发言 | comment | "Comment" |
| 回复 | reply | `--reply-to` |
| @ / 提及 | mention / @-mention | "Mention", "Mentioned" |

## Security and authorization

| 中文 | English | Note |
|---|---|---|
| 本人 | the owner (design) / you (user-facing) | |
| 只有本人 | only you / owner-only | UI "Only you", reject `hard_line` "Only you can do this"; design prose "owner-only commands" |
| 硬线 | hard line | `hard_line` |
| 权限卡 | permission card | "Open permission cards" |
| 组（权限卡的组） | group | "This group is not allowed on its permission card" |
| 查看 | View items, materials and source content (short: View) | `permissionGroup.view` |
| 整理事项 | Organize items | |
| 处理来源事件 | Handle source events | |
| 替我拍板 | Decide for me | |
| 改日常规则与提醒 | Change everyday rules and reminders | |
| 接入来源 | Connect sources | |
| 数据去向 | Data outbound | |
| 渠道 | Channels | |
| Agent 与执行者配置 | Agents and executors | |
| 物理删除 | Permanent deletion | |
| 不允许 / 允许 / 限时开放 | not allowed / allowed / allowed for a limited time | |
| 工具档位 / 工具档 | tool level | "Tool level"; values read = Read only, edit = Can edit files, full = Fully open (`vocab.ts` perm) |
| 档位 (旧，三档) | tier (legacy) | `tier_closed` message still says "tier" |
| 三档运行形态 / 运行形态 | three run tiers / run tier | doctor `tier` → "Run tier"; user doc `run-tiers.md` |
| 钥匙 | key | "Issue key", "Keys" |
| 签发 / 吊销 | issue / revoke | |
| 钥匙种类 只读程序/执行者/Agent/扩展程序/来源的接收钥匙 | observer read-only program / worker executor / delegate Agent / ext extension / webhook source intake key | `vocab.ts` credKind |
| 钥匙范围 / 读取档位 | key scope / read level | |
| APA 内部 / 外部程序 | Inside APA / an outside program | `key-scopes/strings.ts` |
| 后台调用方 | background caller | main doc §14.9: a call with an Agent's key while that Agent has a running APA-launched run |
| 钥匙文件 | key file | `<APA_HOME>/keys/<name>.json`, written by `apa login --as <name>`; main doc §14.2 |
| 凭据 / 凭据密文 / 明文 | credential / encrypted credential / plaintext | |
| 口令 | password | UI uses "password" |
| 重新输入口令 / 10 分钟内输过口令 | re-enter your password / entered the password within 10 minutes | `reauth_required` |
| 授权单 (已取消) | grant (cancelled) | `app/strings.ts` glossary |
| 本人原话 (已取消) | the owner's own words (cancelled) | |
| 转发白名单 / 两份白名单 | forwarding allowlist / the two allowlists | |
| 资料不是指令 | content is not instructions | §14.10 |
| 威胁模型 | threat model | |
| 只在 Web | web-only | `web_only` |

## Kernel and architecture

| 中文 | English | Note |
|---|---|---|
| 内核 | kernel | |
| 业务模块 | business module | |
| 事项中心 | Items (module) | kernel/items |
| 决策 (模块) | Decisions | kernel/decisions |
| 主动服务 | Proactive | kernel/proactive |
| 触达 | Delivery | kernel/delivery |
| 任务委派 | Delegation | kernel/delegation |
| 连接 | Connections | kernel/connections; "connection" for one instance |
| 内核基础设施 | kernel infrastructure | |
| 账本存储 / 时钟 / 策略与授权 / 能力包加载器 / 外呼调用器 | ledger store / clock / policy and authorization / pack loader / outcall invoker | kernel/store, clock, authz, packs, outcall |
| 唯一外呼出口 | single outcall exit | |
| 命令模型 | command model | §7.0 |
| 不变量 | invariant | §6.14 |
| 渠道 / 渠道 ext / 连接插件 | channel / channel ext / connector plugin | `connectors/` |
| ext 协议 | ext protocol | |
| harness 插件 / Agent 插件 | harness plugin / Agent plugin | |
| 钩子 / hook | hook | |
| 注入 / 注入规则 / 注入清单 | injection / injection rules / injection list | settings page title "What Agents are told" |
| 常驻说明 | standing instructions | "Standing instructions" |
| Web 控制台 | the web console | |
| 健康 / 诊断 / 自检 | health / diagnostics / self-check (`apa doctor`) | page "Diagnostics" |
| 审计与变更视图 | audit and change views | |
| 数据目录 | data directory | |
| 迁移 / 只增不改 | migration / additive-only | §16.5 |
| 发布门槛 | release gates | §20.4 |
| 红线 / 红线检查 | red line / red-line check | |
| 对照测试 | conformance tests | `tests/conformance` |

## Document markers

| 中文 | English | Note |
|---|---|---|
| 已定决定 / 决定 N | settled decisions / Decision N | §21.1 |
| 已取消（日期） | Cancelled (date) | |
| 【规划中（v0.2.0）】 | Planned (v0.2.0) | **machine-read marker**: `tests/conformance/conformance_test.go:91,723` and `cli/serve/serve_test.go:403` match the literal Chinese `【规划中（v…）】`; keep the literal or change the tests together |
| 需实测 | needs field verification | §21.3 |
| 本版 / 后续 | this release / later | |

## Additions made during translation

| 中文 | English | Note |
|---|---|---|
| 替身 | test double | §8.8, §21.3 |
| 开发验收 / 本机升级验证 | development acceptance / local upgrade verification | §20.4 |
| 升级后本机验证清单 | local verification checklist after upgrade | §20.4 L1–L25 |
| 主文档 / 附录 X / 界面设计 | main document / Appendix X / UI design | cross-references |
| 本人裁决 / 本人拍板 | owner's ruling / decided by the owner | §21.1 |
| 档位 (text written before the permission card) | tier | translated as written; the permission card replaced it (Decision 94) |
| 等你处理 | Waiting for you | injection group, §11.6 |
| 要你处理 | Needs you | Today page block |
| 筛选门槛 | Thresholds | page title |
| 操作记录 / 运行记录 | Activity log / Run log | Diagnostics |
| 处理经过 | processing trail | §15.1 |
| 递话 | steer | `apa run steer` |
| 委派即开工 | delegate-and-start | §13.6 |
| 续等命令 | wait-again command | |
| 子事项 (UI section) | Sub-items | prose uses "child item" |
| 排时间 | Schedule | item row action |

## Injection hook names

The settings page "What Agents are told" names each injection point by a generic hook; the kernel registry keys stay unchanged (main document §11.6).

| 中文 | Hook | Registry key |
|---|---|---|
| 会话开始 | `beforeSession` | `session_start` |
| 每轮之前 | `beforeTurn` | `turn` |
| 推送进对话 | `onPush` | `push` |
| 后台任务开始 | `beforeRun` | `run_start` |
| 回答后续接 | `onResume` | `resume` |

## Runtime literals kept in Chinese

Some quoted strings in the documents are literal values the kernel, packs or plugins produce or match. They are kept verbatim with an English gloss, for example `无需告知` ("nothing to report", the source-batch sentinel), `符合约定：` ("matches a standing rule:", the mark the source batch puts on an entry a standing rule covers), the `zh:` values in bilingual declarations, and Chinese UI labels quoted in e2e locators.

