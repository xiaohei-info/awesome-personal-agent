package inbound

// 判断资料的组织（§8.4、§9.3、§14.14）：先按外发范围裁出能送的内容，再做纯文本规范化与分段，最后由判断入口按端点预算裁剪。
// 规范化只作用于这一次调用的资料，不回写账本（§6.14）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/budget"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Headers 是判断资料里取自事件信头的两段，各字段一行、每个值至多 headerChars 个字符；来源没带这些信头时为空。
// Recipients 是邮件的收件人、抄送与邮件列表（To、Cc、List-Id），Session 是即时通讯的会话元信息（Chat-Name、Sender-Type、Mentions）。
// 信头属于原文：Recipients 只在全文范围送出，Session 在全文与摘录范围送出（§14.14）。
type Headers struct {
	Recipients string
	Session    string
	// SessionID is the harness session a conversation window names (§9.2); empty for other events.
	SessionID string
}

// headerChars 是单个信头值的字符上限：群发邮件的收件人与群里的提及名单可以很长，不让它们挤占正文。
const headerChars = 180

var (
	recipientHeaders = [][2]string{{"To", "to"}, {"Cc", "cc"}, {"List-Id", "list_id"}}
	sessionHeaders   = [][2]string{{"Chat-Name", "chat_name"}, {"Sender-Type", "sender_type"}, {"Mentions", "mentions"}}
)

// ReadHeaders 从事件的信头里取 Headers。
func ReadHeaders(tx *store.Tx, event string) (Headers, error) {
	p, err := runner.ReadPart(tx, event, runner.PartHeaders)
	if de := (*domain.Error)(nil); errors.As(err, &de) && de.Code == domain.CodeNotFound {
		return Headers{}, nil
	} else if err != nil {
		return Headers{}, err
	}
	var hs map[string]any
	if err := json.Unmarshal(p.Content, &hs); err != nil {
		return Headers{}, fmt.Errorf("source event %s headers: %w", event, err)
	}
	sid, _ := hs[domain.HeaderSessionID].(string)
	return Headers{Recipients: headerLines(hs, recipientHeaders), Session: headerLines(hs, sessionHeaders), SessionID: strings.TrimSpace(sid)}, nil
}

func headerLines(hs map[string]any, keys [][2]string) string {
	var b strings.Builder
	for _, h := range keys {
		v, ok := hs[h[0]]
		if !ok || v == nil { // JSON null 的信头当作没带
			continue
		}
		if l, many := v.([]any); many {
			s := make([]string, 0, len(l))
			for _, x := range l {
				if x == nil {
					continue
				}
				if t := strings.TrimSpace(fmt.Sprint(x)); t != "" {
					s = append(s, t)
				}
			}
			v = strings.Join(s, ", ")
		}
		r := []rune(strings.TrimSpace(fmt.Sprint(v)))
		if len(r) == 0 {
			continue
		}
		if len(r) > headerChars {
			r = append(r[:headerChars], '…')
		}
		fmt.Fprintf(&b, "%s: %s\n", h[1], string(r))
	}
	return strings.TrimSpace(b.String())
}

// 资料各段的标题行。
func sectionLabel(zh, en string) string { return "[" + domain.T(zh, en) + "]" }

// material 是按端点位置裁剪后的资料正文（只做外发范围，不做预算，供外发预览与测试）；ok 为假表示该位置的端点被外发范围排除（§14.14）。
func material(ev domain.SourceEvent, o domain.Outbound) func(locality string) (string, bool) {
	src := materialSource(ev, Headers{}, o)
	return func(locality string) (string, bool) {
		s, ok := src(locality)
		return budget.Fit(s, 0).Text, ok
	}
}

// materialSource 是按端点位置裁剪后的结构化资料：先外发范围，预算由调用方按端点再做（budget.Fit）。
// 聚合事件的消息与正文同等对待，它们也是来源内容。
func materialSource(ev domain.SourceEvent, hs Headers, o domain.Outbound) func(locality string) (budget.Source, bool) {
	return func(locality string) (budget.Source, bool) {
		return materialAt(ev, hs, registry.ScopeFor(o, locality))
	}
}

