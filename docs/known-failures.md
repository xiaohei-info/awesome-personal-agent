# Known failures list (e2e)

**At release time only new failures outside this list block; entries on the list must be cleaned up regularly. The list is not a dumping ground.**

This list only takes failures that have already been characterized: it states the symptom, the reproduction command, the basis for the characterization, whether it blocks release, the handling status, and the corresponding commits. Entries characterized as a "real bug" are recorded only, without code changes; the suggested fix is written in the entry. Once a stale assertion or an environment problem is fixed, the status changes to "Fixed" and the entry is kept for one release cycle, after which the whole entry is deleted.

## Preparation before reproducing

e2e starts a real `apa serve`, so the Web must be built first (the CI `e2e-smoke` job does the same), and the `sqlite3` CLI must be installed (used for ledger assertions):

```sh
npm --prefix web ci && npm --prefix web run build
```

The two browser steps in `tests/e2e/workbench` are skipped when the machine has no `ego-browser`; to force browser failures to surface on a CI-style machine, set `APA_E2E_REQUIRE_BROWSER=1`.

Steps within the same `TestFlow*` depend on one another, so you cannot run just one of them: `-run 'TestFlowX/ACT-…'` skips the preceding steps, and later assertions get no data. Run at test-case granularity, for example:

```sh
go test -tags e2e -count=1 -timeout 15m -run 'TestFlowWebWorkbench$' ./tests/e2e/workbench/
go test -tags e2e -count=1 -timeout 15m -run 'TestFlowSourceMail$' ./tests/e2e/sourcesv2/
go test -tags e2e -count=1 -timeout 20m -run 'TestFlowCapture$|TestFlowInboundPipeline$|TestFlowTriageFailure$' ./tests/e2e/inbound/
```

## New e2e packages must have a TestMain

Every test package that uses `tests/e2e/baseline` (`New`, `Setup`, `StartServe` and so on) must have a TestMain that calls `baseline.Run` (possibly through a wrapper in that package):

```go
func TestMain(m *testing.M) { os.Exit(baseline.Run(m)) }
```

When the test process ends abnormally, baseline relies on a watcher process to clean up `apa serve` and the temporary directories. The watcher is another copy of the same test binary, and it only knows it is the watcher when started through `baseline.Run`. Without a TestMain, `baseline.New` fails immediately with a hint to add one and does not start the watcher; the `e2e-testmain` rule of `go run ./tools/redline` catches this early in CI. There is at most one level of watcher: a process carrying the watcher marker exits as soon as it enters the test flow, and a watcher marker inherited from the environment (whose value is not the parent process pid) is refused with exit code 2.

## Overview

