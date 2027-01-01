---
agent: task
---
环节：拆解。依据 design_doc 与 acceptance_doc 把工作拆成可独立交付的单元，交 advance 并附 plan：{"units": [...]}。每个单元：id（唯一，不超过 64 字节，永不复用）、title、brief（要做什么，原样成为单元事项的正文）、deps（依赖的单元 id）、可选 repo（项目仓库之一，省略取第一个）、inputs 与 outputs（消费与提供的接口名，每个 input 都要有上游单元的同名 output）、scope（改动的路径前缀，可能并行的同仓单元不能重叠）、claims（认领：[{kind: flow|action|requirement|registry|entrypoint, id}]）、可选 complexity（难易：light 机械、边界清楚的小改动；standard 一般；heavy 跨模块、高风险或难验证；据实标注，内核按它选这个单元用的执行者与思考档）和 contract（{objective, source_of_truth[], non_goals[], verification_notes}）。认领规则：每条验收流程至少被一个单元以 flow 认领，每个 business 动作被以 action 认领，每条 technical 需求被以 requirement 认领，registry 只能认领 design_doc 里的登记点；acceptance_doc 声明了 entrypoints 时，每个入口都要有单元以 entrypoint 认领，并负责把入口接到 wiring 列出的生产依赖上：负责这个入口的业务单元直接认领，同进程或强相关的多个入口可以由一个收口单元合并认领，不为认领单拆没有业务内容的组装单元。上游单元交付生产实现，不交空接口或占位；认领入口的单元依赖提供这些实现的单元。最多 500 个单元，每个最多 64 个依赖，不成环；能并行的不要串起来。scope 的每一项是以 / 分段的前缀键（如 kernel/proactive/flow）：不以 / 开头，不以 / 结尾，不含空段，不用通配符 * 或 ?。requirement 只能认领 acceptance_doc 里 class 为 technical 的需求；action 只能认领 acceptance_doc 里已有的动作 id。校验不过时内核退回本环节并列出 plan_invalid 发现。

按能独立交付的业务结果拆，单元数取够用的最少，不单拆只搭脚手架的单元。测试与环境隔离够用即可、用完清理：先用仓库已有的测试链，再用独立端口、随机前缀这类轻量手段；不为边界风险单造重型测试基础设施（如专用容器守护进程、重造一套联调框架）。
