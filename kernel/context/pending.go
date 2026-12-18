package kcontext

// 等你处理（§11.6 第 8 条，决定 113）：本人在场的会话每轮带上需要本人处理的事——建议、等本人回答的问题、今天页未读的提醒卡
// （按条目带处理状态）与待确认项（文档修改、Agent 启动方式）。每条带标题、截止、为什么要本人处理、这个读取者能不能替办；
// 能不能替办由命令管线对处理命令的同一份判定给出（Request.Check），不在这里另写规则。
//
// 只带变化：按（会话游标键, 条目键）记下注入过的样子，没变的不再带；条目不再等本人时给一行"已不再等你"。
// 已向本人提过：按对话（去掉插件加的 ~ 后缀）记下 Agent 说已经提过的条目（apa pending told）与推进主会话的投递；
// 注入时标出没提过、提过之后变了、临近截止与到了再提间隔的条目。时间窗与间隔在设置 › 给 Agent 的说明。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 等你处理的种类。
const (
	PendingProposal = "proposal" // 建议：接受、挂靠或忽略
	PendingQuestion = "question" // 等本人回答的问题
	PendingReview   = "review"   // 待验收：做完了等本人验收
	PendingReminder = "reminder" // 今天页未读的提醒卡
	PendingConfirm  = "confirm"  // 待确认：文档修改、Agent 启动方式
)

// 为什么要本人处理（Why）：稳定的码，注入与 Web 各按词表渲染。
const (
	WhyProposal      = "proposal"       // 建议要本人接受、挂靠或忽略
	WhyQuestion      = "question"       // 问题要本人回答
	WhyReview        = "review"         // 做完了，等本人验收
	WhyChildrenDone  = "children_done"  // 派出的子任务全部做完，等本人确认收尾
	WhyChildrenEnded = "children_ended" // 派出的子任务有做不下去或被放弃的，等本人看怎么收尾
	WhyReminder      = "reminder"       // 提醒本人还没看
	WhyAgentAnswered = "agent_answered" // Agent 替本人答了，等本人核对
	WhyRevision      = "revision"       // 文档修改等本人确认
	WhyDeclaration   = "declaration"    // Agent 的启动方式等本人确认
)

// 提醒节奏的标记（Mention）：空表示已经提过、不用再提。
const (
	MentionNew     = "new"      // 还没向本人提过
	MentionChanged = "changed"  // 提过之后状态变了
	MentionDue     = "due_soon" // 临近截止，提过也要再提一次
	MentionAgain   = "again"    // 距上次提已过了再提间隔
)

// PendingRows 是注入里"等你处理"一组最多列几条；更多的给条数与 apa pending list。
const PendingRows = 8

// Pending 是一件等本人处理的事。
type Pending struct {
	Key      string                 `json:"key"` // 稳定键（种类:对象），apa pending told 用它
	Kind     string                 `json:"kind"`
	ID       string                 `json:"id"` // 事项、投递、修订 id，或声明 "<程序>@<版本>"
	Item     string                 `json:"item,omitempty"`
	Title    string                 `json:"title"`
	Deadline *time.Time             `json:"deadline,omitempty"`
	Why      string                 `json:"why"`
	Proxy    Proxy                  `json:"proxy"`
	Entries  []domain.DeliveryEntry `json:"entries,omitempty"` // 提醒卡列的条目与各自的处理状态
	Mention  string                 `json:"mention,omitempty"`
	Told     *time.Time             `json:"told_at,omitempty"` // 最近一次向本人提过的时刻
}

// Proxy 是这个读取者能不能替本人处理这一条：判定与真去执行处理命令时相同。
type Proxy struct {
	OK      bool   `json:"ok"`
	Command string `json:"command"`          // 处理它的命令（能替办时照它做，不能时本人在 Web 做）
	Group   string `json:"group,omitempty"`  // 卡上没开的组
	Reason  string `json:"reason,omitempty"` // 不能替办的原因：hard_line（只限本人）、tier_closed（卡上没开）、out_of_scope
}