| Test case | Characterization | Blocks release | Status |
|---|---|---|---|
| `tests/e2e/workbench` `TestFlowWebWorkbench/ACT-WBN-03` | Stale assertion | No | Fixed (`8d525e43`) |
| `tests/e2e/sourcesv2` `TestFlowSourceMail/ACT-MAIL-04` | Flaky assertion (timing-dependent) | No | Fixed (`8d525e43`) |
| `tests/e2e/inbound` `TestFlowCapture/ACT-CAP-01` | Stale assertion | No | Fixed (`8d525e43`) |
| `tests/e2e/inbound` `TestFlowInboundPipeline/ACT-INP-08` | Stale assertion | No | Fixed (`8d525e43`) |
| `tests/e2e/inbound` `TestFlowTriageFailure/ACT-TRI-02` (including the same spot in ACT-TRI-07) | Stale assertion | No | Fixed (`8d525e43`) |
| `tests/e2e/workbench` `TestFlowWebWorkbench/ACT-WBN-16` | First two assertions stale (`8d525e43`), the rest a real bug (`1a8f717d`) | No | Fixed (`8d525e43`, `1a8f717d`) |
| `tests/e2e/agents` `TestFlowOutcallProc/ACT-OUT-06`; `tests/e2e/mapping` `TestInheritedFlows/flow-outcall-limits` (see entry 7) | Stale assertion | No | Fixed (`e20864242`) |
| `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth` steps "Produce: outcall timeout" and "Long runs and short tasks queue separately" (see entry 8) | Stale assertion | No | Fixed (`e20864242`) |
| `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth/ACT-HLT-01`, `ACT-HLT-02` (see entry 9) | Flaky assertion (timing-dependent) | No | Fixed (`d8085e45c`) |
| `tests/e2e/followup` `TestFlowHealthWarnings/ACT-HLT-06` (see entry 10) | Flaky assertion (timing-dependent) | No | Fixed (`d4c33da02`) |
| `tests/e2e/bgguards` `TestFlowBgGuards/ACT-BGG-05` (see entry 11) | Test isolation (depends on time of day) | No | Fixed (`b359aa4e0`) |
| `tests/e2e/ops` `TestFlowPurge/ACT-PRG-01`; `tests/e2e/materials` `TestOpsFlows/flow-purge` (see entry 12) | Stale assertion | No | Fixed (`0d22b9df0`) |
| `tests/e2e/ops` `TestFlowRetention/*/ACT-RET-01`, `ACT-RET-02`; `tests/e2e/materials` `flow-retention` (see entry 13) | Stale assertion | No | Fixed (`802ba9463`, `b26f131e4`, `d880f8433`, `bcda9fdb4`) |
| `tests/e2e/upgrade` `TestSchema8Upgrade/ACT-S8-01` (see entry 14) | Stale assertion | No | Fixed (`fdf60c821`) |
| `tests/e2e/ledger` `TestFlowBootstrap/ACT-BOOT-03`, `ACT-BOOT-05` (see entry 15) | Stale assertion | No | Fixed (`8848a1600`, `dbc7d583e`) |
| `tests/e2e/inbound` `TestFlowCapture/ACT-CAP-06`, `TestFlowInboundPipeline/ACT-INP-10` (see entry 16) | Stale assertion (model test-double crosstalk) | No | Fixed (`9e3a6aa95`) |
| `tests/e2e/extractalign` `TestFlowExtractAlign/ACT-XAL-04`, `ACT-XAL-06` (see entry 17) | Stale assertion | No | Fixed (`4ce8b3fae`) |
| `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth` step "Long runs and short tasks queue separately"; `tests/e2e/agents` `TestFlowGuidelineDraft/ACT-DRF-04`; `tests/e2e/automation` `TestFlowRoutine/ACT-RTN-02` (see entry 18) | Test isolation (depends on time of day) | No | Fixed (`ec4acf532`, `1db9ac5fb`) |
| `tests/e2e/automation` `TestFlowDigestAlert/ACT-DGA-15` (see entry 19) | Flaky assertion (test-double race) | No | Fixed (`1db9ac5fb`) |
| `tests/e2e/channel` `TestCHP11ExtCheck` (see entry 20) | Flaky assertion (timing-dependent) | No | Not fixed |
| `tests/e2e/judgment` `TestFlowJudgmentRecord/ACT-JRC-06`, `ACT-JRC-21`; `tests/e2e/outbound` `TestOutboundScope/ACT-OBD-14` (see entry 21) | Flaky assertion (timing-dependent) | No | Not fixed |
| `tests/e2e/agents` `TestFlowDelegateRecover/ACT-DLG-03`; `tests/e2e/workbench` `TestFlowWebWorkbench/ACT-WBN-16` (see entry 22) | Environment problem (reproduces only on local macOS; main fails the same way) | No | Not fixed |
| `tests/e2e/webhook` `TestFlowWebhook/ACT-HOOK-09`; `tests/e2e/agents` `TestFlowDelegateRecover/ACT-DLG-06` (see entry 23) | To be characterized (the base fails the same way) | No | Not fixed |
| `tests/crash/flow` `TestFlowCrashDrill/settle-capacity/before` (see entry 24) | Real bug (found by the V1 crash drill) | Yes for the flow 2.0 gate G2; skipped unless `APA_CRASH_STRICT=1` | Not fixed |

## Details

### 1. `TestFlowWebWorkbench/ACT-WBN-03` Markdown rendering in item details: list item text

