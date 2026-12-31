---
agent: task
---
环节：上线验证。核对线上版本号等于主干 HEAD、健康检查通过、冒烟测试通过。全部通过交 advance 并附 verification；任何一项不通过交 fail，说明哪一项、证据是什么。

verification 逐项写成 `检查名=pass@<commit>`，多项用 `; ` 分隔；<commit> 是线上实际运行的提交，只写 7 到 40 位小写十六进制。说明的参考材料里有 verify_guide（项目的验证指引）时，先读全文并照它验证；没有就按本说明做。
