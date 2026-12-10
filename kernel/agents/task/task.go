// Package task 是专属 agent 的任务型（设计 §8.1、§8.3、§8.4、§8.7）：
// 内核先建目标事项，再把固定提示词模板和资料文件放进运行目录，按已确认的无头运行声明经外呼调用器拉起一次性会话。
// 回执优先经 CLI（所属 Agent 自己的钥匙）：运行窗口里目标事项被转出 open，或模板声明的结果被写全（spec 字段或材料修订，
// 附录 C.7），不看是谁写的；
// CLI 回执缺失时兜底解析一次 stdout 末段的结构化摘要；两者都缺视为失败，原因写明这次运行实际做了什么。
// 失败、超时、声明不可用、含未进转发白名单的挂靠消息，都让事项进 needs_input 交本人，不重试（§8.3、§8.7）。
//
// 外部正文只进资料文件，不进提示词（§14.10）；运行参数（harness、权限档位、工作目录）只来自调用方（规则与 Web 设置）和能力包模板。
// 本包不起子进程也不发网络请求（经 kernel/outcall/proc 入队），不直写其他模块的数据：
// 事项的创建与阶段转移走命令模型，只写自己的会话记录表，并向 Event 日志追加 actor=agent 的调用记录。
package task

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/goal"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/summaries"
)

// ErrBadTemplate 表示提示词模板不存在或不是任务型。
var ErrBadTemplate = errors.New("task: bad prompt template")

// Module 是本模块在存储层登记的迁移：每次运行取得的会话 id（续接用，§13.6），真理源仍是账本。
var Module = store.Module{Name: "agenttask", Migrations: []store.Migration{{
	Version: 1, Name: "create-session",
	SQL: `CREATE TABLE agenttask_session (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL UNIQUE,
	item_id TEXT NOT NULL,
	session_id TEXT NOT NULL,
	via TEXT NOT NULL
);`,
}, {
	Version: 2, Name: "create-result",
	SQL: `CREATE TABLE agenttask_result (
	run_id TEXT PRIMARY KEY,
	decl TEXT NOT NULL
);`,
}}}

// PackSource 取已加载的能力包（packs.Loader 满足它）。
type PackSource interface {
	Get(name string) (*packs.Pack, bool)
}

// Queue 是外呼调用器的调度入口（*proc.Dispatcher 满足它）。
type Queue interface {
	Dispatch(ctx context.Context) error
}

// Options 配置 Service。Store、Exec、Packs、Queue、RunsDir 必须给出。
type Options struct {
	Store *store.Store
	Exec  *command.Executor
	Packs PackSource
	Queue Queue
	// RunsDir 是运行目录的父目录（$APA_HOME/runs），每次运行一个子目录。
	RunsDir string
	// WebBase 是本人打开 Web 的地址（与渠道链接同源）；简报资料据此给条目 web_url，空时不给链接。
	WebBase string
	// Host 是 APA 主机名，用来判断项目在本机有没有检出、执行者在不在本机；空时取 os.Hostname()，取不到按没有本机检出拒绝。
	Host string
	Now  func() time.Time
	// OwnerIDs lists the owner's accounts and names declared on a source (§9.3); may be nil.
	OwnerIDs policy.SourceOwnerIDs
	// OnError 接收 Settle 里无法交给调用方的错误（落账失败等）；可为空。
	OnError func(runID string, err error)
}

// Service 是任务型入口，可并发使用。
type Service struct{ o Options }

// New 返回 Service。
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Exec == nil || o.Packs == nil || o.Queue == nil || o.RunsDir == "" {
		return nil, errors.New("task: Store, Exec, Packs, Queue and RunsDir are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.Host == "" {
		o.Host, _ = os.Hostname()
	}
	return &Service{o}, nil
}

// system 是内核替任务型建事项、转 needs_input 时的内部身份。目标事项的执行者记为它，使这些写入属于"改自己的事项"。
const systemPrincipal = "kernel:agents-task"

var system = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: systemPrincipal, Via: domain.ViaClock}, Level: authz.LevelWorker}

// Material 是一份外部资料（来源事件正文等）。只写进资料文件。
type Material struct {
	Name string
	Body string
}

// Task 是一次任务型调用。
type Task struct {
	Selection executors.Selection
	Pack      string // 能力包名
	Template  string // 提示词模板名，必须是 agent: task
	Title     string // 目标事项标题（内核或规则给出，不是外部正文）
	Project   string // 目标事项所属项目，可空
	Parent    string // 目标事项的父事项，可空
	From      string // 链路深度继承自哪个对象，可空表示新链路
	// Depth 是规则拉起的运行深度（触发事件深度加一，chain.Next）；0 表示不是规则拉起，运行沿用目标事项当前深度。
	Depth int
	// Target 是已建好的目标事项（执行者须已是内核身份，见 CallAgent）；为空时由 Launch 新建。
	// 给出时 Title、Project、Parent 不再使用；这个事项有过运行就不再拉起（同一触发只拉起一次）。
	Target string
	// Instruction 是实例里本人写的任务说明；非空时写成运行目录里的 instruction.txt，经 {instruction_path} 交给运行者。
	// 它是本人的要求，不是外部资料，不进提示词正文。
	Instruction string
	Materials   []Material
	// Files 是写进运行目录的只读来源原文文件（简报的 digest 与 proposals 引用的来源事件，§7.3）。
	Files []RawFile
	// Digest 是本次简报选取的"知会"来源事件：运行成功（事项转 done）后才记为已汇入，失败或没写全时下一份仍会取到（§7.3）。
	Digest []string
	// Window 是简报的取材窗口：运行结束时由内核并回事项的 spec.since/until，Agent 整体替换 spec 也不会丢（§7.3）。
	Window *window
	// AlsoMaterial means the instance also asks for the result as a material (a routine with output item_and_material);
	// a cross-host run cannot hand that back and is not started (remoteRefusal).
	AlsoMaterial bool
	// Cwd optionally overrides pr.Meta.Cwd ("project_checkout" or "run_dir").
	Cwd string
	// PreferCheckout uses project_checkout automatically when the goal's project has a usable checkout, falling back
	// to run_dir when it has none (drive mode default).
	PreferCheckout bool
	// ResumeSession optionally asks Launch to resume the previous drive round's session when the resolved executor
	// matches and declares headless.resume; otherwise Launch silently starts a fresh session with rich context.
	ResumeSession *ResumeCandidate
	// FallbackFresh allows one fresh-session re-launch on a Target item whose previous resumed launch failed due to a
	// missing or broken session, checking proc.InFlight instead of proc.HasRun.
	FallbackFresh bool
	Actor         domain.Actor // 触发入口（Via 必填），类型记为 agent
}

