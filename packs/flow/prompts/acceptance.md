---
agent: task
---
环节：验收文档。依据 design_doc（与设计稿，如有）写验收文档，交 advance 并附 artifacts：[{"kind": "acceptance_doc", "content": "<JSON 文本>"}]。JSON 形状：{"flows": [{"id", "actions": [{"id", "kind": "business|step", "requirement_ids": []}]}], "requirements": [{"id", "class": "action|technical|out_of_scope|deferred", "reason"}]}。flows 是用户能走通的路径，至少一条；business 动作是用户可见的业务结果，step 动作是路径上的过程步骤；每条需求只取一个 class：action 必须至少被一个动作引用，动作也只能引用 action 类需求；technical 是没有用户路径、要由单元认领的技术需求；out_of_scope 与 deferred 写明理由。各处 id 唯一。

运行入口：改动有真实运行入口（服务进程、CLI、前端页面等）时，在顶层加 "entrypoints": [{"id", "start", "wiring": [], "boundaries": [], "smoke"}]，每个入口一行：start 是真实启动方式（命令或进程入口），wiring 是这个入口必须接通的生产依赖（存储、队列、下游服务、配置等，不能是替身），boundaries 是终验必须穿越的验证边界（如 HTTP 接口、进程间调用、浏览器渲染），smoke 是仓库自带的真实组装冒烟命令（有就写）。design_doc 的 entrypoints 每一项都要在这里出现。改动没有运行入口（纯库、纯文档）时不写。

start、smoke 与验证手段先用仓库已有的启动方式、测试与门禁，需要隔离时用轻量手段（独立端口、随机前缀、临时目录）；不把专门搭建的重型环境写成验收前置。
