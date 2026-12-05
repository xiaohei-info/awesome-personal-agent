// Package kcontext 是连接模块的 `apa context`（设计 §7.6、§11.6、§14.10）：按会话游标返回账本的增量投影，
// 是注入与运行者读取上下文的同一个接口。
//
// 本包只读账本（事项、项目、材料登记、事件、策略），自己写的只有会话游标；挂靠消息经 followmsg.Forward 推进。内容只带事项 id、
// 标题、阶段、截止、建议动作，材料只带标题与变更摘要，不带事项正文、材料正文与来源正文；挂靠消息是唯一带外部正文的部分，由 kernel/allowlist 过滤（§14.6）。
// 投递记录与在途运行提示读各自模块的公开查询（kernel/delivery、kernel/background），口径只在那里定义。
package kcontext

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/allowlist"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/followmsg"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// InstructionVersion 是常驻指令的当前版本；插件带着自己持有的版本来问，过期就提示更新。
// 常驻指令（`apa guide`）的内容变化时递增。
const InstructionVersion = 10

// Module 登记会话游标表。游标是事件序号，只属于本模块。
var Module = store.Module{Name: "context", Migrations: []store.Migration{{
	Version: 1, Name: "create-context-cursor",
	SQL: `CREATE TABLE context_cursor (
	session TEXT PRIMARY KEY,
	seq INTEGER NOT NULL
) WITHOUT ROWID;`,
}, pendingMigration}}

// 变更会让事项进入增量的事件类型。
var itemEvents = []string{domain.EvItemCreated, domain.EvItemUpdated, domain.EvItemPhaseChanged, domain.EvItemDeadlinePassed, domain.EvItemProgressAdded, domain.EvProposalAttached,
	domain.EvDecisionRequested, domain.EvDecisionResolved, domain.EvDelegationCreated, domain.EvDelegationReported, followmsg.EvAttached}

var projectEvents = []string{domain.EvProjectUpdated, domain.EvProjectAllowedExecutorsChanged}

// deltaTypes are the event types changes reads; the rest of the log (sources, runs, health…) is never loaded.
var deltaTypes = slices.Concat(itemEvents, projectEvents, []string{domain.EvMaterialRevised})

// unfinished are the phases a read from the start lists items in (closed ones are not changes, see settled).
var unfinished = slices.DeleteFunc(slices.Clone(domain.Phases), domain.Phase.Terminal)

// Request 是一次 `apa context` 调用。
type Request struct {
	Session     string         // 空：不读不写游标，返回完整投影（运行者读取上下文）
	Scope       projects.Scope // 当前目录到项目的映射输入（§7.6）
	Instruction int            // 插件持有的指令版本；0 表示未上报
	// All 是显式的跨项目视图（`--scope all`）。映射不出项目时默认只给无项目的事项，不猜、不串项目（§7.6）。
	All bool
	// ItemScope 是 `--scope item`（§7.6）：不看游标，给事项条目和未确认的挂靠消息。Item 为空时按 Reader 确定事项。
	ItemScope bool
	Item      string
	// InFlight 要本会话派出、还没回执的外部派活（插件进程重启后的第一轮，§6.17）；只在带 Session 时有效。
	InFlight bool
	Reader   Reader
	// Pending 是"等你处理"借用的判定（能否替办、提醒卡条目状态），由入口注入。
	Pending Sources
	// AgentsMD 是 CLI 对工作目录 AGENTS.md 的上报；Guides 判定项目规范怎么给（入口注入，nil 时不带规范）。
	AgentsMD agentsmd.Report
	Guides   Guides
}

// Guides 判定项目规范怎么给这次读取（kernel/agentsmd.Service）。
type Guides interface {
	Guide(tx *store.Tx, project string, rep agentsmd.Report) (*agentsmd.Guide, error)
}

// Reader 是读取者的身份，决定挂靠消息的白名单过滤和是否推进状态。
type Reader struct {
	Level     authz.Level
	Principal string
	Harness   string // 钥匙所属的 harness：委派历史据它标 own（只是方便字段，不是边界）
	Agent     string // 所属 Agent：后台运行看哪些消息按它的权限卡（§14.6）
	// Unattended 为真表示按后台口径读（所属 Agent 有 APA 拉起的在途运行，command.Caller.Unattended）；
	// Targets 是这些在途运行的目标事项。
	Unattended bool
	Targets    []string
}

// ItemMessages 是一个事项转给读取者的挂靠消息。
type ItemMessages struct {
	Item string `json:"item"`
	followmsg.Forwarded
	// Withheld 是因为"后台运行只看信任发件人的消息"没给这个读取者看的、还没确认的消息条数（§14.6）。
	Withheld int `json:"filtered_messages,omitempty"`
}

// Entry 是增量里的一个事项，不含正文。
type Entry struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	Phase    domain.Phase `json:"phase"`
	Deadline *time.Time   `json:"deadline,omitempty"`
	Action   string       `json:"action"` // 建议动作（命令行）
	// Running：事项上有排队或运行中的运行（§7.6），主会话与运行者据此避免重复处理。
	Running bool `json:"running,omitempty"`
	// Last 是事项所在序列最近一次委派（§6.17），注入里多一行；完整记录与句柄用 --scope item 读。
	Last *LastDispatch `json:"last_dispatch,omitempty"`
	// Progress 只在增量里：游标之后新写的最近一条进展（含委派回报写给父事项的那条）。
	Progress string `json:"progress,omitempty"`
}

