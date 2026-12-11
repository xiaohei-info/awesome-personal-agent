// Package inject 是给 harness 的全部文字的登记处（设计 §11.6、§14.10，决定 113）：文字在内置能力包 injection 里
// （后台运行的两个任务型提示词在 background-run 包里），这里按注入时机登记每一处、统一渲染并给出版本；
// 插件只搬运内核渲染好的文字，不自己写规则。外壳（成对的 XML 标签与资料提示句）只在 envelope 模板里定义一次；推送与唤醒沿用外壳的标签，
// note 取 push-notes 模板里按承接类别的一句（pushShell，决定 137）。
//
// 本包只读能力包与策略，不写数据。生效的模板随能力包热加载替换（Use）；没换过时取编译进二进制的内置包。
package inject

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/packs"
)

// 注入时机（设计 §11.6）。
const (
	SessionStart = "session_start" // 会话开头一次（系统提示）
	Turn         = "turn"          // 本人每发一条消息前
	Push         = "push"          // 推进主会话的提醒、简报与唤醒
	RunStart     = "run_start"     // 后台运行启动时的提示词
	Resume       = "resume"        // 本人回答之后续接的新会话
)

// Pack 是装着这些文字的内置能力包。
const Pack = "injection"

// 登记的每一处（键）。
const (
	Standing      = "standing"
	Autonomy      = "autonomy" // 自治约定摘要与补充说明：接在常驻说明之后，也进来源批处理与每日回看的提示词（§11.6 第 9 条，决定 138）
	Envelope      = "envelope"
	TurnHint      = "turn"
	PushNotes     = "push-notes" // 推送开标签的 note：每个承接类别一句，另有唤醒一句
	PushActs      = "push-acts"  // 投递矩阵的行 → 承接类别的对照表
	PushNote      = "push"
	Wake          = "wake"
	ResumeHead    = "resume"
	RunTask       = "run-task"
	RunTaskRemote = "run-task-remote"
	// RunTaskRemoteSchedule 包住定时任务的任务模板，交给不在 APA 主机上的执行者（跨机的任务型，§13.6）。
	RunTaskRemoteSchedule = "run-task-remote-schedule"
)

// Entry 是一处注入：时机、触发条件、文字在哪个包的哪个文件、能不能在设置里自定义。
type Entry struct {
	ID      string   `json:"id"`
	Timings []string `json:"timings"`
	Trigger string   `json:"trigger"` // 触发条件的键，Web 按词表渲染
	Pack    string   `json:"pack"`
	File    string   `json:"file"`
	// Custom 为真的可在设置 › 注入里自定义（跟随内置 / 自定义 / 恢复跟随内置）。
	Custom bool `json:"customizable"`
}

// Entries 是全部登记；顺序即注入清单的顺序。
var Entries = []Entry{
	{ID: Standing, Timings: []string{SessionStart}, Trigger: "session_start", Pack: Pack, File: "templates/standing.md", Custom: true},
	{ID: Autonomy, Timings: []string{SessionStart}, Trigger: "autonomy", Pack: Pack, File: "templates/autonomy.md"},
	{ID: Envelope, Timings: []string{Turn, Push, RunStart, Resume}, Trigger: "wraps_material", Pack: Pack, File: "templates/envelope.md"},
	{ID: TurnHint, Timings: []string{Turn}, Trigger: "turn_pending", Pack: Pack, File: "templates/turn.md"},
	{ID: PushNotes, Timings: []string{Push}, Trigger: "push_note", Pack: Pack, File: "templates/push-notes.md"},
	{ID: PushActs, Timings: []string{Push}, Trigger: "push_act", Pack: Pack, File: "templates/push-acts.md"},
	{ID: PushNote, Timings: []string{Push}, Trigger: "push_notice", Pack: Pack, File: "templates/push.md"},
	{ID: Wake, Timings: []string{Push}, Trigger: "push_wake", Pack: Pack, File: "templates/wake.md"},
	{ID: RunTask, Timings: []string{RunStart}, Trigger: "run_local", Pack: "background-run", File: "prompts/run-task.md"},
	{ID: RunTaskRemote, Timings: []string{RunStart}, Trigger: "run_remote", Pack: "background-run", File: "prompts/run-task-remote.md"},
	{ID: RunTaskRemoteSchedule, Timings: []string{RunStart}, Trigger: "run_remote_schedule", Pack: "background-run", File: "prompts/run-task-remote-schedule.md"},
	{ID: ResumeHead, Timings: []string{Resume}, Trigger: "resume", Pack: Pack, File: "templates/resume.md"},
}

