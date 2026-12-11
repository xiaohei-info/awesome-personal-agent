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

// agentToken is a delegate key of the Agent declaration agent (its permission card is keyed by it).
func (e *env) agentToken(agent string) func(*http.Request) {
	e.t.Helper()
	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: agent, Harness: "h"})
		secret = s
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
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
	standing, _, _ := strings.Cut(e.instructions(agent), "\nThe user's autonomy policy") // 自治约定摘要是另一处登记，长度各算各的
	if st.ID != inject.Standing || !st.Can || st.Custom || st.Text != inject.Template(inject.Standing) || st.Length != utf8.RuneCountInString(standing) {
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
	if got, _, _ := strings.Cut(e.instructions(agent), "\nThe user's autonomy policy"); got != "CUSTOM\n" || st.Length != utf8.RuneCountInString(got) {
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

// 自治约定（决定 138）：常驻说明后面接自治约定摘要（跟随内置与自定义都接），按调用者的权限卡标出被卡收紧的行；本人写了补充说明就接在最后。
func TestInstructionsCarryAutonomy(t *testing.T) {
	e := setup(t)
	agent := e.token(auth.Delegate, "s1")
	now := time.Now()
	if got := e.instructions(agent); !strings.HasPrefix(got, inject.RenderStanding(inject.Template(inject.Standing), policy.DefaultCard(), now)) ||
		!strings.Contains(got, "\nThe user decides: owner.accept.review") || strings.Contains(got, "supplement") {
		t.Fatalf("a new install asks first, no supplement: %q", got)
	}
	set := func(standing string, a policy.Autonomy) {
		t.Helper()
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
				p.Injection.Standing, p.Autonomy = standing, a
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	set("", policy.Autonomy{Preset: policy.PresetRoutine, Supplement: "评审任务书必读 AGENTS.md"})
	got := e.instructions(agent)
	if !strings.HasPrefix(got, "# APA (standing instructions)") || !strings.HasSuffix(got, "\n评审任务书必读 AGENTS.md\n") ||
		!strings.Contains(got, "your card does not allow deciding for the user: owner.accept.review, owner.close") {
		t.Fatalf("the default card does not open deciding: the automatic rows ask the user, supplement last: %q", got)
	}
	// A card that opens "Decide for me" only in some projects: the automatic rows are automatic there, not closed.
	limited := e.agentToken("agent_p")
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
			if p.AgentCards == nil {
				p.AgentCards = map[string]policy.Card{}
			}
			c := policy.DefaultCard().With(policy.GroupDecide)
			c.DecideProjects = []string{"prj_a"}
			p.AgentCards["agent_p"] = c
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.instructions(limited); strings.Contains(got, "your card does not allow") ||
		!strings.Contains(got, "only in the projects your card allows deciding for the user (prj_a); elsewhere the user decides: owner.accept.review, owner.close") {
		t.Fatalf("project-limited card: %q", got)
	}
	set("CUSTOM", policy.Autonomy{Preset: policy.PresetFull})
	if got := e.instructions(agent); !strings.HasPrefix(got, "CUSTOM\n\nThe user's autonomy policy") {
		t.Fatalf("the summary follows a custom text too: %q", got)
	}
}