- **Reproduce**: `go test -tags e2e -count=1 -timeout 15m -run 'TestFlowWebWorkbench$' ./tests/e2e/workbench/` (needs `ego-browser`).
- **Symptom**: `workbench_test.go:103: list item = [Leave Friday\nAirline], expected [Leave Friday]`. The body is `## Itinerary` / `- Leave Friday` / `[Airline](https://example.com)`, with the link line directly after the list item and no blank line in between.
- **Characterization**: Stale assertion. In CommonMark this line is a lazy continuation of that list item, and it renders as `<li>Leave Friday<br>Airline</li>` (`remark-breaks` turns soft line breaks into `<br>`), so the list item's `textContent` is "Leave Friday", a line break, then "Airline". The front end `web/src/app/ui/Markdown.tsx` (formerly `web/src/features/items/Markdown.tsx`) does nothing wrong; the Web unit test for the same body (`web/src/features/items/items-edit.test.tsx`) has always asserted this structure, and the e2e expectation was simply not updated when the link line was added later.
- **Blocks release**: No.
- **Handling**: Fixed. The expectation now uses the real text, and the test case explains why the link is inside the list item. Neither the body nor the rendering implementation was changed.

### 2. `TestFlowSourceMail/ACT-MAIL-04` Tool not installed: other sources keep running

- **Reproduce**: `go test -tags e2e -count=1 -timeout 15m -run 'TestFlowSourceMail$' ./tests/e2e/sourcesv2/`.
- **Symptom**: `mail_test.go:142: other sources should keep running`. Within the short window in which `src_mail` fails, `stats.runs` of `src_other` did not increase.
- **Characterization**: Flaky assertion (timing-dependent), not a product defect. Reproducing with added logs shows that `src_other` does keep running (`runs` goes from 0 to 1 and the cursor advances to `c1`); its schedule tick just does not fall in the same second as the mail source failure. The original assertion compared the counts right after the mail failure, a window shorter than the other source's next tick. Both sources go through the short queue of `proc` (`max_short_subprocesses` defaults to 2) and do not block each other.
- **Blocks release**: No.
- **Handling**: Fixed. The test now waits for the other source to run once more on its next tick (`k.until`) instead of comparing counts on the spot; the assertions that the mail source fails, that its cursor does not move, and on authentication or configuration failure are unchanged.

### 3. `TestFlowCapture/ACT-CAP-01` No capture when off by default

- **Reproduce**: `go test -tags e2e -count=1 -timeout 20m -run 'TestFlowCapture$' ./tests/e2e/inbound/`.
- **Symptom**: `capture_test.go:84: should return 200 {captured:false, reason}: 200 {Captured:true Reason:}`.
- **Characterization**: Stale assertion. Chat capture is now on by default: new projects get `Capture: true`, and the startup migration `SeedCapture` turns it on for each existing project (the project field table in §6.5, the default-value change in §16.5). The test name and expectation were still at "off by default".
- **Blocks release**: No.
- **Handling**: Fixed. The step is now "No capture after turning off the project's capture": it first sets the project's `capture` to false through the Web, then asserts that nothing is captured and that the reason is `capture_disabled`; the next step turns it back on as before, so later steps are unaffected.

### 4. `TestFlowInboundPipeline/ACT-INP-08` A drafting failure does not block: the proposal's project

- **Reproduce**: Same as above (`-run 'TestFlowInboundPipeline$'`).
- **Symptom**: `pipeline_test.go:206: project = prj_inbox, expected ` (empty).
- **Characterization**: Stale assertion. Items other than `brief`/`routine` with no project specified now land in the built-in Inbox automatically (Decision 92, §6.5).
- **Blocks release**: No.
- **Handling**: Fixed. The expectation is now `prj_inbox`.

### 5. `TestFlowTriageFailure/ACT-TRI-02` Manually turning into a proposal: the proposal's project

- **Reproduce**: Same as above (`-run 'TestFlowTriageFailure$'`).
- **Symptom**: `triage_test.go:131: project = prj_inbox, expected ` (empty). ACT-TRI-07 (`triage_test.go:264`) is the same spot; it did not run because the previous step failed.
- **Characterization**: Stale assertion, for the same reason as entry 4 (the built-in Inbox fallback).
- **Blocks release**: No.
- **Handling**: Fixed. Both expectations are now `prj_inbox`.

### 6. `TestFlowWebWorkbench/ACT-WBN-16` Page-by-page walkthrough at 360 pixels wide

