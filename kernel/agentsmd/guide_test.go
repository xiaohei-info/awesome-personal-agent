package agentsmd

import (
	"context"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) guide(t *testing.T, project string, rep Report) *Guide {
	t.Helper()
	var g *Guide
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { g, err = e.svc.Guide(tx, project, rep); return }); err != nil {
		t.Fatal(err)
	}
	return g
}

func wantGuide(t *testing.T, g *Guide, state, mode string) {
	t.Helper()
	if g == nil || g.State != state || g.Mode != mode {
		t.Fatalf("want %s/%s, got %+v", state, mode, g)
	}
	if (mode == ModeBody || mode == ModeFile) != (g.Content != "") {
		t.Fatalf("content only in body and file modes: %+v", g)
	}
}

// 注入与去重（§12.5）：文件就是当前渲染只给指向；过期、缺失、手改、不在检出里、无仓库都给正文；不写检查记录。
func TestGuideStatesFollowWorkdirFile(t *testing.T) {
	e := setup(t)
	if g := e.guide(t, e.prj, Report{}); g != nil {
		t.Fatalf("no guideline, nothing to give: %+v", g)
	}
	mat := e.guideline(t, e.prj, projGuideline)
	v1 := e.view(t)

	g := e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(v1.Content)})
	wantGuide(t, g, GuideCurrent, ModePointer)
	if g.Material != mat || g.Rev == "" || g.Version == "" || g.Bytes == 0 {
		t.Fatalf("pointer still names the guideline and its version: %+v", g)
	}
	// 同一仓库的另一种写法也认。
	wantGuide(t, e.guide(t, e.prj, Report{Repo: "git@example.com:acme/app.git", Hash: FileHash(v1.Content)}), GuideCurrent, ModePointer)

	e.guideline(t, e.prj, projGuideline+"\n\n## 新增\n\n- 新规矩")
	g = e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(v1.Content)})
	wantGuide(t, g, GuideStale, ModeBody)
	if !strings.Contains(g.Content, "- 新规矩") {
		t.Fatalf("stale gives the current guideline: %q", g.Content)
	}
	wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Missing: true}), GuideMissing, ModeBody)
	wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(edited(e.view(t)))}), GuideDrift, ModeBody)
	wantGuide(t, e.guide(t, e.prj, Report{}), GuideElsewhere, ModeBody)
	wantGuide(t, e.guide(t, e.prj, Report{Repo: "https://example.com/acme/other.git", Hash: "x"}), GuideElsewhere, ModeBody)

	// 无仓库项目：只有正文可给。
	other := e.id(t, e.must(t, owner, "project.create", map[string]any{"name": "no-repo"}))
	e.guideline(t, other, "## 约定\n\n- 只写中文")
	wantGuide(t, e.guide(t, other, Report{Repo: repo, Hash: FileHash(v1.Content)}), GuideNoRepo, ModeBody)

	// 判定只读：不落检查记录。
	if e.view(t).LastCheck != nil {
		t.Fatal("guide must not record a check")
	}
	// 远程运行：读不了账本，随提示词带正文。
	var r *Guide
	e.st.View(bg, func(tx *store.Tx) (err error) { r, err = RemoteGuide(tx, e.prj, ""); return })
	wantGuide(t, r, GuideRemote, ModeBody)
	e.noErrors(t)
}

// 全局规范也在正文里；只有全局规范的项目照样给。
func TestGuideIncludesGlobalGuideline(t *testing.T) {
	e := setup(t)
	gid := e.guideline(t, "", "## 全局\n\n- 说中文")
	g := e.guide(t, e.prj, Report{})
	wantGuide(t, g, GuideElsewhere, ModeBody)
	if g.Global != gid || g.Material != "" || !strings.Contains(g.Content, "## 全局规范") {
		t.Fatalf("%+v", g)
	}
}

