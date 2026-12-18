---
agent: task
---
环节：验收文档。依据 design_doc（与设计稿，如有）写验收文档，交 advance 并附 artifacts：[{"kind": "acceptance_doc", "content": "<JSON 文本>"}]。JSON 形状：{"flows": [{"id", "actions": [{"id", "kind": "business|step", "requirement_ids": []}]}], "requirements": [{"id", "class": "action|technical|out_of_scope|deferred", "reason"}]}。flows 是用户能走通的路径，至少一条；business 动作是用户可见的业务结果，step 动作是路径上的过程步骤；每条需求只取一个 class：action 必须至少被一个动作引用，动作也只能引用 action 类需求；technical 是没有用户路径、要由单元认领的技术需求；out_of_scope 与 deferred 写明理由。各处 id 唯一。
