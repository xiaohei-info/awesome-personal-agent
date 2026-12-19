// Package executors 是执行者名录与无头运行声明的唯一写入模块（设计 §6.17、§7.5、§14.12、附录 A.2）。
//
// 名录由宿主在第一次委派时随 delegate.create 登记（Enroll），身份字段（harness、kind、host）登记即固定；
// 旧插件的声明里的执行者在本人确认后并入名录，不删除已登记的条目。内核只把名录与声明当数据存取，
// 不执行其中任何命令，句柄只校验结构（handle.go），不解释。
//
// 声明文档用 JSON（YAML 的子集）。shortcut: 仓库没有 YAML 依赖，需要 YAML 文件时在 CLI 侧转换。
package executors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 执行者种类（§6.17）。
const (
	KindNativeSubagent = "native-subagent"
	KindExternalCLI    = "external-cli"
	KindRemoteAgent    = "remote-agent"
	KindHuman          = "human"
)

// MaxEntries 是名录条目上限：宿主把每个子 agent 实例都登记成执行者时在这里被拦下（§6.17）。
const MaxEntries = 256

// 声明状态：待确认 → 生效；被本人拒绝；被同 harness 的新声明取代；生效后被本人停用（停用 → 重新启用回到待确认，§14.12）。
const (
	StatePending    = "pending"
	StateActive     = "active"
	StateRejected   = "rejected"
	StateSuperseded = "superseded"
	StateDisabled   = "disabled"
)

// Executor 是声明（旧插件）与本人维护时的一项。Host 是自报字段，内核不校验进程实际所在。
type Executor struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Scenarios []string `json:"scenarios,omitempty"`
	Host      string   `json:"host,omitempty"`
	// Label 与 Handle 是声明里给这个执行者的显示名与定位信息（与随委派登记的同义，§6.17）；
	// 声明的 executor_args 从 Handle 取值拼到命令后（附录 A.2）。
	Label  string          `json:"label,omitempty"`
	Handle json.RawMessage `json:"handle,omitempty"`
}