// Over 64KB a session gets only the view entry, no body; a remote run gets the body for the run-directory file;
// when the file matches it is still only a pointer.
func TestGuideOverCapGivesLinkOnly(t *testing.T) {
	e := setup(t)
	big := "## 规则清单\n\n" + strings.Repeat("- 一条很长的规则，说明某个模块改动时必须同步的事项。\n", 1200)
	if len(big) <= GuideCap {
		t.Fatalf("fixture must exceed the cap: %d", len(big))
	}
	e.guideline(t, e.prj, big)
	g := e.guide(t, e.prj, Report{Repo: repo, Missing: true})
	wantGuide(t, g, GuideMissing, ModeLink)
	if g.Bytes <= GuideCap {
		t.Fatalf("bytes is the full length: %+v", g)
	}
	wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(e.view(t).Content)}), GuideCurrent, ModePointer)
	var r *Guide
	e.st.View(bg, func(tx *store.Tx) (err error) { r, err = RemoteGuide(tx, e.prj, ""); return })
	wantGuide(t, r, GuideRemote, ModeFile)
	if r.Content != normalize(big) {
		t.Fatalf("a remote run gets the full body to write to %s: %d bytes", GuideFile, len(r.Content))
	}
}

// apaShaped 是 APA 仓库 AGENTS.md 的形态：一级标题与前言、"## " 小节下带 "### " 子节，没有 managed 头部。
const apaShaped = `# AGENTS.md

给在本仓库工作的 coding agent 的规则。

**项目状态**：v0.1 已实现。

## 权威顺序

` + "`docs/` 设计文档 > `AGENTS.md` > CI 与代码 > `README.md`。" + `

## 架构红线

### 依赖方向

- Web、CLI 只调用 HTTP API。

### 内核边界

- 唯一外呼出口。

## 红线检查

- 提交前运行 ` + "`go run ./tools/redline`" + `。
`

// bnwatchShaped 是仓迹的形态：版本流水与规则清单已并入 docs/RULES.md，只剩做事规范，但仍有测试按小节名引用。
var bnwatchShaped = "# 仓迹 AGENTS.md\n\n## 工作方式\n\n- 改行为同步 docs/RULES.md。\n\n## 结构检查\n\n" +
	strings.Repeat("- archcheck 按本节核对模块边界与命名。\n", 1500)

// 导入（检查→漂移→合回→确认→sync）两种形态：保留原标题与小节名；导入前后同内容的手写文件不重复给。
func TestImportHandWrittenShapes(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		mode       string // 文件是旧的手写版时，给法
		heads      []string
	}{
		{"apa", apaShaped, ModeBody, []string{"# AGENTS.md", "## 权威顺序", "### 依赖方向", "## 红线检查"}},
		{"bnwatch", bnwatchShaped, ModeLink, []string{"# 仓迹 AGENTS.md", "## 工作方式", "## 结构检查"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			v := e.check(t, observer, tc.file)
			if v.State != StateDrift {
				t.Fatalf("a hand-written file is drift on first check: %+v", v)
			}
			out := e.resolve(t, owner, v.Item, ChoiceMerge)
			// 合回只是 proposed：确认前没有生效的规范，不给。
			if g := e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(tc.file)}); g != nil {
				t.Fatalf("nothing is given before the owner confirms: %+v", g)
			}
			e.must(t, owner, "revision.confirm", map[string]any{"id": out.Revision})
			e.noErrors(t)
			// 确认后、sync 前：检出里还是那份手写文件，内容与规范一样——只给指向，不加载两份。
			wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(tc.file)}), GuideSame, ModePointer)
			r := e.view(t)
			if !strings.HasPrefix(r.Content, headerPrefix+"managed") {
				t.Fatalf("rendering starts with the managed header:\n%s", r.Content[:200])
			}
			for _, h := range tc.heads {
				if !strings.Contains(r.Content, "\n"+h+"\n") {
					t.Fatalf("import keeps heading %q", h)
				}
			}
			s := e.sync(t, tc.file)
			if !s.Write {
				t.Fatalf("sync writes the rendering over the old hand-written file: %+v", s)
			}
			wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(s.Content)}), GuideCurrent, ModePointer)
			// 之后改规范：检出里那份成了旧版，按大小给正文或入口。
			e.guideline(t, e.prj, FileBody(tc.file)+"\n\n## 新增\n\n- 新规矩")
			wantGuide(t, e.guide(t, e.prj, Report{Repo: repo, Hash: FileHash(s.Content)}), GuideStale, tc.mode)
		})
	}
}

