English version: [English](delivery-flows.md)

# 交付流程

交付流程把一个需求从设计一路带到合入代码：APA 把它拆成单元，每个单元走「实现 → 核验 → 评审 → 集成」，只把该你拍板的事交给你。本页对应内置能力包 `flow` 2.0.0。推进器怎么工作见设计文档 §7.3，这里只讲怎么用。

## 选剧本

| 剧本（Web 上的名字） | 适用 | 做什么 |
|---|---|---|
| `design-plan`（设计到交付） | 从需求开始，设计也交给流程 | 设计 → 设计评审 → 验收文档 → 拆解 → 计划评审 → 你确认 → 分单元做 → 最终验收 → 合并 → 发版列车 |
| `doc-plan`（按设计稿交付） | 你已经有定稿的设计稿 | `intake` 环节把设计稿摘录成结构化设计，从验收文档起与 `design-plan` 相同。不做设计评审：设计稿视为已定 |
| `plan-units`（拆单元交付） | 改动小，不需要设计与验收文档 | 拆计划 → 分单元做 → 验收 → 合并 → 发版列车 |

每个单元走 `unit-delivery`。评审者一定不是规划者与实现者本人（职责分离）；某个角色找不到满足这一点的执行者时，流程交回给你。

## 第一次之前：执行者

剧本只写角色，项目把角色映射到执行者。除了你的 Agent 已经担任的角色（`planner`、`plan_reviewer`、`implementer`、`reviewer`、`acceptor`），有两个角色最好交给确定性执行者 `apa-verify`：它不调模型，只做核验与合并。

1. 在 APA 主机上构建并提交声明（配置文件写法见 [`plugins/apa-verify`](../../plugins/apa-verify/README.md)）：

   ```sh
   go build -o ~/.local/bin/apa-verify ./plugins/apa-verify
   apa-verify declare --submit
   ```

   每种动作（CI 核验、本地检查、合并）各是一份声明，命令固定。在 Web 的「设置 › Agent」里逐份确认；确认时完整命令可见。
2. 在项目页把这些执行者（例如 `verify-ci`、`merge-git`）加进项目允许的执行者。
3. 在项目的自动推进里，把 `verifier` 映射到 CI 或本地检查执行者，`integrator` 映射到合并执行者。「从预设填入」可以按能力包预填角色池，写成待确认草案，由你确认。
4. 想让推送与合并不再逐次问你，两个条件须同时满足：自治约定（「设置 › 自治约定」，或项目的覆盖）把 `push_branch` 与 `merge_own` 两行设成自动（新装默认「先问我」，两行都问你）；并且执行该步的执行者所属 Agent 的权限卡开了「替我拍板」（可限定项目）。在 `unit-delivery` 里，`implement` 与 `fix` 步以 `implementer` 推送，`integrate` 以 `integrator` 推送，最后的 `merge` 以 `integrator` 合并，所以看的是这几个执行者各自的权限卡。否则每次推送与合并都会问你。

另外可以给 LLM 执行者的声明加上 `apa-verify worktree` 包装前缀，让每个单元在自己的工作树与分支 `apa/<事项>` 上干活，不共用项目检出目录；前缀写法见插件 README。

## 起流程

在项目里为需求建一个事项，然后在它上面起流程：

```sh
apa item add --kind task --title "支付重试" --project <项目> --phase open
apa flow start <事项> --playbook design-plan
```

`--role <角色>=<执行者>` 只对这个流程覆盖角色映射；`--budget max_fixes=<n>`、`--budget max_fixes_per_unit=<n>` 设修复预算（默认：5 与单元数的 15% 取大者；每个单元 2 个）。

### 从定稿设计稿开始（`doc-plan`）

把设计稿登记为 `design_source` 材料，以 `basis` 关联到事项，再起 `doc-plan`。可以关联多份；自有材料、仓库托管材料、链接材料都行：

