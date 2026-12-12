package task

// Feed research (main document §7.3 "Interests and the feed", W30, Decision 140). A schedule of the built-in pack feed
// creates one edition (a brief item) per firing; its task template asks for the material section interests. The batch is
// chosen here when the edition's call_agent runs, it is an ordinary task-type run on the schedule's executor (local or
// on another machine), and settleFeed checks the result instead of the generic judge: an invalid result or a run fault
// drops the edition with a health alert, never a question (§6.14 item 20). After each settled batch the kernel relays
// (instance.run as the kernel) while due interests remain, and stops for the day after feedStopAfter batches without
// progress. "Last researched" and "in a batch today" are read from the editions themselves (origin.ref is the firing
// time, spec.batch and spec.checked), so research writes nothing on the interests.

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Pacing of the reference implementation the owner chose: kernel constants, not settings (§7.3).
const (
	feedBatchSize = 3
	feedCooldown  = 20 * time.Hour
	feedStopAfter = 3
	feedEarlier   = 60 * 24 * time.Hour // earlier articles of an interest given to the run, so they are not repeated
	feedUnchecked = 48 * time.Hour      // an open interest not researched this long records interests_unchecked
	feedBriefMax  = 20                  // feed articles in one brief
)

// Material sections of W30 (C.7).
const (
	interestsMaterial = "interests"
	feedBriefMaterial = "feed"
)

// Notice priorities a result may carry (§7.3).
var feedPriorities = []string{"ordinary", "time_sensitive"}

// feedRefLayout is the fixed-width UTC form of an edition's firing time in origin.ref: it sorts as text, so editions
// are read by one range of items_origin.
const feedRefLayout = "2006-01-02T15:04:05.000000000Z"

func feedRef(t time.Time) string { return t.UTC().Format(feedRefLayout) }

// feedRelay is the kernel identity that records the next firing (instance.run, the same path as Run once now).
var feedRelay = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:feed-relay", Via: domain.ViaClock}, Level: authz.LevelDelegate}

// feedDecl is the batch of one edition, kept with the run's result declaration: the result is checked against it.
type feedDecl struct {
	Instance string   `json:"instance"`
	Batch    []string `json:"batch"`
}

// feedSpec is an edition's spec: the batch the kernel wrote and the result the run wrote.
type feedSpec struct {
	Batch    []string      `json:"batch"`
	Checked  []string      `json:"checked"`
	Sections []feedSection `json:"sections"`
	Unable   []string      `json:"unable"`
	Notice   *feedNotice   `json:"notice"`
}

type feedSection struct {
	Interest string   `json:"interest"`
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	Sources  []string `json:"sources"`
}

type feedNotice struct {
	Section  string `json:"section"`
	Text     string `json:"text"`
	Priority string `json:"priority"`
	Source   string `json:"source"`
}

// edition is one feed edition as the pacing reads it.
type edition struct {
	item domain.Item
	at   time.Time // the firing that created it (origin.ref)
	spec feedSpec
}

// editionsFrom reads the editions of instance fired at or after from, oldest first.
func editionsFrom(tx *store.Tx, instance string, from time.Time) ([]edition, error) {
	its, err := items.ByOriginFrom(tx, domain.OriginInstancePrefix+instance, feedRef(from))
	if err != nil {
		return nil, err
	}
	out := make([]edition, 0, len(its))
	for _, it := range its {
		at, err := time.Parse(feedRefLayout, it.Origin.Ref)
		if err != nil || it.Kind != domain.KindBrief {
			continue // not an edition of this pack
		}
		e := edition{item: it, at: at}
		_ = json.Unmarshal(it.Spec, &e.spec) // a malformed result reads as researching nothing
		out = append(out, e)
	}
	return out, nil
}

// feedView is what one pacing decision reads about an instance.
type feedView struct {
	open     []domain.Item        // open interests
	due      []domain.Item        // due interests, in batch order
	last     map[string]time.Time // when each interest was last researched (a valid edition listing it in checked)
	today    []edition            // editions fired today (instance time zone), oldest first
	inFlight bool                 // an edition is still open (its batch has not settled)
}