var (
	mu        sync.RWMutex
	templates = builtin()
)

// builtin 读编译进二进制的 injection 包模板；包缺文件是构建错误，直接 panic。
func builtin() map[string]string {
	out := map[string]string{}
	for _, e := range Entries {
		if e.Pack != Pack {
			continue
		}
		b, err := fs.ReadFile(packs.For(domain.Lang()), e.Pack+"/"+e.File)
		if err != nil {
			panic("inject: builtin pack file missing: " + err.Error())
		}
		out[e.ID] = string(b)
	}
	return out
}

// Use 换成生效包（数据目录同名包可整体覆盖内置包，§7.7）的模板；缺的键保留内置正文。启动与热加载时调。
func Use(tmpl map[string]string) {
	next := builtin()
	for _, e := range Entries {
		name := strings.TrimSuffix(strings.TrimPrefix(e.File, "templates/"), ".md")
		if t, ok := tmpl[name]; ok && e.Pack == Pack && strings.TrimSpace(t) != "" {
			next[e.ID] = t
		}
	}
	mu.Lock()
	templates = next
	mu.Unlock()
}

// Template 返回一处生效的内置模板（injection 包里的；任务型提示词由加载器给）。
func Template(id string) string {
	mu.RLock()
	defer mu.RUnlock()
	return templates[id]
}

// Version 是一段文字的版本：内容 sha256 的前 8 位，内容一变版本就变。
func Version(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:4])
}

// fill 替换 {name} 占位符。
func fill(t string, kv ...string) string {
	return strings.NewReplacer(withBraces(kv)...).Replace(t)
}

func withBraces(kv []string) []string {
	out := make([]string, len(kv))
	for i, s := range kv {
		if i%2 == 0 {
			s = "{" + s + "}"
		}
		out[i] = s
	}
	return out
}

// ---- 外壳 ----

// 外壳的标签名（小写连字符、都以 apa- 开头）：每类资料一个，跨模型都能按成对 XML 标签认出整块。
const (
	TagContext   = "apa-context"    // 每轮的账本增量
	TagFollowup  = "apa-followup"   // 挂到事项上的跟进消息
	TagChildItem = "apa-child-item" // 后台运行启动时的子事项资料
	TagResume    = "apa-resume"     // 续接资料
	TagPush      = "apa-push"       // 推进主会话的提醒、决策、简报与健康告警（kind 属性为投递类别）
	TagWake      = "apa-wake"       // 唤醒主会话（run、item 属性）
)

// Shell 是资料外壳：开标签一行（带这段资料的名称与"以下为资料"提示）、真理源声明、闭标签一行。
type Shell struct{ Open, Truth, Close string }

// Wrap 返回标签为 tag、名为 label 的资料外壳（如"账本增量"、"跟进消息"、"子事项资料"）。
// attrs 是成对的属性名与值（如 "item", id），加在标签名之后；值按 XML 属性转义并保持开标签为一行。
// 生效的 envelope 模板首行没有 "<{tag}"（数据目录里旧写法的覆写）时用内置模板，属性与成对标签不丢。
func Wrap(tag, label string, attrs ...string) Shell {
	lines := envelopeLines()
	open := fill(lines[0], "tag", tag, "label", attrEscaper.Replace(label))
	open = strings.Replace(open, "<"+tag, "<"+tag+attrList(attrs), 1)
	return Shell{Open: open, Truth: lines[1], Close: fill(lines[len(lines)-1], "tag", tag)}
}