// ResumeCandidate identifies a previous drive round's harness session eligible for cross-round reuse.
type ResumeCandidate struct {
	SessionID string `json:"session_id"`
	Harness   string `json:"harness"`
	Executor  string `json:"executor,omitempty"`
}

// Outcome 是 Launch 的结果。Run 为空表示没有拉起，事项已进 needs_input，Reason 说明原因。
type Outcome struct {
	Item   string
	Run    string
	Reason string
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the task request")
}

func newRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}

// Launch 先建目标事项，再拉起运行（§8.4）。声明不可用（未确认、没有对应档位）或含未进白名单的挂靠消息时
// 不拉起，事项转 needs_input，返回 Outcome.Reason（§8.3、§8.7）；这不是错误。
func (s *Service) Launch(ctx context.Context, t Task) (Outcome, error) {
	pk, ok := s.o.Packs.Get(t.Pack)
	if !ok {
		return Outcome{}, fmt.Errorf("%w: pack %q not loaded", ErrBadTemplate, t.Pack)
	}
	pr, ok := pk.Prompts[t.Template]
	if !ok || pr.Meta.Agent != "task" {
		return Outcome{}, fmt.Errorf("%w: %s/%s is not a task template", ErrBadTemplate, t.Pack, t.Template)
	}
	if t.Target == "" && strings.TrimSpace(t.Title) == "" {
		return Outcome{}, invalid("title is required")
	}
	if strings.TrimSpace(t.Instruction) == "" { // 实例没写内容要求时用模板的默认要求，随发行更新（C.7）
		t.Instruction = pr.Meta.DefaultInstruction
	}
	var target executors.Target // 选出的执行者；工具档位取它所属声明权限卡上的值（§14.5）
	var ran bool
	var targetKind domain.Kind
	var pol policy.Policy
	var project *domain.Project
	err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		if _, pol, err = policy.Current(tx); err != nil {
			return err
		}
		t.Selection.Runner = executors.RunnerTask
		if t.Target != "" {
			it, err := items.Get(tx, t.Target)
			if err != nil {
				return err
			}
			targetKind = it.Kind
			if it.PreferredExecutor != "" {
				t.Selection.Item = it.PreferredExecutor
			}
			t.Title, t.Project = it.Title, it.Project
			if t.FallbackFresh {
				if ran, err = proc.InFlight(tx, t.Target); err != nil || ran {
					return err
				}
			} else {
				if ran, err = proc.HasRun(tx, t.Target); err != nil || ran {
					return err
				}
			}
		}
		if t.Project != "" {
			p, err := projects.Get(tx, t.Project)
			if err != nil {
				return err
			}
			project = &p
		}
		id, source := executors.Pick(pol, t.Selection)
		target, err = executors.Resolve(tx, pol, executors.Want{Executor: id, Source: source, Runner: executors.RunnerTask, Host: s.o.Host, CrossHost: true})
		return err
	})
	if err != nil || ran {
		return Outcome{Item: t.Target}, err
	}

	out := Outcome{Item: t.Target}
	access := target.Access
	cwd := cmp.Or(t.Cwd, pr.Meta.Cwd)
	if cwd == "" && t.PreferCheckout {
		if (!target.Remote && project != nil && project.LocalCheckout(s.o.Host) != nil) || (target.Remote && project != nil && len(project.Repos) > 0) {
			cwd = "project_checkout"
		}
	}
	workDir, noCheckout := projects.WorkDir(cwd, project, s.o.Host)
	if target.Remote { // 执行者在自己的机器上干活：本机有没有检出与它无关，运行目录只是 APA 备料与收输出的地方
		workDir, noCheckout = "", ""
	}
	switch {
	case packs.UsesPlaceholder(pr.Body, "instruction_path") && t.Instruction == "":
		out.Reason = domain.T("实例没有任务说明（instruction），模板要求经 instruction_path 交给运行者", "the instance has no instruction, and the template needs one passed to the runner via instruction_path")
	case target.Reason != "":
		out.Reason = target.Reason
	// A cross-host run carries the project guideline and material to another machine, and a local one writes in the
	// project: both go only to an executor the project allows (§6.14 item 5). A task run's executor is never the owner.
	case project != nil && !project.ExecutorAllowed(domain.ExecutorRef{ID: target.Entry.ID, Host: target.Entry.Host, Harness: target.Entry.Harness}, ""):
		out.Reason = domain.T("执行者 "+target.Entry.ID+" 不在项目允许的执行者名单内", "executor "+target.Entry.ID+" is not in the project's allowed executors")
	case target.Remote && s.remoteRefusal(pr, t, target.Name()) != "":
		out.Reason = s.remoteRefusal(pr, t, target.Name())
	case noCheckout != "":
		out.Reason = noCheckout
	}
	if out.Reason != "" {
		// 没拉起是故障不是问题：不挂问题，交回带类别码的错误，由调用方（规则引擎）记告警（§6.14 第 20 条）。
		// 复核在建目标事项之前，所以没拉起时不会另建一个空壳；对象是规则建的事项时由规则引擎收掉它。
		return out, &domain.NotStarted{Code: domain.NoticeTaskRefused, Detail: out.Reason, Item: t.Target}
	}
	itemID := t.Target
	if itemID == "" {
		if itemID, err = s.createTarget(ctx, t); err != nil {
			return Outcome{}, err
		}
		out.Item = itemID
	}

	runID, err := newRunID()
	if err != nil {
		return out, err
	}
	runDir := filepath.Join(s.o.RunsDir, runID)
	matPath := filepath.Join(runDir, "materials.json")
	instrPath := filepath.Join(runDir, instructionFile)
	mats, err := materialsJSON(itemID, t)
	if err != nil {
		return out, err
	}
	files := map[string][]byte{}
	var cut []string
	var repo, checkout string // the executor prepares its working directory itself; the repo only when the template works in the project
	if target.Remote && cwd == "project_checkout" {
		repo, checkout = projects.RemoteRepo(project, target.Entry.Host)
	}
	prompt := renderPrompt(pr.Body, itemID, runID, t.Project, matPath, instrPath)
	if target.Remote { // 跨机：读不了运行目录，说明与资料随提示词带过去，回报走结构化输出（remote.go）
		var guide []byte
		if prompt, guide, cut, err = s.remotePrompt(ctx, pr.Body, itemID, runID, t, runDir, target.CloneRepo(repo, checkout)); err != nil {
			return out, err
		}
		files[executors.ReportSchemaFile] = remoteSchemaFor(targetKind)
		if guide != nil {
			files[agentsmd.GuideFile] = guide
		}
	}
	if err := s.stage(runDir, matPath, prompt, mats, files, t); err != nil {
		return out, err
	}

	dir := runDir
	if workDir != "" {
		dir = workDir
	}
	bs := executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt, ReportSchema: target.Remote}
	if !t.FallbackFresh && t.ResumeSession != nil && t.ResumeSession.SessionID != "" &&
		target.Program() == t.ResumeSession.Harness &&
		(t.ResumeSession.Executor == "" || target.Entry.ID == t.ResumeSession.Executor) &&
		len(target.Record.Declaration.Headless.Resume) > 0 {
		bs.Resume = t.ResumeSession.SessionID
	}
	if target.Remote {
		bs.Item, bs.Repo, bs.Checkout = itemID, repo, checkout
	}
	built, err := target.Build(pol, bs)
	if err != nil {
		return out, err
	}
	run := domain.Run{AgentSnapshot: &built.Snapshot, Runner: "task", Launch: "headless", ID: runID, Category: domain.RunTask, Target: itemID, Harness: target.Program(), SessionID: built.SessionID,
		Access: access, TimeoutSec: int(pol.BackgroundRunTimeout() / time.Second)} // 任务型与 wake 同一来源：策略 background_run_timeout_sec（§13.6）
	decl := resultDecl{Fields: pr.Meta.ResultFields, Material: pr.Meta.ResultMaterial, Window: t.Window, Digest: t.Digest, Remote: target.Remote, Cut: cut, Resumed: built.Resumed}
	if built.Resumed { // preserve launch metadata so session_missing can fall back seamlessly to a fresh session
		selCopy := t.Selection
		decl.Pack, decl.Template, decl.Cwd, decl.PreferCheckout, decl.Instruction = t.Pack, t.Template, t.Cwd, t.PreferCheckout, t.Instruction
		decl.Selection = &selCopy
	}
	err = s.o.Store.Update(ctx, func(tx *store.Tx) error {
		it, err := items.Get(tx, itemID)
		if err != nil {
			return err
		}
		run.ChainDepth = it.ChainDepth
		if t.Depth > 0 {
			run.ChainDepth = t.Depth
		}
		if err := executors.CheckRun(tx, run); err != nil {
			return err
		}
		if _, err = proc.Enqueue(tx, proc.Request{Run: run, Spec: proc.Spec{Command: built.Command, Dir: dir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Steer: built.Steer, Inspect: built.Inspect, Exits: built.Exits}}, s.o.Now()); err != nil {
			return err
		}
		body, err := json.Marshal(run)
		if err != nil {
			return err
		}
		if _, err = eventlog.Append(tx, domain.Event{Type: domain.EvAgentQueued, Object: itemID, Actor: system.Actor, ChainDepth: run.ChainDepth, Payload: body, At: s.o.Now()}); err != nil {
			return err
		}
		return saveResultDecl(tx, runID, decl)
	})
	if err != nil {
		return out, err
	}
	out.Run = runID
	return out, s.o.Queue.Dispatch(ctx)
}