// readFeed reads the pacing of instance at now; days start at midnight in loc (the instance's schedule zone). self is
// an edition to leave out (the one being started).
func readFeed(tx *store.Tx, instance, self string, now time.Time, loc *time.Location) (feedView, error) {
	v := feedView{last: map[string]time.Time{}}
	var err error
	if v.open, err = items.OpenOfKind(tx, domain.KindInterest); err != nil {
		return v, err
	}
	y, m, d := now.In(loc).Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, loc)
	eds, err := editionsFrom(tx, instance, now.Add(-feedUnchecked)) // covers today, the day before and the 48-hour check
	if err != nil {
		return v, err
	}
	held := map[string]bool{}
	for _, e := range eds {
		if e.item.ID == self {
			continue
		}
		if e.item.Phase == domain.PhaseDone {
			for _, id := range e.spec.Checked {
				if e.at.After(v.last[id]) {
					v.last[id] = e.at
				}
			}
		}
		if e.item.Phase == domain.PhaseOpen {
			v.inFlight = true
		}
		if !e.at.Before(dayStart) {
			v.today = append(v.today, e)
			if e.item.Phase != domain.PhaseDropped { // a dropped batch was not researched: its interests come up again
				for _, id := range e.spec.Batch {
					held[id] = true
				}
			}
		}
	}
	for _, it := range v.open {
		if exp, ok := items.InterestExpiry(it); ok && !now.Before(exp) {
			continue // expired: its Timer moves it to done
		}
		if l, ok := v.last[it.ID]; held[it.ID] || ok && now.Sub(l) < feedCooldown {
			continue
		}
		v.due = append(v.due, it)
	}
	// Least recently researched first (never researched before all), then the earliest opened.
	slices.SortStableFunc(v.due, func(a, b domain.Item) int {
		if c := v.last[a.ID].Compare(v.last[b.ID]); c != 0 {
			return c
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	return v, nil
}

// noProgress is how many settled editions in a row, latest last, researched no interest today: dropped (a run fault or
// an invalid result) or done with nothing checked (only unable).
func (v feedView) noProgress() int {
	n := 0
	for i := len(v.today) - 1; i >= 0; i-- {
		e := v.today[i]
		switch {
		case e.item.Phase == domain.PhaseDropped || e.item.Phase == domain.PhaseDone && len(e.spec.Checked) == 0:
			n++
		case e.item.Phase == domain.PhaseDone:
			return n
		}
	}
	return n
}

// instanceLoc is the time zone days are counted in: the schedule's CRON_TZ, else the host's.
func instanceLoc(params json.RawMessage) *time.Location {
	var p struct {
		Schedule string `json:"schedule"`
	}
	_ = json.Unmarshal(params, &p)
	if sc, err := clock.ParseSchedule(p.Schedule); err == nil {
		return sc.Location()
	}
	return time.Local
}

// feedDue reports whether instance has a due interest now (the skip check, §7.3).
func (s *Service) feedDue(tx *store.Tx, f rules.Fired) (bool, error) {
	v, err := readFeed(tx, f.ID, "", s.o.Now(), instanceLoc(f.Params))
	return len(v.due) > 0, err
}

// interestEntry is one interest of the material: only what research may send outside (§7.3, §14.14).
type interestEntry struct {
	ID      string           `json:"id"`
	Title   string           `json:"title"`
	Focus   string           `json:"focus,omitempty"`
	Avoid   string           `json:"avoid,omitempty"`
	Earlier []earlierArticle `json:"earlier"`
}

type earlierArticle struct {
	Title string   `json:"title"`
	Links []string `json:"links"`
}

// feedBatch chooses the batch of the edition c is bound to, writes it on the edition (spec.batch, and origin.ref the
// firing time) and returns the interests material. With nothing due (another firing took them) the edition is dropped
// and decl is nil.
func (s *Service) feedBatch(ctx context.Context, c rules.Call) (Material, *feedDecl, error) {
	now := s.o.Now()
	inst := c.Instance.ID
	var v feedView
	var blocked []string
	var earlier []edition
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var err error
		if v, err = readFeed(tx, inst, c.Item.ID, now, instanceLoc(c.Instance.Params)); err != nil {
			return err
		}
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		blocked = pol.InterestSettings().BlockedTopics
		earlier, err = editionsFrom(tx, inst, now.Add(-feedEarlier))
		return err
	})
	if err != nil {
		return Material{}, nil, err
	}
	batch := v.due[:min(len(v.due), feedBatchSize)]
	if len(batch) == 0 {
		_, err := c.Do("item.transition", map[string]any{"id": c.Item.ID, "to": domain.PhaseDropped, "reason": "rule " + c.Rule + ": no interest is due"})
		return Material{}, nil, err
	}
	if len(v.today) == 0 { // the first firing of the day checks that no open interest is left behind
		if err := s.uncheckedAlert(ctx, inst, v, now); err != nil {
			return Material{}, nil, err
		}
	}
	ids := make([]string, len(batch))
	for i, it := range batch {
		ids[i] = it.ID
	}
	if _, err := c.Do("item.update", map[string]any{"id": c.Item.ID, "reason": "rule " + c.Rule + ": feed batch",
		"origin": domain.Origin{Source: domain.OriginInstancePrefix + inst, Ref: feedRef(c.Instance.Due)},
		"spec":   map[string]any{"batch": ids}}); err != nil {
		return Material{}, nil, err
	}
	entries := make([]interestEntry, len(batch))
	for i, it := range batch {
		var sp struct {
			Focus string `json:"focus"`
			Avoid string `json:"avoid"`
		}
		_ = json.Unmarshal(it.Spec, &sp)
		entries[i] = interestEntry{ID: it.ID, Title: it.Title, Focus: sp.Focus, Avoid: sp.Avoid, Earlier: []earlierArticle{}}
		for _, e := range earlier {
			if e.item.Phase != domain.PhaseDone {
				continue
			}
			for _, sec := range e.spec.Sections {
				if sec.Interest == it.ID {
					entries[i].Earlier = append(entries[i].Earlier, earlierArticle{Title: sec.Title, Links: sec.Sources})
				}
			}
		}
	}
	b, err := json.Marshal(map[string]any{"interests": entries, "blocked_topics": blocked})
	return Material{Name: interestsMaterial, Body: string(b)}, &feedDecl{Instance: inst, Batch: ids}, err
}