This entry was not among the original five: because ACT-WBN-03 before it kept failing, this step had never been executed on the main line. Going through it found three problems; the first two are stale assertions and fixed, the third is a real bug and only recorded.

- **Reproduce**: The same test case as entry 1 (`ego-browser` + 360×780 device emulation).

**6a. Batch button not found (fixed)**: `page.waitForSelector timed out: loc=role:button[name='按推荐处理']` (the "Handle as recommended" button). The button's accessible name includes the count ("Handle as recommended, 12"), and `name=` with quotes in `loc=role:` is an exact match; only `name*=` is a substring match. It now searches by substring.

**6b. Stale group headings on the Today page (fixed)**: `Today page groups = [Needs you, Today (1)], expected [Planned today or earlier (0), Due today (1), For you to decide (1), Stale (0)]`. Following UI design §5, the Today page was changed to "Needs you / Handed back by Agents / Today (n) / Reminders (n)": planned today or earlier and due today were merged into "Today", and stale items sit in a collapsed `details` (not a `main section h2`). The expectation now asserts "Today (n)" and (when something is waiting for your decision) "Needs you" based on the counts from `/v1/today`.

**6c. Horizontal overflow on the Today and Items pages at 360 pixels (fixed, `1a8f717d`)**: `page today scrollWidth = 401, exceeds 360`, `page items scrollWidth = 401`, `these pages have controls beyond the viewport at 360 width: [today(1 control beyond the viewport) items(12 controls beyond the viewport)]`. Measurement showed that the inline action button group is what widens the page: five buttons in `.act-row > .actions` (Plan time 69 + Hand to an Agent 97 + Done 55 + Add progress 69 + More 55, plus four 6px gaps, 369px in total), while at 360 width `main` has 16px padding on each side, leaving only 328px.

  - **Root cause**: In the phone breakpoint (`@media (max-width: 820px)`) of `web/src/app/styles.css`, `.act-row > .actions { flex-wrap: nowrap }` and the buttons have `white-space: nowrap`; the comment says "the four quick actions on the row ... fill one line side by side and are not put into 'More'". `RowActions` later gained a fifth button, "More" (`web/src/features/items/RowActions.tsx`); with five instead of four the row no longer fits, and the 41px overflow widens the whole page. The Today page (`TodayRow`) and the item list share this set of row actions, so both pages overflow.
  - **Impact**: At 360 pixels wide, the Today page and the item list scroll horizontally, which contradicts UI design §4.1/§web-ui ("every page is readable and operable at 360 width, with no horizontal scrolling"); desktop and tablet widths are unaffected, and touch operation itself still works.
  - **Handling**: Fixed (`1a8f717d`). As the user specified, on narrow screens (`≤ 820px`) the primary actions ("Plan time", "Done") stay directly visible and the secondary actions ("Hand to an Agent", "Add progress", "Delete…") move into a "More" pop-up menu (`role="menu"`, with Arrow/Home/End/Esc keyboard support, closing on an outside click, 44px touch height); wide desktop screens keep the original five-button layout. `ACT-WBN-16` also gained assertions for the 360px boundary with the "More" menu open and for closing it with Esc. Rerunning `TestFlowWebWorkbench`, all 17 sub-steps pass, all 14 pages have a `scrollWidth` of `360`, and there are no other assertion problems.

### 7. `tests/e2e/agents` `TestFlowOutcallProc/ACT-OUT-06`; `tests/e2e/mapping` `TestInheritedFlows/flow-outcall-limits`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the packages of `TestFlowOutcallProc` (`tests/e2e/agents`) and `TestInheritedFlows` (`tests/e2e/mapping`).
- **Symptom**: `outcall_test.go:529: wait timed out (1m30s): Run timed out`
- **Characterization**: Stale assertion. The time limit of task-type runs comes from the policy `background_run_timeout_sec` (default 4 hours); the template `timeout` no longer applies (`f18efed04`).
- **Blocks release**: No.
- **Handling**: Fixed (`e20864242`). After the timeout, the test clock is moved past the default limit, and the old assumption that "under 20 seconds is too early" was removed.

