# Harness plugins

This directory holds the plugins that connect APA to agent harnesses. A plugin is a thin layer: it reads stdin or the host's hooks, calls the kernel through the `apa` CLI or the HTTP API, and carries kernel-rendered text into the host unchanged. Harness-specific code lives only in `plugins/<harness>`; the kernel never names a harness (see [`AGENTS.md`](../AGENTS.md)).

## Plugins in this repository

| Directory | Host | What it does |
|---|---|---|
| [`alma/`](alma/README.md) | Alma | Full plugin: standing instructions, per-message injection, native tools, dispatch capture, wake delivery, headless wrapper, conversation exporter |
| [`hermes/`](hermes/README.md) | Hermes | Full plugin (first harness): the same capabilities through Hermes hooks and the gateway |
| [`herdr/`](herdr/README.md) | herdr terminals | Executor wrappers only: launch, await, cancel, steer and usage for runs in herdr terminals; no session plugin |
| [`paseo/`](paseo/README.md) | Paseo agent manager | Executor wrappers only: launch, await (finds the run by label and reads the result from the daemon, so it survives an APA restart), cancel and usage for runs on local or remote Paseo daemons; a reference implementation of the external-agent-manager declaration |
| [`apa-verify/`](apa-verify/README.md) | None (deterministic executor & worktree wrapper) | Not a harness plugin: one program that flow steps run through ordinary declarations with `headless.report: stdout` to check CI (`ci`), run a check script (`run`), probe a service (`probe`), confirm a merge (`merged`), or merge (`merge`), returning pass, fail or pending as a turn result; `worktree` wraps LLM executor commands in per-item git worktrees; `declare` writes the deterministic executor declarations |

## Where to start

1. Main document [§11](../docs/solution-design.md) (harness interface) and [§13.6](../docs/solution-design.md) (background execution); the reading order for plugin developers is in [`docs/README.md`](../docs/README.md#reading-order).
2. [Appendix A](../docs/appendix-a-harness.md): plugin conventions (§A.1, including [Standard plugin configuration and delivery parameters](../docs/appendix-a-harness.md#standard-plugin-configuration-and-delivery-parameters)), the headless run declaration (§A.2), and how the existing plugins are built (§A.5).
3. The integration checklist, [§A.7](../docs/appendix-a-harness.md#a7-harness-integration-checklist-best-practices) (Chinese copy: [appendix-a-harness-checklist.zh-CN.md](../docs/appendix-a-harness-checklist.zh-CN.md)), and the identity acceptance list (§A.8). Go through both before shipping.

## Quick reference for a new plugin

Use the host's naming style; keep the meaning and the default.

| Topic | Alma / Hermes | Default | Rule |
|---|---|---|---|
| Agent name | `agentName` / `agent` | Harness name | Every call is `apa --as <name> …`; key file `<APA_HOME>/keys/<name>.json`, no fallback to the default login, no credential in settings |
| CLI path | `apaBin` / `apa_bin` | `apa` on `PATH` | Minimal child environment; keyed HTTP calls never follow redirects |
| Session on writes | from the current turn | — | `--session <conversation id>` on originating writes (`apa_flow_start` / `apa flow start`, `apa_propose` / `apa_source_propose`, `apa delegate`, `apa dispatch attach`, `--mention` comments); never via environment variables. The kernel strips a `~<cursor>` suffix |
| Wake mode | `wakeMode` / (`session_key` + `allow_gateway_injection`) | Placeholder, not a valid choice | Explicit owner choice: main session, host triage, or off; unchosen fails loudly (§A.7.3) |
| Default wake target | `wakeThreadId` / `session_key` | Placeholder / empty | Where every wake and notice goes unless `origin_session` is set |
| Routing to `origin_session` | Controlled by kernel (`disturb.delivery`, a project's `notify_session`) | — | No per-plugin switch. Whenever a claimed delivery carries non-empty `origin_session`, deliver there first; fall back to the default target only when gone (e.g. 404/410) or invalid; on 409/5xx/timeouts call `POST /deliveries/{id}/fail`. Reject `.`, `..`, `/`, `\` and control characters in `origin_session` and URL-encode it. `ack` `external_ref` = the conversation that received it (§A.1, §A.7.10) |
| Delegation preference | `preferDelegate` | `false` | Prompt hint only; never intercept tools or rewrite commands (§A.7.4) |
| Exporter | `plugins/<harness>/export` | — | Owner's words only; skip headless, scheduled, one-shot and sub-agent sessions; fail closed; `Session-Id` header (§A.7.1) |
| Headless marker | per plugin (`apa-state/headless`, `apa-state/bindings`) | — | Mark sessions the headless wrapper started so capture and export skip them (§A.2, §A.5) |
| Dispatch handles | per plugin shapes | — | Record only dispatches with a defined shape and a resumable handle; native sub-agents are not captured (§A.7.8) |
| Self-check | `selfcheck.command` in the declaration | Optional | Read-only, ≤ 5 s, JSON stdout (§A.1) |
