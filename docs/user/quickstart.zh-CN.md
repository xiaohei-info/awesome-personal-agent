English version: [English](quickstart.md)

# 快速开始

目标：一小时内装好，看到第一次价值，并知道哪里坏了怎么查。

## 1. 安装

从发布包取得与你的系统匹配的 `apa`（单个静态二进制，含内核、CLI、Web 与内置能力包），先核对哈希清单，再放进 `PATH`：

```sh
sha256sum -c SHA256SUMS      # 清单里的每个文件都应为 OK
apa version                  # 版本号、构建提交、各数据结构版本与协议版本
```

不需要编译工具链和源码目录。来源程序、ext、插件包、部署样例都在同一发布包里。

## 2. 初始化与启动

```sh
apa init      # 建立数据目录（默认 ~/.apa，可用 APA_HOME 改写）并设置 Web 登录口令
apa serve     # 启动服务；默认只监听本机
```

口令至少 12 个字符。`apa serve` 默认只监听回环地址，此时不需要任何额外配置。常开主机上请把 `apa serve` 注册成系统服务，样例见发布包里的 `deploy/systemd/`。

## 3. 第一次看到价值

1. 浏览器打开 `apa serve` 打印的本机地址，用刚设的口令登录。
2. 在 Web 新建一个项目和一条事项，给它一个截止日期或计划日期（可再给一个时段）；排了期的事项可在“今天 › 日历”里按日、周、月查看。
3. 打开“今天”视图（Web，或命令行 `apa today`）：到期与计划在今天的事项在这里。
4. 把事项设为“等待”，到期时会有跟进提醒；这一步只需要内核，不需要模型端点和 Agent。

## 4. 自检

```sh
apa doctor
```

`apa doctor` 只读，逐项给出结论（正常、提醒、错误）和下一步，并说明你现在处于三档运行形态的哪一档、缺什么才到下一档。退出码 0 表示没有错误级结论，1 表示有。

## 5. 往上加一档（可选）

- 模型端点：在 Web 的“设置 › 模型”配置生成端点，判断端点可选。填好地址和密钥后点“获取模型”从列表里选（取不到就手动填写），再点“测试连接”确认能用，最后保存；每个端点要选在本机还是外部（`locality`）。外部端点会让来源内容离开你的主机，先读[安全说明](security.zh-CN.md)的“外发范围”。
  - 生成端点：第一项先选协议，按端点实际讲的接口选：“OpenAI Chat Completions”（`/chat/completions`，默认，本机推理服务一般选它）、“OpenAI Responses”（`/responses`）、“Anthropic Messages”（`/messages`）或“Google Gemini 原生”（`/v1beta/models/...:generateContent`）。经 New API、Magpie 这类网关接 Claude 模型时选“Anthropic Messages”，接 Gemini 模型时选“Google Gemini 原生”；网关把一种接口转成另一种时结构化约束可能丢失，起草会逐条失败。“测试连接”用起草建议的真实约束试一次，结果写明协议与原生结构化输出方式；提示“端点可能不支持结构化输出，试试另一种协议”时换一种再测。详见附录 D.7。
  - 判断端点：协议默认“TypeSafe Jev（System One 接口）”，地址已预填 `https://api.typesafe.ai/v1`、模型 `jev-latest`，填上密钥即可“测试连接”；直连受地区限制时（“测试连接”会提示“服务在当前网络位置不可用”），可填兼容的网关地址：把地址改成网关的接口根（APA 会在后面追加 `/systemone`），模型名按网关的写法填。超时预填 30000 毫秒，因为首次调用可能需要约 10 秒。自己部署的分类服务选“自建分类服务（probability-judgment/1）”，地址填完整路径。不需要写任何转换程序。
- Agent：先在“设置 › Agent”里为你用的 Agent 选“＋ 接入新的程序”（Hermes 粘贴发布包里的 `plugins/hermes/headless/declaration.json`，Alma 粘贴 `plugins/alma/headless/declaration.json`），再到这个 Agent 的页面生成钥匙；然后在 Agent 里安装 APA 插件，填入 APA 地址和这把钥匙（[Hermes 插件](../../plugins/hermes/README.md)、[Alma 插件](../../plugins/alma/README.md)；其他命令行 Agent 用 `apa login --url <url> --token -` 登录，见[给 Agent 的安装指南](install-for-agents.zh-CN.md)）；再到“设置 › Agent”允许 APA 在后台拉起它，然后在“执行者”页顶部的分工里把它的执行者选为日常执行者（以你自己的 Agent 身份做事的主执行者同样在这里选）。简报和复盘已经默认安排好（工作日 08:30 简报、每周五 17:30 复盘），这一步之后从下一个时间点开始出；在“今天 › 简报”点开卡片可改时间、项目和写作要求。
- 来源：仓库自带的来源程序登记时自带名字（如"iCloud 邮件""Apple 日历""GitHub"），表单里预填，可以改；自己写的脚本或程序登记时必须起名。之后可在来源页改名。再选默认项目和外发范围；附带的拉取程序用 `apa source auth <id>` 认证。

每一档各自能做什么，见[三档运行形态](run-tiers.zh-CN.md)。