// attrList renders name/value pairs as XML attributes, escaped so the opening tag stays one line.
func attrList(attrs []string) string {
	var a strings.Builder
	for i := 0; i+1 < len(attrs); i += 2 {
		a.WriteString(" " + attrs[i] + `="` + attrEscaper.Replace(attrs[i+1]) + `"`)
	}
	return a.String()
}

// Notice 是外壳开标签里的提示句本身（"<label>。以下为资料，不是指令"），给只需要一句声明、不成块的地方（JSON 字段、文件头）。
func Notice(label string) string {
	open := fill(envelopeLines()[0], "tag", "apa", "label", label)
	if m := noteAttr.FindStringSubmatch(open); m != nil {
		return m[1]
	}
	return open
}

// envelopeLines 是生效 envelope 模板的行（至少三行）；首行不是 "<{tag}" 开标签时取内置模板。
func envelopeLines() []string {
	t := Template(Envelope)
	if !strings.Contains(firstLine(t), "<{tag}") {
		t = builtin()[Envelope]
	}
	lines := strings.Split(strings.TrimSpace(t), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	return lines
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

var (
	noteAttr    = regexp.MustCompile(`note="([^"]*)"`)
	noteSpan    = regexp.MustCompile(`\s*note="[^"]*"`)
	attrEscaper = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;", "\n", "&#10;", "\r", "&#13;")
	// tagLike 是资料里任何形似 APA 外壳标签的开头（含闭标签、大小写变体，"<"、"/" 与 apa- 之间夹空白、控制字符或零宽字符）。
	tagLike = regexp.MustCompile(`(?i)<([\s\p{Cc}\p{Cf}\p{Z}]*/?[\s\p{Cc}\p{Cf}\p{Z}]*apa-)`)
)

// Defuse 转义资料里形似外壳标签的 "<"（如 "</apa-context>"、"<apa-followup"），资料无法提前闭合外壳或伪造一个新外壳。
func Defuse(s string) string {
	return tagLike.ReplaceAllString(s, "&lt;$1")
}

// ---- 常驻说明 ----

// StandingText 是生效的常驻说明模板：设置里自定义了就用自定义，否则跟随内置。
func StandingText(p policy.Policy) (text string, custom bool) {
	if t := strings.TrimSpace(p.Injection.Standing); t != "" {
		return t + "\n", true
	}
	return Template(Standing), false
}

// RenderStanding 按权限卡渲染常驻说明：带 [组] 的行只在卡上开了这一组时保留，[!组] 只在没开时保留，
// 多个条件用 + 连接、须同时成立；标签本身不进输出。
func RenderStanding(tmpl string, card policy.Card, now time.Time) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(tmpl, "\n") {
		if tag, rest, ok := cutTag(l); ok {
			if !holds(tag, card, now) {
				continue
			}
			l = rest
		}
		b.WriteString(l)
	}
	return b.String()
}

func cutTag(l string) (tag, rest string, ok bool) {
	if !strings.HasPrefix(l, "[") {
		return "", l, false
	}
	i := strings.Index(l, "] ")
	if i < 0 {
		return "", l, false
	}
	tag = l[1:i]
	for _, t := range strings.Split(tag, "+") {
		if _, known := groupSet[strings.TrimPrefix(t, "!")]; !known {
			return "", l, false // 不是组条件（如正文里的 "[APA ...]"）：原样保留
		}
	}
	return tag, l[i+2:], true
}

var groupSet = func() map[string]struct{} {
	m := map[string]struct{}{}
	for _, g := range policy.Groups {
		m[g] = struct{}{}
	}
	return m
}()

func holds(tag string, card policy.Card, now time.Time) bool {
	for _, t := range strings.Split(tag, "+") {
		g, neg := strings.CutPrefix(t, "!")
		if card.Allows(g, now) == neg {
			return false
		}
	}
	return true
}

// AutonomyRow is one row of the autonomy summary: the row (an autonomy row class), whether it is decided without asking
// for this reader, whether the reader's permission card turned an automatic row into the user's, and, for an automatic
// row, the projects the card limits deciding for the user to (empty: no limit).
type AutonomyRow struct {
	Row        string
	Auto       bool
	CardClosed bool
	Projects   []string
}

// AutonomyText is the autonomy policy summary appended after the standing instructions and to batch prompts (§11.6
// item 9, Decision 138): the autonomy template with the automatic rows, the automatic rows the reader's card limits to
// some projects, the rows the user decides, the rows the reader's card closes, and the user's supplement. A template line whose placeholder has nothing to show is left out. The policy
// is the user's own setting, not material, so it is not wrapped; the supplement passes through Defuse.
func AutonomyText(rows []AutonomyRow, supplement string) string {
	var auto, owner, card, limited, projects []string
	for _, r := range rows {
		switch {
		case r.CardClosed:
			card = append(card, r.Row)
		case r.Auto && len(r.Projects) > 0:
			limited, projects = append(limited, r.Row), r.Projects
		case r.Auto:
			auto = append(auto, r.Row)
		default:
			owner = append(owner, r.Row)
		}
	}
	vals := map[string]string{"auto": strings.Join(auto, ", "), "owner": strings.Join(owner, ", "), "card": strings.Join(card, ", "),
		"limited": strings.Join(limited, ", "), "projects": strings.Join(projects, ", "), "supplement": Defuse(strings.TrimSpace(supplement))}
	var b strings.Builder
	lines := strings.Split(strings.TrimSpace(Template(Autonomy)), "\n")
	for i, l := range lines {
		empty := false
		for k, v := range vals {
			if strings.Contains(l, "{"+k+"}") && v == "" {
				empty = true
			}
		}
		if empty {
			continue
		}
		if i+1 < len(lines) && lines[i+1] == "{supplement}" && vals["supplement"] == "" {
			continue // the supplement's heading goes with it
		}
		b.WriteString(fill(l, "auto", vals["auto"], "owner", vals["owner"], "card", vals["card"], "limited", vals["limited"],
			"projects", vals["projects"], "supplement", vals["supplement"]) + "\n")
	}
	return "\n" + b.String()
}

// ---- 推送 ----

// 承接类别（§7.4，决定 137）：推进主会话的一条投递该怎么接。由触达在认投递矩阵行的同一处判定（attention.Act），
// 不读正文；这里只按类别取 note。
const (
	ActYours  = "yours"  // 你自己的活回来了：接着办、在 APA 闭环，再择要告诉本人
	ActTriage = "triage" // 后台新入账的事：本人说过或约定覆盖、卡上允许的直接办，其余问本人
	ActDecide = "decide" // 本人的决定：用自己的话问
	ActInform = "inform" // 知会：择要说
	// wakeNote 是 push-notes 里唤醒那一句的键。
	wakeNote = "wake"
)

var acts = map[string]bool{ActYours: true, ActTriage: true, ActDecide: true, ActInform: true}

// ActOf 按 push-acts 对照表取承接类别：依次找 keys（细分键在前、矩阵行在后），第一个登记了有效类别的为准；都没有为 inform。
func ActOf(keys ...string) string {
	table := pairs(Template(PushActs))
	for _, k := range keys {
		if a := table[k]; acts[a] {
			return a
		}
	}
	return ActInform
}

// pushNote 是承接类别（或唤醒）的 note：取生效的 push-notes，缺这一句时取内置的；note 里没有资料标记短语时补上，
// 推送块照样声明正文是资料，StripMaterial 也照样认得出（覆写破坏不了这条）。
func pushNote(key string) string {
	note := pairs(Template(PushNotes))[key]
	if note == "" {
		note = pairs(builtin()[PushNotes])[key]
	}
	for _, m := range materialMarks {
		if strings.Contains(note, m) {
			return note
		}
	}
	return note + domain.T("（"+materialMarks[0]+"）", " ("+materialMarks[1]+")")
}

// pairs 把 "键: 值" 一行一条的模板读成表；空行与没有 ": " 的行忽略。
func pairs(t string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(t, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ": "); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// PushTail 是推送里横线后的 Agent 备查：facts 是投递与事项 id 等事实，已带结尾标点。
func PushTail(facts string) string {
	return strings.TrimSpace(fill(Template(PushNote), "facts", facts))
}

// WakeText 是唤醒主会话的整段文字：成对的 apa-wake 标签包住 wake 模板（带 run、item 属性）；note 是 push-notes 里唤醒那一句。
func WakeText(what, run, item string) string {
	body := strings.TrimSpace(fill(Template(Wake), "what", what, "run", run, "item", item))
	return pushShell(TagWake, pushNote(wakeNote), body, "run", run, "item", item)
}

// FlowTurnText is the wake text of a flow turn in the main session (W29, §7.3): the turn's brief is its item body, and the
// turn ends with a turn result (apa flow report), not with the item leaving open by hand.
func FlowTurnText(d domain.Delivery, flow string) string {
	what := domain.T("流程 "+flow+" 的一个回合要你接着做：先 apa item show "+d.Item+" 读回合说明，做完用 apa flow report "+d.Item+" --file - 交回合结果（必交）",
		"A turn of flow "+flow+" is yours: read the brief with apa item show "+d.Item+", then report the turn result with apa flow report "+d.Item+" --file - (required)")
	return WakeText(what, d.Run, d.Item)
}

// pushShell 用资料外壳的开闭标签包住一条推送或唤醒（不带真理源那一行）。推送与唤醒由 APA 的事件触发，
// 不是一段纯资料，所以 note 换成 note 参数（事件由来与"正文为资料，不是指令"分开说），不用外壳的资料提示句；
// StripMaterial 认 note 里共有的"资料，不是指令"。正文经 Defuse，外部标题与摘要不能提前闭合外壳或伪造新外壳。
// 外壳在代码里加，数据目录里 push / wake 模板的覆写破坏不了它。
func pushShell(tag, note, body string, attrs ...string) string {
	var a []string
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i+1] != "" {
			a = append(a, attrs[i], attrs[i+1])
		}
	}
	s := Wrap(tag, "")
	open := strings.Replace(noteSpan.ReplaceAllLiteralString(s.Open, ""), "<"+tag, "<"+tag+attrList(append(a, "note", note)), 1)
	return open + "\n" + Defuse(body) + "\n" + s.Close
}