// uncheckedAlert records interests_unchecked for the open, unexpired interests not researched for feedUnchecked:
// counted from when they were last researched, else from when they were last written (accepted, renewed, revived), and
// never from before the schedule was created or last switched on, so turning the feed on does not report at once.
func (s *Service) uncheckedAlert(ctx context.Context, inst string, v feedView, now time.Time) error {
	var on time.Time
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		es, err := eventlog.ReadObject(tx, inst)
		for _, e := range es {
			if (e.Event.Type == instances.EvCreated || e.Event.Type == instances.EvToggled) && e.Event.At.After(on) {
				on = e.Event.At
			}
		}
		return err
	}); err != nil {
		return err
	}
	var late []string
	for _, it := range v.open {
		if exp, ok := items.InterestExpiry(it); ok && !now.Before(exp) {
			continue // expired: its Timer moves it to done
		}
		since, ok := v.last[it.ID]
		if !ok {
			since = it.UpdatedAt
		}
		if since.Before(on) {
			since = on
		}
		if now.Sub(since) >= feedUnchecked {
			late = append(late, it.ID)
		}
	}
	if len(late) == 0 {
		return nil
	}
	return s.feedAlert(ctx, inst, domain.NoticeInterestsUnchecked, map[string]string{"items": strings.Join(late, ",")}, "", false)
}

