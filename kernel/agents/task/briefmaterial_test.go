package task

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/rules"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var kernel = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:inbound", Via: domain.ViaSource, OnBehalfOf: "owner"}, Level: authz.LevelDelegate}

func TestBriefWindowStartsFromPreviousBriefOfSameInstance(t *testing.T) {
	now := t0.Add(48 * time.Hour)
	prev := t0.Add(30 * time.Hour)
	first := now.Add(-7 * 24 * time.Hour)
	mk := func(id, origin string, until time.Time, phase domain.Phase) domain.Item {
		sp, _ := json.Marshal(map[string]any{"until": until})
		it := domain.Item{ID: id, Kind: domain.KindBrief, Phase: phase, Origin: &domain.Origin{Source: origin}, Spec: sp}
		it.CreatedAt = until
		return it
	}
	failed := mk("f", "instance:ins_1", now.Add(-2*time.Hour), domain.PhaseNeedsInput) // 失败的那份写过窗口，但不作起点
	all := []domain.Item{mk("a", "instance:ins_1", t0, domain.PhaseDone), mk("b", "instance:ins_1", prev, domain.PhaseDone), failed,
		mk("c", "instance:other", now.Add(-time.Hour), domain.PhaseDone), mk("self", "instance:ins_1", now, domain.PhaseOpen)}
	w, prior := briefWindow(all, "ins_1", "self", now, first, nil)
	if !w.Since.Equal(prev) || !w.Until.Equal(now) || prior == nil || prior.ID != "b" {
		t.Fatalf("window and prior must come from the latest successful brief of this instance only: %+v %+v", w, prior)
	}
	if w, prior := briefWindow([]domain.Item{failed}, "ins_1", "self", now, first, nil); !w.Since.Equal(first) || prior != nil {
		t.Fatalf("an instance with no successful brief starts at the previous scheduled tick: %+v %+v", w, prior)
	}
}

// 第一份的起点是本次到期之前的上一个调度节拍：每周、工作日跨周末、立即跑一次都按真实定时；时区取 CRON_TZ。
func TestPlanUsesRealSchedulePeriodAndZone(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	call := func(params string, due time.Time) rules.Call {
		return rules.Call{Instance: &rules.Fired{ID: "i", Params: json.RawMessage(params), Due: due}}
	}
	fri := time.Date(2026, 11, 20, 17, 30, 0, 0, time.Local)
	p := planFor(call(`{"schedule":"30 17 * * 5"}`, fri), wants(nil), "", fri)
	if !p.first.Equal(fri.AddDate(0, 0, -7)) || p.period != 7*24*time.Hour || p.days != 7 {
		t.Fatalf("weekly review: first %v period %v days %d", p.first, p.period, p.days)
	}
	mon := time.Date(2026, 11, 23, 8, 0, 0, 0, sh)
	p = planFor(call(`{"schedule":"CRON_TZ=Asia/Shanghai 0 8 * * 1-5"}`, mon), wants(nil), "", mon)
	if !p.first.Equal(mon.AddDate(0, 0, -3)) || p.loc.String() != "Asia/Shanghai" || p.days != 3 {
		t.Fatalf("weekday brief on Monday covers the weekend in the cron zone: first %v loc %v days %d", p.first, p.loc, p.days)
	}
	wed := time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local) // 立即跑一次：到期即当时
	p = planFor(call(`{"schedule":"30 17 * * 5"}`, wed), wants(nil), "", wed)
	if !p.first.Equal(time.Date(2026, 11, 13, 17, 30, 0, 0, time.Local)) || p.period != 7*24*time.Hour {
		t.Fatalf("run now starts at the last scheduled tick: %v %v", p.first, p.period)
	}
	month := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local) // 月度：窗口不被日程前瞻的 14 天截短
	p = planFor(call(`{"schedule":"0 9 1 * *"}`, month), wants(nil), "", month)
	if !p.first.Equal(time.Date(2026, 11, 1, 9, 0, 0, 0, time.Local)) || p.days != 14 {
		t.Fatalf("monthly: first %v days %d", p.first, p.days)
	}
}

func TestScheduleDaysDefaultsAndBounds(t *testing.T) {
	day, week := 24*time.Hour, 7*24*time.Hour
	for _, c := range []struct {
		param  int
		period time.Duration
		want   int
	}{{0, day, 3}, {7, day, 7}, {15, day, 3}, {0, week, 7}, {2, week, 2}, {0, 31 * day, 14}} {
		if got := scheduleDays(c.param, c.period); got != c.want {
			t.Fatalf("%+v: %d", c, got)
		}
	}
}

