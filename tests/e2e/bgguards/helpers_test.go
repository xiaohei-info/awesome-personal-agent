//go:build e2e

package bgguards

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

const (
	harness         = "acc-bg-stub"
	harnessNoResume = "acc-bg-noresume"
	packName        = "acc-bg"
	rulePrefix      = packName + "/event_rules/"
)

// bgPack 是验收用能力包：规则初始 observe，由 Web 切到 auto。运行参数只来自规则动作与 Web 设置。
var bgPack = map[string]string{
	"pack.yaml": `name: acc-bg
version: 1.0.0
description: 验收用：后台运行约束与白名单
event_rules:
  - id: main-read
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-main]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  - id: main-edit
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-edit]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: edit, cwd: run_dir}]
  - id: main-short
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-short]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-short, access: read, cwd: run_dir}]
  - id: task-work
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-task]}
    do: [{action: start_background_run, runner: task, prompt: run-task, access: read, executor: work-host.cli, cwd: run_dir}]
  - id: task-other
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-task-other]}
    do: [{action: start_background_run, runner: task, prompt: run-task, access: read, executor: other-host.cli, cwd: run_dir}]
  - id: hang-a
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-hang]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  - id: hang-b
    mode: observe
    when: {event: item.updated, kind: task, tag_any: [acc-hang]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  - id: ro-edit
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-ro]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: edit, executor: acc-read-only, cwd: run_dir}]
  - id: reread
    mode: observe
    when: {event: item.updated, kind: task, tag_any: [acc-reread]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  - id: loop
    mode: observe
    when: {event: item.phase_changed, to_phase: open, kind: task, tag_any: [acc-loop]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  # 回执后父事项交回待验收（2026-11-29，决定 114），回环经这条接上
  - id: loop-review
    mode: observe
    when: {event: item.phase_changed, to_phase: review, kind: task, tag_any: [acc-loop]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
  - id: bgm-created
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-bgm]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: edit, cwd: run_dir}]
  - id: bgm-reopen
    mode: observe
    when: {event: item.phase_changed, to_phase: review, kind: task, tag_any: [acc-bgm]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: edit, cwd: run_dir}]
  - id: bgm-explicit
    mode: observe
    when: {event: item.created, kind: task, tag_any: [acc-explicit]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, executor: acc-bg-noresume, cwd: run_dir}]
  - id: main-again
    mode: observe
    when: {event: delegation.reported, kind: task, tag_any: [acc-chain]}
    do: [{action: start_background_run, runner: main_session, prompt: handle-item, access: read, cwd: run_dir}]
`,
	"prompts/handle-item.md": `---
run_as: main_session
timeout: 5m
---
ACCMAIN 你在处理事项 {item_id}，本人不在场。
`,
	"prompts/handle-short.md": `---
run_as: main_session
timeout: 8s
---
ACCSHORT 你在处理事项 {item_id}，本模板超时 8 秒。
`,
	"prompts/run-task.md": `---
agent: task
access: read
cwd: run_dir
timeout: 5m
---
ACCTASK 你在子事项 {item_id} 上自己完成工作，本人不在场。
`,
}

// preamble 是替身脚本的公共开头：ITEM 是本次运行的目标事项（提示词里的第一个事项 id）。
const preamble = `ITEM=$(printf '%s' "$*" | grep -o 'itm_[0-9a-f]*' | head -1)
rc() { echo $? > "$OUT/$1.rc"; }
`

type fx struct {
	*baseline.Env
	t    *testing.T
	conf string // 无头替身读取的开关文件（子进程不继承内核环境，开关只能走文件）
	out  string // 替身脚本写结果的目录
}

