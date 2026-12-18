package inbound

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Interest discovery (main document §9.3, W30, Decisions 140, 144, 147): a second daily target on the source handling
// line, and the one place interests are found in both the external sources and the conversations. Once a day at the
// daily review's start time the kernel reads, read-only and outside any batch transaction, the qualifying source events
// and the conversation windows the daily review has claimed over the last 14 days. External events are counted by
// deterministic keys; the run starts when some group is newly over the line (3 events on 2 days) and the discovery
// slots are not full. Conversation windows are not counted: the run starts when a window was recorded since the last
// successful run, and the Agent reads the windows of the last 14 days itself, clusters them by topic, renews or revives
// an interest they mention again, and proposes new ones. The run is one run of inbound-triage/discover-interests on the
// source handling executor. It proposes interests with item.create, whose write checks are in Items
// (items.checkInterestProposal, with Evidence below). Source batches and their prompts do not change.
const (
	// DiscoveryTarget is the run target of interest discovery: its own in-flight marker, beside the source batch and
	// the daily review, and not counted toward daily_batch_limit.
	DiscoveryTarget = "interest_discovery"
	// DiscoveryTemplate is the task template of interest discovery in the built-in inbound-triage pack.
	DiscoveryTemplate = "discover-interests"

	feedPack         = "feed" // discovery runs only while the feed is on (an enabled instance of this pack)
	overCount        = 3      // a group is over the line with at least overCount events ...
	overDays         = 2      // ... on at least overDays distinct days
	discoveryGroups  = 20     // groups in one run, earliest crossing first
	discoverySample  = 3      // sample event ids per group
	discoveryWindows = 200    // conversation windows target in one run, newest first (all windows since the last run are always included)
)

// reading is how a reader sees source events for discovery: the sources by id. Discovery deliberately does not apply
// the §14.6 forwarding allowlist here (Decision 140): that allowlist governs messages relayed to the owner on someone
// else's behalf, not metadata and sample ids a background run that already reads these sources is shown; whether a
// source's events are read at all is still governed by its handling mode and outbound scope below. Discovery and its
// write checks use this one predicate.
type reading struct {
	srcs map[string]domain.Source
}

func newReading(tx *store.Tx) (reading, error) {
	list, err := registry.List(tx)
	if err != nil {
		return reading{}, err
	}
	r := reading{srcs: make(map[string]domain.Source, len(list))}
	for _, s := range list {
		r.srcs[s.ID] = s
	}
	return r, nil
}

// qualifies reports whether a handled event (runner.HandledEvent) counts for discovery at the window [from, until]:
// it occurred within it, its source still exists, is not remind_only or calendar_only and has no outbound scope none.
func (r reading) qualifies(e runner.HandledEvent, from, until time.Time) bool {
	src, ok := r.srcs[e.SourceID]
	switch {
	case !ok, e.OccurredAt.Before(from), e.OccurredAt.After(until):
		return false
	case src.HandlingMode == domain.HandlingRemindOnly, src.HandlingMode == domain.HandlingCalendarOnly:
		return false
	case src.Outbound.Local == registry.ScopeNone, src.Outbound.External != nil && *src.Outbound.External == registry.ScopeNone:
		return false
	}
	return true
}

// Evidence is the evidence check of a discovery candidate (items.Evidence): every cited event qualifies within the
// window before now, and the citation holds at least one conversation window (the owner's own conversations need no
// recurrence line) or at least overCount distinct events on at least overDays distinct days.
func Evidence(tx *store.Tx, c command.Caller, ids []string, now time.Time) (bool, error) {
	_ = c // kept for the Evidence signature (items.Evidence); discovery's reading no longer varies by caller
	ids = uniq(ids)
	if len(ids) == 0 {
		return false, nil
	}
	r, err := newReading(tx)
	if err != nil {
		return false, err
	}
	evs, err := runner.HandledByID(tx, ids)
	if err != nil || len(evs) != len(ids) {
		return false, err // a cited id that is not a handled source event does not qualify
	}
	from := now.Add(-items.DiscoveryWindow)
	days, window := map[string]bool{}, false
	for _, e := range evs {
		if !r.qualifies(e, from, now) {
			return false, nil
		}
		days[localDay(e.OccurredAt)] = true
		window = window || e.Type == domain.ConversationWindow
	}
	return window || (len(ids) >= overCount && len(days) >= overDays), nil
}

