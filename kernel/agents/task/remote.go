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
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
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

// remoteBudget is how many bytes of material a cross-host start prompt carries: the catalog first, then the sections of the
// material file, the attached messages and the source files share the rest (share). A part over its share is cut and
// marked where it stands; the files stay whole in the run directory and the ledger is not touched (§6.14). The prompt is
// one argument of the start command, so the whole of it stays well under the per-argument limit of the host.
const remoteBudget = 64 << 10

// maxSpooledReport is the most spooled stdout reportOf reads back from the run directory to look for a report.
const maxSpooledReport = 8 << 20

// digestMaterial is the material section of a brief listing the "digest" source events. A cross-host run that did not
// get it whole does not mark them digested (settle): the next brief lists them again.
const digestMaterial = "digest"

// remoteSchema is the report structure of a cross-host task run (JSON Schema), passed through {report_schema}.
var remoteSchema = json.RawMessage(`{"type":"object","properties":{"outcome":{"type":"string","enum":["done","blocked"]},` +
	`"summary":{"type":"string"},"spec":{"type":"object"},"progress":{"type":"string"},"session_id":{"type":"string"},` +
	`"ask":{"type":"object","properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"},"minItems":2},"free_text":{"type":"boolean"}},"required":["question","options"]}},` +
	`"required":["outcome","summary"]}`)

// goalRoundRemoteSchema explicitly types goal_round spec fields (including drive fields until_met, verification,
// actions_taken, wait_until and milestone) so cross-host executors report identically to local runners (§7.3, §13.6).
var goalRoundRemoteSchema = json.RawMessage(`{"type":"object","properties":{"outcome":{"type":"string","enum":["done","blocked"]},` +
	`"summary":{"type":"string"},"progress":{"type":"string"},"session_id":{"type":"string"},` +
	`"spec":{"type":"object","properties":{` +
	`"status":{"type":"string"},"progressed":{"type":"boolean"},"strategy":{"type":"string"},"next_focus":{"type":"string"},` +
	`"milestone":{"type":"string"},"until_met":{"type":"boolean"},"actions_taken":{"type":"array","items":{"type":"string"}},` +
	`"verification":{"type":"string"},"wait_until":{"type":"string"}}},` +
	`"ask":{"type":"object","properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"},"minItems":2},"free_text":{"type":"boolean"}},"required":["question","options"]}},` +
	`"required":["outcome","summary"]}`)

func remoteSchemaFor(kind domain.Kind) json.RawMessage {
	if kind == domain.KindGoalRound {
		return goalRoundRemoteSchema
	}
	return remoteSchema
}

// remoteRefusal is why a cross-host run of template pr for t cannot start; empty when it can. A result that is a material
// revision (the template's, or an instance asking for one besides the item, t.AlsoMaterial) cannot be handed back.
func (s *Service) remoteRefusal(pr packs.Prompt, t Task, executor string) string {
	switch {
	case pr.Meta.ResultMaterial:
		return domain.T("执行者 "+executor+" 不在 APA 主机上，这个模板的结果是一条材料修订，跨机运行交不回", "executor "+executor+" is not on the APA host, and the result of this template is a material revision, which a cross-host run cannot hand back")
	case t.AlsoMaterial:
		return domain.T("执行者 "+executor+" 不在 APA 主机上，这个安排要求把结果另存为一条材料，跨机运行交不回；改为只写进事项，或换本机的执行者", "executor "+executor+" is not on the APA host, and this schedule asks for the result to be saved as a material too, which a cross-host run cannot hand back; write it into the item only, or pick an executor on the APA host")
	}
	if pk, ok := s.o.Packs.Get(remotePack); !ok || pk.Prompts[remoteTemplate].Meta.Agent != "task" {
		return domain.T("能力包 "+remotePack+" 没有跨机任务模板 "+remoteTemplate, "capability pack "+remotePack+" has no cross-host task template "+remoteTemplate)
	}
	return ""
}