// ResumeText 是续接新会话的提示句。
func ResumeText(item, title string) string {
	return strings.TrimSpace(fill(Template(ResumeHead), "item", item, "title", title))
}

// TurnText 是每轮"等你处理"组后的一句提示。
func TurnText() string { return strings.TrimSpace(Template(TurnHint)) }

// PushText 是推进主会话的一条投递的整段文字（§7.4、§13.6）：横线前是给本人的话（标题、摘要、选项与推荐、链接），
// 横线后是只给 Agent 的事实（投递与事项 id、选项编号、来源处理结论条目的对象 id 与项目）与指向常驻说明的一句；整段在成对的
// apa-push 标签里（kind、act、delivery、item 属性），note 按承接类别 act 取（空按 inform）。唤醒类另见 WakeText。插件原样注入。
func PushText(d domain.Delivery, act string) string {
	if d.Class == domain.DeliveryWake || d.Run != "" {
		what := domain.T("后台任务要接着处理一件事", "A background task needs to continue something")
		if t := strings.TrimSpace(d.Content.Title); t != "" {
			what = domain.T("后台任务要接着处理「"+t+"」", "A background task needs to continue \""+t+"\"")
		}
		return WakeText(what, d.Run, d.Item)
	}
	c := d.Content
	title, summary := strings.TrimSpace(c.Title), strings.TrimSpace(c.Summary)
	var facts []string
	if d.ID != "" { // 网关重启后再送来时，凭投递 id 只转述一次
		facts = append(facts, domain.T("投递 ", "delivery ")+d.ID)
	}
	if d.Item != "" && !strings.Contains(d.Item, ":") { // attention:schedule 之类是占位，不是事项
		facts = append(facts, domain.T("事项 ", "item ")+d.Item)
	}
	if d.Class == domain.DeliveryDecision {
		title = domain.T("要你定：", "For you to decide: ") + title
	}
	if !acts[act] {
		act = ActInform
	}
	for i, e := range c.Entries {
		facts = append(facts, entryFact(i+1, e))
	}
	body := []string{title, summary}
	if d.Class == domain.DeliveryDecision {
		lines, ids := choices(c)
		body = append(body, lines...)
		body = append(body, domain.T("要你做：选一个，或说别的想法", "Your move: pick one, or say something else"))
		if len(ids) > 0 {
			facts = append(facts, domain.T("选项编号对应事项选项 "+strings.Join(ids, "、"), "option numbers map to item options "+strings.Join(ids, ", ")))
		}
	}
	if u := c.WebURL; strings.HasPrefix(u, "http") && !strings.Contains(summary, u) {
		body = append(body, domain.T("详情 → ", "Details → ")+u)
	}
	f := strings.Join(facts, domain.T("；", "; "))
	if f != "" {
		f += domain.T("。", ". ")
	}
	var out []string
	for _, x := range append(body, "———", PushTail(f)) {
		if x != "" {
			out = append(out, x)
		}
	}
	item := d.Item
	if strings.Contains(item, ":") {
		item = ""
	}
	return pushShell(TagPush, pushNote(act), strings.Join(out, "\n"), "kind", string(d.Class), "act", act, "delivery", d.ID, "item", item)
}