// CheckFunc 判读取者能不能对 input 执行命令 cmd（command.Executor.Allowed 绑上调用者）。
type CheckFunc func(tx *store.Tx, cmd string, input json.RawMessage) error

// Sources 是"等你处理"要借用的别的模块的判定，由入口注入（本包不依赖它们的实现）：
// Check 判能否替办；Cards 现算提醒卡条目的处理状态并去掉条目都已处理的卡（inbound.ResolveEntries 与 AllHandled）。
// 为空的不用：Check 为空不判替办，Cards 为空按投递里存的条目原样列。
type Sources struct {
	Check CheckFunc
	Cards func(*store.Tx, []domain.Delivery) ([]domain.Delivery, error)
}

// PendingNow 列出现在等本人处理的全部事项，按截止先后（没有截止的按出现先后排在后面）。只读。
func PendingNow(tx *store.Tx, src Sources) ([]Pending, error) {
	var out []Pending
	all, err := items.InPhases(tx, false, domain.PhaseProposed, domain.PhaseNeedsInput, domain.PhaseReview)
	if err != nil {
		return nil, err
	}
	for _, it := range all {
		switch {
		case it.Phase == domain.PhaseProposed:
			out = append(out, Pending{Kind: PendingProposal, ID: it.ID, Item: it.ID, Title: it.Title, Deadline: it.Deadline, Why: WhyProposal,
				Proxy: Proxy{Command: "apa accept " + it.ID + " | apa dismiss " + it.ID}})
		case it.Phase == domain.PhaseNeedsInput && it.Ask != nil && it.Ask.Resolution == nil:
			d := it.Ask.Deadline
			if d == nil {
				d = it.Deadline
			}
			out = append(out, Pending{Kind: PendingQuestion, ID: it.ID, Item: it.ID, Title: it.Title, Deadline: d, Why: WhyQuestion,
				Proxy: Proxy{Command: "apa decide " + it.ID}})
		case it.Phase == domain.PhaseReview:
			why, err := reviewWhy(tx, it.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, Pending{Kind: PendingReview, ID: it.ID, Item: it.ID, Title: it.Title, Deadline: it.Deadline, Why: why,
				Proxy: Proxy{Command: "apa item transition " + it.ID + domain.T(" --to done --reason <依据>（不通过：--to open --reason <意见>）", " --to done --reason <basis> (sent back: --to open --reason <notes>)")}})
		}
	}
	ds, err := delivery.New(delivery.Options{}).Unread(tx)
	if err == nil && src.Cards != nil {
		ds, err = src.Cards(tx, ds)
	}
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		if d.Class != domain.DeliveryReminder {
			continue
		}
		why := WhyReminder
		if !delivery.AgentReadable(d) {
			why = WhyAgentAnswered
		}
		p := Pending{Kind: PendingReminder, ID: d.ID, Item: d.Item, Title: d.Content.Title, Why: why, Entries: d.Content.Entries,
			Proxy: Proxy{Command: "apa reminder read " + d.ID + domain.T(" --reason <依据>", " --reason <basis>")}}
		if it, err := items.Get(tx, d.Item); err == nil {
			p.Deadline = it.Deadline
		} else if !isNotFound(err) {
			return nil, err
		}
		if strings.Contains(d.Item, ":") { // attention:digest 之类是占位，不是事项
			p.Item = ""
		}
		out = append(out, p)
	}
	revs, err := materials.PendingRevisions(tx)
	if err != nil {
		return nil, err
	}
	for _, r := range revs {
		out = append(out, Pending{Kind: PendingConfirm, ID: r.Revision.ID, Title: r.Material.Title, Why: WhyRevision,
			Proxy: Proxy{Command: "POST /revisions/" + r.Revision.ID + "/confirm"}})
	}
	recs, err := executors.Records(tx, executors.StatePending)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		id := r.Harness + "@" + itoa(r.Rev)
		out = append(out, Pending{Kind: PendingConfirm, ID: id, Title: r.Harness, Why: WhyDeclaration,
			Proxy: Proxy{Command: "POST /settings/declarations/" + r.Harness + "/" + itoa(r.Rev) + "/confirm"}})
	}
	for i := range out {
		p := &out[i]
		p.Key = p.Kind + ":" + p.ID
		if src.Check != nil {
			p.Proxy = proxy(tx, src.Check, *p)
		}
	}
	slices.SortStableFunc(out, func(a, b Pending) int {
		switch {
		case a.Deadline != nil && b.Deadline != nil:
			return a.Deadline.Compare(*b.Deadline)
		case a.Deadline != nil:
			return -1
		case b.Deadline != nil:
			return 1
		}
		return 0
	})
	return out, nil
}

