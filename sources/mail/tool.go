package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/sources/internal/content"
)

var (
	versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
	// 认证失败只能从 stderr 识别（himalaya 无专用退出码，§9.7 待实测项）。
	authRe = regexp.MustCompile(`(?i)authenticat|login failed|invalid credentials|auth(orization)? failed|password|\b401\b|\b403\b|keyring`)
)

// checkVersion 运行 `himalaya --version` 并与 Supported 比对，返回匹配的范围。
func checkVersion(ctx context.Context, r Runner) (VersionRange, error) {
	out, errOut, err := r(ctx, []string{"--version"})
	if err != nil {
		return VersionRange{}, classify(ctx, err, errOut)
	}
	m := versionRe.FindStringSubmatch(string(out))
	if m == nil {
		return VersionRange{}, fail(ExitConfig, "无法从 --version 输出识别版本: %q", strings.TrimSpace(string(out)))
	}
	var v ver
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	for _, vr := range Supported {
		if !v.less(vr.Min) && v.less(vr.Max) {
			return vr, nil
		}
	}
	return VersionRange{}, fail(ExitConfig, "%s 版本 %s 不在声明范围内（%s）", tool, m[0], supportedText())
}

func supportedText() string {
	var p []string
	for _, vr := range Supported {
		p = append(p, fmt.Sprintf("[%d.%d.%d, %d.%d.%d)", vr.Min[0], vr.Min[1], vr.Min[2], vr.Max[0], vr.Max[1], vr.Max[2]))
	}
	return strings.Join(p, " ")
}

func call(ctx context.Context, r Runner, args []string) ([]byte, error) {
	out, errOut, err := r(ctx, args)
	if err != nil {
		return nil, classify(ctx, err, errOut)
	}
	return out, nil
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	// 工具在真正的错误之后追加的提示行；内核只留 stderr 的末行，不去掉它，末行就只剩这句废话。
	traceNoteRe = regexp.MustCompile(`Run with --trace`)
)

// tidyStderr 把工具的 stderr 压成一行真实原因：去颜色码、去提示行、折行，最多 300 字节（取末段）。
func tidyStderr(b []byte) string {
	var keep []string
	for _, l := range strings.Split(ansiRe.ReplaceAllString(string(b), ""), "\n") {
		if l = strings.TrimSpace(l); l != "" && !traceNoteRe.MatchString(l) {
			keep = append(keep, l)
		}
	}
	msg := strings.Join(keep, " | ")
	if len(msg) > 300 {
		msg = msg[len(msg)-300:]
	}
	return msg
}

// classify 把工具失败映射到 §9.7 退出码：未安装、认证失败 → 2；超时、网络等其余 → 1。
func classify(ctx context.Context, err error, stderr []byte) error {
	msg := tidyStderr(stderr)
	var nf *exec.Error
	switch {
	case errors.As(err, &nf) && errors.Is(nf.Err, exec.ErrNotFound):
		return fail(ExitConfig, "未找到 %s，请先安装", tool)
	case ctx.Err() != nil:
		return fail(ExitTemporary, "%s 超时: %v", tool, ctx.Err())
	case authRe.MatchString(msg):
		return fail(ExitConfig, "%s 认证失败: %s", tool, msg)
	}
	return fail(ExitTemporary, "%s 失败: %v: %s", tool, err, msg)
}

// envelope 是 `envelope list` 输出的一项；需要 message_id 的版本范围里缺失视为输出无法解析。
type envelope struct {
	ID        flexString `json:"id"`
	MessageID string     `json:"message_id"`
	Subject   string     `json:"subject"`
	// HasAttachment 只用来在 content.missing 里写明"有附件、未取清单"。
	HasAttachment bool   `json:"has_attachment"`
	Date          string `json:"date"`
	From          struct {
		Name string `json:"name"`
		Addr string `json:"addr"`
	} `json:"from"`
}

// flexString 接受 JSON 字符串或数字（各版本信件编号类型不同）。
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexString(n)
	return nil
}

