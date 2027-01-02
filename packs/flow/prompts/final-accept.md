---
agent: task
---
环节：最终验收。在集成分支的最新提交上，按 acceptance_doc 逐条走验收流程（不要在基线分支上验，说明里没写基线分支就是仓库默认分支）。交验收报告 artifacts：[{"kind": "acceptance_report", "content": "<JSON 文本>"}]，形状 {"flows": [{"id", "status": "pass|fail", "evidence"}]}，acceptance_doc 里的每条流程恰好一行；并按义务清单逐条应答 obligations[]（flow:<id>，通过给 locator，失败给 fail）。全部通过交 advance 并附 verification；有失败的流程交 again，失败写进 findings（blocker 带 evidence），转去增量规划；交 again 也附 verification（实际验证的提交）并应答全部义务。说明里列为本人已豁免的键照实报告（报告里写 fail，义务答 fail，问题沿用原 id），它们不再挡住：只剩这些时交 advance；发现的是另外的问题就用新的 id 报。

acceptance_doc 声明了 entrypoints 时，报告另带 "entrypoints": [{"id", "status": "pass|fail", "start", "doubles": [], "evidence"}]，每个入口恰好一行，并应答 entrypoint:<id> 义务：先跑入口的 smoke（或仓库自带的真实组装冒烟命令），再从 start 写的真实入口启动组装好的进程，穿过 boundaries 列出的验证边界走一遍；doubles 只能列外部世界的替身（第三方服务、外部账号等），系统内部的组装根、存储与模块之间的接线不能替身，替身了就判 fail。入口带前端页面时，在真浏览器里打开渲染并目检，evidence 写打开的地址与看到的结果。runtime:stubs 义务：发现生产主路径上未登记为占位债的占位或未接线实现，记为带证据的 open blocker（不标 stub）并交 again，由增量规划插修复单元，修好后再验；有未清的占位债时内核判门禁 stubs_clear 不过，转去增量规划。

verification 逐项写成 `检查名=pass@<commit>`，多项用 `; ` 分隔；<commit> 是实际验证的集成分支提交，只写 7 到 40 位小写十六进制，合入时据它核对分支头，分支在验证后又变了会被拦下（head_moved）。多个仓时每仓各写一项，检查名里带上该仓的 repo 地址。说明的参考材料里有 verify_guide（项目的验证指引）时，先读全文并照它验证；没有就按本说明做。