// feedAlert records a health alert of the feed on its instance (§7.3, §15.2).
func (s *Service) feedAlert(ctx context.Context, inst string, code domain.NoticeCode, params map[string]string, item string, dropped bool) error {
	b, err := json.Marshal(map[string]any{"code": code, "params": params, "item": item, "dropped": dropped})
	if err != nil {
		return err
	}
	return s.o.Store.Update(ctx, func(tx *store.Tx) error {
		_, err := eventlog.Append(tx, domain.Event{Type: domain.EvHealthAlert, Object: inst, Actor: system.Actor, Reason: string(code), Payload: b, At: s.o.Now()})
		return err
	})
}

// checkFeed checks an edition's result against its batch (§7.3) and returns the stable reason it is invalid, empty
// when it is valid.
func checkFeed(raw json.RawMessage, batch []string) (feedSpec, string) {
	var m map[string]json.RawMessage
	var sp feedSpec
	if json.Unmarshal(raw, &m) != nil || m["checked"] == nil {
		return sp, "result_missing"
	}
	if json.Unmarshal(raw, &sp) != nil {
		return sp, "result_malformed"
	}
	in := func(ids []string) bool {
		for _, id := range ids {
			if !slices.Contains(batch, id) {
				return false
			}
		}
		return true
	}
	switch {
	case !in(sp.Checked):
		return sp, "checked_outside_batch"
	case !in(sp.Unable):
		return sp, "unable_outside_batch"
	case len(batch) > 0 && len(sp.Checked) == 0 && len(sp.Unable) == 0: // a batch that reports nothing is not settled
		return sp, "result_empty"
	case slices.ContainsFunc(sp.Checked, func(id string) bool { return slices.Contains(sp.Unable, id) }):
		return sp, "checked_and_unable"
	}
	for _, sec := range sp.Sections {
		switch {
		case !slices.Contains(sp.Checked, sec.Interest):
			return sp, "section_not_checked"
		case strings.TrimSpace(sec.Title) == "" || strings.TrimSpace(sec.Body) == "":
			return sp, "section_empty"
		case len(sec.Sources) == 0:
			return sp, "sources_empty"
		case slices.ContainsFunc(sec.Sources, func(u string) bool { return !webLink(u) }):
			return sp, "source_not_http"
		}
	}
	if n := sp.Notice; n != nil {
		i := slices.IndexFunc(sp.Sections, func(sec feedSection) bool { return sec.Title == n.Section })
		switch {
		case i < 0:
			return sp, "notice_section_unknown"
		case !slices.Contains(sp.Sections[i].Sources, n.Source):
			return sp, "notice_source_unknown"
		case !slices.Contains(feedPriorities, n.Priority):
			return sp, "notice_priority_unknown"
		}
	}
	return sp, ""
}

