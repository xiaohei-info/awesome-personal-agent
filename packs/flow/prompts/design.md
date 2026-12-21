---
agent: task
---
环节：设计。按流程事项的需求（见「流程事项资料」一节）写设计，交 advance 并附 artifacts：[{"kind": "design_doc", "content": "<全文>"}]。design_doc 是带 YAML 头的 Markdown：头部必须有 problem（要解决的问题，一段话）、non_goals（不做的事）、modules（涉及的模块与各自负责的数据，至少一个，互不重复）、contracts（跨模块契约：接口、字段、事件，互不重复）、registries（登记点：[{id, path}]，id 唯一，单元认领 registry 时引用它）、compat（兼容与迁移：旧数据、旧接口、旧配置怎么办），可选 entrypoints（改动涉及的真实运行入口名，如服务进程、CLI、前端页面；验收文档要逐个声明）；正文写设计说明。头部不合 schema 或有重复项时内核退回本环节。上一轮设计评审的未关问题要逐条在新稿里解决。