func uniq(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func localDay(t time.Time) string { return t.In(time.Local).Format(time.DateOnly) }

// group is one deterministic group of qualifying events in the current window, in recording order.
type group struct {
	key      string
	evs      []runner.HandledEvent
	days     int
	crossing time.Time // when, in the current window, it reached the line
}

// Group key kinds, most specific first: a group whose events are exactly those of a more specific one is left out.
var groupKinds = []string{"thread", "list", "subject", "sender", "domain", "source"}

// groupKeys are the keys an event is counted under; each is scoped by the source.
func groupKeys(e runner.HandledEvent) map[string]string {
	if e.Type == domain.ConversationWindow {
		return nil // windows are not counted: the Agent clusters them by topic itself (recentWindows)
	}
	keys := map[string]string{"source": "source=" + e.SourceID}
	scoped := func(kind, v string) {
		if v = strings.TrimSpace(v); v != "" {
			keys[kind] = kind + "=" + e.SourceID + "/" + v
		}
	}
	for _, k := range e.CorrelationKeys { // a conversation, a thread or a calendar series
		if k = strings.TrimSpace(k); k != "" && keys["thread"] == "" {
			scoped("thread", k)
		}
	}
	scoped("list", strings.ToLower(e.ListID))
	scoped("subject", subjectStem(e.Subject))
	sender := strings.ToLower(strings.TrimSpace(e.Sender))
	scoped("sender", sender)
	scoped("domain", senderDomain(sender))
	return keys
}

// replyPrefix matches the reply and forward prefixes mail clients put in front of a subject.
var replyPrefix = regexp.MustCompile(`(?i)^(\s*(re|fw|fwd|aw|wg|回复|答复|转发)\s*[:：])+`)

// subjectStem is the normalized subject a group is keyed by: reply and forward prefixes dropped, case folded, digits
// and punctuation turned into spaces (so numbered issues of one newsletter fall together); too short a stem is none.
func subjectStem(s string) string {
	s = replyPrefix.ReplaceAllString(s, "")
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	stem := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(stem) < 4 {
		return ""
	}
	return stem
}

// senderDomain is the domain of a mail-style sender ("name <a@b>" or "a@b"); empty for other senders.
func senderDomain(sender string) string {
	at := strings.LastIndexByte(sender, '@')
	if at < 0 {
		return ""
	}
	d := sender[at+1:]
	if end := strings.IndexAny(d, "> "); end >= 0 {
		d = d[:end]
	}
	return d
}

// over reports whether evs are over the line for the window ending at t: events recorded by t that occurred within
// [t - window, t] are at least overCount, on at least overDays days.
func over(evs []runner.HandledEvent, t time.Time) bool {
	n, days := 0, map[string]bool{}
	for _, e := range evs {
		if e.RecordedAt.After(t) || e.OccurredAt.After(t) || e.OccurredAt.Before(t.Add(-items.DiscoveryWindow)) {
			continue
		}
		n++
		days[localDay(e.OccurredAt)] = true
	}
	return n >= overCount && len(days) >= overDays
}

// newGroups are the groups newly over the line at now, earliest crossing first, at most discoveryGroups. last is the
// start of the last successful discovery run: a group that was already over the line then was shown to that run, so it
// is shown again only after it is no longer over the line at a later run's start, or once that run has left the window.
// evs are the handled events read from the window of last (or of now, without a recent last).
func newGroups(evs []runner.HandledEvent, r reading, now, last time.Time) []group {
	from, lastFrom := now.Add(-items.DiscoveryWindow), last.Add(-items.DiscoveryWindow)
	seen := !last.IsZero() && !last.Before(from)
	byKey := map[string][]runner.HandledEvent{}
	kinds := map[string]int{}
	for _, e := range evs {
		if !r.qualifies(e, from, now) && !(seen && r.qualifies(e, lastFrom, last)) {
			continue
		}
		for kind, k := range groupKeys(e) {
			byKey[k] = append(byKey[k], e)
			kinds[k] = slices.Index(groupKinds, kind)
		}
	}
	var out []group
	members := map[string]string{} // the event ids of a group already kept, so an identical less specific group is dropped
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return cmpInt(kinds[a], kinds[b], strings.Compare(a, b)) })
	for _, k := range keys {
		all := byKey[k]
		var cur []runner.HandledEvent
		for _, e := range all {
			if r.qualifies(e, from, now) {
				cur = append(cur, e)
			}
		}
		if !over(cur, now) || (seen && over(all, last)) {
			continue
		}
		ids := make([]string, len(cur))
		days := map[string]bool{}
		for i, e := range cur {
			ids[i] = e.ID
			days[localDay(e.OccurredAt)] = true
		}
		sig := strings.Join(ids, ",")
		if _, dup := members[sig]; dup {
			continue
		}
		members[sig] = k
		g := group{key: k, evs: cur, days: len(days)}
		for i := range cur {
			if over(cur[:i+1], cur[i].RecordedAt) {
				g.crossing = cur[i].RecordedAt
				break
			}
		}
		if g.crossing.IsZero() { // reached the line only as late events filled earlier days
			g.crossing = cur[len(cur)-1].RecordedAt
		}
		out = append(out, g)
	}
	slices.SortStableFunc(out, func(a, b group) int { return cmpInt(a.crossing.Compare(b.crossing), 0, strings.Compare(a.key, b.key)) })
	return out[:min(len(out), discoveryGroups)]
}

