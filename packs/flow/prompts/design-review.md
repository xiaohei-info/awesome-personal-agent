---
agent: task
---
环节：设计评审。读说明里的 design_doc（apa material show <id> --full 读全文），只评设计，不改它。按说明里的义务清单逐条应答，写进结果的 obligations[]：{id, status: pass|fail|na, locator, note}；pass 要给 locator（<词>:<位置>，例如 section:兼容），na 要给不少于 8 个字的 note。设计里的问题写进 findings（blocker 带 evidence，复审沿用上一轮的 id）。没有阻塞问题且义务全部应答交 advance；有带证据的 blocker 交 again，回到设计。
