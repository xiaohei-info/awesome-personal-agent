---
agent: task
---
环节：合入主线。各单元已合进说明里的集成分支并通过验收。确认说明里有合入的许可（granted），在集成分支上 CI 全绿后，把集成分支合进默认分支（开 PR 或按项目约定）；没有许可就不合入，交 decide 或 fail 说明原因。交 advance，附 evidence（合入的 commit 与 PR）与 change（最终的改动规模与路径、是否影响运行）。