func cmpInt(a, b, tie int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return tie
}

// discoveryInput is what one discovery run is shown: the external groups newly over the line, the conversation windows
// of the last 14 days (metadata only, newest first), and whether a window was recorded since the last successful run.
type discoveryInput struct {
	groups  []group
	windows []runner.HandledEvent
	fresh   bool
}

// buildDiscoveryPrompt is the template body followed by what the kernel appends: the external groups (key, count, days,
// first and last time, sample ids), the conversation windows (id, time, session title), then the
// interestContextSection. It carries no event body and no conversation text.
func buildDiscoveryPrompt(base string, in discoveryInput, ins []items.Interest, blocked []string, slots int, now time.Time) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	b.WriteString(domain.T("\n\n## 新近反复出现的来源主题（仅元信息，请用 `apa source event <id>` 读样本）\n",
		"\n\n## Topics newly recurring in the sources (metadata only; read samples with `apa source event <id>`)\n"))
	if len(in.groups) == 0 {
		b.WriteString("-\n")
	}
	for i, g := range in.groups {
		first, last := g.evs[0].OccurredAt, g.evs[0].OccurredAt
		for _, e := range g.evs[1:] {
			if e.OccurredAt.Before(first) {
				first = e.OccurredAt
			}
			if e.OccurredAt.After(last) {
				last = e.OccurredAt
			}
		}
		fmt.Fprintf(&b, "%d. key=%s | events=%d | days=%d | first=%s | last=%s | samples=%s\n", i+1, g.key, len(g.evs), g.days,
			first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339), strings.Join(samples(g.evs), ", "))
	}
	b.WriteString(domain.T("\n## 近 14 天的会话窗口（id | 时间 | 会话标题，新的在前；用 `apa source event <id> --part messages` 读内容）\n",
		"\n## Conversation windows of the last 14 days (id | time | session title, newest first; read with `apa source event <id> --part messages`)\n"))
	if len(in.windows) == 0 {
		b.WriteString("-\n")
	}
	for _, e := range in.windows {
		title := strings.Join(strings.Fields(e.Subject), " ")
		if title == "" {
			title = "-"
		}
		fmt.Fprintf(&b, "- %s | %s | %s\n", e.ID, e.OccurredAt.UTC().Format(time.RFC3339), title)
	}
	b.WriteString(interestContextSection(ins, blocked, slots, now))
	return b.String()
}

// interestContextSection is the existing-interests, blocked-topics and slots-left block of the discovery prompt (§9.3):
// it lets the Agent avoid proposing an interest that already exists in any phase or is blocked, respect the discovery
// slots, and renew or revive an interest a conversation mentions again, without carrying any item body. can says what
// the Agent may do with an interest: renew an open one, revive one that expired within the discovery window, nothing
// otherwise (proposed, dismissed, stopped, or expired longer ago).
func interestContextSection(ins []items.Interest, blocked []string, slots int, now time.Time) string {
	var b strings.Builder
	b.WriteString(domain.T("\n## 已有的兴趣（任何阶段都不要再提同名的）\n", "\n## Existing interests (do not propose the same title in any phase)\n"))
	if len(ins) == 0 {
		b.WriteString("-\n")
	}
	for _, in := range ins {
		can := "none"
		switch {
		case in.Phase == domain.PhaseOpen:
			can = "renew"
		case in.Phase == domain.PhaseDone && !in.ExpiresAt.IsZero() && !in.ExpiresAt.Before(now.Add(-items.DiscoveryWindow)):
			can = "revive"
		}
		expires := "-"
		if !in.ExpiresAt.IsZero() {
			expires = in.ExpiresAt.UTC().Format(time.RFC3339)
		}
		focus := []rune(strings.Join(strings.Fields(in.Focus), " "))
		if len(focus) > 160 { // keeps the prompt short; the Agent reads the whole interest with apa item show
			focus = append(focus[:160], '…')
		}
		fmt.Fprintf(&b, "- %s | %s | phase=%s | expires_at=%s | can=%s | focus=%s\n", in.ID, strings.Join(strings.Fields(in.Title), " "), in.Phase, expires, can, string(focus))
	}
	fmt.Fprintf(&b, domain.T("\n## 续期到\n%s\n", "\n## Renew to\n%s\n"), now.Add(items.InterestLife).UTC().Format(time.RFC3339))
	b.WriteString(domain.T("\n## 屏蔽话题（永不提议）\n", "\n## Blocked topics (never propose)\n"))
	if len(blocked) == 0 {
		b.WriteString("-\n")
	}
	for _, t := range blocked {
		b.WriteString("- " + t + "\n")
	}
	fmt.Fprintf(&b, domain.T("\n## 本次名额\n本次最多新建 %d 条兴趣。\n", "\n## Slots\nCreate at most %d interests in this run.\n"), slots)
	return b.String()
}

