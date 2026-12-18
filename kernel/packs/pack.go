// Package packs 是能力包加载器（solution-design §13、附录 C）：读取内置包与数据目录包，按 C.11 校验，
// 注册 kind 的 schema。能力包只是数据，加载器不执行其中任何内容。
package packs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
)

// Pack 是一个已通过全部校验的能力包。
type Pack struct {
	Name           string           `yaml:"name"`
	Version        string           `yaml:"version"`
	Description    string           `yaml:"description"`
	Kinds          []Kind           `yaml:"kinds"`
	MaterialKinds  []MaterialKind   `yaml:"material_kinds"`
	InstanceParams map[string]any   `yaml:"instance_params"`
	ClockRules     []ClockRule      `yaml:"clock_rules"`
	SourceRules    []SourceRule     `yaml:"source_rules"`
	WebhookSchemes []WebhookScheme  `yaml:"webhook_schemes"`
	WebhookMaps    []WebhookMapping `yaml:"webhook_mappings"`
	EventRules     []EventRule      `yaml:"event_rules"`
	// Playbooks are the closed step graphs the flow engine drives (C.6a, W29); data only.
	Playbooks []Playbook `yaml:"playbooks"`
	// AutomationPresets are role pools a project page may prefill (C.2); data only, applied by nothing in the kernel.
	AutomationPresets []AutomationPreset `yaml:"automation_presets"`

	Prompts   map[string]Prompt `yaml:"-"` // 键是文件名去掉 .md
	Views     map[string]View   `yaml:"-"` // 键是文件名去掉 .yaml
	Templates map[string]string `yaml:"-"` // 键是文件名去掉 .md

	Hash       string            `yaml:"-"` // 整个包目录内容的 sha256
	RuleHashes map[string]string `yaml:"-"` // "<组>/<id>" → 规则内容 sha256，主动服务据此判断规则是否被改动（§13.3）
}

type Kind struct {
	Name       string         `yaml:"name"`
	Title      string         `yaml:"title"`
	SpecSchema map[string]any `yaml:"spec_schema"`
}

// Structured material formats declared by material_kinds[].format (§6.6, C.2).
const (
	FormatJSON        = "json"
	FormatYAML        = "yaml"
	FormatFrontMatter = "front_matter"
)

// MaterialKind extends material kinds (§6.6, C.2): WritePolicy is the default write policy (direct or proposed);
// optional Format (json, yaml, front_matter), Schema (JSON Schema subset) and Checks (N2 integrity predicates)
// declare a structured artifact kind validated on submission.
type MaterialKind struct {
	Name        string         `yaml:"name" json:"name"`
	Title       string         `yaml:"title" json:"title,omitempty"`
	WritePolicy string         `yaml:"write_policy" json:"write_policy"`
	Format      string         `yaml:"format,omitempty" json:"format,omitempty"`
	Schema      map[string]any `yaml:"schema,omitempty" json:"schema,omitempty"`
	Checks      []string       `yaml:"checks,omitempty" json:"checks,omitempty"`
}

// AutomationPreset is a named set of role pools for the playbooks of the pack (C.2): a form on the Web may prefill a
// project's role_executor with it, written as a draft through project.automation.propose for the owner to confirm.
// Note is a hint shown with it (for example a permission card the mapped executor needs).
type AutomationPreset struct {
	ID           string              `yaml:"id" json:"id"`
	Title        string              `yaml:"title" json:"title"`
	RoleExecutor map[string][]string `yaml:"role_executor" json:"role_executor"`
	Note         string              `yaml:"note,omitempty" json:"note,omitempty"`
}

// MaterialKind returns the pack's material kind declaration with name.
func (p *Pack) MaterialKind(name string) (MaterialKind, bool) {
	for _, m := range p.MaterialKinds {
		if m.Name == name {
			return m, true
		}
	}
	return MaterialKind{}, false
}

// Action 是规则里的一个枚举动作，键值平铺；action 键是动作名。
type Action map[string]any

type ClockRule struct {
	ID       string   `yaml:"id"`
	Type     string   `yaml:"type"`
	Schedule string   `yaml:"schedule"`
	Mode     string   `yaml:"mode"`
	Do       []Action `yaml:"do"`
	// 提醒类规则的参数（C.4）；到期行为由内核固定，不写 do[]。
	// 三个新字段带 omitempty：规则 hash 取自 json 序列化，没写这些字段的规则必须与 v0.1 账本里存的 hash 逐字相同，
	// 否则升级后第一次对账会把没变过的规则当成"内容变化"（§14.8）。
	RemindRounds *int `yaml:"remind_rounds" json:",omitempty"` // 只用于 follow_up，默认 2
	// DeferWith 是已取消（2026-11-23）的跟进推迟判断模板：旧覆盖包里写了照常加载、内核不再读；json 标签不变，免得改动没写它的规则 hash。
	DeferWith  string `yaml:"defer_with" json:",omitempty"`
	StaleAfter string `yaml:"stale_after" json:",omitempty"` // 只用于 stale，默认 14d
}

// Where、OnUpdate、Urgent 是 v0.2 新字段，带 omitempty 以保持既有规则 hash 不变（见 ClockRule）。
type SourceRule struct {
	ID              string         `yaml:"id"`
	Match           map[string]any `yaml:"match"`
	Where           []Condition    `yaml:"where" json:",omitempty"`
	Kind            string         `yaml:"kind"`
	ProjectBy       string         `yaml:"project_by"`
	Then            string         `yaml:"then"`
	CorrelationKeys []string       `yaml:"correlation_keys"`
	OnUpdate        string         `yaml:"on_update" json:",omitempty"` // refresh | attach：关联键命中本人未委派的事项时（§9.4）；省略按来源对象型处理
	Accept          string         `yaml:"accept"`
	Mode            string         `yaml:"mode"`
	// Urgent puts a pass-through event (then: proposed) straight into the urgent queue without asking the judge (§9.3).
	Urgent bool `yaml:"urgent,omitempty" json:"urgent,omitempty"`
	// Flow are the parameters of the exit then: start_flow (C.5, W29): the event becomes a flow item.
	Flow *FlowParams `yaml:"flow,omitempty" json:"flow,omitempty"`
}