// expand 对每个元素做单遍占位符替换；被替换进去的值不会再被扫描。
func expand(in []string, pairs ...string) []string {
	r := strings.NewReplacer(pairs...)
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = r.Replace(a)
	}
	return out
}

// renderPrompt 只代入内核给出的 id 与资料文件路径（C.7 的固定占位符）。
func renderPrompt(body, item, run, project, materials, instruction string) string {
	pairs := []string{}
	for k, v := range map[string]string{"item_id": item, "run_id": run, "project_id": project, "materials_path": materials, "instruction_path": instruction} {
		pairs = append(pairs, "{"+k+"}", v, "{ "+k+" }", v)
	}
	return strings.NewReplacer(pairs...).Replace(body)
}

// createTarget 经命令模型建目标事项（open，执行者为内核身份）。
func (s *Service) createTarget(ctx context.Context, t Task) (string, error) {
	in, err := json.Marshal(map[string]any{"kind": domain.KindTask, "title": t.Title, "phase": domain.PhaseOpen,
		"project": t.Project, "assignee": systemPrincipal, "reason": "task agent target"})
	if err != nil {
		return "", err
	}
	req := command.Request{Identity: system, Command: "item.create", Input: in}
	if t.From != "" {
		req.Chain = command.Chain{Mode: command.ChainInherit, From: t.From}
	}
	res, err := s.o.Exec.Do(ctx, req)
	if err != nil {
		return "", err
	}
	var ref struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Value, &ref); err != nil || ref.ID == "" {
		return "", fmt.Errorf("task: item.create returned no id: %v", err)
	}
	return ref.ID, nil
}

