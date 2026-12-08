//go:build e2e

package rawingest

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// scopeSources 是四种外发范围的来源（local 都为 full）。
var scopeSources = []struct{ id, external string }{
	{"src_acc_raw", "full"}, {"src_acc_raw_ex", "excerpt"}, {"src_acc_raw_meta", "meta"}, {"src_acc_raw_none", "none"},
}

// TestFlowRawReadScope 是验收 flow-raw-read-scope（ACT-RSC-01…07）：本人在 Web 与内部钥匙读到全文，外部钥匙读到的原文不超过
// 签发时给它的逐来源档位（与来源送模型端点的范围无关，§14.14），运行凭据与非导出 ext 密钥读不到；升级前落盘的事件（结构版本 7 夹具升级后）完整程度为 legacy 且照常可读。
func TestFlowRawReadScope(t *testing.T) {
	srcStubBin(t)
	e := baseline.Setup(t)
	e.BatchAgent("") // 过了 judge 的事件由批处理替身逐条转为建议
	e.EnableStubRuns()
	k := newKit(t, e)
	ids := map[string]string{} // 来源 id → 其 mail-like 事件 id
	var mail map[string]any
	// 外部钥匙：四个来源各给一档，最后一个不给；来源自己的 outbound 设成相反的值，证明钥匙读取不看它。
	var key string

	k.step("ACT-RSC-01 准备四种外发范围的来源", func(t *testing.T) {
		mail = k.stubOut("mail-like")[0]
		for _, s := range scopeSources {
			k.addStub(s.id, "mail", "full", s.external) // 初始 case 即 mail-like
			ids[s.id] = k.eventByStubID(s.id, "mail-like-1").ID
		}
		if r := k.APIRaw("GET", "/v1/today", "", k.OBS); r.Code != 200 {
			t.Fatalf("OBS 应能调 GET /v1/today: %d", r.Code)
		}
		var out struct {
			Secret string `json:"secret"`
		}
		body := `{"kind":"observer","label":"EXT","source_scopes":{"src_acc_raw":"full","src_acc_raw_ex":"excerpt","src_acc_raw_meta":"meta"}}`
		if err := json.Unmarshal([]byte(k.web("POST", "/v1/settings/tokens", body, 201)), &out); err != nil || out.Secret == "" {
			t.Fatalf("签发外部钥匙: %v", err)
		}
		key = out.Secret
	})

	k.step("ACT-RSC-02 Web 登录读到全文", func(t *testing.T) {
		got := k.readEvent("", ids["src_acc_raw_none"], "", 200)
		eq(t, "scope", got.Scope, "full")
		if got.Body == nil || *got.Body != asString(mail["detail"]) || got.Original == nil || got.Original.Text != asString(mail["original"].(map[string]any)["text"]) ||
			len(got.Headers) == 0 || len(got.Attachments) == 0 {
			t.Errorf("Web 登录应读到 body、original、headers、attachments 全文: %+v", got)
		}
		if got.Trimmed != nil {
			t.Errorf("Web 登录不应有 trimmed: %+v", got.Trimmed)
		}
	})

	k.step("ACT-RSC-03 外部钥匙按 excerpt 档位读到摘录", func(t *testing.T) {
		// excerpt 要有被裁的量：给 acc-raw-ex 再来一条 big-body 事件。
		k.setCase("src_acc_raw_ex", "big-body")
		big := k.eventByStubID("src_acc_raw_ex", "big-big-body").ID
		wantBody := asString(k.stubOut("big-body")[0]["detail"])
		ex := k.readEvent(key, big, "", 200)
		eq(t, "scope", ex.Scope, "excerpt")
		if ex.Body == nil || utf8.RuneCountInString(*ex.Body) != 500 || *ex.Body != wantBody[:500] {
			t.Errorf("excerpt 只回正文前 500 个字符，得到 %d", lenOf(ex.Body))
		}
		if ex.Original != nil || len(ex.Headers) != 0 || len(ex.Messages) != 0 {
			t.Errorf("excerpt 不回 original、headers、messages: %+v", ex)
		}
		if ex.Trimmed == nil || ex.Trimmed.TotalChars != 204800 || ex.Trimmed.ReturnedChars != 500 {
			t.Errorf("trimmed 应写明 total_chars=204800、returned_chars=500: %+v", ex.Trimmed)
		}
		if ex.Event.Summary == "" && ex.Event.Subject == "" {
			t.Error("excerpt 应回摘要")
		}
		// 邮件事件（短正文）同样不回被排除的部分。
		m := k.readEvent(key, ids["src_acc_raw_ex"], "", 200)
		eq(t, "mail-like 的 scope", m.Scope, "excerpt")
		if m.Original != nil || len(m.Headers) != 0 {
			t.Errorf("excerpt 不回 original、headers: %+v", m)
		}
		// 全文范围的来源：全部部分。
		full := k.readEvent(key, ids["src_acc_raw"], "", 200)
		eq(t, "acc-raw 的 scope", full.Scope, "full")
		if full.Body == nil || full.Original == nil || len(full.Headers) == 0 || len(full.Attachments) == 0 || full.Trimmed != nil {
			t.Errorf("full 范围应回全部部分且无 trimmed: %+v", full)
		}
		// 经 HTTP 头直接读一次（等价于验收里的 curl）。
		if r := k.APIRaw("GET", "/v1/source-events/"+big, "", key); r.Code != 200 || !strings.Contains(r.Body, `"scope":"excerpt"`) {
			t.Errorf("curl 等价读取: %d %.200s", r.Code, r.Body)
		}
	})

	k.step("ACT-RSC-04 外部钥匙在 meta 档位只读到元信息，没给的来源 403；内部钥匙全文", func(t *testing.T) {
		metaOnly := func(what string, got read) {
			t.Helper()
			eq(t, what+" 的 scope", got.Scope, "meta")
			if got.Body != nil || got.Original != nil || len(got.Headers) != 0 || len(got.Attachments) != 0 || len(got.Messages) != 0 {
				t.Errorf("%s 只应回元信息与 content 清单: %+v", what, got)
			}
			if got.Event.ID == "" || got.Content.State == "" || len(got.Content.Parts) == 0 {
				t.Errorf("%s 应回 event 元信息与 content 清单: %+v", what, got)
			}
		}
		metaOnly("src_acc_raw_meta", k.readEvent(key, ids["src_acc_raw_meta"], "", 200))
		metaOnly("src_acc_raw_meta ?part=body", k.readEvent(key, ids["src_acc_raw_meta"], "body", 200))
		eq(t, "没给的来源的 HTTP 状态", k.APIRaw("GET", "/v1/source-events/"+ids["src_acc_raw_none"], "", key).Code, 403)
		for _, s := range []string{"src_acc_raw_meta", "src_acc_raw_none"} { // 内部钥匙不看任何档位
			eq(t, s+" 内部钥匙的 scope", k.readEvent(k.OBS, ids[s], "", 200).Scope, "full")
		}
		// 未选择外部范围的来源：结构版本 7 夹具升级后的 v0.1 来源。
		fx := newKit(t, baseline.New(t))
		f := fx.LedgerFixture(7)
		fx.ServeFixture(f, map[string]string{"unjudged_rejudge_days": "0"})
		src := f.M.ExternalUnselectedSource
		var out struct {
			Outbound struct {
				External *string `json:"external"`
			} `json:"outbound"`
		}
		if err := json.Unmarshal([]byte(fx.apa(fx.OBS, 0, "source", "show", src).Stdout), &out); err != nil || out.Outbound.External != nil {
			t.Fatalf("夹具来源 %s 的外部外发范围应是未选择: %+v %v", src, out, err)
		}
		evs := fx.events(src)
		if len(evs) == 0 {
			t.Fatalf("夹具来源 %s 没有事件", src)
		}
		metaOnly("升级前的 token 迁成外部钥匙、未选外部范围的来源换算为只有标题", fx.readEvent(fx.OBS, evs[0].ID, "", 200))

		// 升级前落盘的事件：完整程度 legacy，照常可读（正文一字不变）。
		if len(f.M.Mail16K) == 0 {
			t.Fatal("夹具没有 16 KiB 邮件事件")
		}
		for _, m := range f.M.Mail16K {
			got := fx.readEvent("", m.ID, "", 200)
			eq(t, m.ID+" 的 content.state", got.Content.State, "legacy")
			if got.Body == nil || len(*got.Body) != 16384 || sha([]byte(*got.Body)) != m.BodySHA256 {
				t.Errorf("legacy 事件 %s 的正文应照常读回 16384 字节且哈希与升级前一致", m.ID)
			}
		}
	})

	// 后台运行用所属 Agent 自己的（内部）钥匙，能读来源原文；ext 密钥仍不能。
	k.step("ACT-RSC-05 后台运行里所属 Agent 的钥匙能读来源原文，ext 密钥不能", func(t *testing.T) {
		tok := k.AgentKey("acc-stub")
		k.StubRun("hang") // 在运行超时（4 秒）之前用完：这段时间这把钥匙按后台口径判
		if r := k.APIRaw("GET", "/v1/today", "", tok); r.Code != 200 {
			t.Fatalf("运行所属 Agent 的钥匙应能调 today: %d", r.Code)
		}
		id := ids["src_acc_raw"]
		eq(t, "运行所属 Agent 的钥匙读来源事件的 HTTP 状态", k.APIRaw("GET", "/v1/source-events/"+id, "", tok).Code, 200)
		eq(t, "ext 密钥读来源事件的 HTTP 状态", k.APIRaw("GET", "/v1/source-events/"+id, "", k.CHAN).Code, 403)
		eq(t, "apa source event 的退出码（运行所属 Agent 的钥匙）", k.Apa(tok, "", "source", "event", id).Code, 0)
	})

	k.step("ACT-RSC-06 已接受事项上的挂靠消息：内部钥匙全文，外部钥匙按档位（挂上事项不再放行）", func(t *testing.T) {
		src := "src_acc_raw_none"
		item := ""
		for _, ev := range k.events(src) {
			if ev.ID == ids[src] {
				item = ev.Item
			}
		}
		if item == "" { // 未判定的事件由本人转为建议；规则已直接转成建议的省掉这一步
			k.web("POST", "/v1/source-events/"+ids[src]+"/propose", `{}`, 200)
			for _, ev := range k.events(src) {
				if ev.ID == ids[src] {
					item = ev.Item
				}
			}
		}
		if item == "" {
			t.Fatal("转为建议后事件没有事项")
		}
		k.web("POST", "/v1/items/"+item+"/accept", `{}`, 200)
		reply := map[string]any{}
		for kk, v := range mail {
			reply[kk] = v
		}
		reply["id"], reply["subject"], reply["occurred_at"] = "mail-like-reply", "Re: Quarterly report", "2026-11-10T09:30:00Z"
		reply["detail"] = "Reply with the full text that must not be trimmed to metadata."
		k.setJSONL(src, []map[string]any{reply}, "reply-batch")
		var rid string
		k.until("回信挂靠到已接受的事项", func() bool {
			for _, ev := range k.events(src) {
				if ev.DedupeKey.EventID == "mail-like-reply" && ev.Disposition == "attached" && ev.Item == item {
					rid = ev.ID
					return true
				}
			}
			return false
		})
		eq(t, "外部钥匙读没给的来源的挂靠消息", k.APIRaw("GET", "/v1/source-events/"+rid, "", key).Code, 403)
		got := k.readEvent(k.OBS, rid, "", 200)
		eq(t, "挂靠消息的 scope", got.Scope, "full")
		if got.Body == nil || *got.Body != reply["detail"] {
			t.Errorf("挂靠消息应回正文全文（不因 none 被裁成元信息）: %+v", got)
		}
	})

	// 对话捕获已删除（2026-12-08，决定 133）：账本里的历史捕获事件仍按原口径读，Web 登录与内部钥匙读全文，外部受众的钥匙与 ext 密钥读不到。
	k.step("ACT-RSC-07 历史对话捕获的原文对内部受众开放，外部读不到", func(t *testing.T) {
		open := e.Projects["acc-open"]
		id := "cap_rsc07"
		ledger := "file:" + filepath.Join(k.Home, "ledger.db")
		q := fmt.Sprintf(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, disposition) VALUES ('capture:%[1]s', '%[2]s', '%[2]s', 'capture:%[1]s', '', 'conversation.delta',
			'conversation delta', '', 'rsc-07 下周一提交报销单', '', %[3]d, '[]', '', 0, 'ignored')`, open, id, time.Now().UnixNano())
		if out, err := exec.Command("sqlite3", ledger, q).CombinedOutput(); err != nil {
			t.Fatalf("写入历史捕获事件: %v %s", err, out)
		}
		web := k.readEvent("", id, "", 200)
		if web.Body == nil || !strings.Contains(*web.Body, "rsc-07 下周一提交报销单") || web.Scope != "full" {
			t.Errorf("Web 登录应读到捕获全文: %+v", web)
		}
		if obs := k.readEvent(k.OBS, id, "", 200); obs.Body == nil || obs.Scope != "full" {
			t.Errorf("内部钥匙应读到捕获全文: %+v", obs)
		}
		k.readEvent(k.CHAN, id, "", 403)
	})
}
