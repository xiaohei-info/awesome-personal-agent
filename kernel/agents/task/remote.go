package task

// Cross-host task runs (§13.6): a schedule's task run handed to an executor that is not on the APA host. That executor
// cannot read the run directory or the ledger and gets no key, so the kernel wraps the task template in the
// background-run template run-task-remote-schedule, carries the owner's instruction and the material in the start prompt
// (within remoteBudget), passes the report structure through {report_schema}, and at the end writes the structured
// report to the ledger itself (applyRemote). Judging the result, marking the digest and retrying a goal round then go
// through the same path as a local run.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// remotePack and remoteTemplate are the wrapper of cross-host task runs (inject.RunTaskRemoteSchedule).
const (
	remotePack     = "background-run"
	remoteTemplate = inject.RunTaskRemoteSchedule
)

// remoteBudget is how many bytes of material (the material file and the source files) a cross-host start prompt carries.
// Above it the rest is cut and the prompt says so; the files stay whole in the run directory and the ledger is not touched.
const remoteBudget = 64 << 10

// remoteSchema is the report structure of a cross-host task run (JSON Schema), passed through {report_schema}.
var remoteSchema = json.RawMessage(`{"type":"object","properties":{"outcome":{"type":"string","enum":["done","blocked"]},` +
	`"summary":{"type":"string"},"spec":{"type":"object"},` +
	`"ask":{"type":"object","properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"},"minItems":2}},"required":["question","options"]}},` +
	`"required":["outcome","summary"]}`)

// remoteRefusal is why a cross-host run of template pr cannot start; empty when it can.
func (s *Service) remoteRefusal(pr packs.Prompt, executor string) string {
	if pr.Meta.ResultMaterial {
		return domain.T("执行者 "+executor+" 不在 APA 主机上，这个模板的结果是一条材料修订，跨机运行交不回", "executor "+executor+" is not on the APA host, and the result of this template is a material revision, which a cross-host run cannot hand back")
	}
	if pk, ok := s.o.Packs.Get(remotePack); !ok || pk.Prompts[remoteTemplate].Meta.Agent != "task" {
		return domain.T("能力包 "+remotePack+" 没有跨机任务模板 "+remoteTemplate, "capability pack "+remotePack+" has no cross-host task template "+remoteTemplate)
	}
	return ""
}

// remotePrompt is the start prompt of a cross-host run: the wrapper, the task template with its file placeholders pointing
// at sections of the prompt, and the material in the content wrapper. guide is the guideline body for agentsmd.GuideFile
// (nil when it is inline or there is none).
func (s *Service) remotePrompt(ctx context.Context, body, itemID, runID string, t Task, mats []byte, runDir string) (prompt string, guide []byte, err error) {
	pk, _ := s.o.Packs.Get(remotePack)
	sec := func(zh, en string) string {
		return domain.T("下面的「"+zh+"」一节", "the \""+en+"\" section below")
	}
	var b strings.Builder
	b.WriteString(renderPrompt(pk.Prompts[remoteTemplate].Body, itemID, runID, t.Project, "", ""))
	b.WriteString(domain.T("\n----- 任务说明 -----\n", "\n----- Task instructions -----\n"))
	b.WriteString(strings.TrimRight(renderPrompt(body, itemID, runID, t.Project, sec("资料", "Material"), sec("本人的要求", "User's requirements")), "\n"))
	b.WriteString(domain.T("\n----- 任务说明结束 -----\n", "\n----- end of task instructions -----\n"))

	shell := inject.Wrap(domain.T("定时任务资料", "scheduled task material"))
	b.WriteString("\n" + shell.Open + "\n" + shell.Truth + "\n")
	if t.Instruction != "" {
		b.WriteString(domain.T("本人的要求：\n", "User's requirements:\n") + inject.Defuse(t.Instruction) + "\n")
	}
	left, cut := remoteBudget, []string{}
	add := func(head, name, text string) {
		if left <= 0 {
			cut = append(cut, name)
			return
		}
		if len(text) > left {
			text, cut = strings.ToValidUTF8(text[:left], "")+"…", append(cut, name)
		}
		left -= len(text)
		b.WriteString(head + inject.Defuse(text) + "\n")
	}
	add(domain.T("资料：\n", "Material:\n"), "materials.json", string(mats))
	for _, f := range t.Files {
		add(domain.T("原文 "+f.Name+"：\n", "Source "+f.Name+":\n"), f.Name, f.Text)
	}
	if len(cut) > 0 {
		b.WriteString(fmt.Sprintf(domain.T("（资料超过 %dKB，%s 已截断或略去；全文在 APA 主机的运行目录 %s。读不到时在 summary 里写明缺什么。）\n",
			"(The material is over %dKB; %s was cut or left out; the full text is in the run directory %s on the APA host. If you cannot read it, say in summary what is missing.)\n"),
			remoteBudget>>10, strings.Join(cut, domain.T("、", ", ")), runDir))
	}
	err = s.o.Store.View(ctx, func(tx *store.Tx) error {
		var note string
		note, guide = agentsmd.RemoteNote(tx, t.Project, runDir)
		b.WriteString(note)
		return nil
	})
	b.WriteString(shell.Close + "\n")
	return b.String(), guide, err
}

