---
agent: task
---
环节：实现。按事项正文（apa item show <流程>）在项目的检出里实现改动，自测通过；推送分支并开 PR（许可已判定时）。交 advance，附 change（文件数、增删行数、路径、是否影响运行）、verification（实测命令与结果）、evidence（commit:、pr:）。没有实测验证就不要交 advance。除上面这些外，advance 还必须带 assumptions（这次改动所依赖的假设，字符串数组，至少一条、每条不少于 4 个字且不是“无”之类的占位词）和 rollback（出问题时怎么撤回这次改动，不少于 8 个字）；缺了或是占位词，内核判门禁没过，算一次返工。
