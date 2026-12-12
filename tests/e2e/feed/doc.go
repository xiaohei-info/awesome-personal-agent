// Package feed is the main-flow end-to-end acceptance of interests and the feed (W30, Decision 140; main document
// §6.3, §7.3, §7.4, §9.3, §16.5), behind the build tag e2e (see *_test.go). It runs the real apa binary
// (-tags apa_testclock) with the test clock, the judge endpoint double and the headless double acc-feed-stub
// (STUB_HARNESS in a feed or brief mode, the executor of the feed and brief schedules; the shared environment is
// tests/e2e/feed/feedkit). No real account, model or web request is used; Web steps call the same HTTP API as the Web
// pages (signed-in session and CSRF). The failure paths, notice gates and interest discovery are in tests/e2e/feedgates;
// this package is in smoke.txt.
//
//   - TestInterestLifecycle: propose → accept to open (expiry 14 days) → renewal and its grouping → expiry to done
//     (interest_expired) → revival → stop → no revival of a stopped one by an Agent; the duplicate check and the
//     autonomy row owner.accept.proposal (default card 23, Full auto into "Decided for you").
//   - TestFeedResearch: 7 open interests researched as batches of 3, 3 and 1 by relay, the interests material (only id,
//     title, focus, avoid and earlier articles, no body), editions on the Feed page, one notice per batch, the 20-hour
//     cooldown (rule.skipped), dedup by normalized link the next day, the brief's feed section (an article in one brief
//     only), and editions not pushed.
//
// Coverage boundaries: the delivery gates, link normalization and every result check are covered case by case by the
// kernel tests (kernel/attention/feed_test.go, kernel/agents/task/feed_test.go, kernel/inbound/discovery_test.go,
// kernel/items/interest_test.go); this package checks that they hold through the real binary, scheduler, run launch and
// HTTP API. Executors on another machine (cross-host research) are covered by TestFeedOnAnotherMachine in
// kernel/agents/task/feed_test.go.
package feed