// materialsFile 是运行目录里的资料文件：账本快照（目标事项）加外部资料。外部正文只在这里。
type materialsFile struct {
	Notice    string         `json:"notice"`
	Item      itemView       `json:"item"`
	Catalog   []catalogEntry `json:"catalog"` // 各段的目录，在正文之前（catalog.go）
	Materials []Material     `json:"materials"`
}

type itemView struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Project string `json:"project,omitempty"`
}

// outputFile 是写进运行目录 output.txt 的内容：stdout 没丢开头时就是全文；丢了开头时它是末段，
// 首行与末行各一行 JSON（type apa_output_truncated）写明共多少字节、这里是末尾多少字节、全文在哪几个分段文件，截断不静默。
func outputFile(res proc.Result) []byte {
	if res.StdoutDropped == 0 {
		return res.Stdout
	}
	where := domain.T("全文没有落盘", "the full text was not saved")
	if n := len(res.StdoutFiles); n > 0 {
		where = domain.T("全文见 ", "full text in ") + res.StdoutFiles[0]
		if n > 1 {
			where += domain.T(" 至 ", " to ") + res.StdoutFiles[n-1] + fmt.Sprintf(domain.T("（%d 段，按序拼接）", " (%d parts, concatenate in order)"), n)
		}
	}
	if res.StdoutSpoolErr != "" {
		where += domain.T("；落盘出错，全文可能不全：", "; saving failed, the full text may be incomplete: ") + res.StdoutSpoolErr
	}
	note, _ := json.Marshal(map[string]any{"type": "apa_output_truncated", "total_bytes": res.StdoutTotal, "kept_bytes": len(res.Stdout),
		"dropped_head_bytes": res.StdoutDropped, "full_text_files": res.StdoutFiles, "spool_error": res.StdoutSpoolErr,
		"note": fmt.Sprintf(domain.T("输出共 %d 字节，此处为末尾 %d 字节；%s", "output is %d bytes, here are the last %d bytes; %s"), res.StdoutTotal, len(res.Stdout), where)})
	out := append(append(note, '\n'), res.Stdout...)
	if len(res.Stdout) > 0 && res.Stdout[len(res.Stdout)-1] != '\n' {
		out = append(out, '\n')
	}
	return append(append(out, note...), '\n')
}

// instructionFile 是运行目录里放任务说明的文件名（附录 C.7 的 instruction_path）。
const instructionFile = "instruction.txt"

// materialsJSON 是资料文件的内容：账本快照（目标事项）加外部资料与挂靠消息（走到这里的都已通过白名单）。
func materialsJSON(itemID string, t Task) ([]byte, error) {
	mats := t.Materials
	if mats == nil {
		mats = []Material{}
	}
	return json.MarshalIndent(materialsFile{
		Notice: inject.Notice(domain.T("资料", "material")), Item: itemView{ID: itemID, Title: t.Title, Project: t.Project},
		Catalog: catalogOf(mats), Materials: mats}, "", "  ")
}

// stage 写运行目录：资料文件、原文文件、任务说明、提示词，以及 files（跨机运行的回报结构与超长的项目规范）。
func (s *Service) stage(runDir, matPath, prompt string, mats []byte, files map[string][]byte, t Task) error {
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(matPath, mats, 0o600); err != nil {
		return err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(runDir, name), body, 0o600); err != nil {
			return err
		}
	}
	for _, f := range t.Files {
		if err := os.WriteFile(filepath.Join(runDir, f.Name), []byte(f.Text), 0o400); err != nil {
			return err
		}
	}
	if t.Instruction != "" {
		if err := os.WriteFile(filepath.Join(runDir, instructionFile), []byte(t.Instruction), 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(runDir, "prompt.md"), []byte(prompt), 0o600)
}

func (s *Service) fail(runID string, err error) {
	if s.o.OnError != nil {
		s.o.OnError(runID, err)
	}
}

// summary 是 stdout 末段的结构化运行摘要（§8.4）。
type summary struct {
	SessionID string `json:"session_id"`
	Outcome   string `json:"outcome"`
}

// parseSummary 取 stdout 最后一行非空内容并按 JSON 解析；不是对象或没有 outcome 视为没有摘要，
// 但有的 harness 末行只带会话 id 不带 outcome，这时会话 id 照常取出。
func parseSummary(stdout []byte) (summary, bool) {
	lines := strings.Split(strings.TrimRight(string(stdout), "\r\n \t"), "\n")
	var sm summary
	if err := json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &sm); err != nil {
		return summary{}, false
	}
	return sm, sm.Outcome != ""
}

// runTrace 是运行窗口里（运行开始到收尾）目标事项上留下的结果，不看是谁写的（§8.4，决定 26 作废后的口径）：
// 有没有写回结果，以及没写回时缺在哪。
type runTrace struct {
	wroteSpec bool   // 窗口内目标事项的 spec 被改成了非空内容
	material  string // 窗口内运行所属 Agent 的钥匙提交的材料修订所属的材料 id
	writes    int    // 窗口内生效的写回次数（目标事项上的更新与回执、运行所属 Agent 的材料修订）
	outcome   string // 窗口内最后一次生效回执的 outcome
	rejected  string // 窗口内目标事项上最后一次被内核拒绝的回执的原因
}

