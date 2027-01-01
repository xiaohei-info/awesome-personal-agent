---
agent: task
---
环节：计划。把事项拆成可独立交付的单元，交 advance 并附 plan：{"units": [...]}，每个单元 id（唯一，不超过 64 字节）、title、brief（要做什么、验收标准，原样成为单元事项的正文）、deps（依赖的单元 id），可选 repo（项目仓库之一，省略取第一个）、inputs、outputs、scope、complexity（难易：light、standard 或 heavy，据实标注，内核按它选这个单元用的执行者与思考档）；剧本声明了单元契约时，每个单元还要带 contract：{objective, source_of_truth[], non_goals[], verification_notes}。最多 500 个，每个单元最多 64 个依赖，依赖不能成环；能并行的不要串起来。一个流程只定一次计划：已有计划时再交 plan 会被退回（plan_exists），之后的变化在增量规划里交 plan_delta。

按能独立交付的业务结果拆，单元数取够用的最少：接线与测试随业务单元做，不单拆只搭脚手架或只做组装的空壳单元；测试与环境隔离先用仓库已有的测试链和轻量手段，用完清理，不单造重型测试基础设施。
