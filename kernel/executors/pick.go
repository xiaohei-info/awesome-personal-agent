package executors

// 选人与拉起（§13.6、§14.5、附录 A.2）："谁来干活"只有执行者一个概念。每个选人的位置存执行者 id；
// 执行者所属的声明（harness）决定怎么拉起、用哪张权限卡；执行者的 overrides 是默认值，handle 经 executor_args 成为执行者参数。
// 所有后台运行（委派即开工与 @、规则后台运行、任务型、来源批处理、续接）都经 Resolve 选出 Target、经 Target.Build 拼出命令，
// 不再各自拼 argv。旧的 Agent 卡（executors_agent）已取消（2026-11-28），只读保留给执行者统一切换（LegacyCards）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// LegacyCard 是已取消的 Agent 卡（executors_agent 的一行）：只读，供执行者统一切换与旧账本的权限卡换算读取。
type LegacyCard struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Harness string            `json:"harness"`
	Values  map[string]string `json:"values,omitempty"`
	Enabled bool              `json:"enabled"`
	Rev     int64             `json:"rev"`
}

// LegacyCards 读出全部旧 Agent 卡，按名字排序。
func LegacyCards(tx *store.Tx) ([]LegacyCard, error) {
	cards := []LegacyCard{}
	err := query(tx, func(rows *store.Rows) error {
		var c LegacyCard
		var options string
		if err := rows.Scan(&c.ID, &c.Harness, &c.Name, &options, &c.Enabled, &c.Rev); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(options), &c.Values); err != nil {
			return err
		}
		cards = append(cards, c)
		return nil
	}, `SELECT id,harness,name,options,enabled,rev FROM executors_agent ORDER BY name,id`)
	return cards, err
}

// 选择来源（写进运行快照的 selection_source，Web 按词表显示）。
const (
	SourceExplicit = "explicit" // 调用方直接给出（委派、@、规则动作里写明的 executor）
	SourceItem     = "item"     // 事项上指定的执行者
	SourceSchedule = "schedule" // 安排（实例参数 executor）
	SourceRule     = "rule"     // 规则固定用的执行者（rule_executor）
	SourceDefault  = "default"  // 分工：日常执行者
	SourceMain     = "main"     // 分工：主执行者
	SourcePipeline = "pipeline" // 来源处理线设置里选定的执行者
	SourceDaily    = "daily"    // the executor chosen for the daily review
	SourceResume   = "resume"   // 续接原运行的执行者
)

// 运行者（与 domain.Run.Runner 一致）。
const (
	RunnerTask        = "task"
	RunnerMainSession = "main_session"
	RunnerSourceBatch = "source_batch"
	RunnerDailyReview = "daily_review"
)

// Selection 是一次拉起可用的选择：Item 是事项上指定的执行者，Schedule 是安排参数里的执行者，Rule 是规则键。
type Selection struct {
	Item, Schedule, Rule, Runner string
}

// Pick 按 事项 > 安排 > 规则 > 分工 选出执行者 id（§13.6）；分工在主会话取主执行者，其余取日常执行者。没选为空。
// 来源批处理只认来源处理线的选择（Pipeline），预览与拉起同一取值。
func Pick(pol policy.Policy, sel Selection) (id, source string) {
	switch {
	case sel.Runner == RunnerSourceBatch:
		return Pipeline(pol)
	case sel.Runner == RunnerDailyReview:
		return Daily(pol)
	case sel.Item != "":
		return sel.Item, SourceItem
	case sel.Schedule != "":
		return sel.Schedule, SourceSchedule
	case pol.RuleExecutor[sel.Rule] != "" && sel.Rule != "":
		return pol.RuleExecutor[sel.Rule], SourceRule
	case sel.Runner == RunnerMainSession:
		return pol.MainExecutor, SourceMain
	}
	return pol.DefaultExecutor, SourceDefault
}

// Want 是要拉起谁：Executor 为空表示没选。CrossHost 为真表示这种运行能交给不在 APA 主机上的执行者：调用方有跨机模板，
// 把要做的事与资料随提示词带过去，按回报结构从输出取结果、由内核代写账本，不发任何钥匙（委派即开工、讨论 @、
// 定时任务的任务型运行、剧本环节回合，§13.6、§7.3）。Host 是 APA 主机名。
type Want struct {
	Executor, Source, Runner, Host string
	CrossHost                      bool
}