// handler 是处理一条的命令与输入（替办判定用）。
func handler(p Pending) (string, any) {
	switch {
	case p.Kind == PendingProposal:
		return "proposal.accept", map[string]string{"id": p.ID}
	case p.Kind == PendingQuestion:
		return "decision.answer", map[string]string{"id": p.ID}
	case p.Kind == PendingReview:
		return "item.transition", map[string]string{"id": p.ID, "to": string(domain.PhaseDone), "reason": "check"}
	case p.Kind == PendingReminder:
		return "delivery.read", map[string]string{"id": p.ID}
	case p.Why == WhyRevision:
		return "revision.confirm", map[string]string{"id": p.ID}
	}
	h, rev, _ := strings.Cut(p.ID, "@")
	n := 0
	for _, c := range rev {
		n = n*10 + int(c-'0')
	}
	return "executor.confirm", map[string]any{"harness": h, "rev": n}
}

func proxy(tx *store.Tx, check CheckFunc, p Pending) Proxy {
	cmd, in := handler(p)
	raw, _ := json.Marshal(in)
	out := p.Proxy
	err := check(tx, cmd, raw)
	var de *domain.Error
	switch {
	case errors.As(err, &de) && de.Code == domain.CodeNotFound: // 命令没登记或对象刚没了：不判
	case err == nil:
		out.OK = true
	case errors.As(err, &de) && de.Code == domain.CodeTierClosed:
		out.Reason, out.Group = "tier_closed", de.Group
	case errors.As(err, &de) && de.Code == domain.CodeWebOnly:
		out.Reason = "hard_line"
	default:
		out.Reason = "out_of_scope"
	}
	return out
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// sig 是一条在注入里能看见的样子（不含提醒节奏标记）：一样就是没变化。
func (p Pending) sig() string {
	b, _ := json.Marshal(struct {
		T string
		D *time.Time
		P Proxy
		E []domain.DeliveryEntry
	}{p.Title, p.Deadline, p.Proxy, p.Entries})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// ---- 记录：注入过什么、向本人提过什么 ----

// pendingMigration 是本模块的第二次迁移：注入过的样子按会话游标键记，向本人提过的按对话记。
var pendingMigration = store.Migration{Version: 2, Ledger: 19, Name: "ledger-v19-context-pending", SQL: `CREATE TABLE context_pending (
	session TEXT NOT NULL,
	key TEXT NOT NULL,
	sig TEXT NOT NULL,
	mention TEXT NOT NULL,
	PRIMARY KEY (session, key)
) WITHOUT ROWID;
CREATE TABLE context_told (
	conversation TEXT NOT NULL,
	key TEXT NOT NULL,
	sig TEXT NOT NULL,
	at INTEGER NOT NULL,
	PRIMARY KEY (conversation, key)
) WITHOUT ROWID;`}

type told struct {
	sig string
	at  time.Time
}

func toldOf(tx *store.Tx, conv string) (map[string]told, error) {
	r, err := tx.Query(`SELECT key, sig, at FROM context_told WHERE conversation = ?`, conv)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]told{}
	for r.Next() {
		var k, s string
		var at int64
		if err := r.Scan(&k, &s, &at); err != nil {
			return nil, err
		}
		out[k] = told{s, time.Unix(0, at).UTC()}
	}
	return out, r.Err()
}

// pushedTold 是推进主会话、已送达的提醒（两层都推时的 <id>@agent）：插件按常驻说明把它转给了本人，算提过一次。
func pushedTold(tx *store.Tx, id string) (time.Time, bool, error) {
	d, err := delivery.New(delivery.Options{}).Get(tx, id+delivery.AgentSuffix)
	if isNotFound(err) {
		return time.Time{}, false, nil
	}
	if err != nil || d.State != domain.DeliveryAcknowledged && d.State != domain.DeliveryDelivered {
		return time.Time{}, false, err
	}
	return d.CreatedAt, true, nil // 投递不记送达时刻；推送紧随创建，按创建时刻算
}

// Told 记下本会话已向本人提过这些条目（按对话，插件加的 ~ 后缀不计）；不认识的键返回 not_found，什么都不记。
func Told(tx *store.Tx, session string, keys []string, src Sources) ([]string, error) {
	if session == "" {
		return nil, domain.NewError(domain.CodeInvalidRequest, "a session is required", "call apa --session <id> pending told from the conversation that told the user")
	}
	now, err := PendingNow(tx, src)
	if err != nil {
		return nil, err
	}
	byKey := map[string]Pending{}
	for _, p := range now {
		byKey[p.Key] = p
	}
	for _, k := range keys {
		if _, ok := byKey[k]; !ok {
			return nil, domain.NewError(domain.CodeNotFound, "no pending entry "+k, "list them with apa pending list; an entry that left the list needs no mention")
		}
	}
	at := clock.Now().UnixNano()
	for _, k := range keys {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO context_told (conversation, key, sig, at) VALUES (?, ?, ?, ?)`,
			conversation(session), k, byKey[k].sig(), at); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// mark 按提醒节奏给每条标上该不该提（Mention）与最近提过的时刻。
func mark(tx *store.Tx, ps []Pending, session string, pol policy.Policy) error {
	tl, err := toldOf(tx, conversation(session))
	if err != nil {
		return err
	}
	now := clock.Now()
	for i := range ps {
		p := &ps[i]
		t, ok := tl[p.Key]
		if p.Kind == PendingReminder {
			if at, pushed, err := pushedTold(tx, p.ID); err != nil {
				return err
			} else if pushed && (!ok || at.After(t.at)) {
				t, ok = told{p.sig(), at}, true
			}
		}
		switch {
		case !ok:
			p.Mention = MentionNew
			continue
		case t.sig != p.sig():
			p.Mention = MentionChanged
		case p.Deadline != nil && now.After(p.Deadline.Add(-pol.Injection.DueWindow())) && t.at.Before(p.Deadline.Add(-pol.Injection.DueWindow())):
			p.Mention = MentionDue
		case now.Sub(t.at) >= pol.Injection.Repeat():
			p.Mention = MentionAgain
		}
		at := t.at
		p.Told = &at
	}
	return nil
}

// PendingDelta 是这一轮要带的"等你处理"：有变化（或该提）的条目、已不再等本人的条目、没变化因而不带的条数。
type PendingDelta struct {
	Rows      []Pending `json:"rows,omitempty"`
	Gone      []Gone    `json:"gone,omitempty"`
	Unchanged int       `json:"unchanged,omitempty"`
}

// Gone 是上次注入过、现在不再等本人处理的条目。
type Gone struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// pendingDelta 算出 key（会话游标键）这一轮的"等你处理"，并在同一事务里记下这次注入过的样子。
// inScope 是会话的作用域：属于某个项目的会话只看这个项目里的事（不串项目，§7.6），不属于任何项目的会话看全部。
func pendingDelta(tx *store.Tx, key, session string, pol policy.Policy, src Sources, inScope func(project string) bool) (*PendingDelta, error) {
	all, err := PendingNow(tx, src)
	if err != nil {
		return nil, err
	}
	var ps []Pending
	for _, p := range all {
		proj, err := projectOf(tx, p)
		if err != nil {
			return nil, err
		}
		if inScope(proj) {
			ps = append(ps, p)
		}
	}
	if err := mark(tx, ps, session, pol); err != nil {
		return nil, err
	}
	type rec struct{ sig, mention, title string }
	before := map[string]rec{}
	r, err := tx.Query(`SELECT key, sig, mention FROM context_pending WHERE session = ?`, key)
	if err != nil {
		return nil, err
	}
	for r.Next() {
		var k, s, m string
		if err := r.Scan(&k, &s, &m); err != nil {
			r.Close()
			return nil, err
		}
		before[k] = rec{sig: s, mention: m}
	}
	r.Close()
	if err := r.Err(); err != nil {
		return nil, err
	}
	d := &PendingDelta{}
	seen := map[string]bool{}
	for _, p := range ps {
		seen[p.Key] = true
		if b, ok := before[p.Key]; ok && b.sig == p.sig() && b.mention == p.Mention {
			d.Unchanged++
			continue
		}
		d.Rows = append(d.Rows, p)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO context_pending (session, key, sig, mention) VALUES (?, ?, ?, ?)`, key, p.Key, p.sig(), p.Mention); err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(before))
	for k := range before {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if seen[k] {
			continue
		}
		d.Gone = append(d.Gone, Gone{Key: k, Title: goneTitle(tx, k)})
		if _, err := tx.Exec(`DELETE FROM context_pending WHERE session = ? AND key = ?`, key, k); err != nil {
			return nil, err
		}
	}
	if len(d.Rows) == 0 && len(d.Gone) == 0 { // 全都没变：这一轮不为它注入
		return nil, nil
	}
	return d, nil
}

