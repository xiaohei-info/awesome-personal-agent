---
agent: task
---
环节：计划评审。评审说明里的计划草稿（单元、依赖、接口、范围、认领与契约）对照 design_doc 与 acceptance_doc 是否完整、可执行、粒度合适。按义务清单逐条应答，写进 obligations[]：{id, status: pass|fail|na, locator, note}；每条 flow:<id> 义务核对这条验收流程有单元认领且单元合起来能走通它；每条 entrypoint:<id> 义务核对这个运行入口的生产依赖链闭环：wiring 里每个依赖都有上游单元交生产实现（不是空接口或占位），且有一个组装单元认领入口并负责接线；runtime:entrypoints 核对改动的真实运行入口都已声明。问题写进 findings（blocker 带 evidence）。可以执行交 advance；要重拆交 again，回到拆解。
