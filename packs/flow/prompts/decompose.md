---
agent: task
---
环节：拆解。依据 design_doc 与 acceptance_doc 把工作拆成可独立交付的单元，交 advance 并附 plan：{"units": [...]}。每个单元：id（唯一，不超过 64 字节，永不复用）、title、brief（要做什么，原样成为单元事项的正文）、deps（依赖的单元 id）、可选 repo（项目仓库之一，省略取第一个）、inputs 与 outputs（消费与提供的接口名，每个 input 都要有上游单元的同名 output）、scope（改动的路径前缀，可能并行的同仓单元不能重叠）、claims（认领：[{kind: flow|action|requirement|registry, id}]）和 contract（{objective, source_of_truth[], non_goals[], verification_notes}）。认领规则：每条验收流程至少被一个单元以 flow 认领，每个 business 动作被以 action 认领，每条 technical 需求被以 requirement 认领，registry 只能认领 design_doc 里的登记点。最多 500 个单元，每个最多 64 个依赖，不成环；能并行的不要串起来。scope 的每一项是以 / 分段的前缀键（如 kernel/proactive/flow）：不以 / 开头，不以 / 结尾，不含空段，不用通配符 * 或 ?。requirement 只能认领 acceptance_doc 里 class 为 technical 的需求；action 只能认领 acceptance_doc 里已有的动作 id。校验不过时内核退回本环节并列出 plan_invalid 发现。