// samples are the sample event ids of a group, newest first: the newest event, then the newest one on another local day,
// then the newest of the rest, up to discoverySample. Citing them is then enough for Evidence (overCount events on
// overDays days) even when all but one of the group's events fall on the same day.
func samples(evs []runner.HandledEvent) []string {
	newest := len(evs) - 1
	picked := []int{newest}
	for j := newest - 1; j >= 0; j-- {
		if localDay(evs[j].OccurredAt) != localDay(evs[newest].OccurredAt) {
			picked = append(picked, j)
			break
		}
	}
	for j := newest - 1; j >= 0 && len(picked) < discoverySample; j-- {
		if !slices.Contains(picked, j) {
			picked = append(picked, j)
		}
	}
	slices.SortFunc(picked, func(a, b int) int { return b - a })
	ids := make([]string, len(picked))
	for i, j := range picked {
		ids[i] = evs[j].ID
	}
	return ids
}

// tickDiscoveryLocked runs today's discovery check once the daily review's start time has passed (§9.3). The check is
// made once per start time (s.discovered, in memory: a restart checks once more); a run starts only when the feed and
// discovery are on, none is in flight or has started since the start time, the slots are not full and some group is
// newly over the line. The start time is recorded as checked only when the check is done: a run was launched or had
// started, the slots are full, or no group is newly over the line. While the feed or discovery is off nothing is
// recorded, so turning them on later the same day still checks; an executor that cannot start is alerted like the
// batch's, and it and a failed launch are checked again on the next tick. The caller holds s.batching.
func (s *Service) tickDiscoveryLocked(ctx context.Context) error {
	now := s.o.Now()
	var (
		pol    policy.Policy
		cut    time.Time
		ins    []items.Interest
		slots  int
		target executors.Target
		off    bool // the feed or discovery is off: nothing is checked, nothing recorded
		done   bool // a discovery run has already started since the start time
		wait   bool // checked again on the next tick: a run is in flight, or the executor cannot start
	)
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if _, pol, err = policy.Current(tx); err != nil {
			return err
		}
		if cut = pol.DailyReview.Cut(now); cut.Equal(s.discovered) {
			return nil
		}
		on, err := feedOn(tx)
		if err != nil {
			return err
		}
		if off = !on || !pol.InterestSettings().Discover; off {
			return nil
		}
		if wait, err = proc.InFlight(tx, DiscoveryTarget); err != nil || wait {
			return err
		}
		n, err := proc.CountTargetSince(tx, DiscoveryTarget, cut)
		if err != nil {
			return err
		}
		if done = n > 0; done {
			return nil
		}
		id, source := executors.Pick(pol, executors.Selection{Runner: executors.RunnerSourceBatch})
		if target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerSourceBatch, Host: s.o.Batch.Host}); err != nil {
			return err
		}
		if wait = target.Reason != ""; wait {
			return nil
		}
		if ins, err = items.Interests(tx); err != nil {
			return err
		}
		slots = items.SlotsLeft(ins, now)
		return nil
	}); err != nil {
		return err
	}
	switch {
	case cut.Equal(s.discovered), off:
		return nil
	case wait && target.Reason != "":
		return s.alertBlocked(ctx, DiscoveryTarget, target.Reason, now)
	case wait:
		return nil
	case done:
		s.discovered = cut
		return nil
	}
	pr, ok := s.prompt(DiscoveryTemplate)
	if !ok {
		return fmt.Errorf("inbound: discovery template %s/%s not loaded", DefaultPack, DiscoveryTemplate)
	}
	var in discoveryInput
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		in, err = discover(tx, now)
		return err
	}); err != nil {
		return err
	}
	if slots == 0 {
		in.groups = nil // a source group is only worth a run when there is a slot to propose it in
	}
	if len(in.groups) == 0 && !in.fresh {
		s.discovered = cut
		return nil
	}
	base := cmp.Or(strings.TrimSpace(pol.SourcePipeline.DiscoveryPrompt), pr.Body)
	prompt := buildDiscoveryPrompt(base, in, ins, pol.InterestSettings().BlockedTopics, slots, now)
	if err := s.launch(ctx, DiscoveryTarget, executors.RunnerSourceBatch, target, pol, func(tx *store.Tx, runID string) (string, error) {
		who, err := s.ownerSection(tx, pol.SourcePipeline.OwnerIdentity, nil)
		return prompt + who, err
	}); err != nil {
		return err // not recorded: the next tick checks again
	}
	s.discovered = cut
	return nil
}

