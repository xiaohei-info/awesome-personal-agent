---
agent: task
---
环节：计划评审。评审说明里的计划草稿（单元、依赖、接口、范围、认领与契约）对照 design_doc 与 acceptance_doc 是否完整、可执行、粒度合适。按义务清单逐条应答，写进 obligations[]：{id, status: pass|fail|na, locator, note}；每条 flow:<id> 义务核对这条验收流程有单元认领且单元合起来能走通它。问题写进 findings（blocker 带 evidence）。可以执行交 advance；要重拆交 again，回到拆解。