// ACT-BRF-02/03/04/07、ACT-INA-05：简报资料带五个新段并把取材窗口写进事项；导入的事件不计入当天活动。
func TestBriefMaterialsCarryLedgerSectionsAndWindow(t *testing.T) {
	e := setup(t)
	e.harness("hx", "summary")
	e.setDailyExecutor("hx")
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sources_registry_source
			(id, name, type, source_type, command, schedule, timeout, credentials_path, dedupe_domain, default_project, outbound_local, outbound_external, config, cursor, enabled, stats)
			VALUES ('src_cal', '工作日历', 'script', 'calendar', '', '', 0, '', '', '', 'full', '', '', '', 1, '')`); err != nil {
			return err
		}
		src := domain.Source{ID: "src_cal"}
		for _, ev := range []domain.SourceEvent{
			{ID: "m1", Type: "event.created", Subject: "周会", OccurredAt: t0.Add(5 * time.Hour), CorrelationKeys: []string{"k1"}},
			{ID: "m2", Type: "event.created", Subject: "取消的会", OccurredAt: t0.Add(6 * time.Hour), CorrelationKeys: []string{"k2"}},
			{ID: "m2c", Type: "event.cancelled", Subject: "取消的会", OccurredAt: t0.Add(6 * time.Hour), CorrelationKeys: []string{"k2"}},
			{ID: "m3", Type: "event.created", Subject: "太远的会", OccurredAt: t0.Add(10 * 24 * time.Hour), CorrelationKeys: []string{"k3"}},
		} {
			if err := runner.AppendInternal(tx, src, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	prop := func(title string) {
		e.must(kernel, "item.create", map[string]any{"kind": "task", "title": title, "phase": "proposed",
			"proposal": map[string]any{"recommend": "accept", "reason": "r", "low_confidence": true}})
	}
	for i := 0; i < 52; i++ {
		prop("建议-" + string(rune('A'+i%26)) + string(rune('a'+i/26)))
	}
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "待决事", "phase": "needs_input", "ask": map[string]any{"question": "要不要？", "free_text": true}})
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "今天到期", "phase": "open", "deadline": t0})
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "本人标了紧急", "phase": "open", "priority": "urgent"})
	e.must(owner, "item.create", map[string]any{"kind": "task", "title": "普通的事", "phase": "open", "priority": "normal"})
	var done struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "task", "title": "现场完成", "phase": "open"}).Value, &done)
	e.must(owner, "item.transition", map[string]any{"id": done.ID, "to": "done", "reason": "ok", "evidence": "e"})
	e.must(owner, "item.progress", map[string]any{"id": done.ID, "text": "LIVE-NOTE"})
	if err := e.st.Update(bg, func(tx *store.Tx) error { // 导入事件：At 在窗口内，但不是现场发生的
		b, _ := json.Marshal(map[string]any{"progress": domain.Progress{ID: "x", Text: "IMPORTED-NOTE", At: t0}})
		_, err := eventlog.Append(tx, domain.Event{Type: domain.EvItemProgressAdded, Object: done.ID, Actor: owner.Actor, Reason: "import",
			Payload: b, At: t0.Add(-time.Hour), Imported: "imp_1", RecordedAt: t0})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	id := e.openItemWithOrigin("instance:ins_1")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.call("brief", id)); err != nil {
		t.Fatal(err)
	}
	m := materialsOf(e, e.waitResult().Run.ID)

	if !strings.Contains(m["schedule"], "周会") || strings.Contains(m["schedule"], "取消的会") || strings.Contains(m["schedule"], "太远的会") || !strings.Contains(m["schedule"], "工作日历") {
		t.Fatalf("schedule: %s", m["schedule"])
	}
	var pr struct {
		Proposals []struct{ Title string } `json:"proposals"`
		Also      []struct{ Why []string } `json:"also_needs_you"`
		Total     int                      `json:"pending_total"`
		NotListed int                      `json:"not_listed"`
		MustNot   int                      `json:"must_not_listed"`
	}
	// 52 条都把握低：前 20 条给全，其余精简列 40 条，剩下 0 条；没有一条必须本人看的只被计数。
	if err := json.Unmarshal([]byte(m["proposals"]), &pr); err != nil || len(pr.Proposals) != 20 || len(pr.Also) != 32 || pr.Total != 52 ||
		pr.NotListed != 0 || pr.MustNot != 0 || !slices.Contains(pr.Also[0].Why, "low_confidence") {
		t.Fatalf("proposals: 20 full, every other low-confidence one listed briefly: %v %+v", err, pr)
	}
	if !strings.Contains(m["decisions"], "要不要？") || !strings.Contains(m["due_waiting"], "今天到期") || !strings.Contains(m["due_waiting"], "due_today") {
		t.Fatalf("decisions %s due_waiting %s", m["decisions"], m["due_waiting"])
	}
	// 与"今天"同一口径：高优先级未结束的进到期与等待（high_priority），普通优先级、没截止的不进。
	if !strings.Contains(m["due_waiting"], "本人标了紧急") || !strings.Contains(m["due_waiting"], "high_priority") || strings.Contains(m["due_waiting"], "普通的事") {
		t.Fatalf("due_waiting must carry high-priority items: %s", m["due_waiting"])
	}
	if !strings.Contains(m["activity"], "LIVE-NOTE") || !strings.Contains(m["activity"], "现场完成") || strings.Contains(m["activity"], "IMPORTED-NOTE") {
		t.Fatalf("activity must count live events only: %s", m["activity"])
	}
	var sp struct{ Since, Until time.Time }
	if err := json.Unmarshal(e.item(id).Spec, &sp); err != nil || !sp.Until.Equal(t0) || !sp.Since.Equal(t0.Add(-24*time.Hour)) {
		t.Fatalf("window must be written to spec: %v %s", err, e.item(id).Spec)
	}
	if o := e.item(id).Origin; o == nil || o.Source != "instance:ins_1" {
		t.Fatalf("origin: %+v", o)
	}
}

func (e *env) openItemWithOrigin(source string) string {
	e.t.Helper()
	var ref struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "brief", "title": "tk 2026-03-01", "phase": "open", "origin": map[string]string{"source": source}}).Value, &ref)
	return ref.ID
}

func materialsOf(e *env, run string) map[string]string {
	e.t.Helper()
	var f struct {
		Materials []Material `json:"materials"`
	}
	if err := json.Unmarshal([]byte(read(e.t, e.runs+"/"+run+"/materials.json")), &f); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range f.Materials {
		out[m.Name] = m.Body
	}
	return out
}

// 评审阻断项：Agent 写回 {period, sections} 会整体替换 spec；窗口仍要留在 spec 里，下一份简报以它的 until 为起点。
func TestBriefWindowSurvivesAgentWriteBackAndSeedsNextBrief(t *testing.T) {
	e := setup(t)
	e.harness("hx", "noOutcome")
	e.setDailyExecutor("hx")
	run := func(id string) {
		if err := e.svc.CallAgent(AgentOptions{})(bg, e.call("write-brief", id)); err != nil {
			t.Fatal(err)
		}
		runDir := e.runs + "/" + func() string { // 运行目录里只有这一次运行
			ents, _ := os.ReadDir(e.runs)
			return ents[len(ents)-1].Name()
		}()
		agent := e.keyFor(runDir)
		e.must(agent, "item.update", map[string]any{"id": id, "spec": json.RawMessage(fullSpec), "reason": "write"}) // 只写 period 与 sections
		e.must(agent, "delegate.report", reportIn(id, "progress"))
		if err := os.WriteFile(runDir+"/go", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.waitResult()
	}
	first := e.openItemWithOrigin("instance:ins_1")
	run(first)
	var sp struct {
		Period       string
		Since, Until time.Time
	}
	if err := json.Unmarshal(e.item(first).Spec, &sp); err != nil || sp.Period == "" || !sp.Until.Equal(t0) || !sp.Since.Equal(t0.Add(-24*time.Hour)) {
		t.Fatalf("window lost after the agent replaced spec: %v %s", err, e.item(first).Spec)
	}
	if e.item(first).Phase != domain.PhaseDone {
		t.Fatalf("brief must still settle done: %s %+v", e.item(first).Phase, e.item(first).Ask)
	}
	var all []domain.Item
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { all, err = items.List(tx, items.Filter{}); return })
	if w, _ := briefWindow(all, "ins_1", "next", t0.Add(24*time.Hour), t0, []string{"period", "sections[].body"}); !w.Since.Equal(t0) {
		t.Fatalf("next brief must start at the first one's until: %+v", w)
	}
}

// 进展按业务日期 on 进窗口：写入时刻在窗口内、on 是更早日子的历史进展不算本期；没有 on 的按写入时刻兜底并标 date_source。
// 建议段先列高优先级，再列把握低，再列其余，并给出总数与没列出的条数。
func TestActivityByBusinessDateAndProposalsOrder(t *testing.T) {
	e := setup(t)
	e.harness("hx", "summary")
	e.setDailyExecutor("hx")
	var it struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "item.create", map[string]any{"kind": "task", "title": "有进展的事", "phase": "open"}).Value, &it)
	yesterday, today := items.Today(t0.Add(-24*time.Hour)), items.Today(t0)
	e.must(owner, "item.progress", map[string]any{"id": it.ID, "text": "IN-WINDOW", "on": yesterday})
	e.must(owner, "item.progress", map[string]any{"id": it.ID, "text": "HISTORY", "on": items.Today(t0.Add(-10 * 24 * time.Hour))})
	e.must(owner, "item.progress", map[string]any{"id": it.ID, "text": "TODAY-NEXT-WINDOW", "on": today})
	e.must(owner, "item.progress", map[string]any{"id": it.ID, "text": "NO-DATE"})
	for _, p := range []map[string]any{
		{"title": "普通", "proposal": map[string]any{"low_confidence": false}},
		{"title": "把握低", "proposal": map[string]any{"low_confidence": true}},
		{"title": "高优先级", "priority": "high", "proposal": map[string]any{"low_confidence": false}},
	} {
		p["kind"], p["phase"] = "task", "proposed"
		e.must(kernel, "item.create", p)
	}
	id := e.openItemWithOrigin("instance:ins_1")
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.call("brief", id)); err != nil {
		t.Fatal(err)
	}
	m := materialsOf(e, e.waitResult().Run.ID)
	var act struct {
		Activity []struct {
			Entries []struct {
				Text, On   string
				DateSource string `json:"date_source"`
			} `json:"entries"`
		} `json:"activity"`
	}
	if err := json.Unmarshal([]byte(m["activity"]), &act); err != nil || len(act.Activity) != 1 {
		t.Fatalf("activity: %v %s", err, m["activity"])
	}
	got := act.Activity[0].Entries
	if len(got) != 2 || got[0].Text != "IN-WINDOW" || got[0].DateSource != "on_date" || got[0].On != yesterday ||
		got[1].Text != "NO-DATE" || got[1].DateSource != "at" {
		t.Fatalf("activity must follow on_date, falling back to at only without it: %+v", got)
	}
	var pr struct {
		Proposals []struct {
			Title string
			Why   []string
		} `json:"proposals"`
		Total     int `json:"pending_total"`
		New       int `json:"new_in_window"`
		NotListed int `json:"not_listed"`
	}
	if err := json.Unmarshal([]byte(m["proposals"]), &pr); err != nil || pr.Total != 3 || pr.New != 3 || pr.NotListed != 0 || len(pr.Proposals) != 3 ||
		pr.Proposals[0].Title != "高优先级" || pr.Proposals[1].Title != "把握低" || pr.Proposals[2].Title != "普通" ||
		!slices.Contains(pr.Proposals[0].Why, "priority_high") {
		t.Fatalf("proposals order: %v %s", err, m["proposals"])
	}
}

// Briefs and reviews learn who the owner is from context.owner (§7.3); the key is absent when nothing is configured.
func TestBriefContextCarriesOwnerOnlyWhenConfigured(t *testing.T) {
	for _, identity := range []string{"昵称阿江", ""} {
		e := setup(t)
		e.harness("hx", "summary")
		e.setDailyExecutor("hx")
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := policy.Update(tx, owner.Actor, "identity", func(p *policy.Policy) error {
				p.SourcePipeline.OwnerIdentity = identity
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.CallAgent(AgentOptions{})(bg, e.call("write-review", e.openItemWithOrigin("instance:ins_1"))); err != nil {
			t.Fatal(err)
		}
		var m struct {
			Context map[string]any `json:"context"`
		}
		if err := json.Unmarshal([]byte(materialsOf(e, e.waitResult().Run.ID)["context"]), &m); err != nil {
			t.Fatal(err)
		}
		if got, ok := m.Context["owner"]; ok != (identity != "") || ok && got != identity {
			t.Fatalf("identity %q: context.owner = %v (present %v)", identity, got, ok)
		}
	}
}