// goneTitle 是已离开清单的条目的标题：事项与投递还在就取它们的标题，否则只给键。
func goneTitle(tx *store.Tx, key string) string {
	kind, id, _ := strings.Cut(key, ":")
	switch kind {
	case PendingProposal, PendingQuestion, PendingReview:
		if it, err := items.Get(tx, id); err == nil {
			return it.Title
		}
	case PendingReminder:
		if d, err := delivery.New(delivery.Options{}).Get(tx, id); err == nil {
			return d.Content.Title
		}
	}
	return ""
}

// ---- 注入格式 ----

var (
	whyText = map[string]domain.Pair{WhyProposal: {"建议，要你接受、挂靠或忽略", "proposal, to accept, attach or dismiss"}, WhyQuestion: {"问题，要你回答", "question, to answer"},
		WhyReview: {"待验收，做完了等你验收", "review, done and waiting for your check"}, WhyChildrenDone: {"待验收，派出的子任务全部完成，等你确认收尾", "review, all delegated children are done, waiting for you to wrap up"},
		WhyChildrenEnded: {"待验收，派出的子任务有没做成的，等你看怎么收尾", "review, some delegated children did not succeed, waiting for you to decide how to wrap up"}, WhyReminder: {"提醒，你还没看", "reminder, not read yet"},
		WhyAgentAnswered: {"Agent 替你答了，等你核对", "an agent answered for you, waiting for your check"}, WhyRevision: {"文档修改，等你确认", "document revision, waiting for your confirmation"}, WhyDeclaration: {"Agent 的启动方式，等你确认", "how an agent is launched, waiting for your confirmation"}}
	mentionText = map[string]domain.Pair{MentionNew: {"没提过", "new"}, MentionChanged: {"提过之后有变化", "changed since raised"}, MentionDue: {"临近截止，再提一次", "due soon, raise again"}, MentionAgain: {"上次提过已久，可再提一次", "raised long ago, may raise again"}, "": {"已提过", "already raised"}}
	entryKind   = map[string]domain.Pair{domain.EntryDecide: {"要你定", "to decide"}, domain.EntryNotice: {"知道一下", "to know"}}
	entryState  = map[string]domain.Pair{domain.EntryPending: {"还没处理", "not handled"}, domain.EntryAccepted: {"已接受", "accepted"}, domain.EntryDropped: {"已忽略或并入别处", "dismissed or merged elsewhere"}, domain.EntryConverted: {"已转成建议", "turned into a proposal"}}
)