// remoteReport is the structured report of a cross-host run (remoteSchema).
type remoteReport struct {
	Outcome string          `json:"outcome"`
	Summary string          `json:"summary"`
	Spec    json.RawMessage `json:"spec"`
	Ask     *struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
	} `json:"ask"`
}

// reportOf takes the report from the output: the whole output is one JSON object, or the last line that is a JSON object
// with outcome and summary. When the kept tail of stdout has none and its head was spooled to the run directory, the full
// text is read from there, so a report longer than the tail is not lost.
func reportOf(res proc.Result, runDir string) (remoteReport, bool) {
	if r, ok := parseReport(res.Stdout); ok {
		return r, true
	}
	if res.StdoutDropped == 0 || len(res.StdoutFiles) == 0 {
		return remoteReport{}, false
	}
	var full []byte
	for _, f := range res.StdoutFiles {
		b, err := os.ReadFile(filepath.Join(runDir, f))
		if err != nil {
			return remoteReport{}, false
		}
		full = append(full, b...)
	}
	return parseReport(full)
}

func parseReport(out []byte) (remoteReport, bool) {
	try := func(b []byte) (remoteReport, bool) {
		var r remoteReport
		ok := json.Unmarshal(b, &r) == nil && r.Outcome != "" && strings.TrimSpace(r.Summary) != ""
		return r, ok
	}
	out = bytes.TrimSpace(out)
	if r, ok := try(out); ok {
		return r, true
	}
	lines := bytes.Split(out, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if r, ok := try(bytes.TrimSpace(lines[i])); ok {
			return r, true
		}
	}
	return remoteReport{}, false
}

// remoteResult is what applyRemote did: failure is why the report did not count (empty when it was written), and final
// is true when retrying would not help (the run reported blocked, or the kernel refused its report).
type remoteResult struct {
	failure string
	final   bool
}

// applyRemote writes the report of a cross-host run to its target item, in the kernel's identity (§13.6): spec and the
// summary for done, then a question moved to needs_input when the run asked one. It returns the item as it is afterwards.
// Whether the result is complete is judged afterwards by the same declaration as a local run.
func (s *Service) applyRemote(ctx context.Context, run domain.Run, res proc.Result, it domain.Item) (domain.Item, remoteResult, error) {
	runDir := filepath.Join(s.o.RunsDir, run.ID)
	rep, ok := reportOf(res, runDir)
	switch {
	case !ok:
		return it, remoteResult{failure: domain.T("跨机运行没有按回报结构返回结果（输出里没有含 outcome 与 summary 的 JSON 对象，输出在运行目录 "+run.ID+"/output.txt）",
			"the cross-host run returned no report structure (no JSON object with outcome and summary in its output; output in run directory "+run.ID+"/output.txt)")}, nil
	case rep.Outcome == "blocked":
		return it, remoteResult{failure: domain.T("跨机运行报告受阻：", "the cross-host run reported blocked: ") + rep.Summary, final: true}, nil
	case rep.Outcome != "done":
		return it, remoteResult{failure: domain.T("跨机运行的回报结果是 ", "the cross-host report outcome is ") + fmt.Sprintf("%q", rep.Outcome), final: true}, nil
	}
	upd := map[string]any{"id": it.ID, "summary": oneLine(rep.Summary), "reason": "cross-host run " + run.ID + " reported"}
	if s := bytes.TrimSpace(rep.Spec); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
		upd["spec"] = rep.Spec
	}
	if rep.Ask != nil {
		opts := make([]domain.AskOption, len(rep.Ask.Options))
		for i, o := range rep.Ask.Options {
			opts[i] = domain.AskOption{ID: fmt.Sprintf("o%d", i+1), Label: o}
		}
		upd["ask"] = domain.AskInput{Question: rep.Ask.Question, Options: opts}
	}
	do := func(cmd string, in any) error {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		_, err = s.o.Exec.Do(ctx, command.Request{Identity: system, Command: cmd, Input: b})
		return err
	}
	err := do("item.update", upd)
	if err == nil && rep.Ask != nil {
		err = do("item.transition", map[string]any{"id": it.ID, "to": domain.PhaseNeedsInput, "reason": "cross-host run " + run.ID + " asked the owner"})
	}
	var de *domain.Error
	if errors.As(err, &de) { // the report itself is wrong (spec against the kind's schema, a question with one option): not retried
		return it, remoteResult{failure: domain.T("跨机运行的回报被内核拒绝（", "the kernel refused the cross-host report (") + de.Error() + domain.T("）", ")"), final: true}, nil
	}
	if err != nil {
		return it, remoteResult{}, err
	}
	err = s.o.Store.View(ctx, func(tx *store.Tx) (err error) { it, err = items.Get(tx, it.ID); return err })
	return it, remoteResult{}, err
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
