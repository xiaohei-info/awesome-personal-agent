# Engineering norms

The detailed engineering rules behind the one-line summaries in [`AGENTS.md`](../AGENTS.md) ("Performance, tests and cleanup"). `AGENTS.md` keeps the binding minimum; this page gives the full rule, its reasons and examples. When the two differ, fix the difference in the same change; neither may be read as loosening the other. The design documents still come first (order of authority in [README](README.md)).

## 1. Performance and storage

These rules keep the system from slowing down or filling the disk as data grows. Apply them whenever you add storage, a query, an interface or a web page.

- **Write little; process data always has a lifecycle (including checking the disk before a backup).** Do not write a log row when the state did not change, and do not store an unchanged large body twice in before/after snapshots. All high-frequency or process data (periodic polls, heartbeats, raw payloads of ignored events, caches, temporary run directories, backups) gets its retention period and automatic rotation when its table or file is first created; "never cleaned up" needs a written reason. Business truth and noisy process data may be cleaned up separately. **Before any operation that produces backup data or backup code (upgrade, release, configuration change, ledger migration), check the free disk space on the target machine first; if there are too many old backups or space is tight, delete the old ones first, keeping the latest 1–2 safe backups, and only then create the new one. Never let backups only accumulate until the disk is full.**
- **Separate reads from writes; hot queries must hit an index.** The embedded database runs in WAL mode; reads go through a separate pool of read-only connections and writes through a single write channel; never serialize all reads behind one global lock. Frequent filter and sort conditions must have a matching composite, partial or expression index; no full scans of large tables, no unindexed JSON extraction and no cross-table N+1. Push filtering and aggregation down into SQL instead of loading the whole history into memory to filter or count.
- **Interfaces and the CLI return the minimum by default.** Lists return summary fields only; bodies, raw payloads and full traces are fetched on demand through an explicit parameter (opt-in). When only a number is needed, offer a light count or summary endpoint instead of pulling a full list for a few numbers. A frequently read aggregate endpoint may keep a short-lived server-side snapshot (invalidated on write); hot paths do not block synchronously on outcalls, and heavy computation runs offline. The CLI fetches summaries by default, runs independent requests concurrently and avoids needless child processes.
- **Compress and cache transfers; web refreshes do not pile up.** Text and JSON responses (≥ 1 KB) are gzip-compressed when the client supports it and carry `Vary` (SSE and streams are skipped). Hashed static assets get a long `immutable` cache; `index.html` gets `no-store`. Web refreshes must be re-entry safe (in-flight de-duplication), components share the same data within a short window, background tabs pause non-essential polling and catch up when they come back, and collapsed sections request their data only when expanded; the first screen does not prefetch them.
- **Verify on large samples to prevent regressions.** A new or changed query or interface over event streams, logs, lists or statistics is not accepted on a dozen test rows. Before submitting, check with `EXPLAIN QUERY PLAN` that there is no `SCAN` of a large table and no `USE TEMP B-TREE`, and confirm time and size on a realistic or scaled-up sample.

## 2. Test suite speed and concurrency

These rules keep unit and integration tests from getting slower with every iteration and dragging down the feedback loop. Apply them whenever you add or change tests and fixtures.