// Target 是选中的执行者及其声明；Reason 非空表示现在拉不起（给人看的原因，调用方按各自的口径交回、告警或拒绝）。
type Target struct {
	Entry  Entry
	Record Record
	Key    string // 所属声明，也是权限卡的键
	Access string // 权限卡上的工具档
	Remote bool
	// Disabled 表示所属声明已被本人停用：执行者仍在名录里，选人处置灰并注明（§14.12）。
	Disabled bool
	Source   string
	Runner   string
	Reason   string
}

// Name 是执行者给人看的名字。
func (t Target) Name() string {
	if t.Entry.Label != "" {
		return t.Entry.Label
	}
	return t.Entry.ID
}

// Program 是运行记录的 harness：隔离另写的声明记它所属的程序，其余就是声明本身。
func (t Target) Program() string {
	if t.Record.Declaration.Base != "" {
		return t.Record.Declaration.Base
	}
	return t.Key
}

// Remote 报告执行者是否不在 APA 主机 host 上：自报了主机且不是本机（短名也算本机）。这样的运行不发运行凭据（§13.6）。
func Remote(e Entry, host string) bool {
	return e.Host != "" && !strings.EqualFold(e.Host, host) && !strings.EqualFold(e.Host, strings.Split(host, ".")[0])
}

var sourceWord = map[string]domain.Pair{SourceItem: {"事项指定的", "the item's "}, SourceSchedule: {"安排指定的", "the schedule's "}, SourceRule: {"规则指定的", "the rule's "},
	SourceDefault: {"日常", "the default "}, SourceMain: {"主", "the main "}, SourcePipeline: {"来源处理的", "the source-processing "}, SourceResume: {"原运行的", "the original run's "}, SourceExplicit: {"", "the "}}

// Resolve 取出执行者 w.Executor 与它的生效声明，判定现在能不能拉起：在名录里、由已确认的无头运行声明登记、
// 不在本机时只用于能跨机的运行（Want.CrossHost）、声明提供权限卡上的那一档工具（§14.5）。以本人身份运行（main_session）不另要求声明：
// 声明的 main_session.args 有就追加。
func Resolve(tx *store.Tx, pol policy.Policy, w Want) (t Target, err error) {
	t.Source, t.Runner = w.Source, w.Runner
	who := sourceWord[w.Source].String() + domain.T("执行者", "executor")
	if w.Executor == "" {
		t.Reason = domain.T("还没选"+who, "no "+strings.TrimPrefix(who, "the ")+" chosen yet")
		return t, nil
	}
	e, ok, err := Get(tx, w.Executor)
	if err != nil {
		return t, err
	}
	if !ok {
		t.Reason = who + " " + w.Executor + domain.T(" 不在执行者名录里", " is not in the executor list")
		return t, nil
	}
	t.Entry, t.Key, t.Remote = e, e.Harness, Remote(e, w.Host)
	if e.Harness != "" {
		var found bool
		if t.Record, found, err = record(tx, e.Harness, 0, StateActive); err != nil {
			return t, err
		}
		if !found {
			t.Record = Record{}
			if _, t.Disabled, err = record(tx, e.Harness, 0, StateDisabled); err != nil {
				return t, err
			}
		}
	}
	t.Access = pol.Card(t.Key).Tool
	switch d := t.Record.Declaration; {
	case t.Disabled:
		t.Reason = who + " " + t.Name() + domain.T(" 所属的声明已停用，要用它先在设置 › Agent 里重新启用并确认", "'s declaration is disabled; to use it, enable and confirm it again in Settings › Agents")
	case e.Harness == "" || d.Headless == nil:
		t.Reason = who + " " + t.Name() + domain.T(" 没有已确认的无头运行声明，APA 不知道怎么拉起它", " has no confirmed headless declaration, so APA does not know how to launch it")
	case t.Remote && !w.CrossHost:
		t.Reason = who + " " + t.Name() + domain.T(" 不在 APA 主机上（"+e.Host+"），读不到账本，只能经委派、定时任务或剧本环节回合派活", " is not on the APA host ("+e.Host+"), cannot read the ledger, and can only take work by delegation, a schedule's task run or a playbook step turn")
	default:
		t.Reason = t.AccessReason(t.Access)
	}
	return t, nil
}