```sh
apa material commit --from design.md --reason "定稿设计" --kind design_source --title "支付重试设计" --project <项目>
# 或者，已登记仓库里的文档：
apa material add --repo <仓库> --path docs/payment-retries.md --kind design_source
apa item relate <事项> --to <材料> --type basis
apa flow start <事项> --playbook doc-plan
```

`intake` 回合逐份读全文，只摘录、不改写设计。没有关联 `design_source` 时，这个回合交失败，流程交回。

## 看计划

流程页的**计划**页签按层列出单元，带状态、仓库与标记（修复、已搁置、已停放），以及修复预算用量和可折叠的修订历史。点一行看说明、契约、上下游。命令行同样能看：

```sh
apa flow units <流程> [--state running] [--repo <仓库>]
apa flow obligations <回合>      # 评审回合要逐条应答的义务及判定
```

计划只经修订增减；已完成的单元不再变。你可以在详情抽屉里修订（放弃、搁置、解除搁置、加依赖、新增单元，攒成一批一起提交），也可以用命令行：

```sh
apa flow amend <流程> --base-rev <n> --hold <单元> --add-dep <上游>:<下游> --reason "等表结构改完"
```

你在 Web 计划页签里提交的修订立即生效。`apa flow amend` 用的是 API 密钥而不是你的 Web 登录，所以命令行提交的改范围修订与 Agent 的同样处理：给你一张计划修订问题卡，由你在 Web 上回答。Agent 的修订一旦改了范围（修复已报告缺陷以外的任何操作），就不生效，而是给你一张**计划修订**问题卡，列出操作摘要与完整变更的链接，由你选「应用」或「不应用」。只含修复的修订在修复预算内自动生效。

## 会问你什么

- **确认计划**：计划评审之后（`design-plan`、`doc-plan`），确认环节问你按计划开工还是退回重拆，除非你的自治约定把接受提议（行 `owner.accept.proposal`）设成自动。
- **改范围的计划修订**，见上。
- **推送与合并**，除非自治约定把 `push_branch` 与 `merge_own` 设成自动，**并且**执行该步的 Agent 的权限卡开了「替我拍板」（见上文准备工作第 4 步）。
- **交回**：修复预算用完（追加修复预算只有本人能做：只能由 Web 登录会话经 `POST /flows/{id}/budget` 带 `add_fixes` 或 `add_fixes_per_unit` 追加，流程页本身只提供「再给 5 回合」；`apa flow budget` 用 API 密钥，会以退出码 20（`person_only`）被拒；想避免，就在开流程时用 `--budget max_fixes=<n>`、`--budget max_fixes_per_unit=<n>` 预先设高）、同一缺陷修过又复现（不收敛）、修复单元自己又报上游缺陷（修复不连环）、没有执行者能在职责分离下担任某个角色、回合反复失败。

## 上游缺陷

单元评审发现病根在它依赖的上游单元时，这个单元不返工，而是**停放**：不再占并行名额，等着。父流程的规划者在下一个增量回合里为上游缺陷插一个修复单元，修复完成后停放的单元继续。修复单元计入修复预算；同一缺陷修复后又出现，交给你，不再自动修。

## 配额与限流

执行者报配额或限流时，回合换到角色池里另一个执行者；没有可换的，流程等到上报的重置时刻（没有就退避，最长 30 分钟）再试。累计 12 小时仍不行，交回给你。

## 升级已有流程

升级后第一次启动会把在途流程的计划转换一次（`flow.migrate_plan`）：单元变成计划单元，依赖变成计划里的依赖边，其余不变。请在没有规划回合在跑时升级，因为升级后旧格式的规划结果会被拒收。

升级后要回退到 v0.3.13，必须恢复升级前的账本备份：旧二进制既读不懂转换后的流程，也打不开更新后的账本结构。备份前先查磁盘余量（`df -h`），只留最近一到两份备份，先删旧的再建新的。步骤见 [upgrade.zh-CN.md](upgrade.zh-CN.md)。
