package decisions

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// §7.2 的判定表逐行：预设 → 全局行 → 项目覆盖 → 流程级覆盖，最后与做这件事的 Agent 的权限卡（替我拍板，含项目限定）取交集。
func TestEffectiveLayers(t *testing.T) {
	open := policy.DefaultCard().With(policy.GroupDecide)
	closed := policy.DefaultCard()
	limited := open
	limited.DecideProjects = []string{"prj_a"}
	routine := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetRoutine}}
	askMe := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetAskMe}}
	full := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetFull, Rows: map[string]string{"merge_own": "owner"}}}
	for _, c := range []struct {
		name    string
		row     domain.AskClass
		pol     policy.Policy
		s       Scope
		want    string
		layer   string
		closing bool
	}{
		{"routine makes merge_own auto", domain.ClassMergeOwn, routine, Scope{Card: &open}, policy.AutonomyAuto, LayerPreset, false},
		{"routine keeps merge_external with the owner", domain.ClassMergeExternal, routine, Scope{Card: &open}, policy.AutonomyOwner, LayerPreset, false},
		{"ask_me asks every row", domain.ClassClose, askMe, Scope{Card: &open}, policy.AutonomyOwner, LayerPreset, false},
		{"full still asks scope", domain.ClassScope, policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetFull}}, Scope{Card: &open}, policy.AutonomyOwner, LayerPreset, false},
		{"global row overrides the preset", domain.ClassMergeOwn, full, Scope{Card: &open}, policy.AutonomyOwner, LayerGlobal, false},
		{"project overrides the global row", domain.ClassMergeOwn, full, Scope{Card: &open, ProjectRows: map[string]string{"merge_own": "auto"}}, policy.AutonomyAuto, LayerProject, false},
		{"flow overrides the project", domain.ClassMergeOwn, full, Scope{Card: &open, ProjectRows: map[string]string{"merge_own": "auto"}, FlowRows: map[string]string{"merge_own": "owner"}}, policy.AutonomyOwner, LayerFlow, false},
		{"card without decide turns auto into owner", domain.ClassMergeOwn, routine, Scope{Card: &closed}, policy.AutonomyOwner, LayerPreset, true},
		{"card limited to another project", domain.ClassMergeOwn, routine, Scope{Card: &limited, Project: "prj_b"}, policy.AutonomyOwner, LayerPreset, true},
		{"card limited to this project", domain.ClassMergeOwn, routine, Scope{Card: &limited, Project: "prj_a"}, policy.AutonomyAuto, LayerPreset, false},
		{"no Agent acting: no card layer", domain.ClassMergeOwn, routine, Scope{}, policy.AutonomyAuto, LayerPreset, false},
		{"an owner row never turns auto by the card", domain.ClassMergeExternal, routine, Scope{Card: &closed}, policy.AutonomyOwner, LayerPreset, false},
	} {
		c.s.PolicyVersion = 7
		v, b := Effective(c.row, c.pol, c.s)
		if v != c.want || b.Layer != c.layer || b.CardClosed != c.closing || b.PolicyVersion != 7 || b.Preset != c.pol.Autonomy.Preset {
			t.Errorf("%s: got %s %+v", c.name, v, b)
		}
	}
	if all := EffectiveAll(routine, Scope{Card: &open}); len(all) != 16 || all[0].Row != domain.ClassAcceptReview || all[0].Value != policy.AutonomyAuto {
		t.Fatalf("all rows: %+v", all)
	}
}