// AccessReason 判定声明是否提供 request 这一档、权限卡是否放到这一档；都满足为空。
func (t Target) AccessReason(request string) string {
	if t.Reason != "" {
		return t.Reason
	}
	if _, ok := t.Record.Declaration.Headless.Access[request]; !ok {
		return domain.T("无头运行声明未提供权限档位：", "the headless declaration does not offer this tool level: ") + request
	}
	if accessRank[request] == 0 || accessRank[request] > accessRank[t.Access] {
		return fmt.Sprintf(domain.T("权限卡上的工具档位已调低：这次运行要 %s，%s 现在是 %s", "the tool level on the card was lowered: this run needs %s, %s is now %s"), request, t.Name(), t.Access)
	}
	return ""
}

// Spec 是一次拉起的运行参数：Once 是单次覆盖（只能取声明列出的值）；Resume 非空时按声明的 resume 接着这个会话。
// ReportSchema / TurnInput 为真表示调用方在运行目录写了对应文件，{report_schema} / {turn_input} 才展开为它的路径，否则为空。
// PromptFile is true when the caller wrote the start prompt to PromptFileName in the run directory (flow turns):
// {prompt_file} then expands to its path, so a long prompt need not travel in argv; otherwise it expands to empty.
// A headless.command that names {prompt_file} and also has a whole {prompt} element gets the prompt once: by file for a
// run that has one (the {prompt} element is left out), inline for any other run ({prompt_file} empty).
// Item, Repo, Checkout and Base fill {item_id}, {repo}, {checkout} and {base_branch} in both headless.command and
// remote_args (§11.5, §13.6); each expands to empty when absent. Base is the branch the directory starts from; empty
// means the repository's default branch.
type Spec struct {
	RunID, RunDir, Prompt, Resume string
	Item, Repo, Checkout, Base    string
	Once                          map[string]string
	ReportSchema, TurnInput       bool
	PromptFile                    bool
}

// Built 是拼好的命令与运行记录要写的字段。
type Built struct {
	Command, Cancel, Await []string
	Steer                  []string           // 递话命令（声明的 headless.steer），{text} 未替换；没声明为空
	Inspect                *domain.RunInspect // 回读实际模型与思考档的命令（声明的 headless.inspect）；没声明为 nil
	Exits                  domain.RunExits    // 声明的 exit_codes 里 unreachable、gone、not_started 三个语义（附录 A.2）
	SessionID              string
	Resumed                bool
	Effective              map[string]string
	Snapshot               domain.AgentSnapshot
}

// ReportSchemaFile 是内核写进运行目录的回报结构文件名（{report_schema}）。
const ReportSchemaFile = "report-schema.json"

// TurnInputFile is the structured turn input file written in the run directory ({turn_input}, §11.5).
const TurnInputFile = "turn-input.json"

// PromptFileName is the start prompt a flow turn's run directory holds ({prompt_file}).
const PromptFileName = "prompt.md"

// ReportOf finds the report structure in a run's stdout (§13.6): the whole output as one JSON object, or else the last
// line that is one, carrying a non-empty string outcome and summary. It returns that object for the caller to decode.
// Delegation fallbacks and cross-host task runs share it, so both read a report the same way.
func ReportOf(stdout []byte) (json.RawMessage, bool) { return ObjectOf(stdout, "outcome", "summary") }

// ObjectOf finds the JSON object a run returned on stdout: the whole output as one JSON object, or else the last line
// that is one, carrying a non-empty string under each of keys. Cross-host runs hand back through it (ReportOf for
// reports, the turn result of a cross-host flow turn with conclusion and summary, §7.3).
func ObjectOf(stdout []byte, keys ...string) (json.RawMessage, bool) {
	ok := func(b []byte) bool {
		var v map[string]any
		if json.Unmarshal(b, &v) != nil {
			return false
		}
		for _, k := range keys {
			if s, _ := v[k].(string); strings.TrimSpace(s) == "" {
				return false
			}
		}
		return true
	}
	out := bytes.TrimSpace(stdout)
	if ok(out) {
		return out, true
	}
	lines := bytes.Split(out, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := bytes.TrimSpace(lines[i]); ok(l) {
			return l, true
		}
	}
	return nil, false
}

// MaxSpooledReport is the most spooled stdout OutputObject reads back from the run directory to look for the object.
const MaxSpooledReport = 8 << 20