// remotePrompt is the start prompt of a cross-host run: the wrapper, the task template with its file placeholders pointing
// at parts of the prompt, and in the content wrapper the owner's instruction, the material catalog, then each material
// section, the attached messages and the source files within remoteBudget. cut names the parts that were cut or left out;
// guide is the guideline body for agentsmd.GuideFile (nil when it is inline or there is none).
func (s *Service) remotePrompt(ctx context.Context, body, itemID, runID string, t Task, runDir, cloneRepo string) (prompt string, guide []byte, cut []string, err error) {
	pk, _ := s.o.Packs.Get(remotePack)
	var b strings.Builder
	b.WriteString(renderPrompt(pk.Prompts[remoteTemplate].Body, itemID, runID, t.Project, "", ""))
	b.WriteString(domain.T("\n----- 任务说明 -----\n", "\n----- Task instructions -----\n"))
	b.WriteString(strings.TrimRight(renderPrompt(body, itemID, runID, t.Project,
		domain.T("下面的「资料目录」与各「资料段」", "the \"Material catalog\" and \"Material section\" parts below"),
		domain.T("下面的「本人的要求」一节", "the \"User's requirements\" section below")), "\n"))
	b.WriteString(domain.T("\n----- 任务说明结束 -----\n", "\n----- end of task instructions -----\n"))

	shell := inject.Wrap(inject.TagChildItem, domain.T("定时任务资料", "scheduled task material"))
	b.WriteString("\n" + shell.Open + "\n" + shell.Truth + "\n")
	if t.Instruction != "" {
		b.WriteString(domain.T("本人的要求：\n", "User's requirements:\n") + inject.Defuse(t.Instruction) + "\n")
	}
	mats := t.Materials
	if mats == nil {
		mats = []Material{}
	}
	head, err := json.Marshal(struct {
		Item    itemView       `json:"item"`
		Catalog []catalogEntry `json:"catalog"`
	}{itemView{ID: itemID, Title: t.Title, Project: t.Project}, catalogOf(mats)})
	if err != nil {
		return "", nil, nil, err
	}
	b.WriteString(domain.T("资料目录（各资料段多大、几条、什么样）：\n", "Material catalog (how large each material section is, how many entries, what they look like):\n") + inject.Defuse(string(head)) + "\n")
	cut = writeParts(&b, remoteParts(t, mats), max(remoteBudget-len(head), 0))
	if len(cut) > 0 {
		b.WriteString(fmt.Sprintf(domain.T("（资料超过 %dKB，%s 已截断或略去，各处已标明；全文在 APA 主机的运行目录 %s。缺的部分影响结论时在 summary 里写明缺什么。）\n",
			"(The material is over %dKB; %s was cut or left out, as marked where each stands; the full text is in the run directory %s on the APA host. If what is missing matters for the result, say in summary what is missing.)\n"),
			remoteBudget>>10, strings.Join(cut, domain.T("、", ", ")), runDir))
	}
	err = s.o.Store.View(ctx, func(tx *store.Tx) error {
		var note string
		note, guide = agentsmd.RemoteNote(tx, t.Project, cloneRepo, runDir)
		b.WriteString(note)
		return nil
	})
	b.WriteString(shell.Close + "\n")
	return b.String(), guide, cut, err
}

// remotePart is one part of the material in a cross-host start prompt; a part with files is a group that shares its
// allotment among them.
type remotePart struct {
	name, label, text string
	files             []remotePart
}

func (p remotePart) size() int {
	n := len(p.text)
	for _, f := range p.files {
		n += f.size()
	}
	return n
}

// remoteParts lists the top-level parts: each material section, the attached messages, and the source files as one group,
// so the budget is shared by section and many source files cannot crowd out the sections.
func remoteParts(t Task, mats []Material) []remotePart {
	var ps []remotePart
	for _, m := range mats {
		ps = append(ps, remotePart{name: m.Name, label: domain.T("资料段 "+m.Name, "Material section "+m.Name), text: m.Body})
	}
	if len(t.Files) > 0 {
		g := remotePart{}
		for _, f := range t.Files {
			g.files = append(g.files, remotePart{name: f.Name, label: domain.T("原文 "+f.Name, "Source "+f.Name), text: f.Text})
		}
		ps = append(ps, g)
	}
	return ps
}

