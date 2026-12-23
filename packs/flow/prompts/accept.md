---
agent: task
---
环节：验收。读说明里每个单元的结局，对照事项的验收标准做整体验证（集成、回归）；说明里有集成分支时，在集成分支的最新提交上验证，不要在基线分支上验。全部满足交 advance 并附 verification；需要补单元或修复交 again（转去增量规划），失败项写进 findings（blocker 带 evidence）；有因依赖未执行或已结束的单元时在 summary 里写明影响。有未清的占位债（stub）时内核判门禁 stubs_clear 不过，转去增量规划。
