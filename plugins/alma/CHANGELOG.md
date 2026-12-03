# Changelog

## [Unreleased]

### Changed
- `Task` sub-agents are no longer captured: `tool.didExecute` records only `alma herdr` and `paseo` dispatches, and `chat.subagent.didComplete` only adds sub-agent token usage to a background run's `usage.json`. The standing instructions (version 10) tell the parent and the sub-agent to record tracked work themselves.

### Fixed
- An `alma herdr new` / `paseo run` session naming an item that is not a delegated item was dropped after the kernel refused the record; it is now recorded unattached and attached under that item (`apa dispatch attach --parent`), which creates the delegated child item.

## [0.1.0] - 2026-12-02

### Added
- Native Alma plugin (`apa-alma`) integrating Alma with APA (`awesome-personal-agent`).
- Registered the 34 `apa_*` tools (`apa_read_file`, `apa_list_dir`, `apa_material_commit`, `apa_proposals_apply`, `apa_delegate`, `apa_dispatch`, `apa_item_history`, `apa_declare_headless`, and 26 CLI-backed ledger/item/project/material/source tools).
- Standing instructions management in `~/.config/alma/USER.md` with first-message fallback and optional `preferDelegate` guidance.
- Per-turn ledger injection (`chat.message.willSend`) with compaction detection and automatic re-injection.
- Human-turn conversation capture (`POST /v1/capture`) with host/plugin envelope stripping and per-run `usage.json` accounting (`chat.message.didReceive`).
- Automatic dispatch and subagent completion receipt capture (`tool.didExecute`, `chat.subagent.didComplete`).
- Headless run thread binding (`alma-headless-run`, `declaration.json`) and `read` / `edit` / `full` tool access-tier gating (`tool.willExecute`).
- Opt-in APA wake and proactive notice poller (`thread`, `inbound`, `off`) with explicit settings readiness checks.