- **A controllable clock and event wake-ups instead of real `sleep`.** Time-driven logic such as timeouts, retries, back-off, cool-downs, TTLs and heartbeats is driven by an injected controllable clock (fake clock, manual ticking) or an explicit synchronization signal (channel, condition, event); never wait on the real wall clock with `sleep` (a parameterized matrix multiplies the cost). When a real OS timing path must be tested, keep the wait very short and state why.
- **Local fakes and heavy fixtures start and stop fast.** Local fake HTTP, WS or RPC services started inside tests shut down with a very short poll or an immediate wake-up instead of waiting out a slow default poll; start and stop cost per test case stays in milliseconds; stateless fakes and heavy fixtures are preferably shared per package or suite and reset between cases.
- **Parallel-safe by default, using all cores.** Test suites support multi-core execution by default (for example Go `t.Parallel()` / `go test -parallel`, web worker parallelism, Python `pytest -n auto`). Each case uses its own temporary directory, a dynamic port (`127.0.0.1:0`) and isolated state; no fixed ports, no shared mutable global singletons and no dependence on execution order.
- **Budget time by layer; isolate slow tests explicitly.** Tests are layered by cost (pure-logic unit tests / module integration / smoke e2e / full regression); the everyday unit suite stays within minutes. Cases that cannot get down to seconds, or that depend on external systems or long sampling, are explicitly tagged or put in a separate package so they do not slow ordinary PR checks.
- **Keep test time regressions visible.** When you change a fixture or add a large batch of parameterized cases, look at the distribution of the slowest cases (for example `go test -v`, `pytest --durations=20`). A single unit test that takes more than about a second must be checked for idle waits, shutdown polling or needless serialization, so test time does not creep up unnoticed.

## 3. Retiring old logic: no technical debt left behind

These rules keep historical code and unmaintained branches from piling up. Apply them in refactors, when one approach replaces another, and when a requirement is closed.

- **Retire the old approach in the same batch.** When a new approach or refactor replaces old logic, the old code, modules, configuration items, routes, web pages and components, and dead switches that no longer serve a purpose are deleted in the same batch (or in an explicitly adjacent retirement step). Nothing is kept "just in case" or merely commented out.
- **No lingering shadow or dual-track states.** No old and new tracks running side by side, shadow branches or allowlist special cases without a clear removal date; contracts between back end and front end switch over in one go, with no compatibility layers or redundant forwarding that nobody calls.
- **Existing data stays compatible only through ignoring on read or a one-time migration.** When an old configuration item or column is removed, keep existing deployments working by ignoring unknown keys on deserialization or by an idempotent one-time migration; never keep a whole set of old business logic in the codebase just to stay compatible with old data.
- **Clean up documents, tests and rules in the same change.** When old logic is deleted, its old unit tests, fake fixtures, rule entries and document references go in the same batch; no tests that exercise dead code and no outdated documents pointing at retired capabilities.
- **List what to delete before you start; search for leftovers before you merge.** Before a refactor or large change, list what this change deletes alongside it; before merging, search the whole repository for references and confirm there are no orphaned functions, dead branches, unreferenced constants or orphaned files.

## 4. Test suite quality: restraint over coverage

These rules keep the suite small, readable and trustworthy. Apply them whenever you add or change tests; speed and concurrency are covered in section 2.

- **Test the contract, not the implementation.** Cover the external contract (API, CLI, event payloads, invariants), the core main paths and the failure paths that really occur (bad input, outcall failure, unknown result, concurrency). Do not assert on private functions, internal call order or intermediate structures; a refactor that keeps behavior must not break tests.
- **One purpose per test.** Each test has its own assertion purpose. Merge cases that differ only cosmetically into a table; delete a case whose failure would point to the same cause as another.
- **No over-defensive or hair-splitting tests.** Do not test scenarios the design already rules out, internal invariants that a lower layer guarantees, or imagined extremes with no known failure behind them. Do not write coverage-driven tests, and do not use mocks beyond isolating external boundaries.
- **A test that is fragile or hard to read is a defect.** If a test needs heavy setup, many mocks or exact internal wording to pass, simplify the code under test or the test, or delete it.

## 5. Architecture and design: clear boundaries, reuse, contained complexity

These rules keep the design simple and open to change. Apply them when you add a module, an abstraction, an extension point or a dependency.

- **Clear boundaries.** Each module has one reason to exist, a narrow interface and a direction of dependency that matches the layering in the design; a change to one requirement touches a predictable, small set of places.
- **Simple, elegant, extensible.** Prefer the plainest design that meets today's proven need and leaves room to grow through data, declarations and plug-in points, not through speculative frameworks.
- **Reuse before building.** Look first for an existing module, library or tool in this repository and in the ecosystem; do not reinvent a wheel. Write down why when you build your own (see also the dependency rules in `AGENTS.md`).
- **Separate what changes from what does not.** Name the stable core (invariants, contracts, the ledger model) and the parts that vary (sources, channels, harnesses, packs, policies). Put the varying parts behind declarative data or plug-ins; keep the stable core free of their names and details.
- **Find where complexity lands and contain it.** For each feature, identify where the system's complexity concentrates (state machines, permission checks, scheduling, format conversion), and handle it in one place with a clear interface. Do not spread it as repeated special cases across callers, and do not hide it behind a layer that only forwards.