// setup 建环境：init、放入验收能力包、serve，再签发凭据、建项目并声明替身 harness。
func setup(t *testing.T) *fx {
	t.Helper()
	e := baseline.New(t)
	e.Init()
	for name, body := range bgPack {
		p := filepath.Join(e.Home, "packs", packName, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(body), 0o644))
	}
	e.Serve()
	f := &fx{Env: e, t: t}
	e.IssueCredentials()
	e.CreateProjects()
	f.declareHarness()
	f.webOK("PUT", "/settings/policy", `{"default_executor":"`+harness+`","main_executor":"`+harness+`"}`, 200)
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// declareHarness 声明一个包装脚本作为 harness：按开关文件决定行为——先执行 SCRIPT（以运行所属 Agent 的钥匙调 CLI：
// 声明命令以 env APA_AGENT=<声明名> 拉起包装脚本，同 herdr 声明的 --env，§17.4；内核不注入任何身份变量），
// 再交给 stub-harness 按 MODE 收尾（summary-only、hang、exit1）。
func (f *fx) declareHarness() {
	f.conf = filepath.Join(f.Root, "stub.conf")
	f.out = filepath.Join(f.Root, "out")
	must(f.t, os.MkdirAll(f.out, 0o755))
	wrapper := filepath.Join(f.Root, "acc-harness.sh")
	script := fmt.Sprintf(`#!/bin/sh
. %q
printf '%%s\n' "$@" > args.txt
env > env.txt
export APA="%s" OUT=%q
# 会话 id：每次运行各自一个；带 --resume 时沿用被续接的会话 id（与真实 harness 同行为）。
SID="sess-$(basename "$PWD")"; prev=""
for a in "$@"; do [ "$prev" = "--resume" ] && SID="$a"; prev="$a"; done
export STUB_HARNESS_SESSION_ID="$SID"
if [ -n "$LOSE_SESSION" ] && printf '%%s' "$*" | grep -q -- '--resume'; then
  echo "No session found matching $SID"; echo "No session found matching $SID" >&2; exit 1
fi
if [ -n "$SCRIPT" ]; then
  sh "$SCRIPT" "$@"
fi
export STUB_HARNESS_MODE="${MODE:-summary-only}"
[ -n "$HANG_FOR" ] && export STUB_HARNESS_HANG_FOR="$HANG_FOR"
exec %q "$@"
`, f.conf, f.Bin["apa"], f.out, f.Bin["stub-harness"])
	must(f.t, os.WriteFile(wrapper, []byte(script), 0o755))
	f.mode("summary-only", "")
	f.declare(harness, wrapper, "{prompt}", true)
	f.declare(harnessNoResume, wrapper, "{prompt}", false)
	f.AgentKey(harness)
	f.AgentKey(harnessNoResume)
}

func (f *fx) declare(name, wrapper, arg string, resume bool) {
	h := map[string]any{
		"command":     []string{"env", "APA_AGENT=" + name, wrapper, arg},
		"session":     map[string]any{"extract": "$.session_id"},
		"access":      map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}},
		"exit_codes":  map[string]any{"ok": []int{0}, "session_missing": []int{1}},
		"exit_output": map[string]any{"session_missing": []string{"No session found matching"}},
	}
	if resume {
		h["resume"] = []string{"--resume", "{session_id}"}
	}
	f.declareRaw(name, h)
}

func (f *fx) declareRaw(name string, h map[string]any) {
	f.t.Helper()
	d := map[string]any{"harness": name, "headless": h}
	if name == harness { // runner=task 规则派给 work-host.cli：选人只选执行者，它要由声明登记才拉得起（§13.6）
		for _, x := range []string{"work-host.cli", "other-host.cli"} {
			if r := f.Web("DELETE", "/v1/executors/"+x, ""); r.Code != 200 && r.Code != 404 {
				f.t.Fatalf("移除本人维护的 %s: HTTP %d %s", x, r.Code, r.Body)
			}
		}
		d["executors"] = []map[string]any{{"id": name, "kind": "external-cli"}, {"id": "work-host.cli", "kind": "external-cli"}, {"id": "other-host.cli", "kind": "external-cli"}}
	}
	b, _ := json.Marshal(d)
	if r := f.Apa(f.DEL, string(b), "declare", "-"); r.Code != 0 {
		f.t.Fatalf("apa declare %s: %d %s%s", name, r.Code, r.Stdout, r.Stderr)
	}
	f.webOK("POST", "/settings/declarations/"+name+"/1/confirm", "", 200)
}

// mode 切换替身行为：mode 为 stub-harness 的收尾模式，script 是以运行者身份执行的 shell 脚本正文（可空）。
func (f *fx) mode(mode, script string, extra ...string) {
	f.t.Helper()
	sp := ""
	if script != "" {
		sp = filepath.Join(f.Root, "script.sh")
		must(f.t, os.WriteFile(sp, []byte(script), 0o644))
	}
	body := "MODE=" + mode + "\nSCRIPT=" + sp + "\n" + strings.Join(extra, "\n") + "\n"
	must(f.t, os.WriteFile(f.conf, []byte(body), 0o644))
}