### 8. `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth` steps "Produce: outcall timeout" and "Long runs and short tasks queue separately"

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the packages of `TestFlowHealth` (both packages).
- **Symptom**: `outcall timeout enters the health view (still absent after waiting 1m0s)`; while a suspended run holds the only long-run slot, the next step cannot reach "1 running, 2 queued".
- **Characterization**: Stale assertion. Same cause as entry 7.
- **Blocks release**: No.
- **Handling**: Fixed (`e20864242`). The policy time limit is temporarily set to its minimum of 900 seconds, the clock is moved 901 seconds, and then the limit is set back to the default.

### 9. `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth/ACT-HLT-01`, `ACT-HLT-02`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the packages of `TestFlowHealth` (both packages).
- **Symptom**: `signal unjudged_backlog should show as abnormal with a reason … OK:true Count:0`
- **Characterization**: Flaky assertion (timing-dependent). After the test clock moves past the re-judge backoff, the kernel re-judges the backlog (§9.3), and events being re-judged briefly return to pending; once the earlier steps were fixed the whole flow became faster, and reading the signal happened to fall into this window.
- **Blocks release**: No.
- **Handling**: Fixed (`d8085e45c`). Before reading the signal, the test waits for the unjudged backlog to settle back.

### 10. `tests/e2e/followup` `TestFlowHealthWarnings/ACT-HLT-06`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestFlowHealthWarnings`.
- **Symptom**: `health_test.go: clock_lag recovers after 65 minutes (still absent after waiting 30s)`
- **Characterization**: Flaky assertion (timing-dependent). The `health.alert` audit records at failure time show that every round newly recorded a lag of about 5.5–7.5 minutes: the test moves the clock 4 minutes every 300 milliseconds, while the clock-change notification of the test build (`clock.Changed()`) is a single channel with a buffer of one, and since `6735903d7` the retention cleanup also receives from it; when it takes the notification, the clock loop waits for the 1-second tick, and several clock moves merge into one scan. In release builds this channel is always nil, so they are unaffected.
- **Blocks release**: No.
- **Handling**: Fixed (`d4c33da02`). The clock-move step is now 1.5 seconds. Changing the test build's notification to a broadcast would be code in the product directories and was not done this time.

### 11. `tests/e2e/bgguards` `TestFlowBgGuards/ACT-BGG-05`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestFlowBgGuards`.
- **Symptom**: `guards_test.go: wait timed out (20s): running`
- **Characterization**: Test isolation (depends on time of day). The run list at failure time shows that after moving the clock 4 hours there is an extra running task-type run (a schedule that came due, with the test double in suspend mode); it holds the only long-run slot set by `ACT-BGG-03b`, and this step's run stays queued. Whether the clock passes a scheduled time depends on when the test runs.
- **Blocks release**: No.
- **Handling**: Fixed (`b359aa4e0`). At the end of `ACT-BGG-03b`, the default slots are restored and the kernel is restarted.

### 12. `tests/e2e/ops` `TestFlowPurge/ACT-PRG-01`; `tests/e2e/materials` `TestOpsFlows/flow-purge`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the packages of `TestFlowPurge` (`tests/e2e/ops`) and `TestOpsFlows` (`tests/e2e/materials`).
- **Symptom**: `purge_test.go:113: open …/host/serve.sock: no such device or address`
- **Characterization**: Stale assertion. Since `77d4344c2` the data directory contains a unix socket, and the search helper reads every file one by one.
- **Blocks release**: No.
- **Handling**: Fixed (`0d22b9df0`). Non-regular files are skipped.

### 13. `tests/e2e/ops` `TestFlowRetention/*/ACT-RET-01`, `ACT-RET-02`; `tests/e2e/materials` `flow-retention`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the packages of `TestFlowRetention` (`tests/e2e/ops`) and `TestOpsFlows` (`tests/e2e/materials`).
- **Symptom**: `retention_test.go: expired request bodies are cleaned up (still absent after waiting 1m40s)`
- **Characterization**: Stale assertion. Cleanup changed to once at startup plus daily at 04:10, and the default retention of run directories changed from 14 days to 30 days (`6735903d7`). `ACT-RET-02` had never been reached before: after the clock moves, the brief that comes due also starts a task-type run, so identifying runs by count finds one too many.
- **Blocks release**: No.
- **Handling**: Fixed (`802ba9463`, `b26f131e4`, `d880f8433`, `bcda9fdb4`). `ACT-RET-01` restarts the kernel after moving the ledger time; `ACT-RET-02` moves the test clock past 04:10 and identifies this step's run by its prompt template.