// Entry 是名录里的一条：Harness 是登记者（为空是本人维护的旧条目），Label 与 Handle 由登记的插件给出，
// CreatedAt 是首次登记的时间（旧条目没有）。
type Entry struct {
	Executor
	Harness   string     `json:"harness,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// Overrides 是本人在设置页给这个执行者定的可覆盖参数默认值（如默认模型），只能取声明列出的值（附录 A.2）。
	Overrides map[string]string `json:"overrides,omitempty"`
}

// Session 的 Assign 与 Extract 二选一。
type Session struct {
	Assign  []string `json:"assign,omitempty"`
	Extract string   `json:"extract,omitempty"`
}

// ReportStdout is the headless.report value for an executor whose turn result comes from stdout alone (§11.5).
const ReportStdout = "stdout"

// Headless 是无头运行声明（A.2）。Command 是命令模板，只作数据保存。
type Headless struct {
	Command   []string `json:"command"`
	Output    []string `json:"output,omitempty"`
	FinalText string   `json:"final_text,omitempty"`
	// Report, when set to ReportStdout ("stdout"), declares that flow turn results are taken only from stdout
	// (session may be omitted; missing or refused results record no_result instead of starting a supplementary turn).
	Report  string              `json:"report,omitempty"`
	Usage   *UsageSource        `json:"usage,omitempty"`
	Session Session             `json:"session"`
	Resume  []string            `json:"resume,omitempty"`
	Access  map[string][]string `json:"access"`
	// NoPersona 是本人没开"后台运行带人格和记忆"时追加的标志（附录 A.2）；未声明表示这个宿主不区分。
	NoPersona []string `json:"no_persona,omitempty"`
	// Effort 是带思考强度的标志，其中的 {effort} 换成设置里的"后台 Agent 运行"一项；未声明表示这个宿主不区分。
	Effort []string `json:"effort,omitempty"`
	// Cancel 是停掉这次运行在执行者那边所起会话的命令（附录 A.2）：运行超时、失败或内核重启时没了进程，
	// 外呼调用器各调一次；内核杀掉的只是本机的进程，执行者在别处起的会话要靠它停。
	Cancel *Cancel `json:"cancel,omitempty"`
	// Await 是按句柄续等的命令（附录 A.2）：执行者那边的会话不随本机进程结束（如由别的守护进程拉起）时声明。
	// 内核关停时只杀本机进程、不判失败、不调 Cancel；重启后在同一个 Run 上改跑它，等到对方结束并像原命令一样输出结果，
	// 时限仍从首次拉起算；对方已不在时它以非零退出，按失败落账。写法同 Cancel。
	Await *Cancel `json:"await,omitempty"`
	// Steer 是给在跑的这次运行递一段话的命令（附录 A.2，可选）：本人或 Agent 在讨论里给正在跑的执行者追加要求时，外呼调用器调一次。
	// Command 里除 {run_id}、{session_id} 外必须有 {text}（递的正文，作为一个参数原样交出）；只通知、不等对方答复，
	// 以零退出为送达。没声明的执行者不能递话，界面不给入口。写法同 Cancel。
	Steer *Cancel `json:"steer,omitempty"`
	// Check 是按句柄核对这个宿主自己派出（没有 APA 运行）、仍在跟的派活还在不在跑的命令（附录 A.2，可选，§6.17）：
	// Command 里有 {handle}（这条委派记录的句柄 JSON，作为一个参数原样交出）或 {session_id}；不带执行者参数。
	// 零退出表示还在跑，exit_codes.gone 表示对方那边已结束或已不在，其余退出（含 unreachable）表示这次核对不出。
	Check *Cancel `json:"check,omitempty"`
	// Inspect 是回读这次运行实际模型与思考档的命令（附录 A.2，可选）：拉起后外呼调用器调它，stdout 是一个 JSON 对象，
	// Model、Thinking 是其中的 $.字段 路径；回读到的值记到运行快照上（出处"执行者回报"）。写法同 Cancel。
	Inspect *Inspect `json:"inspect,omitempty"`
	// RemoteArgs 只在执行者不在 APA 主机上时追加：那样的运行不发运行凭据，回报走结构化输出（§13.6）。
	RemoteArgs []string         `json:"remote_args,omitempty"`
	ExitCodes  map[string][]int `json:"exit_codes,omitempty"`
	// ExitOutput 收窄 exit_codes 的同名语义：声明后，还要求 stdout 或 stderr 含其中任一片段（附录 A.2）。
	ExitOutput map[string][]string `json:"exit_output,omitempty"`
	// CapacityReset declares where to extract a quota/rate-limit reset time from a failed run's stdout or stderr
	// (Appendix A.2, §7.3 G5). Used only when exit_codes.capacity (and optional exit_output.capacity) matches.
	CapacityReset *CapacityReset `json:"capacity_reset,omitempty"`
	// Tools 与 ToolNotes 只供界面展示每一档给 Agent 的工具（附录 A.2），内核不解释。
	Tools     map[string][]Label `json:"tools,omitempty"`
	ToolNotes map[string]Label   `json:"tool_notes,omitempty"`
}

// UsageSource 声明一次无头运行的 token 用量从哪读（附录 A.2）。取到的值只算本次运行，续接时不含此前运行。
// File 非空时读运行目录里的这个 JSON 文件，否则读 stdout 里最后一个带 input 与 output 字段的 JSON 行（Event 非空时只看
// type 等于它的行）。其余各项是对象里的字段路径。
type UsageSource struct {
	File       string `json:"file,omitempty"`
	Event      string `json:"event,omitempty"`
	Input      string `json:"input"`
	Output     string `json:"output"`
	CacheRead  string `json:"cache_read,omitempty"`
	CacheWrite string `json:"cache_write,omitempty"`
	Model      string `json:"model,omitempty"`
	// InputExcludesCache 表示 input 不含缓存读写，内核把两项加进输入。
	InputExcludesCache bool `json:"input_excludes_cache,omitempty"`
}

// RunUsage 是一次运行回报的用量；Input 含缓存读写，Model 可空。
type RunUsage struct {
	Input, Output, CacheRead, CacheWrite int64
	Model                                string
}

// Parse 从用量内容（File 的全文，或 stdout 末段）取用量；没有可用的对象，或输入输出全是 0（一次请求都没成）时 ok 为假。
func (s UsageSource) Parse(data []byte) (RunUsage, bool) {
	if s.File != "" {
		return s.from(data)
	}
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if u, ok := s.from(lines[i]); ok {
			return u, true
		}
	}
	return RunUsage{}, false
}

func (s UsageSource) from(data []byte) (u RunUsage, ok bool) {
	var obj map[string]any
	if json.Unmarshal(bytes.TrimSpace(data), &obj) != nil || (s.Event != "" && obj["type"] != s.Event) {
		return u, false
	}
	in, iok := jsonCount(obj, s.Input)
	out, ook := jsonCount(obj, s.Output)
	if !iok || !ook {
		return u, false
	}
	u.Input, u.Output = in, out
	u.CacheRead, _ = jsonCount(obj, s.CacheRead)
	u.CacheWrite, _ = jsonCount(obj, s.CacheWrite)
	u.Model, _ = extractJSONPath(obj, []string{s.Model})
	if s.InputExcludesCache {
		u.Input += u.CacheRead + u.CacheWrite
	}
	return u, u.Input > 0 || u.Output > 0
}

func (s UsageSource) validate() error {
	if s.File != "" && (s.File != filepath.Base(s.File) || s.File == "." || s.File == "..") {
		return invalid("headless.usage.file must be a plain file name in the run directory")
	}
	if s.File != "" && s.Event != "" {
		return invalid("headless.usage.event only applies to stdout, not to usage.file")
	}
	if !validJSONPath(s.Input) || !validJSONPath(s.Output) {
		return invalid("headless.usage needs input and output as $.field paths")
	}
	for _, p := range []string{s.CacheRead, s.CacheWrite, s.Model} {
		if p != "" && !validJSONPath(p) {
			return invalid("headless.usage cache_read, cache_write and model must be $.field paths")
		}
	}
	return nil
}

// CapacityReset declares how to extract a quota or rate-limit reset time from stdout or stderr (Appendix A.2, §7.3 G5).
// Event, when non-empty, limits matching JSON objects to those with type == Event.
// At is a $.field path yielding an RFC3339 timestamp string or positive Unix seconds; AfterSec is a $.field path
// yielding a positive number of seconds from now. At least one of At or AfterSec is required.
type CapacityReset struct {
	Event    string `json:"event,omitempty"`
	At       string `json:"at,omitempty"`
	AfterSec string `json:"after_sec,omitempty"`
}

func (c CapacityReset) validate() error {
	if c.At == "" && c.AfterSec == "" {
		return invalid("headless.capacity_reset needs at least one of at or after_sec as $.field paths")
	}
	if c.At != "" && !validJSONPath(c.At) {
		return invalid("headless.capacity_reset.at must be a $.field path")
	}
	if c.AfterSec != "" && !validJSONPath(c.AfterSec) {
		return invalid("headless.capacity_reset.after_sec must be a $.field path")
	}
	return nil
}

func (c CapacityReset) parse(data []byte, now time.Time) (time.Time, bool) {
	if t, ok := c.from(data, now); ok {
		return t, true
	}
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if t, ok := c.from(lines[i], now); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// maxCapacityResetHorizon bounds parsed capacity reset times: values at/before now or more than 30 days ahead
// (e.g. millisecond timestamps misread as seconds or huge after_sec values that overflow time.Duration) are rejected.
const maxCapacityResetHorizon = 30 * 24 * time.Hour

func (c CapacityReset) from(data []byte, now time.Time) (time.Time, bool) {
	b := bytes.TrimSpace(data)
	if len(b) == 0 || b[0] != '{' {
		return time.Time{}, false
	}
	var obj map[string]any
	if json.Unmarshal(b, &obj) != nil || (c.Event != "" && obj["type"] != c.Event) {
		return time.Time{}, false
	}
	maxAt := now.Add(maxCapacityResetHorizon)
	if c.At != "" {
		if v, ok := jsonValue(obj, c.At); ok {
			switch x := v.(type) {
			case string:
				if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(x)); err == nil && !t.IsZero() {
					u := t.UTC()
					if u.After(now) && !u.After(maxAt) {
						return u, true
					}
				}
			case float64:
				if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= float64(now.Unix()) && x <= float64(maxAt.Unix()) {
					u := time.Unix(int64(x), 0).UTC()
					if u.After(now) && !u.After(maxAt) {
						return u, true
					}
				}
			}
		}
	}
	if c.AfterSec != "" {
		if v, ok := jsonValue(obj, c.AfterSec); ok {
			if n, ok := v.(float64); ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n > 0 && n <= maxCapacityResetHorizon.Seconds() {
				if d := time.Duration(n * float64(time.Second)); d > 0 {
					return now.Add(d).UTC(), true
				}
			}
		}
	}
	return time.Time{}, false
}

// jsonValue walks a $.a.b path in obj and returns the raw JSON value.
func jsonValue(obj map[string]any, path string) (any, bool) {
	rest, ok := strings.CutPrefix(path, "$.")
	if !ok {
		return nil, false
	}
	var cur any = obj
	for _, seg := range strings.Split(rest, ".") {
		m, isMap := cur.(map[string]any)
		if !isMap {
			return nil, false
		}
		cur, ok = m[seg]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// jsonCount 取 $.a.b 路径上的非负整数。
func jsonCount(obj map[string]any, path string) (int64, bool) {
	v, ok := jsonValue(obj, path)
	if !ok {
		return 0, false
	}
	n, ok := v.(float64)
	return int64(n), ok && n >= 0
}

// Label 是中英各一份的显示文字。
type Label struct {
	Zh string `json:"zh"`
	En string `json:"en"`
}

func (l Label) valid() bool { return strings.TrimSpace(l.Zh) != "" && strings.TrimSpace(l.En) != "" }

// exit_codes 里内核据以重试与判中断的语义键（附录 A.2）：unreachable 用于拉起与续等命令，gone、not_started 只用于续等命令，
// capacity 在结算处与可选的 exit_output.capacity 一起用于识别配额/限流故障（§7.3 G5）。
const (
	ExitUnreachable    = "unreachable"     // 执行者那边暂时连不上（守护进程不可达、超时、空输出）
	ExitGone           = "gone"            // 这次运行起的会话已不在（进程没了）
	ExitNotStarted     = "not_started"     // 找不到这次运行起的会话（没起来）
	ExitSessionMissing = "session_missing" // 续接的会话已不在或参数与原会话不符
	ExitCapacity       = "capacity"        // 执行者遇到配额或限流
)

// RetryAfter extracts the declared quota/rate-limit reset time from stdout or stderr using headless.capacity_reset
// (Appendix A.2, §7.3 G5). Returns false when capacity_reset is unset or no valid reset time is present.
func (h Headless) RetryAfter(stdout, stderr []byte, now time.Time) (time.Time, bool) {
	if h.CapacityReset == nil {
		return time.Time{}, false
	}
	if t, ok := h.CapacityReset.parse(stdout, now); ok {
		return t, true
	}
	return h.CapacityReset.parse(stderr, now)
}

// Means 判断一次运行的退出是否符合声明里 key 的语义：退出码在 exit_codes[key] 里，
// 且声明了 exit_output[key] 时 stdout 或 stderr 含其中任一片段（区分分享同一退出码的失败）。
func (h Headless) Means(key string, code int, stdout, stderr []byte) bool {
	if !slices.Contains(h.ExitCodes[key], code) {
		return false
	}
	marks, ok := h.ExitOutput[key]
	if !ok {
		return true
	}
	for _, m := range marks {
		if bytes.Contains(stdout, []byte(m)) || bytes.Contains(stderr, []byte(m)) {
			return true
		}
	}
	return false
}

// StructuredOutput 报告声明的 output 参数或 final_text 是否表示结构化（JSON / JSONL）输出。
func (h Headless) StructuredOutput() bool {
	if h.FinalText != "" {
		return true
	}
	for _, a := range h.Output {
		if strings.Contains(strings.ToLower(a), "json") {
			return true
		}
	}
	return false
}

// ExtractFinalText 按执行器声明从无头运行的 stdout 提取最终助手文本（附录 A.2）。
// 声明了 FinalText 或结构化输出，或 stdout 本身为 JSONL 事件流时，只提取最终结果或助手文本事件，
// 过滤工具调用、工具返回、系统事件与非 JSON 运行日志；提取不到时返回空串，绝不把原始结构化日志泄给下游。
func (h Headless) ExtractFinalText(stdout []byte) string {
	raw := strings.TrimSpace(string(stdout))
	if raw == "" {
		return ""
	}
	paths := []string{"$.text", "$.result"}
	if h.FinalText != "" {
		paths = []string{h.FinalText}
	}
	structured := h.StructuredOutput()
	var (
		hasJSONEvent bool
		finalText    string
		hasFinal     bool
		chunks       []string
	)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		typ, _ := obj["type"].(string)
		if typ != "" {
			hasJSONEvent = true
		} else if !structured {
			continue
		}
		switch typ {
		case "result", "final", "":
			if s, ok := extractJSONPath(obj, paths); ok && s != "" {
				finalText = s
				hasFinal = true
			}
		case "text", "assistant":
			if s, ok := extractJSONPath(obj, paths); ok && s != "" {
				chunks = append(chunks, s)
			}
		default:
			// system / init / tool_use / tool_result / tool_call / thinking / error 等非最终助手文本事件一律过滤
		}
	}
	if structured || hasJSONEvent {
		if hasFinal {
			return strings.TrimSpace(finalText)
		}
		return strings.TrimSpace(strings.Join(chunks, ""))
	}
	return raw
}

// ExtractSession 按声明的 session.extract 从运行的 stdout 取会话 id：整段是一个 JSON 对象时从它取，否则从最后一个能取到的 JSON 行取。
func ExtractSession(path string, stdout []byte) string {
	if path == "" {
		return ""
	}
	get := func(b []byte) string {
		var obj map[string]any
		if json.Unmarshal(bytes.TrimSpace(b), &obj) != nil {
			return ""
		}
		s, _ := extractJSONPath(obj, []string{path})
		return s
	}
	if s := get(stdout); s != "" {
		return s
	}
	lines := bytes.Split(stdout, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if s := get(lines[i]); s != "" {
			return s
		}
	}
	return ""
}

func validJSONPath(p string) bool {
	if !strings.HasPrefix(p, "$.") || len(p) <= 2 {
		return false
	}
	for _, seg := range strings.Split(p[2:], ".") {
		if seg == "" {
			return false
		}
	}
	return true
}

func extractJSONPath(obj map[string]any, paths []string) (string, bool) {
	for _, p := range paths {
		if !strings.HasPrefix(p, "$.") {
			continue
		}
		var cur any = obj
		ok := true
		for _, seg := range strings.Split(p[2:], ".") {
			m, isMap := cur.(map[string]any)
			if !isMap {
				ok = false
				break
			}
			cur, ok = m[seg]
			if !ok {
				break
			}
		}
		if ok {
			if s, isStr := cur.(string); isStr {
				return s, true
			}
		}
	}
	return "", false
}

// MainSession 声明以 Agent 本人身份运行时能怎么拉起（§13.6、附录 A.2）：无头运行必有；Wake 为真表示 Agent 侧装了唤醒插件，
// 也能在真实主会话里接着做。用哪种由本人在 Web 选（策略的 main_session_launch），不在声明里。
// Launch 是旧声明的单值：wake 视为支持唤醒，并作为本人没选时的初始值；headless 或空不表达任何选择。
// WakeMissing 是插件按实际启用情况判定的、唤醒还缺的项（显示文字与打开方法），只供界面与自检展示，内核不解释。
type MainSession struct {
	Wake        bool      `json:"wake,omitempty"`
	Launch      string    `json:"launch,omitempty"`
	Args        []string  `json:"args,omitempty"`
	WakeMissing []WakeGap `json:"wake_missing,omitempty"`
}

// WakeGap 是唤醒缺的一项：一句产品语言的说明，加怎么打开。
type WakeGap struct {
	Label
	How Label `json:"how"`
}

// CanWake：声明支持唤醒（新字段 wake，或旧声明 launch: wake）。
func (m *MainSession) CanWake() bool { return m != nil && (m.Wake || m.Launch == "wake") }

// Initial 是旧声明 launch: wake 留下的初始选择；其余为空。
func (m *MainSession) Initial() string {
	if m != nil && m.Launch == "wake" {
		return "wake"
	}
	return ""
}

// Cancel 是取消命令：Command 里可用 {run_id} 与 {session_id}，ExecutorArgs 列出要追加的执行者参数（executor_args 的键）。
type Cancel struct {
	Command      []string `json:"command"`
	ExecutorArgs []string `json:"executor_args,omitempty"`
}

// Inspect is the readback/probe command: command and executor args like Cancel, plus $.field paths in stdout JSON
// for model, thinking, last_activity_at, and optional last_action (at least one of model, thinking, last_activity_at).
type Inspect struct {
	Cancel
	Model          string `json:"model,omitempty"`
	Thinking       string `json:"thinking,omitempty"`
	LastActivityAt string `json:"last_activity_at,omitempty"`
	LastAction     string `json:"last_action,omitempty"`
}

// Declaration 是 `apa declare` 提交或主机配置文件登记的整份声明。
type Declaration struct {
	// InstanceOptions 是已取消（2026-11-28）的 Agent 卡字段说明：只读兼容，旧插件仍可提交，内核不再用它拼参数；
	// 模型等按执行者换的值写成 overrides（附录 A.2）。v0.2.0 之后第一个版本不再接受。
	InstanceOptions *InstanceOptions `json:"instance_options,omitempty"`
	// Base 非空表示这是同一程序隔离另写的一份声明（自己一张权限卡，§14.5）：值是所属程序，运行记录的 harness 记它，
	// 该程序的钥匙按 agent_id 绑到这份声明。只由执行者统一切换写（§16.5），提交的声明不能带。
	Base string `json:"base,omitempty"`
	// ExecutorArgs 是执行者级参数：键是执行者句柄里的字段，值是 [标志, "{键}"]，句柄里有这个字段才追加（附录 A.2）。
	// 同一份声明因此能承载多个执行者，共用一张权限卡。
	ExecutorArgs map[string][]string `json:"executor_args,omitempty"`
	// Overrides 是可覆盖参数（如模型、思考档）：写法同 executor_args，另列出允许的取值；
	// 本人给执行者定的默认值与单次委派的覆盖都只能取这里列出的值（附录 A.2）。
	Overrides   map[string]Override `json:"overrides,omitempty"`
	Harness     string              `json:"harness"`
	Name        *Label              `json:"name,omitempty"` // 界面称呼这个 Agent 的名字（附录 A.2）
	Headless    *Headless           `json:"headless,omitempty"`
	MainSession *MainSession        `json:"main_session,omitempty"`
	Executors   []Executor          `json:"executors,omitempty"`
	Selfcheck   *Selfcheck          `json:"selfcheck,omitempty"`
	// ConversationExport is the harness's conversation exporter (Appendix A.2). Once the declaration is confirmed, APA
	// automatically registers and enables it as a script source if no source already runs it (§9.3).
	ConversationExport *ConversationExport `json:"conversation_export,omitempty"`
}

// ConversationExport 声明一个对话导出器：读宿主会话库、输出 conversation.window 的来源程序（§9.2、§9.3）。只作数据保存，
// 内核不执行它；本人在 Web 开启时，内核按它登记一个自定义脚本来源，处理方式为每日回看。
type ConversationExport struct {
	// Command 是来源命令，与自定义脚本来源的 command 同一写法（按空白切分）；写稳定的程序名，不写版本目录，声明跨版本才不变。
	Command     string `json:"command"`
	Schedule    string `json:"schedule,omitempty"` // 周期，空为 DefaultExportSchedule
	Name        *Label `json:"name,omitempty"`     // 来源的显示名，空时用声明的名字
	Description *Label `json:"description,omitempty"`
}

// DefaultExportSchedule 是导出器没写周期时的周期。
const DefaultExportSchedule = "1h"

// Every 是导出器的周期。
func (c ConversationExport) Every() string {
	if c.Schedule == "" {
		return DefaultExportSchedule
	}
	return c.Schedule
}

// exportHarnessRe：带导出器的声明，harness 要能直接拼进来源 id（ExportSourceID 合乎来源 id 的写法）。
var exportHarnessRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,45}$`)

