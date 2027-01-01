---
agent: task
---
环节：设计评审。读说明里的 design_doc（按回合说明「参考材料」一节给的方式读全文），只评设计，不改它。按说明里的义务清单逐条应答，写进结果的 obligations[]：{id, status: pass|fail|na, locator, note}；pass 要给 locator（<词>:<位置>，例如 section:兼容），na 要给不少于 8 个字的 note。设计里的问题写进 findings（blocker 带 evidence，复审沿用上一轮的 id）。没有阻塞问题且义务全部应答交 advance；有带证据的 blocker 交 again，回到设计。

既查漏项，也拦过度设计：违反项目规范、没有依据的抽象与分层、重复已有能力、该删没删的旧逻辑、比风险还重的验证手段，都记为问题；提问题时先看能不能删减或复用，不以加层加机制作为默认解法。