// OutputObject finds the object a finished cross-host run returned (ObjectOf with keys). When the kept tail of stdout has
// none and its head was spooled to the run directory under runsDir, the full text is read from there, up to
// MaxSpooledReport, so an object longer than the tail is not lost. failure says why there is none; empty when found.
func OutputObject(res proc.Result, runsDir string, keys ...string) (raw json.RawMessage, failure string) {
	id := res.Run.ID
	raw, ok := ObjectOf(res.Stdout, keys...)
	if !ok && res.StdoutDropped > 0 && len(res.StdoutFiles) > 0 {
		if res.StdoutTotal > MaxSpooledReport {
			return nil, fmt.Sprintf(domain.T("跨机运行的输出共 %d 字节，末段里没有回报结构，超过 %dMiB 不再从落盘的全文里找（输出在运行目录 %s）",
				"the cross-host run wrote %d bytes of output with no report structure in its tail, and over %dMiB the full text is not searched (output in run directory %s)"),
				res.StdoutTotal, MaxSpooledReport>>20, id+"/output.txt")
		}
		var full []byte
		for _, f := range res.StdoutFiles {
			b, err := os.ReadFile(filepath.Join(runsDir, id, f))
			if err != nil {
				return nil, domain.T("跨机运行的输出全文读不出来：", "the full output of the cross-host run cannot be read: ") + err.Error()
			}
			full = append(full, b...)
		}
		raw, ok = ObjectOf(full, keys...)
	}
	if !ok {
		want := strings.Join(keys, domain.T(" 与 ", " and "))
		return nil, domain.T("跨机运行没有按回报结构返回结果（输出里没有含 "+want+" 的 JSON 对象，输出在运行目录 "+id+"/output.txt）",
			"the cross-host run returned no report structure (no JSON object with "+want+" in its output; output in run directory "+id+"/output.txt)")
	}
	return raw, ""
}

// CloneRepo returns repo when a remote run's working directory is made from its default branch: the declaration passes
// {repo} on to the executor and no fixed checkout takes precedence. Otherwise empty.
func (t Target) CloneRepo(repo, checkout string) string {
	h := t.Record.Declaration.Headless
	hasRepo := func(a string) bool { return strings.Contains(a, "{repo}") }
	if checkout == "" && h != nil && (slices.ContainsFunc(h.RemoteArgs, hasRepo) || slices.ContainsFunc(h.Command, hasRepo)) {
		return repo
	}
	return ""
}

