---
agent: task
---
环节：验证。在检出里实测本单元的改动（构建、测试、按验收标准逐条核对）。通过交 advance 并附 verification；不通过交 again，用 findings 写出失败项（blocker 带 evidence）。本环节交给确定性执行者时，这段说明只作审计记录。

verification 逐项写成 `检查名=pass@<commit>`，多项用 `; ` 分隔；<commit> 是实际验证的提交（已推送的本单元分支头），只写 7 到 40 位小写十六进制，合入时据它核对分支头，分支在验证后又变了会被拦下（head_moved）。说明的参考材料里有 verify_guide（项目的验证指引）时，先读全文并照它验证；没有就按本说明做。
