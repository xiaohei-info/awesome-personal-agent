# APA v0.2.0 design revision: change list relative to the current design

Baseline: the design on the repository trunk at v0.1 (`docs/solution-design.md`, Appendices A–C, `AGENTS.md`). The complete revised files are the main document and Appendices A–D under `docs/`, plus `AGENTS.md` at the repository root.

- The square brackets at the end of each entry hold the capability number (A2, B1 …) or the ruling question number (Q1–Q14) from the overall review conclusions (hereafter "review conclusions").
- Every entry that changes existing ledger data, event payloads, configuration fields, the API or the CLI has a separate "**Migration**" row. An entry without that row is purely additive or changes documentation only.
- Section numbers refer to the revised documents.

## Statistics

| Group | Entries | Of which with migration notes |
|---|---|---|
| 1. Contract and write-path changes | 20 | 16 |
| 2. New capabilities | 33 | 8 |
| 3. Default value changes | 12 | 7 |
| 4. Removals or narrowing | 10 | 3 |
| Total | 75 | 34 |

In addition: 9 documentation structure and correction entries (section 5, not counted in the table above); 7 places where details of the review conclusions are overturned and 6 places the review conclusions did not cover that this revision settles (section 6); 1 known gap (section 7); four decisions made at design confirmation (section 9).

All 33 capabilities that the review conclusions classify as "required for the first release" (A2–A7, B1–B6, C2–C4, D1–D5, E2–E4, F2–F4, G1–G6, H1) have corresponding entries; the cross-reference table is in section 8.

The changes from the workbench capability iteration (added before the v0.2.0 release, work groups W16–W24) are listed separately in section 10 and are not counted in the table above: 41 entries, each with its migration method.

---

## 1. Contract and write-path changes

| # | Change | Current | Revised | Where |
|---|---|---|---|---|
| K-01 | Fields of judge-type templates [B1, B2] | `confidence_threshold`, `escalate_to`, and options could include "needs explanation" | These three are removed. Judge-type templates now use `answer_by` (an ordered list of `classifier`, `chat`; `classifier` is only for yes/no questions), `band {low, high}`, `on_undecided` (required), `single_shot`, `criteria`; generate-type templates gain `relay_to`; a new placeholder `instruction_path` is added | Appendix C.7, §8.3 |
| K-02 | Semantics of passing upward [B1] | One kind of "escalation": on low confidence, switch to another template, and the judgment result takes the first level; a low-confidence "ignore" is dropped | Split into two. Same-question escalation: the same question is answered again by another backend (classification endpoint → chat endpoint); relay: the question changes, switching to a generate-type or task-type template. No level's undecided result is silently dropped; when every level is undecided, the safe default declared by the template is taken and marked "low confidence" | §8.3, §8.9 |
| K-03 | Model endpoint configuration [B2] | One `model_endpoint` in the policy | `judge_endpoint {url, api_key, protocol, model?, locality, timeout_ms, max_batch, max_material_chars}` and `generate_endpoint {url, api_key, protocol, model, locality}`; the generate endpoint's `protocol` takes `chat-completions` (the default, used when not written), `messages`, `responses`, each using its native structured output (Decision 55); `screening_timeout_ms` moves to the top level | §6.13, §8.1, §8.7, Appendix B.2, D.7 |
| K-04 | Probability judgment protocol (version 1) [B2] | None | The wire contract between the kernel and the classification endpoint: batched questions, `p_yes` per question, `probability_source`, error codes at two levels (whole batch and single question); `self_reported` probabilities are rejected. Judge endpoints get an adapter per protocol: the judgment interface of a native classification model service, `system-one` (the default for new configurations on the Web), and the self-hosted service's `probability-judgment/1` share batching, retries and health handling; converting log probabilities from a chat endpoint (`chat-logprobs`) is a different way of obtaining values, and whether it is offered is decided by `SPIKE-LOGPROB` | §8.8 |
| K-05 | Judgment trail [B2, B6, G6] | Each judgment records one `run.finished` (`category: judge`) Event | One judgment record per question (new run-queue data with the per-level results, who settled it, and shadow and spot-check flags), retained for 180 days by default; commands that use a judgment carry the `judgment` id in their own Event payload | §6.16, §8.6, Appendix B.2 |
| K-06 | Inbound pipeline [A2, B3, B4] | Dedup → attribution → rules → judge-type choice of three (proposal, ignore, attach); drafting only on low confidence | Six steps: dedup → attribution → rules → pre-screen (yes/no question) → drafting → merging and entering `proposed`. Everything that enters the proposal stream is drafted (title, summary, category, project, date, recommended disposition); a drafting failure does not block | §9.3, Appendix C.7 |
| K-07 | Outlets and conditions of source rules [A2, A6, A7] | `then` only has become a proposal, ignore, pass to judgment; conditions only by type, source, sender | Six outlets: `proposed`, `ignore`, `screen`, `extract`, `digest`, `alert`. New `where[]` (`eq, ne, in, gt, gte, lt, lte, changed, crosses_above, crosses_below`, the last three only for `metrics.<name>`), `project_by: repo_remote \| fixed:<project> \| draft \| none`, `on_update: refresh \| attach`, `merge_key`, and template names overridable per rule | Appendix C.5, §9.3 |
| K-08 | Dispositions and not-judged reasons of source events [B1, F4] | Dispositions: `pending`, `attached`, `proposed`, `ignored`, `unjudged`, `expired`; reasons: `model_unavailable`, `undecided` | New dispositions `digest`, `alerted`; new reasons `outbound_unset` and `restored` (N-25); `undecided` is no longer produced. Source events gain `metrics`, `merge_key`, `items[]`, `judgment` | §6.10, §9.3 |
| K-09 | Standard event of the Source execution contract [A6, B5] | Fixed fields | Three new optional fields: `metrics` (a numeric dictionary), `items[]` (aggregated messages, each `{sender, text, at}`, at most 200; from 2026-11-23 `text` may be empty, and there is optional `attachments` metadata, see Appendix B.6), `merge_key`. The contract version number is unchanged | §9.2 |
| K-10 | Correlation key of mail sources [A3] | The mail adapter produces no correlation key | The Message-ID of the thread's root message is the correlation key, shared by replies and the original; mail rules default to `on_update: attach` | §9.4, §9.7, Appendix D.2 |
| K-11 | Attribution: a reply moves a waiting item back to actionable [A3] | Correlation keys are only used to attach to delegated items and to refresh items created from source objects | New "attach to the owner's items": a match on an undelegated, unclosed item is recorded as an attached message; when the item is in `waiting` and is waiting on a person or an outside party, the kernel (operator system) moves it back to `open` and cancels pending follow-up timers, which can be undone. The owner can register correlation keys for an item. Comments and reviews are messages about an object; the rule declares `on_update: attach`, they are only recorded as attached messages, and they do not change the item's title, body or summary; when a webhook mapping does not set `detail`, the raw payload is no longer used as the body | §9.4, §9.5, Appendix B.6, Appendix C.14 |
| K-12 | New fields on Source registrations and projects [B3, F4] | None | Source: `default_project`, `outbound {local, external}`; Project: `capture_outbound`. The outbound scope can only be set on the Web | §6.5, §6.10, §14.14 |
| K-13 | New fields on items and deliveries [C3, C4, B5, E3, A6] | None | Items: `planned_for` (date), `proposal {recommend, attach_to?, reason, low_confidence, sources[]}`, progress (with an optional date). Deliveries: `item` may be empty (`alert` outlet), in which case `origin` is present | §6.3, §6.9 |
| K-14 | New commands and new stable events [C4, B5, E3] | None | Commands: `item.progress`, `proposal.attach`, `proposal.batch`, `inbound.backlog_rules`, `inbound.backlog_score`, `inbound.backlog_rejudge`, `inbound.backlog_restore`. Stable outward events: `item.progress_added`, `proposal.attached` | §7, §10.1, Appendix B.4 |
| K-15 | Session kind [F2, Q9] | Tier 2 commands based on the owner's own words only check that the words and the session reference are non-empty | The integration reports the session kind with every call (`APA_SESSION_KIND` / `X-APA-Session-Kind`: `direct`, `group`, `unknown`); answering on behalf based on the owner's own words is accepted only under `direct`, and everything else (including not reported) gets exit code 23, error code `session_not_direct`. Grants are unaffected | §14.5, Appendix A.1, B.3 |
| K-16 | Handling of follow-ups that come due [D2, Q3] | The `follow_up` clock rule calls the judge-type choice of three via `do[]` | A rule ladder fixed in the kernel: for the first `remind_rounds` rounds, remind once each and offer three actions, "Nudged", "Wait longer", "Give up"; after that, move to `needs_input` and ask whether to keep it. ~~The judge type only optionally answers "can this round be raised later" (`defer_with`).~~ **Cancelled (2026-11-23)**: follow-ups do not call models. `follow_up` rules no longer write `do[]`; a new rule type `stale` is added | §7.3, Appendix C.4 |
| K-17 | Wiring of chat candidate capture [A5] | Went through the mail-style choice-of-three judgment, one proposal per conversation, and the extraction template was never called | Always goes through the `extract` outlet: `capture-prescreen` pre-screens, then `triage-extract` extracts, and one conversation can yield zero or more candidates | §9.3, Appendix C.14 |
| K-18 | Meaning of `disturb.threshold_judge` [B1] | When enabled, the judge type chooses one of three: send now, merge into the digest, keep on the Web only | ~~When enabled, the judge type only answers "can this decision be sent later", and can only reduce interruption~~ **Cancelled (2026-11-23)**: delivery-deferral judgment is removed; the key is ignored when read | §7.4, §8.9 |
| K-19 | Health signals [D5] | Eleven | Thirteen: `stalled_delegations` and `clock_lag` are appended at the end, both at reminder level | §15.2, Appendix B.2 |
| K-19b | Chat capture on by default, failures visible (2026-11-23) | Had to be enabled per project; sessions without a project or failures only showed in the plugin log | On by default, and enabled once for existing projects at startup; sessions without a project and failures the plugin did not deliver go into the diagnostics page `capture_failures` (the fourteenth signal, reminder level) | §6.5, §15.2, §16.5 |
| K-20 | Startup and login constraints of the Web entry point [E2] | No restriction on the listen address; sessions never expire; no minimum password length | When listening on a non-local address, an https `public_url` must be configured, otherwise startup is refused; login rate limiting and lockout; passwords of at least 12 characters; sessions have absolute and idle lifetimes and can be revoked | §14.13, §16.2 |