// Build 是所有后台运行唯一的拼装（附录 A.2）：命令模板（展开占位符，执行者参数与覆盖放在 {executor_args} 处，没有就追加）
// → 人格（本人没开"带人格和记忆"时 no_persona）→ 思考档（设置的"后台 Agent 运行"；执行者有生效的思考档覆盖时不再追加）
// → output → 主会话参数 → 工具档 → 跨机参数 → 续接或指定会话；另给出取消、续等命令与运行快照。调用方先确认 Reason 为空。
func (t Target) Build(pol policy.Policy, s Spec) (Built, error) {
	d := t.Record.Declaration
	hl := *d.Headless
	// 账本里登记较早的声明可能还带着本内核已不认识的占位符：不拼出带字面占位符的命令，拒绝拉起，提示重新提交声明。
	for _, a := range hl.Command {
		if err := checkPlaceholders("headless.command", a, placeholders); err != nil {
			return Built{}, domain.NewError(domain.CodeInvalidRequest, "the declaration of "+t.Record.Harness+" uses a placeholder this APA no longer supports",
				"let the Agent plugin submit its declaration again and confirm it in Web")
		}
	}
	l, err := d.LaunchFor(t.Entry, s.Once)
	if err != nil {
		return Built{}, err
	}
	resumed := s.Resume != "" && len(hl.Resume) > 0
	schema, turnInput, promptFile := "", "", ""
	if s.ReportSchema && s.RunDir != "" {
		schema = filepath.Join(s.RunDir, ReportSchemaFile)
	}
	if s.TurnInput && s.RunDir != "" {
		turnInput = filepath.Join(s.RunDir, TurnInputFile)
	}
	if s.PromptFile && s.RunDir != "" {
		promptFile = filepath.Join(s.RunDir, PromptFileName)
	}
	vals := map[string]string{"{prompt}": s.Prompt, "{prompt_file}": promptFile, "{run_dir}": s.RunDir, "{run_id}": s.RunID,
		"{report_schema}": schema, "{turn_input}": turnInput,
		"{item_id}": s.Item, "{repo}": s.Repo, "{checkout}": s.Checkout, "{base_branch}": s.Base}
	cmd := hl.Command
	if promptFile != "" && slices.ContainsFunc(cmd, func(a string) bool { return strings.Contains(a, "{prompt_file}") }) {
		cmd = slices.DeleteFunc(slices.Clone(cmd), func(a string) bool { return a == "{prompt}" }) // the prompt travels by file only
	}
	argv := Expand(cmd, vals, l.Args)
	if !pol.BackgroundPersona {
		argv = append(argv, hl.NoPersona...)
	}
	if bg := pol.Thinking.Effective().Background; bg != policy.ThinkingOff && l.Thinking == "" && len(hl.Effort) > 0 {
		for _, a := range hl.Effort {
			argv = append(argv, strings.ReplaceAll(a, "{effort}", bg))
		}
		l.Thinking, l.ThinkingFrom = bg, FromSettings
	}
	argv = append(argv, hl.Output...)
	if t.Runner == RunnerMainSession && d.MainSession != nil {
		argv = append(argv, d.MainSession.Args...)
	}
	argv = append(argv, hl.Access[t.Access]...)
	if t.Remote {
		remote := map[string]string{"{report_schema}": schema, "{turn_input}": turnInput, "{prompt_file}": promptFile, "{item_id}": s.Item, "{repo}": s.Repo,
			"{checkout}": s.Checkout, "{base_branch}": s.Base}
		argv = append(argv, Expand(hl.RemoteArgs, remote, nil)...)
	}
	b := Built{Effective: l.Effective}
	switch {
	case resumed:
		b.SessionID, b.Resumed = s.Resume, true
		argv = append(argv, replaceAll(hl.Resume, "{session_id}", s.Resume)...)
	case len(hl.Session.Assign) > 0:
		b.SessionID = s.RunID
		argv = append(argv, replaceAll(hl.Session.Assign, "{session_id}", s.RunID)...)
	}
	b.Command = argv
	b.Cancel = hl.CancelArgv(d, t.Entry, s.RunID, b.SessionID)
	b.Await = hl.AwaitArgv(d, t.Entry, s.RunID, b.SessionID)
	b.Steer = hl.SteerArgv(d, t.Entry, s.RunID, b.SessionID)
	b.Inspect = hl.InspectSpec(d, t.Entry, s.RunID, b.SessionID)
	b.Exits = domain.RunExits{Unreachable: hl.ExitCodes[ExitUnreachable], Gone: hl.ExitCodes[ExitGone], NotStarted: hl.ExitCodes[ExitNotStarted]}
	if l.ModelFrom == "" {
		l.ModelFrom = FromOwn
	}
	if l.ThinkingFrom == "" {
		l.ThinkingFrom = FromOwn
	}
	b.Snapshot = domain.AgentSnapshot{AgentID: t.Key, AgentName: t.Name(), Executor: t.Entry.ID, DeclarationRev: t.Record.Rev,
		SelectionSource: t.Source, PermissionCap: t.Access, ConfiguredModel: l.Model, ConfiguredThinking: l.Thinking,
		ModelFrom: l.ModelFrom, ThinkingFrom: l.ThinkingFrom, Remote: t.Remote, Report: hl.Report}
	return b, nil
}

func replaceAll(in []string, old, v string) []string {
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = strings.ReplaceAll(a, old, v)
	}
	return out
}

// CheckRun 在入队与出队（要执行拉起命令）时按运行快照复核（§14.5）：所属声明仍是拉起时那一版且没停用，执行者仍在名录里，
// 权限卡仍放到这次的工具档。快照里没有执行者的旧运行（执行者统一切换前入队）按声明复核。
func CheckRun(tx *store.Tx, run domain.Run) error { return checkRun(tx, run, false) }

// CheckStarted 复核已经拉起的运行（续等、重启后对账）：只看授权——执行者仍在名录里、权限卡仍放到这次的工具档；
// 不比声明版本、不看停用。续等、取消与递话用入队时冻结在运行规格里的命令，换声明或停用只拦新的拉起（§13.6、§14.12）。
func CheckStarted(tx *store.Tx, run domain.Run) error { return checkRun(tx, run, true) }

var accessRank = map[string]int{"read": 1, "edit": 2, "full": 3}

