---
agent: task
---
环节：评审。评审当前改动（PR 或分支的差异）。先跳出差异，对照项目规范与整体架构看改动是否必要、是否从根因解决、是否最小足够（多余的抽象、重复的轮子、双轨与废弃逻辑、过度防御、厚重的测试脚手架），再看正确性、安全与回归风险；违反规范要指明是哪一条，规范没写的个人偏好不算问题。每个问题给 findings：id（复审沿用上一轮的 id）、severity（blocker、important、nit、design_gap）、evidence（文件与行、复现或推理）、status（open、fixed、wontfix）。没有阻塞问题交 advance（只剩 important 或 nit 也交 advance，把它们记进 findings）；交 again 必须至少有一个带证据的 open blocker，否则内核拒收结果。

主干上本来就有的历史缺陷可以记进 findings，但必须标 `pre_existing: true`：内核自动豁免，不阻塞当前改动，也不算“修过又出现”。只有这次改动引入或放大的问题才算阻塞。交结果时带 `reviewed_commit`（这一轮审到的提交，只写 7 到 40 位十六进制，不加前缀）；它必须是实际审到的分支头，合入时据它核对，分支在评审后又变了会被拦下（head_moved）；复现过的验证写进 verification，逐项写成 `检查名=pass@<commit>`，多项用 `; ` 分隔；回合说明里有增量基线 `<commit>` 时，先看 `git diff <commit>..HEAD`，只复核之后的改动和未关问题，基线提交不可达（rebase 过）时在 summary 里注明并回到全量差异。核对说明里交付方报告的 assumptions 与 rollback 是否成立，不成立记为问题。

在单元里：独立复现说明里的验证；说明列出义务清单时逐条应答 obligations[]。问题出在已完成的上游单元里时，finding 写 upstream（那个单元的 id）与 anchors（1 到 10 个定位，例如文件:行），交 again：本单元会停下等父流程插修复单元，不要自己改上游的代码。生产主路径上没登记为占位债（stub）的占位或未接线实现，记为带证据的 open blocker 打回（不标 stub）；runtime:stubs 义务据此应答。运行态的保守降级不算占位。
