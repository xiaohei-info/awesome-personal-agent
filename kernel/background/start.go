package background

// 委派即开工（路径 A，§7.5、§13.6）：`apa delegate --start` 建委派子事项的同一事务里，按执行者所属 harness 的
// 无头运行声明拉起一次 runner=task 的后台运行。与规则拉起同一套前置校验（声明已确认、权限卡工具档位、链路深度、
// 项目允许的执行者由 delegate.create 本身判定），不通过时整条委派不生效、错误原样交回调用方；
// 通过则同事务写 Run、运行关联与委派记录（run 列非空，它的 delegation.dispatched 就是这次拉起的记录），提交后交调度器。
// 提示词来自能力包 background-run 的任务模板与子事项本身（标题、正文作为资料），不来自调用方的自由文本。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 委派即开工用的任务模板（能力包 background-run）：执行者在 APA 主机上时运行者用所属 Agent 的钥匙、自己用 apa 回执；
// 不在时回报走结构化输出（§13.6）。
const (
	startPack           = "background-run"
	startPrompt         = "run-task"
	startPromptRemote   = "run-task-remote"
	startReasonDelegate = "delegate --start"
)

// reportSchema 是回报结构（JSON Schema）：声明以 {report_schema} 把它交给支持结构化输出的执行者，
// 运行结束时内核按它从 stdout 兜底回执（Settle）。
var reportSchema = json.RawMessage(`{"type":"object","properties":{"outcome":{"type":"string","enum":["progress","done","blocked"]},` +
	`"summary":{"type":"string"},"pr":{"type":"string"},"commit":{"type":"string"},"branch":{"type":"string"},"link":{"type":"string"},"file":{"type":"string"}},` +
	`"required":["outcome","summary"]}`)

// Attach 把委派即开工接到命令模型上：delegate.create 带 start 时同事务复核并入队，提交后拉起进程；
// 并接上事项结束即停运行（ended.go）。
func (s *Service) Attach(x *command.Executor) {
	x.InTx(s.onDelegate)
	x.InTx(s.stopOnEnd)
	x.OnCommit(func(cm command.Commit) {
		s.stopCommitted(cm)
		if s.queued.Swap(false) {
			if err := s.o.Queue.Dispatch(context.Background()); err != nil {
				s.fail("", err)
			}
		}
	})
}

func (s *Service) onDelegate(c *command.Ctx) error {
	for _, e := range c.Events() {
		if e.Type != domain.EvDelegationCreated {
			continue
		}
		var in struct {
			delegation.StartInput
			Mentions []string `json:"mentions"`
		}
		// 只有 delegate.create 与 delegate.mention 的输入有这些键；其余命令（规则建子事项、挂上未挂的派活）读出零值。
		// 讨论里的 @ 一律由 APA 拉起（§6.3）。
		_ = json.Unmarshal(c.Input, &in)
		if in.Start || len(in.Mentions) > 0 {
			if err := s.startIn(c, e.Object, in.Overrides); err != nil {
				return err
			}
		}
	}
	return nil
}

func refused(why string) error {
	return domain.NewError(domain.CodeConflict, domain.T("不能由 APA 拉起：", "APA cannot launch it: ")+why, "fix it in Web (Settings › Agent, the executor list), or delegate without --start and hand the work over yourself")
}