func checkRun(tx *store.Tx, run domain.Run, started bool) error {
	snap := run.AgentSnapshot
	if snap == nil {
		return nil
	}
	_, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	key := policy.AgentKey(snap.AgentID)
	t := Target{Key: key, Access: pol.Card(key).Tool, Entry: Entry{Executor: Executor{ID: snap.Executor, Label: snap.AgentName}}}
	if snap.Executor != "" {
		if e, ok, err := Get(tx, snap.Executor); err != nil {
			return err
		} else if !ok || e.Harness != key {
			return conflict(domain.T("执行者 %s 已不在名录里或换了声明，请重新运行", "executor %s is no longer listed or changed its declaration; run again"), snap.Executor)
		}
	}
	if started {
		if r := accessRank[run.Access]; r == 0 || r > accessRank[t.Access] {
			return conflict(domain.T("权限卡上的工具档位已调低：这次运行要 %s，%s 现在是 %s", "the tool level on the card was lowered: this run needs %s, %s is now %s"), run.Access, t.Name(), t.Access)
		}
		return nil
	}
	rec, ok, err := record(tx, key, 0, StateActive)
	if err != nil {
		return err
	}
	if !ok {
		if _, off, err := record(tx, key, 0, StateDisabled); err != nil {
			return err
		} else if off {
			return conflict(domain.T("%s 所属的声明已停用", "the declaration of %s is disabled"), t.Name())
		}
	}
	if !ok || rec.Declaration.Headless == nil {
		return conflict(domain.T("%s 没有已确认的无头运行声明", "%s has no confirmed headless declaration"), t.Name())
	}
	t.Record = rec
	if reason := t.AccessReason(run.Access); reason != "" {
		return conflict("%s", reason)
	}
	if rec.Rev != snap.DeclarationRev {
		return conflict(domain.T("%s 的声明已换版，请重跑", "the declaration of %s has a new revision; rerun"), t.Name())
	}
	return nil
}

// 主会话不能唤醒的原因（MainWake 的 reason）：稳定类别码，Web 按词表说明。
const (
	MainNotSet      = "main_not_set"     // 没选主执行者
	MainUnavailable = "main_unavailable" // 选了，但不在名录、没有已确认的声明或不支持主会话
	MainCannotWake  = "main_cannot_wake" // 主执行者的声明不支持唤醒（网关插件没启用等）
)

// MainWake 找主执行者的主会话（§13.6）：能唤醒时返回唤醒路由用的 Agent（与唤醒运行同一口径：隔离另写的声明为声明键，
// 其余为空），否则 reason 给出原因。只读。
func MainWake(tx *store.Tx, pol policy.Policy) (agent, reason string, err error) {
	if pol.MainExecutor == "" {
		return "", MainNotSet, nil
	}
	// 唤醒不在本机起进程，不看工具档与执行者在哪台机器：只看执行者在、声明已确认且声明支持主会话。
	e, ok, err := Get(tx, pol.MainExecutor)
	if err != nil || !ok {
		return "", MainUnavailable, err
	}
	rec, ok, err := record(tx, e.Harness, 0, StateActive)
	switch d := rec.Declaration; {
	case err != nil:
		return "", "", err
	case !ok || d.Headless == nil:
		return "", MainUnavailable, nil
	case !d.MainSession.CanWake():
		return "", MainCannotWake, nil
	case d.Base == "":
		return "", "", nil
	}
	return e.Harness, "", nil
}

// MainAgent 是主执行者所属的声明（委派结果"发起方是不是主 Agent"按它比，§13.6）；没选或不在名录为空。
func MainAgent(tx *store.Tx, pol policy.Policy) (string, error) {
	if pol.MainExecutor == "" {
		return "", nil
	}
	e, _, err := Get(tx, pol.MainExecutor)
	return e.Harness, err
}

// AgentOf 是运行所属的 Agent：运行记录快照上执行者所属的声明（权限卡的键），与拉起时的工具档位、挂靠消息判定取的是
// 同一个快照（§14.3）。执行者统一切换前的兼容卡 legacy:<程序> 按 <程序> 认，没有快照的旧运行为空。
func AgentOf(r domain.Run) string {
	if r.AgentSnapshot == nil {
		return ""
	}
	return policy.AgentKey(r.AgentID)
}