// writeParts writes parts within budget and returns the names of the parts it cut or left out. A cut part says so in its
// heading and ends with a marker, so the reader never takes a cut part for the whole.
func writeParts(b *strings.Builder, parts []remotePart, budget int) (cut []string) {
	sizes := make([]int, len(parts))
	for i, p := range parts {
		sizes[i] = p.size()
	}
	for i, n := range share(sizes, budget) {
		p := parts[i]
		if p.files != nil {
			cut = append(cut, writeParts(b, p.files, n)...)
			continue
		}
		switch {
		case n >= len(p.text):
			b.WriteString(p.label + domain.T("：\n", ":\n") + inject.Defuse(p.text) + "\n")
		case n == 0:
			cut = append(cut, p.name)
			b.WriteString(fmt.Sprintf(domain.T("%s：已略去（全文 %d 字节）\n", "%s: left out (%d bytes in full)\n"), p.label, len(p.text)))
		default:
			cut = append(cut, p.name)
			kept := strings.ToValidUTF8(p.text[:n], "")
			b.WriteString(fmt.Sprintf(domain.T("%s（已截断：全文 %d 字节，这里只有前 %d 字节）：\n", "%s (cut: %d bytes in full, only the first %d here):\n"), p.label, len(p.text), len(kept)) +
				inject.Defuse(kept) + domain.T("…［已截断］\n", "…[cut]\n"))
		}
	}
	return cut
}

// share splits budget among parts of the given sizes: a part no larger than an even share of what is left is carried
// whole, and the larger ones share the rest evenly, so one oversized part cannot crowd out the others.
func share(sizes []int, budget int) []int {
	order := make([]int, len(sizes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return sizes[a] - sizes[b] })
	out := make([]int, len(sizes))
	for k, i := range order {
		out[i] = min(sizes[i], budget/(len(order)-k))
		budget -= out[i]
	}
	return out
}

// remoteReport is the structured report of a cross-host run (remoteSchema).
type remoteReport struct {
	Outcome   string          `json:"outcome"`
	Summary   string          `json:"summary"`
	Progress  string          `json:"progress"`
	SessionID string          `json:"session_id"`
	Spec      json.RawMessage `json:"spec"`
	Ask       *struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
		FreeText bool     `json:"free_text"`
	} `json:"ask"`
}

// reportOf takes the report from the output of a cross-host run (executors.ReportOf). When the kept tail of stdout has none
// and its head was spooled to the run directory, the full text is read from there, up to maxSpooledReport, so a report
// longer than the tail is not lost. failure says why there is no report; empty when there is one.
func reportOf(res proc.Result, runsDir string) (rep remoteReport, failure string) {
	id := res.Run.ID
	raw, ok := executors.ReportOf(res.Stdout)
	if !ok && res.StdoutDropped > 0 && len(res.StdoutFiles) > 0 {
		if res.StdoutTotal > maxSpooledReport {
			return rep, fmt.Sprintf(domain.T("跨机运行的输出共 %d 字节，末段里没有回报结构，超过 %dMiB 不再从落盘的全文里找（输出在运行目录 %s）",
				"the cross-host run wrote %d bytes of output with no report structure in its tail, and over %dMiB the full text is not searched (output in run directory %s)"),
				res.StdoutTotal, maxSpooledReport>>20, id+"/output.txt")
		}
		var full []byte
		for _, f := range res.StdoutFiles {
			b, err := os.ReadFile(filepath.Join(runsDir, id, f))
			if err != nil {
				return rep, domain.T("跨机运行的输出全文读不出来：", "the full output of the cross-host run cannot be read: ") + err.Error()
			}
			full = append(full, b...)
		}
		raw, ok = executors.ReportOf(full)
	}
	if !ok || json.Unmarshal(raw, &rep) != nil {
		return remoteReport{}, domain.T("跨机运行没有按回报结构返回结果（输出里没有含 outcome 与 summary 的 JSON 对象，输出在运行目录 "+id+"/output.txt）",
			"the cross-host run returned no report structure (no JSON object with outcome and summary in its output; output in run directory "+id+"/output.txt)")
	}
	return rep, ""
}