### 14. `tests/e2e/upgrade` `TestSchema8Upgrade/ACT-S8-01`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestSchema8Upgrade`.
- **Symptom**: `apa version schema.ledger = 10, expected 9`
- **Characterization**: Stale assertion. `13aa41570` introduced ledger schema version 10.
- **Blocks release**: No.
- **Handling**: Fixed (`fdf60c821`). The expected value is taken from the latest version in the migration registry.

### 15. `tests/e2e/ledger` `TestFlowBootstrap/ACT-BOOT-03`, `ACT-BOOT-05`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestFlowBootstrap`.
- **Symptom**: `the Web bundle has no page "决策待办"` (the old "Decision queue" page title); after fixing that, `create item: 23 … tier_closed` surfaced
- **Characterization**: Stale assertion. The page title changed with the terminology revision (`2017557d3`, `f8290308f`); a key not assigned to an Agent can only organize, and `apa guide` writes exit code 20 as `hard line` (Decision 84).
- **Blocks release**: No.
- **Handling**: Fixed (`8848a1600`, `dbc7d583e`). The check uses the current title; the test creates an item awaiting confirmation instead; the exit-code description was brought up to date.

### 16. `tests/e2e/inbound` `TestFlowCapture/ACT-CAP-06`, `TestFlowInboundPipeline/ACT-INP-10`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestFlowCapture` and `TestFlowInboundPipeline` (`tests/e2e/inbound`).
- **Symptom**: `disposition = proposed, expected ignored`; `the structured input of the drafting request should contain a candidate list including T2`
- **Characterization**: Stale assertion (model test-double crosstalk). Since `29a5a0328`, requests carry `active_proposals` (including titles from earlier steps), and the model test double matches on the first substring hit.
- **Blocks release**: No.
- **Handling**: Fixed (`9e3a6aa95`). The match strings now use content that appears only in this event's body.

### 17. `tests/e2e/extractalign` `TestFlowExtractAlign/ACT-XAL-04`, `ACT-XAL-06`

- **Reproduce**: Following "Preparation before reproducing" above, run the whole test case in the package of `TestFlowExtractAlign` (`tests/e2e/extractalign`).
- **Symptom**: `a project outside the list should be dropped, got "prj_inbox"`; `never saw: chat increment triggers a pre-screening request`
- **Characterization**: Stale assertion. The built-in Inbox fallback (`13aa41570`); the pre-screening question was reworded (`29a5a0328`).
- **Blocks release**: No.
- **Handling**: Fixed (`4ce8b3fae`). The expectation is now `prj_inbox`; the pre-screening request is identified by the beginning of its question.

### 18. Default schedules coming due while a test case runs

- **Test cases**: `tests/e2e/followup`, `tests/e2e/ops` `TestFlowHealth` step "Long runs and short tasks queue separately"; `TestFlowGuidelineDraft/ACT-DRF-04`; `TestFlowRoutine/ACT-RTN-02`.
- **Reproduce**: Run the corresponding whole test case at a time when the kernel clock (real time plus the test-clock offset) crosses 08:30 on a weekday (local time zone; UTC in CI) during the run; runs 45782997702, 45783003732.
- **Symptom**: `long runs: 1 running, 2 queued… (still absent after waiting 1m0s)`; `no new runs = 2, expected 1`; `MODEL_LOG shows model requests on the routine execution path` (item title `brief 2026-11-26 08:30`).
- **Characterization**: Test isolation. The out-of-the-box default schedules (brief `30 8 * * 1-5`, weekly review `30 17 * * 5`, §7.3) are enabled in every acceptance environment; when they come due they add task-type runs, brief items and model requests. Moving the default brief so that it comes due in the middle of a test run reproduces all three (run 45787011945); under the same conditions with the default schedules paused, they pass (run 45787097461).
- **Blocks release**: No.
- **Handling**: Fixed (`ec4acf532`, `1db9ac5fb`). `baseline.Env.IssueCredentials` pauses the default schedules, and test cases that test schedules create their own instances; `TestDefaultSchedulesPaused` moves the clock past one week to verify this, then re-enables them and verifies the reverse. Environments not created through `IssueCredentials` still keep the default schedules.