// LiveRuns 返回 agent 此刻正在跑的、由 APA 拉起的 Agent 运行（任务型、后台含唤醒、来源批处理），按入队顺序。
// 它是"后台口径"的唯一判据（§14.6、§14.9，决定 108）：这个 Agent 的钥匙在这段时间里发出的请求按后台运行判。
func LiveRuns(tx *store.Tx, agent string) ([]domain.Run, error) {
	if agent == "" {
		return nil, nil
	}
	recs, err := proc.Unfinished(tx)
	if err != nil {
		return nil, err
	}
	var out []domain.Run
	for _, rec := range recs {
		r := rec.Run
		switch r.Category {
		case domain.RunTask, domain.RunBackground, domain.RunSourceBatch:
		default:
			continue
		}
		if r.State == domain.RunRunning && AgentOf(r) == agent {
			out = append(out, r)
		}
	}
	return out, nil
}

// InFlight counts the queued and running Agent runs of each executor (by the executor on the run's snapshot): the load a
// playbook role's pool is balanced by (§7.3). Runs without an executor on their snapshot are not counted.
func InFlight(tx *store.Tx) (map[string]int, error) {
	recs, err := proc.Unfinished(tx)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, rec := range recs {
		if s := rec.Run.AgentSnapshot; s != nil && s.Executor != "" {
			out[s.Executor]++
		}
	}
	return out, nil
}

// MainSessionFallback 包住长期钥匙的认证，补上两件只有内核知道的事：
//   - 钥匙所属的 Agent 此刻有 APA 拉起的在途运行（LiveRuns）时，按后台口径判：Unattended 为真，RunDepth 取这些运行里
//     最大的链路深度；这时不补主会话（§14.6、决定 108）；
//   - 否则请求没带会话、且钥匙所属的 Agent 就是主 Agent 时，会话取设置里的主会话 ID（§13.6）；带了会话的、别的 Agent 的、
//     没填设置的都原样。
type MainSessionFallback struct{ command.Identity }

// Authenticate 实现 command.Identity。
func (f MainSessionFallback) Authenticate(tx *store.Tx) (command.Caller, error) {
	c, err := f.Identity.Authenticate(tx)
	if err != nil || c.Agent() == "" {
		return c, err
	}
	live, err := LiveRuns(tx, policy.AgentKey(c.Agent()))
	if err != nil {
		return c, err
	}
	if len(live) > 0 {
		c.Unattended = true
		c.Runs = live
		for _, r := range live {
			c.RunDepth = max(c.RunDepth, r.ChainDepth)
		}
		return c, nil
	}
	if c.Actor.Session != "" {
		return c, nil
	}
	_, pol, err := policy.Current(tx)
	if err != nil || pol.MainSessionID == "" {
		return c, err
	}
	main, err := MainAgent(tx, pol)
	if err == nil && main != "" && policy.AgentKey(c.Agent()) == main {
		c.Actor.Session, c.Actor.SessionAssumed = pol.MainSessionID, true
	}
	return c, err
}

// Pipeline 是跑来源批处理的执行者：来源处理线设置里选定的，没选时取日常执行者，不取主执行者（§9.3）。
func Pipeline(pol policy.Policy) (id, source string) {
	if pol.SourcePipeline.Executor != "" {
		return pol.SourcePipeline.Executor, SourcePipeline
	}
	return pol.DefaultExecutor, SourceDefault
}

// Daily is the executor of the daily review: the one chosen in its settings, otherwise the daily executor (§9.3).
func Daily(pol policy.Policy) (id, source string) {
	if pol.DailyReview.Executor != "" {
		return pol.DailyReview.Executor, SourceDaily
	}
	return pol.DefaultExecutor, SourceDefault
}

// ForDeclaration 是执行者统一切换前入队的运行（快照里只有 Agent 卡 id）对应的执行者（§16.5）：切换时由它换来的那个
// （legacy_agent），否则声明下只有一个执行者时取它，再否则取 id 与声明同名的那个；都没有为空。
func ForDeclaration(tx *store.Tx, agentID string) (string, error) {
	var id string
	if err := query(tx, func(r *store.Rows) error { return r.Scan(&id) },
		"SELECT id FROM executors_entry WHERE legacy_agent = ? AND legacy_agent <> '' ORDER BY id LIMIT 1", agentID); err != nil || id != "" {
		return id, err
	}
	key := policy.AgentKey(agentID)
	es, err := List(tx)
	if err != nil {
		return "", err
	}
	var under []string
	for _, e := range es {
		if e.Harness == key {
			under = append(under, e.ID)
		}
	}
	if len(under) == 1 {
		return under[0], nil
	}
	for _, id := range under {
		if id == key {
			return id, nil
		}
	}
	return "", nil
}
