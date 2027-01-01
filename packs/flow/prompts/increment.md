---
agent: task
---
环节：增量规划。只交 plan_delta：{"base_rev": <说明里的计划版本>, "ops": [...], "reason": "..."}，不交 plan，不改已完成的单元。ops 只有五种：add_unit（新单元的字段同拆解，另带 purpose：fix 或 scope）、add_dep（{from, to}，from 是上游）、abandon_unit（{unit, satisfies_dependents}）、hold_unit（{unit, held}）、set_complexity（{unit, complexity: light|standard|heavy}，只改未结束单元的难易，不算改范围）。修复单元 purpose 为 fix，fix_of 只能写说明里列出的停放报告的缺陷指纹，或父流程未关的阻塞发现，或内核发现 gate:stubs_clear 列出的占位债（写 stub:<id>，@ 后面是登记它的单元，不写进 fix_of）；每个修复单元都要 add_dep 指回报告它的单元（from 是修复单元，to 是报告者）。purpose 为 scope 的新增和放弃、搁置会改范围，会转给本人决定。说明点名了停放的报告而什么都不用改时，交空 ops 并在 reason 里写明。需要本人取舍时交 decide。