### 19. `TestFlowDigestAlert/ACT-DGA-15` reads a run record that is not fully written

- **Reproduce**: Run `TestFlowDigestAlert` (`tests/e2e/automation`); intermittent; run 45787097461.
- **Symptom**: `digestalert_test.go:377: not the expected JSON: unexpected end of JSON input`
- **Characterization**: Flaky assertion (test-double race). The test double `accharness` creates the record directory first and writes `materials.json` afterwards, and the test reads the file as soon as it sees the directory.
- **Blocks release**: No.
- **Handling**: Fixed (`1db9ac5fb`). The input is written into a temporary directory whose name starts with a dot and then renamed as a whole, and `RunRecords` skips directories starting with a dot.

### 20. The answer check of `tests/e2e/channel` `TestCHP11ExtCheck`

- **Reproduce**: `go test -tags e2e -count=1 -timeout 20m -run 'TestCHP11ExtCheck$' ./tests/e2e/channel/`; intermittent when the local load is 45–60 (on 2026-11-29, 2 of 5 runs on the same commit failed; both runs on the base `739d348a0` passed).
- **Symptom**: `ext_test.go:79: the Telegram ext self-check should pass entirely`; the `answer` check reports `answer ref does not match the acked external_ref` or `no answer was forwarded (timed out after 25s)`, and the other four checks pass.
- **Characterization**: Flaky assertion (timing-dependent). `apa ext check` starts a mock kernel (`cli/ext/check.go`), unrelated to the ledger and the outcall invoker; the answer check must finish the fake Telegram's polling, button press and forwarding within `--timeout 25`, and when the machine is very busy it times out, or forwards before the ack has settled so the ref does not match. The failing commit did not touch `cli/ext`, `ext/telegram` or their test doubles.
- **Blocks release**: No.
- **Handling**: Not fixed. Suggestion: widen the test's `--timeout`, or have the mock kernel wait for the ack to settle when an answer arrives before the ack, instead of immediately judging it a mismatch.

### 21. Retention cleanup and automatic re-judging under high load

- **Reproduce**: With local load at 45–60, run the whole group `go test -tags e2e -count=1 -timeout 60m $(.github/e2e/pkgs.sh full-2)`; intermittent; rerunning `-run 'TestFlowJudgmentRecord$|TestOutboundScope$'` alone passes (2026-11-29, same commit).
- **Symptom**: `flow_helpers_test.go:153: judgment record … still readable after the retention period` (followed by ACT-JRC-21 `config.yaml should not still contain judgment_retention_days`); `outbound_test.go:282: OBD-RSS-1 was not re-judged automatically`.
- **Characterization**: Flaky assertion (timing-dependent). Both places wait a fixed duration for a background loop (retention cleanup, backlog re-judging in the maintenance loop) to complete one round; when other e2e groups run on the same machine at the same time, one round takes longer than the wait. The base and this commit both pass when run alone.
- **Blocks release**: No.
- **Handling**: Not fixed. Suggestion: wait for the event showing that the cleanup or re-judge has happened, instead of a fixed duration.

### 22. Two that also fail on main on local macOS

- **Reproduce**: `go test -tags e2e -count=1 -timeout 20m -run 'TestFlowDelegateRecover/ACT-DLG-0[23]' ./tests/e2e/agents/`; `go test -tags e2e -count=1 -timeout 20m -run 'TestFlowWebWorkbench$' ./tests/e2e/workbench/` (needs `ego-browser`). On 2026-11-29 both fail on main at `a2b390fa6` and `739d348a0` and on the commits on top of them.
- **Symptom**: `delegate_test.go:96: project context should contain "acc-work", got: ` (`apa context --format inject` outputs nothing in the checkout directory); `workbench_test.go:463: ego-browser script failed … page.waitForSelector timed out after 10000ms: loc=role:button[name='写进展']` (the "Add progress" button).
- **Characterization**: Environment problem, unrelated to the commit under test. On the CI Linux machines the former passes and the latter is skipped because there is no `ego-browser`; only the local machine exposes them. The former is presumably caused by the temporary directory going through the `/var` → `/private/var` symlink on macOS, so the checkout directory does not match the project registration (not confirmed); in the latter, the browser walkthrough script still looks for the "Add progress" button on the Today page.
- **Blocks release**: No.
- **Handling**: Not fixed. For the former, check path normalization of the checkout directory; for the latter, update the walkthrough script to the Today page's current inline actions.

