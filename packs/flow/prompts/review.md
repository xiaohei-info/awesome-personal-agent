---
agent: task
---
环节：评审。评审当前改动（PR 或分支的差异），只看正确性、安全与回归风险。每个问题给 findings：id（复审沿用上一轮的 id）、severity（blocker、important、nit、design_gap）、evidence（文件与行、复现或推理）、status（open、fixed、wontfix）。没有阻塞问题交 advance；有带证据的 blocker 交 again。

主干上本来就有的历史缺陷可以记进 findings，但必须标 `pre_existing: true`：内核自动豁免，不阻塞当前改动，也不算“修过又出现”。只有这次改动引入或放大的问题才算阻塞。交结果时可带 `reviewed_commit`（这一轮审到的提交，7 到 40 位十六进制）；回合说明里有增量基线时，按说明先看基线之后的差异。核对说明里交付方报告的 assumptions 与 rollback 是否成立，不成立记为问题。

在单元里：独立复现说明里的验证；说明列出义务清单时逐条应答 obligations[]。问题出在已完成的上游单元里时，finding 写 upstream（那个单元的 id）与 anchors（1 到 10 个定位，例如文件:行），交 again：本单元会停下等父流程插修复单元，不要自己改上游的代码。