## 6. Flow and cross-host delivery: postmortem measures (2026-12-19, owner-approved)

These rules come from the Flow 2.0 postmortem. M2, M3 and M4 are binding; M1 and M5 are trial review checklist items. `solution-design.md` §20.4 lists the release gates that enforce them.

### M2. Cross-host zero-key is a fixed check axis

An executor on another host has no APA key and cannot read the ledger. Every flow change is checked against that, not only against a turn on the APA host.

- **Red line.** Cross-host templates (`packs/**/prompts/*remote*.md`), the step-turn protocol of a pack that declares playbooks, and every step brief a playbook references must not name a ledger-reading `apa` command or its tool form: `apa item show|list|thread|body|messages`, `apa material show|get|list`, `apa project show|list|repos`, `apa flow show|list|obligations|units|budget`, `apa context`, `apa search`, `apa why`, `apa pending`. The stateless, offline `apa flow validate-turn` is allowed. Templates point at the sections and companion files of the turn; where a full text lives elsewhere, the kernel renders the pointer for the turn's host. Enforced by `tools/redline` (rule `crosshost-ledger-read`).
- **Target-scale unit test.** A cross-host turn at 500 units, 2000 obligations and a 200 KB focus material keeps every argv element under 128 KiB and writes every companion file whole (`plan-units.json`, `obligations.json`, `prior-findings.json`, `report-schema.json`, `validation-context.json` and the focus material), with `spec.flow` within `MaxSpecBytes` (`kernel/proactive/flow/crosshost_scale_test.go`).
- **Change scope includes the plugins.** A change to a flow or workspace convention (file names, placeholders, branch names, what a turn reads where) lists `plugins/*` in its scope and changes them in the same change. One convention has one implementation: a wrapper reuses the kernel's rule instead of keeping a second copy of it.

### M3. Review findings are disposed of before implementation starts

Every finding ID of a design or plan review is marked in a disposition ledger as **fixed**, **moved to WU-n** or **won't fix (owner confirmed)** before implementation starts. An unmarked finding blocks the start; "won't fix" without the owner's confirmation is not a disposition.

### M4. Test doubles must not be stronger than the real executors

- Cross-host end-to-end tests run the real wrapper code (`paseo-apa`) with zero APA keys or tokens: no `APA_URL`, no `APA_TOKEN`, no key file, and a stub `apa` that fails the test if called.
- Example outputs in prompts, and recorded outputs of real models, pass the real validator (`ValidateOffline` and the pack schemas), not a looser copy of it.
- Fixtures do not do production's job. A test does not pre-create what production must create (an integration branch, a worktree, a companion file); it starts from the state production starts from. Invariant assertions are written independently and do not call the predicate under test.
- Rework tests cover a partial fix: some blockers fixed, the remaining blocker reported again, and what the flow does then.
- A test that asserts a hard limit (a size, a count, a cap) is paired with a test at the target scale the limit is meant to allow.

### Trial review checklist (M1, M5)

- **M1. Equivalence matrix with evidence.** A change that claims "behaves the same as before" (a refactor, a new launch path, local versus cross-host) brings a matrix whose every row cites the runtime invariant it keeps and its evidence as `file:function` or a test name, plus a section for the implicit guarantees the platform gave before (environment, keys, working directory, argv limits, file visibility).
- **M5. Field acceptance and target-load sizing before large flows.** Before a large flow (many units, long material, several hosts) runs on real work, its sizes are checked against the limits at the expected load, and the path is accepted once on a real machine at a smaller scale.