// materialAt 是按一个外发范围裁剪后的资料；范围不可外发时 ok 为假。
// 正文先做纯文本规范化（cleanText）；摘要与正文重复时只留正文；邮件正文尾部引用的往来邮件单独成段，超预算时最先省略。
// 各段带标题行：[摘要]、[正文]、[消息记录]，之后是不被裁剪的短段 [会话元信息]、[收件人]、[链接]。
// 全文范围下聚合消息保持一条一个整体，预算不够时能整条保留；摘录与元信息范围本来就只有开头几百字符，消息并进正文一起截。
func materialAt(ev domain.SourceEvent, hs Headers, scope string) (budget.Source, bool) {
	if scope != registry.ScopeFull {
		ev = withMessages(ev)
	}
	if scope == registry.ScopeExcerpt { // 先规范化再截前 ExcerptChars 个字符：长样式块与标签不占摘录，也不漏出半截 CSS
		ev.Detail = cleanText(ev.Detail)
	}
	t, ok := registry.Trim(ev, scope)
	if !ok {
		return budget.Source{}, false
	}
	summary, detail := cleanText(t.Summary), cleanText(t.Detail)
	if summary != "" && strings.HasPrefix(detail, summary) { // 正文等于或以摘要开头：摘要是正文的截断，只留正文
		summary = ""
	}
	detail, quote := splitQuote(detail)
	var body []string
	if summary != "" {
		body = append(body, sectionLabel("摘要", "Summary"), summary)
	}
	if detail != "" {
		body = append(body, sectionLabel("正文", "Body"), detail)
	}
	src := budget.Source{Body: strings.Join(body, "\n"), Quote: quote}
	var tail []string
	if scope != registry.ScopeMeta && hs.Session != "" {
		tail = append(tail, sectionLabel("会话元信息", "Conversation meta"), hs.Session)
	}
	if scope == registry.ScopeFull {
		for _, m := range ev.Messages {
			src.Messages = append(src.Messages, m.Sender+": "+cleanText(m.Body()))
		}
		if len(src.Messages) > 0 {
			src.MessagesLabel = sectionLabel("消息记录", "Messages")
		}
		if hs.Recipients != "" { // 收件信头与正文同属原文，只在全文范围送出
			tail = append(tail, sectionLabel("收件人", "Recipients"), hs.Recipients)
		}
		if t.Link != "" { // 完整链接只在全文范围内送出，其余范围只有结构化输入里的域名
			tail = append(tail, sectionLabel("链接", "Link"), foldURL(t.Link))
		}
	}
	src.Suffix = strings.Join(tail, "\n")
	return src, true
}

// withMessages 把聚合事件的消息接到正文后面，与正文一起按范围裁剪。
func withMessages(ev domain.SourceEvent) domain.SourceEvent {
	if len(ev.Messages) == 0 {
		return ev
	}
	var b strings.Builder
	b.WriteString(ev.Detail)
	for _, m := range ev.Messages {
		fmt.Fprintf(&b, "\n%s: %s", m.Sender, m.Body())
	}
	ev.Detail = b.String()
	return ev
}

// OutboundView 是一条来源事件在某个外发范围下实际送给模型的内容：前五项是结构化输入里的元信息
// （与 eventInput 同源，链接只有域名），Material 是资料正文（与 material 同源）。
type OutboundView struct {
	EventType  string `json:"event_type"`
	Subject    string `json:"subject"`
	Sender     string `json:"sender"`
	OccurredAt string `json:"occurred_at"`
	Link       string `json:"link"`
	Material   string `json:"material"`
}

// OutboundPreview 按 full、excerpt、meta 三个可外发的范围分别给出送出的内容（§14.14），供 Web 选范围前预览。
// 只读，不调模型；none 与未选择不外发，不在结果里。
func OutboundPreview(ev domain.SourceEvent, hs Headers) map[string]OutboundView {
	meta, _ := registry.Trim(ev, registry.ScopeMeta)
	out := map[string]OutboundView{}
	for _, scope := range []string{registry.ScopeFull, registry.ScopeExcerpt, registry.ScopeMeta} {
		src, _ := materialAt(ev, hs, scope)
		out[scope] = OutboundView{EventType: meta.Type, Subject: meta.Subject, Sender: meta.Sender, OccurredAt: meta.OccurredAt, Link: meta.Link, Material: budget.Fit(src, 0).Text}
	}
	return out
}

