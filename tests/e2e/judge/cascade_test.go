//go:build e2e

package judge

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/doubles/modelstub"
)

func (f *fx) cls(subject string, p float64) {
	f.Cls.Judge(modelstub.ClsJudge{Key: key(subject), PYes: pf(p)})
}

// one 写一条事件并等它处置完，返回来源事件与它的判断记录。
func (f *fx) one(subject string, extra ...func(*ev)) (srcEvent, judgment) {
	f.t.Helper()
	e := ev{Subject: subject, Detail: subject + " 的正文", ID: subject}
	for _, x := range extra {
		x(&e)
	}
	return f.judgmentOf(f.write(e)[0])
}

// TestFlowAgentCascade 对应 flow-agent-cascade（ACT-CAS-01..21）。
func TestFlowAgentCascade(t *testing.T) {
	f := setup(t)
	f.installRelay()

	f.step(t, "ACT-CAS-01 判断型只写判断记录，不写 judge 类 Event，也不拉起子进程", func(t *testing.T) {
		f.reset()
		f.cls("cas-low", 0.05)
		e, j := f.one("cas-low")
		eq(t, "use", j.Use, "inbound_screen")
		eq(t, "decided_by", j.DecidedBy, "classifier")
		eq(t, "answer", j.Answer, "no")
		if n := len(f.runFinished("judge")); n != 0 {
			t.Errorf("不应有 category=judge 的 run.finished，实际 %d", n)
		}
		disposed := f.audit(e.ID, "inbound.disposed")
		if len(disposed) == 0 || disposed[0].Payload["judgment"] != j.ID {
			t.Errorf("inbound.disposed 载荷应带判断记录 %s: %+v", j.ID, disposed)
		}
		if rs := f.runs("--category", "task"); len(rs) != 0 {
			t.Errorf("判断型不应拉起子进程 Run: %+v", rs)
		}
		allowed := map[string]bool{"id": true, "use": true, "template": true, "subject": true, "source": true, "fingerprint": true, "band": true,
			"levels": true, "decided_by": true, "answer": true, "low_confidence": true, "shadow": true, "review": true, "created_at": true}
		for k := range f.rawJudgment(j.ID) {
			if !allowed[k] {
				t.Errorf("判断记录出现结构化字段之外的内容: %q", k)
			}
		}
	})

	f.step(t, "ACT-CAS-02 落入不确定带的题按模板的 on_undecided 取保守默认，只有分类端点一级", func(t *testing.T) {
		f.reset()
		f.cls("cas-band", 0.40)
		e, j := f.one("cas-band")
		if n := len(j.Levels); n != 1 {
			t.Fatalf("判断记录应只有分类端点一级，实际 %d: %+v", n, j)
		}
		eq(t, "levels[0].backend", j.Levels[0].Backend, "classifier")
		eq(t, "levels[0].outcome", j.Levels[0].Outcome, "uncertain")
		eq(t, "decided_by", j.DecidedBy, "default")
		eq(t, "answer（triage-screen 的 on_undecided: yes）", j.Answer, "yes")
		eq(t, "low_confidence", j.LowConfidence, true)
		eq(t, "band.low", j.Band.Low, 0.22)
		eq(t, "band.high", j.Band.High, 0.55)
		if e.Disposition != "proposed" || e.Item == "" {
			t.Errorf("带内按要处理，应留为建议: %+v", e)
		}
	})

	var relayItem string
	relay := func(title string) string {
		id := f.triggerItem(title, "acc-relay")
		return id
	}
	f.step(t, "ACT-CAS-03 事件规则 call_agent 直接拉起任务型，在新建的同名目标事项上运行", func(t *testing.T) {
		f.reset()
		f.mode("receipt")
		relayItem = relay("cas03")
		f.waitFor("任务型 Run 结束", 60*time.Second, func() bool {
			rs := f.runs("--category", "task")
			return len(rs) == 1 && rs[0].State != "running" && rs[0].State != "queued"
		})
		r := f.runs("--category", "task")[0]
		if r.Target == relayItem {
			t.Error("任务型应在新建的目标事项上运行")
		}
		eq(t, "目标事项经回执转 done", f.phase(r.Target), "done")
		if js := f.judgmentsOf(relayItem); len(js) != 0 {
			t.Errorf("拉起任务型不应写判断记录: %+v", js)
		}
	})

	f.step(t, "ACT-CAS-04 任务型失败只记事件，不交本人、不重试", func(t *testing.T) {
		f.reset()
		f.mode("exit1")
		before := len(f.runs("--category", "task"))
		relay("cas04")
		f.waitFor("第二个任务型 Run 失败", 60*time.Second, func() bool {
			rs := f.runs("--category", "task")
			return len(rs) == before+1 && rs[len(rs)-1].State == "failed"
		})
		time.Sleep(3 * time.Second) // 不重试：再等一会儿，Run 数不增加
		rs := f.runs("--category", "task")
		if len(rs) != before+1 {
			t.Fatalf("任务型失败后不应重试，Run 数 %d → %d", before, len(rs))
		}
		last := rs[len(rs)-1]
		eq(t, "Run state", last.State, "failed")
		// 2026-11-20 改写：运行故障是事件不是问题——事项阶段不变、不挂问题；原因与类别码记在 run.finished。
		target := f.item(last.Target)
		eq(t, "目标事项阶段（不转 needs_input）", target["phase"], "open")
		if _, has := target["ask"]; has {
			t.Errorf("运行故障不应挂问题: %v", target["ask"])
		}
		fin := taskFinished(f.audit(last.Target, "run.finished"))
		if len(fin) != 1 || !strings.Contains(fmt.Sprint(fin[0].Payload["error"]), "exit status 1") {
			t.Errorf("run.finished 应记失败原因: %+v", fin)
		}
		if len(fin) == 1 && (fin[0].Payload["recorded"] != false || !strings.Contains(fmt.Sprint(fin[0].Payload["fault"]), "exit_nonzero")) {
			t.Errorf("run.finished 应写明结果没落账并带类别码: %+v", fin[0].Payload)
		}
	})

	f.step(t, "ACT-CAS-06 stdout 末段兜底回执", func(t *testing.T) {
		f.reset()
		f.mode("summary-only")
		before := len(f.runs("--category", "task"))
		f.triggerItem("cas06a", "acc-sum")
		f.waitFor("第一次运行结束", 60*time.Second, func() bool {
			rs := f.runs("--category", "task")
			return len(rs) == before+1 && rs[len(rs)-1].State != "running" && rs[len(rs)-1].State != "queued"
		})
		first := f.runs("--category", "task")[before]
		if p := f.phase(first.Target); p != "done" {
			t.Errorf("兜底回执应按末段写回，事项阶段 = %s", p)
		}
		// 只有 stdout 末段：结果来自摘要（via=stdout），会话 id 取自摘要，写回恰好一次。
		fin := taskFinished(f.audit(first.Target, "run.finished"))
		if len(fin) != 1 || fin[0].Payload["via"] != "stdout" || fin[0].Payload["session_id"] != "stub-session-1" {
			t.Errorf("summary-only：run.finished 应 via=stdout 且带摘要里的会话 id: %+v", fin)
		}
		pc := f.audit(first.Target, "item.phase_changed")
		if len(pc) != 1 || !strings.Contains(pc[0].Reason, "run summary") {
			t.Errorf("summary-only：应恰有一次按运行摘要写回的转移: %+v", pc)
		}
		// 已有 CLI 回执：stdout 只用来取会话 id，回执不重复生效。
		f.mode("receipt")
		f.triggerItem("cas06r", "acc-sum")
		f.waitFor("receipt 运行结束", 60*time.Second, func() bool {
			rs := f.runs("--category", "task")
			return len(rs) == before+2 && rs[len(rs)-1].State != "running" && rs[len(rs)-1].State != "queued"
		})
		rcp := f.runs("--category", "task")[before+1]
		eq(t, "receipt 事项阶段", f.phase(rcp.Target), "done")
		rfin := taskFinished(f.audit(rcp.Target, "run.finished"))
		if len(rfin) != 1 || rfin[0].Payload["via"] != "cli" || rfin[0].Payload["session_id"] != "stub-session-1" {
			t.Errorf("receipt：run.finished 应 via=cli 且从 stdout 取会话 id: %+v", rfin)
		}
		if n := len(f.audit(rcp.Target, "item.phase_changed")); n != 1 {
			t.Errorf("receipt：回执不应重复生效，转移事件 = %d，期望 1", n)
		}
		f.mode("no-receipt")
		f.triggerItem("cas06b", "acc-sum")
		f.waitFor("第二次运行结束", 60*time.Second, func() bool {
			rs := f.runs("--category", "task")
			return len(rs) == before+3 && rs[len(rs)-1].State != "running" && rs[len(rs)-1].State != "queued"
		})
		second := f.runs("--category", "task")[before+2]
		it := f.item(second.Target)
		eq(t, "都缺时事项阶段", it["phase"], "needs_input")
		if !strings.Contains(mustJSON(it["ask"]), "运行期间目标事项没有被写回") || !strings.Contains(mustJSON(it["ask"]), "stdout") {
			t.Errorf("needs_input 应写明这次运行实际留下了什么: %s", mustJSON(it["ask"]))
		}
	})

	f.step(t, "ACT-CAS-08 Event 统计随题目送出，且不进指纹", func(t *testing.T) {
		f.reset()
		// 内置模板不带来源历史统计：用同名覆盖包给两道题补上 event_stats。
		over := filepath.Join(f.Home, "packs", "inbound-triage")
		must(t, os.CopyFS(over, os.DirFS(filepath.Join("..", "..", "..", "packs", "inbound-triage"))))
		defer func() { must(t, os.RemoveAll(over)) }()
		for _, name := range []string{"triage-screen", "triage-urgent"} {
			tpl := filepath.Join(over, "prompts", name+".md")
			b, err := os.ReadFile(tpl)
			must(t, err)
			must(t, os.WriteFile(tpl, []byte(strings.Replace(string(b), "agent: judge\n", "agent: judge\nevent_stats: proposal_outcome\n", 1)), 0o644))
		}
		f.waitFor("覆盖包生效", 30*time.Second, func() bool {
			return regexp.MustCompile(`"name":"inbound-triage"[^{]*"source":"data"`).MatchString(f.APIRaw("GET", "/v1/packs", "", f.OBS).Body)
		})
		f.cls("cas-st", 0.9) // 高于上限：进入建议流
		for i := 1; i <= 6; i++ {
			e, _ := f.one(fmt.Sprintf("cas-st-%d", i))
			if e.Item == "" {
				t.Fatalf("cas-st-%d 没有进入建议流: %+v", i, e)
			}
			switch {
			case i <= 2:
				f.webOK("POST", "/items/"+e.Item+"/accept", "{}", 200)
			case i <= 5:
				f.webOK("POST", "/items/"+e.Item+"/dismiss", `{"reason":"cas-stats"}`, 200)
			}
		}
		f.Cls.Reset()
		f.cls("cas-stats", 0.05)
		same := ev{Subject: "cas-stats", Detail: "统计用", Sender: "alice@example.invalid"}
		first := f.write(withID(same, "cas-stats-1"))[0]
		f.judgmentOf(first)
		var seen []map[string]any
		for _, b := range f.Cls.Batches() {
			for _, q := range parseCls(t, b.BodyText).Questions {
				if q.Input["subject"] == "cas-stats" {
					st, _ := q.Input["stats"].(map[string]any)
					seen = append(seen, st)
				}
			}
		}
		if len(seen) != 2 || seen[0]["accepted"] != 2.0 || seen[0]["dismissed"] != 3.0 { // 两道题各带一份
			t.Fatalf("input.stats 应为 {accepted:2, dismissed:3}，实际 %v", seen)
		}
		e6, _ := f.srcEvent("cas-st-6")
		f.webOK("POST", "/items/"+e6.Item+"/accept", "{}", 200)
		second := f.write(withID(same, "cas-stats-2"))[0]
		_, j2 := f.judgmentOf(second)
		if !j2.Levels[0].Reused {
			t.Errorf("统计变化不应触发重判，第二条应标 reused: %+v", j2)
		}
		if n := len(f.Cls.Batches()); n != 1 {
			t.Errorf("统计变化后不应再外呼，CLS_LOG 批次 = %d", n)
		}
	})

	f.step(t, "ACT-CAS-10 harness 不可用时账本照常", func(t *testing.T) {
		f.reset()
		f.webOK("PUT", "/settings/policy", `{"default_executor":"","main_executor":""}`, 200)
		defer f.webOK("PUT", "/settings/policy", `{"default_executor":"`+harnessName+`","main_executor":"`+harnessName+`"}`, 200)
		relay("cas10")
		// 任务型没拉起是事件：诊断页有原因为没选执行者的 task_refused 通知，事项不转 needs_input。
		f.waitFor("没拉起的通知", 20*time.Second, func() bool { return f.NoticeWith("task_refused", "还没选") >= 1 })
		if f.hasPhase("cas10", "needs_input") {
			t.Errorf("没拉起不应把事项转 needs_input")
		}
		manual := f.apa(f.DEL, 0, "item", "add", "--kind", "task", "--title", "cas10-ledger", "--phase", "open", "--project", f.Projects["acc-open"])
		mid := jsonMap(t, manual.Stdout)["id"].(string)
		f.apa(f.DEL, 0, "item", "transition", mid, "--to", "dropped", "--reason", "harness 不可用时 CLI 照常")
		eq(t, "CLI 转阶段", f.phase(mid), "dropped")
		if r := f.Web("GET", "/v1/items/"+mid, ""); r.Code != 200 {
			t.Errorf("Web 读事项 HTTP %d", r.Code)
		}
		f.reset()
		f.cls("cas10-judge", 0.05)
		_, j := f.one("cas10-judge")
		eq(t, "判断型照常", j.DecidedBy, "classifier")
	})

	f.step(t, "ACT-CAS-11 概率低于下限按否定案", func(t *testing.T) {
		f.reset()
		f.cls("cas-below", 0.10)
		e, j := f.one("cas-below")
		eq(t, "decided_by", j.DecidedBy, "classifier")
		eq(t, "answer", j.Answer, "no")
		eq(t, "处置", e.Disposition, "ignored")
		if !strings.Contains(f.APIRaw("GET", "/v1/judgments/spot-check?limit=500", "", f.OBS).Body, j.ID) {
			t.Errorf("被忽略的事件应进入抽检池")
		}
	})

	f.step(t, "ACT-CAS-12 概率高于上限按是定案，进入队列", func(t *testing.T) {
		f.reset()
		f.cls("cas-above", 0.85)
		e, j := f.one("cas-above")
		eq(t, "decided_by", j.DecidedBy, "classifier")
		eq(t, "answer", j.Answer, "yes")
		if _, ok := f.proposals()[e.Item]; !ok {
			t.Errorf("建议应进入建议流: %+v", e)
		}
	})

	f.step(t, "ACT-CAS-16 判断端点不可用时入站事件记未判定，不放进建议流", func(t *testing.T) {
		f.reset()
		f.Cls.SetFault(modelstub.ClsFault{Status: 503})
		id := f.write(ev{Subject: "cas-both-down", ID: "cas-both-down"})[0]
		down := f.settled(id, 90*time.Second)
		eq(t, "故障期间处置", down.Disposition, "unjudged")
		eq(t, "原因", down.Unjudged, "model_unavailable")
		if _, in := f.proposals()[down.Item]; in && down.Item != "" {
			t.Error("故障期间事件不应在建议流里")
		}
		f.reset()
		f.cls("cas-both-down", 0.05)
		f.TCAdvance(600) // 退避至多 10 分钟：把测试时钟拨过去，等后台自动重判
		f.waitFor("恢复后自动重判", 120*time.Second, func() bool {
			e, _ := f.srcEvent(id)
			return e.Disposition == "ignored"
		})
	})

	f.step(t, "ACT-CAS-18 single_shot 模板不升级，落入带内即取保守默认", func(t *testing.T) {
		f.reset()
		f.setJudge(map[string]any{"timeout_ms": 1000})
		defer f.setJudge(nil)
		f.cls("ACCSS", 0.5)
		a := f.triggerItem("cas18a", "acc-ss")
		var ja []judgment
		f.waitFor("single_shot 判断记录", 5*time.Second, func() bool { ja = f.judgmentsOf(a); return len(ja) > 0 })
		eq(t, "①decided_by", ja[0].DecidedBy, "default")
		eq(t, "①answer", ja[0].Answer, "no")
		f.reset()
		f.Cls.Judge(modelstub.ClsJudge{Key: key("ACCSS"), PYes: pf(0.5), DelayMS: 3000})
		b := f.triggerItem("cas18b", "acc-ss")
		var jb []judgment
		f.waitFor("超时那条的判断记录", 30*time.Second, func() bool { jb = f.judgmentsOf(b); return len(jb) > 0 })
		eq(t, "②decided_by", jb[0].DecidedBy, "default")
		eq(t, "②answer", jb[0].Answer, "no")
		if n := len(f.Cls.Batches()); n != 1 {
			t.Errorf("超时不重试，CLS_LOG 请求 = %d，期望 1", n)
		}
	})

	f.step(t, "ACT-CAS-21 内置判断模板的不确定带起始值", func(t *testing.T) {
		type want struct {
			file      string
			low, high string
		}
		for _, w := range []want{
			{"packs/inbound-triage/prompts/triage-screen.md", "0.22", "0.55"},
			{"packs/inbound-triage/prompts/triage-urgent.md", "0.20", "0.55"},
			{"packs/decision-card/prompts/web-only-screening.md", "0.20", ""},
		} {
			fm := repoFile(t, w.file)
			band := ""
			for _, line := range strings.Split(fm, "\n") {
				if strings.HasPrefix(line, "band:") {
					band = line
				}
			}
			if w.low != "" && !strings.Contains(band, "low: "+w.low) || w.low == "" && strings.Contains(band, "low:") {
				t.Errorf("%s 的下限与 §8.9 不符: %q", w.file, band)
			}
			if w.high != "" && !strings.Contains(band, "high: "+w.high) || w.high == "" && strings.Contains(band, "high:") {
				t.Errorf("%s 的上限与 §8.9 不符: %q", w.file, band)
			}
		}
		// 投递推迟与跟进推迟两个模板已取消（2026-11-23）：仓库里不再有它们。
		for _, gone := range []string{"packs/decision-card/prompts/delivery-defer.md", "packs/follow-up/prompts/follow-up-defer.md"} {
			if _, err := os.Stat(filepath.Join("..", "..", "..", gone)); !os.IsNotExist(err) {
				t.Errorf("%s 应已删除: %v", gone, err)
			}
		}
		// GET /packs 列出的包都在（实际路径以它为准）。
		for _, name := range []string{"inbound-triage", "decision-card", "follow-up"} {
			if !strings.Contains(f.APIRaw("GET", "/v1/packs", "", f.OBS).Body, name) {
				t.Errorf("GET /packs 没有列出 %s", name)
			}
		}
	})

}

// taskFinished 只留任务型运行的 run.finished。
func taskFinished(es []auditEvent) (out []auditEvent) {
	for _, e := range es {
		if e.Payload["category"] == "task" {
			out = append(out, e)
		}
	}
	return
}