func webLink(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// settleFeed settles the run of a feed edition: the result is written (by the run through the CLI, or by the kernel
// from a cross-host report), then checked against the batch. Valid moves the edition to done; invalid, a missing
// result, a cross-host report that did not count (blocked, no report, refused, or asking), an edition the run left in
// any other phase (a question, waiting, review) and a run fault move it to dropped with any question cleared (an edition
// the run already moved to done before faulting is checked instead), so its
// interests come up again, with feed_result_invalid for a result that came back wrong. Nothing is asked and nothing
// stays in "Waiting for you" (§6.14 item 20). Then the next batch is relayed.
func (s *Service) settleFeed(ctx context.Context, res proc.Result, it domain.Item, decl resultDecl) error {
	run := res.Run
	faulted := run.State != domain.RunSucceeded
	sid := ""
	var remote remoteResult
	if decl.Remote && !faulted && it.Phase == domain.PhaseOpen {
		var err error
		if it, remote, err = s.applyRemote(ctx, run, res, it, true); err != nil {
			return err
		}
		sid = remote.sessionID
	}
	sm, _ := parseSummary(res.Stdout)
	_ = os.WriteFile(filepath.Join(s.o.RunsDir, run.ID, "output.txt"), outputFile(res), 0o600)
	do := func(cmd string, in map[string]any) error {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		_, err = s.o.Exec.Do(ctx, command.Request{Identity: system, Command: cmd, Input: b})
		return err
	}
	// drop moves the edition to dropped and clears a question the run left on it.
	drop := func(reason string) error {
		if it.Phase != domain.PhaseDropped {
			if err := do("item.transition", map[string]any{"id": it.ID, "to": domain.PhaseDropped, "reason": reason}); err != nil {
				return err
			}
		}
		if it.Ask != nil {
			return do("item.update", map[string]any{"id": it.ID, "ask": nil, "reason": "feed editions ask nothing"})
		}
		return nil
	}
	invalid := func(detail string) error {
		if err := drop("feed_result_invalid: " + detail); err != nil {
			return err
		}
		return s.feedAlert(ctx, decl.Feed.Instance, domain.NoticeFeedResultInvalid, map[string]string{"detail": detail}, it.ID, true)
	}
	var failure string
	switch {
	case faulted:
		failure = domain.T("运行"+string(run.State)+"：", "run "+string(run.State)+": ") + res.Reason
		if it.Phase != domain.PhaseDone {
			if err := drop("feed batch: run " + string(run.State)); err != nil {
				return err
			}
		} else if _, bad := checkFeed(it.Spec, decl.Feed.Batch); bad != "" { // moved to done before the fault: still checked
			if err := invalid(bad); err != nil {
				return err
			}
		}
	case remote.failure != "": // the cross-host report did not count: its own reason is kept on the run
		failure = remote.failure
		if err := invalid(remote.code); err != nil {
			return err
		}
	case it.Phase == domain.PhaseDropped: // the run dropped it itself
	case it.Phase != domain.PhaseOpen && it.Phase != domain.PhaseDone: // a question, waiting or review: never a feed result
		detail := "phase_unexpected"
		if it.Phase == domain.PhaseNeedsInput {
			detail = remoteAsked
		}
		failure = "feed_result_invalid: " + detail
		if err := invalid(detail); err != nil {
			return err
		}
	default:
		sp, bad := checkFeed(it.Spec, decl.Feed.Batch)
		if bad != "" {
			failure = "feed_result_invalid: " + bad
			if err := invalid(bad); err != nil {
				return err
			}
			break
		}
		if !slices.Equal(sp.Batch, decl.Feed.Batch) { // the run replaced spec as a whole: the batch is the kernel's
			m := map[string]json.RawMessage{}
			_ = json.Unmarshal(it.Spec, &m)
			m["batch"], _ = json.Marshal(decl.Feed.Batch)
			if err := do("item.update", map[string]any{"id": it.ID, "spec": m, "reason": "feed batch kept"}); err != nil {
				return err
			}
		}
		if it.Phase == domain.PhaseOpen {
			if err := do("item.transition", map[string]any{"id": it.ID, "to": domain.PhaseDone, "reason": "feed batch researched", "evidence": "run " + run.ID + " result checked"}); err != nil {
				return err
			}
		}
		if len(sp.Unable) > 0 {
			if err := s.feedAlert(ctx, decl.Feed.Instance, domain.NoticeFeedResearchUnable,
				map[string]string{"executor": executorOf(run), "items": strings.Join(sp.Unable, ",")}, it.ID, false); err != nil {
				return err
			}
		}
	}
	if sid == "" {
		sid = sm.SessionID
	}
	via := map[bool]string{true: "stdout", false: "cli"}[decl.Remote]
	if failure != "" {
		via = "failed"
	}
	if err := s.record(ctx, run, it.ID, sid, via, failure, decl.Cut, false); err != nil {
		return err
	}
	return s.relay(ctx, decl.Feed.Instance, run.ID)
}

// relay starts the next batch of instance when one settled: never while a batch is in flight, not when the schedule is
// paused or deleted, not when nothing is due, and not after feedStopAfter batches in a row without progress today (feed_drain_stopped, once a day; the next
// scheduled firing starts again).
func (s *Service) relay(ctx context.Context, inst, runID string) error {
	now := s.o.Now()
	var v feedView
	stopped, paused := false, false
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		in, err := instances.Get(tx, inst)
		var de *domain.Error
		switch {
		case errors.As(err, &de) && de.Code == domain.CodeNotFound:
			paused = true // the schedule was deleted
			return nil
		case err != nil:
			return err
		case !in.Enabled:
			paused = true // the owner paused the feed: no batch after the one in flight
			return nil
		}
		loc := instanceLoc(in.Params)
		if v, err = readFeed(tx, inst, "", now, loc); err != nil || v.noProgress() < feedStopAfter {
			return err
		}
		y, m, d := now.In(loc).Date()
		stopped, err = alertedSince(tx, inst, domain.NoticeFeedDrainStopped, time.Date(y, m, d, 0, 0, 0, 0, loc))
		return err
	})
	switch {
	case err != nil:
		return err
	case paused:
		return nil
	case v.noProgress() >= feedStopAfter:
		if stopped {
			return nil
		}
		return s.feedAlert(ctx, inst, domain.NoticeFeedDrainStopped, nil, "", false)
	case v.inFlight || len(v.due) == 0:
		return nil
	}
	b, _ := json.Marshal(map[string]string{"id": inst})
	_, err = s.o.Exec.Do(ctx, command.Request{Identity: feedRelay, Command: "instance.run", Input: b, IdemKey: "feed:relay:" + runID})
	return err
}