// ---- 纯文本规范化 ----

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	// styleBlock 是整段的样式与脚本：连同内容一起去掉。两种标签各自成对匹配（RE2 没有反向引用），
	// 免得 <style> 一直删到后面某个 </script>。
	styleBlock = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>|<script\b[^>]*>.*?</script\s*>`)
	// blockBreak 是分段的标签：换成换行，免得前后两段粘在一起。
	blockBreak = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|tr|h[1-6]|table|blockquote|pre)\s*>`)
	// htmlTag 只认常见的 HTML 标签名：正文里尖括号包着的邮件地址（<a@b.c>）与比较符号不受影响。
	htmlTag = regexp.MustCompile(`(?i)</?(a|abbr|b|blockquote|body|br|center|code|col|colgroup|div|em|font|h[1-6]|head|hr|html|i|img|li|link|meta|ol|p|pre|small|span|strong|sub|sup|table|tbody|td|tfoot|th|thead|title|tr|tt|u|ul|o:p)(\s[^<>]*)?/?>`)
	// invisible 是不可见的格式字符：零宽空格、零宽不连字、词连接符、字节序标记与发丝空格。
	invisible  = strings.NewReplacer("\u200a", "", "\u200b", "", "\u200c", "", "\u2060", "", "\ufeff", "")
	blankLines = regexp.MustCompile(`\n(?:[ \t]*\n){3,}`)
	rawURL     = regexp.MustCompile(`https?://[^\s<>"'()\[\]{}]+`)
)

// cleanText 是送给模型前的纯文本规范化：去掉 HTML 注释、样式与脚本块和残余的 HTML 标签、不可见字符，
// 连续三个以上的空行并成一个，过长的跟踪链接折叠（foldURL）。只用于这一次调用的资料。
func cleanText(s string) string {
	if s == "" {
		return ""
	}
	s = htmlComment.ReplaceAllString(s, "")
	s = styleBlock.ReplaceAllString(s, "")
	s = blockBreak.ReplaceAllString(s, "\n")
	s = htmlTag.ReplaceAllString(s, "")
	s = invisible.Replace(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = rawURL.ReplaceAllStringFunc(s, foldURL)
	s = blankLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

const (
	longURL     = 100 // 超过这个长度的链接才折叠
	urlPathKeep = 60  // 折叠后路径至多保留的字符数
	queryValue  = 24  // 查询参数值超过这个长度视为跟踪令牌
)

// foldURL 折叠过长的链接：保留协议、主机与路径前 60 个字符，去掉 utm_ 参数和值很长的参数（多是跟踪令牌）。
// 不超过 100 个字符或解析不出主机的链接原样返回。
func foldURL(raw string) string {
	if len(raw) <= longURL {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	path := u.EscapedPath()
	if r := []rune(path); len(r) > urlPathKeep {
		path = string(r[:urlPathKeep]) + "…"
	}
	var keep []string
	for _, kv := range strings.Split(u.RawQuery, "&") {
		k, v, _ := strings.Cut(kv, "=")
		if kv == "" || strings.HasPrefix(strings.ToLower(k), "utm_") || len(v) > queryValue {
			continue
		}
		keep = append(keep, kv)
	}
	out := u.Scheme + "://" + u.Host + path
	if len(keep) > 0 {
		out += "?" + strings.Join(keep, "&")
	}
	return out
}

// quoteStart 是邮件正文里引用往来邮件开始的行：转发或回复时客户端加的分隔行与"某某写道"。
var quoteStart = regexp.MustCompile(`(?mi)^[ \t>]*(?:-{2,}\s*original message\s*-{2,}|-{2,}\s*原始邮件\s*-{2,}|发件人[:：][^\n]*\n[ \t>]*(?:发送时间|日期|时间|收件人)[:：]|from:[^\n]*\n[ \t>]*(?:sent|date):|on\b[^\n]{0,300}(?:\n[^\n]{0,300})?\bwrote:[ \t]*$|在[^\n]{0,200}写道[:：][ \t]*$)`)

// splitQuote 把正文尾部引用的往来邮件分出来：body 是新写的部分，quote 从第一处引用开始到结尾。
// 正文一开头就是引用（没有新写的内容）时不拆，整段都是正文。
func splitQuote(s string) (body, quote string) {
	loc := quoteStart.FindStringIndex(s)
	if loc == nil || strings.TrimSpace(s[:loc[0]]) == "" {
		return s, ""
	}
	return strings.TrimSpace(s[:loc[0]]), strings.TrimSpace(s[loc[0]:])
}