### 23. Two that also fail on the diagnosis batch's base

- **Reproduce**: `go test -tags e2e -count=1 -timeout 30m -run 'TestFlowWebhook$' ./tests/e2e/webhook/`; `python3 -m pytest -q -p no:cacheprovider plugins/hermes/tests/receipt/` (this is what ACT-DLG-06 calls). On 2026-11-29 they fail the same way on `fe14e97ea` of `feat/diagnosis-trail-20261129` (the former) and on `739d348a0` (the latter), and reproduce reliably even under low load.
- **Symptom**: `webhook_test.go:690: wait timed out (converted event enters the proposal stream)` (the inbound record is already `processed` and the event converted, but it did not enter the proposal stream within 90 seconds); 2 tests including `test_receipt_live.py::test_flow_delegate_recover_subagent_stop_and_terminal_executor_are_captured` fail (`ValueError: not enough values to unpack`).
- **Characterization**: Unrelated to the commit under test; cause not investigated. The former appeared after the diagnosis batch merged the dispatch change (`item-agent-toggle`); the latter is a live-machine gate that requires Hermes installed locally and is skipped in CI.
- **Blocks release**: No (the smoke and full groups in CI are judged on Linux runners; the former needs confirming there).
- **Handling**: Not fixed. The owner of the diagnosis batch checks the former; the latter is checked against the current local version of Hermes for the live-machine gate.

### 24. A run settled by the outcall invoker but not recorded by background is lost after a restart

- **Reproduce**: `APA_CRASH_STRICT=1 APA_CRASH_COUNT=3 go test -tags e2e -count=1 -run 'TestFlowCrashDrill/settle-capacity/before' ./tests/crash/flow/`; intermittent (on 2026-12-19, 1 of 3 runs): it fails when the run's process has already exited when the kernel is killed.
- **Symptom**: `did not see within 1m30s: the plan materialized and u1 held`; the unit flow stays `open` at `implement` with its turn `open` (turn 1) and nothing in flight, and no new run, wait or question follows.
- **Characterization**: Real bug. When a background run's process ends, the outcall invoker settles it (`proc.Settle`: `outcall_run` to a terminal state) in one transaction, then background records the end (`background.record`: `run.finished`, the delegation record) in another. The fault kills the kernel between the two. On restart `proc.Dispatcher.Recover` only reconciles runs still `running`, so this run is never handed to `background.Settle` again: no `run.finished`, so the flow engine never gets the run's end signal, and the turn waits for a run that is gone (§6.14 item 24, one wake guarantee per unfinished flow, does not hold). Any background run can hit it, not only capacity: the drill reaches it at the capacity settlement because that is a fault point.
- **Blocks release**: Yes for the flow 2.0 release gate G2 (V1, blueprint §8.4); the owner decides whether it is fixed before that release. The default runs (PR CI, release workflow) skip this one combination and still run the other 20.
- **Handling**: Not fixed. Suggestion: at startup, also hand to background the runs settled in `outcall_run` whose end background has not recorded (no `run.finished` for the run id; the `background_run` row can carry a finished mark so the check is an index lookup), or record the run's end in the same transaction as `proc.Settle`.

## Maintenance conventions

- A new entry must have: the test case path and name, the reproduction command, the failure symptom (the key assertion text verbatim), the characterization (real bug / stale assertion / environment problem) and its basis, whether it blocks release, and the handling status and commits.
- For entries characterized as a stale assertion or an environment problem, once the test or environment is fixed, change the status to "Fixed", keep the entry for one release cycle, then delete it; a real bug is likewise deleted once fixed.
- Do not write "don't feel like fixing it for now" as an entry; either fix it or change the stated position in the relevant design section.