// 流程级覆盖由 Agent 给时只能收紧：把第 1–3 层的本人定改成自动是 20（autonomy_loosen）；收紧与保持照过；行键或取值不对是 2。
func TestCheckTighten(t *testing.T) {
	pol := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetRoutine}}
	if err := CheckTighten(pol, nil, map[string]string{"merge_own": "owner", "deploy": "auto"}); err != nil {
		t.Fatalf("tightening and keeping: %v", err)
	}
	err := CheckTighten(pol, nil, map[string]string{"merge_external": "auto"})
	var de *domain.Error
	if !errors.As(err, &de) || de.ExitCode() != domain.ExitWebOnly || de.Reason != ReasonAutonomyLoosen {
		t.Fatalf("loosening: %v", err)
	}
	if err := CheckTighten(pol, map[string]string{"merge_external": "auto"}, map[string]string{"merge_external": "auto"}); err != nil {
		t.Fatalf("the project already loosened it: %v", err)
	}
	for _, bad := range []map[string]string{{"merge": "owner"}, {"merge_own": "maybe"}, {"work.fix": "owner"}} {
		if err := CheckTighten(pol, nil, bad); exit(err) != domain.ExitUsage {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

// Route：工作内类别恒自动（推荐项，没有就第一项）；行按生效值自动或交本人（红线类只限本人回答，决定 159）；没有选项的问题定不了，交本人。
func TestRoute(t *testing.T) {
	closed := policy.DefaultCard()
	open := policy.DefaultCard().With(policy.GroupDecide)
	askMe := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetAskMe}}
	routine := policy.Policy{Autonomy: policy.Autonomy{Preset: policy.PresetRoutine}}
	opts := []domain.AskOption{{ID: "A", Label: "a"}, {ID: "B", Label: "b"}}
	for _, c := range []struct {
		name string
		a    domain.AskInput
		pol  policy.Policy
		card *policy.Card
		want Routed
	}{
		{"work is always decided, even ask_me with a closed card", domain.AskInput{Class: domain.ClassWorkFix, Options: opts, Recommend: "B"}, askMe, &closed,
			Routed{Routed: RoutedAuto, Class: domain.ClassWorkFix, Choice: "B", Via: ViaWork}},
		{"work without a recommendation takes the first", domain.AskInput{Class: domain.ClassWorkNit, Options: opts}, askMe, &closed,
			Routed{Routed: RoutedAuto, Class: domain.ClassWorkNit, Choice: "A", Via: ViaWork}},
		{"an automatic row is decided", domain.AskInput{Class: domain.ClassClose, Options: opts, Recommend: "B"}, routine, &open,
			Routed{Routed: RoutedAuto, Class: domain.ClassClose, Choice: "B", Via: ViaAutonomy}},
		{"an owner row is asked, not person-only", domain.AskInput{Class: domain.ClassTradeoff, Options: opts}, routine, &open,
			Routed{Routed: RoutedAsked, Class: domain.ClassTradeoff, Phase: domain.PhaseNeedsInput}},
		{"a red-line row is asked, person-only", domain.AskInput{Class: domain.ClassSpend, Options: opts}, routine, &open,
			Routed{Routed: RoutedAsked, Class: domain.ClassSpend, Phase: domain.PhaseNeedsInput, PersonOnly: true}},
		{"the card closes an automatic row", domain.AskInput{Class: domain.ClassClose, Options: opts}, routine, &closed,
			Routed{Routed: RoutedAsked, Class: domain.ClassClose, Phase: domain.PhaseNeedsInput}},
		{"free text only cannot be decided", domain.AskInput{Class: domain.ClassClose, FreeText: true}, routine, &open,
			Routed{Routed: RoutedAsked, Class: domain.ClassClose, Phase: domain.PhaseNeedsInput}},
	} {
		got := Route(c.a, c.pol, Scope{Card: c.card})
		got.Basis = nil
		if got != c.want {
			t.Errorf("%s: got %+v", c.name, got)
		}
	}
}

func (e *env) setAutonomy(t *testing.T, a policy.Autonomy, cards map[string]policy.Card) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, owner.Actor, "test", func(p *policy.Policy) error {
			p.Autonomy = a
			for k, c := range cards {
				p.AgentCards[k] = c
			}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) ask(t *testing.T, who command.Identity, id string, a map[string]any) (askResult, error) {
	t.Helper()
	r, err := e.do(who, "decision.request", "", map[string]any{"id": id, "ask": a})
	var out askResult
	if err == nil {
		_ = json.Unmarshal(r.Value, &out)
	}
	return out, err
}

// ask 的类别是一次切换（§7.2）：Agent 不带类别或带未知类别都是 6（class_required），事项不变；Web 本人与内核不带类别照旧交本人。
func TestAskClassRequired(t *testing.T) {
	e := setup(t)
	id := e.item(t, map[string]any{"assignee": "wrk"})
	for _, a := range []map[string]any{ask(map[string]any{"class": ""}), ask(map[string]any{"class": "owner.everything"})} {
		_, err := e.ask(t, worker, id, a)
		var de *domain.Error
		if !errors.As(err, &de) || de.ExitCode() != domain.ExitConflict || de.Reason != ReasonClassRequired {
			t.Fatalf("%v: %v", a["class"], err)
		}
	}
	if it := e.get(t, id); it.Phase != domain.PhaseOpen || it.Ask != nil {
		t.Fatalf("nothing changed: %+v", it)
	}
	a := ask(nil)
	delete(a, "class")
	if r, err := e.ask(t, owner, id, a); err != nil || r.Routed.Routed != RoutedAsked || e.get(t, id).Phase != domain.PhaseNeedsInput {
		t.Fatalf("owner without class: %+v %v", r, err)
	}
}