func (p Proxy) text() string {
	switch {
	case p.OK:
		return domain.T("可替办：", "you may handle it: ") + p.Command
	case p.Reason == "": // 没判（入口没给判定）：只给处理命令
		return domain.T("处理：", "handle: ") + p.Command
	case p.Reason == "hard_line":
		return domain.T("只限本人，不能替办", "only the user, you may not handle it")
	case p.Reason == "tier_closed":
		return domain.T("不能替办：权限卡没开 ", "you may not handle it: your card lacks ") + p.Group
	}
	return domain.T("不能替办：钥匙够不到", "you may not handle it: out of your key's scope")
}

// render 是注入里的"等你处理"一组；nil 或没有可带的条目时为空串。
func (d *PendingDelta) render() string {
	if d == nil || len(d.Rows) == 0 && len(d.Gone) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(domain.T("## 等你处理（", "## Waiting for you (") + inject.TurnText() + domain.T("）\n", ")\n"))
	rows := d.Rows
	if len(rows) > PendingRows {
		rows = rows[:PendingRows]
	}
	for _, p := range rows {
		deadline := domain.T("无", "none")
		if p.Deadline != nil {
			deadline = p.Deadline.UTC().Format(time.RFC3339)
		}
		b.WriteString("- " + p.Key + " | " + oneLine(p.Title) + domain.T(" | 截止 ", " | deadline ") + deadline + " | " + whyText[p.Why].String() + " | " + p.Proxy.text() + " | " + mentionText[p.Mention].String() + "\n")
		if len(p.Entries) > 0 {
			var es []string
			for _, e := range p.Entries {
				id := e.Item
				if id == "" {
					id = e.Event
				}
				es = append(es, entryKind[e.Kind].String()+" "+id+" "+oneLine(e.Title)+domain.T("（", " (")+entryState[e.State].String()+domain.T("）", ")"))
			}
			b.WriteString(domain.T("  条目：", "  entries: ") + strings.Join(es, domain.T("；", "; ")) + "\n")
		}
	}
	for _, g := range d.Gone {
		b.WriteString(domain.T("- 已不再等你：", "- no longer waiting for you: ") + g.Key)
		if g.Title != "" {
			b.WriteString(" " + oneLine(g.Title))
		}
		b.WriteString("\n")
	}
	if more := len(d.Rows) - len(rows); more > 0 {
		b.WriteString(moreLine(more, "apa pending list"))
	}
	return b.String()
}

