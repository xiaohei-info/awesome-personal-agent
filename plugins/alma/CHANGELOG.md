# Changelog

## [Unreleased]

### Added
- A notice whose `origin_session` thread is gone (404/410) or invalid still goes to the configured wake route, and Alma now shows a warning naming the thread (it used to be logged only).
- The USER.md block (and the first-message fallback) tells the model to name its chat on terminal calls: `apa --session "$ALMA_THREAD_ID" …`.
- Flow tools (W29): `apa_flow_start` (starts a playbook or coordinator flow carrying the calling thread as `--session`), `apa_flow_report` (the turn result on standard input to `apa flow report <turn> --file -`, never a temp file), `apa_flow_permit` (an effect permit before an outward effect; do it only on `granted`) and `apa_flow_show`. All four are available to a bound run.
- `lib/turn_end.mjs`: a flow turn woken in the main session reports its end. The wake poller registers the thread it posted a delivery with `turn` to; the first final `chat.message.didReceive` on that thread (`response.finishReason` / `finishReasonNormalized`, not a tool-call step) calls `apa flow turn-ended <turn>` once. The kernel answers `{"noop": true}` when the turn already reported; otherwise it closes the turn and starts one supplementary turn. A thread known before posting (`wakeThreadId` in `thread` mode; never in `inbound` mode, whatever `wakeThreadId` is left) is registered before the post and withdrawn when the post fails, so an answer that ends before the post returns is not missed. The registry is in memory: after a plugin restart a pending turn falls back to the turn's time limit. On a shared wake thread, the owner's own message whose answer ends while a turn is pending also ends that turn (the kernel then starts one supplementary turn).
- `apa_ask` takes a required `class` (the ask class: `work.*`, `owner.*` or an effect, enumerated in the tool schema). The kernel answers routed `auto` (decided: carry on with the given choice) or `asked` (only the owner answers); a call without a class gets exit 6 `class_required`. Standing instructions version 12 (the autonomy policy summary replaces the owner's standing rules).
- The declaration names the exporter (`conversation_export`: `alma-apa-export`), and `install.sh` links it into the bin directory next to `alma-headless-run`, so the owner turns the daily review on with one click on the Sources page after confirming the declaration.
- `export/alma-apa-export`, the daily review exporter: an APA source program that reads Alma's chat store read-only and emits `conversation.window` events (the owner's typed turns and the last answer of each turn, without Alma's wrappers, tool parts and reasoning).

### Removed
- Turn-by-turn conversation capture (`POST /v1/capture` from `chat.message.didReceive`, `lib/capture.mjs`): the kernel retired chat capture in favour of the daily review. Per-run `usage.json` accounting stays, now in `lib/usage.mjs`.

### Changed
- `Task` sub-agents are no longer captured: `tool.didExecute` records only `alma herdr` and `paseo` dispatches, and `chat.subagent.didComplete` only adds sub-agent token usage to a background run's `usage.json`. The standing instructions (version 10) tell the parent and the sub-agent to record tracked work themselves.

### Fixed
- A refused `POST /v1/deliveries/{id}/ack` was ignored, so a wake whose ack the kernel rejected stayed claimed and was delivered again every lease. The poller now raises a refused ack with the kernel's status and answer (logged by the poll loop) and logs a refused `/fail`, instead of dropping either silently.
- An `alma herdr new` / `paseo run` session naming an item that is not a delegated item was dropped after the kernel refused the record; the capture now sends one `apa dispatch add` with the item and `--assignee`/`--executor`, the kernel records it unattached with that item as `about`, and the plugin attaches it under that item (`apa dispatch attach --parent`), which creates the delegated child item. It no longer depends on the wording of a kernel error.
- An `alma herdr send` / `paseo send` mentioning the parent item was refused and dropped; a send now carries only `--session` (no item, assignee or `about`, as in Hermes) and the kernel continues the session on its child item.
- The value of `--host <H>` (and of every other value option) was taken as the profile of `paseo-profile-run --host <H> <profile>` or the session of `paseo send --host <H> <agent>`, the commands the resume hints give, which recorded a stray grandchild item or a stray unattached dispatch; options are now read in one pass. A call with parameters the executor shapes do not allow is no longer recorded as the local executor.
- `alma herdr send` is recognized by its `--pane` / `-p` (the only form Alma accepts), and the resume hint gives `alma herdr send --pane <pane>`.
- The captured executor id of a `paseo run` follows its `--profile` / `--provider` / `--model` / `--host` (and the profile of `paseo-profile-run`), the same id `apa_delegate` gives, so a run on its own delegated child item is recorded there.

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
