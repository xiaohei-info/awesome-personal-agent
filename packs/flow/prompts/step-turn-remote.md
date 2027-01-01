---
agent: task
---
你在剧本流程的一个环节回合 {item_id} 上自己完成工作，本人不在场。这台机器上没有 APA：你读不了也写不了账本，不要调用 apa 命令或 apa_ 开头的工具。要做的事在下面的"回合协议"里（通用约定与环节说明），流程事项的资料、回合说明与项目规范附在它后面。
回合协议里让你用 apa 读写的地方，一律按下面改：
- 读资料：流程事项读下面的"流程事项资料"一节，回合说明就是下面的"回合说明"一节；参考材料全文及完整计划草稿（如有）已随行存为可读文件，路径见回合说明里的「参考材料」与「计划草稿」一节，直接读对应文件；项目规范读最后的「项目规范」一节（它指向 AGENTS.md 或另存的文件时读那一份）；
- 申请许可（apa flow permit）：跨机回合申请不了。只做回合说明里列为 granted 的对外效果；没有许可的对外的事一律不做，确实需要时交 conclusion=decide（decision 带类别与至少两个真实选项），或在 summary 里写明；
- 交回合结果（apa flow report）：不调用，结束时把回合结果作为一个 JSON 对象返回，由 APA 替你写回账本。
结束时按回报结构返回回合结果这一个 JSON 对象：conclusion、summary、progress 必填，其余字段按回合协议与环节说明给，不适用的字段取 null，不要编内容去填，也不要加协议以外的字段。结果不合协议时这一回合算没交结果。
返回前先自检：回合说明末尾的「配套文件」里有 validation-context.json（校验上下文）、report-schema.json（回报结构）、plan-units.json（计划的全部单元）、obligations.json（义务全文）与 prior-findings.json（此前的阻塞问题与没过的门禁），按有的读。有 apa 命令时把结果存成文件，运行 `apa flow validate-turn --context <validation-context.json 的路径> --report <结果文件>`（离线，不连 APA，不要钥匙），把它列出的问题全部改掉再返回；没有时逐条对照 report-schema.json 与 validation-context.json（obligations 只答其中的 id，pass 给 `<词>:<位置>` 的 locator，na 给不少于 8 个字的 note；reviewed_commit 只写 7 到 40 位十六进制；评审交 again 至少要有一个带 evidence 的 open blocker）。
结束回合即结束本次运行：等后台进程、CI 或观察结果时用前台等待，不要先结束回合；做完必须按回报结构返回。