**Migration** (per entry):

| # | Migration target | Method |
|---|---|---|
| K-01 | Capability packs (configuration) | Built-in packs are rewritten with the release. A user pack in the data directory that overrides a built-in pack is rejected as a whole if it still has removed fields or a judge-type template lacks `on_undecided`, and the built-in pack of the same name takes effect; the health view and `apa doctor` list, field by field, what to change and the corresponding C.7 syntax. There is no pack format version number and no automatic conversion (Appendix C.11) |
| K-03 | Policy (configuration), API | Stored policy versions are not rewritten: a `model_endpoint` read is treated as `generate_endpoint`, with locality `external`. The next time the owner saves the endpoint settings on the Web, they are written as the new fields. `PUT /settings/model-endpoints` also accepts the old request shape in this release |
| K-05 | Event payloads, ledger | A new judgment record table (ledger schema version 2 → 3, additive only). Existing `run.finished` (`category: judge`) events stay as they are and can be replayed; they are not moved into judgment records and are not counted in calibration statistics. Event payloads only gain the optional `judgment` field |
| K-06 | Capability packs, write path | The templates of the built-in `inbound-triage` change from one judgment template to `triage-screen`, `triage-draft`, `triage-extract`. Proposals already generated in v0.1 are not redrafted |
| K-07 | Capability packs (configuration) | `then: judge` is still accepted and equals `screen`; `project_by: none` is still accepted, and when the source has a default project registered, the default project is taken. The rest are new fields |
| K-08 | Ledger data, API | Existing source events stay as they are. Old values where `unjudged_reason` is `undecided` or empty are returned as they are; the kernel treats them as `model_unavailable` and includes them in rejudging. Callers that switch exhaustively over the disposition enum must accept the two new values |
| K-09 | Source programs | All three fields are optional; existing source programs and scripts need no changes |
| K-10 | Ledger data | Mail events already on disk have no thread correlation key and are not backfilled: for "waiting for a reply" items created before the upgrade, a reply still becomes a new proposal (offered during drafting as a candidate for "add to an existing item"). The owner can register a correlation key for such items by hand |
| K-12 | Ledger data, configuration | New columns. Existing sources: `default_project` is empty, `outbound.local` is `full`, `outbound.external` is not selected. **If an existing deployment uses an external endpoint, after the upgrade each source must first have its outbound scope selected once on the Web**; until then, new events the rules cannot settle are recorded as not judged (`outbound_unset`), the health view and `apa doctor` show a notice, and they are rejudged automatically once a scope is selected |
| K-13 | Ledger data, channel ext | New columns; the new fields of old items are empty. Channel exts will receive reminder deliveries whose `item` is empty, and self-written channel exts must handle them; the exts shipped with the package are already adapted. The channel ext protocol version is unchanged |
| K-14 | Event subscribers | Subscribed types are additive only; a subscriber that meets a type it does not handle should skip it and advance its cursor |
| K-15 | API, CLI, host plugins | **No compatibility period**: old plugins do not report the session kind, so answering on behalf based on the owner's own words is always rejected. Host plugins must be upgraded together with the kernel. Read calls, delegation reports and grants are unaffected. Until `SPIKE-SESSION-KIND` has a conclusion, the first host plugin reports `unknown` for gateway sessions and `direct` for terminal sessions |
| K-16 | Capability packs (configuration) | The built-in `follow-up` pack is rewritten. A `follow_up` rule with `do[]` in a user override pack is rejected, with a prompt to delete it; follow-up timers already scheduled are unchanged and are handled by the new ladder when they come due |
| K-18 | Policy (configuration) | The key name and type are unchanged. Where enabled it stays enabled, but the destination "keep unread on the Web only" is no longer chosen by a model |
| K-19 | API | The ids and order of the first eleven signals are unchanged; callers and tests that assert on the total count must change |
| K-20 | Run configuration, login sessions | Deployments that listen on a non-local address add `public_url` before the upgrade; the upgrade pre-check reports it. Existing passwords remain valid; the length rule is only checked when setting or changing a password. All existing login sessions are invalidated after the upgrade, and the owner logs in again once |

The four entries without migration notes (K-02, K-04, K-11, K-17) only affect judgments and events that occur after the upgrade and do not touch existing data.

---

## 2. New capabilities

