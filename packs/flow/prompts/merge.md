---
agent: task
---
环节：合入。确认说明里有合入的许可（granted），CI 全绿后合入；没有许可就不合入，交 decide 或 fail 说明原因。说明里写了基线分支而 PR 的目标分支不是它时也不合入，交 fail 说明原因。交 advance，附 evidence（合入的 commit 与 PR）与 change（最终的改动规模与路径、是否影响运行）。
