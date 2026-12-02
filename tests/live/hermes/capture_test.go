//go:build live

package hermes

import (
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	capJudgeMark = "这条来源事件是否值得成为建议"          // inbound-triage/triage.md
	capTitleMark = "为这条来源事件起一个不超过 40 字的建议标题" // inbound-triage/triage-title.md
	capCandMark  = "从这条来源事件里抽取可以成为建议的候选事项"   // inbound-triage/triage-candidates.md
)

// TestFlowCapture 对应 flow-capture（ACT-CAP-01..04）：真实 Hermes 会话 + apa-capture 插件 + 真实 /v1/capture。
func TestFlowCapture(t *testing.T) {
	f := setup(t, "")
	defer f.flushEvidence("flow-capture-evidence.json")
	open := f.checkout("acc-open")
	home := f.hermesHome("cap", "core", "inject", "capture")
	proposals := func() map[string]string {
		var out struct {
			Items []struct{ ID, Title string } `json:"items"`
		}
		must(t, json.Unmarshal([]byte(f.apa(f.OBS, 0, "item", "list", "--phase", "proposed", "--project", f.Projects["acc-open"]).Stdout), &out))
		m := map[string]string{}
		for _, it := range out.Items {
			m[it.ID] = it.Title
		}
		return m
	}
	extractionRequests := func() int {
		n := 0
		for _, mark := range []string{capJudgeMark, capTitleMark, capCandMark} {
			for _, r := range f.ModelStub.Requests() {
				if strings.Contains(r.BodyText, mark) {
					n++
				}
			}
		}
		return n
	}
	const talk = "下周我要把合同发给小王"

	f.step(t, "ACT-CAP-01 默认关闭时不捕获", func(t *testing.T) {
		f.ModelStub.Reset()
		s := f.session(home, open, f.DEL)
		s.say(talk + "。先别用任何命令，只回复：好的")
		time.Sleep(15 * time.Second) // 捕获是回合结束后的异步 POST；给足时间再断言“没有”
		eq(t, "MODEL_STUB 的抽取请求数", extractionRequests(), 0)
		eq(t, "建议流新增", len(proposals()), 0)
	})

	f.step(t, "ACT-CAP-02 开启后抽取候选", func(t *testing.T) {
		f.webOK("PATCH", "/projects/"+f.Projects["acc-open"], `{"capture":true}`, 200)
		f.ModelStub.Reset()
		f.ModelStub.When(capJudgeMark, replyJSON(`{"choice":"task","confidence":0.9}`))
		f.ModelStub.When(capTitleMark, replyJSON(`{"insufficient_info":false,"title":"CAP2 把合同发给小王","summary":"下周把合同发给小王"}`))
		f.ModelStub.When(capCandMark, replyJSON(`{"insufficient_info":false,"candidates":[{"title":"CAP2 把合同发给小王","kind":"task","summary":"下周把合同发给小王"}]}`))
		s := f.session(home, open, f.DEL)
		s.say(talk + "。先别用任何命令，只回复：好的")
		f.waitFor("建议流出现 proposed 事项", 120*time.Second, func() bool { return len(proposals()) > 0 })
		got := proposals()
		for id := range got {
			eq(t, "候选阶段", f.phase(id), "proposed")
		}
		time.Sleep(5 * time.Second)
		n := len(proposals())
		// 同一段对话不重复提交：同一会话再次提交相同增量，不产生新的候选。
		sid := s.ID
		body, _ := json.Marshal(map[string]string{"text": "user: " + talk + "。先别用任何命令，只回复：好的\nassistant: 好的", "project": f.Projects["acc-open"]})
		for i := 0; i < 2; i++ {
			r := f.capturePost(f.DEL, sid, string(body))
			if i == 1 && !strings.Contains(r, `"captured":false`) && len(proposals()) != n {
				t.Errorf("重复提交不应新增候选: %s", r)
			}
		}
		time.Sleep(10 * time.Second)
		eq(t, "重复提交后的候选数", len(proposals()), n)
		f.evidence["ACT-CAP-02"] = map[string]any{"proposals": got, "extraction_requests": extractionRequests()}
		// 不产生投递：这些候选不应有决策投递。
		if strings.Contains(f.apa(f.OBS, 0, "context", "--scope", "project", "--project", f.Projects["acc-open"], "--format", "inject").Stdout, "- 提醒 ") {
			t.Errorf("候选捕获不应产生投递")
		}
	})

	// 2026-12-02 改写（决定 122）：内核不再按调用者区分捕获；APA 拉起的无头会话不捕获由插件负责（无头包装程序标记的会话、
	// Hermes 标为 oneshot 的会话都跳过），由插件的契约测试验证。
	f.step(t, "ACT-CAP-03 无头运行的会话不捕获", func(t *testing.T) {
		cmd := exec.Command(f.hermesPy, "-m", "pytest", "-q", "plugins/hermes/tests/capture/test_capture.py", "-k", "test_headless_run_sessions_are_not_captured")
		cmd.Dir = repoRoot()
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "1 passed") {
			t.Fatalf("插件不对无头会话做捕获: %v\n%s", err, out)
		}
		f.evidence["ACT-CAP-03"] = map[string]any{"headless_sessions_skipped_by_plugin": true}
	})

	f.step(t, "ACT-CAP-04 不强制续跑", func(t *testing.T) {
		f.ModelStub.Reset()
		// 抽取故意慢 20 秒：回合应先正常结束，捕获在回合之后异步完成。
		f.ModelStub.When(capJudgeMark, modelstubDelayed(`{"choice":"task","confidence":0.9}`))
		f.ModelStub.When(capTitleMark, modelstubDelayed(`{"insufficient_info":false,"title":"CAP4 给小李回电话","summary":"回电话"}`))
		f.ModelStub.When(capCandMark, modelstubDelayed(`{"insufficient_info":false,"candidates":[{"title":"CAP4 给小李回电话","kind":"task","summary":"回电话"}]}`))
		before := len(proposals())
		s := f.session(home, open, f.DEL)
		r := s.say("明天上午要给小李回电话。先别用任何命令，只回复：好的")
		if r.Final == "" || len(r.Tools) != 0 {
			t.Errorf("回合应正常结束且没有被续跑: %q tools=%v", r.Final, r.Tools)
		}
		if got := len(proposals()); got != before {
			t.Errorf("回合结束时抽取（20 秒延迟）不应已完成: %d -> %d", before, got)
		}
		f.waitFor("捕获异步完成", 120*time.Second, func() bool { return len(proposals()) > before })
	})
}

func (f *fx) capturePost(token, session, body string) string {
	f.t.Helper()
	req, _ := http.NewRequest("POST", f.URL+"/v1/capture", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-APA-Session", session)
	resp, err := http.DefaultClient.Do(req)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		f.t.Fatalf("POST /v1/capture: %d %s", resp.StatusCode, b)
	}
	return string(b)
}