func (s *Service) startIn(c *command.Ctx, childID string, once map[string]string) error {
	tx := c.Tx
	child, err := items.Get(tx, childID)
	if err != nil {
		return err
	}
	parentID, _, err := items.ParentOf(tx, childID)
	if err != nil {
		return err
	}
	pv, pol, err := policy.Current(tx)
	if err != nil {
		return err
	}
	// 权限卡挂在执行者所属的声明上：同一声明下的执行者共用一张卡（§14.5）。
	t, err := executors.Resolve(tx, pol, executors.Want{Executor: child.Assignee, Source: executors.SourceExplicit, Runner: executors.RunnerTask,
		Host: s.o.Host, Delegated: true})
	if err != nil {
		return err
	}
	if t.Reason != "" {
		return refused(t.Reason)
	}
	entry, access := t.Entry, t.Access
	if err := t.Record.Declaration.CheckOverrides(once); err != nil {
		return err
	}
	depth := chain.Next(c.ChainDepth)
	if limit := pol.Limits.Chain(s.o.MaxChainDepth); depth > limit {
		e := domain.NewError(domain.CodeConflict, fmt.Sprintf("chain depth %d is over the limit %d; nothing was written", depth, limit),
			"stop and tell the owner; the limit is under Settings › Agent")
		e.Reason = domain.ReasonChainDepthExceeded
		return e
	}
	var project *domain.Project
	if child.Project != "" {
		p, err := projects.Get(tx, child.Project)
		if err != nil {
			return err
		}
		project = &p
	}
	remote := t.Remote
	runID, err := newRunID()
	if err != nil {
		return err
	}
	runDir := filepath.Join(s.o.RunsDir, runID)
	dir := runDir
	if wd, _ := projects.WorkDir("project_checkout", project, s.o.Host); wd != "" && !remote {
		dir = wd
	}
	tmpl := startPrompt
	if remote {
		tmpl = startPromptRemote
	}
	pk, ok := s.o.Packs.Get(startPack)
	if !ok {
		return refused(domain.T("能力包 "+startPack+" 没有加载", "capability pack "+startPack+" is not loaded"))
	}
	pr, ok := pk.Prompts[tmpl]
	if !ok {
		return refused(domain.T("能力包 "+startPack+" 没有任务模板 "+tmpl, "capability pack "+startPack+" has no task template "+tmpl))
	}
	materials, guide := startMaterials(tx, child, parentID, runDir, remote)
	prompt := renderPrompt(pr.Body, child.ID, runID, child.Project) + materials
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	files := map[string][]byte{"prompt.md": []byte(prompt), executors.ReportSchemaFile: reportSchema}
	if guide != nil {
		files[agentsmd.GuideFile] = guide
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(runDir, name), body, 0o600); err != nil {
			return err
		}
	}
	built, err := t.Build(pol, executors.Spec{RunID: runID, RunDir: runDir, Prompt: prompt, Once: once, ReportSchema: true})
	if err != nil {
		return err
	}
	snap := built.Snapshot
	run := domain.Run{AgentSnapshot: &snap, ID: runID, Category: domain.RunBackground, Runner: executors.RunnerTask, Launch: "headless", Target: child.ID,
		Harness: t.Program(), Access: access, Basis: &domain.Basis{PolicyVersion: pv, RuleID: ruleOf(c.Basis)}, ChainDepth: depth, SessionID: built.SessionID,
		TimeoutSec: int(pol.BackgroundRunTimeout() / time.Second)}
	spec := proc.Spec{Command: built.Command, Dir: dir, RunDir: runDir, Cancel: built.Cancel, Await: built.Await, Steer: built.Steer, Inspect: built.Inspect, Exits: built.Exits}
	if err := executors.CheckRun(tx, run); err != nil {
		return err
	}
	if _, err := proc.Enqueue(tx, proc.Request{Run: run, Spec: spec}, c.Now()); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO background_run (run_id, item, target) VALUES (?, ?, ?)`, runID, parentID, child.ID); err != nil {
		return err
	}
	// 一次派出一条委派记录，不论谁发起（§6.17）：APA 拉起的这条 run 非空、harness 取声明、句柄取执行者条目。
	d := delegation.Dispatch{Item: child.ID, Executor: entry.ID, Harness: entry.Harness, Session: run.SessionID,
		Resumable: run.SessionID != "" && len(t.Record.Declaration.Headless.Resume) > 0, Handle: entry.Handle, State: delegation.DispatchRunning,
		Unattended: child.Unattended, Run: runID, Origin: c.Caller.Actor.Session}
	if !remote {
		d.Cwd = dir
	}
	// 这条委派记录（delegation.dispatched，记在子事项上，带 run）就是这次拉起的记录：不另记 background.launched，
	// 同一次拉起在运行轨迹、事项经过与操作记录里只有一行（§13.6）。生效的模型与思考档在运行快照里。
	if err := delegation.Record(c, &d); err != nil {
		return err
	}
	s.queued.Store(true)
	return nil
}

// startMaterials 是附在任务模板后的资料：执行者不在 APA 主机上时读不了账本，子事项的标题与正文、所属事项的标题与正文随提示词带过去；
// 在本机时运行者用 apa context --scope item 自己读，这里只带一行标题。都包在资料外壳里（injection 包的 envelope，§14.10）。
// 由讨论里的 @ 建出的子事项另写明来自哪条发言；不在本机时把讨论最近的几条随提示词带过去。所属事项正文与讨论共用 remoteRunes 字的上限，
// 超了先从最早的发言截起，仍超再截正文，并注明截断与看全文的方法（裁剪不回写账本）。
// guide is the guideline body to write to agentsmd.GuideFile in runDir (nil when it is carried inline or there is none).
func startMaterials(tx *store.Tx, child domain.Item, parentID, runDir string, remote bool) (text string, guide []byte) {
	var b strings.Builder
	shell := inject.Wrap(inject.TagChildItem, domain.T("子事项资料", "child item material"))
	b.WriteString("\n\n" + shell.Open + "\n" + shell.Truth + domain.T("\n子事项：", "\nChild item: ") + oneLine(child.Title) + "\n")
	p, perr := items.Get(tx, parentID)
	if perr == nil {
		b.WriteString(domain.T("所属事项（父事项，网页 /items/"+parentID+"）：", "Parent item (web /items/"+parentID+"): ") + parentID + " " + oneLine(p.Title) + "\n")
		if remote {
			b.WriteString(domain.T("以上是所属事项的信息，先读它（正文在下）。\n", "This is the parent item; read it first (body below).\n"))
		} else {
			b.WriteString(domain.T("这是所属事项的信息，先读它：apa item show "+parentID+"。\n", "This is the parent item; read it first: apa item show "+parentID+".\n"))
		}
	}
	mention := child.Origin != nil && child.Origin.Source == delegation.OriginMention
	if mention {
		b.WriteString(domain.T("来自讨论：所属事项上的发言 "+child.Origin.Ref+" @ 了你\n", "From the discussion: post "+child.Origin.Ref+" on the parent item mentioned you\n"))
	}
	if remote {
		if child.Summary != "" {
			b.WriteString(domain.T("摘要：", "Summary: ") + inject.Defuse(child.Summary) + "\n")
		}
		if child.Body != "" {
			b.WriteString(domain.T("正文：\n", "Body:\n") + inject.Defuse(child.Body) + "\n")
		}
		var body string
		if perr == nil {
			body = p.Body
		}
		var thread []string
		if mention {
			thread = discussion(tx, parentID)
		}
		body, thread, cut := fitRemote(body, thread)
		if body != "" {
			b.WriteString(domain.T("所属事项正文：\n", "Parent item body:\n") + inject.Defuse(body) + "\n")
		}
		if len(thread) > 0 {
			b.WriteString(domain.T("讨论（最近 "+fmt.Sprint(len(thread))+" 条，旧的在前）：\n", "Discussion (latest "+fmt.Sprint(len(thread))+", oldest first):\n") + inject.Defuse(strings.Join(thread, "")))
		}
		if cut {
			b.WriteString(domain.T("（以上资料超过 "+fmt.Sprint(remoteRunes)+" 字已截断；全文在 APA 的事项 "+parentID+"（网页 /items/"+parentID+
				"），读不到时在回报里写明缺什么，由本人补发。）\n",
				"(The material above was cut at "+fmt.Sprint(remoteRunes)+" characters; the full text is in APA item "+parentID+" (web /items/"+parentID+
					"). If you cannot read it, say in your report what is missing and the user will send it.)\n"))
		}
		var note string
		note, guide = remoteGuide(tx, child.Project, runDir)
		b.WriteString(note)
	}
	b.WriteString(shell.Close + "\n")
	return b.String(), guide
}

// remoteGuide 是远程运行随提示词带的项目规范（§12.5）：本机运行经 apa context 读，委派提示词不放正文。
// Over agentsmd.GuideCap the prompt gives only the path of agentsmd.GuideFile in runDir, and file is the body for the caller to write there,
// so an executor without the apa CLI can still read it on demand. 读不到规范时不带，不挡启动。
func remoteGuide(tx *store.Tx, project, runDir string) (note string, file []byte) {
	if project == "" {
		return "", nil
	}
	g, err := agentsmd.RemoteGuide(tx, project)
	switch {
	case err != nil || g == nil:
		return "", nil
	case g.Mode == agentsmd.ModeFile:
		path := filepath.Join(runDir, agentsmd.GuideFile)
		return fmt.Sprintf(domain.T("项目规范（rev=%s）：正文 %dKB，超过 %dKB 不随提示词，已存为 %s，动手前先读它；工作目录有本项目的 AGENTS.md 时以它为准。\n",
			"Project guideline (rev=%s): the body is %dKB, over %dKB, so it is not in this prompt; it is saved as %s, read it before you start; if the working directory has this project's AGENTS.md, go by it.\n"),
			g.Rev, g.Bytes/1024, agentsmd.GuideCap/1024, path), []byte(g.Content)
	}
	return domain.T("项目规范（rev="+g.Rev+"）：\n----- 项目规范 -----\n", "Project guideline (rev="+g.Rev+"):\n----- project guideline -----\n") + strings.TrimRight(inject.Defuse(g.Content), "\n") +
		domain.T("\n----- 项目规范结束 -----\n", "\n----- end of project guideline -----\n"), nil
}

// 不在本机的执行者随提示词带的讨论：最近 threadN 条发言，每条至多 threadRunes 字；所属事项正文与讨论合计至多 remoteRunes 字。
const (
	threadN     = 10
	threadRunes = 400
	remoteRunes = 6000
)

// fitRemote 让所属事项正文与讨论合计不超过 remoteRunes 字：先丢最早的发言，仍超再截正文末尾。cut 报告是否截过。
func fitRemote(body string, thread []string) (string, []string, bool) {
	size := func() int {
		n := len([]rune(body))
		for _, l := range thread {
			n += len([]rune(l))
		}
		return n
	}
	cut := false
	for len(thread) > 0 && size() > remoteRunes {
		thread, cut = thread[1:], true
	}
	if r := []rune(body); len(r) > remoteRunes {
		body, cut = string(r[:remoteRunes])+"…", true
	}
	return body, thread, cut
}

// discussion 是所属事项讨论最近 threadN 条发言，每条一行（旧的在前）。
func discussion(tx *store.Tx, item string) []string {
	ps, err := items.Progress(tx, item)
	if err != nil || len(ps) == 0 {
		return nil
	}
	ps = ps[max(0, len(ps)-threadN):]
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		text := p.Text
		if r := []rune(text); len(r) > threadRunes {
			text = string(r[:threadRunes]) + "…"
		}
		l := "- " + p.ID
		if p.ReplyTo != "" {
			l += domain.T(" 回复 ", " replying to ") + p.ReplyTo
		}
		out = append(out, l+domain.T("：", ": ")+oneLine(text)+"\n")
	}
	return out
}

// ruleOf 是发起这条委派的规则（规则 runner=task 经 delegate.create 即开工时有），续接据它复核规则模式。
func ruleOf(b *domain.Basis) string {
	if b == nil {
		return ""
	}
	return b.RuleID
}

// oneLine 把用户写的文本压成一行并转义形似外壳标签的文字：换行、控制字符与 apa- 标签会让资料伪装成信封结构。
func oneLine(s string) string {
	return inject.Defuse(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " "))
}

// fallbackReport 从运行的 stdout 取回报结构：整段是一个 JSON 对象，或最后一个带 outcome 与 summary 的 JSON 行。
func fallbackReport(stdout []byte) (map[string]string, bool) {
	try := func(b []byte) (map[string]string, bool) {
		var v map[string]any
		if json.Unmarshal(b, &v) != nil {
			return nil, false
		}
		out := map[string]string{}
		for _, k := range []string{"outcome", "summary", "pr", "commit", "branch", "link", "file"} {
			if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
				out[k] = strings.TrimSpace(s)
			}
		}
		return out, out["outcome"] != "" && out["summary"] != ""
	}
	if r, ok := try([]byte(strings.TrimSpace(string(stdout)))); ok {
		return r, true
	}
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if r, ok := try([]byte(strings.TrimSpace(lines[i]))); ok {
			return r, true
		}
	}
	return nil, false
}
