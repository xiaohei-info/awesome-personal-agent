//go:build e2e

package judge

import (
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/modelstub"
)

// §8.9 表逐格验收：每个用途（模板）× 低于下限 / 不确定带内 / 高于上限 / 判断端点不可用，
// 各一条用例，都经真实触发路径（来源事件）走真实二进制，不测内核内部函数。
// 投递推迟（delivery-defer）与跟进推迟（follow-up-defer）两个模板已取消（2026-11-23），它们的格随之删除。
// 表里没有的格（只写一端的模板没有"带"）在用例名里注明取值：带内即 p 恰等于该端的值。

// ---- triage-screen（所有来源共用，对话捕获也走它）：下限 0.22，上限 0.55，未定按处理 ----

func TestMatrixSourceScreen(t *testing.T) {
	f := setup(t)
	cell := func(name string, setup func(mark string), want string) {
		f.step(t, name, func(t *testing.T) {
			f.reset()
			mark := "scr-matrix-" + strings.Fields(name)[0]
			setup(mark)
			e := f.settled(f.write(ev{Subject: mark, ID: mark})[0], 90*time.Second)
			eq(t, "处置", e.Disposition, want)
		})
	}
	cell("low 低于下限 0.03：忽略", func(m string) { f.cls(m, 0.03) }, "ignored")
	cell("band 带内（p 恰等于下限 0.22）：未定按处理", func(m string) { f.cls(m, 0.22) }, "proposed")
	cell("high 高于上限 0.90：处理", func(m string) { f.cls(m, 0.90) }, "proposed")
	cell("unavail 判断端点不可用：记未判定，不丢", func(m string) { f.Cls.SetFault(modelstub.ClsFault{Status: 503}) }, "unjudged")
}