// 工作内类别恒自动：同步返回选项，事项不离开 open，记 decision.routed（via=work），不进"替你定的"。
func TestWorkClassIsDecidedAtOnce(t *testing.T) {
	e := setup(t)
	id := e.item(t, map[string]any{"assignee": "wrk"})
	r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassWorkApproach, "recommend": "B"}))
	if err != nil || r.Routed.Routed != RoutedAuto || r.Choice != "B" || r.Via != ViaWork {
		t.Fatalf("routed: %+v %v", r, err)
	}
	if it := e.get(t, id); it.Phase != domain.PhaseOpen || it.Ask != nil {
		t.Fatalf("the item stays as it was: %+v", it)
	}
	if ev := e.last(t, id, domain.EvDecisionRouted); ev.ResolvedVia != ViaWork {
		t.Fatalf("event: %+v", ev)
	}
	if list := e.autonomous(t); len(list) != 0 {
		t.Fatalf("work decisions are not listed: %+v", list)
	}
	e.verify(t)
}

func (e *env) autonomous(t *testing.T) []Autonomous {
	t.Helper()
	var out []Autonomous
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { out, _, err = ListAutonomous(tx, AutonomousFilter{}); return }); err != nil {
		t.Fatal(err)
	}
	return out
}

// 自治约定自动的行：定下（resolved_via: autonomy，按选项转阶段），列进"替你定的"；item.revert 撤回后原待决变成本人定的问题，行标已撤回。
func TestAutonomyRowIsDecidedAndRevertible(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	id := e.item(t, map[string]any{"assignee": "wrk"})
	r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose, "recommend": "B", "question": "superseded by itm_x?"}))
	if err != nil || r.Routed.Routed != RoutedAuto || r.Via != ViaAutonomy || r.Choice != "B" || r.Basis == nil || r.Basis.Layer != LayerPreset || r.Basis.Preset != policy.PresetRoutine {
		t.Fatalf("routed: %+v %v", r, err)
	}
	it := e.get(t, id)
	if it.Phase != domain.PhaseDropped || it.Ask == nil || it.Ask.Resolution == nil || it.Ask.Resolution.ResolvedVia != ViaAutonomy || it.Ask.Class != domain.ClassClose {
		t.Fatalf("decided by the option's next phase: %+v", it)
	}
	ev := e.last(t, id, domain.EvDecisionRouted)
	list := e.autonomous(t)
	if ev.ResolvedVia != ViaAutonomy || len(list) != 1 || list[0].Item != id || list[0].Label != "no" || list[0].State != StateInEffect || list[0].Class != domain.ClassClose {
		t.Fatalf("decided for you: %+v %+v", ev, list)
	}
	e.must(t, owner, "item.revert", "", map[string]any{"id": id, "event": ev.Seq})
	back := e.get(t, id)
	if back.Phase != domain.PhaseNeedsInput || back.Ask == nil || back.Ask.Resolution != nil {
		t.Fatalf("reverted into a question for the owner: %+v", back)
	}
	if list := e.autonomous(t); len(list) != 1 || list[0].State != StateReverted {
		t.Fatalf("row marked reverted: %+v", list)
	}
	e.verify(t)
}

// 红线类问题只限本人回答（§14.3，决定 159）：卡上开了「替我拍板」的 Agent 答也是 20（person_only），也不能绕道转阶段或改掉类别；
// Web 本人没刚输过口令也能答。
func TestPersonOnlyQuestion(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{
		"agent_dlg": policy.DefaultCard().With(policy.GroupDecide, policy.GroupOrganize),
	})
	for _, class := range domain.RedLines {
		id := e.item(t, map[string]any{"assignee": "wrk"})
		r, err := e.ask(t, worker, id, ask(map[string]any{"class": class}))
		if err != nil || r.Routed.Routed != RoutedAsked || !r.PersonOnly || r.Phase != domain.PhaseNeedsInput {
			t.Fatalf("%s is asked, person-only: %+v %v", class, r, err)
		}
		for _, try := range []struct {
			cmd string
			in  map[string]any
		}{
			{"decision.answer", map[string]any{"id": id, "choice": "A"}},
			{"item.transition", map[string]any{"id": id, "to": "done", "reason": "x"}},
		} {
			_, err := e.do(delegate, try.cmd, "", try.in)
			var de *domain.Error
			if !errors.As(err, &de) || de.ExitCode() != domain.ExitWebOnly || de.Reason != authz.ReasonPersonOnly {
				t.Fatalf("%s: %s by an Agent with decide open: %v", class, try.cmd, err)
			}
		}
		if _, err := e.do(delegate, "item.update", "", map[string]any{"id": id, "ask": ask(map[string]any{"class": domain.ClassScope})}); exit(err) != domain.ExitUsage {
			t.Fatalf("%s: an Agent cannot change the class away: %v", class, err)
		}
		stale := owner
		stale.Fresh = false
		e.must(t, stale, "decision.answer", "", map[string]any{"id": id, "choice": "A"})
		if it := e.get(t, id); it.Phase != domain.PhaseOpen || it.Ask.Resolution == nil || it.Ask.Resolution.ResolvedVia != ViaWeb {
			t.Fatalf("%s: answered on the Web: %+v", class, it)
		}
	}
}

