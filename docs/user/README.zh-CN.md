English version: [English](README.md)

# APA 用户文档

适用版本：v0.2.0。这些文档随发布物交付，与 `docs/` 下的设计文档分开：设计文档说明系统为什么这样做，这里只说明怎么装、怎么用、坏了怎么办。

| 文档 | 内容 | 什么时候读 |
|---|---|---|
| [quickstart.md](quickstart.zh-CN.md) | 安装、初始化、启动、第一次看到价值 | 第一次使用 |
| [install-for-agents.md](install-for-agents.zh-CN.md) | 写给 Agent 的逐步安装：下载与校验、作为服务运行、接入 Agent、本人要确认的事、怎么汇报 | 让你的 Agent 替你安装 APA |
| [run-tiers.md](run-tiers.zh-CN.md) | 三档运行形态：只有内核、加判断端点、加 Agent，各自可用与不可用的能力 | 想知道手里有什么就能用什么 |
| [troubleshooting.md](troubleshooting.zh-CN.md) | 用 `apa doctor` 定位问题，常见症状与处理 | 装不上、跑不起来、没有提醒 |
| [delivery-flows.md](delivery-flows.zh-CN.md) | 用 `flow` 能力包 2.0.0 做交付流程：选 `design-plan`、`doc-plan` 或 `plan-units`，配好 `apa-verify` 执行者，从定稿设计稿开始，计划页签与计划修订，会问你什么，升级在途流程 | 想让 APA 把一个需求拆成单元交付 |
| [memory.md](memory.zh-CN.md) | APA 与 Agent 记忆怎么分工：什么进 APA、什么留在记忆，Agent 何时先查 APA | 同时在用 Agent 自带或外接的记忆 |
| [security.md](security.zh-CN.md) | 远程访问、登录与会话、外发范围、凭据与备份的保管 | 把 Web 暴露到本机之外之前 |
| [upgrade.md](upgrade.zh-CN.md) | 备份、升级、回退，以及升级后在本机逐项核对的验证清单 | 升级已有部署 |
| [uninstall.md](uninstall.zh-CN.md) | 干净地卸载 | 不再使用时 |
| [changelog.md](changelog.zh-CN.md) | 各版本变更，含界面语言说明与需要迁移的变更 | 升级之前 |

发布包里的二进制与配置样例见发布物清单（设计文档 §16.6）：主程序 `apa`、来源程序与工具适配器、渠道 ext、Agent 插件包、`deploy/` 下的部署样例和每个文件的哈希清单。用 `apa version` 查看版本号、构建提交、各数据结构版本与协议版本。
