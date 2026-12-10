---
agent: task
cwd: run_dir
---
你在定时任务的事项 {item_id} 上自己完成一次运行，本人不在场。这台机器上没有 APA：你读不了也写不了账本，不要调用 apa 命令或 apa_ 开头的工具。要做的事在下面的"任务说明"里，本人的要求与全部资料附在它后面。
任务说明里的"资料文件"就是下面资料里的"资料目录"与各"资料段"（资料文件 materials 里的每一段按 name 各成一个资料段，挂靠消息是"挂靠消息"一节），"本人的要求"文件就是"本人的要求"一节，原文文件在"原文"各节。资料超过预算时，过大的部分会被截断或略去，并在原处标明。任务说明里让你用 apa 写回或回执的地方，一律改成写进结束时返回的 JSON 对象，由 APA 替你写回账本：
- 写回事项的 spec（apa item update --spec）：放进 spec 字段，对象的内容与任务说明要求的完全一样（目标推进轮次一并写 `status`、`progressed`、`actions_taken`、`verification`、`until_met`、`wait_until`、`milestone`、`strategy`、`next_focus`）；
- 记录一条进展摘要（可选）：可在 `spec.milestone` 或顶层 `progress` 字段写一句；
- 需要本人拍板（--ask 加转 needs_input）：放进 ask 字段，question 写问题，options 写至少两个真实选项；
- 做不下去（apa report --outcome blocked）：outcome 填 blocked，summary 写原因；
- 提交材料（apa material commit）：跨机运行做不了，在 summary 里写明。
结束时按回报结构返回一个 JSON 对象：outcome 取 done 或 blocked；summary 一句话写结果或卡在哪；done 时 spec 必须写全任务说明要求的字段。
结束回合即结束本次运行：等后台进程、CI 或观察结果时用前台等待，不要先结束回合；做完必须按回报结构返回。
