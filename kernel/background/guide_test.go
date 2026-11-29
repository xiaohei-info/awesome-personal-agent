package background

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 远程运行读不了账本：项目规范随提示词带正文，超过上限只说明没带；没有规范不带。
func TestRemoteGuideInPrompt(t *testing.T) {
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module, materials.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	x := command.New(st, time.Now)
	if err := projects.Register(x); err != nil {
		t.Fatal(err)
	}
	if err := materials.Register(x); err != nil {
		t.Fatal(err)
	}
	do := func(cmd string, in any) json.RawMessage {
		b, _ := json.Marshal(in)
		r, err := x.Do(bg, command.Request{Identity: owner, Command: cmd, Input: b, Owner: "owner"})
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return r.Value
	}
	var p struct{ ID string }
	_ = json.Unmarshal(do("project.create", map[string]any{"name": "P"}), &p)
	text := func() (s string) {
		_ = st.View(bg, func(tx *store.Tx) error { s = remoteGuide(tx, p.ID); return nil })
		return s
	}
	if text() != "" {
		t.Fatal("no guideline, nothing attached")
	}
	set := func(content string) {
		var r materials.Result
		in := map[string]any{"project": p.ID, "kind": "guideline", "title": "P 规范", "content": content, "reason": "r"}
		_ = st.View(bg, func(tx *store.Tx) error {
			ms, _ := materials.List(tx, p.ID)
			for _, m := range ms {
				in = map[string]any{"id": m.ID, "content": content, "reason": "r", "based_on": m.CurrentRev}
			}
			return nil
		})
		_ = json.Unmarshal(do("material.commit", in), &r)
		do("revision.confirm", map[string]any{"id": r.Revision})
	}
	set("## 约定\n\n- 提交前跑测试")
	if s := text(); !strings.Contains(s, "----- 项目规范 -----\n## 约定\n\n- 提交前跑测试\n----- 项目规范结束 -----") {
		t.Fatalf("body attached: %q", s)
	}
	set("## 规则\n\n" + strings.Repeat("- 很长的一条规则，说明改动时要同步的事项。\n", 800))
	if s := text(); !strings.Contains(s, "超过 32KB 未随附") || strings.Contains(s, "很长的一条规则") {
		t.Fatalf("over the cap only a note: %q", s)
	}
}
