//go:build e2e

package ledger

import (
	"strings"
	"testing"
)

// TestFlowChildrenFollowProject：委派子事项跟随所属事项换项目（§7.5）。
// 所属事项改项目时子孙在同一事务跟着改并各记一条变更；子事项单独改被拒；撤销所属事项的移动时子孙一起回去。
func TestFlowChildrenFollowProject(t *testing.T) {
	e := setup(t)
	work, open, empty := project(e, "acc-work"), project(e, "acc-open"), project(e, "acc-empty")
	parent := addTask(t, e, "follow-parent", "--project", work)
	child := idOf(t, e.Apa(e.DEL, "", "delegate", "--parent", parent, "--assignee", "work-host.cli", "--title", "follow-child",
		"--reason", "hand the work to the executor"), "委派子事项")
	grand := idOf(t, e.Apa(e.WRK, "", "delegate", "--parent", child, "--assignee", "work-host.cli", "--title", "follow-grandchild",
		"--reason", "split the work"), "再委派一层")
	where := func() []any { return []any{show(t, e, parent)["project"], show(t, e, child)["project"], show(t, e, grand)["project"]} }
	all := func(p string) bool {
		for _, v := range where() {
			if v != p {
				return false
			}
		}
		return true
	}

	t.Run("子事项单独改项目被拒", func(t *testing.T) {
		body := fail(t, e.Apa(e.DEL, "", "item", "update", child, "--project", open, "--reason", "move alone"), 2, "子事项单独改项目")
		if why, _ := body["why"].(string); !strings.Contains(why, "follows its parent") {
			t.Errorf("拒绝说明应写明跟随所属事项: %v", body)
		}
		if next, _ := body["next"].(string); !strings.Contains(next, parent) {
			t.Errorf("下一步应指向所属事项 %s: %v", parent, body)
		}
		if !all(work) {
			t.Fatalf("被拒后都应留在原项目: %v", where())
		}
	})

	t.Run("后代的执行者不在目标项目名单内整次拒绝", func(t *testing.T) {
		fail(t, e.Apa(e.DEL, "", "item", "update", parent, "--project", empty, "--reason", "move to owner-only"), 21, "移入只允许本人的项目")
		if !all(work) {
			t.Fatalf("被拒后都应留在原项目: %v", where())
		}
	})

	var move int64
	t.Run("所属事项改项目，子孙跟随", func(t *testing.T) {
		ok(t, e.Apa(e.DEL, "", "item", "update", parent, "--project", open, "--reason", "tidy projects"), "所属事项改项目")
		if !all(open) {
			t.Fatalf("子孙应跟到 acc-open: %v", where())
		}
		for _, id := range []string{child, grand} {
			_, steps := why(t, e, e.DEL, id)
			last := steps[len(steps)-1]
			if last.Type != "item.updated" || !strings.Contains(last.Reason, parent) {
				t.Errorf("%s 应记一条跟随 %s 的变更: %+v", id, parent, last)
			}
		}
		_, steps := why(t, e, e.DEL, parent)
		move = steps[len(steps)-1].Seq
	})

	t.Run("撤销所属事项的移动，子孙一起回去", func(t *testing.T) {
		if r := e.Web("POST", "/v1/items/"+parent+"/revert", `{"event":`+itoa(move)+`}`); r.Code != 200 {
			t.Fatalf("撤销: %d %s", r.Code, r.Body)
		}
		if !all(work) {
			t.Fatalf("撤销后都应回到 acc-work: %v", where())
		}
	})
}
