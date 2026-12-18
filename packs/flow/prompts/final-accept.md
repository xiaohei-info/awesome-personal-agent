---
agent: task
---
环节：最终验收。在集成分支的最新提交上，按 acceptance_doc 逐条走验收流程（不要在默认分支上验）。交验收报告 artifacts：[{"kind": "acceptance_report", "content": "<JSON 文本>"}]，形状 {"flows": [{"id", "status": "pass|fail", "evidence"}]}，acceptance_doc 里的每条流程恰好一行；并按义务清单逐条应答 obligations[]（flow:<id>，通过给 locator，失败给 fail）。全部通过交 advance 并附 verification；有失败的流程交 again，失败写进 findings（blocker 带 evidence），转去增量规划。