// traceRun 从 Event 日志读运行窗口里目标事项上的写入：同一事项同时只有一个排队或运行中的任务型或后台运行（不变量 7，
// proc.inFlightGuarded），窗口不会重叠。材料不挂在目标事项上，只能按运行所属的 Agent 收窄：这是唯一看"谁"的地方，
// 看的是 Agent 不是哪一次运行。本人或主会话在窗口内写的目标事项也算结果。
func (s *Service) traceRun(ctx context.Context, run domain.Run, itemID string) (runTrace, error) {
	var tr runTrace
	if run.StartedAt == nil {
		return tr, nil
	}
	from := *run.StartedAt
	agent := executors.AgentOf(run)
	err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Object: itemID, Types: []string{domain.EvHealthAlert, domain.EvItemUpdated, domain.EvDelegationReported}}, 0, 1<<20)
		if err != nil {
			return err
		}
		for _, e := range es {
			ev := e.Event
			if ev.At.Before(from) {
				continue
			}
			if ev.Type == domain.EvHealthAlert {
				var p struct {
					Kind string `json:"kind"`
				}
				if json.Unmarshal(ev.Payload, &p) == nil && p.Kind == command.ReceiptKind {
					tr.rejected = ev.Reason
				}
				continue
			}
			tr.writes++
			var p struct {
				Before *struct {
					Spec json.RawMessage `json:"spec"`
				} `json:"before"`
				Item struct {
					Spec json.RawMessage `json:"spec"`
				} `json:"item"`
				Report *struct {
					Outcome string `json:"outcome"`
				} `json:"report"`
			}
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				return err
			}
			if p.Report != nil {
				tr.outcome = p.Report.Outcome
			}
			if p.Before != nil && !bytes.Equal(p.Before.Spec, p.Item.Spec) {
				t := string(p.Item.Spec)
				tr.wroteSpec = t != "" && t != "null" && t != "{}"
			}
		}
		if agent == "" {
			return nil
		}
		ms, err := eventlog.Query(tx, eventlog.Filter{Types: []string{domain.EvMaterialRevised, domain.EvMaterialRevisionProposed}}, 0, 1<<20)
		if err != nil || len(ms) == 0 {
			return err
		}
		owners, err := keyAgents(tx)
		if err != nil {
			return err
		}
		for _, e := range ms {
			if ev := e.Event; !ev.At.Before(from) && owners[ev.Actor.Principal] == agent {
				tr.writes++
				tr.material = ev.Object
			}
		}
		return nil
	})
	return tr, err
}