// outFile 读替身脚本写下的结果文件（不存在返回空串）。
func (f *fx) outFile(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.out, name))
	return strings.TrimSpace(string(b))
}

// notified：诊断页有一条类别码为 code、指向事项 id 的"动作没能完成"通知（2026-11-20 起没拉起、续接被拒是事件不是问题）。
func (f *fx) notified(id, code string) bool {
	f.t.Helper()
	for _, n := range f.Notices() {
		if n.Code == code && n.Item == id {
			return true
		}
	}
	return false
}

func (f *fx) webOK(method, path, body string, want int) string {
	f.t.Helper()
	r := f.Web(method, "/v1"+path, body)
	if r.Code != want {
		f.t.Fatalf("Web %s %s: HTTP %d（期望 %d）%s", method, path, r.Code, want, r.Body)
	}
	return r.Body
}

func (f *fx) apa(token string, want int, args ...string) baseline.Result {
	f.t.Helper()
	r := f.Apa(token, "", args...)
	if r.Code != want {
		f.t.Fatalf("apa %s 退出码 %d，期望 %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.Code, want, r.Stdout, r.Stderr)
	}
	return r
}

func (f *fx) auto(rules ...string) {
	f.t.Helper()
	for _, r := range rules {
		f.webOK("PATCH", "/rules/"+url.PathEscape(rulePrefix+r)+"/mode", `{"mode":"auto"}`, 200)
	}
}

func (f *fx) setMode(rule, mode string) {
	f.t.Helper()
	f.webOK("PATCH", "/rules/"+url.PathEscape(rulePrefix+rule)+"/mode", `{"mode":"`+mode+`"}`, 200)
}

// task 用 DEL 在 acc-work 建一个带 tag 的任务事项（item.created 触发验收包里对应的规则）。
func (f *fx) task(title, project string, tags ...string) string {
	f.t.Helper()
	r := f.apa(f.DEL, 0, "item", "add", "--kind", "task", "--title", title, "--phase", "open",
		"--project", f.Projects[project], "--tags", strings.Join(tags, ","))
	return idOf(f.t, r.Stdout)
}

func idOf(t *testing.T, stdout string) string {
	t.Helper()
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &m); err != nil || m.ID == "" {
		t.Fatalf("没有返回 id: %q %v", stdout, err)
	}
	return m.ID
}

type run struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Runner   string `json:"runner"`
	Launch   string `json:"launch"`
	Target   string `json:"target"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code"`
	Harness  string `json:"harness"`
	Access   string `json:"access"`
	Session  string `json:"session_id"`

	ChainDepth int `json:"chain_depth"`
	Basis      struct {
		RuleID        string `json:"rule_id"`
		PolicyVersion int    `json:"policy_version"`
	} `json:"basis"`
}

func (f *fx) runs(args ...string) []run {
	f.t.Helper()
	var out struct {
		Runs []run `json:"runs"`
	}
	r := f.apa(f.OBS, 0, append([]string{"run", "list"}, args...)...)
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
		f.t.Fatalf("apa run list 输出不是 JSON: %v\n%s", err, r.Stdout)
	}
	return out.Runs
}

func (f *fx) runsOf(target string) []run {
	f.t.Helper()
	return f.runs("--target", target)
}

type event struct {
	Seq        int64          `json:"seq"`
	Type       string         `json:"type"`
	Object     string         `json:"object"`
	Reason     string         `json:"reason"`
	ChainDepth int            `json:"chain_depth"`
	Payload    map[string]any `json:"payload"`
	Actor      struct {
		Type, Principal, Via string
	} `json:"actor"`
}

// events 取审计事件（Web 审计页的数据源）。
func (f *fx) events(object, typ string) []event {
	f.t.Helper()
	var out struct {
		Events []event `json:"events"`
	}
	path := "/audit/events?limit=500"
	if object != "" {
		path += "&object=" + url.QueryEscape(object)
	}
	if typ != "" {
		path += "&type=" + url.QueryEscape(typ)
	}
	must(f.t, json.Unmarshal([]byte(f.webOK("GET", path, "", 200)), &out))
	return out.Events
}

