//go:build e2e

package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 手写的 APA 形态 AGENTS.md：一级标题、前言、带 ### 子节的小节。
const handAPA = "# AGENTS.md\n\n给在本仓库工作的 coding agent 的规则。\n\n## 权威顺序\n\n- 设计文档优先。\n\n## 架构红线\n\n### 依赖方向\n\n- Web 只调用 HTTP API。\n\n## 红线检查\n\n- 提交前运行红线检查。\n"

// TestGuidelineImportAndContextInjection 对应评估报告的验收点：手写 AGENTS.md 经检查→漂移→合回→确认→sync 导入为项目规范；
// apa context 按工作目录 AGENTS.md 的 hash 决定给指向还是正文（一致 / 同内容手写 / 过期 / 缺失 / 不在检出 / 超过 64KB）。
func TestGuidelineImportAndContextInjection(t *testing.T) {
	f := setup(t, "")
	prj := f.Projects["acc-open"]
	remote, co := bareAndClone(t, t.TempDir(), "imp", map[string]string{"AGENTS.md": handAPA})
	host, _ := os.Hostname()
	f.webOK("POST", "/projects/"+prj+"/repos", `{"op":"add_remote","remote":"`+remote+`"}`, 200)
	f.webOK("POST", "/projects/"+prj+"/repos", `{"op":"set_checkout","remote":"`+remote+`","host":"`+host+`","path":"`+co+`"}`, 200)
	inject := func(dir string, args ...string) string {
		t.Helper()
		code, out, errs := f.apaEnv(f.DEL, dir, nil, append([]string{"context", "--format", "inject"}, args...)...)
		if code != 0 {
			t.Fatalf("apa context 退出码 %d: %s%s", code, out, errs)
		}
		return out
	}
	material := func() (id, current string) {
		t.Helper()
		for _, m := range decode[struct{ Materials []gmaterial }](t, f.webOK("GET", "/materials?project="+prj, "", 200)).Materials {
			if m.Kind == "guideline" {
				return m.ID, m.CurrentRev
			}
		}
		return "", ""
	}

	lacks(t, "导入前没有生效的规范", inject(co), "项目规范")

	// 导入：首次检查即漂移 → 本人合回 → 确认。
	vd := decode[verdict](t, f.in(co, f.OBS, 11, "agents", "check").Stdout)
	f.webOK("POST", "/items/"+vd.Item+"/decide", `{"choice":"merge"}`, 200)
	gid, _ := material()
	if gid == "" {
		t.Fatal("合回应新建项目规范")
	}
	f.webOK("POST", "/revisions/"+f.proposedRev(gid)+"/confirm", "{}", 200)

	// 确认后、sync 前：检出里那份手写文件与规范同内容，只给指向，不加载两份。
	contains(t, "同内容的手写文件", inject(co), "项目规范：已在工作目录的 AGENTS.md")
	// sync 把手写文件换成渲染（不再当作新的手改），保留原标题与小节名。
	f.in(co, f.OBS, 0, "agents", "sync")
	file := readFile(t, filepath.Join(co, "AGENTS.md"))
	contains(t, "写回的 AGENTS.md", file, "<!-- apa:managed rev=", "\n# AGENTS.md\n", "### 依赖方向", "## 红线检查")
	if n := len(f.driftItems(remote)); n != 0 {
		t.Fatalf("导入后 sync 不应再生成漂移事项：%d", n)
	}
	contains(t, "一致", inject(co), "项目规范：已在工作目录的 AGENTS.md")
	lacks(t, "一致时不带正文", inject(co), "给在本仓库工作的 coding agent 的规则")

	// 修订：提交 → 本人确认 → 检出里的成了旧版，给正文并提示 sync（不自动 sync）。
	_, cur := material()
	f.webOK("POST", "/materials/"+gid+"/revisions", `{"content":`+toJSON(strings.TrimSpace(handAPA)+"\n\n## 新增\n\n- 新规矩：合并前跑 e2e。")+`,"reason":"补规矩","based_on":"`+cur+`"}`, 201)
	f.webOK("POST", "/revisions/"+f.proposedRev(gid)+"/confirm", "{}", 200)
	out := inject(co)
	contains(t, "过期", out, "工作目录的 AGENTS.md 是旧版", "apa agents sync", "新规矩：合并前跑 e2e")
	eq(t, "不自动 sync", readFile(t, filepath.Join(co, "AGENTS.md")), file)
	f.in(co, f.OBS, 0, "agents", "sync")
	contains(t, "sync 后一致", inject(co), "项目规范：已在工作目录的 AGENTS.md")

	// 缺失；不在检出里（指定项目）。
	if err := os.Remove(filepath.Join(co, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	contains(t, "缺失", inject(co), "检出里没有 AGENTS.md", "新规矩")
	elsewhere := t.TempDir()
	contains(t, "不在检出里", inject(elsewhere, "--project", prj), "当前目录不是本项目仓库的检出", "新规矩")

	// 超过 64KB：只给查看入口。
	_, cur = material()
	big := "## 规则清单\n\n" + strings.Repeat("- 一条很长的规则，说明某个模块改动时必须同步的事项。\n", 1200)
	f.webOK("POST", "/materials/"+gid+"/revisions", `{"content":`+toJSON(big)+`,"reason":"大","based_on":"`+cur+`"}`, 201)
	f.webOK("POST", "/revisions/"+f.proposedRev(gid)+"/confirm", "{}", 200)
	out = inject(elsewhere, "--project", prj)
	contains(t, "超过上限", out, "超过 64KB 不随附", "apa material show "+gid)
	lacks(t, "超过上限不带正文", out, "一条很长的规则")
	code, js, _ := f.apaEnv(f.DEL, elsewhere, nil, "context", "--project", prj)
	if code != 0 {
		t.Fatalf("context json: %d", code)
	}
	g := decode[struct {
		Project struct {
			Guideline struct{ Mode, State, Material string }
		}
	}](t, js).Project.Guideline
	if g.Mode != "link" || g.State != "elsewhere" || g.Material != gid {
		t.Fatalf("JSON 里的规范判定：%+v", g)
	}
}
