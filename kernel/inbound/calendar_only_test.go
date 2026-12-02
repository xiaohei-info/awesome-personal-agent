package inbound

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// "Calendar only" sources (§9.3): their events are recorded and settled at once, without rules, a model call, the
// queue, a proposal or a reminder; they are not put back into the backlog by "restore"; only calendar sources may
// choose the mode.
func TestCalendarOnlySourceSkipsThePipeline(t *testing.T) {
	cls := &spyClassifier{fn: func(qs []model.Question) model.JudgeResult {
		ans := make([]model.Answer, len(qs))
		for i, q := range qs {
			ans[i] = model.Answer{ID: q.ID, PYes: 0.95, Source: "classifier"}
		}
		return model.JudgeResult{Answers: ans}
	}}
	e := setupUnifiedJudgeEnv(t, cls, nil, "", "")
	ingestOne(t, e, "src_rss", "rss", "ev_rss", "feed.entry", "not a calendar")
	if _, err := e.do(owner, registry.CmdSetHandling, "", map[string]any{"id": "src_rss", "mode": domain.HandlingCalendarOnly}); err == nil ||
		!strings.Contains(err.Error(), "calendar") {
		t.Fatalf("a non-calendar source must not choose calendar_only: %v", err)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error { // keep the rss event out of this test's counts
		_, err := tx.Exec(`DELETE FROM sources_runner_event WHERE id = 'ev_rss'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	e.must(registry.CmdRegisterExec, map[string]any{"id": "src_holidays", "type": "script", "source_type": "calendar", "command": "/bin/true",
		"schedule": "1h", "timeout": 30})
	e.must(registry.CmdSetHandling, map[string]any{"id": "src_holidays", "mode": domain.HandlingCalendarOnly})
	ingestOne(t, e, "src_holidays", "calendar", "ev_xmas", "event.created", "Christmas Day")
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	var ev domain.SourceEvent
	var its []domain.Item
	var restorable RestorePreview
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		if ev, err = runner.Event(tx, "ev_xmas"); err != nil {
			return err
		}
		if its, err = items.List(tx, items.Filter{}); err != nil {
			return err
		}
		restorable, err = PreviewRestore(tx, e.now.AddDate(0, 0, -1), e.now.AddDate(0, 0, 1), "src_holidays")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ev.Disposition != domain.DispositionIgnored || ev.Queue != "" || ev.Item != "" {
		t.Fatalf("calendar-only event: %+v", ev)
	}
	if len(its) != 0 {
		t.Fatalf("no item may be made: %+v", its)
	}
	if len(cls.batches) != 0 {
		t.Fatalf("calendar-only events must not reach the model: %d batches", len(cls.batches))
	}
	if restorable.Matched != 0 {
		t.Fatalf("calendar-only events are not judgment ignores and must not be restorable: %+v", restorable)
	}
}