// 非红线的问题交给本人后，由权限卡决定 Agent 能否代答（决定 159）：没开「替我拍板」为 23（tier_closed）；开了能答，记 resolved_via: agent。
// 卡上没开「替我拍板」时自动的行降为本人定。
func TestOwnerQuestionAnsweredByDecideCard(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{
		"agent_dlg": policy.DefaultCard().With(policy.GroupDecide, policy.GroupOrganize),
	})
	for _, class := range []domain.AskClass{domain.ClassClose, domain.ClassScope, domain.ClassMergeOwn} {
		id := e.item(t, map[string]any{"assignee": "wrk"})
		r, err := e.ask(t, worker, id, ask(map[string]any{"class": class}))
		if err != nil || r.Routed.Routed != RoutedAsked || r.PersonOnly || r.Phase != domain.PhaseNeedsInput {
			t.Fatalf("%s is asked, not person-only: %+v %v", class, r, err)
		}
		if class == domain.ClassClose && (r.Basis == nil || !r.Basis.CardClosed) {
			t.Fatalf("the worker's card does not open deciding: %+v", r)
		}
		if _, err := e.do(worker, "decision.answer", "", map[string]any{"id": id, "choice": "A"}); exit(err) != domain.ExitTierClosed {
			t.Fatalf("%s: an Agent without decide: %v", class, err)
		}
		e.must(t, delegate, "decision.answer", "", map[string]any{"id": id, "choice": "A"})
		if it := e.get(t, id); it.Phase != domain.PhaseOpen || it.Ask.Resolution == nil || it.Ask.Resolution.ResolvedVia != ViaAgent {
			t.Fatalf("%s: answered by the Agent: %+v", class, it)
		}
	}
}

// 项目覆盖进第 3 层：项目把一行改成自动，本项目里的同类问题自动定下，依据记 project。
func TestProjectOverrideDecides(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetAskMe}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	r, err := e.do(owner, "project.create", "", map[string]any{"name": "p"})
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ ID string }
	_ = json.Unmarshal(r.Value, &p)
	if _, err := e.do(worker, "project.automation", "", map[string]any{"id": p.ID, "autonomy": map[string]string{"owner.close": "auto"}}); exit(err) != domain.ExitWebOnly {
		t.Fatalf("project automation is owner-only: %v", err)
	}
	if _, err := e.do(owner, "project.automation", "", map[string]any{"id": p.ID, "autonomy": map[string]string{"owner.everything": "auto"}}); exit(err) != domain.ExitUsage {
		t.Fatalf("unknown row: %v", err)
	}
	e.must(t, owner, "project.automation", "", map[string]any{"id": p.ID, "autonomy": map[string]string{"owner.close": "auto"}})
	id := e.item(t, map[string]any{"assignee": "wrk", "project": p.ID})
	out, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose}))
	if err != nil || out.Routed.Routed != RoutedAuto || out.Basis.Layer != LayerProject {
		t.Fatalf("project layer: %+v %v", out, err)
	}
	var it domain.Item
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { it, err = items.Get(tx, id); return })
	if it.Ask == nil || it.Ask.Resolution.ResolvedVia != ViaAutonomy {
		t.Fatalf("item: %+v", it)
	}
}

// A work-internal class is always decided with an option, never asked (§7.2): free text without options is 2 and the
// item does not move to needs_input.
func TestWorkClassNeedsOptions(t *testing.T) {
	e := setup(t)
	id := e.item(t, map[string]any{"assignee": "wrk"})
	a := map[string]any{"class": domain.ClassWorkFix, "question": "how to fix it?", "free_text": true}
	if _, err := e.ask(t, worker, id, a); exit(err) != domain.ExitUsage {
		t.Fatalf("work class without options: %v", err)
	}
	if it := e.get(t, id); it.Phase != domain.PhaseOpen || it.Ask != nil {
		t.Fatalf("the item stays as it was: %+v", it)
	}
}