// A remote run whose working directory comes from the default branch gets a pointer only while that branch's AGENTS.md
// is the current rendering (§12.5); never read, stale, edited or missing carry the body.
func TestRemoteGuidePointsAtCurrentDefaultBranch(t *testing.T) {
	e := setup(t)
	e.guideline(t, e.prj, projGuideline)
	var file string
	exists := true
	e.fetch = func(context.Context, string) (string, bool, error) { return file, exists, nil }
	read := func() {
		t.Helper()
		if _, err := e.svc.Trigger(bg, repo, []string{FileName}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(from, state, mode string) {
		t.Helper()
		var g *Guide
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { g, err = RemoteGuide(tx, e.prj, from); return }); err != nil {
			t.Fatal(err)
		}
		wantGuide(t, g, state, mode)
	}

	want(repo, GuideRemote, ModeBody) // the default branch was never read
	v1 := e.view(t)
	file = v1.Content
	read()
	want(repo, GuideCurrent, ModePointer)
	want("", GuideRemote, ModeBody) // the run gets no repository

	// A check from some checkout is not the default branch and does not replace what was read there.
	e.must(t, owner, "agents.check", map[string]any{"repo": repo, "host": "laptop", "missing": true})
	want(repo, GuideCurrent, ModePointer)

	e.guideline(t, e.prj, projGuideline+"\n\n## 新增\n\n- 新规矩")
	want(repo, GuideRemote, ModeBody) // the default branch still has the old rendering
	file = edited(e.view(t))
	read()
	want(repo, GuideRemote, ModeBody)
	file = e.view(t).Content
	read()
	want(repo, GuideCurrent, ModePointer)
	exists = false
	read()
	want(repo, GuideRemote, ModeBody)
	e.noErrors(t)
}

// The pointer needs the latest rendering to be of this project and of the revisions now in effect (§12.5).
func TestRemoteGuideFollowsRevisionsInEffect(t *testing.T) {
	e := setup(t)
	e.guideline(t, "", "## 全局\n\n- 说中文")
	mat := e.guideline(t, e.prj, projGuideline)
	var first string
	e.st.View(bg, func(tx *store.Tx) (err error) { _, first, err = guideline(tx, e.prj); return })
	e.guideline(t, e.prj, projGuideline+"\n\n## 新增\n\n- 新规矩")
	var file string
	e.fetch = func(context.Context, string) (string, bool, error) { return file, true, nil }
	read := func() {
		t.Helper()
		file = e.view(t).Content
		if _, err := e.svc.Trigger(bg, repo, []string{FileName}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(state, mode string) {
		t.Helper()
		var g *Guide
		if err := e.st.View(bg, func(tx *store.Tx) (err error) { g, err = RemoteGuide(tx, e.prj, repo); return }); err != nil {
			t.Fatal(err)
		}
		wantGuide(t, g, state, mode)
	}
	read()
	want(GuideCurrent, ModePointer)

	// A revert renders again, and the default branch still has the reverted text.
	e.must(t, owner, "material.revert", map[string]any{"id": mat, "to": first, "reason": "r"})
	if strings.Contains(e.view(t).Content, "- 新规矩") {
		t.Fatal("material.revert must render again")
	}
	want(GuideRemote, ModeBody)
	read()
	want(GuideCurrent, ModePointer)

	// A new revision with the same text still counts as current.
	e.guideline(t, e.prj, projGuideline+"\n")
	want(GuideCurrent, ModePointer)

	// Only the kernel's own read speaks for the default branch.
	e.must(t, observer, "agents.check", map[string]any{"repo": repo, "host": defaultBranch, "missing": true})
	want(GuideCurrent, ModePointer)

	// Purged without a new rendering: only the global guideline is left, which the file does not match.
	if err := e.st.Update(bg, func(tx *store.Tx) error { _, err := materials.Purge(tx, mat); return err }); err != nil {
		t.Fatal(err)
	}
	want(GuideRemote, ModeBody)
	e.noErrors(t)
}