// ExportSourceID 是 harness 的导出器开启后登记的来源 id。
func ExportSourceID(harness string) string { return "src_" + harness + "_conversations" }

func (c ConversationExport) validate(harness string) error {
	if !exportHarnessRe.MatchString(harness) {
		return invalid("conversation_export needs a harness of lowercase letters, digits, - and _ (at most 46)")
	}
	if c.Command == "" || strings.Join(strings.Fields(c.Command), " ") != c.Command {
		return invalid("conversation_export.command must be a program and its arguments separated by single spaces")
	}
	if c.Schedule != "" {
		if d, err := time.ParseDuration(c.Schedule); err != nil || d < time.Second {
			return invalid("conversation_export.schedule must be a duration of at least 1s, e.g. 1h")
		}
	}
	if c.Name != nil && !c.Name.valid() || c.Description != nil && !c.Description.valid() {
		return invalid("conversation_export.name and description need both zh and en")
	}
	return nil
}

// DisplayName 是声明给人看的名字：声明里部署语言的那个名字，没有时为 harness。
func (d Declaration) DisplayName() string {
	if d.Name != nil {
		return domain.T(d.Name.Zh, d.Name.En)
	}
	return d.Harness
}

// Selfcheck 是插件的自检命令（A.1、A.2）：只作数据保存，由 `apa doctor` 在 APA 主机上执行，内核不执行。
type Selfcheck struct {
	Command []string `json:"command"`
}