// decision.routed for an automatic row stores its snapshot the way every item event does (§6.7): before has no version
// or times, and a body equal before and after is stored once (unchanged lists it); reverting still restores it.
func TestRoutedPayloadStoresTheBodyOnce(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	body := strings.Repeat("long body line\n", 600) // ~9 KB
	id := e.item(t, map[string]any{"assignee": "wrk", "body": body})
	if r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose, "recommend": "B"})); err != nil || r.Routed.Routed != RoutedAuto {
		t.Fatalf("routed: %+v %v", r, err)
	}
	ev := e.last(t, id, domain.EvDecisionRouted)
	var p struct {
		Before    map[string]json.RawMessage `json:"before"`
		Unchanged []string                   `json:"unchanged"`
		Routed    *Routed                    `json:"routed"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(ev.Payload), "long body line"); n != 600 || len(p.Unchanged) != 1 || p.Unchanged[0] != "body" || p.Routed == nil {
		t.Fatalf("body stored %d/600 lines, unchanged %v, %d bytes", n, p.Unchanged, len(ev.Payload))
	}
	for _, k := range []string{"created_at", "updated_at", "body"} {
		if _, ok := p.Before[k]; ok {
			t.Fatalf("before carries %s", k)
		}
	}
	if v := string(p.Before["version"]); v != "" && v != "0" { // the version belongs to the command pipeline
		t.Fatalf("before carries version %s", v)
	}
	if string(p.Before["phase"]) != `"needs_input"` || p.Before["ask"] == nil {
		t.Fatalf("before is the question for the owner: %s", ev.Payload)
	}
	e.must(t, owner, "item.revert", "", map[string]any{"id": id, "event": ev.Seq})
	if it := e.get(t, id); it.Phase != domain.PhaseNeedsInput || it.Body != body || it.Ask.Resolution != nil {
		t.Fatalf("reverted: phase %s, body kept %v", it.Phase, it.Body == body)
	}
	e.verify(t)
}

// *Decided for you* filtered by project pages in the query: a page is not emptied by rows of other projects while the
// cursor says there is more.
func TestAutonomousProjectFilterPages(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, map[string]policy.Card{"agent_wrk": policy.DefaultCard().With(policy.GroupDecide)})
	project := func(name string) string {
		r, err := e.do(owner, "project.create", "", map[string]any{"name": name})
		if err != nil {
			t.Fatal(err)
		}
		var p struct{ ID string }
		_ = json.Unmarshal(r.Value, &p)
		return p.ID
	}
	pa, pb := project("a"), project("b")
	for _, p := range []string{pa, pb, pb} { // the oldest is in a; the two newest fill a page of 2 with b
		id := e.item(t, map[string]any{"assignee": "wrk", "project": p})
		if r, err := e.ask(t, worker, id, ask(map[string]any{"class": domain.ClassClose})); err != nil || r.Routed.Routed != RoutedAuto {
			t.Fatalf("routed: %+v %v", r, err)
		}
	}
	var page []Autonomous
	var next string
	if err := e.st.View(bg, func(tx *store.Tx) (err error) {
		page, next, err = ListAutonomous(tx, AutonomousFilter{Project: pa, Limit: 2})
		return
	}); err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].Project != pa || next != "" {
		t.Fatalf("page %+v next %q", page, next)
	}
}

// The autonomy policy also settles a question the owner writes on the Web with an automatic class; that row of
// *Decided for you* is revertible like any other (the policy decided it, not the owner).
func TestOwnerAskedAutonomyDecisionIsRevertible(t *testing.T) {
	e := setup(t)
	e.setAutonomy(t, policy.Autonomy{Preset: policy.PresetRoutine}, nil)
	id := e.item(t, map[string]any{"assignee": "wrk"})
	if r, err := e.ask(t, owner, id, ask(map[string]any{"class": domain.ClassClose})); err != nil || r.Routed.Routed != RoutedAuto || r.Via != ViaAutonomy {
		t.Fatalf("routed: %+v %v", r, err)
	}
	ev := e.last(t, id, domain.EvDecisionRouted)
	if list := e.autonomous(t); len(list) != 1 || list[0].State != StateInEffect {
		t.Fatalf("decided for you: %+v", list)
	}
	e.must(t, owner, "item.revert", "", map[string]any{"id": id, "event": ev.Seq})
	if it := e.get(t, id); it.Phase != domain.PhaseNeedsInput || it.Ask.Resolution != nil {
		t.Fatalf("reverted into a question for the owner: %+v", it)
	}
	if list := e.autonomous(t); len(list) != 1 || list[0].State != StateReverted {
		t.Fatalf("row marked reverted: %+v", list)
	}
}