// FlowParams are the parameters of the enumerated action start_flow and of the source-rule exit then: start_flow
// (C.5, C.6, W29): exactly one of playbook and coordinator; until_template names a prompt of the pack whose text is the
// flow's achievement criterion; autonomy rows may only be tightened to owner.
type FlowParams struct {
	Playbook      string            `yaml:"playbook,omitempty" json:"playbook,omitempty"`
	Coordinator   string            `yaml:"coordinator,omitempty" json:"coordinator,omitempty"`
	UntilTemplate string            `yaml:"until_template,omitempty" json:"until_template,omitempty"`
	Budget        map[string]int    `yaml:"budget,omitempty" json:"budget,omitempty"`
	Cadence       string            `yaml:"cadence,omitempty" json:"cadence,omitempty"`
	Autonomy      map[string]string `yaml:"autonomy,omitempty" json:"autonomy,omitempty"`
}

// flowBudgetKeys are the budget keys start_flow takes, with the kernel caps (C.6a).
var flowBudgetKeys = map[string]int{"max_turns": 100, "max_again": 10, "max_idle": 100, "max_parallel": 8, "turn_timeout_sec": 1 << 30}

// check validates start_flow parameters at load time (C.6).
func (f FlowParams) check(where string) error {
	if (f.Playbook == "") == (f.Coordinator == "") {
		return fmt.Errorf("%s: start_flow takes exactly one of playbook and coordinator", where)
	}
	if f.UntilTemplate == "" {
		return fmt.Errorf("%s: start_flow needs until_template (a prompt of the pack whose text is the criterion)", where)
	}
	for k, v := range f.Budget {
		hi, ok := flowBudgetKeys[k]
		if !ok || v < 0 || v > hi {
			return fmt.Errorf("%s: budget.%s is not a start_flow budget key or is out of range", where, k)
		}
	}
	for k, v := range f.Autonomy {
		if v != "owner" {
			return fmt.Errorf("%s: autonomy.%s may only be tightened to owner in a pack", where, k)
		}
	}
	return nil
}

// FlowParamsOf reads start_flow parameters from an event-rule action.
func FlowParamsOf(a Action) FlowParams {
	b, _ := json.Marshal(a)
	var f FlowParams
	_ = json.Unmarshal(b, &f)
	return f
}

type WebhookScheme struct {
	ID               string     `yaml:"id"`
	SignatureHeader  string     `yaml:"signature_header"`
	SignaturePrefix  string     `yaml:"signature_prefix"`
	Algorithm        string     `yaml:"algorithm"`
	SignedPayload    string     `yaml:"signed_payload"`
	TimestampHeader  string     `yaml:"timestamp_header"`
	DeliveryIDHeader string     `yaml:"delivery_id_header"`
	Handshake        *Handshake `yaml:"handshake"`
}

type Handshake struct {
	When    map[string]any `yaml:"when"`
	Respond map[string]any `yaml:"respond"`
}

type WebhookMapping struct {
	ID             string         `yaml:"id"`
	Match          map[string]any `yaml:"match"`
	Fields         map[string]any `yaml:"fields"`
	SenderVerified string         `yaml:"sender_verified"`
}

type EventRule struct {
	ID   string         `yaml:"id"`
	When map[string]any `yaml:"when"`
	Mode string         `yaml:"mode"`
	Do   []Action       `yaml:"do"`
}

// Prompt 是提示词模板：front matter 加正文。
type Prompt struct {
	Meta PromptMeta
	Body string
}

type PromptMeta struct {
	Agent        string `yaml:"agent"`
	RunAs        string `yaml:"run_as"`
	QuestionType string `yaml:"question_type"` // 判断型：只有 yes_no
	// ConfidenceThreshold 与 EscalateTo 是 v0.1 已移除的字段，Choices、OutputSchema、RelayTo、Tools 随生成型与对话端点移除：
	// 只为识别并拒绝、给出新写法（C.7、C.11），通过校验的模板恒为空。
	ConfidenceThreshold *float64       `yaml:"confidence_threshold"`
	EscalateTo          string         `yaml:"escalate_to"`
	Choices             []any          `yaml:"choices"`
	OutputSchema        map[string]any `yaml:"output_schema"`
	RelayTo             string         `yaml:"relay_to"`
	Tools               any            `yaml:"tools"`
	AnswerBy            []string       `yaml:"answer_by"`    // 判断型：只有 classifier；校验后缺省已补全
	Band                *Band          `yaml:"band"`         // 判断型：不确定带；校验后两端都有值
	OnUndecided         any            `yaml:"on_undecided"` // 判断型必填：yes 或 no
	SingleShot          bool           `yaml:"single_shot"`
	Criteria            string         `yaml:"criteria"`
	EventStats          string         `yaml:"event_stats"`
	// Timeout 已取消：判断的时限取判断端点的 timeout_ms，后台运行的取策略 background_run_timeout_sec（§13.6）；
	// 只为旧包能照常加载（严格解码）保留这个键，读时忽略。
	Timeout        string   `yaml:"timeout"`
	Access         string   `yaml:"access"` // 已取消（2026-11-26）：工具档位取权限卡；只为旧包能照常加载（严格解码）保留这个键，读时忽略
	Cwd            string   `yaml:"cwd"`
	ResultFields   []string `yaml:"result_fields"`   // 任务型：spec 里要写全的字段，顶层键或 a[].b（§8.4）
	ResultMaterial bool     `yaml:"result_material"` // 任务型：结果是一条材料修订

	// DefaultInstruction 是任务型模板在实例没写 instruction 时交给运行者的默认内容要求（C.7）：随发行更新，不写进账本。
	DefaultInstruction string `yaml:"default_instruction"`
	// Materials 是任务型模板要的资料段（C.7）：只组装、只查询列出的段，没列的 digest 不被汇入；不写时取原有的一套。
	Materials []string `yaml:"materials"`
}