// Record 是一份存下来的声明及其状态。
type Record struct {
	Harness     string      `json:"harness"`
	Rev         int64       `json:"rev"`
	State       string      `json:"state"`
	Declaration Declaration `json:"declaration"`
}

// Module 是本模块在存储层登记的迁移。entry.harness 为空表示本人维护的项。
var Module = store.Module{Name: "executors", Migrations: []store.Migration{{
	Version: 1, Name: "create-entry-and-declaration",
	SQL: `CREATE TABLE executors_entry (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	scenarios TEXT NOT NULL,
	host TEXT NOT NULL,
	harness TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE executors_declaration (
	harness TEXT NOT NULL,
	rev INTEGER NOT NULL,
	doc TEXT NOT NULL,
	state TEXT NOT NULL,
	PRIMARY KEY (harness, rev)
) WITHOUT ROWID;`,
}, {
	// 账本结构版本 5（§6.17）：宿主登记的显示名、句柄与首次登记时间。只增列，已有条目取空值。
	Version: 2, Ledger: 5, Name: "ledger-v5-executor-enroll",
	SQL: `ALTER TABLE executors_entry ADD COLUMN label TEXT NOT NULL DEFAULT '';
ALTER TABLE executors_entry ADD COLUMN handle TEXT NOT NULL DEFAULT '';
ALTER TABLE executors_entry ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0;`,
}, {
	Version: 3, Ledger: 9, Name: "agent-cards", SQL: `CREATE TABLE executors_agent (id TEXT PRIMARY KEY, harness TEXT NOT NULL, name TEXT NOT NULL, options TEXT NOT NULL, enabled INTEGER NOT NULL, rev INTEGER NOT NULL) WITHOUT ROWID;`,
}, {
	// 账本结构版本 14（附录 A.2）：本人给执行者定的可覆盖参数默认值。只增列，已有条目为空（不传参，行为不变）。
	Version: 4, Ledger: 14, Name: "ledger-v14-executor-overrides",
	SQL: `ALTER TABLE executors_entry ADD COLUMN overrides TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 18（§16.5，17 归讨论里的 @）："谁来干活"统一为执行者。legacy_agent 记执行者统一切换时由哪个旧 Agent
	// （卡 id 或 legacy:<程序>）换来，切换前入队、可续接的运行据它找回执行者；其余条目为空。只增列。
	// executors_agent（旧 Agent 卡）保留只读，不再写；数据的换算由启动时的一次性切换做（cli/serve 的 switchExecutors），
	// 旧程序打不开切换过的账本（回退要用升级前的备份）。
	Version: 5, Ledger: 18, Name: "ledger-v18-executor-unify",
	SQL: `ALTER TABLE executors_entry ADD COLUMN legacy_agent TEXT NOT NULL DEFAULT '';`,
}}}

func invalid(format string, a ...any) error {
	return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf(format, a...), "fix the declaration and retry")
}

func conflict(format string, a ...any) error {
	return domain.NewError(domain.CodeConflict, fmt.Sprintf(format, a...), "remove the existing entry first, or use another id")
}

func notFound(what string) error {
	return domain.NewError(domain.CodeNotFound, what+" not found", "list first and retry")
}

// decode 严格解码：未知字段、多余内容一律拒绝。
func decode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("malformed JSON: %v", err)
	}
	if d.More() {
		return invalid("trailing content after JSON document")
	}
	return nil
}

// ParseDeclaration 解析并校验一份声明（A.2、§6.13）。
func ParseDeclaration(data []byte) (Declaration, error) {
	var d Declaration
	var probe struct {
		Headless map[string]json.RawMessage `json:"headless"`
	}
	if json.Unmarshal(data, &probe) == nil && probe.Headless["credential"] != nil {
		return Declaration{}, invalid("headless.credential is no longer supported: APA does not hand a credential to runs; the run uses the Agent's own key")
	}
	if err := decode(data, &d); err != nil {
		return Declaration{}, err
	}
	if o := d.InstanceOptions; o != nil && len(o.Fields)+len(o.Args)+len(o.Env)+len(o.Cwd) == 0 {
		d.InstanceOptions = nil
	}
	if d.Base != "" {
		return Declaration{}, invalid("base is written only by APA's executor switch; declare the program itself")
	}
	return d, d.validate()
}

func (d Declaration) validate() error {
	if err := d.InstanceOptions.validate(); err != nil {
		return err
	}
	if err := d.validateArgs(); err != nil {
		return err
	}
	if d.Harness == "" || strings.ContainsAny(d.Harness, " \t\r\n") {
		return invalid("harness is required and must not contain whitespace")
	}
	if d.Name != nil && !d.Name.valid() {
		return invalid("name needs both zh and en")
	}
	if sc := d.Selfcheck; sc != nil {
		if len(sc.Command) == 0 || slices.Contains(sc.Command, "") {
			return invalid("selfcheck.command must list non-empty argv elements")
		}
	}
	if d.Headless == nil && len(d.Executors) == 0 {
		return invalid("declaration needs headless and/or executors")
	}
	if c := d.ConversationExport; c != nil {
		if err := c.validate(d.Harness); err != nil {
			return err
		}
	}
	if d.Headless != nil {
		if err := d.Headless.validate(); err != nil {
			return err
		}
	} else if d.MainSession != nil {
		return invalid("main_session needs a headless declaration")
	}
	if m := d.MainSession; m != nil && m.Launch != "" && m.Launch != "headless" && m.Launch != "wake" {
		return invalid("main_session.launch must be headless or wake")
	}
	if m := d.MainSession; m != nil && len(m.WakeMissing) > 0 {
		if m.CanWake() {
			return invalid("main_session.wake_missing is only for a declaration that cannot wake")
		}
		for _, g := range m.WakeMissing {
			if !g.valid() || !g.How.valid() {
				return invalid("main_session.wake_missing: each item needs zh, en and how {zh, en}")
			}
		}
	}
	seen := map[string]bool{}
	for i := range d.Executors {
		e := &d.Executors[i]
		if err := e.validate(); err != nil {
			return err
		}
		h, err := ValidateHandle("executors."+e.ID+".handle", e.Handle)
		if err != nil {
			return err
		}
		e.Handle = h
		if err := CheckValue("executors."+e.ID+".label", e.Label, 80); err != nil {
			return err
		}
		if seen[e.ID] {
			return invalid("duplicate executor id %q", e.ID)
		}
		seen[e.ID] = true
	}
	return nil
}

func (e Executor) validate() error {
	if e.ID == "" || strings.ContainsAny(e.ID, " \t\r\n") {
		return invalid("executor id is required and must not contain whitespace")
	}
	if !validKind(e.Kind) {
		return invalid("executor %q: kind must be native-subagent, external-cli, remote-agent or human", e.ID)
	}
	for _, s := range e.Scenarios {
		if s == "" {
			return invalid("executor %q: empty scenario", e.ID)
		}
	}
	return nil
}

var (
	// 命令模板的占位符：{report_schema} 是内核写进运行目录的回报结构（JSON Schema）的路径，{turn_input} 是回合结构化输入文件
	// turn-input.json 的路径，{run_id} 是这次运行的 id；内核不经命令模板交任何身份或凭据（§14.2）。
	// {item_id} (the item the run works on), {repo} (the project's repository remote), {checkout} (the checkout on the
	// executor's host) and {base_branch} (the branch a unit's working directory starts from; empty means the default
	// branch) are available in both headless.command and remote_args (§11.5, §13.6); each expands to empty when absent.
	// {prompt_file} is the path of the start prompt (prompt.md) a flow turn's run directory holds, in both as well.
	placeholders = map[string]bool{"{prompt}": true, "{prompt_file}": true, "{run_dir}": true, "{run_id}": true, "{report_schema}": true, "{turn_input}": true,
		"{item_id}": true, "{repo}": true, "{checkout}": true, "{base_branch}": true, ExecutorArgsMarker: true}
	cancelPlaceholders = map[string]bool{"{run_id}": true, "{session_id}": true}
	steerPlaceholders  = map[string]bool{"{run_id}": true, "{session_id}": true, SteerText: true}
	probePlaceholders  = map[string]bool{CheckHandle: true, "{session_id}": true}
	remotePlaceholders = map[string]bool{"{report_schema}": true, "{turn_input}": true, "{prompt_file}": true, "{item_id}": true, "{repo}": true, "{checkout}": true,
		"{base_branch}": true}
	accessTiers = map[string]bool{"read": true, "edit": true, "full": true}
)

func (h *Headless) validate() error {
	if len(h.Command) == 0 {
		return invalid("headless.command is required")
	}
	for _, a := range h.Command {
		if a == "" {
			return invalid("headless.command has an empty element")
		}
		if err := checkPlaceholders("headless.command", a, placeholders); err != nil {
			return err
		}
		if a != ExecutorArgsMarker && strings.Contains(a, ExecutorArgsMarker) {
			return invalid("headless.command: %s must be a whole element", ExecutorArgsMarker)
		}
	}
	if n := slices.Index(h.Command, ExecutorArgsMarker); n == 0 || n >= 0 && slices.Contains(h.Command[n+1:], ExecutorArgsMarker) {
		return invalid("headless.command: %s may appear once, after the program", ExecutorArgsMarker)
	}
	for name, c := range map[string]*Cancel{"cancel": h.Cancel, "await": h.Await, "steer": h.Steer} {
		if c == nil {
			continue
		}
		if len(c.Command) == 0 || slices.Contains(c.Command, "") {
			return invalid("headless.%s.command must list non-empty argv elements", name)
		}
		known := cancelPlaceholders
		if name == "steer" {
			known = steerPlaceholders
			if !slices.ContainsFunc(c.Command, func(a string) bool { return strings.Contains(a, SteerText) }) {
				return invalid("headless.steer.command must pass the text with %s", SteerText)
			}
		}
		for _, a := range c.Command {
			if err := checkPlaceholders("headless."+name+".command", a, known); err != nil {
				return err
			}
		}
	}
	if c := h.Check; c != nil {
		if len(c.Command) == 0 || slices.Contains(c.Command, "") || len(c.ExecutorArgs) > 0 {
			return invalid("headless.check.command must list non-empty argv elements and takes no executor_args")
		}
		if !slices.ContainsFunc(c.Command, func(a string) bool { return strings.Contains(a, CheckHandle) || strings.Contains(a, "{session_id}") }) {
			return invalid("headless.check.command must pass %s or {session_id}", CheckHandle)
		}
		for _, a := range c.Command {
			if err := checkPlaceholders("headless.check.command", a, probePlaceholders); err != nil {
				return err
			}
		}
	}
	if i := h.Inspect; i != nil {
		if len(i.Command) == 0 || slices.Contains(i.Command, "") {
			return invalid("headless.inspect.command must list non-empty argv elements")
		}
		for _, a := range i.Command {
			if err := checkPlaceholders("headless.inspect.command", a, cancelPlaceholders); err != nil {
				return err
			}
		}
		if i.Model == "" && i.Thinking == "" && i.LastActivityAt == "" {
			return invalid("headless.inspect needs at least one of model, thinking, last_activity_at as $.field paths")
		}
		for _, p := range []string{i.Model, i.Thinking, i.LastActivityAt, i.LastAction} {
			if p != "" && !validJSONPath(p) {
				return invalid("headless.inspect paths must be $.field paths")
			}
		}
	}
	for _, a := range h.RemoteArgs {
		if a == "" {
			return invalid("headless.remote_args has an empty element")
		}
		if err := checkPlaceholders("headless.remote_args", a, remotePlaceholders); err != nil {
			return err
		}
	}
	if h.Report != "" && h.Report != ReportStdout {
		return invalid("headless.report must be %q when set", ReportStdout)
	}
	hasAssign, hasExtract := len(h.Session.Assign) > 0, h.Session.Extract != ""
	switch {
	case hasAssign && hasExtract:
		return invalid("headless.session needs exactly one of assign and extract")
	case !hasAssign && !hasExtract:
		if h.Report != ReportStdout {
			return invalid("headless.session needs exactly one of assign and extract")
		}
		if len(h.Resume) > 0 {
			return invalid("headless.resume cannot be declared when headless.session is omitted")
		}
	}
	if h.FinalText != "" && !validJSONPath(h.FinalText) {
		return invalid("headless.final_text must be a $.field path")
	}
	if h.Usage != nil {
		if err := h.Usage.validate(); err != nil {
			return err
		}
	}
	if len(h.Access) == 0 {
		return invalid("headless.access must declare at least one of read, edit, full")
	}
	for tier := range h.Access {
		if !accessTiers[tier] {
			return invalid("headless.access tier %q is not read, edit or full", tier)
		}
	}
	for tier, labels := range h.Tools {
		if _, ok := h.Access[tier]; !ok {
			return invalid("headless.tools.%s needs headless.access.%s", tier, tier)
		}
		for _, l := range labels {
			if !l.valid() {
				return invalid("headless.tools.%s: each tool needs both zh and en", tier)
			}
		}
	}
	for tier, l := range h.ToolNotes {
		if _, ok := h.Access[tier]; !ok {
			return invalid("headless.tool_notes.%s needs headless.access.%s", tier, tier)
		}
		if !l.valid() {
			return invalid("headless.tool_notes.%s needs both zh and en", tier)
		}
	}
	if slices.Contains(h.NoPersona, "") {
		return invalid("headless.no_persona has an empty element")
	}
	for key, marks := range h.ExitOutput {
		if len(h.ExitCodes[key]) == 0 {
			return invalid("headless.exit_output.%s needs exit_codes.%s", key, key)
		}
		if len(marks) == 0 || slices.Contains(marks, "") {
			return invalid("headless.exit_output.%s must list non-empty strings", key)
		}
	}
	if h.CapacityReset != nil {
		if len(h.ExitCodes[ExitCapacity]) == 0 {
			return invalid("headless.capacity_reset needs exit_codes.%s", ExitCapacity)
		}
		if err := h.CapacityReset.validate(); err != nil {
			return err
		}
	}
	return nil
}

// checkPlaceholders 拒绝命令模板里未登记的 {占位符}。
func checkPlaceholders(where, arg string, known map[string]bool) error {
	for rest := arg; ; {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			return nil
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			return invalid("%s: unclosed placeholder in %q", where, arg)
		}
		if p := rest[i : i+j+1]; !known[p] {
			return invalid("%s: unknown placeholder %s", where, p)
		}
		rest = rest[i+j+1:]
	}
}

// ---- 存取 ----

func query(tx *store.Tx, each func(*store.Rows) error, sql string, args ...any) error {
	r, err := tx.Query(sql, args...)
	if err != nil {
		return err
	}
	defer r.Close()
	for r.Next() {
		if err := each(r); err != nil {
			return err
		}
	}
	return r.Err()
}

func validKind(k string) bool {
	switch k {
	case KindNativeSubagent, KindExternalCLI, KindRemoteAgent, KindHuman:
		return true
	}
	return false
}

const entryCols = "e.id, e.kind, e.scenarios, e.host, e.harness, e.label, e.handle, e.created_at, e.overrides"

func scanEntry(r *store.Rows) (Entry, error) {
	var e Entry
	var scen, handle, overrides string
	var created int64
	if err := r.Scan(&e.ID, &e.Kind, &scen, &e.Host, &e.Harness, &e.Label, &handle, &created, &overrides); err != nil {
		return e, err
	}
	if handle != "" {
		e.Handle = json.RawMessage(handle)
	}
	if overrides != "" {
		if err := json.Unmarshal([]byte(overrides), &e.Overrides); err != nil {
			return e, err
		}
	}
	e.CreatedAt = unixTime(created)
	return e, json.Unmarshal([]byte(scen), &e.Scenarios)
}

func unixTime(ns int64) *time.Time {
	if ns <= 0 {
		return nil
	}
	t := time.Unix(0, ns).UTC()
	return &t
}

// List 返回执行者名录，按 id 排序。
func List(tx *store.Tx) ([]Entry, error) {
	out := []Entry{}
	err := query(tx, func(r *store.Rows) error {
		e, err := scanEntry(r)
		out = append(out, e)
		return err
	}, "SELECT "+entryCols+" FROM executors_entry e ORDER BY e.id")
	return out, err
}

// Get 返回名录里的一项；ok 为假表示不在名录里。
func Get(tx *store.Tx, id string) (e Entry, ok bool, err error) {
	err = query(tx, func(r *store.Rows) (err error) {
		e, err = scanEntry(r)
		ok = err == nil
		return
	}, "SELECT "+entryCols+" FROM executors_entry e WHERE e.id = ?", id)
	return
}

// Ref 返回名单判定用的执行者信息；不在名录里时只有 id。
func Ref(tx *store.Tx, id string) (domain.ExecutorRef, error) {
	e, ok, err := Get(tx, id)
	if err != nil || !ok {
		return domain.ExecutorRef{ID: id}, err
	}
	return domain.ExecutorRef{ID: id, Host: e.Host, Harness: e.Harness}, nil
}

// Candidates 返回名录里当前命中项目名单的执行者 id（随退出码 21 返回）；项目不限制时为空。
func Candidates(tx *store.Tx, p domain.Project, owner string) ([]string, error) {
	if !p.Restricted() {
		return nil, nil
	}
	es, err := List(tx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range es {
		if e.ID != owner && p.ExecutorAllowed(domain.ExecutorRef{ID: e.ID, Host: e.Host, Harness: e.Harness}, owner) {
			out = append(out, e.ID)
		}
	}
	return out, nil
}

func scanRecord(r *store.Rows) (Record, error) {
	var rec Record
	var doc string
	if err := r.Scan(&rec.Harness, &rec.Rev, &doc, &rec.State); err != nil {
		return rec, err
	}
	return rec, json.Unmarshal([]byte(doc), &rec.Declaration)
}

// Records 返回某状态的声明（state 为空返回全部），按 harness、版本排序。
func Records(tx *store.Tx, state string) ([]Record, error) {
	out := []Record{}
	err := query(tx, func(r *store.Rows) error {
		rec, err := scanRecord(r)
		out = append(out, rec)
		return err
	}, "SELECT harness, rev, doc, state FROM executors_declaration WHERE (? = '' OR state = ?) ORDER BY harness, rev", state, state)
	return out, err
}

// ActiveHeadless 返回 harness 当前生效的无头运行声明；没有生效声明或声明不含 headless 时 ok 为假。
func ActiveHeadless(tx *store.Tx, harness string) (h Headless, ok bool, err error) {
	rec, found, err := record(tx, harness, 0, StateActive)
	if err != nil || !found || rec.Declaration.Headless == nil {
		return Headless{}, false, err
	}
	return *rec.Declaration.Headless, true, nil
}

// Active 返回 harness 当前生效的声明；没有时 ok 为假。
func Active(tx *store.Tx, harness string) (Record, bool, error) {
	return record(tx, harness, 0, StateActive)
}

// RunHeadless 返回运行所属声明的无头运行声明：快照记了声明时按它（隔离另写的声明与程序名不同），否则按运行的 harness。
// 声明在运行途中被停用时仍取它：已拉起的运行照常收尾（解析输出、取消与续等），停用只拦新的拉起（§14.12）。
func RunHeadless(tx *store.Tx, run domain.Run) (Headless, bool, error) {
	key := run.Harness
	if run.AgentSnapshot != nil && run.AgentID != "" {
		key = strings.TrimPrefix(run.AgentID, "legacy:")
	}
	if key == "" {
		return Headless{}, false, nil
	}
	rec, ok, err := current(tx, key)
	if err != nil || !ok || rec.Declaration.Headless == nil {
		return Headless{}, false, err
	}
	return *rec.Declaration.Headless, true, nil
}

// current 取 harness 生效或已停用的那一版（两者至多一份）；都没有时 ok 为假。
func current(tx *store.Tx, harness string) (rec Record, ok bool, err error) {
	if rec, ok, err = record(tx, harness, 0, StateActive); err != nil || ok {
		return
	}
	return record(tx, harness, 0, StateDisabled)
}

// record 取一份声明；rev 为 0 表示不限版本，state 为空表示不限状态。
func record(tx *store.Tx, harness string, rev int64, state string) (rec Record, ok bool, err error) {
	err = query(tx, func(r *store.Rows) (err error) {
		rec, err = scanRecord(r)
		ok = err == nil
		return
	}, `SELECT harness, rev, doc, state FROM executors_declaration
		WHERE harness = ? AND (? = 0 OR rev = ?) AND (? = '' OR state = ?) ORDER BY rev DESC LIMIT 1`,
		harness, rev, rev, state, state)
	return
}

// insertDeclaration 追加新版本，旧的待确认版本作废；返回新版本号。
func insertDeclaration(tx *store.Tx, d Declaration, state string) (int64, error) {
	doc, err := json.Marshal(d)
	if err != nil {
		return 0, err
	}
	var rev int64
	if err := query(tx, func(r *store.Rows) error { return r.Scan(&rev) },
		"SELECT COALESCE(MAX(rev), 0) + 1 FROM executors_declaration WHERE harness = ?", d.Harness); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE executors_declaration SET state = ? WHERE harness = ? AND state = ?", StateSuperseded, d.Harness, StatePending); err != nil {
		return 0, err
	}
	_, err = tx.Exec("INSERT INTO executors_declaration (harness, rev, doc, state) VALUES (?, ?, ?, ?)", d.Harness, rev, string(doc), state)
	return rev, err
}

// checkCollisions：声明里的执行者 id 不能撞上本人维护的项。仍属于别的声明的 id 不算冲突：确认时不并入、原条目不变
// （activate 报为 held），要转过来由本人用声明接管（executor.migrate，§6.17）。
func checkCollisions(tx *store.Tx, harness string, execs []Executor) error {
	for _, e := range execs {
		_, owner, found, err := entryOwner(tx, e.ID)
		if err != nil {
			return err
		}
		if found && owner == "" {
			return conflict("executor id %q is already in the list", e.ID)
		}
	}
	return nil
}

func entryOwner(tx *store.Tx, id string) (e Executor, harness string, ok bool, err error) {
	en, ok, err := Get(tx, id)
	return en.Executor, en.Harness, ok, err
}

func putEntry(tx *store.Tx, e Executor, harness string) error {
	scen, err := json.Marshal(append([]string{}, e.Scenarios...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO executors_entry (id, kind, scenarios, host, harness, label, handle) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET kind = excluded.kind, scenarios = excluded.scenarios, host = excluded.host,
		label = excluded.label, handle = excluded.handle`,
		e.ID, e.Kind, string(scen), e.Host, harness, e.Label, string(e.Handle))
	return err
}

// activate 让 d 生效：声明里的执行者并入名录（新增或更新），不删除该 harness 已登记的其他条目（§6.17）。
// 能拉起的声明至少要有一个执行者才选得到（选人只选执行者，§13.6）：声明没列执行者、名录里也还没有它的执行者时，
// 建一个与声明同名的执行者（这份声明本身那一种启动方式）。调用方先做冲突检查。
// 仍属于别的声明的执行者不动，返回它们的 id（held）。
func activate(tx *store.Tx, d Declaration) (held []string, err error) {
	for _, e := range d.Executors {
		if _, owner, found, err := entryOwner(tx, e.ID); err != nil {
			return nil, err
		} else if found && owner != d.Harness {
			held = append(held, e.ID)
			continue
		}
		if err := putEntry(tx, e, d.Harness); err != nil {
			return nil, err
		}
	}
	if d.Headless == nil || len(d.Executors) > 0 {
		return held, nil
	}
	es, err := List(tx)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		if e.Harness == d.Harness || e.ID == d.Harness {
			return nil, nil
		}
	}
	return nil, putEntry(tx, Executor{ID: d.Harness, Kind: KindExternalCLI, Label: d.DisplayName()}, d.Harness)
}