// discover reads the window and returns what the run is shown at now: the external groups newly over the line and the
// conversation windows of the last 14 days. fresh is true when a window was recorded since the last successful run (or
// there has been none): the run is then worth starting for renewals and new topics even when no group is over the line.
func discover(tx *store.Tx, now time.Time) (discoveryInput, error) {
	last, err := lastDiscovery(tx)
	if err != nil {
		return discoveryInput{}, err
	}
	from := now.Add(-items.DiscoveryWindow)
	if !last.IsZero() && !last.Before(from) {
		from = last.Add(-items.DiscoveryWindow)
	}
	evs, err := runner.HandledSince(tx, from)
	if err != nil {
		return discoveryInput{}, err
	}
	r, err := newReading(tx)
	if err != nil {
		return discoveryInput{}, err
	}
	in := discoveryInput{groups: newGroups(evs, r, now, last)}
	in.windows, in.fresh = recentWindows(evs, r, now, last)
	return in, nil
}

// recentWindows are the qualifying conversation windows that occurred within the window before now, newest first:
// every window recorded after last is always included (so none is skipped), topped up with the newest earlier ones
// up to discoveryWindows in total (or the newest discoveryWindows when last is zero). fresh is true when a window
// was recorded after last (or there is at least one qualifying window when last is zero).
func recentWindows(evs []runner.HandledEvent, r reading, now, last time.Time) (out []runner.HandledEvent, fresh bool) {
	from := now.Add(-items.DiscoveryWindow)
	var since, earlier []runner.HandledEvent
	for _, e := range evs {
		if e.Type != domain.ConversationWindow || !r.qualifies(e, from, now) {
			continue
		}
		if !last.IsZero() && e.RecordedAt.After(last) {
			since = append(since, e)
		} else {
			earlier = append(earlier, e)
		}
	}
	byNewest := func(a, b runner.HandledEvent) int { return b.OccurredAt.Compare(a.OccurredAt) }
	if last.IsZero() {
		slices.SortStableFunc(earlier, byNewest)
		return earlier[:min(len(earlier), discoveryWindows)], len(earlier) > 0
	}
	out = append(out, since...)
	if need := discoveryWindows - len(out); need > 0 && len(earlier) > 0 {
		slices.SortStableFunc(earlier, byNewest)
		out = append(out, earlier[:min(len(earlier), need)]...)
	}
	slices.SortStableFunc(out, byNewest)
	return out, len(since) > 0
}

// discoveryProposed reports whether the discovery run created an interest candidate since it started. A run without a
// start time is reported as having proposed, so its result is never swallowed on a guess.
func discoveryProposed(tx *store.Tx, run domain.Run) (bool, error) {
	if run.StartedAt == nil {
		return true, nil
	}
	ins, err := items.Interests(tx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ins, func(in items.Interest) bool { return in.Candidate && !in.CreatedAt.Before(*run.StartedAt) }), nil
}

// lastDiscovery is the start of the last successful discovery run, read from the run records; zero without one.
func lastDiscovery(tx *store.Tx) (time.Time, error) {
	recs, err := proc.Query(tx, proc.Filter{Target: DiscoveryTarget, States: []domain.RunState{domain.RunSucceeded}, Newest: true, Limit: 1})
	if err != nil || len(recs) == 0 || recs[0].Run.StartedAt == nil {
		return time.Time{}, err
	}
	return *recs[0].Run.StartedAt, nil
}

// feedOn reports whether the feed is on: an enabled instance of the feed pack exists.
func feedOn(tx *store.Tx) (bool, error) {
	ins, err := instances.List(tx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ins, func(in instances.Instance) bool { return in.Pack == feedPack && in.Enabled }), nil
}
