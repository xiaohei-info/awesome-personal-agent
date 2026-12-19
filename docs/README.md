# Documentation index

APA (Awesome Personal Agent) is an open-source, self-hosted personal agent layer that sits on top of an agent harness (called an Agent in the UI and the user docs). It gives an Agent, which otherwise only moves when it is called, initiative of its own, so that it becomes a real personal assistant rather than a chat tool or a development tool.

These documents describe APA 0.2.0 and are the basis for implementing and accepting it. This release supports one host, and the same host can have several executors (who does the work is chosen only as an executor, main document §6.17, §13.6). The plan for connecting other hosts is in §20. The main document does not name vendors or products; the adapted targets are listed in Appendix A and Appendix D. Order of authority: the `docs/` design documents > [`AGENTS.md`](../AGENTS.md) > CI and code > [`README.md`](../README.md).

## Documents

| Document | Contents | When to read |
|---|---|---|
| [solution-design.md](solution-design.md) | Main design document: the decisions adopted in this revision, why APA exists (positioning, background, problem, value), goals and commitments, scenarios, architecture, domain model, detailed module design, judgment layers and the probability judgment protocol, security, comparison with similar projects, version roadmap, settled decisions and risks | Required reading |
| [web-ui.md](web-ui.md) | Web UI design: information architecture and navigation, page responsibilities, the authoritative location of each setting, how red dots and to-dos are counted, save methods, main flows, glossary and copy principles, per-page details; main document §4.1 keeps only an overview | When developing or reviewing the web UI |
| [appendix-a-harness.md](appendix-a-harness.md) | Plugin conventions, headless run declarations, each harness's flags and exit codes, the full hook table, field-verification conclusions for the first harness, research conclusions for the other harnesses | When developing a harness plugin |
| [appendix-a-harness-checklist.zh-CN.md](appendix-a-harness-checklist.zh-CN.md) | Chinese copy of the harness integration checklist (Appendix A §A.7) | When connecting a new harness |
| [appendix-b-api-cli.md](appendix-b-api-cli.md) | Command-by-command CLI list, HTTP routes, error responses, standard event types, protocol versions, v0.2.0 changes to existing contracts | When developing the kernel, CLI, web or an ext |
| [appendix-c-capability-pack.md](appendix-c-capability-pack.md) | `pack.yaml` fields, source rule outputs and field conditions, enumerated actions, prompt template fields, validation rules and compatibility with v0.1 packs, examples | When writing or loading a capability pack |
| [appendix-d-adapters.md](appendix-d-adapters.md) | The targets adapted in this release (harness, channels, source tools, verification schemes), each tool's specific conventions and field-verification conclusions, where model endpoint field results are written back | When connecting or replacing a source tool or channel |
| [known-failures.md](known-failures.md) | The list of characterized known e2e failures: test case and reproduction command, failure symptom, characterization (real bug / stale assertion / environment issue) and basis, whether it blocks going live, handling status and commit | Before going live, when judging whether a red e2e is a known item on the list |
| [engineering-norms.md](engineering-norms.md) | The full engineering rules summarized in `AGENTS.md`: performance and storage (process-data lifecycle, checking the disk before backups, read/write separation and indexes, minimal payloads, transfer caching, large-sample verification), test suite speed and concurrency, and retiring old logic without leftovers | When adding storage, queries, interfaces, web pages or test fixtures, and before a refactor or replacing an approach |
| [glossary.md](glossary.md) | The Chinese → English terminology used across the documents and aligned with the web UI's English copy, injection hook names, and the runtime literals kept in Chinese | When translating, writing documents, or reading the Chinese UI against the English documents |

## Developer integration

Use a read-only key to [pull events](appendix-b-api-cli.md#pulling-events); the consuming program stores its own cursor. You can debug with `apa events --follow`.

## User documentation

[`user/`](user/README.md) holds the user documentation shipped with the release artifacts: quick start, an install guide written for the Agent that installs APA for its user, the three run tiers, delivery flows ([`user/delivery-flows.md`](user/delivery-flows.md)), the division of work with Agent memory, troubleshooting, security notes, upgrade notes, uninstall notes and the changelog. It is separate from the design documents and is written for the people who install and use APA.

## Diagrams

Every diagram has an interactive HTML version and a rendered PNG.

| Diagram | Files | Where in the text |
|---|---|---|
| System architecture | [HTML](diagrams/architecture.html) · [PNG](diagrams/architecture.png) | §5.1 |
| Domain model | [HTML](diagrams/domain-model.html) · [PNG](diagrams/domain-model.png) | §6.1 |
| Item lifecycle | [HTML](diagrams/item-lifecycle.html) · [PNG](diagrams/item-lifecycle.png) | §6.4 |
| Judgment layers | [HTML](diagrams/judgment-layers.html) · [PNG](diagrams/judgment-layers.png) | §8.1 |
| Inbound pipeline | [HTML](diagrams/inbound-pipeline.html) · [PNG](diagrams/inbound-pipeline.png) | §9 |
| Background execution | [HTML](diagrams/background-execution.html) · [PNG](diagrams/background-execution.png) | §13.6 |

## UI screenshots and demo storyboard

[`screenshots/`](screenshots/) holds the Web console screenshots used by the README. [`demo-storyboard.md`](demo-storyboard.md) holds the 30–60s hero demo recording script to replace the static hero image.

## Reading order

| Reader | Suggested order |
|---|---|
| Readers new to APA | §1–§4 → §19.5 |
| Reviewers | The two decision tables at the start of the main document → §1–§5 → §8 → §9.3 → §14 → §20–§21 |
| Kernel and web developers | §5 → §6–§10 → §12–§15 → §17 → Appendix B, C; web developers also read the UI design |
| Harness plugin developers | [`plugins/README.md`](../plugins/README.md) (entry point and settings quick reference) → §5 → §6.13 → §11 → §13.6 → §14 → Appendix A |
| Ext and Source developers | §5 → §9 → §10 → §17 → Appendix B, D |

## Directory conventions

- Main document section numbers stay stable; other documents refer to them with `§`.
- Every new document must be registered on this page; keep the number of appendices small.
- The main document does not name vendors or commercial products and uses category names instead; names appear only in Appendix A, Appendix D and the respective adapter directories.
- A conclusion marked "needs field verification" is first registered in main document §21.3 with an ID and who confirms it.
- The user documentation (quick start, three run tiers, division of work with Agent memory, troubleshooting, security notes, upgrade notes, changelog) lives in `docs/user/` and ships with the release artifacts (§16.6); it is not part of the design documents.
- `diagrams/<name>.html` and the `.png` of the same name come in pairs and are updated together.
- Documents describe the current design in the present tense; settled decisions are written back into the relevant sections, and main document §21.1 keeps only conclusions and rationale.
- The synchronization requirements when behavior changes are in [`AGENTS.md`](../AGENTS.md).
