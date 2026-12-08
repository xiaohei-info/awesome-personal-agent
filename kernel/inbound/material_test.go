package inbound

import (
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/budget"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
)

// 纯文本规范化：HTML 注释、样式与脚本块、残余标签、不可见字符与成串空行去掉，尖括号里的邮件地址与比较符号保留，过长的跟踪链接折叠。
func TestCleanTextStripsNoiseAndKeepsText(t *testing.T) {
	long := "https://click.example.com/track/" + strings.Repeat("p", 80) + "?utm_source=mail&id=42&token=" + strings.Repeat("x", 40)
	in := "<!-- hidden -->Hi<style>.a{color:red}</style><p>见\u200b附件</p><br>" +
		"From: Ann <ann@example.com>, 3 < 5\n\n\n\n\nnext " + long + "\ufeff"
	got := cleanText(in)
	for _, gone := range []string{"hidden", "color:red", "<p>", "</p>", "<br>", "\u200b", "\ufeff", "\n\n\n", "utm_source", "token="} {
		if strings.Contains(got, gone) {
			t.Errorf("%q left in %q", gone, got)
		}
	}
	for _, kept := range []string{"Hi", "见附件", "Ann <ann@example.com>, 3 < 5", "next https://click.example.com/track/", "id=42"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q missing from %q", kept, got)
		}
	}
	if short := "https://example.com/a?b=1"; cleanText(short) != short {
		t.Errorf("a short link must stay as it is: %q", cleanText(short))
	}
}

// 全文范围：摘要是正文的开头时只留正文；分段带标题，消息记录在正文之后，会话元信息、收件人与链接是排在最后的短段，
// 收件人与提及名单每个值截到 180 个字符。
func TestMaterialSectionsDedupAndHeaderOrder(t *testing.T) {
	ev := domain.SourceEvent{Type: "chat.message", Subject: "Ops", Summary: "Deploy failed", Detail: "Deploy failed on prod, please look",
		Link: "https://chat.example.com/m/1", Messages: []domain.EventMessage{{Sender: "ou_b", Text: "on it"}}}
	hs := headerSections(map[string]any{"To": strings.Repeat("a", 300), "Chat-Name": "Ops", "Sender-Type": "bot", "Mentions": []any{"ann", "bob"}})
	src, ok := materialAt(ev, hs, registry.ScopeFull)
	got := budget.Fit(src, 0).Text
	want := "[正文]\nDeploy failed on prod, please look\n[消息记录]\nou_b: on it\n\n[会话元信息]\nchat_name: Ops\nsender_type: bot\nmentions: ann, bob\n" +
		"[收件人]\nto: " + strings.Repeat("a", headerChars) + "…\n[链接]\nhttps://chat.example.com/m/1"
	if !ok || got != want {
		t.Fatalf("full material:\n%s\nwant:\n%s", got, want)
	}
	// 摘录范围：会话元信息照送，收件人与完整链接不送；元信息范围两者都不送。
	src, _ = materialAt(ev, hs, registry.ScopeExcerpt)
	if got := budget.Fit(src, 0).Text; !strings.Contains(got, "sender_type: bot") || strings.Contains(got, "[收件人]") || strings.Contains(got, "[链接]") {
		t.Fatalf("excerpt material: %s", got)
	}
	src, _ = materialAt(ev, hs, registry.ScopeMeta)
	if got := budget.Fit(src, 0).Text; got != "" {
		t.Fatalf("meta material must be empty: %q", got)
	}
}

func headerSections(hs map[string]any) Headers {
	return Headers{Recipients: headerLines(hs, recipientHeaders), Session: headerLines(hs, sessionHeaders)}
}

