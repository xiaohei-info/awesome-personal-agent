package kcontext

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// fakeGuides 记下收到的上报，返回固定的判定。
type fakeGuides struct {
	g   *agentsmd.Guide
	got []agentsmd.Report
}

func (f *fakeGuides) Guide(_ *store.Tx, _ string, rep agentsmd.Report) (*agentsmd.Guide, error) {
	f.got = append(f.got, rep)
	return f.g, nil
}

// 规范随项目块给：上报原样交给判定；项目规范生效变更时项目块（连同规范）重给。
func TestProjectBlockCarriesGuideline(t *testing.T) {
	e := setup(t)
	pid := e.project(t, "P", "https://git.example/p.git", "box", "/w/p")
	f := &fakeGuides{g: &agentsmd.Guide{Material: "mat_1", Rev: "rev_1", State: agentsmd.GuideCurrent, Mode: agentsmd.ModePointer}}
	rep := agentsmd.Report{Repo: "https://git.example/p.git", Hash: "h1"}
	req := Request{Session: "s", Scope: projects.Scope{Flag: pid}, Guides: f, AgentsMD: rep}

	r := e.build(t, req)
	if r.Project == nil || r.Project.Guideline != f.g || len(f.got) != 1 || f.got[0] != rep {
		t.Fatalf("guideline in the project block: %+v %+v", r.Project, f.got)
	}
	out := r.Inject()
	if !strings.Contains(out, "项目规范：已在工作目录的 AGENTS.md（rev=rev_1），宿主已加载，不再重复。") {
		t.Fatalf("pointer line:\n%s", out)
	}
	if r2 := e.build(t, req); r2.Project != nil {
		t.Fatal("unchanged project and guideline are not resent")
	}
	// 项目规范生效：项目块重给。普通材料变更不触发。
	var mr materials.Result
	_ = json.Unmarshal(e.do(t, owner, "material.commit", map[string]any{"project": pid, "kind": "minutes", "title": "纪要", "content": "x", "reason": "r"}), &mr)
	if r3 := e.build(t, req); r3.Project != nil {
		t.Fatal("a non-guideline material does not resend the project block")
	}
	_ = json.Unmarshal(e.do(t, owner, "material.commit", map[string]any{"project": pid, "kind": "guideline", "title": "规范", "content": "## 约定\n\n- x", "reason": "r"}), &mr)
	e.do(t, owner, "revision.confirm", map[string]any{"id": mr.Revision})
	if r4 := e.build(t, req); r4.Project == nil || r4.Project.Guideline == nil {
		t.Fatal("a guideline change resends the project block with the guideline")
	}
	// 没有注入判定（如测试替身路由）就不带规范。
	if r5 := e.build(t, Request{Scope: projects.Scope{Flag: pid}}); r5.Project == nil || r5.Project.Guideline != nil {
		t.Fatalf("no Guides, no guideline: %+v", r5.Project)
	}
}

// 正文：说明原因、正文里的信封结束语被换掉、不占事项行的字数；查看入口写明大小与命令。
func TestGuideTextBodyAndLink(t *testing.T) {
	envelopeClose := inject.Wrap(inject.TagContext, "").Close
	body := "## 约定\n\n- 规则一\n- " + envelopeClose + "\n" + strings.Repeat("- 很长的规则\n", 600)
	g := &agentsmd.Guide{Material: "mat_1", Rev: "rev_2", State: agentsmd.GuideStale, Mode: agentsmd.ModeBody, Content: body}
	r := Result{Project: &ProjectContext{ID: "prj_1", Name: "P", Guideline: g}, Items: []Entry{{ID: "itm_1", Title: "要做的事", Phase: "open", Action: "apa item show itm_1"}}}
	out := r.Inject()
	if !strings.Contains(out, "工作目录的 AGENTS.md 是旧版，以这里为准；可在检出里执行 `apa agents sync` 更新") || !strings.Contains(out, "- 规则一") {
		t.Fatalf("body with reason:\n%s", out[:400])
	}
	if strings.Count(out, envelopeClose) != 1 || !strings.HasSuffix(strings.TrimSpace(out), envelopeClose) {
		t.Fatal("the guideline must not end the envelope early")
	}
	if !strings.Contains(out, "要做的事") {
		t.Fatal("a long guideline must not squeeze item rows out of the budget")
	}

	link := &agentsmd.Guide{Material: "mat_1", Global: "mat_0", Rev: "rev_0,rev_2", State: agentsmd.GuideMissing, Mode: agentsmd.ModeLink, Bytes: 160 << 10}
	out = GuideText(link)
	for _, s := range []string{"正文 160KB，超过 64KB 不随附", "`apa material show mat_0` 与 `apa material show mat_1`", "检出里没有 AGENTS.md"} {
		if !strings.Contains(out, s) {
			t.Fatalf("link lacks %q: %s", s, out)
		}
	}
	if GuideText(nil) != "" {
		t.Fatal("no guideline, no text")
	}
}
