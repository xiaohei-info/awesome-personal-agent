package inbound

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 来源处理结论的条目（§9.3）：按这一批的处置推出要你定与知道一下；处理后现算状态，整卡处理完视同已读；同日多卡同一对象只留在最新那张。
func TestBatchEntriesResolveAndCollapse(t *testing.T) {
	e := setupUnifiedJudgeEnv(t, nil, nil, "", "")
	if err := decisions.Register(e.x); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ev_p", "ev_m", "ev_r", "ev_i"} {
		ingestOne(t, e, "src_mail", "mail", id, "mail.received", "subject "+id)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		for _, id := range []string{"ev_p", "ev_m", "ev_r", "ev_i"} {
			if err := runner.Enqueue(tx, id, runner.LevelNormal); err != nil {
				return err
			}
		}
		_, err := runner.Claim(tx, "run_e", 10)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := command.Trusted{Actor: domain.Actor{Type: domain.ActorAgent, Principal: "agent_1", Via: domain.ViaCLI}, Level: authz.LevelDelegate, Unattended: true}
	p, err := e.svc.ProposeInto(bg, agent, "ev_p", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ProposeInto(bg, agent, "ev_m", p.Item); err != nil { // 并入同一条建议：只记一条
		t.Fatal(err)
	}
	if _, err := e.do(agent, CmdRemind, "", map[string]any{"event": "ev_r", "reason": "fyi only"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(agent, CmdIgnoreUnjudged, "", map[string]any{"event": "ev_i", "reason": "noise"}); err != nil {
		t.Fatal(err)
	}

	var entries []domain.DeliveryEntry
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { entries, err = BatchEntries(tx, "run_e"); return }); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Kind != domain.EntryDecide || entries[0].Item != p.Item ||
		entries[1].Kind != domain.EntryNotice || entries[1].Event != "ev_r" || entries[1].Title != "subject ev_r" {
		t.Fatalf("entries: %+v", entries)
	}

	day := time.Date(2026, 11, 29, 9, 0, 0, 0, time.Local)
	card := func(id string, at time.Time, es ...domain.DeliveryEntry) domain.Delivery {
		return domain.Delivery{ID: id, CreatedAt: at, Content: domain.DeliveryContent{Title: id, Entries: es}}
	}
	resolve := func(ds ...domain.Delivery) (out []domain.Delivery) {
		t.Helper()
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { out, err = ResolveEntries(tx, ds); return }); err != nil {
			t.Fatal(err)
		}
		return
	}
	got := resolve(card("a", day, entries...), domain.Delivery{ID: "plain"})
	if s := got[0].Content.Entries; s[0].State != domain.EntryPending || s[1].State != domain.EntryPending || AllHandled(got[0]) || AllHandled(got[1]) {
		t.Fatalf("fresh card: %+v", got)
	}

	// 同一天另一张卡也指向这条建议：只留在新的那张，旧卡只剩口头提醒；别的日子不合并。
	got = resolve(card("a", day, entries...), card("b", day.Add(time.Hour), entries[0]), card("c", day.AddDate(0, 0, 1), entries[0]))
	if len(got[0].Content.Entries) != 1 || got[0].Content.Entries[0].Kind != domain.EntryNotice || len(got[1].Content.Entries) != 1 || len(got[2].Content.Entries) != 1 {
		t.Fatalf("same-day merge: %+v", got)
	}

	// 本人把口头提醒转成建议、接受这条建议：两条都已处理，整卡视同已读。
	conv, err := e.svc.ProposeInto(bg, owner, "ev_r", "")
	if err != nil {
		t.Fatal(err)
	}
	e.must("proposal.accept", map[string]any{"id": p.Item})
	got = resolve(card("a", day, entries...))
	if s := got[0].Content.Entries; s[0].State != domain.EntryAccepted || s[1].State != domain.EntryConverted || s[1].Item != conv.Item || !AllHandled(got[0]) {
		t.Fatalf("handled card: %+v", got)
	}
	e.must("proposal.dismiss", map[string]any{"id": conv.Item})
	if got = resolve(card("x", day, domain.DeliveryEntry{Kind: domain.EntryDecide, Item: conv.Item})); got[0].Content.Entries[0].State != domain.EntryDropped {
		t.Fatalf("dismissed: %+v", got)
	}
}
