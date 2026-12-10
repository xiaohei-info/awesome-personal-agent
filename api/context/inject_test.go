package context

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

type injectionRow struct {
	ID      string   `json:"id"`
	Timings []string `json:"timings"`
	Trigger string   `json:"trigger"`
	Custom  bool     `json:"custom"`
	Can     bool     `json:"customizable"`
	Text    string   `json:"text"`
	Builtin string   `json:"builtin"`
	Length  int      `json:"length"`
	Version string   `json:"version"`
}

func (e *env) injections() []injectionRow {
	e.t.Helper()
	rec := e.do("GET", "/v1/injections", "", e.web)
	var out struct {
		Injections []injectionRow `json:"injections"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		e.t.Fatalf("injections: %d %s", rec.Code, rec.Body)
	}
	return out.Injections
}

func (e *env) instructions(mod func(*http.Request)) string {
	e.t.Helper()
	rec := e.do("GET", "/v1/instructions", "", mod)
	var out struct{ Text string }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		e.t.Fatalf("instructions: %d %s", rec.Code, rec.Body)
	}
	return out.Text
}

// 注入清单与实际渲染一致：每处都在、顺序同登记；常驻说明的长度是默认卡实际拿到的那份（与 GET /instructions 相同），
// 版本随内容变；设置里自定义之后清单标"自定义"、内置正文另给，Agent 拿到的就是自定义的那份。
func TestInjectionListMatchesWhatIsRendered(t *testing.T) {
	e := setup(t)
	rows := e.injections()
	if len(rows) != len(inject.Entries) {
		t.Fatalf("rows: %d", len(rows))
	}
	for i, r := range rows {
		if r.ID != inject.Entries[i].ID || r.Version != inject.Version(r.Text) || r.Trigger == "" || len(r.Timings) == 0 {
			t.Fatalf("row %d: %+v", i, r)
		}
	}
	agent := e.token(auth.Delegate, "s1") // 没有归属的钥匙取默认卡
	st := rows[0]
	if st.ID != inject.Standing || !st.Can || st.Custom || st.Text != inject.Template(inject.Standing) || st.Length != utf8.RuneCountInString(e.instructions(agent)) {
		t.Fatalf("standing row: %+v", st)
	}
	for _, r := range rows {
		if r.ID == inject.RunTask && !strings.Contains(r.Text, "你在子事项 {item_id} 上自己完成工作") {
			t.Fatalf("run-task text comes from the background-run pack: %q", r.Text)
		}
		if r.ID != inject.Standing && r.Can {
			t.Fatalf("only the standing instructions are customizable: %s", r.ID)
		}
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
			p.Injection.Standing = "CUSTOM\n[decide] only with decide"
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st = e.injections()[0]
	if !st.Custom || st.Text != "CUSTOM\n[decide] only with decide\n" || st.Builtin != inject.Template(inject.Standing) || st.Version == rows[0].Version {
		t.Fatalf("custom standing row: %+v", st)
	}
	if got := e.instructions(agent); got != "CUSTOM\n" || st.Length != utf8.RuneCountInString(got) {
		t.Fatalf("agent gets the custom text, rendered for its card: %q (list says %d)", got, st.Length)
	}
}

// apa pending 与 apa pending told：列出等本人处理的事并按会话标提醒节奏；提过之后不再标"没提过"；不认识的键与没有会话都拒。
func TestPendingAndTold(t *testing.T) {
	e := setup(t)
	agent := e.token(auth.Delegate, "s1")
	rec := e.do("POST", "/v1/items", `{"kind":"task","title":"Agent 提的建议","reason":"r"}`, agent) // 默认卡：Agent 建的是建议
	var prop struct{ ID string }
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &prop) != nil {
		t.Fatalf("propose: %d %s", rec.Code, rec.Body)
	}
	list := func() map[string]map[string]any {
		t.Helper()
		rec := e.do("GET", "/v1/pending", "", agent)
		var out struct {
			Pending []map[string]any `json:"pending"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("pending: %d %s", rec.Code, rec.Body)
		}
		m := map[string]map[string]any{}
		for _, p := range out.Pending {
			m[p["key"].(string)] = p
		}
		return m
	}
	key := "proposal:" + prop.ID
	p, ok := list()[key]
	if !ok || p["mention"] != "new" || p["proxy"].(map[string]any)["reason"] != "tier_closed" || p["proxy"].(map[string]any)["group"] != "decide" {
		t.Fatalf("pending row: %+v", p)
	}
	if rec := e.do("POST", "/v1/context/told", `{"keys":["`+key+`"]}`, agent); rec.Code != 200 {
		t.Fatalf("told: %d %s", rec.Code, rec.Body)
	}
	if p := list()[key]; p["mention"] != nil || p["told_at"] == nil {
		t.Fatalf("after told: %+v", p)
	}
	if rec := e.do("POST", "/v1/context/told", `{"keys":["proposal:nope"]}`, agent); rec.Code != 404 {
		t.Fatalf("unknown key: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/context/told", `{"keys":["`+key+`"]}`, e.token(auth.Delegate, "")); rec.Code != 400 {
		t.Fatalf("no session: %d %s", rec.Code, rec.Body)
	}
}

// 代办约定（决定 137）：出厂为空时常驻说明后面什么都不加；本人写了就接在后面（跟随内置与自定义都接），一条一行。
func TestInstructionsCarryStandingRules(t *testing.T) {
	e := setup(t)
	agent := e.token(auth.Delegate, "s1")
	if got := e.instructions(agent); strings.Contains(got, "standing rules") || !strings.HasSuffix(got, inject.RenderStanding(inject.Template(inject.Standing), policy.DefaultCard(), time.Now())) {
		t.Fatalf("no rules, nothing appended: %q", got)
	}
	set := func(standing, rules string) {
		t.Helper()
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
				p.Injection.Standing, p.Injection.StandingRules = standing, rules
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	set("", "团队 A：他人 PR 评审请求直接接下派审\n\n- 周报草稿直接发给我看")
	want := inject.StandingRulesText([]string{"团队 A：他人 PR 评审请求直接接下派审", "周报草稿直接发给我看"})
	if got := e.instructions(agent); !strings.HasPrefix(got, "# APA (standing instructions)") || !strings.HasSuffix(got, want) ||
		!strings.Contains(want, "\n- 周报草稿直接发给我看\n") {
		t.Fatalf("rules follow the built-in text: %q", got)
	}
	set("CUSTOM", "只此一条")
	if got := e.instructions(agent); got != "CUSTOM\n"+inject.StandingRulesText([]string{"只此一条"}) {
		t.Fatalf("rules follow a custom text too: %q", got)
	}
}
