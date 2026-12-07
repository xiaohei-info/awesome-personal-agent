package background

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Remote runs cannot read the ledger (§12.5): a guideline within GuideCap rides in the start prompt; above it the body is
// written to guideline.md in the run directory and the prompt gives only its path; no guideline, nothing carried.
func TestRemoteGuideInPrompt(t *testing.T) {
	e := setup(t, 0)
	e.svc.Attach(e.x)
	e.declareStartable()
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "P"}).Value, &p)
	start := func() (prompt, dir string) {
		t.Helper()
		parent := e.newItem("ship it", nil, map[string]any{"project": p.ID})
		e.open(parent)
		e.must(owner, "delegate.create", map[string]any{"parent": parent, "assignee": "px.far", "start": true})
		dir = filepath.Join(e.runs, e.waitResult().Run.ID)
		b, err := os.ReadFile(filepath.Join(dir, "prompt.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b), dir
	}
	noFile := func(dir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dir, agentsmd.GuideFile)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("no %s when the body is inline or absent: %v", agentsmd.GuideFile, err)
		}
	}
	set := func(content string) {
		t.Helper()
		in := map[string]any{"project": p.ID, "kind": "guideline", "title": "P 规范", "content": content, "reason": "r"}
		_ = e.st.View(bg, func(tx *store.Tx) error {
			ms, _ := materials.List(tx, p.ID)
			for _, m := range ms {
				in = map[string]any{"id": m.ID, "content": content, "reason": "r", "based_on": m.CurrentRev}
			}
			return nil
		})
		var r materials.Result
		_ = json.Unmarshal(e.must(owner, "material.commit", in).Value, &r)
		e.must(owner, "revision.confirm", map[string]any{"id": r.Revision})
	}

	prompt, dir := start()
	if strings.Contains(prompt, "项目规范") {
		t.Fatalf("no guideline, nothing attached: %q", prompt)
	}
	noFile(dir)

	set("## 约定\n\n- 提交前跑测试")
	prompt, dir = start()
	if !strings.Contains(prompt, "----- 项目规范 -----\n## 约定\n\n- 提交前跑测试\n----- 项目规范结束 -----") {
		t.Fatalf("body attached: %q", prompt)
	}
	noFile(dir)

	// About 41KB of CJK text: over the old 32KB cap, still inline under 64KB.
	mid := "## 规则\n\n" + strings.Repeat("- 一条中等长度的规则，说明改动时要同步的事项。\n", 600)
	if len(mid) <= 32<<10 || len(mid) > agentsmd.GuideCap {
		t.Fatalf("fixture must sit between 32KB and the cap: %d", len(mid))
	}
	set(mid)
	if prompt, dir = start(); !strings.Contains(prompt, "一条中等长度的规则") {
		t.Fatal("a body under 64KB rides in the prompt")
	}
	noFile(dir)

	big := "## 规则\n\n" + strings.Repeat("- 很长的一条规则，说明改动时要同步的事项。\n", 1600)
	if len(big) <= agentsmd.GuideCap {
		t.Fatalf("fixture must exceed the cap: %d", len(big))
	}
	set(big)
	prompt, dir = start()
	path := filepath.Join(dir, agentsmd.GuideFile)
	if !strings.Contains(prompt, "超过 64KB 不随提示词，已存为 "+path) || strings.Contains(prompt, "很长的一条规则") {
		t.Fatalf("over the cap the prompt gives only the file path: %q", prompt)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "很长的一条规则") || len(b) <= agentsmd.GuideCap {
		t.Fatalf("the full body is in %s: %d %v", path, len(b), err)
	}
}