// 邮件正文尾部引用的往来邮件单独成段：超预算时先整段省略它，新写的内容整段保留；仍超才按首尾裁剪。
func TestQuotedMailTailIsDroppedFirst(t *testing.T) {
	quote := "-----Original Message-----\nFrom: ann\n" + strings.Repeat("旧", 3000)
	ev := domain.SourceEvent{Type: "mail.received", Subject: "re: 报价", Detail: "请今天确认报价。\n\n" + quote}
	src, _ := materialAt(ev, Headers{}, registry.ScopeFull)
	if src.Quote == "" || strings.Contains(src.Body, "Original Message") {
		t.Fatalf("quote not split off: %+v", src)
	}
	r := budget.Fit(src, 500)
	if r.Mode != budget.ModeQuote || !strings.Contains(r.Text, "请今天确认报价。") || strings.Contains(r.Text, "旧旧") || !strings.Contains(r.Text, "省略引用的往来邮件") {
		t.Fatalf("trimmed: %+v", r)
	}
	if full := budget.Fit(src, 0); !strings.Contains(full.Text, "Original Message") || full.Mode != budget.ModeNone {
		t.Fatalf("within budget the quote is sent whole: %+v", full.Trace)
	}
	for _, s := range []string{"好的\n\nOn Mon, Dec 1, 2026 at 9:00 AM Ann <ann@example.com> wrote:\n> hi", "收到\n\n在 2026年12月1日 写道：\n> 你好", "ok\n发件人: Ann\n发送时间: 2026年12月1日\n主题: x", "ok\n> 发件人：Ann\n> 收件人：Bob"} {
		if body, q := splitQuote(s); q == "" || strings.Contains(body, "wrote") || strings.Contains(body, "写道") || strings.Contains(body, "发件人") {
			t.Errorf("%q: body %q quote %q", s, body, q)
		}
	}
	if body, q := splitQuote("-----Original Message-----\nonly quoted"); q != "" || body == "" {
		t.Errorf("a body that is all quote stays the body: %q / %q", body, q)
	}
}

// 正文里提到"发件人：张三"、后面不是信头的行不算引用开始，整段仍是正文。
func TestQuoteStartNeedsTwoHeaderLines(t *testing.T) {
	s := "请核对一下。\n发件人：张三 说明天交。\n我们周三前给答复。"
	if body, q := splitQuote(s); q != "" || body != s {
		t.Fatalf("body %q quote %q", body, q)
	}
}

// JSON null 的信头与名单里的 null、空白项不送，不出现字面量 <nil>。
func TestHeaderLinesSkipNull(t *testing.T) {
	hs := headerSections(map[string]any{"To": nil, "Mentions": []any{nil, " ", "alice"}})
	if hs.Recipients != "" || hs.Session != "mentions: alice" {
		t.Fatalf("headers: %+v", hs)
	}
}

// 样式与脚本块各自成对去掉：<style> 不会一直删到后面的 </script>。摘录范围先规范化再截前 500 个字符：
// 长样式块不占摘录，不漏出半截 CSS，正文仍送出且不超过上限。
func TestStyleBlocksAndExcerptCleanedFirst(t *testing.T) {
	if got := cleanText("<style>a{}</style>保留<script>x()</script>"); got != "保留" {
		t.Fatalf("clean: %q", got)
	}
	if got := cleanText("<style>a{}</style>中间<p>正文</p><script>x()</script>"); !strings.Contains(got, "中间") || !strings.Contains(got, "正文") {
		t.Fatalf("text between a style and a script was removed: %q", got)
	}
	ev := domain.SourceEvent{Type: "mail.received", Detail: "<style>" + strings.Repeat(".a{color:red}", 100) + "</style><p>请今天确认报价。</p>" + strings.Repeat("长", 800)}
	src, _ := materialAt(ev, Headers{}, registry.ScopeExcerpt)
	if strings.Contains(src.Body, "color") || !strings.Contains(src.Body, "请今天确认报价。") {
		t.Fatalf("excerpt: %q", src.Body)
	}
	if n := len([]rune(strings.TrimPrefix(src.Body, sectionLabel("正文", "Body")+"\n"))); n > registry.ExcerptChars {
		t.Fatalf("excerpt body has %d characters, over %d", n, registry.ExcerptChars)
	}
}