// MaterialNames 是 materials 可列的资料段（C.7）。context、prior、open_items 只有声明时才给；interests（资讯期刊的本批兴趣）
// 与 feed（简报窗口内的资讯文章标题）也只有声明时才给（W30）。
var MaterialNames = []string{"instance_params", "ledger_snapshot", "context", "prior", "schedule", "decisions", "due_waiting",
	"planned", "activity", "open_items", "proposals", "digest", "spot_check", "interests", "feed", "review_eval_data"}

// Band 是不确定带 {low, high}（C.7）；只写一端时另一端取相同的值。
type Band struct {
	Low  *float64 `yaml:"low"`
	High *float64 `yaml:"high"`
}

// View 是 Web 视图配置，止步于列表列、筛选、卡片字段（C.8）。JSON 形状即 GET /packs 的 views（附录 B.2）。
type View struct {
	Kind string `yaml:"kind" json:"kind"`
	List struct {
		Columns []string `yaml:"columns" json:"columns"`
		Filters []string `yaml:"filters" json:"filters"`
	} `yaml:"list" json:"list"`
	Card struct {
		Fields []string `yaml:"fields" json:"fields"`
	} `yaml:"card" json:"card"`
}

var (
	packName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	placeholder = regexp.MustCompile(`\{\s*([A-Za-z_][A-Za-z0-9_.]*)\s*\}`)
	staleAfter  = regexp.MustCompile(`^[1-9][0-9]*d$`)
	resultField = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[\]\.[A-Za-z_][A-Za-z0-9_]*)?$`)

	// 提示词正文只能用内核提供的固定占位符（C.7）。
	promptPlaceholders = map[string]bool{"item_id": true, "run_id": true, "project_id": true, "materials_path": true,
		"instruction_path": true}

	// 能力包不能携带命令、脚本或策略字段（§13.3）；这些键出现在 schema 之外的任何位置都拒绝整个包。
	forbiddenKeys = map[string]bool{"command": true, "commands": true, "cmd": true, "exec": true, "script": true,
		"scripts": true, "shell": true, "run": true, "args": true, "argv": true, "hook": true, "hooks": true,
		"policy": true, "trust": true, "trust_level": true, "web_only": true, "forward_whitelist": true,
		"whitelist": true, "allowed_executors": true,
		// 自报规则类别、不确定带的策略覆盖、外发范围、打扰上限都是策略（C.11）。
		"category": true, "judgment": true, "bands": true, "outbound": true, "capture_outbound": true,
		"disturb": true, "daily_cap": true}
	// 这些键的值是用户自定义的 JSON Schema，里面的属性名不受上面的限制。
	// material_kinds[].schema is exempted by exact YAML path in scan so arbitrary schema keys under match/when are still scanned.
	schemaKeys = map[string]bool{"spec_schema": true, "instance_params": true, "output_schema": true}

	scriptSuffixes = []string{".sh", ".bash", ".py", ".js", ".rb", ".pl", ".exe", ".bat", ".ps1"}

	// 动作枚举及各自允许的键（C.6）。新增动作先改设计。
	actionKeys = map[string][]string{
		"set_phase":            {"phase"},
		"add_tag":              {"tag"},
		"create_item":          {"kind", "assignee", "parent"},
		"create_timer":         {"after", "at", "schedule"},
		"call_agent":           {"prompt"},
		"start_background_run": {"runner", "prompt", "access", "cwd", "executor"},                              // harness 已取消（2026-11-28）：执行者决定声明
		"start_flow":           {"playbook", "coordinator", "until_template", "budget", "cadence", "autonomy"}, // W29（§7.3）
	}
)

// Actions 返回动作枚举（C.6），按名字排序；装配测试据它核对每个动作都有处理器。
func Actions() []string {
	out := make([]string, 0, len(actionKeys))
	for a := range actionKeys {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// parsePack 读取并校验 root 下的一个包目录（C.11）。dir 是目录名，必须等于包名。
// 任何一项不通过都拒绝整个包。返回的 hash 在校验失败时也有值（有文件可读时），供调用方去重。
func parsePack(fsys fs.FS, dir string, checkSchema func(json.RawMessage) error) (*Pack, string, error) {
	files, err := readTree(fsys, dir)
	if err != nil {
		return nil, "", err
	}
	hash := treeHash(files)
	p, err := validatePack(dir, files, checkSchema)
	if err != nil {
		return nil, hash, err
	}
	p.Hash = hash
	return p, hash, nil
}

func readTree(fsys fs.FS, dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", p)
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(p, dir+"/")] = b
		return nil
	})
	return files, err
}

func treeHash(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%d\x00", n, len(files[n]))
		h.Write(files[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validatePack(dir string, files map[string][]byte, checkSchema func(json.RawMessage) error) (*Pack, error) {
	raw, ok := files["pack.yaml"]
	if !ok {
		return nil, errors.New("pack.yaml is missing")
	}
	// 目录布局之外的文件一律拒绝：包里不能夹带代码（§13.1）。隐藏文件（编辑器残留等）忽略。
	var names []string
	for n := range files {
		if strings.HasPrefix(path.Base(n), ".") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !inLayout(n) {
			return nil, fmt.Errorf("%s: file is outside the pack layout (pack.yaml, prompts/*.md, views/*.yaml, templates/*.md)", n)
		}
	}

	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err == nil {
		if err := checkPlaybookModes(&node); err != nil { // C.6a load check 7
			return nil, fmt.Errorf("pack.yaml: %w", err)
		}
	}
	var p Pack
	if err := decodeStrict(raw, &p); err != nil {
		return nil, fmt.Errorf("pack.yaml: %w", err)
	}
	if err := packMeta(&p, dir); err != nil {
		return nil, err
	}
	return finish(&p, files, names, checkSchema)
}

func inLayout(n string) bool {
	dir, base := path.Split(n)
	switch dir {
	case "":
		return base == "pack.yaml"
	case "prompts/", "templates/":
		return strings.HasSuffix(base, ".md") && len(base) > 3
	case "views/":
		return strings.HasSuffix(base, ".yaml") && len(base) > 5
	}
	return false
}

// decodeStrict 解析 yaml：先扫描禁用键与脚本路径，再按结构严格解码（未知字段、类型不符都报错）。
func decodeStrict(data []byte, out any) error {
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return err
	}
	if err := scan(&node, false, nil); err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		return err
	}
	return nil
}

func scan(n *yaml.Node, inSchema bool, path []string) error {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			if err := scan(c, inSchema, path); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		next := append(path, "[]")
		for _, c := range n.Content {
			if err := scan(c, inSchema, next); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			if !inSchema && forbiddenKeys[k.Value] {
				return fmt.Errorf("line %d: field %q is not allowed: packs carry no commands, scripts or policy", k.Line, k.Value)
			}
			next := append(path, k.Value)
			isMaterialSchema := len(next) == 3 && next[0] == "material_kinds" && next[1] == "[]" && next[2] == "schema"
			if err := scan(val, inSchema || schemaKeys[k.Value] || isMaterialSchema, next); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if !inSchema && n.Tag == "!!str" && looksLikeScript(n.Value) {
			return fmt.Errorf("line %d: value %q looks like an executable path", n.Line, n.Value)
		}
	}
	return nil
}

func looksLikeScript(s string) bool {
	if strings.ContainsAny(s, " \t\n{}$") {
		return false
	}
	for _, p := range []string{"./", "../", "/", "~/"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	l := strings.ToLower(s)
	for _, suf := range scriptSuffixes {
		if strings.HasSuffix(l, suf) {
			return true
		}
	}
	return false
}

func packMeta(p *Pack, dir string) error {
	if p.Name == "" || p.Version == "" || p.Description == "" {
		return errors.New("name, version and description are required")
	}
	if !packName.MatchString(p.Name) {
		return fmt.Errorf("name %q must be lowercase letters, digits and dashes", p.Name)
	}
	if p.Name != dir {
		return fmt.Errorf("name %q does not match directory %q", p.Name, dir)
	}
	return nil
}

func schemaChecker(checkSchema func(json.RawMessage) error) func(string, map[string]any) error {
	return func(where string, s map[string]any) error {
		b, err := json.Marshal(s)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if err := checkSchema(b); err != nil {
			return fmt.Errorf("%s: invalid JSON Schema: %w", where, err)
		}
		return nil
	}
}

// finish 校验规则与提示词。规则部分先出错时，提示词的问题也一并列出：包的问题一次列全，
// 本人（与 apa doctor、健康视图）才能逐字段改完，不必改一处再发现下一处。
func finish(p *Pack, files map[string][]byte, names []string, checkSchema func(json.RawMessage) error) (*Pack, error) {
	got, err := finishAll(p, files, names, checkSchema)
	if err != nil && p.Prompts == nil { // 出错时提示词还没读：规则部分的错误之外补上提示词的
		if perr := loadParts(p, files, names); perr != nil {
			err = fmt.Errorf("%w; %v", err, perr)
		}
	}
	return got, err
}

func finishAll(p *Pack, files map[string][]byte, names []string, checkSchema func(json.RawMessage) error) (*Pack, error) {
	schema := schemaChecker(checkSchema)
	seen := map[string]bool{}
	for _, k := range p.Kinds {
		if k.Name == "" {
			return nil, errors.New("kinds: name is required")
		}
		if seen["kind/"+k.Name] {
			return nil, fmt.Errorf("kinds: duplicate kind %q", k.Name)
		}
		seen["kind/"+k.Name] = true
		if k.SpecSchema != nil {
			if err := schema("kinds."+k.Name+".spec_schema", k.SpecSchema); err != nil {
				return nil, err
			}
		}
	}
	matKinds := map[string]bool{}
	for _, m := range p.MaterialKinds {
		if m.Name == "" || (m.WritePolicy != "direct" && m.WritePolicy != "proposed") {
			return nil, fmt.Errorf("material_kinds: %q needs a name and write_policy direct|proposed", m.Name)
		}
		// Built-in integrity path sources cannot be shadowed by a material kind (N2 / WU4 hand-off).
		if m.Name == integrity.SourceThis || m.Name == integrity.SourcePlan || m.Name == integrity.SourceUnit {
			return nil, fmt.Errorf("material_kinds: %q is reserved for integrity path sources (this, plan, unit)", m.Name)
		}
		if matKinds[m.Name] {
			return nil, fmt.Errorf("material_kinds: duplicate kind %q", m.Name)
		}
		matKinds[m.Name] = true
		switch m.Format {
		case "", FormatJSON, FormatYAML, FormatFrontMatter:
		default:
			return nil, fmt.Errorf("material_kinds.%s: format %q must be json, yaml or front_matter", m.Name, m.Format)
		}
		if m.Schema != nil {
			if err := schema("material_kinds."+m.Name+".schema", m.Schema); err != nil {
				return nil, err
			}
		}
		if len(m.Checks) > 0 && m.Format == "" {
			return nil, fmt.Errorf("material_kinds.%s: format (json, yaml or front_matter) is required when checks are declared", m.Name)
		}
	}
	matScope := integrity.Scope{AllowThis: true, MaterialKinds: matKinds}
	for _, m := range p.MaterialKinds {
		for _, raw := range m.Checks {
			pred, err := integrity.ParsePredicate(raw)
			if err != nil {
				return nil, fmt.Errorf("material_kinds.%s.checks: %w", m.Name, err)
			}
			if err := integrity.ValidatePredicate(pred, matScope); err != nil {
				return nil, fmt.Errorf("material_kinds.%s.checks: %w", m.Name, err)
			}
		}
	}
	if p.InstanceParams != nil {
		if err := schema("instance_params", p.InstanceParams); err != nil {
			return nil, err
		}
	}

	p.RuleHashes = map[string]string{}
	add := func(group, id string, rule any) error {
		if id == "" {
			return fmt.Errorf("%s: rule id is required", group)
		}
		key := group + "/" + id
		if _, dup := p.RuleHashes[key]; dup {
			return fmt.Errorf("%s: duplicate id %q", group, id)
		}
		b, _ := json.Marshal(rule) // 由 yaml 解码出的值，必可序列化
		sum := sha256.Sum256(b)
		p.RuleHashes[key] = hex.EncodeToString(sum[:])
		return nil
	}
	var actions []Action
	for _, r := range p.ClockRules {
		if err := add("clock_rules", r.ID, r); err != nil {
			return nil, err
		}
		if r.Type != "recur" && r.Type != "follow_up" && r.Type != "stale" && r.Type != "check" {
			return nil, fmt.Errorf("clock_rules.%s: type %q must be recur, follow_up, stale or check", r.ID, r.Type)
		}
		if err := checkReminderRule(r); err != nil {
			return nil, err
		}
		// 含 {instance.…} 占位符的 schedule 由实例参数提供，创建实例时再校验。
		if r.Schedule != "" && !strings.Contains(r.Schedule, "{") {
			if _, err := clock.ParseSchedule(r.Schedule); err != nil {
				return nil, fmt.Errorf("clock_rules.%s: schedule: %w", r.ID, err)
			}
		}
		if err := checkMode("clock_rules."+r.ID, r.Mode); err != nil {
			return nil, err
		}
		actions = append(actions, r.Do...)
	}
	for _, r := range p.EventRules {
		if err := add("event_rules", r.ID, r); err != nil {
			return nil, err
		}
		if err := checkMode("event_rules."+r.ID, r.Mode); err != nil {
			return nil, err
		}
		if err := flat("event_rules."+r.ID+".when", r.When); err != nil {
			return nil, err
		}
		actions = append(actions, r.Do...)
	}
	for _, r := range p.SourceRules {
		if err := add("source_rules", r.ID, r); err != nil {
			return nil, err
		}
		if err := checkSourceRule(r); err != nil {
			return nil, err
		}
	}
	for _, s := range p.WebhookSchemes {
		if err := add("webhook_schemes", s.ID, s); err != nil {
			return nil, err
		}
	}
	for _, m := range p.WebhookMaps {
		if err := add("webhook_mappings", m.ID, m); err != nil {
			return nil, err
		}
	}
	for _, a := range actions {
		if err := checkAction(a); err != nil {
			return nil, err
		}
	}

	if err := loadParts(p, files, names); err != nil {
		return nil, err
	}
	for _, a := range actions {
		if name, _ := a["prompt"].(string); name != "" {
			if _, ok := p.Prompts[name]; !ok {
				return nil, fmt.Errorf("action %s: prompt %q not found in prompts/", a["action"], name)
			}
		}
		if name, _ := a["until_template"].(string); name != "" {
			if _, ok := p.Prompts[name]; !ok {
				return nil, fmt.Errorf("action start_flow: until_template %q not found in prompts/", name)
			}
		}
	}
	for _, r := range p.SourceRules {
		if r.Flow != nil {
			if _, ok := p.Prompts[r.Flow.UntilTemplate]; !ok {
				return nil, fmt.Errorf("source_rules.%s.flow: until_template %q not found in prompts/", r.ID, r.Flow.UntilTemplate)
			}
		}
	}
	if err := checkPlaybooks(p); err != nil {
		return nil, err
	}
	if err := checkPresets(p); err != nil {
		return nil, err
	}
	return p, nil
}

// checkPresets checks automation_presets: unique ids, a title, and pools of distinct executor ids for roles the pack's
// playbooks declare.
func checkPresets(p *Pack) error {
	roles := PlaybookRoles([]*Pack{p})
	seen := map[string]bool{}
	for _, ps := range p.AutomationPresets {
		where := "automation_presets." + ps.ID
		if !packName.MatchString(ps.ID) || seen[ps.ID] {
			return fmt.Errorf("automation_presets: id %q must be unique lowercase letters, digits and dashes", ps.ID)
		}
		seen[ps.ID] = true
		if strings.TrimSpace(ps.Title) == "" || len(ps.RoleExecutor) == 0 {
			return fmt.Errorf("%s: title and role_executor are required", where)
		}
		for role, pool := range ps.RoleExecutor {
			if !slices.Contains(roles, role) {
				return fmt.Errorf("%s.role_executor: role %q is not declared by a playbook of this pack", where, role)
			}
			if len(pool) == 0 || slices.ContainsFunc(pool, func(id string) bool { return id == "" || hasSpaceOrControl(id) }) {
				return fmt.Errorf("%s.role_executor.%s: a non-empty list of executor ids is required", where, role)
			}
			if len(slices.Compact(slices.Sorted(slices.Values(pool)))) != len(pool) {
				return fmt.Errorf("%s.role_executor.%s: executor ids must be unique within the pool", where, role)
			}
		}
	}
	return nil
}

// checkReminderRule 校验提醒类规则的专属字段（C.4、C.11）。
func checkReminderRule(r ClockRule) error {
	where := "clock_rules." + r.ID
	reminder := r.Type == "follow_up" || r.Type == "stale"
	if reminder && len(r.Do) > 0 {
		return fmt.Errorf("%s: a %s rule cannot carry do[] (v0.1 used it to call a judge): delete do[]; expiry behaviour is fixed by the kernel (C.4)", where, r.Type)
	}
	if r.Type != "follow_up" && r.RemindRounds != nil {
		return fmt.Errorf("%s: remind_rounds is only for follow_up rules", where)
	}
	if r.Type == "follow_up" && r.RemindRounds != nil && *r.RemindRounds < 1 {
		return fmt.Errorf("%s: remind_rounds must be at least 1", where)
	}
	if r.Type != "stale" && r.StaleAfter != "" {
		return fmt.Errorf("%s: stale_after is only for stale rules", where)
	}
	if r.StaleAfter != "" && !staleAfter.MatchString(r.StaleAfter) {
		if d, err := time.ParseDuration(r.StaleAfter); err != nil || d <= 0 {
			return fmt.Errorf("%s: stale_after %q must be a positive duration such as 14d or 72h", where, r.StaleAfter)
		}
	}
	return nil
}

func checkMode(where, mode string) error {
	switch mode {
	case "", "off", "observe":
		return nil
	case "auto":
		return fmt.Errorf("%s: mode auto is not allowed in a pack; auto can only be switched in Web", where)
	}
	return fmt.Errorf("%s: mode %q must be off or observe", where, mode)
}

func checkSourceRule(r SourceRule) error {
	where := "source_rules." + r.ID
	if err := flat(where+".match", r.Match); err != nil {
		return err
	}
	if r.ProjectBy != "" && r.ProjectBy != "repo_remote" && r.ProjectBy != "none" && r.ProjectBy != "draft" && !strings.HasPrefix(r.ProjectBy, "fixed:") {
		return fmt.Errorf("%s: project_by %q must be repo_remote, fixed:<project>, draft or none", where, r.ProjectBy)
	}
	switch r.OnUpdate {
	case "", "refresh", "attach":
	default:
		return fmt.Errorf("%s: on_update %q must be refresh or attach", where, r.OnUpdate)
	}
	switch r.Then {
	case "", "proposed", "ignore", "process", "digest", "alert":
		if r.Flow != nil {
			return fmt.Errorf("%s: flow is only for then: start_flow", where)
		}
	case "start_flow":
		if r.Flow == nil {
			return fmt.Errorf("%s: then: start_flow needs its parameters under flow", where)
		}
		if err := r.Flow.check(where + ".flow"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%s: then %q must be proposed, ignore, process, digest, alert or start_flow", where, r.Then)
	}
	if r.Urgent && r.Then != "" && r.Then != "proposed" {
		return fmt.Errorf("%s: urgent is only for pass-through rules (then: proposed), not then %q", where, r.Then)
	}
	if r.Then == "alert" && len(r.Where) == 0 {
		return fmt.Errorf("%s: an alert rule must carry where[]: alert cannot hang on every event", where)
	}
	for i, c := range r.Where {
		if err := c.check(fmt.Sprintf("%s.where[%d]", where, i)); err != nil {
			return err
		}
	}
	switch r.Accept {
	case "", "manual":
		return checkMode(where, r.Mode)
	case "auto": // 动作类规则：省略 mode 即初始 observe（C.4）
		return checkMode(where, r.Mode)
	}
	return fmt.Errorf("%s: accept %q must be manual or auto", where, r.Accept)
}

// flat 要求条件是平铺的相等或成员判断：值只能是标量或标量列表，不是表达式（C.5、C.6）。
func flat(where string, m map[string]any) error {
	for k, val := range m {
		switch x := val.(type) {
		case map[string]any:
			return fmt.Errorf("%s.%s: conditions are flat equality or membership, nested objects are not supported", where, k)
		case []any:
			for _, e := range x {
				switch e.(type) {
				case map[string]any, []any:
					return fmt.Errorf("%s.%s: list members must be scalars", where, k)
				}
			}
		}
	}
	return nil
}

func checkAction(a Action) error {
	name, _ := a["action"].(string)
	allowed, ok := actionKeys[name]
	if !ok {
		return fmt.Errorf("action %q is not in the enumeration (set_phase, add_tag, create_item, create_timer, call_agent, start_background_run, start_flow)", name)
	}
	for k := range a {
		if k == "action" {
			continue
		}
		found := false
		for _, ak := range allowed {
			found = found || ak == k
		}
		if !found {
			return fmt.Errorf("action %s: field %q is not allowed", name, k)
		}
	}
	if name == "start_flow" {
		return FlowParamsOf(a).check("action start_flow")
	}
	if name == "start_background_run" {
		switch a["runner"] {
		case "task", "main_session":
		default:
			return fmt.Errorf("action start_background_run: runner must be task or main_session")
		}
	}
	return nil
}

func loadParts(p *Pack, files map[string][]byte, names []string) error {
	p.Prompts = map[string]Prompt{}
	p.Views = map[string]View{}
	p.Templates = map[string]string{}
	var bad []string // 提示词的问题一次列全，健康视图才能逐字段说明
	for _, n := range names {
		dir, base := path.Split(n)
		switch dir {
		case "prompts/":
			name := strings.TrimSuffix(base, ".md")
			pr, err := parsePrompt(files[n])
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", n, err))
				continue
			}
			p.Prompts[name] = pr
		case "views/":
			var vw View
			if err := decodeStrict(files[n], &vw); err != nil {
				return fmt.Errorf("%s: %w", n, err)
			}
			if vw.Kind == "" {
				return fmt.Errorf("%s: kind is required", n)
			}
			for _, l := range []*[]string{&vw.List.Columns, &vw.List.Filters, &vw.Card.Fields} {
				if *l == nil { // 未声明的列表对外是 []，不是 null
					*l = []string{}
				}
			}
			p.Views[strings.TrimSuffix(base, ".yaml")] = vw
		case "templates/":
			p.Templates[strings.TrimSuffix(base, ".md")] = string(files[n])
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return checkPromptRefs(p)
}

// checkPromptRefs 校验模板与包的引用：{instruction_path} 要包声明 instruction 参数，default_instruction 要正文用到它。
func checkPromptRefs(p *Pack) error {
	names := make([]string, 0, len(p.Prompts))
	for n := range p.Prompts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		// instruction_path 只在由带 instruction 参数的实例驱动的运行里有值（C.7）；包没有这个参数，占位符永远是空的。
		if usesPlaceholder(p.Prompts[n].Body, "instruction_path") && !declaresInstruction(p.InstanceParams) {
			return fmt.Errorf("prompts/%s.md: {instruction_path} needs a string parameter %q in instance_params", n, "instruction")
		}
		if p.Prompts[n].Meta.DefaultInstruction != "" && !usesPlaceholder(p.Prompts[n].Body, "instruction_path") {
			return fmt.Errorf("prompts/%s.md: default_instruction needs {instruction_path} in the prompt body", n)
		}
	}
	return nil
}

// MaxInstructionRunes 是实例 instruction 参数与模板 default_instruction 的长度上限（字符数，C.7、C.10）。
const MaxInstructionRunes = 2000

// UsesPlaceholder 报告提示词正文是否含占位符 {name}（括号内允许空白）。
func UsesPlaceholder(body, name string) bool { return usesPlaceholder(body, name) }

func usesPlaceholder(body, name string) bool {
	for _, mt := range placeholder.FindAllStringSubmatch(body, -1) {
		if mt[1] == name {
			return true
		}
	}
	return false
}

func declaresInstruction(params map[string]any) bool {
	props, _ := params["properties"].(map[string]any)
	ins, _ := props["instruction"].(map[string]any)
	return ins["type"] == "string"
}

func parsePrompt(data []byte) (Prompt, error) {
	head, body, ok := splitFrontMatter(data)
	if !ok {
		return Prompt{}, errors.New("front matter (--- ... ---) is required")
	}
	var m PromptMeta
	if err := decodeStrict(head, &m); err != nil {
		return Prompt{}, fmt.Errorf("front matter: %w", err)
	}
	for _, mt := range placeholder.FindAllStringSubmatch(body, -1) {
		if !promptPlaceholders[mt[1]] {
			return Prompt{}, fmt.Errorf("unknown placeholder {%s}; allowed: item_id, run_id, project_id, materials_path, instruction_path", mt[1])
		}
	}
	if err := checkPromptMeta(&m); err != nil {
		return Prompt{}, err
	}
	return Prompt{Meta: m, Body: body}, nil
}

func splitFrontMatter(data []byte) (head []byte, body string, ok bool) {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return nil, "", false
	}
	rest := s[4:]
	i := strings.Index(rest, "\n---")
	if i < 0 {
		return nil, "", false
	}
	after := rest[i+4:]
	if after != "" && !strings.HasPrefix(after, "\n") {
		return nil, "", false
	}
	return []byte(rest[:i]), strings.TrimPrefix(after, "\n"), true
}

func checkPromptMeta(m *PromptMeta) error {
	switch {
	case m.Agent != "" && m.RunAs != "":
		return errors.New("declare either agent or run_as, not both")
	case m.Agent == "" && m.RunAs == "":
		return errors.New("agent or run_as is required")
	}
	if m.EventStats != "" && m.EventStats != "proposal_outcome" {
		return fmt.Errorf("event_stats %q must be proposal_outcome", m.EventStats)
	}
	if m.Cwd != "" && m.Cwd != "run_dir" && m.Cwd != "project_checkout" {
		return fmt.Errorf("cwd %q must be run_dir or project_checkout", m.Cwd)
	}
	if err := removedFields(m); err != nil {
		return err
	}
	switch {
	case m.Agent != "task" && (len(m.ResultFields) > 0 || m.ResultMaterial):
		return errors.New("result_fields and result_material are only for task prompts")
	case len(m.ResultFields) > 0 && m.ResultMaterial:
		return errors.New("declare either result_fields or result_material, not both")
	case m.DefaultInstruction != "" && m.Agent != "task":
		return errors.New("default_instruction is only for task prompts")
	case utf8.RuneCountInString(m.DefaultInstruction) > MaxInstructionRunes:
		return fmt.Errorf("default_instruction is longer than %d characters", MaxInstructionRunes)
	case len(m.Materials) > 0 && m.Agent != "task":
		return errors.New("materials is only for task prompts")
	}
	for _, n := range m.Materials {
		if !slices.Contains(MaterialNames, n) {
			return fmt.Errorf("materials %q is not one of %s", n, strings.Join(MaterialNames, ", "))
		}
	}
	for _, f := range m.ResultFields {
		if !resultField.MatchString(f) {
			return fmt.Errorf("result_fields %q must be a top-level key or a[].b", f)
		}
	}
	if m.RunAs != "" {
		if m.RunAs != "main_session" {
			return fmt.Errorf("run_as %q must be main_session", m.RunAs)
		}
		if m.EventStats != "" {
			return errors.New("event_stats is only allowed on judge prompts")
		}
		if m.hasJudgeFields() {
			return errors.New("run_as main_session cannot carry judge fields")
		}
		return nil
	}
	switch m.Agent {
	case "judge":
		if m.QuestionType != "yes_no" {
			return fmt.Errorf("a judge prompt needs question_type yes_no (the judge endpoint answers yes/no questions only), got %q", m.QuestionType)
		}
		if err := checkJudge(m); err != nil {
			return err
		}
	case "task":
		if m.hasJudgeFields() || m.EventStats != "" {
			return errors.New("judge fields and event_stats are not for task prompts")
		}
	default:
		return fmt.Errorf("agent %q must be judge or task", m.Agent)
	}
	if m.Agent != "task" && (m.Access != "" || m.Cwd != "") {
		return errors.New("access and cwd are only for task prompts")
	}
	return nil
}

func (m *PromptMeta) hasJudgeFields() bool {
	return m.QuestionType != "" || m.AnswerBy != nil || m.Band != nil ||
		m.OnUndecided != nil || m.SingleShot || m.Criteria != ""
}

// removedFields 拒绝 v0.1 的写法并给出 C.7 的对应写法。所有问题一次列全。
func removedFields(m *PromptMeta) error {
	var bad []string
	if m.ConfidenceThreshold != nil {
		bad = append(bad, "confidence_threshold is removed: for yes_no questions use band and answer_by (the kernel no longer reads the model's self-reported confidence)")
	}
	if m.EscalateTo != "" {
		bad = append(bad, "escalate_to is removed: write the next step after a verdict in the rule that uses it (source rule draft/extract, rule do[])")
	}
	if m.Agent == "generate" {
		bad = append(bad, "agent generate is removed: the kernel calls no generation model; write the text in a task prompt (a background run) or let the writer fill it in")
	}
	if m.Choices != nil {
		bad = append(bad, "choices is removed: the judge endpoint answers yes/no questions only (question_type yes_no)")
	}
	if m.OutputSchema != nil || m.RelayTo != "" || m.Tools != nil {
		bad = append(bad, "output_schema, relay_to and tools are removed with generate prompts")
	}
	if m.Agent == "judge" && m.OnUndecided == nil {
		bad = append(bad, "on_undecided is required on judge prompts: set the more conservative answer (yes or no) used when the judge endpoint does not decide")
	}
	if len(bad) == 0 {
		return nil
	}
	return errors.New(strings.Join(bad, "; "))
}

// checkJudge 校验判断型字段（C.7、C.11），并补全 answer_by 缺省与 band 的单端写法。
func checkJudge(m *PromptMeta) error {
	if m.AnswerBy == nil {
		m.AnswerBy = []string{"classifier"}
	}
	if len(m.AnswerBy) != 1 || m.AnswerBy[0] != "classifier" {
		return fmt.Errorf("answer_by %v must be [classifier]: the kernel keeps only the judge endpoint (answer_by chat is removed)", m.AnswerBy)
	}
	if m.Band != nil {
		lo, hi := m.Band.Low, m.Band.High
		if lo == nil && hi == nil {
			return errors.New("band needs low or high")
		}
		if lo == nil {
			lo = hi
		}
		if hi == nil {
			hi = lo
		}
		if *lo < 0 || *lo > 1 || *hi < 0 || *hi > 1 {
			return errors.New("band low and high must be within 0..1")
		}
		if *lo > *hi {
			return errors.New("band low must not exceed high")
		}
		m.Band = &Band{Low: lo, High: hi}
	}
	if v, _ := m.OnUndecided.(string); v != "yes" && v != "no" {
		return fmt.Errorf("on_undecided %v must be yes or no", m.OnUndecided)
	}
	return nil
}

// Condition 是来源规则 where[] 里的一条字段条件（C.5）：平铺的比较，不是表达式。
type Condition struct {
	Field string `yaml:"field"`
	Op    string `yaml:"op"`
	Value any    `yaml:"value"`
}

// EventFields 是 where[] 可引用的标准事件顶层字段；此外还有 metrics.<指标名>。
var EventFields = []string{"type", "subject", "summary", "detail", "link", "sender", "sender_verified", "merge_key", "source"}

// MetricName 返回 field 是 metrics.<名> 时的指标名。
func MetricName(field string) (string, bool) {
	n, ok := strings.CutPrefix(field, "metrics.")
	return n, ok && n != ""
}

// IsChangeOp 报告 op 是否是与同一序列上一次取值比较的变化类条件。
func IsChangeOp(op string) bool {
	return op == "changed" || op == "crosses_above" || op == "crosses_below"
}

func (c Condition) check(where string) error {
	_, isMetric := MetricName(c.Field)
	if !isMetric && !slices.Contains(EventFields, c.Field) {
		return fmt.Errorf("%s: field %q must be a standard event field (%s) or metrics.<name>", where, c.Field, strings.Join(EventFields, ", "))
	}
	_, isInt := c.Value.(int)
	_, isFloat := c.Value.(float64)
	numeric := isInt || isFloat
	switch c.Op {
	case "contains", "prefix":
		if isMetric || c.Field == "sender_verified" {
			return fmt.Errorf("%s: op %s compares text and cannot be used on %s", where, c.Op, c.Field)
		}
		if s, ok := c.Value.(string); !ok || s == "" {
			return fmt.Errorf("%s: op %s needs a non-empty string value", where, c.Op)
		}
	case "eq", "ne":
		switch c.Value.(type) {
		case string, bool, int, float64:
			return nil
		}
		return fmt.Errorf("%s: op %s needs a scalar value", where, c.Op)
	case "in":
		l, ok := c.Value.([]any)
		if !ok || len(l) == 0 {
			return fmt.Errorf("%s: op in needs a non-empty list value", where)
		}
		return nil
	case "gt", "gte", "lt", "lte":
		if !isMetric || !numeric {
			return fmt.Errorf("%s: op %s compares a number and can only be used on metrics.<name>", where, c.Op)
		}
	case "changed":
		if !isMetric {
			return fmt.Errorf("%s: op changed can only be used on metrics.<name>", where)
		}
		if c.Value != nil {
			return fmt.Errorf("%s: op changed takes no value", where)
		}
	case "crosses_above", "crosses_below":
		if !isMetric {
			return fmt.Errorf("%s: op %s can only be used on metrics.<name>", where, c.Op)
		}
		if !numeric {
			return fmt.Errorf("%s: op %s needs a numeric value", where, c.Op)
		}
	default:
		return fmt.Errorf("%s: op %q must be eq, ne, in, contains, prefix, gt, gte, lt, lte, changed, crosses_above or crosses_below", where, c.Op)
	}
	return nil
}