// remoteResult is what applyRemote did: failure is why the report did not count (empty when it was written), and final
// is true when retrying would not help: the run returned a report, but it reported blocked, the kernel refused it, or it
// lacks declared result fields (settle). Only a missing report is retried like a run that wrote nothing back.
type remoteResult struct {
	failure   string
	final     bool
	sessionID string
}

// applyRemote writes the report of a cross-host run to its target item, in the kernel's identity (§13.6): spec and the
// summary for done, then a question moved to needs_input when the run asked one. It returns the item as it is afterwards.
// Whether the result is complete is judged afterwards by the same declaration as a local run.
func (s *Service) applyRemote(ctx context.Context, run domain.Run, res proc.Result, it domain.Item) (domain.Item, remoteResult, error) {
	rep, missing := reportOf(res, s.o.RunsDir)
	switch {
	case missing != "":
		return it, remoteResult{failure: missing}, nil
	case rep.Outcome == "blocked":
		return it, remoteResult{failure: domain.T("跨机运行报告受阻：", "the cross-host run reported blocked: ") + rep.Summary, final: true, sessionID: rep.SessionID}, nil
	case rep.Outcome != "done":
		return it, remoteResult{failure: domain.T("跨机运行的回报结果是 ", "the cross-host report outcome is ") + fmt.Sprintf("%q", rep.Outcome), final: true, sessionID: rep.SessionID}, nil
	}
	upd := map[string]any{"id": it.ID, "summary": oneLine(rep.Summary), "reason": "cross-host run " + run.ID + " reported"}
	if s := bytes.TrimSpace(rep.Spec); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
		specRaw := rep.Spec
		// For goal_round, fold optional top-level progress summary into spec.milestone when milestone is absent so
		// cross-host executors record milestones consistently with local runners. Note: milestone is recorded as a
		// progress note only and does not satisfy drive mode's objective progress check (§7.3).
		if it.Kind == domain.KindGoalRound && strings.TrimSpace(rep.Progress) != "" {
			var obj map[string]any
			if json.Unmarshal(specRaw, &obj) == nil && obj != nil {
				if m, _ := obj["milestone"].(string); strings.TrimSpace(m) == "" {
					obj["milestone"] = strings.TrimSpace(rep.Progress)
					if merged, err := json.Marshal(obj); err == nil {
						specRaw = merged
					}
				}
			}
		}
		upd["spec"] = specRaw
	}
	if rep.Ask != nil {
		opts := make([]domain.AskOption, len(rep.Ask.Options))
		for i, o := range rep.Ask.Options {
			opts[i] = domain.AskOption{ID: fmt.Sprintf("o%d", i+1), Label: o}
		}
		upd["ask"] = domain.AskInput{Question: rep.Ask.Question, Options: opts, FreeText: rep.Ask.FreeText}
	}
	id := system // written for this run: the events carry its id, as a delegation fallback's do
	id.Actor.Run = run.ID
	do := func(cmd string, in any) error {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		_, err = s.o.Exec.Do(ctx, command.Request{Identity: id, Command: cmd, Input: b})
		return err
	}
	err := do("item.update", upd)
	if err == nil && rep.Ask != nil {
		err = do("item.transition", map[string]any{"id": it.ID, "to": domain.PhaseNeedsInput, "reason": "cross-host run " + run.ID + " asked the owner"})
	}
	var de *domain.Error
	if errors.As(err, &de) { // the report itself is wrong (spec against the kind's schema, a question with one option): not retried
		return it, remoteResult{failure: domain.T("跨机运行的回报被内核拒绝（", "the kernel refused the cross-host report (") + de.Error() + domain.T("）", ")"), final: true, sessionID: rep.SessionID}, nil
	}
	if err != nil {
		return it, remoteResult{sessionID: rep.SessionID}, err
	}
	err = s.o.Store.View(ctx, func(tx *store.Tx) (err error) { it, err = items.Get(tx, it.ID); return err })
	return it, remoteResult{sessionID: rep.SessionID}, err
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
