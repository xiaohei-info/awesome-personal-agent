// Package projects 是项目与 repos 属性（设计 §6.5、§12.1、§14.7）：持久化、命令、以及
// "当前目录到项目"的映射（§7.6）。所有写入经命令模型登记的命令，授权与事件由管线负责。
//
// repos 不是独立实体，作为项目行内的 JSON 列表存储；allowed_executors 三态
// （未设置 / 空列表 / 名单）以 JSON 文本存储，"null" 即未设置，保证读回与写入一致。
package projects

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Module 是本模块在存储层登记的迁移。
var Module = store.Module{Name: "projects", Migrations: []store.Migration{{
	Version: 1, Name: "create-projects",
	SQL: `CREATE TABLE projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	intro TEXT NOT NULL,
	tags TEXT NOT NULL,
	status TEXT NOT NULL,
	repos TEXT NOT NULL,
	allowed_executors TEXT NOT NULL,
	capture INTEGER NOT NULL
) WITHOUT ROWID;`,
}, {
	// 账本结构版本 3（§6.5）：对话捕获送外部端点的范围；空串即未选择，已有项目升级后都是未选择（§14.14）。
	Version: 2, Ledger: 3, Name: "ledger-v3-capture-outbound",
	SQL: `ALTER TABLE projects ADD COLUMN capture_outbound TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 5（§6.5、§14.7）：按机器或 harness 匹配的项目名单。默认为空，名单判定与升级前一致。
	Version: 3, Ledger: 5, Name: "ledger-v5-allowed-executor-match",
	SQL: `ALTER TABLE projects ADD COLUMN allowed_executor_match TEXT NOT NULL DEFAULT '[]';`,
}, {
	// 账本结构版本 10（§6.5）：系统角色标记（目前仅 "inbox"），部分唯一索引保证全局至多一个内置 Inbox。
	Version: 4, Ledger: 10, Name: "ledger-v10-project-system-role",
	SQL: `ALTER TABLE projects ADD COLUMN system_role TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX projects_system_role ON projects(system_role) WHERE system_role <> '';`,
}, {
	// Ledger structure version 24 (W29, §6.5): a project's automatic-progression settings as one JSON object, written only
	// by project.automation (owner-only). Existing projects read the empty object: no project override.
	Version: 5, Ledger: 24, Name: "ledger-v24-project-automation",
	SQL: `ALTER TABLE projects ADD COLUMN automation TEXT NOT NULL DEFAULT '{}';`,
}}}

const (
	// InboxDefaultID 与 InboxDefaultName 是全新账本初始化内置 Inbox 时使用的标识与显示名。
	InboxDefaultID   = "prj_inbox"
	InboxDefaultName = "Inbox"
	// CmdEnsureInbox 是启动时确保内置 Inbox 存在的系统内部命令（认领既有收件箱或新建）。
	CmdEnsureInbox = "project.inbox.ensure"
)

// EnsureInbox 确保账本存在唯一的内置 Inbox（§6.5、§16.5）：
// 已有 system_role='inbox' 时直接返回；否则原地认领无仓库的活跃同名项目（"Inbox"/"收件箱"）并将显示名统一为 Inbox，
// 若无匹配则创建 prj_inbox。经系统命令落账并记 project.updated，保持事件折叠一致且幂等。
func EnsureInbox(ctx context.Context, x *command.Executor, st *store.Store, owner string) (string, error) {
	var existing string
	if err := st.View(ctx, func(tx *store.Tx) error {
		id, ok, err := InboxID(tx)
		if ok {
			existing = id
		}
		return err
	}); err != nil {
		return "", err
	}
	if existing != "" {
		return existing, nil
	}
	system := command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock, OnBehalfOf: owner},
		Level: authz.LevelDelegate}
	res, err := x.Do(ctx, command.Request{Identity: system, Command: CmdEnsureInbox, Input: json.RawMessage(`{}`),
		IdemKey: "defaults:inbox:ensure", Owner: owner})
	if err != nil {
		return "", fmt.Errorf("projects: ensure inbox: %w", err)
	}
	var out ref
	if err := json.Unmarshal(res.Value, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

func notFound(id string) error {
	return domain.NewError(domain.CodeNotFound, "project "+id+" does not exist", "list projects and retry")
}

func conflict(why string) error {
	return domain.NewError(domain.CodeConflict, why, "re-read the project and retry")
}

// ---- 读 ----

// cols are the columns read. The columns capture and capture_outbound of the retired chat capture stay in the table
// (migrations only add); they are no longer read, and saving a project keeps what they hold (§16.5).
const cols = "id, name, intro, tags, status, repos, allowed_executors, allowed_executor_match, system_role, automation"

// automation is the JSON of the automation column (§6.5): the project's automatic-progression settings and the pending
// draft (a key added without a ledger structure change; rows without it read no draft). NotifySession is kept here for the
// same reason, though it is not an automation setting: no structure change, so an older binary still opens the ledger.
type automation struct {
	Autonomy     map[string]string              `json:"autonomy,omitempty"`
	RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
	SmallChange  *domain.SmallChange            `json:"small_change,omitempty"`
	ReleaseTrain *domain.ReleaseTrain           `json:"release_train,omitempty"`
	Draft        *domain.AutomationDraft        `json:"draft,omitempty"`

	NotifySession string `json:"notify_session,omitempty"`
}

func scan(r *store.Rows) (domain.Project, error) {
	var p domain.Project
	var tags, status, repos, allowed, match, auto string
	if err := r.Scan(&p.ID, &p.Name, &p.Intro, &tags, &status, &repos, &allowed, &match, &p.SystemRole, &auto); err != nil {
		return p, err
	}
	p.Status = domain.ProjectStatus(status)
	var a automation
	for _, f := range []struct {
		raw string
		dst any
	}{{tags, &p.Tags}, {repos, &p.Repos}, {allowed, &p.AllowedExecutors}, {match, &p.AllowedExecutorMatch}, {auto, &a}} {
		if err := json.Unmarshal([]byte(f.raw), f.dst); err != nil {
			return p, fmt.Errorf("projects: corrupt row %s: %w", p.ID, err)
		}
	}
	p.Autonomy, p.RoleExecutor, p.SmallChange, p.ReleaseTrain, p.AutomationDraft = a.Autonomy, a.RoleExecutor, a.SmallChange, a.ReleaseTrain, a.Draft
	p.NotifySession = a.NotifySession
	if len(p.AllowedExecutorMatch) == 0 {
		p.AllowedExecutorMatch = nil
	}
	return p, nil
}

func query(tx *store.Tx, where string, args ...any) ([]domain.Project, error) {
	r, err := tx.Query("SELECT "+cols+" FROM projects "+where, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []domain.Project
	for r.Next() {
		p, err := scan(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, r.Err()
}

// Get 读取一个项目；不存在返回 not_found。
func Get(tx *store.Tx, id string) (domain.Project, error) {
	ps, err := query(tx, "WHERE id = ?", id)
	if err != nil {
		return domain.Project{}, err
	}
	if len(ps) == 0 {
		return domain.Project{}, notFound(id)
	}
	return ps[0], nil
}

// List 按内置 Inbox 优先、其余按名称（再按 id）排序返回全部项目。
func List(tx *store.Tx) ([]domain.Project, error) {
	return query(tx, "ORDER BY CASE WHEN system_role = 'inbox' THEN 0 ELSE 1 END, name, id")
}

// Inbox 读取内置 Inbox 项目；未初始化时返回 not_found。
func Inbox(tx *store.Tx) (domain.Project, error) {
	ps, err := query(tx, "WHERE system_role = ?", domain.ProjectRoleInbox)
	if err != nil {
		return domain.Project{}, err
	}
	if len(ps) == 0 {
		return domain.Project{}, notFound(InboxDefaultID)
	}
	return ps[0], nil
}

// InboxID 返回内置 Inbox 项目的 id；未初始化（或最小单测未挂载 projects 表）时 ok 为 false。
func InboxID(tx *store.Tx) (string, bool, error) {
	ps, err := query(tx, "WHERE system_role = ?", domain.ProjectRoleInbox)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return "", false, nil
		}
		return "", false, err
	}
	if len(ps) == 0 {
		return "", false, nil
	}
	return ps[0].ID, true, nil
}

// ByRemote 按仓库身份找到所属项目（来源事件归属，§6.5）。仓库全局唯一，所以至多一个。
func ByRemote(tx *store.Tx, remote string) (domain.Project, bool, error) {
	p, _, ok, err := RepoOf(tx, remote)
	return p, ok, err
}

// RepoOf 按仓库身份找到所属项目与登记项。登记项的 Remote 是这个仓库在账本里的唯一写法。
func RepoOf(tx *store.Tx, remote string) (domain.Project, domain.Repo, bool, error) {
	ps, err := List(tx)
	if err != nil {
		return domain.Project{}, domain.Repo{}, false, err
	}
	p, r, ok := Find(ps, remote)
	return p, r, ok, nil
}

func save(tx *store.Tx, p domain.Project, insert bool) error {
	enc := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	verb := "INSERT"
	if !insert {
		verb = "INSERT OR REPLACE"
	}
	match := p.AllowedExecutorMatch
	if match == nil {
		match = []domain.ExecutorMatch{}
	}
	_, err := tx.Exec(verb+" INTO projects ("+cols+", capture, capture_outbound) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?,"+
		" COALESCE((SELECT capture FROM projects WHERE id = ?), 0), COALESCE((SELECT capture_outbound FROM projects WHERE id = ?), ''))",
		p.ID, p.Name, p.Intro, enc(p.Tags), string(p.Status), enc(p.Repos), enc(p.AllowedExecutors), enc(match), p.SystemRole,
		enc(automation{Autonomy: p.Autonomy, RoleExecutor: p.RoleExecutor, SmallChange: p.SmallChange, ReleaseTrain: p.ReleaseTrain, Draft: p.AutomationDraft,
			NotifySession: p.NotifySession}), p.ID, p.ID)
	return err
}

// ---- 运行的工作目录（附录 C.7 的 cwd） ----

// WorkDir 是运行 cwd 取值的唯一解析，任务型与后台运行共用。cwd=project_checkout 时返回项目在 host 上的检出路径
// （repo 非空时按 SameRepo 匹配该仓，为空时取首仓），没有时 refuse 给出不拉起的原因；其他取值 dir 为空，运行在自己的运行目录。
func WorkDir(cwd string, p *domain.Project, repo, host string) (dir, refuse string) {
	if cwd != "project_checkout" {
		return "", ""
	}
	if p != nil {
		if repo == "" {
			if c := p.LocalCheckout(host); c != nil {
				return c.Path, ""
			}
		} else {
			for _, r := range p.Repos {
				if !SameRepo(r.Remote, repo) {
					continue
				}
				for _, c := range r.Checkouts {
					if c.Host == host {
						return c.Path, ""
					}
				}
				break
			}
			return "", domain.T("项目仓库 "+repo+" 在本机（"+host+"）没有可用的检出目录", "repository "+repo+" has no usable checkout on this host ("+host+")")
		}
	}
	return "", domain.T("项目在本机（"+host+"）没有可用的检出目录", "the project has no usable checkout on this host ("+host+")")
}

// RemoteRepo resolves the repository remote and checkout path on host for a project (§13.6): when repo is non-empty,
// it matches that repository via SameRepo (returning empty if the project does not register it); when repo is empty,
// it returns the first repository with a checkout on host, otherwise the project's first repository with no checkout.
func RemoteRepo(p *domain.Project, repo, host string) (remote, checkout string) {
	if p == nil || len(p.Repos) == 0 {
		return "", ""
	}
	if repo != "" {
		for _, r := range p.Repos {
			if !SameRepo(r.Remote, repo) {
				continue
			}
			for _, c := range r.Checkouts {
				if c.Host == host {
					return r.Remote, c.Path
				}
			}
			return r.Remote, ""
		}
		return "", ""
	}
	for _, r := range p.Repos {
		for _, c := range r.Checkouts {
			if c.Host == host {
				return r.Remote, c.Path
			}
		}
	}
	return p.Repos[0].Remote, ""
}

// ---- 当前目录到项目的映射（§7.6） ----

// Scope 是映射的输入。Host 是本机主机名，由调用方提供。
type Scope struct {
	Flag string // --project
	Cwd  string
	Host string
}

// Resolve 返回作用域项目 id，空串表示无项目作用域。顺序：显式指定（Flag）→
// 本机检出的最长前缀 → 不猜。显式指定的项目不存在是错误，不回退；同一最长前缀命中多个项目也是错误。
func Resolve(tx *store.Tx, s Scope) (string, error) {
	if s.Flag != "" {
		p, err := Get(tx, s.Flag)
		return p.ID, err
	}
	if s.Cwd == "" {
		return "", nil
	}
	if !filepath.IsAbs(s.Cwd) {
		return "", invalid("current directory must be an absolute path")
	}
	cwd := filepath.Clean(s.Cwd)
	ps, err := List(tx)
	if err != nil {
		return "", err
	}
	best, owners := -1, map[string]bool{}
	for _, p := range ps {
		for _, r := range p.Repos {
			for _, c := range r.Checkouts {
				if c.Host != s.Host || !inside(cwd, c.Path) {
					continue
				}
				switch n := len(c.Path); {
				case n > best:
					best, owners = n, map[string]bool{p.ID: true}
				case n == best:
					owners[p.ID] = true
				}
			}
		}
	}
	switch len(owners) {
	case 0:
		return "", nil
	case 1:
		for id := range owners {
			return id, nil
		}
	}
	return "", conflict("current directory matches checkouts of more than one project; pass --project")
}

// ResolveOrInbox 先按 Resolve 精确解析（显式指定不存在报错、目录冲突报错，绝不静默降级）；
// 未命中任何项目时兜底返回内置 Inbox 项目（fallback 为 true）。
func ResolveOrInbox(tx *store.Tx, s Scope) (id string, fallback bool, err error) {
	id, err = Resolve(tx, s)
	if err != nil || id != "" {
		return id, false, err
	}
	p, err := Inbox(tx)
	if err != nil {
		return "", false, err
	}
	return p.ID, true, nil
}

func inside(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// ---- 命令 ----

func decode(in json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad input: " + err.Error())
	}
	return nil
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "prj_" + hex.EncodeToString(b), nil
}

// settingsIn are a project's automatic-progression settings as a whole, shared by setting them and proposing a draft.
type settingsIn struct {
	Autonomy     map[string]string              `json:"autonomy"`
	RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
	SmallChange  *domain.SmallChange            `json:"small_change,omitempty"`
	ReleaseTrain *domain.ReleaseTrain           `json:"release_train,omitempty"`
}

// automationIn is the input of project.automation. Draft, when given, is the id of the pending draft this write confirms:
// the settings written are the body (the owner may have edited the draft), and the draft is cleared.
type automationIn struct {
	ID string `json:"id"`
	settingsIn
	Draft string `json:"draft,omitempty"`
}

// proposeIn is the input of project.automation.propose: a draft of the whole settings, with why.
type proposeIn struct {
	ID string `json:"id"`
	settingsIn
	Reason string `json:"reason"`
}

// discardIn is the input of project.automation.discard: the draft the caller saw.
type discardIn struct {
	ID    string `json:"id"`
	Draft string `json:"draft"`
}

var playbookID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// normalized are the settings as stored: no empty autonomy map, every executor of the role pools trimmed.
func (v settingsIn) normalized() (autonomy map[string]string, roles map[string]domain.ExecutorPool) {
	if len(v.Autonomy) > 0 {
		autonomy = v.Autonomy
	}
	for r, pool := range v.RoleExecutor {
		if roles == nil {
			roles = map[string]domain.ExecutorPool{}
		}
		roles[r] = pool.Normalized()
	}
	return autonomy, roles
}

// automationObject is the authorization object of the commands that carry settings: the project, with every executor
// of the role pools as followers so that each is checked against the project's allowed executors (exit code 21, §14.7).
func automationObject(tx *store.Tx, id string, roles map[string]domain.ExecutorPool) (authz.Object, error) {
	if id == "" {
		return authz.Object{}, invalid("project id is required")
	}
	p, err := Get(tx, id)
	if err != nil {
		return authz.Object{}, err
	}
	o := authz.Object{ID: id}
	for _, pool := range roles {
		for _, e := range pool.Normalized().Executors() {
			if e != "" && !slices.Contains(o.Followers, e) {
				o.Followers = append(o.Followers, e)
			}
		}
	}
	slices.Sort(o.Followers)
	if len(o.Followers) > 0 {
		o.ProjectInfo = &p
	}
	return o, nil
}

// settingsActions: changing or proposing settings, plus the allowed-executor check of the role executors.
func settingsActions(*store.Tx, command.Caller, authz.Object, json.RawMessage) []authz.Action {
	return []authz.Action{authz.ActionChangeSettings, authz.ActionRunnerTask}
}

// pendingDraft checks that id names the project's pending draft (confirming or discarding exactly what the caller saw).
func pendingDraft(tx *store.Tx, project, id string) error {
	if id == "" {
		return invalid("draft is required: the id of the pending draft")
	}
	p, err := Get(tx, project)
	if err != nil {
		return err
	}
	if p.AutomationDraft == nil || p.AutomationDraft.ID != id {
		return conflict("draft " + id + " is not the project's pending automation draft (it was replaced, confirmed or discarded)")
	}
	return nil
}

// automationPage is where the owner handles a project's draft: the project page's Automatic progression section.
func automationPage(_ *store.Tx, o authz.Object, _ json.RawMessage) string {
	return "/projects/" + o.ID + "#automation"
}

func newDraftID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "drf_" + hex.EncodeToString(b), nil
}

// check validates the settings (§6.5): roles name executor ids, paths are usable patterns, limits within range.
func (v settingsIn) check() error {
	if err := policy.CheckAutonomyRows("autonomy", v.Autonomy); err != nil {
		return invalid(err.Error())
	}
	for r, pool := range v.RoleExecutor {
		if !policy.RoleName.MatchString(r) {
			return invalid("role_executor: role " + strconv.Quote(r) + " needs a name (lowercase letters, digits, _) and an executor id")
		}
		if why := pool.Normalized().Check(); why != "" {
			return invalid("role_executor: role " + strconv.Quote(r) + " " + why)
		}
	}
	paths := func(field string, ps []string) error {
		if len(ps) > domain.MaxAutomationPaths {
			return invalid(field + ": at most 100 paths")
		}
		for _, p := range ps {
			if !domain.ValidPathPattern(p) {
				return invalid(field + ": " + strconv.Quote(p) + " is not a path pattern")
			}
		}
		return nil
	}
	if c := v.SmallChange; c != nil {
		if err := paths("small_change.core_paths", c.CorePaths); err != nil {
			return err
		}
		if err := paths("small_change.low_risk_paths", c.LowRiskPaths); err != nil {
			return err
		}
		if c.MaxFiles < 0 || c.MaxFiles > domain.MaxSmallChangeFiles || c.MaxLines < 0 || c.MaxLines > domain.MaxSmallChangeLines {
			return invalid("small_change: max_files and max_lines must be 0 (default) or positive and within range")
		}
	}
	if t := v.ReleaseTrain; t != nil {
		if err := paths("release_train.runtime_paths", t.RuntimePaths); err != nil {
			return err
		}
		if t.QuietMin < 0 || t.QuietMin > domain.MaxTrainQuietMin || t.MaxWaitHours < 0 || t.MaxWaitHours > domain.MaxTrainMaxWaitHours {
			return invalid("release_train: quiet_min and max_wait_hours must be 0 (default) or positive and within range")
		}
		if t.Playbook != "" && !playbookID.MatchString(t.Playbook) {
			return invalid("release_train.playbook: " + strconv.Quote(t.Playbook) + " is not a playbook id")
		}
	}
	return nil
}

type ref struct {
	ID string `json:"id"`
}

type createIn struct {
	Name   string               `json:"name"`
	Intro  string               `json:"intro"`
	Tags   []string             `json:"tags"`
	Status domain.ProjectStatus `json:"status"`
}

type updateIn struct {
	ID     string                `json:"id"`
	Name   *string               `json:"name"`
	Intro  *string               `json:"intro"`
	Tags   *[]string             `json:"tags"`
	Status *domain.ProjectStatus `json:"status"`
}

type repoIn struct {
	ID     string `json:"id"`
	Remote string `json:"remote"`
}

// repoBaseIn is the input of project.repo.add (base optional) and project.repo.update (base required, "" clears it).
type repoBaseIn struct {
	repoIn
	Base *string `json:"base"`
}

type checkoutIn struct {
	ID     string `json:"id"`
	Remote string `json:"remote"`
	Host   string `json:"host"`
	Path   string `json:"path"`
}

type executorsIn struct {
	ID        string          `json:"id"`
	Executors json.RawMessage `json:"executors"` // 必须出现：null 为不限制，[] 为只能指派给本人
	// Match 是按机器或 harness 的匹配规则，可缺省（等于不设）；非空时名单生效（§14.7）。
	Match []domain.ExecutorMatch `json:"match"`
}

type notifySessionIn struct {
	ID      string  `json:"id"`
	Session *string `json:"session"` // required; "" goes back to the main conversation
}

func orEmpty(m []domain.ExecutorMatch) []domain.ExecutorMatch {
	if m == nil {
		return []domain.ExecutorMatch{}
	}
	return m
}

func validStatus(s domain.ProjectStatus) bool {
	return s == domain.ProjectActive || s == domain.ProjectPaused || s == domain.ProjectArchived
}

func validName(s string) error {
	if strings.TrimSpace(s) == "" {
		return invalid("name is required")
	}
	return nil
}

func validTags(ts []string) error {
	for _, t := range ts {
		if strings.TrimSpace(t) == "" {
			return invalid("tags must not be blank")
		}
	}
	return nil
}

func validRemote(s string) error {
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return invalid("remote must be a non-empty address without whitespace")
	}
	return nil
}

func validBase(b *string) error {
	if b != nil && *b != "" && !domain.ValidBranch(*b) {
		return invalid("base: " + strconv.Quote(*b) + " is not a branch name")
	}
	return nil
}

func validCheckout(c domain.Checkout) error {
	if strings.TrimSpace(c.Host) == "" {
		return invalid("host is required")
	}
	if !filepath.IsAbs(c.Path) || filepath.Clean(c.Path) != c.Path {
		return invalid("path must be an absolute, clean path")
	}
	return nil
}

// objectOf 为已存在的项目命令解析授权对象；id 必须存在。
func objectOf[T any](id func(T) string) func(*store.Tx, json.RawMessage) (authz.Object, error) {
	return func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
		var v T
		if err := decode(in, &v); err != nil {
			return authz.Object{}, err
		}
		if id(v) == "" {
			return authz.Object{}, invalid("project id is required")
		}
		if _, err := Get(tx, id(v)); err != nil {
			return authz.Object{}, err
		}
		return authz.Object{ID: id(v)}, nil
	}
}

func snapshot(op string, p domain.Project) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"op": op, "project": p})
	return b
}

// edit 读出项目、交给 fn 修改、写回并记 project.updated。
func edit(c *command.Ctx, op string, fn func(*domain.Project) error) (any, error) {
	p, err := Get(c.Tx, c.Object.ID)
	if err != nil {
		return nil, err
	}
	if err := fn(&p); err != nil {
		return nil, err
	}
	if err := save(c.Tx, p, false); err != nil {
		return nil, err
	}
	if _, err := c.Emit(domain.Event{Type: domain.EvProjectUpdated, Object: p.ID, Payload: snapshot(op, p)}); err != nil {
		return nil, err
	}
	return ref{p.ID}, nil
}

func repoIndex(p *domain.Project, remote string) int {
	_, r, ok := Find([]domain.Project{*p}, remote)
	if !ok {
		return -1
	}
	return slices.IndexFunc(p.Repos, func(x domain.Repo) bool { return x.Remote == r.Remote })
}

// repoOwner 返回已登记了同一仓库的项目。比 Find 严：简写同时对上多个站点时，新增也算冲突。
func repoOwner(tx *store.Tx, remote string) (string, error) {
	ps, err := List(tx)
	if err != nil {
		return "", err
	}
	for _, p := range ps {
		if slices.ContainsFunc(p.Repos, func(r domain.Repo) bool { return SameRepo(r.Remote, remote) }) {
			return p.ID, nil
		}
	}
	return "", nil
}

// Register 在命令执行器上登记本模块的全部命令。
//
// 档位（§14.3）：建项目、改项目信息、登记检出是一档；改对话捕获开关是 3a；远程仓库、对话外发范围、
// 项目允许的执行者是 3b（只在 Web，再输口令）。allowed_executors 只有 project.allowed_executors.set 一条写入路径（§14.7）。
func Register(x *command.Executor) error {
	specs := []command.Spec{
		{Name: "project.create", Action: authz.ActionManageProject, Group: authz.GroupOrganize, Page: "/projects",
			Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
				var v createIn
				return authz.Object{}, decode(in, &v)
			},
			Validate: func(_ *store.Tx, _ authz.Object, in json.RawMessage) error {
				var v createIn
				_ = decode(in, &v)
				if v.Status != "" && !validStatus(v.Status) {
					return invalid("unknown status " + string(v.Status))
				}
				if err := validName(v.Name); err != nil {
					return err
				}
				return validTags(v.Tags)
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v createIn
				_ = decode(c.Input, &v)
				id, err := newID()
				if err != nil {
					return nil, err
				}
				if v.Status == "" {
					v.Status = domain.ProjectActive
				}
				p := domain.Project{ID: id, Name: v.Name, Intro: v.Intro, Tags: v.Tags, Status: v.Status}
				if err := save(c.Tx, p, true); err != nil {
					return nil, err
				}
				if _, err := c.Emit(domain.Event{Type: domain.EvProjectUpdated, Object: id, Payload: snapshot("create", p)}); err != nil {
					return nil, err
				}
				return ref{id}, nil
			}},
		{Name: "project.update", Action: authz.ActionManageProject, Group: authz.GroupOrganize, Page: "/projects",
			Object: objectOf(func(v updateIn) string { return v.ID }),
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v updateIn
				_ = decode(in, &v)
				if v.Name == nil && v.Intro == nil && v.Tags == nil && v.Status == nil {
					return invalid("nothing to update")
				}
				if v.Name != nil {
					if err := validName(*v.Name); err != nil {
						return err
					}
				}
				if v.Status != nil && !validStatus(*v.Status) {
					return invalid("unknown status " + string(*v.Status))
				}
				if v.Status != nil && *v.Status != domain.ProjectActive {
					if p, err := Get(tx, o.ID); err != nil {
						return err
					} else if p.IsInbox() {
						return invalid("inbox project cannot be paused or archived")
					}
				}
				if v.Tags != nil {
					return validTags(*v.Tags)
				}
				return nil
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v updateIn
				_ = decode(c.Input, &v)
				return edit(c, "update", func(p *domain.Project) error {
					if v.Name != nil {
						p.Name = *v.Name
					}
					if v.Intro != nil {
						p.Intro = *v.Intro
					}
					if v.Tags != nil {
						p.Tags = *v.Tags
					}
					if v.Status != nil {
						p.Status = *v.Status
					}
					return nil
				})
			}},
		{Name: "project.repo.add", Action: authz.ActionManageProject, Group: authz.GroupAgents, Page: "/projects",
			Object: objectOf(func(v repoBaseIn) string { return v.ID }),
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v repoBaseIn
				_ = decode(in, &v)
				if p, err := Get(tx, o.ID); err != nil {
					return err
				} else if p.IsInbox() {
					return invalid("inbox project cannot bind repositories or checkouts")
				}
				if err := validBase(v.Base); err != nil {
					return err
				}
				return validRemote(v.Remote)
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v repoBaseIn
				_ = decode(c.Input, &v)
				if owner, err := repoOwner(c.Tx, v.Remote); err != nil {
					return nil, err
				} else if owner != "" {
					return nil, conflict("remote is already registered in project " + owner)
				}
				return edit(c, "repo.add", func(p *domain.Project) error {
					r := domain.Repo{Remote: v.Remote}
					if v.Base != nil {
						r.Base = *v.Base
					}
					p.Repos = append(p.Repos, r)
					return nil
				})
			}},
		// The base branch of a registered repository: flows started from then on take it; flows in progress keep theirs.
		{Name: "project.repo.update", Action: authz.ActionManageProject, Group: authz.GroupAgents, Page: "/projects",
			Object: objectOf(func(v repoBaseIn) string { return v.ID }),
			Validate: func(_ *store.Tx, _ authz.Object, in json.RawMessage) error {
				var v repoBaseIn
				_ = decode(in, &v)
				if v.Base == nil {
					return invalid("base is required: a branch name, or \"\" for the repository's default branch")
				}
				return validBase(v.Base)
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v repoBaseIn
				_ = decode(c.Input, &v)
				p, err := Get(c.Tx, c.Object.ID)
				if err != nil {
					return nil, err
				}
				i := repoIndex(&p, v.Remote)
				if i < 0 {
					return nil, domain.NewError(domain.CodeNotFound, "remote is not registered in this project", "list the project's repos")
				}
				if p.Repos[i].Base == *v.Base { // unchanged: no event
					return ref{p.ID}, nil
				}
				return edit(c, "repo.update", func(p *domain.Project) error {
					p.Repos[i].Base = *v.Base
					return nil
				})
			}},
		{Name: "project.repo.remove", Action: authz.ActionManageProject, Group: authz.GroupAgents, Page: "/projects",
			Object: objectOf(func(v repoIn) string { return v.ID }),
			Apply: func(c *command.Ctx) (any, error) {
				var v repoIn
				_ = decode(c.Input, &v)
				return edit(c, "repo.remove", func(p *domain.Project) error {
					i := repoIndex(p, v.Remote)
					if i < 0 {
						return domain.NewError(domain.CodeNotFound, "remote is not registered in this project", "list the project's repos")
					}
					p.Repos = slices.Delete(p.Repos, i, i+1)
					return nil
				})
			}},
		{Name: "project.checkout.set", Action: authz.ActionEditCheckout, Group: authz.GroupOrganize,
			Object: objectOf(func(v checkoutIn) string { return v.ID }),
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v checkoutIn
				_ = decode(in, &v)
				if p, err := Get(tx, o.ID); err != nil {
					return err
				} else if p.IsInbox() {
					return invalid("inbox project cannot bind repositories or checkouts")
				}
				return validCheckout(domain.Checkout{Host: v.Host, Path: v.Path})
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v checkoutIn
				_ = decode(c.Input, &v)
				return edit(c, "checkout.set", func(p *domain.Project) error {
					i := repoIndex(p, v.Remote)
					if i < 0 {
						return domain.NewError(domain.CodeNotFound, "remote is not registered in this project", "add the remote first")
					}
					co := domain.Checkout{Host: v.Host, Path: v.Path}
					if !slices.Contains(p.Repos[i].Checkouts, co) {
						p.Repos[i].Checkouts = append(p.Repos[i].Checkouts, co)
					}
					return nil
				})
			}},
		{Name: "project.checkout.remove", Action: authz.ActionEditCheckout, Group: authz.GroupOrganize,
			Object: objectOf(func(v checkoutIn) string { return v.ID }),
			Apply: func(c *command.Ctx) (any, error) {
				var v checkoutIn
				_ = decode(c.Input, &v)
				return edit(c, "checkout.remove", func(p *domain.Project) error {
					i := repoIndex(p, v.Remote)
					if i >= 0 {
						co := domain.Checkout{Host: v.Host, Path: v.Path}
						if j := slices.Index(p.Repos[i].Checkouts, co); j >= 0 {
							p.Repos[i].Checkouts = slices.Delete(p.Repos[i].Checkouts, j, j+1)
							return nil
						}
					}
					return domain.NewError(domain.CodeNotFound, "checkout is not registered in this project", "list the project's repos")
				})
			}},
		{Name: "project.allowed_executors.set", Action: authz.ActionChangeSettings, Group: authz.GroupAgents, Page: "/projects",
			Object: objectOf(func(v executorsIn) string { return v.ID }),
			Validate: func(_ *store.Tx, _ authz.Object, in json.RawMessage) error {
				_, _, err := parseExecutors(in)
				return err
			},
			Apply: func(c *command.Ctx) (any, error) {
				next, match, _ := parseExecutors(c.Input)
				p, err := Get(c.Tx, c.Object.ID)
				if err != nil {
					return nil, err
				}
				before, matchBefore := p.AllowedExecutors, p.AllowedExecutorMatch
				p.AllowedExecutors, p.AllowedExecutorMatch = next, match
				if err := save(c.Tx, p, false); err != nil {
					return nil, err
				}
				payload, _ := json.Marshal(map[string]any{"before": before, "after": next, "match_before": orEmpty(matchBefore), "match_after": orEmpty(match)})
				if _, err := c.Emit(domain.Event{Type: domain.EvProjectAllowedExecutorsChanged, Object: p.ID, Payload: payload}); err != nil {
					return nil, err
				}
				return ref{p.ID}, nil
			}},
		// Where the project's wake notices go (§7.4): a reminder setting like the delivery matrix, so the same group.
		// The event carries the previous value, so the change can be undone from the rule change list (§14.3).
		{Name: "project.notify_session.set", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/projects",
			PageFor: func(_ *store.Tx, o authz.Object, _ json.RawMessage) string { return "/projects/" + o.ID },
			Object: objectOf(func(v notifySessionIn) string { return v.ID }),
			Validate: func(_ *store.Tx, _ authz.Object, in json.RawMessage) error {
				var v notifySessionIn
				_ = decode(in, &v)
				if v.Session == nil {
					return invalid("session is required: a conversation id, or \"\" for the main conversation")
				}
				if !policy.ValidSession(strings.TrimSpace(*v.Session)) {
					return invalid("session: use at most 128 visible ASCII characters without spaces")
				}
				return nil
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v notifySessionIn
				_ = decode(c.Input, &v)
				p, err := Get(c.Tx, c.Object.ID)
				if err != nil {
					return nil, err
				}
				previous := p.NotifySession
				p.NotifySession = strings.TrimSpace(*v.Session)
				if p.NotifySession == previous { // 未变不记事件（幂等）
					return ref{p.ID}, nil
				}
				if err := save(c.Tx, p, false); err != nil {
					return nil, err
				}
				payload, _ := json.Marshal(map[string]any{"op": "notify_session", "project": p, "previous": previous})
				if _, err := c.Emit(domain.Event{Type: domain.EvProjectUpdated, Object: p.ID, Payload: payload}); err != nil {
					return nil, err
				}
				return ref{p.ID}, nil
			}},
		// A project's automatic-progression settings (W29, §6.5): only the owner, on the Web (owner-only: they decide what
		// Agents may do without asking, §14.3). The autonomy rows replace the project's overrides as a whole.
		// The role executors must be allowed in the project (exit code 21, §14.7): they are checked as the executors of
		// the command, for every caller.
		// Carrying draft confirms the pending draft: the body is what takes effect (the owner may have edited it), the
		// draft is cleared, and a draft that is no longer the pending one is a conflict that changes nothing.
		{Name: "project.automation", Action: authz.ActionChangeSettings, Group: authz.GroupOwner, Page: "/projects",
			Actions: settingsActions,
			Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
				var v automationIn
				if err := decode(in, &v); err != nil {
					return authz.Object{}, err
				}
				return automationObject(tx, v.ID, v.RoleExecutor)
			},
			PageFor: automationPage,
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v automationIn
				_ = decode(in, &v)
				if err := v.check(); err != nil {
					return err
				}
				if v.Draft != "" {
					return pendingDraft(tx, o.ID, v.Draft)
				}
				return nil
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v automationIn
				_ = decode(c.Input, &v)
				op := "automation"
				if v.Draft != "" {
					op = "automation.confirm"
				}
				return edit(c, op, func(p *domain.Project) error {
					p.Autonomy, p.RoleExecutor = v.normalized()
					p.SmallChange, p.ReleaseTrain = v.SmallChange, v.ReleaseTrain
					if v.Draft != "" {
						p.AutomationDraft = nil
					}
					return nil
				})
			}},
		// A draft of a project's automatic-progression settings (§6.5): an Agent proposes the whole settings, checked as
		// strictly as project.automation (role executors allowed in the project, exit code 21), stored as the project's
		// pending draft and nothing else: what is in effect and flows in flight do not change. A newer draft replaces it.
		// It is a proposal, like material.commit, so it is "Organize items"; only project.automation makes it take effect.
		{Name: "project.automation.propose", Action: authz.ActionChangeSettings, Group: authz.GroupOrganize, Page: "/projects",
			Actions: settingsActions,
			Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
				var v proposeIn
				if err := decode(in, &v); err != nil {
					return authz.Object{}, err
				}
				return automationObject(tx, v.ID, v.RoleExecutor)
			},
			PageFor: automationPage,
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v proposeIn
				_ = decode(in, &v)
				if v.Autonomy == nil {
					return invalid("autonomy is required: a draft is the whole settings; send {} for no override")
				}
				if strings.TrimSpace(v.Reason) == "" {
					return invalid("reason is required: say why the owner should take this draft")
				}
				if p, err := Get(tx, o.ID); err != nil {
					return err
				} else if p.IsInbox() {
					return invalid("inbox project has no automatic progression")
				}
				return v.check()
			},
			Apply: func(c *command.Ctx) (any, error) {
				var v proposeIn
				_ = decode(c.Input, &v)
				id, err := newDraftID()
				if err != nil {
					return nil, err
				}
				if _, err := edit(c, "automation.propose", func(p *domain.Project) error {
					d := &domain.AutomationDraft{ID: id, SmallChange: v.SmallChange, ReleaseTrain: v.ReleaseTrain,
						Reason: strings.TrimSpace(v.Reason), By: c.Caller.Actor.Principal, Agent: c.Caller.Agent(), At: c.Now().UTC()}
					d.Autonomy, d.RoleExecutor = v.normalized()
					p.AutomationDraft = d
					return nil
				}); err != nil {
					return nil, err
				}
				return map[string]string{"id": c.Object.ID, "draft": id}, nil
			}},
		// Discarding the pending draft is answering a proposal, like revision.reject ("Decide for me"); the settings in
		// effect do not change.
		{Name: "project.automation.discard", Action: authz.ActionAnswerDecision, Group: authz.GroupDecide, Page: "/projects",
			// Project carries the id so that a card limiting Decide for me to some projects is checked against it.
			Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
				o, err := objectOf(func(v discardIn) string { return v.ID })(tx, in)
				o.Project = o.ID
				return o, err
			},
			PageFor: automationPage,
			Validate: func(tx *store.Tx, o authz.Object, in json.RawMessage) error {
				var v discardIn
				_ = decode(in, &v)
				return pendingDraft(tx, o.ID, v.Draft)
			},
			Apply: func(c *command.Ctx) (any, error) {
				return edit(c, "automation.discard", func(p *domain.Project) error {
					p.AutomationDraft = nil
					return nil
				})
			}},
		// 系统内部命令：启动时认领老库收件箱或新建内置 Inbox（§6.5、§16.5）。
		{Name: CmdEnsureInbox, Action: authz.ActionManageProject, Group: authz.GroupInternal,
			Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
				var v struct{}
				return authz.Object{}, decode(in, &v)
			},
			Apply: func(c *command.Ctx) (any, error) {
				if id, ok, err := InboxID(c.Tx); err != nil {
					return nil, err
				} else if ok {
					return ref{id}, nil
				}
				ps, err := List(c.Tx)
				if err != nil {
					return nil, err
				}
				var candidate *domain.Project
				for i := range ps {
					p := ps[i]
					if p.Status != domain.ProjectActive || len(p.Repos) > 0 {
						continue
					}
					n := strings.ToLower(strings.TrimSpace(p.Name))
					if n != "inbox" && n != "收件箱" {
						continue
					}
					if candidate == nil || p.ID < candidate.ID {
						cp := p
						candidate = &cp
					}
				}
				if candidate != nil {
					p := *candidate
					p.SystemRole = domain.ProjectRoleInbox
					p.Name = InboxDefaultName
					if err := save(c.Tx, p, false); err != nil {
						return nil, err
					}
					if _, err := c.Emit(domain.Event{Type: domain.EvProjectUpdated, Object: p.ID, Payload: snapshot("claim_inbox", p)}); err != nil {
						return nil, err
					}
					return ref{p.ID}, nil
				}
				p := domain.Project{ID: InboxDefaultID, Name: InboxDefaultName, Status: domain.ProjectActive, SystemRole: domain.ProjectRoleInbox}
				if err := save(c.Tx, p, true); err != nil {
					return nil, err
				}
				if _, err := c.Emit(domain.Event{Type: domain.EvProjectUpdated, Object: p.ID, Payload: snapshot("create", p)}); err != nil {
					return nil, err
				}
				return ref{p.ID}, nil
			}},
	}
	for _, s := range specs {
		if err := x.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// parseExecutors 把 executors 字段落成三态：null → nil（不限制），[] → 空非 nil，名单 → 去重后的名单。
func parseExecutors(in json.RawMessage) ([]string, []domain.ExecutorMatch, error) {
	var v executorsIn
	if err := decode(in, &v); err != nil {
		return nil, nil, err
	}
	// 按机器、harness 维度匹配已取消（§14.7）：名单只认执行者 id。
	if len(v.Match) > 0 {
		return nil, nil, invalid("match is no longer accepted: list executor ids instead")
	}
	var match []domain.ExecutorMatch
	if len(v.Executors) == 0 {
		return nil, nil, invalid("executors is required: null for unrestricted, [] for owner only")
	}
	var ids []string
	if err := json.Unmarshal(v.Executors, &ids); err != nil {
		return nil, nil, invalid("executors must be null or a list of strings")
	}
	if ids == nil {
		return nil, match, nil
	}
	out := []string{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return nil, nil, invalid("executor ids must not be blank")
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, match, nil
}
