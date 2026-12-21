---
agent: task
---
环节：读入设计稿。本人已把定稿的设计稿以 basis 关联到流程事项，说明开头列出了它们的材料 id。逐份按回合说明「参考材料」一节给的方式读全文，然后只摘录、不改写，整理成一份 design_doc，交 advance 并附 artifacts：[{"kind": "design_doc", "content": "<全文>"}]。design_doc 的头部字段（problem、non_goals、modules、contracts、registries、compat，设计稿写到运行入口时加 entrypoints）都从设计稿里摘，设计稿没写到的留空数组，不替设计稿补设计；modules 至少一项（设计稿连涉及的模块都摘不出时交 fail，在 summary 里写明）；正文列出每段摘录出自哪份材料。说明里没有关联的设计稿，或读不到全文时，交 fail 并在 summary 里写明缺什么。
