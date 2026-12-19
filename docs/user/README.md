# APA user documentation

Chinese version: [简体中文](README.zh-CN.md)

Applies to: v0.2.0. These documents ship with the release and are separate from the design documents under `docs/`: the design documents explain why the system works the way it does; these only explain how to install it, how to use it, and what to do when something breaks.

| Document | Contents | When to read it |
|---|---|---|
| [quickstart.md](quickstart.md) | Install, initialize, start, and see the first value | First use |
| [install-for-agents.md](install-for-agents.md) | Step-by-step install written for an Agent: download and verify, run as a service, connect the Agent, what the user confirms, how to report back | You ask your Agent to install APA for you |
| [run-tiers.md](run-tiers.md) | The three run tiers: kernel only, plus a judge endpoint, plus an Agent, and what each can and cannot do | You want to know what you can use with what you have |
| [troubleshooting.md](troubleshooting.md) | Locating problems with `apa doctor`; common symptoms and fixes | It won't install, won't run, or sends no reminders |
| [delivery-flows.md](delivery-flows.md) | Delivery flows with the `flow` pack 2.0.0: choosing `design-plan`, `doc-plan` or `plan-units`, setting up the `apa-verify` executors, starting from a finalized design, the Plan tab and plan revisions, what you are asked, upgrading flows in progress | You want APA to deliver a requirement as a plan of units |
| [memory.md](memory.md) | How APA and Agent memory divide the work: what goes into APA, what stays in memory, and when an Agent checks APA first | You also use an Agent's built-in or external memory |
| [security.md](security.md) | Remote access, login and sessions, outbound scope, keeping credentials and backups safe | Before exposing the Web UI beyond this machine |
| [upgrade.md](upgrade.md) | Backup, upgrade, rollback, and the local verification checklist to run after an upgrade | Upgrading an existing deployment |
| [uninstall.md](uninstall.md) | Uninstalling cleanly | When you stop using APA |
| [changelog.md](changelog.md) | Changes in each version, including notes on interface language and changes that need migration | Before upgrading |

For the binaries and configuration samples in the release package, see the release artifacts list (design document §16.6): the main program `apa`, source programs and tool adapters, channel ext, Agent plugin packages, the deployment samples under `deploy/`, and a hash list of every file. Use `apa version` to see the version number, build commit, each data structure version, and the protocol versions.