// LastDispatch 是注入用的最近一次委派摘要，不带句柄。
type LastDispatch struct {
	Item      string `json:"item"` // 记录所在的事项（可能是子事项）
	Executor  string `json:"executor"`
	Label     string `json:"label,omitempty"`
	Session   string `json:"session,omitempty"`
	Resumable bool   `json:"resumable"`
	State     string `json:"state"`
	Harness   string `json:"harness"`
	Own       bool   `json:"own"`
}

// DeliveryEntry 是一条路由为注入的投递：只带标题、摘要、选项与建议动作，不带来源正文。
type DeliveryEntry struct {
	ID      string   `json:"id"`
	Item    string   `json:"item"`
	Class   string   `json:"class"`
	Title   string   `json:"title"`
	Summary string   `json:"summary,omitempty"`
	Options []string `json:"options,omitempty"`
	Action  string   `json:"action,omitempty"`
}

// Instruction 报告常驻指令是否过期。
type Instruction struct {
	Current int  `json:"current"`
	Stale   bool `json:"stale"`
}

// ProjectContext 是项目信息、repos 属性和允许的执行者。
type ProjectContext struct {
	ID               string               `json:"id"`
	Name             string               `json:"name"`
	Intro            string               `json:"intro,omitempty"`
	Tags             []string             `json:"tags,omitempty"`
	Status           domain.ProjectStatus `json:"status"`
	Repos            []domain.Repo        `json:"repos,omitempty"`
	AllowedExecutors []string             `json:"allowed_executors"` // nil 不限制；空切片只能指派给本人
	// Guideline 是项目规范：工作目录的 AGENTS.md 已是当前渲染时只给指向，否则带正文（§12.5）。没有生效的规范时为空。
	Guideline *agentsmd.Guide `json:"guideline,omitempty"`
}

// MaterialEntry 是作用域内自上次以来有变更的材料：只带标题与变更摘要（托管型另带路径），不带正文（§11.6、§12.4）。
type MaterialEntry struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"` // 托管型的"仓库:路径"
	Summary string `json:"summary"`        // 最近一次变更的摘要：生成型起草的修订变更摘要，没有时取变更理由（修订理由、托管文档 commit 刷新或路径消失）
}

// Result 是增量投影。Cursor 是本次读到的事件序号。
type Result struct {
	Cursor      int64           `json:"cursor"`
	Instruction Instruction     `json:"instruction"`
	Project     *ProjectContext `json:"project,omitempty"` // 无项目作用域，或项目自上次起没有变化时为空
	Items       []Entry         `json:"items"`
	Materials   []MaterialEntry `json:"materials,omitempty"`
	Deliveries  []DeliveryEntry `json:"deliveries,omitempty"`
	Messages    []ItemMessages  `json:"messages,omitempty"`
	// History 只在 --scope item：每个目标事项所在序列最近的委派记录（§6.17）。
	History []ItemHistory `json:"history,omitempty"`
	// Overview 是不属于任何项目的会话从头读时的工作台概览（§7.6）；有它时 Items 为空。
	Overview []OverviewGroup `json:"overview,omitempty"`
	// Unattached 是本会话记下、还没挂到事项上的派活，每轮都给（§6.17）。
	Unattached []UnattachedDispatch `json:"unattached_dispatches,omitempty"`
	// InFlight 只在请求带 InFlight 时：本会话派出、还没回执的外部派活（§6.17）。
	InFlight []InFlightDispatch `json:"in_flight_dispatches,omitempty"`
	// Pending 是本人在场的会话这一轮的"等你处理"：只带变化（§11.6）。
	Pending *PendingDelta `json:"pending,omitempty"`
}