func (f flexString) String() string { return string(f) }

var dateLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04Z07:00", "2006-01-02 15:04:05Z07:00"}

func (e envelope) toEvent(needID bool) (event, time.Time, error) {
	id := strings.TrimSpace(e.MessageID)
	if needID && id == "" {
		return event{}, time.Time{}, errors.New("缺少 Message-ID")
	}
	if e.ID == "" {
		return event{}, time.Time{}, errors.New("缺少信件编号")
	}
	var at time.Time
	var err error
	for _, l := range dateLayouts {
		if at, err = time.Parse(l, e.Date); err == nil {
			break
		}
	}
	if err != nil {
		return event{}, time.Time{}, fmt.Errorf("日期无法解析: %q", e.Date)
	}
	sender := e.From.Addr
	if sender == "" {
		sender = e.From.Name
	}
	subj := strings.TrimSpace(e.Subject)
	if subj == "" {
		subj = "(无主题)" // subject 是标准事件必填字段
	}
	return event{ID: id, Type: "mail.received", Subject: subj, OccurredAt: at.UTC().Format(time.RFC3339Nano), Sender: sender}, at, nil
}

// parseRead 拆开 `message read -H … ` 的输出："头: 值\n…\n\n正文"（头可折行）。返回自己的 Message-ID、
// 线程根（设计 §9.7：References 首项，没有取 In-Reply-To，都没有就是自己）、按出现顺序的信头与不截断的正文。
// Message-ID 缺失视为输出无法解析；其余头缺失不是错误。
func parseRead(s string) (id, root string, hs []content.Header, body string, err error) {
	head, body := splitHead(s)
	h := map[string]string{}
	for _, ln := range strings.Split(head, "\n") {
		if ln != "" && (ln[0] == ' ' || ln[0] == '\t') && len(hs) > 0 { // 折行续上一个头
			hs[len(hs)-1].Value += " " + ln
		} else if k, v, ok := strings.Cut(ln, ":"); ok {
			hs = append(hs, content.Header{Name: k, Value: v})
		}
	}
	for _, x := range hs {
		k := strings.ToLower(strings.TrimSpace(x.Name))
		h[k] += " " + x.Value
	}
	if id = strings.Join(strings.Fields(h["message-id"]), ""); id == "" {
		return "", "", nil, "", errors.New("缺少 Message-ID")
	}
	root = firstMsgID(h["references"])
	if root == "" {
		root = firstMsgID(h["in-reply-to"])
	}
	if root == "" {
		root = id
	}
	return id, root, hs, body, nil
}

// splitHead 按第一个空行切开信头与正文。某个头的值里带换行（如 Subject 末尾）会在信头中间产生空行：
// 空行之后紧跟一个尚未出现过的 fixedHeaders 信头时，空行不算信头结束。
func splitHead(s string) (head, body string) {
	seen := map[string]bool{}
	pos := 0
	for pos <= len(s) {
		end := strings.IndexByte(s[pos:], '\n')
		if end < 0 {
			return s, ""
		}
		ln := s[pos : pos+end]
		if ln == "" {
			rest := s[pos+1:]
			next, _, _ := strings.Cut(rest, "\n")
			k, _, ok := strings.Cut(next, ":")
			if !ok || seen[strings.ToLower(k)] || !isFixedHeader(k) {
				return strings.TrimSuffix(s[:pos], "\n"), rest
			}
		} else if ln[0] != ' ' && ln[0] != '\t' {
			k, _, _ := strings.Cut(ln, ":")
			seen[strings.ToLower(k)] = true
		}
		pos += end + 1
	}
	return s, ""
}

func isFixedHeader(k string) bool {
	for _, h := range fixedHeaders {
		if strings.EqualFold(h, k) {
			return true
		}
	}
	return false
}

var msgIDRe = regexp.MustCompile(`<[^<>\s]+>`)

// firstMsgID 取头值里的第一个 <Message-ID>。
func firstMsgID(v string) string { return msgIDRe.FindString(v) }