func (f *fx) item(id string) map[string]any {
	f.t.Helper()
	var out struct {
		Item map[string]any `json:"item"`
	}
	must(f.t, json.Unmarshal([]byte(f.apa(f.OBS, 0, "item", "show", id, "--full").Stdout), &out))
	return out.Item
}

func (f *fx) phase(id string) string { s, _ := f.item(id)["phase"].(string); return s }

func (f *fx) waitFor(what string, d time.Duration, cond func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			f.t.Fatalf("等待超时（%v）：%s", d, what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// settled 等待目标事项上的运行全部结束并返回它们（至少 n 个）。
func (f *fx) settled(target string, n int) []run {
	f.t.Helper()
	var rs []run
	f.waitFor("事项 "+target+" 的运行结束", 40*time.Second, func() bool {
		rs = f.runsOf(target)
		if len(rs) < n {
			return false
		}
		for _, r := range rs {
			if r.State == "queued" || r.State == "running" {
				return false
			}
		}
		return true
	})
	return rs
}

// settledFinal 在 settled 之外再等每个 Run 的 run.finished（background）Event：
// Run 置终态与事项转 needs_input 是两步，run.finished 最后才追加，只等 Run 终态会读到 open。
func (f *fx) settledFinal(target string, n int) []run {
	f.t.Helper()
	rs := f.settled(target, n)
	f.waitFor("事项 "+target+" 的 run.finished", 20*time.Second, func() bool {
		fin := map[any]bool{}
		for _, e := range f.events(target, "run.finished") {
			if e.Payload["category"] == "background" {
				fin[e.Payload["run_id"]] = true
			}
		}
		for _, r := range rs {
			if !fin[r.ID] {
				return false
			}
		}
		return true
	})
	return rs
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v，期望 %v", what, got, want)
	}
}

// step 运行一个验收动作；子测试期间 fx 与环境脚本的致命错误记在该子测试上。
func (f *fx) step(name string, fn func(t *testing.T)) {
	parent := f.t
	ok := parent.Run(name, func(t *testing.T) {
		f.t, f.Env.T = t, t
		defer func() { f.t, f.Env.T = parent, parent }()
		fn(t)
	})
	// 默认遵守验收顺序：前一步未通过，后续不得开始。APA_E2E_KEEPGOING=1 只用于一次列全所有失败项。
	if !ok && os.Getenv("APA_E2E_KEEPGOING") == "" {
		parent.Fatalf("%s 未通过，后续流程不得开始", name)
	}
}
func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// idFrom 取文本里第一个事项 id。
func idFrom(s string) string {
	i := strings.Index(s, "itm_")
	if i < 0 {
		return ""
	}
	j := i + 4
	for j < len(s) && strings.IndexByte("0123456789abcdef", s[j]) >= 0 {
		j++
	}
	return s[i:j]
}

// listAssignee 列出指派给某执行者的事项 id。
func (f *fx) listAssignee(assignee string) []string {
	f.t.Helper()
	var out struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	must(f.t, json.Unmarshal([]byte(f.apa(f.OBS, 0, "item", "list", "--assignee", assignee, "--full", "--limit", "200").Stdout), &out))
	var ids []string
	for _, i := range out.Items {
		ids = append(ids, i.ID)
	}
	return ids
}

func (f *fx) projectNamed(name string) bool {
	f.t.Helper()
	return strings.Contains(f.apa(f.OBS, 0, "project", "list").Stdout, `"`+name+`"`)
}

// sessionOf 是内核记在事项上的该运行的会话 id：运行结束时按 stdout 末段摘要写进 run.finished 事件（apa why 以 DEL 读取）。
func (f *fx) sessionOf(item, runID string) string {
	f.t.Helper()
	var out struct {
		Steps []struct {
			Type  string `json:"type"`
			Actor struct {
				Run string `json:"run"`
			} `json:"actor"`
			Payload struct {
				Session string `json:"session_id"`
			} `json:"payload"`
		} `json:"steps"`
	}
	must(f.t, json.Unmarshal([]byte(f.apa(f.DEL, 0, "why", item).Stdout), &out))
	for _, s := range out.Steps {
		if s.Type == "run.finished" && s.Actor.Run == runID {
			return s.Payload.Session
		}
	}
	return ""
}