| # | Capability | Content | Where |
|---|---|---|---|
| N-01 | Structured events handled directly by rules [A2] | Built-in rules cover calendar event creation and updates, reminders that come due, merge request status changes, file changes already consumed by guideline detection, and so on; no model is called | §9.3, Appendix C.14 |
| N-02 | Correlation keys registered by the owner [A3] | `apa item relate --key`, and "Source threads" on the Web item details | §9.4 |
| N-03 | Web workbench basics [C2, A4] | Create and edit items, Markdown rendering of the body, sorting, filtering, full-text search; usable at phone width | §4.1, §3.14 |
| N-04 | Planned date and "Today" [C3] | The item's `planned_for`; the "Today" view (Web and `apa today`, `GET /today`); briefs draw their material from it | §6.3, §4.1 |
| N-05 | Progress entries [C4] | Any item can get dated progress entries, visible on the timeline; `apa item comment` (discussion, can reply to an entry in the same item) | §6.3, §7.1 |
| N-06 | Digest outlet [A7, Q4] | `digest`: content that only needs to be known goes into the "digest" section of the brief, with no item and no reminder | §9.3 |
| N-07 | Alert outlet and condition monitoring [A6, Q4] | `alert` plus numeric and change conditions; the previous value is stored by the Connections module | §9.3, §3.12 |
| N-08 | Merge key [B5] | The same matter arriving from two sources becomes only one proposal; on a match with a confirmed item, only "add to that item" is recommended | §9.3 |
| N-09 | Add to an existing item [B5] | A third disposition for proposals: `apa attach`, `POST /items/{id}/attach` | §7.2 |
| N-10 | Recommended dispositions and batch handling [E3] | Drafting gives a recommendation and a reason; the proposal stream can be handled in batches by recommendation, each with its own Event; `apa proposals apply` | §7.2, §4.1 |
| N-11 | Observation and calibration [B6, G6] | Escalation rate, undecided rate, wrongful-drop rate, acceptance rate; grouped by purpose, template, source and backend; two Web pages, "Thresholds" and "Ignored ones, check a few"; `apa judgment stats\|show\|spot-check` | §8.10, §15 |
| N-12 | Spot checks [B6] | Random samples from events ignored by the pre-screen; the owner clicks "should see" or "not needed"; conclusions are submitted only on the Web, and the CLI is read-only | §8.10 |
| N-13 | Shadow mode [B2, B6] | A new endpoint or a new uncertainty band first only records scores and does not settle anything | §8.10 |
| N-14 | Backlog release [review conclusions 5.7] | Four steps: run rules only, shadow scoring, the owner sets the initial uncertainty band, release rejudging up to a daily limit; applies to events that have come due; `apa source backlog list\|rules\|score\|rejudge` | §9.3 |
| N-15 | Asking about stale items [D3] | The `stale` rule merges into one reminder per week, and the owner chooses continue, reschedule or drop in batches | §7.3 |
| N-16 | Routine pack [D4, Q5] | The `routine` pack: the owner gives a schedule and a task description, and the task type runs it and writes back to the item; or it only creates items on a schedule without calling a model | §13.5, §3.13 |
| N-17 | Daily interruption limit and mute [E4] | A daily limit on reminders pushed through channels; mute by source, project or item; health alerts and web_only decisions are not limited | §7.4 |
| N-18 | Password change and session management [E2] | Change the password, list and revoke sessions on the Web; `apa init --reset-password` | §14.13 |
| N-19 | Outbound control [F4, Q8] | Endpoint locality, per-source outbound scope, trimming, handling when nothing is selected, visibility | §14.14 |
| N-20 | Field mapping and action links for export [Q12] | Markdown directory export: path templates, front matter field mapping, progress and planned dates, generation markers, detection of hand edits, credential-free action links and a Web confirmation page | §10.3 |
| N-21 | Self-check [G2] | `apa doctor`: configuration, endpoints, sources, capability packs, host plugins, duplicate reminders; `--upgrade-check` | §15.5 |
| N-22 | Backup, upgrade, rollback, uninstall [G3] | `apa backup create\|verify\|restore`; automatic snapshot before upgrade; migrations are additive only | §16.5 |
| N-23 | Complete release artifacts and user documentation [G1, G4] | Prebuilt main binary, source programs, exts, plugin packages, deployment samples, a hash manifest; `apa version`; `docs/user/` | §16.6 |
| N-24 | Three run tiers and release gates [H1, G5, Q6, Q7] | Kernel only, plus model endpoints, plus the first host: each of the three tiers stands on its own and is accepted on its own. The release gates come in two stages: development acceptance uses only test doubles and synthetic fixtures; verification against real dependencies (the three run tiers, two real scenarios, field verification items that need real dependencies) is carried out by the owner after upgrading locally, following checklist L1–L12, and is still a release prerequisite (D-03) | §2.4, §20.4 |
| N-25 | Recovering events the old cascade wrongly dropped [D-01] | The owner puts back into the backlog the events within a given time range (optionally limited to sources) that the old cascade's judgment disposed of as ignored and that have no judgment record: preview the count first, then execute; idempotent, with an Event per event; afterwards they are rejudged by the new cascade only through the four backlog-release steps. CLI `apa source backlog restore`; API `GET /source-events/restorable`, `POST /source-events/restore`; command `inbound.backlog_restore` | §9.3, §14.3, Appendix B.1, B.2 |
| N-26 | Web navigation rearranged | Top-level entries in three groups, "Handle, Work, Automation"; at the bottom of the navigation are the status light, "Settings" and "Diagnostics" (Status, Activity log, Background runs); pages under the same entry switch by tabs; on narrow screens the top bar holds only the four main paths and "More"; the proposal stream shows the pending count; the former "Judgment and calibration" is split into "Sources › Ignored ones, check a few" and "Automatic rules › Thresholds", and `/judgments/…` is rewritten to the former; the former "Capability pack views" merges into the type filter of the item list, and `/pack-views` is rewritten to items. All existing page addresses are unchanged | §4.1 |
| N-27 | Settings › Models | The judge endpoint and the generate endpoint get their own page; locality is required when configuring a new endpoint; fetching models (`POST /settings/model-endpoints/models`) and testing the connection (`POST /settings/model-endpoints/test`, the same probe as `apa doctor`) neither change the policy; when a connection test succeeds against a saved endpoint that has an unrecovered failure, a probe-passed `run.finished` is recorded, and otherwise no Event is written (§15.2); stored keys are only sent to their original origin; `GET /settings/model-endpoints` gains `api_key_hint`, and the model endpoint details of `GET /doctor` gain `code` | §4.1, §14.14, §15.5, Appendix B.2 |
| N-28 | Web interface language | Switchable between Chinese and English (Settings › General, the login page); the choice is stored locally in the browser and follows the browser by default; only interface copy and date formats switch, while server-side why/next, notifications, briefs and built-in prompts are unchanged; each page's copy is registered in `strings.ts`, and missing translations and Chinese literals in pages are caught by the build and checks | §4.1, §18 |
| N-29 | Pause models | One global switch in "Settings › Models" pauses both the judge endpoint and the generate endpoint (the policy's `models_paused`, changed only on the Web): endpoint configuration and keys are kept, and while paused the kernel runs as if neither endpoint is configured; a new not-judged reason `models_paused`, which, like `model_unavailable`, is rejudged automatically within the rejudge window, and resuming does not trigger anything extra by itself; while paused, shadow scoring and release rejudging are refused (error code `models_paused`); the health view and the self-check show "Paused", which is not counted as an anomaly | §6.13, §8.7, §9.3, §15.2, §15.5, Appendix B.2, B.3 |
| N-30 | Three read-only interfaces | `GET /deliveries/today` (the number of pushes through channels today and the limit, on the same basis as the daily limit), `GET /source-events/{id}/outbound-preview` (what a source event would actually send under each outbound scope, from the same code as outbound trimming), each item of `GET /rules` gains `class` (reminder rule or action rule), and `unjudged_backlog.detail` of `GET /health` gains `rejudge_days` (the automatic rejudge window from the run configuration, 0 means off); none write an Event | Appendix B.2, B.6 |
| N-31 | Web value vocabulary and settings pages | Kernel values are shown in the interface only by their vocabulary names; IDs are visible only under "Show raw values" (Settings › General, stored locally in the browser); errors are shown in Chinese by error code; the vocabulary exists in Chinese and English, a missing word fails the build, and checks keep it aligned with the kernel values. Settings are split into pages by what the owner wants to do (Reminders and interruptions, I decide, Background permissions, and so on); old addresses and request bodies are unchanged | §4.1, §21.1 Decision 49 |
| N-32 | Source display names and integration declarations | Every source has a name the owner recognizes, the interface refers to it by name everywhere, and the id appears only under "Show raw values"; the source programs shipped in the repository carry an integration declaration (`source.yaml`); when a registration has no name, the declaration's name is taken, and multiple instances of the same program get different names by `config`; when neither is available, registration is refused; `source.rename` renames, recording `source.renamed`; `GET /sources/declared-name` prefills the new registration form | §9.1, Appendix B.1, B.2, Appendix D.1 |
| N-33 | Processing trail | Web: in a source's details, clicking a row in "Recent messages" expands its trail, and `/sources/events/<id>` opens it on its own; the "Timeline" of item details becomes the "Trail", starting with the source message. Where a source message came in, whether a rule or the judgment model screened it (which part of the thresholds), the result, whether drafting succeeded, and what the owner and Agents did afterwards, one sentence per line; an item's trail starts with the message it came from, and continues into the child items dispatched from it. `GET /source-events/{id}/trace`, `GET /items/{id}/trace`; the inbound disposition payload gains `draft`; spot-check conclusions are recorded separately as `inbound.spot_reviewed`; `GET /sources/{id}/events` gains `sort=recent` | §8.10, §9.3, §15.1, Appendix B.2, B.6 |

**Migration** (only eight entries touch existing contracts):

| # | Migration target | Method |
|---|---|---|
| N-04 | CLI, API | `apa item list` gains `--q`, `--sort`, `--planned-for`; existing parameters and output are unchanged; new routes are added only, nothing is changed |
| N-14 | Ledger data | The existing backlog stays as it is. The upgrade itself does not trigger rejudging; deployments with `unjudged_rejudge_days: 0` keep automatic rejudging off. All four steps are triggered explicitly by the owner and are not limited by this switch or the rejudge window |
| N-17 | Policy (configuration) | New keys `disturb.daily_cap` (default 20) and `disturb.mutes[]`. **On existing deployments the daily limit takes effect right after the upgrade**; reminders over the limit stay unread on the Web only; set it to `0` if you do not want a limit |
| N-22 | Data directory | Backup, restore and the upgrade pre-check are all new commands and do not change the existing directory structure; `<APA_HOME>/backups/` is added |
| N-25 | Ledger data, API | A new not-judged reason `restored`, and `unjudged_backlog.detail` of `GET /health` gains a `restored` count; callers that switch exhaustively over the enum must accept the new value. The upgrade does not change the events ignored by the old cascade; their disposition changes only when the owner puts them back |
| N-29 | Policy (configuration), ledger data, API | New key `models_paused`; a stored policy without it reads as not paused, and old versions are not rewritten; a new not-judged reason `models_paused`, and `model_unavailable.detail` of `GET /health` gains a `paused` key and value; callers that switch exhaustively over the enum must accept the new value (Appendix B.6) |
| N-32 | Ledger data, API, CLI | Source registrations get a `name` column, **ledger schema version 3 → 4**: version 3 is frozen on real ledgers (Decision D-02), so this column starts version 4, and the release artifact's schema version is 4. Existing sources get names when `apa serve` starts (first from the integration declaration; those without one are named by type, and a health note is left). Source programs outside the repository could previously be registered without a name; now a name is required, otherwise 400. After the migration, old binaries refuse to open the ledger; rollback is only by restoring the pre-upgrade snapshot, and content written after the upgrade is lost |
| N-33 | Event payloads, event types | Additive only: the disposition payload's `draft` and `inbound.spot_reviewed` are only produced for drafting and spot checks after the upgrade; what is already on disk is not rewritten or migrated; old drafting results are inferred from the reason prefix, and when that is not possible, "Unknown" is shown; old "not needed" conclusions live only on judgment records and disappear once the retention period passes |

---

## 3. Default value changes

| # | Change | Current | Revised | Where |
|---|---|---|---|---|
| V-01 | Initial mode of reminder rules [D1, Q2] | Every rule starts in `observe` | Reminder rules (`follow_up`, `stale`, due reminders) start in `auto`; action rules (including the `alert` outlet) still start in `observe` | §14.8 |
| V-02 | Where inbound goes on low confidence [B1] | A low-confidence "ignore" is dropped | When every level is undecided, it stays as a proposal marked "low confidence" | §8.9 |
| V-03 | When the web_only pre-screen is unsure [F3] | No escalation | Escalated to answerable on the Web only | §8.9, §14.4 |
| V-04 | Scope of content sent to external endpoints [F4, Q8] | The body is sent as is | No default value; nothing is sent until the owner selects; local endpoints default to the full text | §14.14 |
| V-05 | Endpoint locality [F4] | No such concept | `external` when not declared | §14.14 |
| V-06 | Follow-ups coming due [D2, Q3] | The model's choice of three | A rule ladder; ~~`follow-up-defer` off by default~~ **Cancelled (2026-11-23)**: the template is removed | §7.3 |
| V-07 | Project attribution of mail and calendar events [B3] | The built-in mail rule says no project; assigning a project required overriding the built-in pack | The source's default project is taken; when a rule declares `project_by: draft`, drafting picks from the project list | §9.3, Appendix C.14 |
| V-08 | Starting values of the uncertainty band [B2] | One-sided threshold | Inbound pre-screen 0.15 / 0.60; chat pre-screen lower bound 0.10; web_only pre-screen lower bound 0.20; ~~delivery deferral and follow-up deferral upper bound 0.85~~ (**Cancelled (2026-11-23)**); report verification gate lower bound 0.20. When only one end is written, both ends take the same value, i.e. there is no uncertainty band | §8.9 |
| V-09 | Defaults of new configuration keys | — | `judge_endpoint.timeout_ms` 10000, `max_batch` 32, `max_material_chars` 8000; `judgment.spot_check.per_brief` 5; `backlog_release_per_day` 40; `judgment_retention_days` 180; `delegation_stall_after` 24h; `remind_rounds` 2; `stale_after` 14d; absolute session lifetime 30 days, idle 7 days | §16.2, Appendix C |
| V-10 | Interface language policy [G7, Q13] | Not declared | The Web interface switches between Chinese and English (N-28); notifications, briefs, injected text and built-in prompts follow the deployment language (run configuration `language`, English by default, Chinese optional), the CLI is in English; this goes into the release notes | §4.1, §16.2 |
| V-11 | ~~The assistant's tone (persona)~~ | — | **Cancelled (2026-11-27)**: the tone setting is removed entirely (Appendix B.6) | — |
| V-12 | Briefs and weekly reviews available out of the box [requested by the owner] | Instances had to be created by the owner, so there was no brief after installation; without an Agent, an item "needs your handling" was created when due | At startup, one default schedule is created for each of `brief` and `review` that has never had an instance (weekdays 08:30, Fridays 17:30, host time zone, enabled), only once; while an Agent cannot yet run in the background, the periodic brief is skipped when due (recorded as `rule.skipped`, no item, no catch-up run); the briefs page has one card per schedule, where the time, project and content requirements (instance parameter `instruction`; when not written, the template's `default_instruction` is used) can be changed, and it can be run once now (`instance.run`) | §3.6, §4.1, §7.3, §13.5, Appendix B.2, C.7 |

**Migration**:

| # | Migration target | Method |
|---|---|---|
| V-01 | Rule modes in the ledger | If a reminder rule of a built-in pack is still in v0.1's initial `observe` and the owner never switched it, it is switched to `auto` at the upgrade, recording `rule.mode_changed` per rule (operator system), merged into one health note. Rules the owner switched keep their mode; rules in user override packs that explicitly say `observe` or `off` follow the pack. Action rules are unchanged |
| V-04 | Source registrations | Same as K-12 |
| V-06 | Capability packs, timers | Same as K-16 |
| V-07 | Capability packs (configuration) | User packs that override `inbound-triage` only to change the project attribution of mail and calendar are no longer needed: set a default project on the source instead. The projects of existing items are unchanged |
| V-08 | Policy (configuration) | The new key `judgment.bands[]` overrides the values declared by templates; it is changed only on the Web page "Automatic rules › Thresholds" and records an Event. The old one-sided thresholds are removed with K-01 and are not converted into new values |
| V-11 | ~~Policy (configuration), CLI, API~~ | **Cancelled (2026-11-27)**, see Appendix B.6 |
| V-12 | Ledger data, capability packs, API | No migration, no structural change: whether an instance has been created is decided by `instance.created` events; the backfill is recorded through `instance.create`, operator system; packs for which the owner has created an instance get no backfill. The built-in brief and weekly review templates now read the content requirements through `instruction_path`, and the default requirements mean the same as the original prompts; user packs that override a built-in pack and use `instruction_path` must declare the string parameter `instruction`. `GET /instances` only adds `agent_ready`, `GET /packs` only adds `default_instruction`, and there is a new route `POST /instances/{id}/run` |

---

## 4. Removals or narrowing

| # | Change | Explanation | Where |
|---|---|---|---|
| R-01 | Chat endpoints no longer self-report confidence [B1, B2] | On chat endpoints the judge type only returns the answer and "whether the material is sufficient"; self-reported probabilities are not a basis for settling, and `self_reported` is rejected by the protocol | §8.4, §8.8 |
| R-02 | Delivery threshold judgment narrowed to a yes/no question [B1] | See K-18 | §7.4 |
| R-03 | The judge type only gates in report verification [D6] | The judge type only answers "does this report need the owner to verify it"; truth is not judged by a model reading the self-report, and when checking is needed, it goes to the owner. Starting a task type to check is deferred to later | §8.9, §20.5 |
| R-04 | Non-direct sessions do not accept answering on behalf based on the owner's own words [F2, Q9] | See K-15; there is no switch to open it | §14.5 |
| R-05 | Wording of "no cost management" [G6, Q10] | Changed to: no billing, no quotas, no scheduling by cost, but counts per level | §2.2 |
| R-06 | External positioning [H2, Q6] | Narrowed from "cross-harness" to "for people who already use a harness; this release supports one host, and the interfaces are designed for multiple harnesses"; the second host is the first priority after this release | §2.4, §20.5 |
| R-07 | Vendor and product names in the main document [Q14] | All changed to categories; names, versions and field verification conclusions only appear in Appendix A and Appendix D. The comparison chapter is rewritten by category | Whole document, §19 |
| R-08 | A harness entry that is not public | Adaptation content for a harness that is not publicly distributed, in the former main document and Appendix A, is removed entirely; the full hook table in Appendix A.4 goes from eight harnesses to seven | §11, Appendix A |
| R-09 | Rollout tables of the other harnesses demoted | The tables for unimplemented harnesses in the former §11.3–§11.5 move to Appendix A.6, marked as research conclusions, each with a `MEAS-H2-*` number; the main document keeps only the generic mapping and the first host | §11, Appendix A.6 |
| R-10 | Items explicitly written into the non-goals [C8, C9, D7, E8, H3, Q11] | Product boundary: automatic scheduling and working hours (including integration with time-tracking systems; the calendar view and the time-slot planning interface were moved out of the non-goals on 2026-11-20, Decision 82), multi-level project hierarchies, journals and people profiles, automatic replacement of executors, native mobile apps, two-way sync with note apps. Architectural constraints: the kernel calling executors, borrowing the host's model for judgments, lease-based scheduling of packs. Dedicated reading packs and sentinel packs are not built, as written in Decision 31 | §2.2, §21.1 |

**Migration**:

| # | Migration target | Method |
|---|---|---|
| R-01 | Capability packs, Event | Same as K-01. Self-reported confidence in v0.1 judgment Events stays as it is and is no longer read |
| R-03 | Capability packs | The verification template of the built-in `delegation` pack is rewritten as a gate question; existing v0.1 report verification conclusions are unchanged |
| R-08 | Documentation | Documentation only. If the implementation has a corresponding declaration file or adaptation code, the maintainers decide separately whether to keep it; that is outside this revision |

---

## 5. Documentation structure and corrections (not counted in the statistics)

| # | Content |
|---|---|
| S-01 | A table of "decisions adopted by this revision" (14 entries) and naming conventions added at the top of the document |
| S-02 | "No code yet" removed from the status line; `AGENTS.md` synchronized, with the v0.2.0 red lines and non-goals added |
| S-03 | Corrected the contradiction between the description of the judge type and the technology choices: the judge type has two backends; the classification endpoint only returns probabilities, and the chat endpoint returns an answer plus structured output (§8.1, §18) |
| S-04 | Corrected wrongly substituted placeholders and leftover old terms |
| S-05 | Added §2.3 seven commitments, §2.4 three run tiers, §3.12–§3.14 three scenarios, §6.16, §8.8–§8.10, §14.14, §15.5, §16.5, §16.6 |
| S-06 | §20 rewritten: the v0.1 milestone table condensed into a baseline index; scope, work groups, release gates and later work for v0.2.0 |
| S-07 | §21.1 adds Decisions 28–44 (28–41 are the 14 rulings, 42–44 are new in this revision) and updates Decisions 3, 6, 9, 10, 14, 15, 20, 24, 26, 27; §21.2 adds Risks 25–32 and updates 6, 9, 13, 15, 17, 18, and Risks 19 and 20 are rewritten in category terms; each field verification item in §21.3 has a number, who confirms it, a fallback and where it is written back |
| S-08 | Added Appendix D (adaptation targets and field verification conclusions); Appendix B adds B.5 and B.6; Appendix C adds the compatibility table in C.11 |
| S-09 | Diagrams: added the judgment layers diagram (§8) and the inbound pipeline diagram (§9.3, replacing the former cascade sketch); names in the architecture diagram changed to categories and the diagram re-exported. The domain model diagram is redrawn to include the judgment record entity and its relationships (D-04) |

---

## 6. Where this revision differs from the review conclusions

### 6.1 Overturned details

| # | What the review conclusions said | What this revision does | Rationale |
|---|---|---|---|
| 1 | Each level of judgment leaves its trail in the event payload (B2, 5.8) | A separate judgment record, not in the Event log; the Event only references the id (K-05) | The volume of judgments far exceeds the volume of state changes; writing them into the append-only log would drown the audit stream in noise and make retention-based cleanup impossible; calibration statistics are aggregated per question and are not suited to being reconstructed from the event stream |
| 2 | Reminders on matched conditions belong to "only remind the owner" and take effect by default with D1 (A6, 4.4 item 6) | The `alert` outlet is an action rule, starts in observe only, and must have field conditions (V-01) | It is triggered by outside content, so an outside sender could use it to push arbitrary content in front of the owner; follow-ups and stale items are triggered from within the ledger, so this problem does not exist for them |
| 3 | Verification gate: inside the band and above the upper bound go to verification, and when the endpoint is unavailable, to the owner (5.4) | The gate question becomes "does this report need the owner to verify it": both yes and undecided go to the owner for verification; when no endpoint is available it does not run, and the report is marked "Not verified" (R-03) | The review conclusions deferred task-type checking (D6), so in this release there is no "verification" step after the gate, and it can only go to the owner. Sending every report to the owner when endpoints are unavailable would create a burst of interruptions during an endpoint outage; marking "Not verified" matches v0.1 behavior |
| 4 | Delivery threshold: above the upper bound, "reduce interruption", with no limit on the means (5.4) | ~~Only one means is kept: defer to a separate delivery after the merge window (K-18)~~ **Cancelled (2026-11-23)**: models no longer take part in delivery, see K-18 | In the choice of three, "keep unread on the Web only" amounts to a model suppressing a decision for the owner, which goes against the monotonic direction that "model judgments can only tighten" |
| 5 | Outbound control in group 4, alongside the daily limit and mute (section 9) | Moved forward onto the critical path in W2, done together with the two endpoints | Trimming happens where each model call is assembled, which is the same code as the two endpoints; doing it in two passes means changing the call path twice, and once the endpoints are connected there should be no window of "uncontrolled outbound" |
| 6 | Events with "judgment undecided" re-enter rejudging after the judgment configuration changes (5.7 item 2) | The new cascade no longer produces the not-judged reason "undecided" (when every level is undecided, it stays as a proposal); in old data it is treated once as `model_unavailable` and rejudged, without recording the configuration version at judgment time (K-08) | The approach in the review conclusions would require remembering the endpoint configuration for each undecided event to tell "whether it changed"; since low confidence is no longer dropped, such events will no longer be produced, and adding a field for existing data is not worth it |
| 7 | Names of adaptation targets stay only in their own adaptation directories and descriptions (Q14) | A separate Appendix D collects the names of source tools, channels and endpoints and their field verification conclusions | With names removed from the main document, field verification conclusions need a place within the documents; otherwise "written back" in §21.3 would have nowhere to go |

### 6.2 What the review conclusions did not cover and this revision settles

| # | Question | What this revision does | Rationale |
|---|---|---|---|
| 8 | Capability pack fields changed; is a format version number needed | None; the loader recognizes packs by their fields, and packs with removed fields are rejected as a whole (K-01) | There are very few user packs; rejecting with a hint is simpler than parsing two formats, and there will be no "half new, half old" packs |
| 9 | What if the session kind is unknown or the host does not report it | Answering on behalf based on the owner's own words is always rejected, with no compatibility period (K-15) | This is a safety barrier, and a compatibility period would mean it is open by default. The cost is that plugins must be upgraded together with the kernel, which is written into the migration notes |
| 10 | Who submits spot-check conclusions | Submitted only on the Web; the CLI and agents holding delegation credentials are read-only | Spot-check conclusions change calibration data and turn events into proposals; they are the owner's judgment |
| 11 | How to write the uncertainty band for a judgment that needs a threshold in only one direction | When a template writes only one end, both ends take the same value, i.e. a single threshold with no middle band (V-08) | Pre-screening, strict pre-screening and deferral all need only one direction; forcing a pair would make people fill in a number with no basis |
| 12 | Can a pack declare reminder rules as not in effect | Effective out of the box is the default; pack authors can still write `off` or `observe` (V-01) | Leaves third-party packs and cautious users a way to turn it off without changing the kernel |
| 13 | After product names are removed from the comparison chapter, what happens to the two risks tied to specific products | Risks 19 and 20 are kept, rewritten in category terms | The risks themselves (authentication friction on the provider side, commercial products covering the same scenarios) still hold |

---

## 7. Known gaps

1. **All values related to judgment quality are starting points.** The starting values of the uncertainty band, the daily limit and the daily release count are corrected within this release by the field verification items in §21.3, and the conclusions are written back to the documents.

The other two items originally listed (events ignored by the old cascade during v0.1 being outside the rejudge scope, and the domain model diagram not having been redrawn) were handled at design confirmation; see D-01 and D-04 in section 9.

---

## 8. Where the "required for the first release" capabilities land

| Capability | Entries | Capability | Entries | Capability | Entries |
|---|---|---|---|---|---|
| A2 | K-07, N-01 | C2 | N-03 | F2 | K-15, R-04 |
| A3 | K-10, K-11, N-02 | C3 | K-13, N-04 | F3 | V-03 |
| A4 | N-03 | C4 | K-13, K-14, N-05 | F4 | K-12, N-19, V-04, V-05 |
| A5 | K-17 | D1 | V-01 | G1 | N-23 |
| A6 | K-07, K-09, N-07 | D2 | K-16, V-06 | G2 | N-21 |
| A7 | K-07, N-06 | D3 | N-15 | G3 | N-22 |
| B1 | K-01, K-02, V-02, R-01 | D4 | N-16 | G4 | N-23 |
| B2 | K-01, K-03, K-04, K-05, N-13, V-08 | D5 | K-19 | G5 | N-24 |
| B3 | K-06, K-12, V-07 | E2 | K-20, N-18 | G6 | K-05, N-11, R-05 |
| B4 | K-06 | E3 | K-13, N-10 | H1 | N-24 |
| B5 | K-13, N-08, N-09 | E4 | N-17 | | |
| B6 | K-05, N-11, N-12 | | | | |

The items the review conclusions classify as "later releases" (A8, A9, B7, B8, C5–C7, D6, E5–E7, F5, F6, H2) are in §20.5; the "not doing" items (C8, C9, D7, E8, H3) are in §2.2.

---

## 9. Decisions at design confirmation

At design confirmation, the owner answered the four questions the revision had left open. The table below gives each conclusion and where it lands; section numbers refer to the revised documents.

| # | Question | Conclusion | Where |
|---|---|---|---|
| D-01 | Should events that the old cascade ignored with low confidence during v0.1 be recovered | **Yes.** A new owner operation, "put events ignored by the old cascade back into the backlog" (N-25), belongs to W4. Scope: within a given time range (by time written to disk, required) and optional sources, events whose disposition is `ignored`, whose latest disposition was written by the kernel from the old cascade's judgment, and that have no judgment record; v0.1's self-reported confidence is not a filter condition, everything in scope is put back, and the volume is controlled by the preview and the daily limit. Preview (read-only) first, then execute; on execution each event moves to `unjudged` with reason `restored`, each recording one `inbound.disposed`; idempotent. Events put back are rejudged by the new cascade only through the four backlog-release steps; they do not take part in automatic rejudging, do not move to `expired`, and do not bypass the pre-screen. Authorization: only the owner can start it; under the existing rules it is tier 2: the Web, or a delegate with the owner's own words attached; grants are not accepted, and run credentials and unattended paths cannot use it. The reason it is not Web-only: it is of the same kind as backlog release, it only lets events re-enter judgment, the proposals it produces still have to be accepted by the owner, events put back can be ignored again, it does not belong to the web_only categories, and it does not change the policy, the uncertainty band or the outbound scope | Main document §4.1, §6.10, §9.3, §14.3, §16.5, §17.1, §17.2, §20.3 (W4), §20.4 (gate 2, checklist L6), §21.1 Decisions 43, 45; Appendix B.1, B.2, B.6 |
| D-02 | Should existing deployments follow trunk upgrades before the release | **Yes.** Ledger schema version 3 is frozen once the first real ledger has been upgraded to it; after that (including before the release), structural changes start new migrations with increasing version numbers, and migrations already applied by real ledgers are not modified or merged. The release artifact's `schema.ledger` takes the latest version on trunk at release time; the upgrade rehearsal covers the whole migration chain from version 2 and every frozen version | Main document §16.5, §20.4 (gate 2), §21.1 Decision 46; Appendix B.5 |
| D-03 | Are the prerequisites for the two real-scenario acceptances in place | **Real-scenario acceptance is not part of development orchestration.** Development orchestration uses only test-double acceptance (a classification endpoint test double, a chat endpoint test double that re-answers the same question, a synthetic ledger fixture with a backlog, and so on); acceptance items and field verification items that depend on real model endpoints, a real host, real channel accounts, test mailboxes, calendars and repositories, or that need the owner present, are all moved out of development orchestration; instead, after development is complete, the owner upgrades their own deployment to the trunk version and verifies in the real environment following the "local verification checklist after upgrade" (L1–L12). End-to-end verification with real endpoints and a real host remains a release prerequisite. The release gates are rearranged into five: 1 acceptance per group, 2 upgrade and rollback rehearsal (synthetic fixtures), 3 field verification items have conclusions (development acceptance part), 4 defects cleared, all development acceptance; 5 local upgrade verification. Former gates 3, 4 and 5 merge into checklist L7–L11; the part of former gate 2 that needs a real ledger merges into L1–L5; former gate 6 is split into new gates 3 and 5; former gate 7 becomes new gate 4. Item 7 of the decision table changes to "end-to-end verification with real endpoints and a real host remains a release prerequisite, but it is carried out by the owner after a local upgrade and is not automated in development orchestration" | Item 7 of the decision table at the top of the main document, §1.4, §3.11, §18, §20.3, §20.4, §21.1 Decision 34, §21.2 Risks 29, 30, §21.3; Appendix A.5, Appendix D |
| D-04 | Does the domain model diagram need to be redrawn | **Yes, redraw it.** The diagram adds the judgment record entity (in the run queue, grouped with Run) and its relationships: item 1 : N, source event 1 : N (pre-screen, shadow scoring, spot check), and Event payloads reference its id (dashed line; the judgment record itself does not enter the Event log); the box notes that it is written by the outcall invoker and retained for 180 days by default. The description cards are synchronized: the run queue includes judgment records, and the items set only on the Web include endpoints, uncertainty bands, spot-check conclusions and outbound scopes | `docs/diagrams/domain-model.html` and `.png` (§6.1) |

---

## 10. Workbench capability iteration

An iteration added before the v0.2.0 release, filling in the general capabilities that were missing when "using APA as the only workbench". The 19 decisions adopted are in the second decision table at the top of the main document (items 15–33) and in §21.1 Decisions 58–76; the work groups are W16–W24 in §20.3; real-scenario acceptance is L14–L24 in §20.4. This section lists the changes one by one, and every change that touches the ledger, event payloads, configuration, the API or the CLI states its migration.

| Capability | Content | Work group |
|---|---|---|
| Source originals kept in full | The ledger stores the complete original; derived content is kept apart from the original; trimming happens only when calling a model; viewable on the Web; storage statistics, retention periods and permanent deletion | W17 |
| Import with original timestamps | ~~`import.apply`, idempotency, a dedicated grant, Web upload~~ (Cancelled, 2026-11-20, main document Decision 83); import markers (old data read-only), queries by `origin` | W18 |
| Link materials and note vaults | Link materials, note vault registration and how they open, automatic registration of report links, a prefilled new-item page | W19 |
| Extended brief material | Calendar events, new proposals, pending decisions, due and waiting items, the day's activity; a window per instance; with source originals | W20 |
| Aligned extraction and drafting, ~~immediate reminders for urgent proposals~~ | The same set of fields, the same list, the same merge path; `prescreen: none`; ~~`notify_urgent`~~ (**Cancelled (2026-11-26)** before release) | W21 |
| CLI fields completed, handling in chat | `--deadline`, `--origin`, `--ext`; three answer-on-behalf tools; recognizing one-to-one chat interfaces | W22 |
| Reminders without a due date | Configured per list; `reminder.open` | W23 |

### 10.1 Ledger structure (all in a single migration, schema version 7 → 8)

- **WB-01 Original table.** A new source original table; each row is one part of an event (`body`, `original`, `headers`, `attachments`, `messages`), with media type, byte count, content hash and content. §6.10.
  **Migration**: additive table only. Existing source events are not moved: their body stays in the original column of the event table, and reads look at the original table first and fall back to the original column.
- **WB-02 Two columns added to the source event table.** Total byte count of the original, and completeness (`full`, `partial`, `legacy`, `purged`). §6.10.
  **Migration**: additive columns only; the completeness column defaults to `legacy`, so existing rows are all "written to disk before the upgrade" without being rewritten, and newly written rows set the value explicitly. The original byte count of existing events is left empty, and the storage page computes it on the fly from the length of the original column.
- **WB-03 Two columns added to the Event table.** Import batch, actual write time. §6.7.
  **Migration**: additive columns only; empty for existing events, which means ordinary events; payloads of existing Events are not changed.
- **WB-04 Import information and an `origin` index added to the item table.** One column records the import batch and write time; an expression index on `origin.source`, `origin.ref`. §6.3, §7.1.
  **Migration**: additive column and index only; import information of existing items is empty. The index is built on existing data and is not required to be unique.
- **WB-05 Two tables: import batches and import mappings.** Batch: source name, operator, grant, count, time. Mapping: (source name, record type, external id) to ledger object id, unique. §7.1.
  **Migration**: additive tables only.
- **WB-06 Two columns added to the material table: form and location.** Form `hosted`, `owned`, `link`; location only has a value for link materials, and (project, location) is unique among link materials. §6.6, §12.8.
  **Migration**: additive columns only; the form column of existing materials is empty and is inferred on read by the original rule (those with a repository location are hosted, the rest are owned); existing rows are not rewritten.
- **WB-07 A column for original retention days added to source registrations.** §6.15.
  **Migration**: additive column only; empty for existing sources, which means no cleanup.
- **WB-08 Schema version number.** `schema.ledger` in Appendix B.5 goes from 7 to 8.
  **Migration**: a snapshot is taken automatically at the upgrade; after the migration, old binaries refuse to open the ledger, rollback is only possible with the pre-upgrade snapshot, and source events, imported content and link materials written after the upgrade are not in the snapshot (§16.5). Schema version 8 is frozen once it has been applied to a real ledger for the first time; later structural changes start 9. The upgrade rehearsal fixtures are in §20.4 gate 2.

Not needing a structural migration: note vault registration and the generate endpoint's material budget are in the policy; the `import` section of import grants is in the grant content; the urgency judgment is in the item's proposal information; the brief's material window is in the brief item's `spec`; multiple report links are in the evidence; the trimmed amount of judgment records is in the per-level results. These are all new keys in existing JSON fields; old data lacks these keys and reads as "absent".

### 10.2 Event payloads and event types

- **WB-09 The envelope gains `imported`, `recorded_at`.** They appear only on imported events. §6.7, Appendix B.4.
  **Migration**: additive fields only. The subscription stream excludes imported events, so subscribers need no change; callers reading `GET /audit/events` will see two new optional fields.
- **WB-10 New outward event type `import.completed`.** One per import request, with a payload containing `source`, `created`, `existing`, `invalid`; when one batch is submitted in several requests, each request records one. Appendix B.4.
  **Migration**: event types are additive only; a type that is not handled should be skipped and the cursor advanced, the same convention as before.
- **WB-11 The inbound disposition payload gains `material`.** The number of material characters sent in this call, the character count before trimming, and the trimming method. §8.4.
  **Migration**: additive field only; dispositions already on disk lack it, and the processing trail does not show the trimmed amount for old data.
- **WB-12 Report evidence gains `links[]`.** `link` is still the first one. §7.5.
  **Migration**: additive field only.
- **WB-13 Payloads of progress and phase changes gain an optional `precision`.** It appears only on writes from imports. §7.1.
  **Migration**: additive field only.
- **WB-14 New internal audit events.** Clearing originals by retention period (by source, by round), fetching attachments, registering link materials; observation records of urgent reminders reuse `rule.observed`. None of them enter the outward event type table.
  **Migration**: none.

### 10.3 Configuration, policy and authorization

- **WB-15 The run configuration gains `max_source_event_mb` (default 16).** The upper limit on the original of a single source event; an event over it is rejected as a whole. §16.2.
  **Migration**: old configuration files need no change. The only events accepted before the upgrade but rejected after it are single events over 16 MiB; until now every built-in source truncated the body to under 16 KiB, so they will not hit it.
- **WB-16 The run configuration gains `max_webhook_body_mb` (default 1).** It was previously hard-coded at 1 MiB. §9.5.
  **Migration**: the default equals the previous value; behavior is unchanged.
- **WB-17 The policy gains `note_vaults`.** Note vault registration. §6.13, §12.8.
  **Migration**: stored policy versions lack this key, read as nothing registered, and are not rewritten.
- **WB-18 The generate endpoint gains `max_material_chars` (default 24000).** §8.4.
  **Migration**: stored policy versions lack this key and read it as the default. **Behavior change**: previously the generate endpoint's material had no budget; after the upgrade, material over 24000 characters is trimmed and the trimming is recorded. Until now sources truncated the body to under 16 KiB, so the actual input volume for existing sources is barely affected; the change comes mainly from longer originals.
- **WB-19 Grants: `item.progress` can be granted; ~~a new dedicated import grant~~ (Cancelled, 2026-11-20, main document Decision 83).** §6.13, §14.5.
  **Migration**: the content of issued grants cannot change, so no permissions are added; for an Agent to record progress or import on a grant, the owner signs a new one on the Web. The documentation already listed `item.progress` as grantable, but the implementation did not allow it; this aligns them.
- ~~**WB-20 Tier 2 gains a "grant only" check.** Only `import.apply`.~~ (Cancelled, 2026-11-20, main document Decision 83). §14.5.
  **Migration**: a new command, with no existing calls.
- **WB-21 Source registrations gain `content_retention_days`.** Set only on the Web. §6.15.
  **Migration**: see WB-07.
- **WB-22 The integration declaration of source programs gains an optional `content` section.** Currently only `attachments: fetch`. Appendix D.8.
  **Migration**: optional; when not written, fetching is not supported.
- **WB-23 The environment variable `APA_DIRECT_PLATFORMS` of the first harness plugin.** The owner declares which entry points are theirs alone. Appendix A.5.
  **Migration**: optional; when not set, the check is the same as before, only adding the entry points in the built-in list. The plugin is upgraded together with the kernel.

### 10.4 HTTP API

- **WB-24 New routes.** ~~`POST /import`, `GET /imports`~~ (Cancelled, 2026-11-20, main document Decision 83), `GET /source-events/{id}`, `POST /source-events/{id}/attachments/{n}/fetch`, `GET /storage`, `GET /note-vaults`, `GET/PUT /settings/note-vaults`, `PUT /settings/sources/{id}/content-retention`. Appendix B.2.
  **Migration**: additive only.
- **WB-25 Source event lists no longer carry the full body.** The `detail` of `GET /sources/{id}/events` and `GET /items/{id}/messages` becomes a preview of at most 2000 characters, with a separate `content` list. Appendix B.6.
  **Migration**: **callers must change**: scripts and plugins that read the full text from the list switch to `GET /source-events/{id}`. Events written to disk before the upgrade return their original content as usual in single reads.
- **WB-26 Token reads of source originals are bound by the outbound scope.** Appendix B.6, §14.14.
  **Migration**: tightened, with no compatibility period. For sources whose full text an Agent needs to read, the owner sets that source's scope for external endpoints to the full text. Attached messages and the content of accepted items are unaffected.
- **WB-27 New parameters and fields on existing routes.** `origin_source`, `origin_ref` on `GET /items`; `link` on `POST /materials`; `PATCH /materials/{id}` changes the title, kind and tags of link materials; the material's `form`, `link`, `open_url`; the item's `imported`, `proposal.urgent`; `link` of `POST /items/{id}/report` can be an array; `POST /settings/purge` can delete source events; the `import` section of `POST /settings/grants`; `generate_endpoint.max_material_chars` of `/settings/model-endpoints`; the `imported` filter of `GET /audit/events`. Appendix B.2.
  **Migration**: additive only; without the new parameters, behavior is as before.
- **WB-28 New error reasons.** For exit code 23: `grant_required`, `import_source_mismatch`, `import_limit_exceeded` (read-only historical values after imports were cancelled, no longer produced); `event_too_large` for rejected events. Appendix B.3.
  **Migration**: no new exit codes; callers that switch exhaustively over `code` must accept the new values.

### 10.5 CLI

- **WB-29 New commands.** ~~`apa import`~~ (Cancelled, 2026-11-20, main document Decision 83), `apa source event`. Appendix B.1.
  **Migration**: additive only.
- **WB-30 New flags on existing commands.** `--deadline`, `--origin`, `--ext` on `apa item add`, `apa item update`, `apa propose`; `--origin-source`, `--origin-ref` on `apa item list`; `apa material add --link --title`; `--link` of `apa report` can be repeated; `apa proposals apply --file -`. Appendix B.1.
  **Migration**: additive only; without the new flags, behavior is as before.

### 10.6 Capability packs and source programs

- **WB-31 (superseded before release, 2026-11-26: `notify_urgent` and `prescreen` are removed and packs declaring them are rejected; change such rules to `then: process`) Source rules gain `notify_urgent`; `prescreen` gains the reserved word `none`.** Appendix C.5, C.11.
  **Migration**: prompt templates named `none` in user packs are rejected at load time; renaming them is enough. Rules that declare `notify_urgent` are action rules and start in `observe`.
- **WB-32 Output fields of drafting and extraction.** Each extracted candidate uses the same set of fields as drafting, plus `refs`; both gain `urgent`. Appendix C.7. (Urgent reminders were cancelled before release, 2026-11-26.)
  **Migration**: old output with only title, category and summary is still accepted. User packs that override `inbound-triage` keep working unchanged, only without the recommendations and urgent reminders the new fields bring.
- **WB-33 The brief pack.** Instance parameter `schedule_days`; `result_fields` no longer requires `project` in every section; the default content requirements are updated; the material file gains five sections and a source original file. Appendix C.13, §7.3.
  **Migration**: parameters of existing instances are unchanged. Instances without `instruction` follow the new default content requirements; those that have it are unchanged. Existing briefs remain readable as they are; custom views that group by `project` must handle sections without `project`.
- **WB-34 Built-in rule `reminder-open`.** Appendix C.14, D.2.
  **Migration**: `reminder.open` events only exist when the source has `undated_lists` configured; user packs that override `inbound-triage` must add this rule themselves, otherwise such events go to the pre-screen as matching no rule.
- **WB-35 Original fields and `fetch` mode in the execution contract.** `original`, `headers`, `attachments`, `content`; the semantics of `detail` are tightened to the full body. §9.2.
  **Migration**: all optional; existing source programs need no changes.
- **WB-36 Truncation removed from the built-in source programs.** How each one fetches, and the parts that still cannot be fetched, are in Appendix D.8.
  **Migration**: events already on disk are not rewritten or backfilled. The event id algorithm is unchanged, so old mail fetched again after the upgrade is still deduplicated and is not recorded twice because its body is longer; for the same reason, refetching does not complete old events. The event ids of reminders include a digest of the notes and are unaffected.
- **WB-37 `undated_lists` for the reminders source.** Appendix D.2.
  **Migration**: empty by default; behavior is unchanged.

### 10.7 Behavior changes

- **WB-38 The body of a proposed item no longer copies the whole source original.** For more than 4000 characters, only the first 4000 characters are written, with a pointer back to the source event. §9.3.
  **Migration**: existing items are unchanged.
- **WB-39 Extracted candidates go through the merge path.** They may be merged into an existing proposal from the last 7 days. §9.3.
  **Migration**: no data migration; when the same matter is extracted once from each of two message segments, after the upgrade it is one proposal instead of two.
- **WB-40 Start point for stale items and follow-ups.** Imported items count from the time of import. §7.1, §7.3.
  **Migration**: affects imported items only.
- **WB-41 Events produced by webhook mappings carry the original request body.** §9.5.
  **Migration**: takes effect only for requests received after the upgrade; events already on disk are not backfilled.

### 10.8 Corrections (not counted in the entries above)

- Appendix B.1 listed `item.progress`, `delegate.dispatch`, `delegate.dispatch_update` in the "grantable" column, but the implementation's set of grantable actions did not include them. The documentation is authoritative; W22 aligns the implementation.
- A comment in one built-in source program said the kernel keeps only 64 KiB of output; the actual limit is `max_source_output_mb`. W17 corrects it while changing the source program.
- The checklist title in the user document `docs/user/upgrade.md` said L1–L12 while the body already reached L13; it is now L1–L24.

### 10.9 Where this differs from the requirements analysis

The requirements for this iteration come from an analysis of moving an existing workbench into APA. The following points were not adopted as written; the reasons are given:

| # | What the requirements said | What this design does | Rationale |
|---|---|---|---|
| 1 | Events with an import marker "are stopped in one place and not distributed to any subscriber" | The event log offers two ways of reading, full and "live", and each subscriber switches to the latter | The kernel has no single distribution point; subscribers each hold a cursor and read the log; the "one place" that can be achieved is the read function, not a dispatcher |
| 2 | The grant's scope states the source name and a count limit | Grants get a dedicated `import` section, and an import grant may contain only this one action and must have an expiry | The existing scopes are only project, category, item and "all", which cannot express a count; sharing a grant with other actions would give a long-term grant bulk write power |
| 3 | Projects are idempotent by name | First by the (source name, external id) mapping; only without a mapping bind to an existing project by name | By name alone, if a project is renamed after import, a replay creates another one |
| 4 | Note vault roots register a directory on the APA host, and when a file is missing the Web shows "File not found" | Only the vault name and how it opens are registered, not a directory, and whether a file exists is not checked | Checking existence and read-only previews both require the kernel to read local directories; previews are not in this release (Decision 68), and opening that path just for a "File not found" hint is not worth it |
| 5 | On import, document links in item bodies are registered as link materials | Imports carry no materials; register them with ordinary commands after import | Lets the import and link material groups proceed in parallel, and keeps the imported record types at two |
| 6 | (Cancelled before release, 2026-11-26) The output of extraction and drafting adds an urgency judgment, and once a rule declares it, matching proposals produce reminders | Stated as "once the rule is enabled, all of them are reminded, and the model only removes those that can wait"; those without a judgment are not reminded | Consistent with invariant 12: model judgments can only reduce interruption. The effect is the same, but the safe default is therefore "no reminder" |
| 7 | Pre-screening and extraction carry an "open item candidate list" | One list of at most 100 entries, sorted by relevance, shared by the three steps | The list must be bounded; drafting's original "at most 8" is too few for messages aggregated per session |
| 8 | The retention period for source originals is dropped | No cleanup by default, but "optional retention days per source" and permanent deletion are kept | Once everything is kept, the owner needs a way to delete a category or a single entry completely; the default is still no cleanup |

### 10.10 One point left for plan confirmation

**Closed (2026-11-26): urgent reminders were cancelled before release, so this point no longer needs confirmation.** Original text: **How immediate reminders for urgent proposals relate to invariant 12.** Invariant 12 says interruption-type judgments can only reduce interruption. This design states urgent reminders as "the rule the owner enabled decides the reminder, and the model only removes those that can wait" (Decision 73), so the wording of the invariant is unchanged. If this is still seen as "model output causing an interruption", the alternative is to change invariant 12 and write an explicit exception for "urgent reminders enabled rule by rule by the owner, bound by the daily limit and mute"; the implementation is the same under both approaches, and the only difference is how the invariant is worded. This design adopts the former.
