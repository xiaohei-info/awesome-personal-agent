// Package feedgates is the end-to-end acceptance of the failure paths and gates of interests and the feed (W30,
// Decision 140; main document §7.3, §7.4, §9.3), behind the build tag e2e (see *_test.go): the real apa binary
// (-tags apa_testclock) with the test clock, the judge endpoint double, acc-feed-stub (tests/e2e/feed/feedkit) and
// acc-discover, a shell script that is the source handling executor: it turns each event of a source batch into a
// proposal, and in a discovery run proposes one interest per listed group, citing the group's sample events. No real
// account, model or web request is used. The main flow is in tests/e2e/feed.
//
//   - TestFeedFailures: an invalid result drops the edition with feed_result_invalid and asks nothing, three batches
//     without progress stop relaying with feed_drain_stopped, an all-unable result records feed_research_unable.
//   - TestFeedNoticeGates: quiet hours hold a notice and release it after, a stopped interest's held notice is withdrawn,
//     the daily limit leaves a notice as Web unread, a blocked topic publishes the article without a notice.
//   - TestInterestDiscovery: the 28-day window across days (3 mails on one day start nothing, 3 over 2 days start one
//     run), samples across days, the write checks (duplicate_interest, excluded_topic, evidence_insufficient,
//     slots_full) and no open interest from a discovery run, a group shown once, full slots start no run, the discovery
//     switch off and on again the same day, no remind_only source in the window, and GET/PUT /settings/interests.
//
// Coverage boundaries: the delivery gates, link normalization and every result check are covered case by case by the
// kernel tests (kernel/attention/feed_test.go, kernel/agents/task/feed_test.go, kernel/inbound/discovery_test.go,
// kernel/items/interest_test.go); this package checks that they hold through the real binary, scheduler, run launch and
// HTTP API. Executors on another machine (cross-host research) are covered by TestFeedOnAnotherMachine in
// kernel/agents/task/feed_test.go; import-flagged events and outbound-none sources by TestDiscoveryWindowExclusions in
// kernel/inbound/discovery_test.go.
package feedgates