// Build 返回 req 的增量投影。带 Session 时在同一事务里把游标推进到本次读到的位置，
// 因此调用方须用写事务；不带 Session 时只读。ItemScope 可能推进挂靠消息，同样须用写事务。
func Build(tx *store.Tx, req Request) (Result, error) {
	var res Result
	head, err := eventlog.Head(tx)
	if err != nil {
		return res, err
	}
	if req.ItemScope {
		return buildItem(tx, req, head)
	}
	project, err := projects.Resolve(tx, req.Scope)
	if err != nil {
		return res, err
	}
	var inboxID string
	if !req.All && project == "" {
		if id, ok, err := projects.InboxID(tx); err != nil {
			return res, err
		} else if ok {
			inboxID = id
		}
	}
	// 工作台视图：不属于任何项目的会话看全部项目（§7.6）。从头读给分组概览，之后只收事项级变化。
	workbench := req.Session != "" && !req.All && project == ""
	inScope := func(p string) bool {
		return req.All || workbench || p == project || (project == "" && inboxID != "" && p == inboxID)
	}
	// 游标按（会话, 作用域）保存：同一会话换作用域不会漏掉新作用域里更早的变更。
	key := req.Session + "\x00" + project
	if req.All {
		key += "\x00all"
	}
	after, err := cursor(tx, key, req.Session, head)
	if err != nil {
		return res, err
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return res, err
	}

	// A read from the start (after == 0) does not walk the whole event log: the workbench gives the overview instead of
	// changes, and other scopes list the items that are current (current); both still take material changes.
	var (
		changed        []string
		changed2       map[string]itemChange
		attached       map[string]bool
		projectChanged bool
		mats           []matChange
	)
	switch {
	case after > 0:
		changed, changed2, attached, projectChanged, mats, err = changes(tx, after, head, project, deltaTypes)
	case workbench:
		_, _, _, _, mats, err = changes(tx, 0, head, project, []string{domain.EvMaterialRevised})
	default:
		if changed, attached, err = current(tx, inScope); err == nil {
			_, _, _, _, mats, err = changes(tx, 0, head, project, []string{domain.EvMaterialRevised})
		}
	}
	if err != nil {
		return res, err
	}
	res = Result{Cursor: head, Items: []Entry{}, Instruction: instruction(req)}
	if req.Session != "" {
		if res.Unattached, err = unattached(tx, req.Session); err != nil {
			return res, err
		}
		if req.InFlight {
			if res.InFlight, err = inFlight(tx, req.Session); err != nil {
				return res, err
			}
		}
	}
	// 等你处理只进本人在场的会话：按后台口径的读取不给、不记（§11.6 第 1 条）。
	if req.Session != "" && !req.Reader.Unattended {
		if res.Pending, err = pendingDelta(tx, key, req.Session, pol, req.Pending, inScope); err != nil {
			return res, err
		}
	}
	var tracked map[string]bool
	if workbench && after == 0 {
		if res.Overview, err = overview(tx, req, pol); err != nil { // 概览就是现状，不再逐条列变化
			return res, err
		}
	} else if workbench {
		ts, err := Tracking(tx, req.Session, 0)
		if err != nil {
			return res, err
		}
		tracked = map[string]bool{}
		for _, it := range ts {
			tracked[it.ID] = true
		}
	}

	for _, id := range changed {
		it, err := items.Get(tx, id)
		if err != nil {
			if isNotFound(err) { // 已物理删除的事项不在增量里
				continue
			}
			return res, err
		}
		if !inScope(it.Project) {
			continue
		}
		if after == 0 {
			// 从头读（新会话、压缩或网关重启后的新游标）给的是现状摘要：早已结束的事项不是变化，不带。
			if stale, err := settled(tx, it); err != nil {
				return res, err
			} else if stale {
				continue
			}
		}
		// 工作台增量只收事项级变化：只有普通字段改动的事项，除非本会话在跟，不带。
		if tracked != nil && !tracked[id] && !changed2[id].itemLevel {
			continue
		}
		forwarded := false
		if req.Session != "" && attached[id] { // 不带会话时是只读事务，也不算增量
			n := len(res.Messages)
			if res.Messages, err = appendMessages(tx, res.Messages, req.Reader, it, pol); err != nil {
				return res, err
			}
			forwarded = len(res.Messages) > n
		}
		// 渲染出来与游标那一刻相同、这次也没有真的转交消息：不是可见变化，不带。
		if after > 0 && !forwarded {
			if same, err := unchanged(tx, it, after); err != nil {
				return res, err
			} else if same {
				continue
			}
		}
		e, _, err := entry(tx, it, pol, req.Reader)
		if err != nil {
			return res, err
		}
		if after > 0 && changed2[id].progress != "" {
			e.Progress = changed2[id].progress
		}
		res.Items = append(res.Items, e)
	}

	if project != "" && !req.All && (after == 0 || projectChanged || guidelineChanged(tx, mats, project)) {
		p, err := projects.Get(tx, project)
		if err != nil {
			return res, err
		}
		res.Project = &ProjectContext{ID: p.ID, Name: p.Name, Intro: p.Intro, Tags: p.Tags, Status: p.Status, Repos: p.Repos, AllowedExecutors: p.AllowedExecutors}
		if req.Guides != nil {
			if res.Project.Guideline, err = req.Guides.Guide(tx, project, req.AgentsMD); err != nil {
				return res, err
			}
		}
	}
	for _, mc := range mats {
		m, err := materials.Get(tx, mc.id)
		if err != nil {
			if isNotFound(err) { // 已物理删除
				continue
			}
			return res, err
		}
		if inScope(m.Project) || m.Project == "" { // 全局规范对每个作用域都有效
			sum := mc.reason
			if mc.rev != "" {
				if v, err := materials.GetRevision(tx, mc.rev); err == nil && v.Summary != "" {
					sum = v.Summary
				} else if err != nil && !isNotFound(err) {
					return res, err
				}
			}
			res.Materials = append(res.Materials, MaterialEntry{ID: m.ID, Title: m.Title, Kind: m.Kind, Path: m.Location, Summary: sum})
		}
	}
	if res.Deliveries, err = injected(tx, req, pol, project, inboxID, workbench); err != nil {
		return res, err
	}
	if res.Pending != nil { // 一件事只在一处：这一轮在"等你处理"里的建议与问题不再作为事项增量列一遍
		res.Items = slices.DeleteFunc(res.Items, func(e Entry) bool {
			return slices.ContainsFunc(res.Pending.Rows, func(p Pending) bool { return p.Item == e.ID && p.Kind != PendingReminder })
		})
	}
	if res.Pending != nil && len(res.Deliveries) > 0 { // 这一轮作为提醒带上的投递不在"等你处理"里再列一遍
		res.Pending.Rows = slices.DeleteFunc(res.Pending.Rows, func(p Pending) bool {
			return slices.ContainsFunc(res.Deliveries, func(d DeliveryEntry) bool { return d.ID == p.ID })
		})
	}

	if req.Session != "" {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO context_cursor (session, seq) VALUES (?, ?)`, key, head); err != nil {
			return res, err
		}
	}
	return res, nil
}

// guidelineChanged：作用域的项目规范或全局规范在增量里有生效变更，项目块（连同规范）要重给。
func guidelineChanged(tx *store.Tx, mats []matChange, project string) bool {
	for _, mc := range mats {
		if m, err := materials.Get(tx, mc.id); err == nil && m.Kind == materials.KindGuideline && (m.Project == project || m.Project == "") {
			return true
		}
	}
	return false
}

func closed(it domain.Item) bool {
	return it.Phase == domain.PhaseDone || it.Phase == domain.PhaseDropped
}

// settled：事项已结束且不再有人等它。已结束的委派子事项在父事项结束前仍是待接手的回收结果（§7.6），不算。
func settled(tx *store.Tx, it domain.Item) (bool, error) {
	if !closed(it) || it.Kind != domain.KindDelegation {
		return closed(it), nil
	}
	id, ok, err := items.ParentOf(tx, it.ID)
	if err != nil || !ok {
		return true, err
	}
	parent, err := items.Get(tx, id)
	if isNotFound(err) {
		return true, nil
	}
	return closed(parent), err
}

// buildItem 是 `--scope item`：不读不写游标，也不带投递与项目上下文。
func buildItem(tx *store.Tx, req Request, head int64) (Result, error) {
	res := Result{Cursor: head, Items: []Entry{}, Instruction: instruction(req)}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return res, err
	}
	targets, err := itemTargets(tx, req)
	if err != nil {
		return res, err
	}
	for _, it := range targets {
		e, hist, err := entry(tx, it, pol, req.Reader)
		if err != nil {
			return res, err
		}
		res.Items = append(res.Items, e)
		if len(hist) > 0 {
			res.History = append(res.History, ItemHistory{Item: it.ID, Dispatches: hist})
		}
		if res.Messages, err = appendMessages(tx, res.Messages, req.Reader, it, pol); err != nil {
			return res, err
		}
	}
	return res, nil
}

func entry(tx *store.Tx, it domain.Item, pol policy.Policy, r Reader) (Entry, []HistoryEntry, error) {
	running, err := background.InFlight(tx, it.ID)
	if err != nil {
		return Entry{}, nil, err
	}
	e := Entry{ID: it.ID, Title: it.Title, Phase: it.Phase, Deadline: it.Deadline, Action: action(it), Running: running}
	hist, err := History(tx, it, r.Harness)
	if err != nil || len(hist) == 0 {
		return e, hist, err
	}
	h := hist[0]
	e.Last = &LastDispatch{Item: h.Item, Executor: h.Executor.ID, Label: h.Executor.Label, Session: h.Session, Resumable: h.Resumable,
		State: h.State, Harness: h.Harness, Own: h.Own}
	return e, hist, nil
}

// itemTargets：显式 Item；否则按后台口径的读取者取在途运行的目标事项，其他读取者取分配给自己的未关闭事项。
func itemTargets(tx *store.Tx, req Request) ([]domain.Item, error) {
	id := req.Item
	if id == "" && req.Reader.Unattended {
		var out []domain.Item
		for _, t := range req.Reader.Targets {
			it, err := items.Get(tx, t)
			if err != nil {
				return nil, err
			}
			out = append(out, it)
		}
		return out, nil
	}
	if id != "" {
		it, err := items.Get(tx, id)
		if err != nil {
			return nil, err
		}
		return []domain.Item{it}, nil
	}
	if req.Reader.Principal == "" {
		return nil, nil
	}
	mine, err := items.List(tx, items.Filter{Assignee: req.Reader.Principal})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(mine, closed), nil
}

// appendMessages 按读取者过滤并取事项的挂靠消息：负责者才推进状态并拿确认游标。没有消息时不追加。
func appendMessages(tx *store.Tx, to []ItemMessages, r Reader, it domain.Item, pol policy.Policy) ([]ItemMessages, error) {
	read := followmsg.Peek
	owns, err := r.responsible(tx, it)
	if err != nil {
		return to, err
	}
	if owns {
		read = followmsg.Forward
	}
	keep := allowlist.Keep(pol, allowlist.Reader{Level: r.Level, Unattended: r.Unattended, Agent: r.Agent}, it)
	f, err := read(tx, it.ID, keep)
	if err != nil {
		return to, err
	}
	withheld, err := allowlist.Withheld(tx, it.ID, keep)
	if err != nil || len(f.Messages) == 0 && withheld == 0 {
		return to, err
	}
	return append(to, ItemMessages{Item: it.ID, Forwarded: f, Withheld: withheld}), nil
}

// responsible：按后台口径的读取者对在途运行的目标事项与它们的委派子事项负责；其他读取者对分配给自己的事项负责，
// 也对自己发起的委派子事项负责（子 agent 多数没有 APA 凭据，由发起委派的主会话转交并回执，§7.6）。
// 白名单过滤照旧按读取者级别与事项的 unattended 生效，与这里无关。
func (r Reader) responsible(tx *store.Tx, it domain.Item) (bool, error) {
	if !r.Unattended {
		if r.Principal == "" {
			return false, nil
		}
		return items.BoundTo(tx, r.Principal, authz.Object{ID: it.ID, Assignee: it.Assignee})
	}
	if slices.Contains(r.Targets, it.ID) {
		return true, nil
	}
	if it.Kind != domain.KindDelegation {
		return false, nil
	}
	parent, ok, err := items.ParentOf(tx, it.ID)
	return ok && slices.Contains(r.Targets, parent), err
}

func instruction(req Request) Instruction {
	return Instruction{Current: InstructionVersion, Stale: req.Instruction != 0 && req.Instruction != InstructionVersion}
}

// conversation 去掉插件在压缩或重启后加的 "~<序号>" 游标后缀：投递按对话判重，同一对话只带一次
// （代价：上下文压缩后不再重带）。
func conversation(session string) string {
	if i := strings.LastIndexByte(session, '~'); i > 0 {
		if _, err := strconv.ParseUint(session[i+1:], 10, 64); err == nil {
			return session[:i]
		}
	}
	return session
}

// injected 返回作用域内待注入的投递。带 Session 时每条只给该会话一次，并记 injected_to_session；
// 不带 Session 给全部且不记录。投递的事项不在账本里（如合并摘要）时只在无项目作用域出现。
// 按后台口径的读取（所属 Agent 有在途运行）既拿不到也不记录：投递是说给本人的，只进本人在场的会话（§11.6）。
// With a main session ID set, only that conversation gets and records them: scheduled, one-off or other conversations
// opened with the same key must neither read them first (the sweep would close them out as delivered) nor use up the
// one carry left after they fall back to the Web (§6.9, Decision 120).
func injected(tx *store.Tx, req Request, pol policy.Policy, project, inboxID string, workbench bool) ([]DeliveryEntry, error) {
	if req.Reader.Unattended || pol.MainSessionID != "" && conversation(req.Session) != conversation(pol.MainSessionID) {
		return nil, nil
	}
	q := delivery.New(delivery.Options{})
	ds, err := q.Injectable(tx)
	if err != nil {
		return nil, err
	}
	var out []DeliveryEntry
	for _, d := range ds {
		if req.Session != "" && slices.ContainsFunc(d.Injections, func(in domain.Injection) bool { return conversation(in.Session) == conversation(req.Session) }) {
			continue
		}
		e := DeliveryEntry{ID: d.ID, Item: d.Item, Class: string(d.Class), Title: d.Content.Title, Summary: d.Content.Summary, Options: d.Content.Options}
		it, err := items.Get(tx, d.Item)
		switch {
		case err == nil:
			if !req.All && !workbench && it.Project != project && !(project == "" && inboxID != "" && it.Project == inboxID) {
				continue
			}
			e.Action = action(it)
		case isNotFound(err):
			if !req.All && project != "" {
				continue
			}
		default:
			return nil, err
		}
		if req.Session != "" {
			if _, err := q.Inject(tx, d.ID, req.Session); err != nil {
				return nil, err
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// cursor 读会话游标。游标超过当前序号（账本被恢复到较早状态）时从头开始，宁可重复也不漏。
func cursor(tx *store.Tx, key, session string, head int64) (int64, error) {
	if session == "" {
		return 0, nil
	}
	r, err := tx.Query(`SELECT seq FROM context_cursor WHERE session = ?`, key)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var seq int64
	if r.Next() {
		if err := r.Scan(&seq); err != nil {
			return 0, err
		}
	}
	if err := r.Err(); err != nil {
		return 0, err
	}
	if seq > head {
		return 0, nil
	}
	return seq, nil
}

// matChange 是一份材料在增量里的最近一次变更。
type matChange struct {
	id     string
	seq    int64
	reason string
	rev    string // 生效的修订；托管型刷新没有
}

// itemChange 是一个事项在增量区间里的变化：有没有事项级事件（普通字段改动之外的），以及最近一条新进展。
type itemChange struct {
	itemLevel bool
	progress  string
}

// changes 读 (after, head] 里类型在 types 之中的现场事件（只读这些类型，SQL 层过滤），返回按最近变更先后排序的去重事项 id、
// 每个事项的变化、其中有新挂靠消息的事项、作用域项目是否有变更，以及有生效变更（material.revised）的材料，同样按最近变更先后排序。
func changes(tx *store.Tx, after, head int64, project string, types []string) (ids []string, byItem map[string]itemChange, attached map[string]bool, projectChanged bool, mats []matChange, err error) {
	last := map[string]int64{}
	attached = map[string]bool{}
	byItem = map[string]itemChange{}
	byMat := map[string]matChange{}
	for after < head {
		es, err := eventlog.Query(tx, eventlog.Filter{Types: types, Live: true}, after, 500)
		if err != nil {
			return nil, nil, nil, false, nil, err
		}
		if len(es) == 0 {
			break
		}
		for _, en := range es {
			after = en.Event.Seq
			switch t := en.Event.Type; {
			case slices.Contains(itemEvents, t):
				last[en.Event.Object] = en.Event.Seq
				attached[en.Event.Object] = attached[en.Event.Object] || t == followmsg.EvAttached
				ch := byItem[en.Event.Object]
				ch.itemLevel = ch.itemLevel || t != domain.EvItemUpdated
				if t == domain.EvItemProgressAdded {
					var p struct {
						Progress *domain.Progress `json:"progress"`
					}
					if json.Unmarshal(en.Event.Payload, &p) == nil && p.Progress != nil {
						ch.progress = p.Progress.Text
					}
				}
				byItem[en.Event.Object] = ch
			case slices.Contains(projectEvents, t) && en.Event.Object == project:
				projectChanged = true
			case t == domain.EvMaterialRevised && !en.Tombstone:
				var p struct {
					Revision struct {
						ID string `json:"id"`
					} `json:"revision"`
				}
				_ = json.Unmarshal(en.Event.Payload, &p) // 托管型刷新的 payload 没有修订
				byMat[en.Event.Object] = matChange{id: en.Event.Object, seq: en.Event.Seq, reason: en.Event.Reason, rev: p.Revision.ID}
			}
		}
	}
	for id := range last {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return int(last[a] - last[b]) })
	for _, mc := range byMat {
		mats = append(mats, mc)
	}
	slices.SortFunc(mats, func(a, b matChange) int { return int(a.seq - b.seq) })
	return ids, byItem, attached, projectChanged, mats, nil
}

// current is what a read from the start (after == 0) lists outside the workbench: the items in scope that are not settled
// (unfinished ones, and finished delegations a parent still has to take over) and have a live item event, ordered by
// their latest one, plus which of them ever had a message attached. It is what changes from 0 gives after the settled
// filter, reading only these items' events instead of the whole log.
func current(tx *store.Tx, inScope func(project string) bool) (ids []string, attached map[string]bool, err error) {
	open, err := items.InPhases(tx, unfinished...)
	if err != nil {
		return nil, nil, err
	}
	back, err := items.HandedBack(tx)
	if err != nil {
		return nil, nil, err
	}
	for _, it := range slices.Concat(open, back) {
		if inScope(it.Project) {
			ids = append(ids, it.ID)
		}
	}
	latest, err := eventlog.LatestOf(tx, ids, itemEvents, followmsg.EvAttached)
	if err != nil {
		return nil, nil, err
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { _, ok := latest[id]; return !ok })
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(latest[a].Seq, latest[b].Seq) })
	attached = map[string]bool{}
	for id, l := range latest {
		attached[id] = l.Flag
	}
	return ids, attached, nil
}

// action 给出建议动作：建议流用 accept / dismiss，待决用 decide（档位没放开时内核拒绝，Agent 把链接交给本人）。
func action(it domain.Item) string {
	switch {
	case it.Phase == domain.PhaseProposed:
		return "apa accept " + it.ID + " | apa dismiss " + it.ID
	case it.Phase == domain.PhaseNeedsInput:
		return "apa decide " + it.ID
	case it.Phase == domain.PhaseReview: // 验收：通过转完成，不通过退回进行中并写意见
		return "apa item transition " + it.ID + domain.T(" --to done|open --reason <依据或意见>", " --to done|open --reason <basis or notes>")
	}
	return "apa item show " + it.ID
}

// ---- 注入格式 ----

// runningNotice 是事项行下的在途标记；在途时不重复处理的规矩在常驻说明里。外壳与真理源声明在 injection 包的 envelope 模板（§14.10）。
var runningNotice = domain.Pair{"在途运行：该事项有排队或运行中的运行。", "Running: this item has a queued or running run."}

// oneLine 把用户写的文本压成一行并换掉外壳结束语：换行、控制字符与结束语会让资料伪装成信封结构。
func oneLine(s string) string {
	return inject.Defuse(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " "))
}

// Inject 渲染注入文本；没有任何要说的（增量为空、指令未过期）返回空串，不注入。
// 整份至多 InjectBudget 字：先放项目上下文、材料、投递、未挂的派活与跟进消息（投递与消息读取时已记送达，不截），
// 余下的字数按概览分组与增量事项行截断，截掉的写明另有几条与查询命令；说明行与事项行一起计入上限。
func (r Result) Inject() string {
	if len(r.Items) == 0 && len(r.Overview) == 0 && len(r.Unattached) == 0 && len(r.InFlight) == 0 && len(r.Materials) == 0 && len(r.Deliveries) == 0 &&
		len(r.Messages) == 0 && r.Project == nil && !r.Instruction.Stale && (r.Pending == nil || len(r.Pending.Rows) == 0 && len(r.Pending.Gone) == 0) {
		return ""
	}
	var head, tail strings.Builder
	line := func(b *strings.Builder, a ...string) {
		for _, x := range a {
			b.WriteString(x)
		}
		b.WriteByte('\n')
	}
	shell := inject.Wrap(domain.T("账本增量", "ledger delta"))
	line(&head, shell.Open)
	line(&head, shell.Truth)
	if r.Instruction.Stale {
		line(&head, domain.T("常驻指令已过期，请更新 `apa` 插件的指令（当前版本 ", "The standing instructions are out of date; update the `apa` plugin's instructions (current version "), strconv.Itoa(r.Instruction.Current), domain.T("）。", ")."))
	}
	if p := r.Project; p != nil {
		line(&head, domain.T("项目：", "Project: "), oneLine(p.Name), domain.T("（", " ("), p.ID, domain.T("，", ", "), string(p.Status), domain.T("）", ")"))
		if p.Intro != "" {
			line(&head, domain.T("  简介：", "  Intro: "), oneLine(p.Intro))
		}
		for _, repo := range p.Repos {
			line(&head, domain.T("  repo：", "  repo: "), oneLine(repo.Remote))
			for _, c := range repo.Checkouts {
				line(&head, domain.T("    检出：", "    checkout: "), oneLine(c.Host), ":", oneLine(c.Path))
			}
		}
		switch {
		case p.AllowedExecutors == nil:
			line(&head, domain.T("  允许的执行者：不限", "  Allowed executors: any"))
		case len(p.AllowedExecutors) == 0:
			line(&head, domain.T("  允许的执行者：仅本人", "  Allowed executors: the user only"))
		default:
			line(&head, domain.T("  允许的执行者：", "  Allowed executors: "), oneLine(strings.Join(p.AllowedExecutors, ", ")))
		}
	}
	// 项目规范紧跟项目块；它另有自己的上限（agentsmd.GuideCap），与"等你处理"都不占事项行的字数。
	guide := ""
	if r.Project != nil {
		guide = GuideText(r.Project.Guideline)
	}
	pending := r.Pending.render()
	if len(r.Overview) > 0 {
		line(&head, domain.T("工作台概览（各组至多 ", "Workbench overview (at most "), strconv.Itoa(OverviewGroupRows), domain.T(" 条；找过去的事用 apa search <词>，看一个项目用 apa project show <id>）：", " per group; find past work with apa search <words>, see a project with apa project show <id>):"))
	}
	for _, m := range r.Materials {
		line(&tail, domain.T("- 材料 ", "- material "), m.ID, " | ", oneLine(m.Title), " | ", m.Kind, domain.T(" | 变更：", " | change: "), oneLine(m.Summary))
		if m.Path != "" {
			line(&tail, domain.T("  位置：", "  path: "), oneLine(m.Path))
		}
	}
	if len(r.Materials) > 0 {
		line(&tail, domain.T("  材料正文用 `apa material show <id>` 读取。", "  Read material bodies with `apa material show <id>`."))
	}
	for _, d := range r.Deliveries {
		line(&tail, domain.T("- 提醒 ", "- reminder "), d.ID, " | ", d.Class, " | ", oneLine(d.Title))
		// 摘要保留换行（分节的结论压成一行读不了）：逐行压平、缩进，并换掉能提前结束信封的结束语。
		var sum []string
		for _, l := range strings.Split(d.Summary, "\n") {
			if l = oneLine(inject.Defuse(l)); l != "" {
				sum = append(sum, l)
			}
		}
		if len(sum) == 1 {
			line(&tail, domain.T("  摘要：", "  summary: "), sum[0])
		} else if len(sum) > 1 {
			line(&tail, domain.T("  摘要：", "  summary:"))
			for _, l := range sum {
				line(&tail, "    ", l)
			}
		}
		for _, o := range d.Options {
			line(&tail, domain.T("  选项：", "  option: "), oneLine(o))
		}
		if d.Action != "" {
			line(&tail, domain.T("  建议：", "  suggested: "), d.Action)
		}
		if delivery.AgentReadable(domain.Delivery{ID: d.ID, Class: domain.DeliveryClass(d.Class)}) { // 规则在常驻说明里，这里只给机制
			line(&tail, domain.T("  本人已明确处理过的：apa reminder read ", "  Already handled by the user: apa reminder read "), d.ID, domain.T(" --reason <依据>", " --reason <basis>"))
		}
	}
	for _, u := range r.Unattached {
		who := oneLine(u.Executor)
		if u.Session != "" {
			who += domain.T("，会话 ", ", session ") + oneLine(u.Session)
		}
		parent := domain.T("<事项>", "<item>")
		if u.About != "" {
			parent = u.About
		}
		line(&tail, domain.T("- 未挂事项的派活 ", "- dispatch without an item "), u.ID, " | ", who, domain.T(" | 挂上：apa dispatch attach ", " | attach: apa dispatch attach "), u.ID, " --parent ", parent, domain.T(" | 不跟踪：apa dispatch untrack ", " | stop tracking: apa dispatch untrack "), u.ID)
	}
	for _, f := range r.InFlight {
		who := oneLine(f.Executor)
		if f.Session != "" {
			who += domain.T("，会话 ", ", session ") + oneLine(f.Session)
		}
		age := strconv.Itoa(f.Minutes) + domain.T(" 分钟", " min")
		if f.Minutes >= 120 {
			age = strconv.Itoa(f.Minutes/60) + domain.T(" 小时", " h")
		}
		line(&tail, domain.T("- 在途未回执的委派 ", "- delegation in flight, no report yet "), f.Item, " | ", who, domain.T(" | 派出 ", " | sent "), age, domain.T(" | 等待若随重启断了，重新等待它的结果；已不需要：apa dispatch untrack ", " ago | if the wait broke on a restart, wait for its result again; no longer needed: apa dispatch untrack "), f.ID)
	}
	line(&tail, shell.Close)
	for _, m := range r.Messages { // 消息带自己的信封；事项 id 由内核生成，不是外部内容
		line(&tail, domain.T("事项 ", "Follow-up messages for item "), m.Item, domain.T(" 的跟进消息：", ":"))
		tail.WriteString(m.Inject())
	}
	// 事项行能放几条：从全部往下减，直到连同“另有几条”的说明行整份不超过上限。
	// 头尾（项目、材料、投递、消息）不截；只有它们本身就超过上限时整份才会超出。
	total := len(r.Items)
	for _, g := range r.Overview {
		total += len(g.Items)
	}
	fixed := runes(head.String()) + runes(pending) + runes(tail.String())
	var body string
	for keep := total; keep >= 0; keep-- {
		if body = r.body(keep); fixed+runes(body) <= InjectBudget {
			break
		}
	}
	return head.String() + guide + pending + body + tail.String()
}

// body 是概览分组与增量事项行，至多放 keep 条事项，其余写明另有几条与查询命令。
func (r Result) body(keep int) string {
	var b strings.Builder
	b.WriteString(renderGroups(r.Overview, &keep))
	n := min(keep, len(r.Items))
	for _, e := range r.Items[:n] {
		b.WriteString(itemLines(e))
	}
	if n < len(r.Items) {
		b.WriteString(moreLine(len(r.Items)-n, "apa context --scope all"))
	}
	return b.String()
}

// lastDispatchLine 是注入里"上次怎么派的"一行：不带句柄，别的 harness 写的标仅供参考。
func lastDispatchLine(d LastDispatch, item string) string {
	who := d.Label
	if who == "" {
		who = d.Executor
	}
	parts := []string{domain.T("上次：", "last: ") + oneLine(who)}
	if d.Session != "" {
		parts = append(parts, domain.T("会话 ", "session ")+oneLine(d.Session))
	}
	switch {
	case d.State == delegation.DispatchLost:
		parts = append(parts, domain.T("会话已失效", "session lost"))
	case d.Resumable:
		parts = append(parts, domain.T("可续接", "resumable"))
	default:
		parts = append(parts, domain.T("不可续接", "not resumable"))
	}
	s := strings.Join(parts, " · ")
	if !d.Own {
		s += domain.T(" · 来自 ", " · from ") + oneLine(d.Harness) + domain.T("，仅供参考", ", for reference only")
	}
	return s + domain.T("（", " (") + "apa context --scope item --item " + item + domain.T("）", ")")
}

func isNotFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}

// guideWhy 是带正文时的原因：工作目录的 AGENTS.md 为什么不能替代它。
var guideWhy = map[string]domain.Pair{
	agentsmd.GuideStale:     {"工作目录的 AGENTS.md 是旧版，以这里为准；可在检出里执行 `apa agents sync` 更新", "the AGENTS.md in the working directory is outdated, go by this one; run `apa agents sync` in the checkout to update it"},
	agentsmd.GuideMissing:   {"检出里没有 AGENTS.md，以这里为准；可在检出里执行 `apa agents sync` 写出", "the checkout has no AGENTS.md, go by this one; run `apa agents sync` in the checkout to write it"},
	agentsmd.GuideDrift:     {"工作目录的 AGENTS.md 与规范不一致（被手改或还没导入），以这里为准；`apa agents check` 会登记漂移，由本人决定合回或覆盖", "the AGENTS.md in the working directory differs from the guideline (edited by hand or not imported yet), go by this one; `apa agents check` records the drift and the user decides whether to merge it back or overwrite it"},
	agentsmd.GuideElsewhere: {"当前目录不是本项目仓库的检出", "the current directory is not a checkout of this project's repository"},
	agentsmd.GuideNoRepo:    {"本项目没有登记仓库", "this project has no registered repository"},
	agentsmd.GuideRemote:    {"执行者不在 APA 主机上", "the executor is not on the APA host"},
}

// GuideText 渲染项目规范一节：指向、正文或查看入口。正文里能提前结束信封的结束语被换掉。g 为 nil 时为空串。
func GuideText(g *agentsmd.Guide) string {
	if g == nil {
		return ""
	}
	ids := strings.Trim(g.Global+" "+g.Material, " ")
	rev := "rev=" + oneLine(g.Rev)
	switch g.Mode {
	case agentsmd.ModePointer:
		return domain.T("  项目规范：已在工作目录的 AGENTS.md（"+rev+"），宿主已加载，不再重复。\n", "  Project guideline: already in the working directory's AGENTS.md ("+rev+"), loaded by the host, not repeated.\n")
	case agentsmd.ModeLink:
		cmds := "`apa material show " + strings.ReplaceAll(ids, " ", domain.T("` 与 `apa material show ", "` and `apa material show ")) + "`"
		return domain.T("  项目规范（"+rev+"）："+guideWhy[g.State].String()+"。正文 "+strconv.Itoa(g.Bytes/1024)+"KB，超过 "+
			strconv.Itoa(agentsmd.GuideCap/1024)+"KB 不随附，用 "+cmds+" 读取。\n",
			"  Project guideline ("+rev+"): "+guideWhy[g.State].String()+". The body is "+strconv.Itoa(g.Bytes/1024)+"KB, over "+
				strconv.Itoa(agentsmd.GuideCap/1024)+"KB, not attached; read it with "+cmds+".\n")
	}
	body := inject.Defuse(strings.TrimRight(g.Content, "\n"))
	return domain.T("  项目规范（"+rev+"）："+guideWhy[g.State].String()+"。正文如下：\n----- 项目规范 -----\n", "  Project guideline ("+rev+"): "+guideWhy[g.State].String()+". Body:\n----- project guideline -----\n") +
		body + domain.T("\n----- 项目规范结束 -----\n", "\n----- end of project guideline -----\n")
}