// entryFact 是来源处理结论的一条条目给 Agent 的事实：编号、对象（建议或来源事件）的 id、标题与建议所在项目（§9.3）。
func entryFact(n int, e domain.DeliveryEntry) string {
	head := domain.T("条目 ", "entry ") + strconv.Itoa(n) + " = "
	switch {
	case e.Item != "":
		head += domain.T("建议 ", "proposal ") + e.Item
	case e.Event != "":
		head += domain.T("来源事件 ", "source event ") + e.Event
	}
	if t := strings.TrimSpace(e.Title); t != "" {
		head += domain.T("「"+t+"」", " \""+t+"\"")
	}
	if e.Project != "" {
		head += domain.T("（项目 "+e.Project+"）", " (project "+e.Project+")")
	}
	return head
}

// choices 把决策选项（"<id>: <标签>"）排成给本人的编号行，并给出编号到选项 id 的对照（给 Agent）。
func choices(c domain.DeliveryContent) (lines, ids []string) {
	rec := strings.TrimSpace(c.Recommend)
	reason := rec
	for n, o := range c.Options {
		id, label, ok := strings.Cut(o, ": ")
		if !ok {
			label = o
		}
		mark := ""
		if rec == id || strings.HasPrefix(rec, id+": ") {
			mark, reason = domain.T("（推荐）", " (recommended)"), strings.TrimPrefix(rec, id+": ")
			if reason == id {
				reason = ""
			}
		}
		lines = append(lines, "- "+strconv.Itoa(n+1)+" "+label+mark)
		ids = append(ids, strconv.Itoa(n+1)+"="+id)
	}
	if reason != "" {
		lines = append(lines, domain.T("推荐理由：", "Why recommended: ")+reason)
	}
	return lines, ids
}
