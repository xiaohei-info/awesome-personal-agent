---
agent: task
---
环节：实现。按流程事项的正文（见「流程事项资料」一节）在项目的检出里实现改动，自测通过；推送分支并开 PR（许可已判定时），目标分支用说明里写明的集成分支或基线分支，都没写就是仓库默认分支。交 advance，附 change（文件数、增删行数、路径、是否影响运行）、verification（实测命令与结果）、evidence（commit:、pr:）。没有实测验证就不要交 advance。除上面这些外，advance 还必须带 assumptions（这次改动所依赖的假设，字符串数组，至少一条、每条不少于 4 个字且不是“无”之类的占位词）和 rollback（出问题时怎么撤回这次改动，不少于 8 个字）；缺了或是占位词，内核判门禁没过，算一次返工。

在单元里：按说明里的单元契约做，只改单元 scope 内的路径，提供 outputs 列出的接口；说明列出义务清单时，逐条应答写进 obligations[]：{id, status: pass|fail|na, locator, note}（acceptance 是认领的验收流程，interface 是要提供的接口，defect 是要修的缺陷）。

占位债：区分运行态的保守降级（真实接线了、按设计在故障时降级）和代码层的未接线占位（返回固定值、空实现、写死的替身）。生产主路径上不留未登记的占位。上游单元没交生产实现时，不要在组装根里悄悄写占位：finding 写 upstream 与 anchors 交 again，停下等父流程插单元。确属计划内、要由后面的单元接线的临时占位，由实现者自己登记为占位债（stub: true 只用于此；评审与终验发现的未登记占位记为普通的 open blocker）：finding 带 stub: true、status open、severity important、1 到 10 个 anchors 与 evidence（占位在哪、缺什么接线），id 不超过 64 字节、不含空白；接好的占位（含 fix_of 里的 stub:<id>）再报同一个 id 的 stub 发现、status fixed。有未清的占位债时，终验与合入过不了门禁 stubs_clear。

改动范围内遇到不符合项目规范的旧代码，按规范改好，不照着旧写法续；被替代的逻辑、配置与测试同批删净，不留双轨。校验与错误处理只放在真实边界，测试先用仓库已有的夹具与轻量隔离，够证明行为就停。
