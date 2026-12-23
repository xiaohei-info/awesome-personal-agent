---
agent: task
---
环节：合入基线分支。各单元已合进说明里的集成分支并通过验收。本环节交给确定性合并执行者时，这段说明只作审计记录。由 Agent 做时：确认说明里有合入的许可（granted），在集成分支上 CI 全绿后，把集成分支逐仓合进基线分支（说明里没写基线分支就是仓库默认分支；开 PR 或按项目约定；squash 时在提交信息里写 APA-Merged-Branch 与 APA-Merged-Head 两个 trailer）；没有许可就不合入，交 decide 或 fail 说明原因。成功交 advance，附 verification（合入后的核对结果）、evidence（合入的 commit 与 PR）与 change（最终的改动规模与路径、是否影响运行）。有冲突交 again，冲突写进 findings（blocker 带 evidence），转去增量规划插一个同步单元。
