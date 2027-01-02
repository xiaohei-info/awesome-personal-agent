# Changelog

All notable changes to APA are recorded here. Detailed, user-facing notes for each change are in [docs/user/changelog.md](docs/user/changelog.md); the design behind them is in [docs/solution-design.md](docs/solution-design.md) §20.

## 0.4.12

Compared with 0.4.11:

### Fixes

- **Blockers the owner waives now really release the gate, so final acceptance no longer loops with increment planning (`kernel/proactive/flow`, `docs`) (#783, Decision 167)**:
  - What holds a flow (open blockers and failed obligations) is keyed and recorded; an `owner.accept.result` question states per option which keys it waives (`decision.waives[]`), and `flow.report` rejects the question if a blocker is in the way and none are listed. Such a question is always asked, regardless of autonomy settings.
  - The answer is recorded as a waiver pointing at the `decision.resolved` event; `findings_clear` and `obligations_met` pass exactly the listed keys. When everything held is waived and the plan is unchanged, the flow advances from the blocked step (for example `final_accept` to `merge`) without re-verifying.
  - A second return of the same step on the same plan version hands the flow back to the owner (`flow_idle`, `reason: unchanged`) with a `waive` option.

### Upgrade notes

- The same plan being returned a second time now asks the owner, where it used to wait for the rework limit.
- Flows already running get the new behaviour after the upgrade. Hosts running `apa flow validate-turn` should upgrade `apa` too.
- No ledger schema change.

## 0.4.11

Compared with 0.4.10:

### Changes

- **Propagate project norms across all flow stages and block over-engineering / over-decomposition in reviews (`kernel/proactive/flow`, `packs`, `docs`) (#781, Decision 166)**:
  - Every flow turn brief in a project now carries a one-line hard constraint pointing at the project guideline (local turns cite `apa material show <id> --full` and revision; cross-host turns point to the attached Project guideline section) plus the target repository's `AGENTS.md` (pointer only, without copying full text; falls back to `AGENTS.md` when no project guideline is registered).
  - Added the `dimension:norms` obligation to `design_review`, both playbooks' `plan_review`, `unit-delivery.review`, and `change-delivery.review` (`packs/flow/pack.yaml` and English variant), and refined `runtime:entrypoints` to require every entrypoint to be owned and wired without forcing a separate assembly unit.
  - Updated bilingual flow prompts (`step-turn`, `step-turn-remote`, `design`, `design-review`, `acceptance`, `decompose`, `plan`, `plan-review`, `implement`, `review`) to enforce project norms and guard against over-engineering, empty assembly units, and heavy test scaffolding.

### Upgrade notes

- `change-delivery` `review` turns now enforce `obligations_met` (an `advance` verdict without answering `dimension:norms` triggers rework).
- Running flows keep their pinned playbook and do not gain new obligations mid-flight; updated prompts apply from the next turn onward.
- No ledger schema change.

## 0.4.10

Compared with 0.4.9:

### Changes

- **Live role executor, model, and thinking overrides & per-complexity tiering for flows (`kernel/executors`, `kernel/proactive/flow`, `api/flows`, `cli/flows`, `packs`, `web`) (#779, Decision 165)**:
  - `spec.flow` now supports `role_override` (per-role `model` and `thinking`) alongside `role_executor`, mapped generically through each executor's declared overridable parameters without provider-specific hardcoding.
  - Added `apa flow roles <flow> --role/--model/--thinking <role>=<value>` and `POST /flows/{id}/roles` to adjust role executors, models, and thinking levels while a flow is running. Updates apply atomically to the parent flow and all unfinished units from the next turn onward without interrupting in-flight turns (failover/retry also picks up the updated executor), emit a `flow.updated` event, and validate separation-of-duties (`distinct_from`), allowed executors, and executor capability declarations before writing.
  - Delivery plan units can now carry a `complexity` tier (`light`, `standard`, `heavy`), editable via `apa flow amend --complexity <unit>=<tier>`. Role settings support `<role>@<complexity>` keys (e.g. `--thinking implementer@light=medium`) with fallback to the base role setting.
  - `apa flow show` and the Web flow detail and plan views now display per-role executor/model/thinking overrides and unit complexity tiers.

### Upgrade notes

- **Remote hosts running `apa flow validate-turn` should also upgrade `apa`** so they accept the new unit `complexity` field in plan reports.
- No ledger schema change.

## 0.4.9

Compared with 0.4.8:

### Changes

- **Per-repository base branch for multi-repo and unreachable-remote flows (`kernel/projects`, `kernel/proactive/flow`, `api/projects`, `api/flows`, `cli/projects`, `cli/flows`, `plugins/paseo`, `plugins/apa-verify`, `web`) (#778, Decision 164)**: project repositories can now declare a default base branch (`repos[].base`, updated via `apa project repos update` or Web project settings), and flows resolve each repo's base branch automatically with optional per-repo override (`--base <repo>=<branch>`; single-repo projects keep `--base <branch>`). Turn inputs (`flow_base` / v3 `flow_bases`), briefs, and validation contexts resolve per repo, and the integration branch is emitted only after the first unit in that repo lands. When the APA host cannot reach an intranet/remote repository, flow start no longer blocks up front and defers the branch check to the executor preparing the worktree; `paseo-apa` and `apa-verify` now fail fast when the requested base branch is missing instead of silently falling back to the default branch.

### Fixes

- **Structured output schemas narrowed to the strict-mode subset (`kernel/jsonschema`, `kernel/proactive/flow`, `kernel/background`, `kernel/agents/task`, `packs`) (#776)**: the three outbound report schemas (flow turns, delegated tasks, cross-host tasks) now close every object, list every property in `required`, represent inapplicable fields as `null`, and omit schema constraints not universally accepted in strict mode (still enforced by the kernel). A unit's `contract` is inlined when the playbook declares a strict-compatible schema, and otherwise carried as JSON text and decoded back by the kernel. Omitted fields and object-form `contract`/`spec` inputs remain accepted for compatibility.
- **Surface real failure reasons in `paseo-apa` (`plugins/paseo/paseo-apa`) (#776)**: `paseo-apa` now reads the error returned by `paseo wait --json` before falling back to timeline `error` items, condenses JSON errors into a single line, and reports a known failure instead of retrying as an unreachable daemon when the first turn fails before a timeline exists.

### Upgrade notes

- **Upgrade `paseo-apa` and `apa-verify` together with the main program.** Both are installed separately from `apa` and enforce the new per-repo base branch checks (`turn-input.json` v3 `flow_bases`, fail-fast on missing base branch).
- **Remote hosts running `apa flow validate-turn` should also upgrade `apa`** so they accept JSON-text `contract` values.
- No ledger schema change.

## 0.4.8

Compared with 0.4.7:

### Changes

- **A playbook flow starts only with an executor configured for every role (`kernel/proactive/flow`) (#773, Decision 163, breaking)**: `apa flow start --playbook`, `POST /flows` and rules that start a flow are refused (exit code 6) while a role of the playbook, or of a playbook it runs as unit or subflow, has no executor mapped by `--role`, the project or the global settings, or none that can run. One error names every such role. Unmapped roles no longer fall back silently to the everyday or main executor. A mapping removed later hands the flow back (`role_unbound`).
- **Acceptance evidence is bound to a commit (`packs/flow`, `plugins/apa-verify`) (#774)**: the verification, acceptance and review briefs ask for each check as `<check>=pass@<commit>`. Besides the `verify` step, `apa-verify merge` now compares the branch head with the commit named by the `accept` and `final_accept` steps and, when the turn has a single repository, with the review's `reviewed_commit`; a branch that changed afterwards is stopped with `head_moved`. A result that names no commit is not compared, as before.
- **The verifier is never the implementer (`packs/flow`) (#774)**: in `unit-delivery` the `verifier` role is `distinct_from` the implementer; with no other executor the flow is handed back to the owner (`separation_unavailable`).
- **Project-level verification guide (`packs/flow`) (#774)**: a project material of the new kind `verify_guide` tells the verification and acceptance turns how the project is verified. It is optional.
- **Notify session of a project (`kernel/attention`, `kernel/projects`, `api/projects`, `cli/projects`, `web`, `plugins/alma`) (#770, Decision 162)**: a project can name the conversation that receives its wake notices, in the project settings on the Web, with `apa project notify-session <id> --set <session>|--clear`, or with `PUT /projects/{id}/notify-session`. Without it, notices go where they went before. The Alma plugin warns when that conversation no longer exists.

### Upgrade notes

- **Map every playbook role before starting new flows**, in the project's or the global role settings, or with `--role` for one flow. Rules that start flows cannot pass `--role`; until their roles are mapped, a source event of such a rule stays pending. Projects that deliver through the release train also map `deployer` and `verifier` of the release playbook.
- **Map `verifier` to an executor other than the implementer's.**
- **Upgrade `apa-verify` together with the main program.** It is built and installed apart from `apa`; an older one ignores the new commit comparisons.
- Flows already running keep their pinned playbook and the former executor fallback to their end; the new briefs and the new `apa-verify` apply from their next turn on.
- **Rollback**: an older binary falls back to the default executors again and leaves `verify_guide` materials unread. It ignores a project's notify session and drops it the next time it saves that project.
- No ledger structure change and no migration.

### Verification

- Real-machine acceptance of flow playbooks (gate G7, [docs/solution-design.md](docs/solution-design.md) §20.4) has not been run for this release: the flow changes have been covered by automated tests only, not by a run with real executors.

## 0.4.7

Compared with 0.4.6:

### Changes

- **Base branch of a flow, `apa flow start --base <branch>` (`kernel/proactive/flow`, `api/flows`, `cli/flows`, `packs/flow`, `plugins/apa-verify`, `plugins/paseo`) (#768)**: a flow can run on a branch other than the repository's default one (`base` in `POST /flows`, kept as `spec.flow.base`). Work starts from it, the integration branch `apa/<flow>-integration` is created from it, and the final merge goes into it, never into the default branch; the scope and CI checks and the flow prompts follow it. The project must have exactly one repository; a branch that does not exist on the remote, or a remote that cannot be read, refuses the start (exit code 6). Such a flow does not board the release train. Without `--base` flows behave as before.

### Upgrade notes

- **Flows with a base branch need `apa-verify` upgraded together with the main program.** It is built and installed apart from `apa`. An older `apa-verify` refuses the turns of such a flow (`turn-input.json` `v: 2`, exit code 2) and merges nothing, so the step fails. Flows without a base branch are not affected.
- **Rollback**: end flows that have a base branch before going back to an older version; an older binary would merge them into the default branch.
- No ledger structure change and no migration.

### Verification

- Real-machine acceptance of flow playbooks (gate G7, [docs/solution-design.md](docs/solution-design.md) §20.4) has not been run for this release: a flow with `--base` has been covered by automated tests only, not by a run with real executors.

## 0.4.6

Compared with 0.4.5:

### Changes

- **Entrypoint-derived obligations and placeholder-debt gate `stubs_clear` (`kernel/proactive/flow`, `kernel/packs`, `packs/flow`)**: findings can be marked as stubs and flow state tracks the latest report of each placeholder debt; the `stubs_clear` gate sums the flow and its finished units and returns an incremental turn while any stub is open (fix units cite `stub:<id>` in `fix_of` without owner confirmation, also via `flow.amend`). `flow.report` validates stub finding shape and caps them at 32 per flow. Acceptance/design docs and reports accept optional `entrypoints`; plan review and final acceptance derive `entrypoint:<id>` obligations plus static `runtime:entrypoints` and `runtime:stubs` obligations; final acceptance and merge pass `stubs_clear`, and `change-delivery`, `design-plan`, `doc-plan` and `plan-units` require it so `done` cannot bypass the gate. Reviewers and final acceptance record unregistered placeholders as ordinary evidenced open blockers; only implementers register stubs. Flows already running keep their pinned playbook graph.
- **Two standard clauses in the rendered project norms (`kernel/agentsmd`)**: no unwired placeholders, and a real end-to-end assembly smoke command must be provided.
- **Cross-host test fixture race fix (`kernel/proactive/flow`)**: the start gate of the cross-host tests now uses the scheduler quota, so a turn handed to another executor inside the pool is no longer finished early.

## 0.4.5

Compared with 0.4.4:

### Changes

- **Narrowed `person_only` boundary to five irreversible red lines (`kernel/domain`, `kernel/decisions`, `kernel/proactive/flow`, `web`, `docs`)**: `Ask.PersonOnly()` now locks only `spend`, `delete_data`, `send_as_owner`, `merge_external`, and `flow_violation` to the owner in person (exit 20); all other decision classes (including `owner.scope`, `owner.tradeoff`, `owner.accept.*`, `owner.close`, and non-red-line effects) and operational Flow hand-backs (`flow_run_failed`, `flow_step_failed`, `flow_wait_timeout`, `flow_no_report`, `flow_budget_exhausted`, `flow_idle`, `flow_not_converging`, `flow_plan_change`) are now governed by the Agent's "Decide for me" (`GroupDecide`) permission card (exit 23 when closed, recorded as `resolved_via: agent` and revertible when open).
- **Flow operational controls via permission card (`kernel/proactive/flow`)**: `flow.resume` and `flow.budget` moved from `ActionPersonOnly` to `GroupDecide` so authorized Agents can resume paused flows and top up turn/fix budgets without requiring manual Web clicks.
- **Web UI alignment (`web/src/features/decisions`)**: removed the hardcoded "Only you can do this" badge on `flow_plan_change` cards so UI badges match kernel policy.

## 0.4.4

Compared with 0.4.3:

### Changes

- **Integration branch auto-create & empty-repo guard (`plugins/apa-verify`)**: `merged` and `merge` automatically create and push `apa/<flow>-integration` from the default branch with idempotent race-retry when missing; empty repositories fail with a clear diagnostic.
- **Concurrent workspace safety (`plugins/apa-verify`, `plugins/paseo`)**: raised `apa-verify` worktree cap from 32 to 128, protected dirty and unmerged worktrees during GC, synced reused worktrees with remote; added per-repo locking (`flock` / portable lockdir), clean `fetch + reset --hard` reuse on remote rebase, and idle pruning to `paseo-apa`.
- **Rework convergence & multi-round review memory (`kernel/proactive/flow`)**: scoped fingerprint closure to the same step (`step+"/"`) so `fix` turns no longer close `review`/`verify` findings; added code-step incremental diff hints, required an open evidenced blocker for review `again`, marked declined plan revisions handled, and preserved verified artifacts/obligations across generations.
- **Cross-host companion bundle, `{prompt_file}`, and offline zero-key validator (`kernel/proactive/flow`, `kernel/executors`, `cli/flows`, `plugins/paseo`)**: synced `plan-units.json`, `obligations.json`, `prior-findings.json`, `report-schema.json`, and non-secret `validation-context.json` into `runDir/materials/`; added `{prompt_file}` placeholder and >64KB prompt offloading in `paseo-apa` to stay well under Linux 128KB `MAX_ARG_STRLEN`; added stateless offline `apa flow validate-turn` reporting all errors in one batch; hardened `report_of` backward JSON extraction and error classification.
- **Contract alignment, role scoping, wait idle, and budget recovery (`kernel/proactive/flow`, `packs/flow`, `plugins/apa-verify`)**: aligned `planRules` with `resolveCheckSource`, added `findings_clear` to `final_accept` and `refs` validation to `action` claims, required evidence on open blockers, synced prompts with schemas; scoped unit-delivery reviewer separation to unit/ancestors; stopped counting `wait` conclusions toward `st.Idle`; added `SigScan` orphaned-turn recovery, `MaxSpecBytes` gate-finding caps, `more_fixes` option on fix-budget exhaustion, base short SHA in conflict IDs, CI pagination, `workHead` unpushed detection, and optional `unit.scope` diff checks.
- **Postmortem norms & CI gates (`docs/`, `tools/redline`, `AGENTS.md`)**: added M2/M3/M4 engineering norms, restored G7 real-machine acceptance as a hard release gate, added `crosshost-ledger-read` redline rule, 500-unit/2000-obligation/200KB scale test, zero-key real `paseo-apa` cross-host test, prompt-shape validator test, and partial-fix rework test.

## 0.4.3

Compared with 0.4.2:

### Changes

- **Flow 2.0 plain finding anchors, supplementary turn refusal pass-through, and cross-host full plan drafts (#759).**
  - `flow.report` (`CheckResult`) now accepts 1–10 valid single-line `anchors` on plain findings (without `upstream`) as location references while keeping `upstream` defects strictly requiring both `upstream` and 1–10 `anchors`.
  - When a turn run ends without a valid result (including kernel refusal by `flow.report`), the error recorded on `run.finished` is now passed into the supplementary turn brief (`supplement_reason`) so the executor knows what to fix instead of repeating the same error.
  - Cross-host turns with an unmaterialized plan draft (e.g. `plan_review` over large multi-unit plans truncated past `draftBudget`) now receive the full plan JSON as a companion file under `runDir/materials/plan-draft.json` and its readable path in the prompt.

## 0.4.2

Compared with 0.4.1:

### Changes

- **Cross-host `focus_materials` delivery and artifact reporting (#757).** Cross-host playbook turns (which run without the `apa` CLI or credentials, §13.6) now receive every resolved `focus_materials` document in full as companion files under `runDir/materials/<id>.md` instead of 15-line / 1500-character excerpts, keeping large design documents (200KB+) out of argv and pointing directly at the readable files without instructing the remote executor to call `apa material show` (local turns keep bounded excerpts + `apa material show`). `plugins/paseo/paseo-apa` streams `materials/*` and `guideline.md` to `~/.apa/runs/<run_id>/` in one SSH call (pruning directories older than 7 days), rewrites only synced paths in launch args, and recognizes Flow turn results (`conclusion` + `summary`) in `report_of()` so multi-line JSON and large structured artifacts round-trip cleanly through spooled stdout.
- **Flow tree actor query optimization (#756).** Filters child kinds and skips redundant graph decodes in `treeActors`.

## 0.4.1

Compared with 0.4.0:

### Changes

- **Flow 2.0 start usability and multi-executor role pools (#754).** `apa flow start --role` now accepts multi-executor pools (comma-separated or repeated `--role` flags) and roles declared by child playbooks reachable via `expand`/`subflow` (such as `unit-delivery` under `doc-plan`); `Spec.RoleExecutor` uses `ExecutorPool` (backward-compatible with single-string JSON) so flow-level pools participate in load balancing, G4 separation filtering, and failover. `apa flow start --help` documents `--playbook` and pool syntax, and out-of-range budget fields now report their valid `[lo, hi]` bounds.
- **Paseo remote working-directory fallback (#754).** `plugins/paseo/paseo-apa` matches `remote_cwd` by `host:port` or host name, falls back to the remote user's home directory via `ssh <host> pwd` when `remote_cwd` is omitted, and fails fast with a clear workspace error if lookup fails instead of forwarding the local host's directory.

## 0.4.0

Compared with 0.3.13:

### Changes

- **Flow 2.0: plan ledger and controlled append-and-abandon revisions (#730, #735, #738, #742).** A flow's plan is now ledger data: units are kernel-internal `flow_unit` items under the flow with `blocks` dependencies, materialized in one transaction (up to 500 units, 64 dependencies per unit, 4,000 edges total) and scheduled by readiness, weight and submission order within `max_parallel`. Browsing reads leave out internal kinds while full reads keep them, and purge cascades subtrees. Plans change only through append-and-abandon batches (`add_unit`, `add_dep`, `abandon_unit`, `hold_unit`) via `flow.amend` or a turn's `plan_delta`; completed units are immutable. Owner revisions from the Web Plan tab apply at once, fix-only revisions apply automatically within fix budgets, and scope-changing Agent revisions become person-only `flow_plan_change` question cards. Replaces the list-form plan state and removes `tools/unitbriefs/`.
- **Flow 2.0: defect feedback loop (#744).** Supports unit parking, two-way signals, increment turns naming open defect reports, `handled` tracking, single wake guarantee per flow, fix chain depth 1, and two-tier fix budgets (`max_fixes` and `max_fixes_per_unit`).
- **Flow 2.0: structured artifacts, closed integrity checks and obligation gates (#729, #734, #737, #740).** Material kinds may declare `format`, `schema` (`kernel/jsonschema` subset with `minItems`/`maxItems`/`maxLength`), and closed `checks` (`unique`, `refs`, `covers`, interface closure and non-overlapping unit scopes); `produces` commits artifacts inside `flow.report` with `material` wait support and `basis`-first retrieval. Turn steps may declare `obligations` (static and derived from plan/unit/materials paths) answered per item (`pass`/`fail`/`na`) and judged by the kernel for the `obligations_met` gate.
- **Flow 2.0: separation of duties and capacity-fault handling (#732, #733).** Roles may declare `distinct_from` to enforce separation of duties across executors. Declarations gain `exit_codes.capacity`, `exit_output.capacity` and `capacity_reset`: settlement records `capacity` faults with optional `retry_after`, and flows fail over across the role pool before waiting until reset or backing off (5–30 minutes, up to 12 hours).
- **Flow 2.0: deterministic executors and `apa-verify` reference plugin (#731, #736, #739, #741, #743).** Adds `headless.report: stdout` (`no_result` fault on empty exit 0), `{turn_input}` (`turn-input.json` v1), and per-repository placeholders (`{item_id}`, `{repo}`, `{checkout}`, `{base_branch}`). Ships `plugins/apa-verify` providing deterministic `ci`, `run`, `probe`, `merged`, `declare`, `merge` (git and PR modes, conflict/drift sent back to `fix`), and the `worktree` wrapper with locks and startup recovery.
- **Flow 2.0: built-in `flow` pack 2.0.0, API/CLI, Web console and release gates (#745, #746, #747, #748, #750).** Upgrades the built-in `flow` pack to 2.0.0 with `design-plan` and `doc-plan` playbooks, 5 artifact kinds (`design_source`, `design_doc`, `acceptance_doc`, `unit_contract`, `acceptance_report`), updated `plan-units`/`unit-delivery` (adding `integrator`), and `automation_presets`. Adds plan/unit/revision/amend/obligation HTTP routes and CLI (`apa flow units`, `apa flow amend`, `apa flow obligations`), the Web Plan tab, read-only turn obligations, `flow_plan_change` question cards, project preset fill-in, V1 crash drills, V2 scale benchmarks, V3 E2E-1..14, and Decisions 151–157 documentation.
- **Interest discovery conversation window completeness (#728).** Discovery now includes every conversation window since the last run and pads backwards to 200 windows (Decision 150).

### Fixes

- **Replay outcall hand-back after crash (#749).** Adds `outcall_run.acked` (ledger schema version 27): if APA crashes between recording a run's terminal state and handing its result back to the caller, restart replays the hand-back so runs and flow turns are not stranded.

### Upgrade notes

- **Ledger schema version 26 -> 27** (`outcall_run.acked`). Automatic forward migration on start.
- **One-time plan ledger migration (`flow.migrate_plan`).** On first start, active flows still holding list-form plans are converted in one transaction per flow into `flow_unit` items and `blocks` relations. **Deploy precondition**: ensure no planning turn is in flight when upgrading.
- **Role mapping.** Map `integrator` (and `plan_reviewer` if using `design-plan`/`doc-plan`) in project `role_executor`, or they fall back to each role's `default_runner`.
- **Rollback.** Going back to v0.3.13 requires restoring the pre-upgrade ledger backup: an older binary refuses schema version 27 and cannot read flows converted by `flow.migrate_plan`. Before taking a backup, check disk space (`df -h`) and keep only the latest one or two backups under `~/.apa/backup/`. See [appendix B.6](docs/appendix-b-api-cli.md#b6-breaking-changes-and-migrations).

## 0.3.13

Compared with 0.3.12:

### Changes

- **A playbook flow with units delivers through an integration branch (#724).** A flow with an expand step gets an integration branch `apa/<flow>-integration`. Unit turns start from it (`{base_branch}` in `remote_args`; empty means the default branch), the unit-delivery pack gains an `integrate` step (a conflict goes back to `fix`), and the plan-units final merge brings the integration branch into the default branch. The flow pack goes from 1.3.0 to 1.4.0.
- **Paseo adapter scripts ship with APA (#723).** `plugins/paseo` carries `paseo-apa` (launch / await / cancel / prepare), the usage helper, `install.sh` and a declaration template. `await` reads the result from the daemon; `--apa-base` starts a new worktree from the flow's integration branch, and an existing remote `apa/<item>` is always the starting point.

### Upgrade notes

- No ledger schema change (remains version 26), no migration. A flow planned before the upgrade keeps working; the integration branch applies to flows that reach their expand step afterwards.
- Rollback: finish or complete every `plan-units` flow and unit subflow started under flow pack 1.4.0 before going back; an older binary cannot find the 1.4.0 templates and hands such a flow back (`flow_pack_missing`). See appendix B.6.

## 0.3.12

Compared with 0.3.11:

### Fixes

- **A unit of a playbook flow gets its whole description (#721).** The briefs a planning turn reports for its units were squeezed into a shared 5 KB budget of the flow's state and cut to about 280 characters each, so an executor on another machine worked from half a task. The flow's state now keeps only each unit's id, title and dependencies plus the planning turn; the unit item's body is the unit's whole brief from the planning turn's result, and a cross-host turn of a unit carries that body whole (the 6000-character cut stays for the body of other flows).

### Upgrade notes

- No ledger schema change (remains version 26), no migration. A `brief` left in a stored flow state is ignored. Unit items created by earlier versions keep the cut body; `tools/unitbriefs/unitbriefs.sql` lists them read-only, with the whole brief, so you can restore them after reviewing the list. A flow planned before the upgrade has no planning turn recorded: units it starts afterwards start with an empty body.
- Rollback: an older binary reads a unit without `brief` as one with an empty brief; only units it starts itself are affected.

## 0.3.11

Compared with 0.3.10:

### Features

- **Interest discovery reads your conversations by topic area, starts interests at once and renews them (#719, Decisions 147 and 148).** Conversation windows no longer need the same session title three times over two days: the discovery run lists the conversation windows of the last 14 days (metadata only; the Agent reads them locally) and clusters them by **topic area**, not by product or version (product and version names go into `spec.focus`). A new area is created directly as an `open` interest and researched from the next feed run, with no proposal to accept; the run's report tells you in one sentence per new interest, and one you do not want simply expires after 14 days (at most 2 new interests a week). An existing interest the conversations mention again is renewed to now + 14 days (or revived if it expired within the last 14 days) without asking, with the window ids in the ledger reason; existing interests that are too narrow are merged into the wider area. The discovery prompt is now `source_pipeline.discovery_prompt`, shown and editable in *Settings › Source handling* like the batch prompt.

### Upgrade notes

- No ledger schema change (remains version 26). The built-in `inbound-triage` pack moves to 1.8.0.
- Behavior change: interests found by discovery are no longer left `proposed` for approval, and the "3 still proposed" limit is gone. Interest proposals already `proposed` before the upgrade stay as they are and are accepted or dismissed as before.
- Rollback: an older binary goes back to grouping windows by title; interests created, renewed or merged in the meantime stay as they are.

## 0.3.10

Compared with 0.3.9:

### Features

- **Every wakeable notice can go back to the chat that started it (#715, #717).** "Send back to the originating chat first" is now one shared routing option on every notification category that can wake the main Agent (Web: *Settings › Reminders & push* and *Settings › Agent*), instead of a delegation-only switch in the host plugins. The kernel resolves the originating session in one place from the object's starting event (latest `flow.started`, walking up to the parent flow for system-started sub-flows → `delegation.created` → `item.created`); background runs are excluded and fall back to the main session. Stored as an optional `session: "origin"` on a `disturb.delivery` target with `agent: "main"`; omitted means the main session, so existing policies are unchanged. Both the Alma and Hermes plugins now deliver any notice that carries an `origin_session` to that chat, fall back to the default wake target only when it is permanently gone or invalid, and leave transient errors (busy, 5xx, network) to the kernel's retry. Both plugins gain `apa_flow_start`, which records the calling chat as the flow's session. (Thanks `@mkjason` for the proposal.)

### Fixes

- **Flow timeline marks unfinished turns (#716).** A turn that failed or was superseded by an executor failover (`phase: dropped`) now shows a status badge ("Dropped" / 「未完成」), its elapsed time and a short hint instead of an empty card, and is visually muted. (Thanks `@mkjason`!)

### Upgrade notes

- No ledger schema change (remains version 26). No standing instructions change.
- **If you had turned on the old plugin switch** `routeDelegationToOrigin` (Alma) or `route_delegation_to_origin` (Hermes), delegation results go back to the main session after upgrading: the kernel cannot read plugin config, so nothing migrates automatically. Tick "Send back to the originating chat first" on *Settings › Agent › When a delegation has a result* (and on any other category you want). The old key left in plugin config is ignored.
- **Which chat counts as "originating" for a flow:** the latest `flow.started` decides. If you restart a flow yourself from the Web, that start has no chat, so its notices go to the main session; earlier Agent starts are not consulted.
- Upgrade the kernel and the host plugins together, and roll them back together: an older kernel fills `origin_session` for every delegation result and a new plugin delivers wherever it is set. Restart the host (Alma / Hermes gateway) after updating the plugin.
- Known limitation: on Hermes, a gateway key that no longer exists is accepted by the host and dropped silently, so the plugin cannot detect it (see `MEAS-HOST-INJECT-UNKNOWN`).

## 0.3.9

Compared with 0.3.8:

### Features

- **Tiered priority scheduling for `role_executor` pools (#710, #713).** A role's executor pool can now be written as priority tiers (for example `[["primary-fast"], "fallback-a", "fallback-b"]`). Within a tier a turn still goes to the available executor with the fewest runs in flight; across tiers priority is strict, so a lower tier takes turns only when no executor above can, when a failed turn fails over, or on manual `flow failover`. A single id or a flat list is still one tier and is stored unchanged. The Web project automation page edits tiers ("First choice" / "Fallback N").

### Upgrade notes

- No ledger schema change (remains version 26). No standing instructions change. Before rolling back to an older binary, flatten tiered pools (an older binary cannot read a list of lists; see appendix B.6).

## 0.3.8

Compared with 0.3.7:

### Features

- **Flows overview page & flow detail readability overhaul (#709).** Adds a dedicated Flows overview page and redesigns the flow detail view with inline sub-unit progress, step readability improvements, a mobile bottom drawer, and integrated controls for manual executor failover (#707) and run liveness alerts (#708). Extends `GET /v1/flows` and `GET /v1/flows/{id}` read models with batch correlation lookups and zero schema changes.
- **On-demand run liveness probing, silence alerts & Web threshold settings (#708).** Adds optional `last_activity_at` and `last_action` paths to `headless.inspect`, short-cached on-demand liveness probing (`ProbeLiveness`), non-destructive silent stall alerts (warn without force-killing), and configurable silence thresholds in Web Settings.
- **Manual executor failover for in-flight flow turns (#707).** Adds `POST /flows/{id}/failover` and `apa flow failover <flow> [--turn <turn>] [--reason <r>]` so the owner or coordinator Agent can re-run a stuck or held playbook turn on the next untried executor in its role pool, and exposes available `failover` metadata on `GET /flows/{id}`.

### Fixes

- **Strip NUL bytes from expanded executor argv and steer text (#711).** Strips `\x00` bytes in `kernel/executors.Expand` and `kernel/outcall/proc.Dispatcher.Steer` so historical text containing `\u0000` cannot cause POSIX `fork/exec` `EINVAL` deadlocks. (Thanks `@mkjason`!)

### Upgrade notes

- No ledger schema change (remains version 26). No standing instructions change.

## 0.3.7

Compared with 0.3.6:

### Features

- **Schedule confirmation dialog when accepting a proposal (#701).** Clicking *Accept* on an individual proposal in the Web UI now opens a schedule confirmation dialog showing the target project and existing deadline/planned date/time slot. Any schedule edits are saved via `PATCH /items/{id}` (with `If-Match`) before accepting; accepting without a date, cancelling, batch accept/undo, and in-card time editing remain supported.

### Upgrade notes

- No ledger schema change (remains version 26). No standing instructions change.

## 0.3.6

Compared with 0.3.5:

### Features

- **Built-in review evaluation & replay pack (`packs/review-eval`) (#699).** Adds the default-disabled biweekly `review-eval` pack (`0 10 1,15 * *`, silent delivery by default) that aggregates review accuracy, rework/handback, and `incident`/`review-miss` signals from existing ledger tables with zero schema migration, skips runs with zero token cost when no new review events occurred, and drafts `review_focus` / `review_eval` material proposals plus project automation drafts without creating new items. Also adds read-only pre-change replay evaluation (`POST /review-eval/replay` and `apa review-eval replay`) and Web schedule/project guidance.
- **Review kernel hardening (#695).** Enhances playbook review convergence and delivery gates: adds `pre_existing` finding exemption, incremental review baseline from round 2 onward, rework re-planning, `has_assumptions`/`has_rollback` delivery-note gates on `implement`, and `review_focus` material injection during review turns.
- **Per-flow role executor override on `flow.start` (#694).** `apa flow start` and `POST /flows` now accept per-role executor overrides (`role_executor` / `--role <role>=<executor>`) for a single flow without changing global or project automation settings.
- **Interests & Feed loop completion and 14-day unified discovery (#696, #698).** Closes four Interests & Feed gaps: main-session chat interest capture (standing instructions bumped to version 13), removal of the forward-allowlist gate on source-driven interest discovery, Web Feed page feedback actions, and unified 14-day interest discovery scanning both external sources and conversation windows with silent zero-output runs while returning daily review to pure missed-todo checks.

### Fixes

- **Preserve `merge_own` for flow-authored PRs (#697).** Self-initiated flows that open their own PR via a playbook `push_branch` step (with no external correlation keys) no longer misclassify `merge_own` as `merge_external`.

### Upgrade notes

- No ledger schema change (remains version 26). Standing instructions bumped to version 13 (`plugins/alma` and `plugins/hermes` updated); run `deploy/launchd/update.sh` (or reinstall plugins) to pick up the updated plugin instructions.

## 0.3.5

Compared with 0.3.4:

### Changes

- **Decouple Web 10-minute password re-entry from `GroupAgents` routine settings (#692).** Routine Agent and settings operations under `GroupAgents` (`instance.create`/`update` `params.executor`, `default_executor`, `main_executor`, `rule_executor`, `role_executor`, `main_session_id`, `thinking`, `background_persona`, `daily_review`, and `source_pipeline`) no longer require a fresh 10-minute Web password re-entry (`CodeReauthRequired`), while Agent permission-card boundaries (`tier_closed`) remain enforced. High-risk operations (`GroupOwner`, `GroupPurge`, `GroupConnect`, `GroupOutbound`, `GroupChannels`, session revocation, `executor.*`, `standing_instructions`, `main_session_launch`, `project.repo.add`/`remove`, `project.allowed_executors.set`) and mixed `PUT /settings` requests touching any non-exempt section continue to require 10-minute password re-entry. Also passes `NoWebReauth` in `command.Executor.Allowed` so preflight checks match the execution pipeline.

### Upgrade notes

- No ledger schema change (remains version 26). No plugin or source binary changes.

## 0.3.4

Compared with 0.3.3:

### Features

- **Cross-host execution for playbook step turns (#690).** Task-runner playbook step turns can now be dispatched to executors on other machines (`CrossHost` resolution), while coordinator turns remain on the APA host. Executor availability and checkout/repository checks (`TurnRefusal` and `StartTurn`) share a single decision path, skipping unreachable or incompatible executors across the role's ordered pool and failing over automatically. Cross-host step turns receive a remote prompt with project guidelines, flow subject context, and a JSON Schema (`report-schema.json`) without issuing a key; on completion, the kernel extracts the structured turn result from stdout (or the spooled output file) and records it via `flow.report`. The *Decisions* handback flow also lists cross-host executors when switching executors for task-runner step turns. Built-in `flow` pack bumped from `1.1.0` to `1.2.0` (zh & en).

### Upgrade notes

- No ledger schema change (remains version 26). No plugin or source binary changes.

## 0.3.3

Compared with 0.3.2:

### Features

- **Feed notifications, link deduplication, withdrawal, blocked topics, and source-driven interest discovery (#682, #683, #688).** Completes the Interests & Feed MVP: adds the `feed_notice` delivery-matrix row with link-based deduplication, quiet-hours/daily-cap/mute gating, blocked-topic suppression (`GET/PUT /settings/interests`), and automatic withdrawal of unsent notices when an interest expires, stops, or is rejected; adds batch interest discovery over handled source-event metadata (28-day window, no bodies read) with write guardrails on `item.create`; registers full end-to-end Feed and Feed-gate suites in CI (`smoke` and `full`).
- **Ordered executor pools for playbook roles (#687).** `role_executor` in global policy and project *Automatic progression* settings (and drafts) now accepts either a single executor ID or an ordered list of up to 16 executors while keeping single-executor storage byte-compatible. Each flow step filters out unavailable executors, picks the one with the fewest in-flight runs (breaking ties by pool order), and fails over across the pool on run failures. The project page supports adding, reordering, and removing multiple executors per role.
- **Playbook role dropdown in project *Automatic progression* (#685).** Replaces the free-text role input with a dropdown populated from loaded playbooks (`known_roles` in `GET/PUT /settings/projects/{id}/automation`) with one-line role descriptions, while keeping a custom-role option.

### Fixes

- **Project guideline card clears stale pending prompt after resolution (#686).** Once an `AGENTS.md` manual-edit decision item is closed, the project page no longer prompts to check *Pending*.

### Upgrade notes

- No ledger schema change (remains version 26). No plugin or source binary changes.

## 0.3.2

Compared with 0.3.1:

### Features

- **Agent-proposed project automation drafts with one-click owner confirmation (#681).** Agents with the *Organize items* card group can now submit a pending automation configuration draft for a project via `apa project automation propose <id> --file <path|-> --reason <text>` (`PUT /projects/{id}/automation-draft`) without changing the active settings. Drafts are validated with the same rules as formal settings (including required `reason` and project-allowed role executors, returning exit code `21` on disallowed executors) and stored under `projects.automation` with no ledger migration. The project page highlights a pending draft, shows who proposed it, why, and the diff against active settings, and lets the owner edit and confirm it with one click (password-verified) or discard it (`DELETE /projects/{id}/automation-draft?draft=<id>`).
- **Interests lifecycle, Feed research schedule, and Feed page (#679, #680).** Introduces the `interest` item kind with a 14-day lifecycle (accept, expire, renew, revive) kept separate from to-dos, along with the built-in `feed` capability pack (`scheduled-feed` rule, up to 3 interests per batch, 20-hour cooldown, automatic relay with a 3-batch no-progress stop, and a morning-brief `feed` section). Adds the Web Feed page for browsing researched articles and managing interests.
- **Native web tools enabled for Alma plugin `full`-tier background runs (#678).** Background runs launched under the Alma plugin's `full` tool tier can now use `WebSearch` and `WebFetch` (supporting web-enabled tasks such as Feed research), while `read` stays APA-only and `edit` remains unchanged.

### Upgrade notes

- No ledger schema change (remains version 26). Reinstall or reload the bundled Alma plugin if you want `full`-tier background runs to use `WebSearch` / `WebFetch`.

## 0.3.1

Compared with 0.3.0:

### Fixes

- **Wake deliveries use version 1 instead of `2^63-1`, fixing JS precision loss and repeated wakes (#676).** `kernel/wake` now opens wake deliveries with version `1` (instead of `delivery.AllVersions`, `2^63-1`), which double-precision JSON parsers such as JavaScript rounded and caused `POST /v1/deliveries/{id}/ack` to fail with `400` and re-wake every lease. `Queue.Supersede` skips `class=wake` so item changes still never supersede wake deliveries, `Queue.Create` rejects versions above `MaxVersion` (`2^53-1`), and legacy wake rows stored with `2^63-1` are read as version `1` without migrating or rewriting the ledger. The bundled Alma plugin (`plugins/alma/lib/wake.mjs`) now throws on a refused `/ack` (logged by the poll loop) and logs a refused `/fail` instead of dropping them silently.
- **Owner-identity refresh warnings and registration-change race (#675).** `ownerAccounts.refresh` no longer lets the per-run timeout context shadow the parent context, so failed or timed-out background refreshes log a warning unless the server is stopping; stale refreshes whose source registration changed mid-flight are dropped and re-queried against the newest registration without overwriting self-sender answers; `source.target_exclude` commits now trigger an owner-account refresh.

### Upgrade notes

- No ledger schema change (remains version 26). Reinstall or reload the bundled Alma plugin to pick up the `/ack` and `/fail` error logging fix.

## 0.3.0

Compared with 0.2.14:

### W29: moving work forward and deciding when to ask (#668–#673)

- **Autonomy policy and ask classes (#669).** Every `ask` now carries one of 16 structured classes (`work.*` is always automatic; 6 owner-decision classes such as `owner.accept.review`, `owner.close`, `owner.scope`; 10 effect classes such as `push_branch`, `merge_own`, `merge_external`, `deploy`, `release`, `send_as_owner`, `spend`). Whether to ask the owner is decided by the kernel from the autonomy policy — presets *Ask me first* (`ask_me`), *Routine auto* (`routine`) and *Full auto* (`full`), global rows, project overrides (`/settings/projects/{id}/automation`) and flow-level overrides — intersected with the acting Agent's permission card ("Decide for me"). Agents can only tighten flow-level overrides (loosening is exit code 20, `autonomy_loosen`). Questions routed to the owner are person-only (`ActionPersonOnly`: an Agent answer is exit code 20, `person_only`). What was decided automatically is listed under *Decided for you* and is revertible per entry. New Web page *Settings › Autonomy policy* (`/settings/autonomy`). The former standing rules become the policy's free-text supplement; the standing-rules box under *Settings › What Agents are told* and `standing_rules` of `/settings/injection` are removed. Standing instructions version 12.
- **Flow engine replaces goal follow-up (#670, `BREAKING`).** A deterministic flow engine (`kernel/proactive/flow`) moves any item carrying `spec.flow` forward through turns (`flow_turn`) that report a structured turn result: a coordinator state machine, effect permits (`decision_permit`), exactly one wake guarantee per unfinished flow, one-shot relay with budget and idle stop-loss, and coordinator cadence in `spec.flow.cadence`. It replaces the goal `drive` / `watch` timers and special cases. Delegation results and stop/interrupt notices under an active flow are not pushed; the engine brings them into one next turn. New `apa flow start|show|list|report|turn-ended|permit|pause|resume|stop|budget`, `apa permit revoke`, routes `/flows`, `/turns/{id}/…`, `/permits/{id}/revoke`, source rule exit `then: start_flow`, rule action `start_flow` and condition key `from_owner`. The Goal view is replaced by the Flow view. Bundled Alma and Hermes plugins add `apa_flow_report`, `apa_flow_permit` and `apa_flow_show`; Alma reports the end of a woken flow turn (`turn_end.mjs`).
- **Playbook-driven flows (#672).** Capability packs can declare `playbooks`: closed step graphs checked at load (turn, gate, wait, expand and subflow steps; gates `small_change`, `findings_clear`, `has_verification`, `fact_seen:<type>`; roles resolved to executors through flow → project → global `role_executor` → default runner). Plans expand into unit-delivery subflows with dependencies and `max_parallel`; a release train batches delivered changes by quiet window and maximum wait. The built-in `flow` pack 1.1.0 ships `pr-review`, `change-delivery`, `plan-units`, `unit-delivery` and `release` (Chinese and English). The Flow view shows steps and units; the project page gains an *Automatic progression* section (role → executor, autonomy overrides, small-change rules, release train).
- **Source facts and closing by evidence (#671).** Ledger structure version 26: closure fingerprints suppress the same subject version from being raised again for 30 days (`proposal.suppressed`, reason `closed_recently`); source sub-targets (`targets`) are quarantined after repeated failures, re-probed every 24 hours and can be restored or permanently excluded on the Sources page (`GET /sources/{id}/targets`, `POST …/restore|exclude`). The code-hosting source reports PR `version` (head commit), `metrics` (additions, deletions, changed files) and the verified merger; the group-chat source reports per-chat sub-targets. `decisions.CheckFact` flags a merge by the owner's account without a permit as a flow violation, listed in the health view (`GET /health` `flows`). New closing by evidence (`decision.close`, `apa item transition --to done|dropped --reason <code> --evidence <ref>…`), routed by `owner.close`.
- **Owner identity from `sender.self: identity` sources (#673).** The flow fact check (`ownerAct`) and the inbound condition `from_owner` now also recognize the owner's account that a source declaring `sender.self: identity` verifies in identity mode. The account is cached in memory only and never written to `owner_fields` or model prompts; no ledger structure change.

### Other fixes and improvements

- **Delegations created by background headless runs are not pushed again (#667).** A child delegation created during an APA-launched headless run records `origin_run`, and its result is no longer pushed to the Agent layer.
- **Source rule switches move back to the Sources page (#665, #666).** Source rules are switched on the Sources page (per source, plus a section for rules spanning several sources) instead of *Settings › Agent › Act for me*; the refusal link for source rules points to `/sources#rule-<key>`.

### Breaking changes

- `apa item promote` / `POST /items/{id}/promote` only change the kind; `--mode`, `--until`, `--every` and the other goal parameters are removed — use `apa flow start` / `POST /flows`. The built-in `goal` pack and the question code `goal_wrap_up` are removed.
- `apa ask` requires `--class` (missing or unknown class: exit code 6, `class_required`); an Agent writing a new `ask` through `apa item create|update`, `POST /items` or `PATCH /items/{id}` gets exit code 2.
- `/settings/injection` no longer accepts `standing_rules` (400); use `/settings/autonomy`.

### Upgrade notes

- **Ledger schema upgraded from version 23 to 26** (24: project automation; 25: `flow_cursor`, `items_flow_active`, `decision_permit`; 26: `item_closure`, `source_target`, event `version`). It cannot be downgraded in place — back up `ledger.db` before upgrading; rollback needs both the old binary and the pre-upgrade ledger.
- On first start an upgraded deployment is migrated once to the *Routine auto* preset (existing standing rules are copied into the autonomy supplement); a new install starts with *Ask me first*. Review *Settings › Autonomy policy* after upgrading.
- Unfinished goals are migrated once, idempotently, into coordinator flows (`flow.migrate_goal`); a `watch` goal's bound schedule moves into `spec.flow.cadence` and the schedule is disabled.
- Reinstall the bundled Alma and Hermes plugins (standing instructions version 12, required `class` on `apa_ask`, new flow tools); old plugins do not send ask classes.
- If you run standalone source programs such as `feishu-source` or `github-source`, rebuild and upgrade them together with `apa` to get sub-target reporting and PR version, metrics and merger.

## 0.2.14

### Fixes
- **e2e & standing template**: trimmed built-in `standing.md` templates under 4000 characters (`ACT-BOOT-05`) and polled `GET /agents-md` in `ACT-HST-05` to avoid async `agents.render` race conditions during release verification.

## 0.2.13

Compared with 0.2.12:

### Pushed notices and standing rules

- **Action-categorized pushes and standing rules (#660).** Pushed notices into the main session now tag each item with an explicit `act` category (`agent_work`, `new_item`, `user_decision`, `fyi`), and source-handling summaries list proposal IDs and projects. Standing instructions treat pushes as the Agent's back office—acting within its permission card when covered by the user's words or a standing rule, and asking in its own words for the rest. Added **Standing rules** under *Settings › What Agents are told* (one rule per line, empty by default, owner-password protected) injected after standing instructions and matched in background triage without widening permissions.
- **Consistent owner identity injection (#658).** Unified owner identity injection across inbound batch triage, daily conversation review, daily brief, and weekly review prompts.

### Remote dispatch and AGENTS.md

- **Point remote runs at `AGENTS.md` when up to date (#659).** When a remote executor clones or creates a worktree from the project's default branch and its `AGENTS.md` already matches the current rendered guideline (tracked via `default_hash`), the dispatch prompt points to `AGENTS.md` instead of repeating the full guideline body; stale, missing, manually edited, pinned-checkout, or repo-less runs still receive the full guideline. Also clarifies that same-host executors with differing host labels share the same per-item worktree flow.

### Upgrade notes

- **Ledger schema upgraded from version 22 to 23** (`agentsmd_check.default_hash`); older binaries cannot open an upgraded ledger—back up `ledger.db` before upgrading.
- No plugin reinstall is required; if you customized standing instructions, update the "Pushed notices" section or switch back to the built-in template.

## 0.2.12

Compared with 0.2.11:

### Goal drive mode

- **Continuous goal drive mode (#656).** Goals now support two modes: periodic `watch` (existing default) and continuous `drive`, which pushes a goal forward round by round until its completion condition (`until`) is met and verified. Drive mode adds a kernel-controlled one-shot relay timer with configurable round caps (`max_rounds`), cooldown (`cooldown_sec`), idle stop-loss, explicit `wait_until` scheduling, single-flight and waiting-delegation gates, cross-round session reuse (`headless.resume` with automatic fresh-session fallback), project checkout working-directory support (`cwd_mode`), and full remote-executor parity. When the condition is verified, APA hands the goal back for owner acceptance (`needs_input`).
- **CLI and Web UI for drive mode (#656).** `apa item promote` adds `--mode`, `--until`, `--max-rounds`, `--cooldown`, `--cwd`, and `--start-now`; the Goal page adds a `watch` / `drive` mode switch, required completion condition validation, and a live drive status bar with round progress, countdown/next wakeup, steer/stop controls, run-now, pause/resume, and verification results.

### Daily conversation review

- **Refined built-in daily review prompt (#655).** Updated the default Chinese and English `daily-review` prompt templates to check existing ledger items before proposing new ones and keep review output concise and focused.

### Upgrade notes

- No ledger structure change (still version 22) and no database migration.
- Existing `watch` goals continue working unchanged; no plugin reinstall is required.

## 0.2.11

Compared with 0.2.10:

### Daily conversation review

- **Standalone built-in scheduled feature (`BREAKING`, #653).** Daily conversation review moves out of "Sources" handling modes and "Settings › Source handling" onto the **Schedules** page (`/briefs/schedule`) alongside Daily Brief and Weekly Review, with an editable prompt that can be restored to default. Confirmed Agents that declare a conversation exporter (`conversation_export`) now enable daily conversation review by default, and `conversation.window` events route into the daily queue automatically. Removed the 20-window per-run cap (`max_batch`); each scheduled run paginates through all due windows via `apa source daily-queue` (`apa_source_daily_queue`), records each outcome as it goes, and pushes one consolidated summary.

### Background runs and triage

- **External run reconnect resilience and explicit reattach (#650).** When a launch fails with `not_started` and `headless.await` is configured, APA verifies and continues waiting with backoff instead of settling the run as failed. Detached, `failed`, `interrupted`, or `timeout` Agent background runs with `headless.await` can now be explicitly reopened and reattached via `apa run reattach` (`POST /runs/{id}/reattach`).
- **Distinguish external PR merge/close notices in triage (#651).** `triage-screen` now distinguishes open-source or external pull request merge/close notifications from owned tasks when deciding whether an inbound event needs handling.
- **Carry completion evidence on Web delegation acceptance.** Accepting a completed item in the Web UI (Items and Decisions pages) now passes completion evidence to the underlying delegation.

### Upgrade notes

- No ledger structure change (still version 22) and no database migration.
- Reinstall the bundled Alma or Hermes plugin if you use its `apa_source_daily_queue` tool (plugin tools increased from 34 to 35).

## 0.2.10

Compared with 0.2.9:

### Cross-host executors

- **Pass item and repository context via `headless.remote_args` (#648).** `headless.remote_args` now supports three new placeholders—`{item_id}`, `{repo}`, and `{checkout}`—so cross-host executors can receive the item ID, project repository remote URL, and any host-matched checkout path when preparing per-item workspaces or worktrees. Existing declarations continue to work unchanged.

### Upgrade notes

- No ledger structure change (still version 22) and no migration.
- Only declarations that adopt the new `{item_id}` / `{repo}` / `{checkout}` placeholders require this version (older binaries reject unknown placeholders).

## 0.2.9

Compared with 0.2.8:

### Inbound, judgment and daily conversation review

- **Judge-only model architecture (`BREAKING`, M-22).** Removed `generate_endpoint` (and v0.1's `model_endpoint`) along with its credentials; APA now calls only the yes/no judge endpoint, while proposals, decision cards, and summaries are assembled deterministically from the ledger. Improved pre-screening uncertainty bands (`0.22–0.55` for worth-handling, `0.20–0.55` for urgent) and cleaned/sectioned judge inputs.
- **Daily conversation review replaces real-time capture (`BREAKING`, M-23).** Removed turn-by-turn chat capture from plugins, Sources, project, and health pages. Agent conversations now enter via `alma-apa-export` / `hermes-apa-export` as a `daily_review` custom-script source reviewed once per day (05:00 by default) against the ledger.
- **One-click daily review for confirmed Agents.** Confirmed Alma and Hermes declarations expose their conversation exporter on the Sources page with a one-click "Turn on daily review" action (owner-only on the Web with re-authentication; confirming a declaration alone registers nothing).

### Delivery, injection and plugins

- **Route delegation results back to the originating conversation (#641).** Delegation completion deliveries now carry `origin_session` (recorded from `--session` on `apa delegate`, `dispatch`, and `--mention`), with opt-in routing (`routeDelegationToOrigin` / `route_delegation_to_origin`, default `false`) in the bundled Alma and Hermes plugins.
- **Closed XML push and wake blocks (`BREAKING`).** Reminders, decisions, briefs, and health notices pushed into main sessions now render as `<apa-push …>…</apa-push>`, and wakes as `<apa-wake …>…</apa-wake>`, with inner tag-like sequences escaped.
- **Harness plugin developer docs.** Added `plugins/README.md` and expanded Appendix A (`§A.1`, `§A.7.10`) with standard plugin settings, `--session` / `origin_session` contracts, and failure-handling guidelines.

### Upgrade notes

- Ledger structure bumps from version 20 to 21 (backward-incompatible downgrade: take a ledger snapshot before upgrading).
- Re-run the Alma / Hermes plugin `install.sh` (or upgrade) so the conversation exporter is linked into `~/.local/bin` and the updated declaration/wake code is active.
- If you customized standing instructions in "Settings › What Agents are told" or overrode `wake.md`, update `[APA ...]` push/wake references to `<apa-push>` / `<apa-wake>` or switch back to following the built-in.

## 0.2.8

Compared with 0.2.7:

### Injection and plugins

- **Closed XML content wrappers (`BREAKING`).** Every injected material block now renders as a closed XML element (`<apa-context>`, `<apa-followup item="…">`, `<apa-child-item>`, `<apa-resume>`) carrying the material-not-instructions notice in its `note` attribute, with tag-like `<apa-…` sequences inside the content escaped to `&lt;`. Follow-up messages carry their item id in the tag attribute instead of a separate header line, and `materials.json` / source-original headers carry the plain notice sentence without brackets. Built-in `injection` pack bumped to `1.1.0`. The bundled Alma and Hermes plugins strip both the new XML blocks and older bracketed blocks from captured turns.

### Schedules and executors

- **Cross-host task-type schedules (`run-task-remote-schedule`).** Scheduled task runs (briefs, weekly reviews, routines, goal rounds) can now execute on authorized executors on other machines without sending local APA credentials. The kernel packs the task instruction, material catalog, per-section material (within a 64 KB shared budget), and project guideline into the start prompt and writes back the returned structured report. Templates whose output revises materials stay local, and task runs now enforce the project's allowed-executors list (`task_refused`). Built-in `background-run` pack bumped to `2.2.0`.
- **Selection-preview flag renamed (`BREAKING`).** `GET /executors?delegated=true` is now `GET /executors?cross_host=true`, and `apa executors --delegated` is now `apa executors --cross-host`.

### Upgrade notes

- No ledger structure change (still version 20) and no migration.
- Update the installed Alma / Hermes plugin together with the binary so conversation capture strips the new `<apa-…>` wrapper blocks.
- Scripts that preview cross-host executors with `--delegated` or `delegated=true` should switch to `--cross-host` or `cross_host=true`.

## 0.2.7

Compared with 0.2.6:

### Agents and guidelines

- **Project guideline inline cap raised to 64 KB, with file handoff for remote runs.** Inline project guidelines injected into runs now allow up to 64 KB (previously 32 KB). When a remote run's guideline still exceeds the cap, the kernel writes the full text to `guideline.md` in the run directory and passes its path and byte length in the prompt instead of truncating or omitting it.

### Web UI

- **Consistent overdue highlighting across Today, Items, Projects, and Detail views.** Open items planned before today are now highlighted with the same overdue emphasis as deadline-overdue items across the Today page (including narrow viewports where the past-due planned label was previously hidden), item lists, project views, and item details, matching the Calendar view's overdue count.

### Upgrade notes

- No ledger structure change (still version 20) and no migration.

## 0.2.6

Compared with 0.2.5. Version 0.2.5 was never published as a GitHub Release, so 0.2.6 includes every change listed under 0.2.5 below, plus the following fixes.

### Diagnostics

- **`apa source backlog list` works for external keys.** `GET /source-events/backlog` now follows the read gate: an external key lists only the sources it was granted, each event trimmed to its level, and never chat-capture events; a source that was not granted is refused with 403. Before, every external key got 403, so `apa source backlog list` failed for keys carried over by the upgrade.

### Hermes plugin

- **The end-to-end wrapper driver binds the default context.** The test stand-in for the host now binds the plugin context the way the host does, so plugin settings are read through `ctx.get_config` as in a real gateway. No change for installed plugins.

### Retention

- **The next retention cleanup is no longer pushed back a day.** The next run time is taken when the startup cleanup begins, as in the loop, so a clock that moves past 04:10 during the cleanup no longer skips the whole day.

### Upgrade notes

- No ledger structure change (still version 20) and no migration. See the 0.2.5 section for the other upgrade notes.

## 0.2.5

Compared with 0.2.4:

### Agents and delegation

- **Reminders for your next chat reach only your main session.** When "Main session ID" is set on the Executors page, deliveries set to come up in the next chat are carried only into that conversation; a scheduled task or one-off thread of the same Agent no longer reads them first, which used to count them as delivered or use up the one carry after they fell back to Web. Nothing changes without a main session ID.
- **Hand-backs rejected without an item stop alerting after 24 hours.** A rejected report that names no item (for example an unattached `delegate.dispatch`) used to keep its alert red forever; it now clears after the usual 24-hour stale period. Item-bound rejections clear as before.
- **Closing a parent item drops its unfinished delegations.** When an item moves into `done` or `dropped`, every unfinished delegation item beneath it, at any depth, is dropped in the same step with the reason "parent item ended", and running dispatches end with it.
- **The verification gate on hand-backs is removed.** The `delegation-verify` pack, its `verify_gate` judgment and the `verify_delegation` question are gone: a parent whose delegated items have all finished already goes to you for acceptance, so the extra check duplicated it.

### Hermes plugin

- **The `apa` plugin runs with a tighter footprint.** Every `apa` child process gets a minimal environment (`PATH`, `HOME`, `APA_HOME`, locale, `TZ`, `TMPDIR`, certificate variables only), requests that carry the key never follow redirects, the capture directory is per Hermes profile (`<Hermes home>/apa-capture`), and `read_file` refuses files that hold secrets (`.env*`, private keys, credential files).

### Diagnostics

- **The backlog list and the health count agree.** `apa source backlog list` now reads the backlog across all sources, including chat-capture events, through the new `GET /source-events/backlog`, so it matches the unjudged count on the health view.

### Upgrade notes

- No ledger structure change (still version 20) and no migration.
- **Removed: the delegation verification gate.** Nothing is rewritten: the old `delegation-verify/event_rules/verify-report` rule state stays in the ledger but is no longer listed or run (`PATCH /rules/{id}/mode` on it returns 404), and old `rule.observed` events, `verify_gate` judgment records and `verify_delegation` questions still read, shown with the raw id or generic wording. If you relied on the extra check before a parent went to review, review the delegated results at the parent's acceptance step instead.
- Hermes plugin: `APA_HERMES_CAPTURE_DIR` and `APA_RECEIPT_LOG` are no longer read (capture state is always under the Hermes home of the hook's profile; the receipt log is always `<APA_HOME>/hermes-receipt.log`). `apa` children no longer inherit `APA_URL`, `APA_TOKEN` or other gateway variables. Reinstall the plugin and restart the Hermes gateway after upgrading.
- Report-rejection alerts without an item older than 24 hours disappear on the first read after the upgrade. Delegations left open under an already ended parent are not changed.

## 0.2.4

Compared with 0.2.3:

### Inbound and judgment

- **A direct @ in a chat goes straight to the urgent queue.** A source rule may now declare `urgent: true` (only with `then: proposed`); its events enter the queue as urgent without a model request, even while models are paused or no outbound scope is chosen. The built-in rule `chat-mention` does this for `chat.mention`: every chat source emits it for a direct mention of you or your Agent (not @all), so a short "please take a look" is no longer dropped or left in the batch by the judge.
- **`feishu-source` recognizes direct mentions.** It reads the bot's own id once per pull (a failure is reported on stderr and the pull goes on) and emits `chat.mention` for messages that mention the bot or an id or name listed in the new keys `mention_ids` / `mention_names`, and `chat.message` otherwise.
- **Short replies carry the message they answer.** A reply that did not attach to an item carries the first earlier event of the same source that shares a correlation key as `reply_to` (sender, time, up to 300 characters, within the chosen outbound scope), with a criteria note on the first question, so "fixed" or "done" is judged against the original message.
- **Group chats share in-flight items across senders.** For chat sources, the in-flight items given to the judge and listed in the batch prompt come from every event of the same source and conversation, regardless of sender or correlation keys.

### Performance and storage

- **Pages open faster.** Reads use a pool of read-only connections beside the single writer, hot reads go through new indexes, responses over 1 KiB are gzip-compressed and Web assets are cached; trails and replays leave step payloads out unless asked for, list reads can leave bodies out, and the item page reads each resource once.
- **The ledger stops growing without bound.** Finished source fetches and idempotency records expire after 7 days, reusable model results after 14, run directories default to 7 days, sources without their own term purge ignored originals after 7 days and other handled ones after 30, ignored events leave the search index, and `apa backup create` and `update.sh` keep the newest 5 backups.

### Upgrade notes

- **Ledger structure version 20** (indexes only; no table, column or row is changed). An older binary cannot open the upgraded ledger: roll back only with the pre-upgrade snapshot.
- The first purge after the upgrade (at start) applies the new retention terms, and the first search sync removes ignored events from the index. Older backups beyond the newest 5 in `<APA_HOME>/backups/` are removed by the next `apa backup create` or upgrade.
- New `item.updated` / `item.phase_changed` events leave an unchanged `body` and `summary` out of `before` and list them in `unchanged`; stored events are not rewritten.
- `chat.mention` from any chat source now skips the model and is queued as urgent. A custom chat script that used `chat.mention` for notes to yourself or new conversations should emit `chat.window` for those, or override the rule with a same-name pack. Details are in B.6 of `docs/appendix-b-api-cli.md`.

## 0.2.3

Compared with 0.2.2:

### Inbound and judgment

- **A direct @ in a group or private chat now counts as urgent.** The second question of the source judge ("urgent or not") treats a message that mentions you or your Agent directly and asks you to look, review, reply or help as urgent, even without a same-day deadline, so it no longer waits in the 60-minute batch. The question itself now asks about direct mentions as well as handling within today.
- **The urgency criteria are editable.** Settings › Source handling has a new "Urgency: criteria" card next to question 1's, with the same built-in / custom / follow-built-in-again behaviour; the question-1 card is renamed "Worth handling: criteria". The setting is stored as the optional `urgent_prompt` field of `source_pipeline`; empty follows the built-in text.

### Packaging and operations

- **Release packages ship each source's documentation.** `sources/*/README*.md` is copied into the package next to the prebuilt source programs (for example `sources/feishu/README.md` and `README.zh-CN.md`), listed in `SHA256SUMS` and checked by package verification.
- **`deploy/launchd/update.sh` waits for the restart to settle.** It now waits until the new process holds the ledger and the ledger reads back before taking the "after" snapshot, retries a read that hits `SQLITE_CANTOPEN`, and always prints the pid, version, comparison and rollback command before reporting a failure.

### Upgrade notes

- No ledger structure change and no migration. `urgent_prompt` is additive; older policy versions read it as empty and follow the built-in text. Because the built-in urgency text changed, the first second-question judgment per event after the upgrade does not reuse cached answers.

## 0.2.2

Compared with 0.2.1:

### Sources

- **Read Feishu / Lark group chats.** A new bundled pull program, `feishu-source`, reads the groups a Feishu or Lark application (bot) is a member of through the official `lark-cli`, as the bot identity, in the source's own configuration directory (one source, one directory, one application, nothing shared with another tool). One event per message (`chat.message`), with the group, message, thread and sender identifiers kept in the event, so an answer can be sent to the original message later, after you agree. Ordinary group messages and quoted replies are covered; a reply inside a topic thread is read only as far as the group message listing returns it. Images, files, audio, video and cards arrive as a placeholder marked `partial`; media is not fetched. It is a read-only program: answering a message is a `lark-cli` call the main session makes after you confirm, not a write-back from APA. It is registered like `github-source` (`source_type: chat`) and is in the bundled list of every release package (Appendix D.10 of `docs/appendix-d-adapters.md`).
- **A setup guide for it, step by step.** `sources/feishu/README.md` (English) and `README.zh-CN.md` (Chinese) cover installing `lark-cli` (including downloading the official release when npm has no registry access), putting `feishu-source` on the service's `PATH`, the registration command, the QR-code authorization and the macOS keychain, the developer-console steps (bot capability, application-identity permissions, publishing a version), adding the bot to a group, the self-check commands, an example of answering as the bot, and a troubleshooting table — including platform error `230027` (a scope ticked but not published) and the fact that the first run only seeds the cursor and does not backfill the history.
- The bundled inbound-triage pack handles `chat.message` events (process, attach on update), so a quoted reply no longer replaces the item the original message created.

### Upgrade notes

- No ledger structure change, no migration, no new command or route: existing configuration files, registrations and data keep working. A host that wants the new source adds `feishu-source` to the service's `PATH` and registers it; nothing else changes.

## 0.2.1

Compared with 0.2.0:

### Agents and identity

- **Native Alma plugin.** Alma is supported as a harness with parity to the Hermes plugin: plugin-market manifest, install script (the macOS update script switches the plugin link on upgrade), conversation capture that keeps only the user's input, a wake delivery mode chosen explicitly in the plugin settings, an opt-in prompt hint that prefers `apa delegate` for coding work, and receipts that record only real dispatches carrying a handle.
- **One Hermes plugin.** The seven Hermes plugins are merged into a single self-contained `apa` plugin; its launch declaration uses a stable link so upgrades no longer change it.
- **No identity through environment variables.** Keys come only from key files (`--as` > `APA_AGENT` > default login). `APA_URL` / `APA_TOKEN` are refused, background runs write the ledger with their owning Agent's own key, and `apa doctor` flags missing keys and says which Agent's key a default login used.
- Native sub-agents no longer capture automatically; the standing instructions guide the Agent to record its own work, and now include a "close the loop in APA" line.
- The main session ID is a setting; the harness is identified by the key binding.
- `apa executors declaration migrate` hands executors from one declaration to another without losing ids, handles or overrides.

### Calendar and sources

- **External calendar subscriptions.** The new `ics-source` program pulls subscribed calendars, a new source handling mode "calendar only" puts events on the calendar without creating items, `source.pull` fetches immediately, and `GET /calendar/events` serves the calendar. `ics_allow_cidrs` lets the host allow specific networks (fake-IP or internal subscriptions).
- The Web calendar page is redesigned around subscriptions; week and month cells keep readable titles.
- Mail: blank lines inside a header no longer truncate it.

### Items and inbound

- **Items can become goals** with periodic follow-up (the `goal` capability pack, with CLI, API and Web).
- Suggestions already in flight for the same conversation are carried into screening and batch handling, and attaching to an existing item no longer swallows the new object's own actions.
- Delegation receipts that name a PR already registered by another item are stored normally; delegation reports are written to the owning item's discussion; delegation briefs carry the parent item's information.
- Attention quiets only external channel deliveries.

### Website and docs

- The product homepage and guides default to English, with new SEO/GEO groundwork and comparison pages; the README (English and Chinese) is restructured and agent-first, with a workbench demo.
- New guides for agents: an install guide, a Hermes plugin setup page and a harness integration checklist.

### Upgrade notes

- Agents must use key files; remove `APA_URL` / `APA_TOKEN` from agent environments and issue keys in Settings › Agents (details in [docs/appendix-b-api-cli.md](docs/appendix-b-api-cli.md) §B.6).
- Hermes users: the seven plugins are replaced by one `apa` plugin; the update script switches an existing link.

## 0.2.0

The first public release. Compared with 0.1.1:

### Language

- **English by default.** A new `language` key in `config.yaml` (`en`, the default, or `zh`) selects the language of everything APA writes for people and agents: notifications, briefs and reviews, text injected into harness sessions, questions and options, refusal reasons, and the built-in capability pack prompts. The Chinese originals are unchanged and are used with `language: zh`; English versions of the built-in packs live in `packs/i18n/en/`.
- The Web UI is available in English and Chinese, chosen per browser (Settings › General, or the login page); it follows the browser language by default.
- The CLI's commands, output keys, error codes and `why`/`next` hints are in English.
- **Upgrading an existing Chinese deployment:** add `language: zh` to `config.yaml` before restarting, and set `APA_LANG=zh` for the Telegram channel ext, to keep Chinese.

### Inbound and judgment

- Separate judge and generate model endpoints, a probability-judgment protocol with uncertainty bands and conservative defaults, judgment records, spot checks, and backlog release with a daily cap.
- Structured built-in rules for code hosting, mail, calendar and reminders; per-source handling modes (process, remind only, create items directly) and outbound scopes that control what may be sent to a model.
- Source originals are stored in full; conversation capture, follow-up messages and correlation keys attach later messages to existing items.

### Workbench

- A Web workbench: Today, items with a list and a board view, projects, proposals, decisions, calendar and time slots, item discussions with replies and @-mentions of executors, global search, and a ⌘K jump palette.
- Briefs and reviews out of the box, routines, follow-up steps and stale checks.
- Materials and project guidelines, rendered into `AGENTS.md` and imported back on drift.
- The Web console shares the product homepage's design language (paper-and-ink colours and fonts, serif headings, pill buttons, ringed cards, a night sidebar), defined once as tokens in `web/src/app/styles.css`.

### Agents and executors

- Executors can be handed from one declaration to another without removing them: `apa executors declaration migrate <from> --to <to>` keeps each executor's id, handle, overrides and project lists, `--dry-run` shows what would move and what blocks it, and the same command the other way round moves them back. Confirming a declaration that lists executors another declaration still holds no longer fails; those wait for the move.
- "Who does the work" is always an executor: delegations, rules, source processing, schedules and @-mentions all pick an executor, and every background run is launched the same way. Runs can be stopped, steered while running, and survive kernel restarts.
- Ending an item (done or dropped) stops the queued and running Agent runs on it and its child items; reports that arrive after the item ended are kept in its trail instead of being refused, and ended items do not wake executors.
- Source handling takes one chat conversation that arrived in several batches as one: queued batches of the same conversation join the batch being handled, and earlier ones that were only mentioned are listed with it (look-back in Settings › Source handling, 24 hours by default). An Agent must give its own reason to ignore or mention a source event, and the trail shows the Agent and its reason instead of "ignored by the owner".
- Permission cards decide what each agent may do on the user's behalf; actions taken for the user are visible and can be undone.
- Usage accounting per run, model and executor.
- Inside an Agent run, an explicit `APA_URL` that points to a different APA instance than the run's context is refused (exit code 2) instead of being silently overridden; run such commands with `env -u APA_RUN_CONTEXT`.
- Work a harness dispatched itself no longer stays "running" forever: the kernel reconciles every tracked dispatch at startup and periodically, asking the harness by handle when its declaration has `headless.check`, and closing what it cannot confirm within the run time limit.

### Channels and operations

- Connections and channels (built-in push and a Telegram ext), quiet hours and daily limits.
- `apa doctor`, `apa backup`, upgrade snapshots, release packages with a version (`apa version`) that include `LICENSE` and `THIRD_PARTY_NOTICES`, and the macOS launchd update script.

### Contract changes

Changes to existing APIs, CLI commands, events and data, with migration notes, are listed in [docs/appendix-b-api-cli.md](docs/appendix-b-api-cli.md) §B.6.

## 0.1.1

Early preview (2026-11). See the `v0.1.1` tag.

## 0.1.0

Early preview (2026-11). See the `v0.1.0` tag.
