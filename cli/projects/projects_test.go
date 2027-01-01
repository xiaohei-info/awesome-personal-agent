package projects_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apiprojects "github.com/xiaohei-info/awesome-personal-agent/api/projects"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client/clienttest"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	km "github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	kp "github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	_ "modernc.org/sqlite"
)

// kernel 是真实内核（真实存储、命令管线、授权与路由）经 httptest 暴露；CLI 经真实 HTTP 调它。
type kernel struct {
	t   *testing.T
	st  *store.Store
	au  *auth.Auth
	url string
	x   *command.Executor
}

func newKernel(t *testing.T) *kernel {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, kp.Module, proc.Module, core.Module, kitems.Module, km.Module} {
		if err := reg.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	x := command.New(st, nil)
	if err := kp.Register(x); err != nil {
		t.Fatal(err)
	}
	au := auth.New(nil)
	srv, err := core.New(core.Deps{Store: st, Auth: au, Groups: []core.RouteGroup{apiprojects.Routes(st, x, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &kernel{t, st, au, ts.URL, x}
}

func (k *kernel) token(kind auth.Kind) string {
	k.t.Helper()
	var secret string
	if err := k.st.Update(context.Background(), func(tx *store.Tx) error {
		_, s, err := k.au.Issue(tx, auth.Spec{Kind: kind})
		secret = s
		return err
	}); err != nil {
		k.t.Fatal(err)
	}
	return secret
}

type result struct {
	code        int
	out, errOut string
}

func (k *kernel) apa(token string, args ...string) result {
	k.t.Helper()
	vars := map[string]string{"APA_HOME": clienttest.Home(k.t, k.url, token)}
	args = append([]string{"--session", "s1"}, args...)
	var out, errb bytes.Buffer
	env := client.Env{Getenv: func(s string) string { return vars[s] }, UserHome: k.t.TempDir(),
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}
	code := client.Main(args, env)
	return result{code, out.String(), errb.String()}
}

// owner 以 Web 本人（刚验过口令）执行一条命令：远程仓库是外部接入（3b），CLI 的 Agent 钥匙做不了。
func (k *kernel) owner(cmd string, in any) {
	k.t.Helper()
	b, _ := json.Marshal(in)
	if _, err := k.x.Do(context.Background(), command.Request{Identity: command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb},
		Level: authz.LevelWeb, Fresh: true}, Command: cmd, Input: b}); err != nil {
		k.t.Fatalf("%s: %v", cmd, err)
	}
}

func (r result) project(t *testing.T) domain.Project {
	t.Helper()
	var p domain.Project
	if err := json.Unmarshal([]byte(r.out), &p); err != nil || p.ID == "" {
		t.Fatalf("not a project (exit %d): out=%q err=%q", r.code, r.out, r.errOut)
	}
	return p
}

func (k *kernel) mustCreate(token string, args ...string) domain.Project {
	k.t.Helper()
	r := k.apa(token, append([]string{"project", "create"}, args...)...)
	if r.code != 0 {
		k.t.Fatalf("create: %+v", r)
	}
	return r.project(k.t)
}

func (k *kernel) rejections(object string) (n int) {
	k.t.Helper()
	if err := k.st.View(context.Background(), func(tx *store.Tx) error {
		es, err := eventlog.Read(tx, 0, 1000)
		for _, en := range es {
			if en.Event.Type == domain.EvCommandRejected && en.Event.Object == object {
				n++
			}
		}
		return err
	}); err != nil {
		k.t.Fatal(err)
	}
	return
}

func TestCreateUpdateListShow(t *testing.T) {
	k := newKernel(t)
	dlg, obs := k.token(auth.Delegate), k.token(auth.Observer)
	// 建项目、改项目信息是一档；对话捕获已退场，--capture 是用法错误。
	if r := k.apa(dlg, "project", "create", "--name", "Home", "--capture"); r.code != 2 {
		t.Fatalf("create has no --capture, must exit 2: %+v", r)
	}
	p := k.mustCreate(dlg, "--name", "Home", "--intro", "chores", "--tag", "a", "--tag", "b")
	if p.Name != "Home" || p.Intro != "chores" || len(p.Tags) != 2 || p.Status != domain.ProjectActive {
		t.Fatalf("created: %+v", p)
	}
	if r := k.apa(dlg, "project", "update", p.ID, "--capture=true"); r.code != 2 {
		t.Fatalf("update has no --capture, must exit 2: %+v", r)
	}
	u := k.apa(dlg, "project", "update", p.ID, "--status", "paused")
	if u.code != 0 {
		t.Fatalf("update: %+v", u)
	}
	if got := u.project(t); got.Status != domain.ProjectPaused || got.Name != "Home" {
		t.Fatalf("update must be partial: %+v", got)
	}
	// observer 可读。
	s := k.apa(obs, "project", "show", p.ID)
	if s.code != 0 || s.project(t).Status != domain.ProjectPaused {
		t.Fatalf("show: %+v", s)
	}
	l := k.apa(obs, "project", "list")
	var lr struct{ Projects []domain.Project }
	if l.code != 0 || json.Unmarshal([]byte(l.out), &lr) != nil || len(lr.Projects) != 1 {
		t.Fatalf("list: %+v", l)
	}
	if r := k.apa(obs, "project", "show", "nope"); r.code != 5 {
		t.Fatalf("missing project must exit 5: %+v", r)
	}
	// observer 不能写。
	if r := k.apa(obs, "project", "create", "--name", "X"); r.code != 4 {
		t.Fatalf("observer create must exit 4: %+v", r)
	}
}

// 项目清单放不下时给 total 与 next_cursor，按续页命令读完全部，不重不漏（与 item list 同一口径）。
func TestListPagesWithinBudget(t *testing.T) {
	k := newKernel(t)
	dlg, obs := k.token(auth.Delegate), k.token(auth.Observer)
	const n = 40
	for i := range n {
		k.mustCreate(dlg, "--name", "P"+strconv.Itoa(i), "--intro", strings.Repeat("长", 200))
	}
	seen := map[string]bool{}
	var args []string
	for pages := 0; ; pages++ {
		r := k.apa(obs, append([]string{"project", "list"}, args...)...)
		var out struct {
			Projects   []domain.Project
			Total      int
			NextCursor string `json:"next_cursor"`
			Next       []string
		}
		if r.code != 0 || json.Unmarshal([]byte(r.out), &out) != nil || out.Total != n || len(out.Projects) == 0 {
			t.Fatalf("page %d: %+v", pages, r)
		}
		for _, p := range out.Projects {
			if seen[p.ID] {
				t.Fatalf("page %d repeats %s", pages, p.ID)
			}
			seen[p.ID] = true
		}
		if out.NextCursor == "" {
			if pages == 0 {
				t.Fatal("40 long intros must not fit in one read")
			}
			break
		}
		if out.Next[0] != "apa project list --cursor "+out.NextCursor {
			t.Fatalf("next must lead with the page command: %v", out.Next)
		}
		args = []string{"--cursor", out.NextCursor}
	}
	if len(seen) != n {
		t.Fatalf("paging must reach every project: %d of %d", len(seen), n)
	}
	if r := k.apa(obs, "project", "list", "--cursor", "-1"); r.code != 2 {
		t.Fatalf("bad cursor must exit 2: %+v", r)
	}
}

// ACT-AUTH-07：本机检出 worker 可改（一档）；远程地址是 3b，任何 Agent 钥匙都得 20，只有本人能改。
func TestReposAuthorizationByCredentialLevel(t *testing.T) {
	k := newKernel(t)
	dlg, wrk, obs := k.token(auth.Delegate), k.token(auth.Worker), k.token(auth.Observer)
	p := k.mustCreate(dlg, "--name", "Code")
	const remote = "https://github.com/o/r.git"

	for tk, want := range map[string]int{wrk: 4, obs: 4, dlg: 23} {
		if r := k.apa(tk, "project", "repos", "add", p.ID, "--remote", remote); r.code != want {
			t.Fatalf("adding a remote needs the agents group: %+v", r)
		}
	}
	k.owner("project.repo.add", map[string]string{"id": p.ID, "remote": remote})
	if r := k.apa(dlg, "project", "repos", "update", p.ID, "--remote", remote, "--base", "feature/x"); r.code != 23 {
		t.Fatalf("a repository's base branch needs the agents group, as the remote does: %+v", r)
	}
	// worker 写本机检出。
	r := k.apa(wrk, "project", "repos", "add", p.ID, "--remote", remote, "--host", "box1", "--path", "/src/r")
	if r.code != 0 {
		t.Fatalf("worker set checkout: %+v", r)
	}
	got := r.project(t)
	if len(got.Repos) != 1 || len(got.Repos[0].Checkouts) != 1 || got.Repos[0].Checkouts[0] != (domain.Checkout{Host: "box1", Path: "/src/r"}) {
		t.Fatalf("checkout not recorded: %+v", got.Repos)
	}
	if r := k.apa(obs, "project", "repos", "add", p.ID, "--remote", remote, "--host", "box1", "--path", "/x"); r.code != 4 {
		t.Fatalf("observer checkout must exit 4: %+v", r)
	}
	// worker 删不了远程地址，但能删自己的检出。
	if r := k.apa(wrk, "project", "repos", "remove", p.ID, "--remote", remote); r.code != 4 {
		t.Fatalf("worker remove remote is out of scope: %+v", r)
	}
	if r := k.apa(wrk, "project", "repos", "remove", p.ID, "--remote", remote, "--host", "box1", "--path", "/src/r"); r.code != 0 || len(r.project(t).Repos[0].Checkouts) != 0 {
		t.Fatalf("worker remove checkout: %+v", r)
	}
	if r := k.apa(dlg, "project", "repos", "remove", p.ID, "--remote", remote); r.code != 23 {
		t.Fatalf("delegate remove remote must exit 20: %+v", r)
	}
}

// ACT-ALW-08：CLI 的 update 与 HTTP PATCH 带 allowed_executors 都返回 20，名单不变且记拒绝事件。
func TestAllowedExecutorsRejectedOnBothPaths(t *testing.T) {
	k := newKernel(t)
	dlg := k.token(auth.Delegate)
	p := k.mustCreate(dlg, "--name", "P")

	r := k.apa(dlg, "project", "update", p.ID, "--allowed-executors", "ex1,ex2")
	if r.code != 23 || !strings.Contains(r.errOut, `"tier_closed"`) {
		t.Fatalf("CLI path must exit 20 web_only: %+v", r)
	}
	if k.rejections(p.ID) != 1 {
		t.Fatal("CLI rejection must leave a rejection event")
	}

	resp := rawPatch(t, k.url+"/v1/projects/"+p.ID, dlg, `{"allowed_executors":["ex1"]}`)
	if resp != 403 {
		t.Fatalf("PATCH must be 403 (exit 20 class), got %d", resp)
	}
	if k.rejections(p.ID) != 2 {
		t.Fatal("PATCH rejection must leave a rejection event")
	}

	got := k.apa(dlg, "project", "show", p.ID).project(t)
	if got.AllowedExecutors != nil {
		t.Fatalf("allowed_executors changed: %v", got.AllowedExecutors)
	}
	// create 带该字段同样不是成功路径。
	if c := k.apa(dlg, "project", "create", "--name", "Q", "--allowed-executors", "x"); c.code != 2 {
		t.Fatalf("create with allowed_executors is a usage error: %+v", c)
	}
	// worker 在钥匙范围外。
	if w := k.apa(k.token(auth.Worker), "project", "update", p.ID, "--allowed-executors", "x"); w.code != 4 {
		t.Fatalf("worker must exit 20: %+v", w)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	k := newKernel(t)
	dlg := k.token(auth.Delegate)
	for _, args := range [][]string{
		{"project"}, {"project", "bogus"}, {"project", "list", "x"}, {"project", "show"},
		{"project", "create"}, {"project", "update"}, {"project", "update", "id"},
		{"project", "update", "id", "--bogus", "1"},
		{"project", "repos"}, {"project", "repos", "add"}, {"project", "repos", "add", "id"},
		{"project", "repos", "update", "id", "--remote", "u"}, {"project", "repos", "update", "id", "--base", "b"},
		{"project", "repos", "remove", "id", "--remote", "u", "--base", "b"}, {"project", "repos", "add", "id", "--path", "/p", "--base", "b"},
		{"project", "repos", "add", "id", "--bogus"},
		{"project", "notify-session", "id"}, {"project", "notify-session", "id", "--set", "th_1", "--clear"},
		{"project", "automation"}, {"project", "automation", "propose", "id"}, {"project", "automation", "propose", "id", "--file", "-"},
	} {
		if r := k.apa(dlg, args...); r.code != 2 {
			t.Errorf("%v: want exit 2, got %+v", args, r)
		}
	}
}

// apa project automation propose sends the file's settings with the reason as a draft (§6.5): the settings in effect do
// not change, the draft shows on the project, a file that is not one JSON object is a usage error, and the kernel
// checks the draft (an unknown autonomy row is 2) and the key (an observer is 4).
func TestAutomationProposeSendsADraft(t *testing.T) {
	k := newKernel(t)
	dlg, obs := k.token(auth.Delegate), k.token(auth.Observer)
	p := k.mustCreate(dlg, "--name", "D")
	dir := t.TempDir()
	write := func(name, body string) string {
		f := filepath.Join(dir, name)
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	good := write("good.json", `{"autonomy":{"deploy":"owner"},"release_train":{"quiet_min":45}}`)
	r := k.apa(dlg, "project", "automation", "propose", p.ID, "--file", good, "--reason", "deploys need you")
	var out struct {
		Draft *domain.AutomationDraft `json:"draft"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.out), &out) != nil || out.Draft == nil || out.Draft.Reason != "deploys need you" || out.Draft.ReleaseTrain.QuietMin != 45 {
		t.Fatalf("propose: %+v", r)
	}
	if got := k.apa(obs, "project", "show", p.ID).project(t); got.Autonomy != nil || got.AutomationDraft == nil || got.AutomationDraft.ID != out.Draft.ID {
		t.Fatalf("the draft must be pending and nothing in effect: %+v", got)
	}
	for name, c := range map[string]struct {
		tok, file string
		code      int
	}{
		"not json":    {dlg, write("bad.json", `[1]`), 2},
		"unknown row": {dlg, write("row.json", `{"autonomy":{"owner.everything":"auto"}}`), 2},
		"observer":    {obs, good, 4},
	} {
		if r := k.apa(c.tok, "project", "automation", "propose", p.ID, "--file", c.file, "--reason", "r"); r.code != c.code {
			t.Errorf("%s: want exit %d, got %+v", name, c.code, r)
		}
	}
}

func TestCheckoutDefaultsHostToThisMachine(t *testing.T) {
	k := newKernel(t)
	dlg := k.token(auth.Delegate)
	p := k.mustCreate(dlg, "--name", "C")
	k.owner("project.repo.add", map[string]string{"id": p.ID, "remote": "r1"})
	r := k.apa(dlg, "project", "repos", "add", p.ID, "--remote", "r1", "--path", "/p")
	if r.code != 0 || r.project(t).Repos[0].Checkouts[0].Host == "" {
		t.Fatalf("host must default to the machine host name: %+v", r)
	}
}

func rawPatch(t *testing.T, url, token, body string) int {
	t.Helper()
	req, _ := http.NewRequest("PATCH", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// apa project notify-session sets and clears the project's conversation for wake notices (§7.4); show returns it.
func TestNotifySessionSetAndClear(t *testing.T) {
	k := newKernel(t)
	dlg := k.token(auth.Delegate)
	id := k.mustCreate(dlg, "--name", "Trade").ID
	if r := k.apa(dlg, "project", "notify-session", id, "--set", "th_1"); r.code != domain.ExitTierClosed {
		t.Fatalf("without the reminder group: %+v", r)
	}
	var secret string
	if err := k.st.Update(context.Background(), func(tx *store.Tx) (err error) {
		if _, secret, err = k.au.Issue(tx, auth.Spec{Kind: auth.Delegate, Harness: "hx", AgentID: "agent_r"}); err != nil {
			return err
		}
		_, err = policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
			p.AgentCards = map[string]policy.Card{"agent_r": policy.DefaultCard().With(policy.GroupRules)}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := k.apa(secret, "project", "notify-session", id, "--set", "th_1"); r.code != 0 || r.project(t).NotifySession != "th_1" {
		t.Fatalf("set: %+v", r)
	}
	if r := k.apa(dlg, "project", "show", id); r.project(t).NotifySession != "th_1" {
		t.Fatalf("show: %+v", r)
	}
	if r := k.apa(secret, "project", "notify-session", id, "--clear"); r.code != 0 || r.project(t).NotifySession != "" {
		t.Fatalf("clear: %+v", r)
	}
}