// alertedSince reports whether instance recorded the health alert code at or after since.
func alertedSince(tx *store.Tx, inst string, code domain.NoticeCode, since time.Time) (bool, error) {
	es, err := eventlog.ReadObject(tx, inst)
	if err != nil {
		return false, err
	}
	for _, e := range es {
		var p struct {
			Code domain.NoticeCode `json:"code"`
		}
		if e.Event.Type == domain.EvHealthAlert && !e.Event.At.Before(since) && json.Unmarshal(e.Event.Payload, &p) == nil && p.Code == code {
			return true, nil
		}
	}
	return false, nil
}

// feedArticle is one article in the brief's feed section: title and links only (§7.3).
type feedArticle struct {
	Interest string   `json:"interest"`
	Title    string   `json:"title"`
	Links    []string `json:"links"`
	WebURL   string   `json:"web_url,omitempty"`
}

// feedSection lists the articles of editions completed within the brief's window w, the newest feedBriefMax: windows of
// one brief instance do not overlap, so an article is never in two of its briefs.
func (s *Service) feedSection(ctx context.Context, w window, p briefPlan) (Material, error) {
	out := []feedArticle{}
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		ins, err := instances.List(tx)
		if err != nil {
			return err
		}
		titles := map[string]string{}
		var done []edition
		for _, in := range ins {
			if in.Pack != feedPackName {
				continue
			}
			// An edition completes after it fires: read from a day before the window so a batch that ran across its start counts.
			eds, err := editionsFrom(tx, in.ID, w.Since.Add(-24*time.Hour))
			if err != nil {
				return err
			}
			for _, e := range eds {
				if e.item.Phase != domain.PhaseDone || !e.item.UpdatedAt.After(w.Since) || e.item.UpdatedAt.After(w.Until) {
					continue
				}
				done = append(done, e)
			}
		}
		// The newest feedBriefMax articles: editions by completion, latest last, and the tail kept.
		slices.SortStableFunc(done, func(a, b edition) int { return a.item.UpdatedAt.Compare(b.item.UpdatedAt) })
		for _, e := range done {
			for _, sec := range e.spec.Sections {
				if _, ok := titles[sec.Interest]; !ok {
					if it, err := items.Get(tx, sec.Interest); err == nil {
						titles[sec.Interest] = it.Title
					}
				}
				out = append(out, feedArticle{Interest: titles[sec.Interest], Title: sec.Title, Links: sec.Sources, WebURL: p.itemURL(e.item.ID)})
			}
		}
		out = out[max(0, len(out)-feedBriefMax):]
		return nil
	})
	if err != nil {
		return Material{}, err
	}
	b, err := json.Marshal(map[string]any{feedBriefMaterial: out})
	return Material{Name: feedBriefMaterial, Body: string(b)}, err
}

// feedPackName is the built-in pack whose instances are feed schedules.
const feedPackName = "feed"