// PendingList 是 apa pending list：现在等本人处理的全部条目；带会话时按它标提醒节奏。只读。
func PendingList(tx *store.Tx, session string, pol policy.Policy, src Sources) ([]Pending, error) {
	ps, err := PendingNow(tx, src)
	if err != nil || session == "" {
		return ps, err
	}
	return ps, mark(tx, ps, session, pol)
}

// projectOf 是一条"等你处理"所属的项目：事项与提醒取事项的项目，文档修改取材料的项目；Agent 启动方式与不挂事项的提醒不属于任何项目。
func projectOf(tx *store.Tx, p Pending) (string, error) {
	switch {
	case p.Why == WhyRevision:
		v, err := materials.GetRevision(tx, p.ID)
		if err != nil {
			return "", err
		}
		m, err := materials.Get(tx, v.Material)
		return m.Project, err
	case p.Item != "":
		it, err := items.Get(tx, p.Item)
		if isNotFound(err) {
			return "", nil
		}
		return it.Project, err
	}
	return "", nil
}

// reviewWhy 是待验收的事项为什么在等本人：有委派子事项时按它们的现状（全部做完，或有没做成的），否则是一般的待验收。
func reviewWhy(tx *store.Tx, id string) (string, error) {
	kids, err := items.Children(tx, id)
	if err != nil {
		return "", err
	}
	why := WhyReview
	for _, k := range kids {
		if k.Kind != domain.KindDelegation {
			continue
		}
		if k.Phase != domain.PhaseDone {
			return WhyChildrenEnded, nil
		}
		why = WhyChildrenDone
	}
	return why, nil
}