// keyAgents 是钥匙主语（执行者 id 或凭据 id，与认证层同一套 command.CallerOf）到所属 Agent 的映射。
func keyAgents(tx *store.Tx) (map[string]string, error) {
	creds, err := auth.New(nil).List(tx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, k := range creds {
		c := command.CallerOf(k, auth.Origin{})
		out[c.Actor.Principal] = policy.AgentKey(c.Agent())
	}
	return out, nil
}

// resultDecl 是模板声明的结果（附录 C.7），入队时存下：运行结束时按拉起那一刻的声明判定，中途覆盖能力包不影响这次运行。
type resultDecl struct {
	Fields   []string `json:"fields,omitempty"`
	Material bool     `json:"material,omitempty"`
	Window   *window  `json:"window,omitempty"`
	Digest   []string `json:"digest,omitempty"` // 选取的"知会"来源事件，成功后才汇入
	Remote   bool     `json:"remote,omitempty"` // 跨机运行：结果从回报结构取，由内核代写（remote.go）
	// Cut names the material parts a cross-host start prompt cut or left out (section names, messages, source file
	// names); empty when the material arrived whole.
	Cut []string `json:"cut,omitempty"`
	// Resumed is true when this task run reused a previous drive round's harness session; the fields below allow
	// Settle to fall back seamlessly to a fresh session on the same round item if resume fails (§7.3).
	Resumed        bool                 `json:"resumed,omitempty"`
	Pack           string               `json:"pack,omitempty"`
	Template       string               `json:"template,omitempty"`
	Cwd            string               `json:"cwd,omitempty"`
	PreferCheckout bool                 `json:"prefer_checkout,omitempty"`
	Instruction    string               `json:"instruction,omitempty"`
	Selection      *executors.Selection `json:"selection,omitempty"`
}

// digestHeld is true when the run did not get the digest section whole: even a valid result does not mark the digest
// digested, and the next brief lists those events again (§7.3, §13.6).
func (d resultDecl) digestHeld() bool { return slices.Contains(d.Cut, digestMaterial) }

func saveResultDecl(tx *store.Tx, runID string, d resultDecl) error {
	if len(d.Fields) == 0 && !d.Material && d.Window == nil && len(d.Digest) == 0 && !d.Remote && !d.Resumed {
		return nil
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO agenttask_result (run_id, decl) VALUES (?, ?)`, runID, string(b))
	return err
}

func loadResultDecl(tx *store.Tx, runID string) (resultDecl, error) {
	var d resultDecl
	r, err := tx.Query(`SELECT decl FROM agenttask_result WHERE run_id = ?`, runID)
	if err != nil {
		return d, err
	}
	defer r.Close()
	if !r.Next() {
		return d, r.Err()
	}
	var b string
	if err := r.Scan(&b); err != nil {
		return d, err
	}
	return d, json.Unmarshal([]byte(b), &d)
}

// judge 按模板声明判定运行写回的结果（§8.4）：写全时返回完成证据，否则返回还缺什么。
// 没有声明的模板，运行写什么都不算结果；声明了字段的模板，运行写回的必须是这些字段，别的写入不算。
func (d resultDecl) judge(tr runTrace, spec json.RawMessage) (evidence string, absent []string) {
	if d.Material {
		if tr.material != "" {
			return "material " + tr.material, nil
		}
		return "", []string{domain.T("材料修订", "material revision")}
	}
	absent = missingFields(spec, d.Fields)
	if len(d.Fields) > 0 && len(absent) == 0 && tr.wroteSpec {
		return "spec", nil
	}
	return "", absent
}

// validResult 是"这份结果有效"的唯一判据：事项已完成，且模板声明的结果字段写全（没声明字段的模板，完成即有效）。
// 知会的汇入、下一份简报的起点与 prior 都按它，只用 CLI 回执报完成却没写结果的那份三者都不算（§7.3）。
func validResult(it domain.Item, fields []string) bool {
	return it.Phase == domain.PhaseDone && len(missingFields(it.Spec, fields)) == 0
}

// missingFields 返回 spec 里没写全的声明字段。字段是顶层键，或 a[].b：a 是非空数组且每个元素的 b 都有内容。
func missingFields(spec json.RawMessage, fields []string) []string {
	var m map[string]any
	_ = json.Unmarshal(spec, &m) // 不是对象按空处理：所有字段都算缺
	var absent []string
	for _, f := range fields {
		head, sub, each := strings.Cut(f, "[].")
		ok := filled(m[head])
		if each {
			arr, _ := m[head].([]any)
			ok = len(arr) > 0
			for _, x := range arr {
				o, _ := x.(map[string]any)
				ok = ok && filled(o[sub])
			}
		}
		if !ok {
			absent = append(absent, "spec."+f)
		}
	}
	return absent
}

func filled(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func absentText(absent []string) string {
	return domain.T("模板声明的结果没写全，缺 ", "the result declared by the template is incomplete, missing ") + strings.Join(absent, domain.T("、", ", "))
}

// missing 说明运行正常结束而事项仍是 open 时缺了什么，让本人不用翻日志就能分清"没调工具""回执被拒""只报了进展""字段没写全"。
func (tr runTrace) missing(runID string, absent []string) string {
	var why []string
	switch tr.outcome {
	case "blocked":
		why = append(why, domain.T("运行报告受阻（原因见事项状态）", "the run reported blocked (see the item state for why)"))
	case "progress":
		why = append(why, domain.T("运行只报了进展（结论见事项状态），没有写回结果", "the run only reported progress (see the item state) and wrote no result back"))
	}
	if tr.rejected != "" {
		why = append(why, domain.T("回执被内核拒绝（"+tr.rejected+"）", "the report was refused by the kernel ("+tr.rejected+")"))
	}
	if len(absent) > 0 {
		why = append(why, absentText(absent))
	}
	switch {
	case tr.writes == 0 && tr.rejected == "":
		why = append(why, domain.T("运行期间目标事项没有被写回（模型没有调用工具，或工具没有连上 APA）", "the target item was not written back during the run (the model called no tool, or the tool could not reach APA)"))
	case len(why) == 0:
		why = append(why, domain.T("运行写了账本，但没有写回模板声明的结果", "the run wrote to the ledger but not the result declared by the template"))
	}
	return domain.T("运行正常结束但事项仍是 open：", "the run ended normally but the item is still open: ") + strings.Join(why, domain.T("；", "; ")) +
		domain.T("；stdout 末行也不是含 outcome 的摘要（输出在运行目录 "+runID+"/output.txt）", "; the last stdout line is not a summary with an outcome either (output in run directory "+runID+"/output.txt)")
}

// Settle 在运行结束后处理回执（供 proc.Options.OnResult 调用；非任务型运行忽略）。
// 判定顺序：已有 CLI 回执（事项离开 open）只用 stdout 取会话 id，回执不重复生效；
// 事项还是 open 但运行已写全模板声明的结果，内核代为转 done（报过 blocked 或委派子事项除外，后者的 done 只认 delegate.report）；
// 否则按 stdout 摘要兜底写回一次，声明的结果没写全时摘要报 done 也不算；都缺，或运行失败、超时，事项进 needs_input，不重试（§8.3、§8.4）。
func (s *Service) Settle(ctx context.Context, res proc.Result) {
	run := res.Run
	if run.Category != domain.RunTask {
		return
	}
	if err := s.settle(ctx, res); err != nil {
		s.fail(run.ID, err)
	}
}

func (s *Service) settle(ctx context.Context, res proc.Result) error {
	run := res.Run
	var it domain.Item
	var decl resultDecl
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		if it, err = items.Get(tx, run.Target); err != nil {
			return err
		}
		decl, err = loadResultDecl(tx, run.ID)
		return err
	}); err != nil {
		return err
	}
	faulted := run.State != domain.RunSucceeded
	var remote *remoteResult // 跨机运行：内核先把回报写进事项，结果是否写全照常按模板声明判定
	if decl.Remote && !faulted && it.Phase == domain.PhaseOpen {
		var r remoteResult
		var err error
		if it, r, err = s.applyRemote(ctx, run, res, it); err != nil {
			return err
		}
		remote = &r
	}
	if decl.Window != nil {
		var err error
		if it, err = s.keepWindow(ctx, it, *decl.Window); err != nil {
			return err
		}
	}
	sm, hasSum := parseSummary(res.Stdout)
	_ = os.WriteFile(filepath.Join(s.o.RunsDir, run.ID, "output.txt"), outputFile(res), 0o600)
	tr, err := s.traceRun(ctx, run, it.ID)
	if err != nil {
		return err
	}

	// Cross-round drive session reuse fallback (§7.3): when a resumed drive round fails due to a missing/broken
	// session before making any writes, clear the stale session and immediately relaunch a fresh session with the
	// full rich ledger context on the same round item without burning retries or stalling the goal.
	if decl.Resumed && faulted && it.Phase == domain.PhaseOpen && s.isResumeFailure(ctx, run, res, tr) {
		failure := domain.T("续接会话失败，回退新会话：", "resumed session failed, falling back to a fresh session: ") + res.Reason
		if err := s.record(ctx, run, it.ID, "", "failed", failure, decl.Cut, true); err != nil {
			return err
		}
		if err := s.clearGoalSession(ctx, it); err != nil {
			return err
		}
		return s.launchFreshFallback(ctx, run, decl, it)
	}

	evidence, absent := decl.judge(tr, it.Spec)

	via, failure, done := "cli", "", it.Phase == domain.PhaseDone
	if decl.Remote {
		via = "stdout" // 跨机运行的结果只从输出里的回报结构来
	}
	switch {
	case faulted:
		failure = domain.T("运行"+string(run.State)+"：", "run "+string(run.State)+": ") + res.Reason
	case it.Phase != domain.PhaseOpen:
		// CLI 回执已生效，或跨机运行的回报提了问题
	case remote != nil && remote.failure != "":
		failure = remote.failure
	case remote != nil && len(absent) > 0: // a report came back incomplete: a rerun would not fill it, so ask the owner, no retry
		failure = domain.T("跨机运行的回报说完成，但", "the cross-host report says done, but ") + absentText(absent)
		remote.final = true
	case remote != nil && it.Kind != domain.KindDelegation:
		in, _ := json.Marshal(map[string]any{"id": it.ID, "to": domain.PhaseDone, "reason": "cross-host run reported its result", "evidence": "run " + run.ID + " report structure"})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: in}); err != nil {
			return err
		}
		done = true
	case evidence != "" && tr.outcome != "blocked" && it.Kind != domain.KindDelegation:
		in, _ := json.Marshal(map[string]any{"id": it.ID, "to": domain.PhaseDone, "reason": "task run wrote its result back", "evidence": "run " + run.ID + " wrote " + evidence})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: in}); err != nil {
			return err
		}
		done = true
	case !hasSum:
		failure = tr.missing(run.ID, absent)
	case sm.Outcome != "done":
		failure = domain.T("stdout 摘要的结果是 ", "the stdout summary outcome is ") + fmt.Sprintf("%q", sm.Outcome)
	case len(absent) > 0:
		failure = domain.T("stdout 摘要报告完成，但", "the stdout summary reports done, but ") + absentText(absent)
	default:
		via = "stdout"
		in, _ := json.Marshal(map[string]any{"id": it.ID, "to": domain.PhaseDone, "reason": "task run summary", "evidence": "run " + run.ID + " stdout summary"})
		if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: in}); err != nil {
			return err
		}
		done = true
	}
	if done {
		it.Phase = domain.PhaseDone
	}
	// "知会"只在这份简报是有效结果时才算汇入；崩溃在转 done 与这里之间时，下一份会再列一次，不会丢（§7.3）。
	// A cross-host run that did not get the digest section whole leaves it to the next brief too; material_cut says so.
	if failure == "" && validResult(it, decl.Fields) && len(decl.Digest) > 0 && !decl.digestHeld() {
		es := make([]summaries.DigestEntry, len(decl.Digest))
		for i, id := range decl.Digest {
			es[i].Event = id
		}
		if err := s.o.Store.Update(ctx, func(tx *store.Tx) error { return summaries.MarkDigested(tx, it.ID, es, s.o.Now()) }); err != nil {
			return err
		}
	}
	if failure != "" {
		via = "failed"
		// A round of a goal whose run failed transiently is replaced by a fresh round a limited number of times,
		// so one flaky run neither stalls the goal nor asks the owner (§7.3). Faults of the environment and
		// exhausted retries fall through to the usual handling below.
		var fault *domain.Fault
		if faulted {
			fault = faultOf(run)
		}
		// A run that was manually stopped, reported blocked, or whose report the kernel refused did not fail
		// transiently: it is not rerun.
		retried := false
		if run.State != domain.RunStopped && tr.outcome != "blocked" && sm.Outcome != "blocked" && tr.rejected == "" && (remote == nil || !remote.final) {
			var err error
			if retried, err = s.retryRound(ctx, it, fault, failure); err != nil {
				return err
			}
		}
		// 运行故障（没跑起来、非 0 退出、超时）是事件不是问题：记 run.finished（带类别码）并进健康视图，事项阶段不变（§6.4、§6.14 第 20 条）。
		// 跑完了但结果没写回才问本人；运行者自己提了问题就保留它的问题。
		if !retried && !faulted && it.Phase != domain.PhaseNeedsInput {
			if err := s.needsInput(ctx, it.ID, domain.AskTaskIncomplete, failure); err != nil {
				return err
			}
		}
	}
	sid := sm.SessionID
	if remote != nil && remote.sessionID != "" && sid == "" {
		sid = remote.sessionID
	}
	if err := s.record(ctx, run, it.ID, sid, via, failure, decl.Cut, false); err != nil {
		return err
	}
	if failure == "" && !faulted {
		if eff := cmp.Or(sid, run.SessionID); eff != "" {
			if err := s.recordGoalSession(ctx, it, eff, run.Harness, executorOf(run)); err != nil {
				return err
			}
		}
	}
	return nil
}

// isResumeFailure reports whether a failed resumed task run failed because the session could not be resumed:
// either the declaration's exit_codes/exit_output["session_missing"] matched, or the process exited non-zero
// (RunFailed) before writing anything to the round item.
func (s *Service) isResumeFailure(ctx context.Context, run domain.Run, res proc.Result, tr runTrace) bool {
	if run.State != domain.RunFailed {
		return false
	}
	var matched bool
	_ = s.o.Store.View(ctx, func(tx *store.Tx) error {
		recs, err := executors.Records(tx, executors.StateActive)
		if err != nil {
			return err
		}
		for _, rc := range recs {
			if rc.Harness == run.Harness && rc.Declaration.Headless != nil && run.ExitCode != nil {
				if rc.Declaration.Headless.Means("session_missing", *run.ExitCode, res.Stdout, res.Stderr) {
					matched = true
					return nil
				}
			}
		}
		return nil
	})
	return matched || tr.writes == 0
}

func (s *Service) recordGoalSession(ctx context.Context, it domain.Item, sessionID, harness, executor string) error {
	var r goal.Round
	var ok bool
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		r, ok, err = goal.RoundOf(tx, it)
		return err
	}); err != nil || !ok {
		return err
	}
	return goal.RecordSession(ctx, s.o.Exec, r.Goal.ID, it.ID, sessionID, harness, executor)
}

func (s *Service) clearGoalSession(ctx context.Context, it domain.Item) error {
	var r goal.Round
	var ok bool
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		r, ok, err = goal.RoundOf(tx, it)
		return err
	}); err != nil || !ok {
		return err
	}
	return goal.ClearSession(ctx, s.o.Exec, r.Goal.ID, it.ID)
}

func (s *Service) launchFreshFallback(ctx context.Context, run domain.Run, decl resultDecl, it domain.Item) error {
	if decl.Pack == "" || decl.Template == "" {
		return nil
	}
	sel := executors.Selection{Runner: executors.RunnerTask}
	if decl.Selection != nil {
		sel = *decl.Selection
	}
	var mats []Material
	if pk, ok := s.o.Packs.Get(decl.Pack); ok {
		want := wants(pk.Prompts[decl.Template].Meta.Materials)
		if want("goal") {
			targetKey := s.targetAgentKey(ctx, sel)
			m, err := s.goalMaterial(ctx, it, targetKey)
			if err != nil {
				return err
			}
			mats = append(mats, m)
		}
	}
	_, err := s.Launch(ctx, Task{
		Target:         it.ID,
		Selection:      sel,
		Pack:           decl.Pack,
		Template:       decl.Template,
		Title:          it.Title,
		Project:        it.Project,
		Materials:      mats,
		Depth:          run.ChainDepth,
		Instruction:    decl.Instruction,
		Cwd:            decl.Cwd,
		PreferCheckout: decl.PreferCheckout,
		FallbackFresh:  true,
		Actor:          system.Actor,
	})
	return err
}

// retryRound retries it when it is a round of a goal that is still open and the failure qualifies (goal.Retryable).
func (s *Service) retryRound(ctx context.Context, it domain.Item, fault *domain.Fault, failure string) (bool, error) {
	if it.Phase != domain.PhaseOpen {
		return false, nil // the runner already handed it on (asked a question, reported); leave that as it is
	}
	var r goal.Round
	retry := false
	if err := s.o.Store.View(ctx, func(tx *store.Tx) error {
		var ok bool
		var err error
		if r, ok, err = goal.RoundOf(tx, it); err != nil || !ok {
			return err
		}
		retry, err = goal.Retryable(tx, r, fault)
		return err
	}); err != nil || !retry {
		return false, err
	}
	cause := failure
	if fault != nil {
		cause = string(fault.Code)
	}
	return true, goal.Retry(ctx, s.o.Exec, r, cause)
}

// needsInput 把事项转 needs_input：附类别码与原因，选项为我来处理、放弃（§8.3）。
func (s *Service) needsInput(ctx context.Context, itemID string, code domain.AskCode, reason string) error {
	ask := map[string]any{"question": domain.T("任务型运行未完成：", "Task run did not finish: ") + reason, "code": code, "params": map[string]string{"detail": reason}, "options": domain.HandleOrDrop()}
	upd, _ := json.Marshal(map[string]any{"id": itemID, "ask": ask, "reason": "task agent failed"})
	if _, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.update", Input: upd}); err != nil {
		return err
	}
	tr, _ := json.Marshal(map[string]any{"id": itemID, "to": domain.PhaseNeedsInput, "reason": "task agent: " + reason})
	_, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: tr})
	return err
}

// faultOf 取运行故障的类别码；恢复时落账的运行由调用方给出终态，这里补算。
func faultOf(r domain.Run) *domain.Fault {
	if r.Fault != nil {
		return r.Fault
	}
	return proc.FaultOf(r.State, r.ExitCode, "", r.TimeoutSec)
}

// record 记会话 id，并追加一条 actor=agent 的 Event（Run 记录本身在 outcall_run）。
// cut is the material a cross-host run did not get whole; when not empty it goes into the payload as material_cut, since
// the result rests on incomplete material.
func (s *Service) record(ctx context.Context, run domain.Run, itemID, sessionID, via, failure string, cut []string, omitRunSession bool) error {
	if sessionID == "" && !omitRunSession {
		sessionID = run.SessionID
	}
	state := "succeeded"
	if failure != "" {
		state = "failed"
	}
	if run.State == domain.RunTimeout || run.State == domain.RunStopped || run.State == domain.RunInterrupted { // 超时、停止与中断是独立终态，写进载荷；推送与健康视图按它说“到点停止”“已停止”“被中断”而不是“失败”（§15.2）
		state = string(run.State)
	}
	// recorded 说清"结果落账了没有"：失败时运行者的结果没有写进事项；fault 是运行故障的类别码（§6.11）。
	payload := map[string]any{"run_id": run.ID, "category": "task", "state": state, "via": via,
		"session_id": sessionID, "error": failure, "recorded": failure == "", "fault": faultOf(run)}
	if len(cut) > 0 {
		payload["material_cut"] = cut
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if sessionID != "" {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO agenttask_session (run_id, item_id, session_id, via) VALUES (?, ?, ?, ?)`,
				run.ID, itemID, sessionID, via); err != nil {
				return err
			}
			if err := proc.SetSession(tx, run.ID, sessionID); err != nil {
				return err
			}
		}
		depth, err := items.ChainDepth(tx, itemID) // 沿用事项当前深度：运行者的写入已在运行深度上加一，结束记录不能把它拉回去
		if err != nil {
			return err
		}
		_, err = eventlog.Append(tx, domain.Event{Type: domain.EvRunFinished, Object: itemID,
			Actor:  domain.Actor{Type: domain.ActorAgent, Principal: "agent:task", Via: domain.ViaClock, Run: run.ID, Harness: run.Harness},
			Reason: "task " + state, Payload: body, ChainDepth: depth, At: s.o.Now()})
		return err
	})
}

// SessionOf 返回某事项最近一次运行记下的会话 id；没有则 ok 为假。
func SessionOf(tx *store.Tx, itemID string) (sessionID string, ok bool, err error) {
	r, err := tx.Query(`SELECT session_id FROM agenttask_session WHERE item_id = ? ORDER BY seq DESC LIMIT 1`, itemID)
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	if !r.Next() {
		return "", false, r.Err()
	}
	return sessionID, true, r.Scan(&sessionID)
}

// RunSessions maps each task run that recorded a harness session to that session (the backfill of §16.5).
func RunSessions(tx *store.Tx) (map[string]string, error) {
	r, err := tx.Query(`SELECT run_id, session_id FROM agenttask_session WHERE session_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]string{}
	for r.Next() {
		var run, sid string
		if err := r.Scan(&run, &sid); err != nil {
			return nil, err
		}
		out[run] = sid
	}
	return out, r.Err()
}
