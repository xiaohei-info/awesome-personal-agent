package materials_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	apictx "github.com/xiaohei-info/awesome-personal-agent/api/context"
	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	apimat "github.com/xiaohei-info/awesome-personal-agent/api/materials"
	apiproj "github.com/xiaohei-info/awesome-personal-agent/api/projects"
	apisearch "github.com/xiaohei-info/awesome-personal-agent/api/search"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client/clienttest"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/context"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/materials"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/search"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	kdelivery "github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/hosted"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	km "github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/search"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	_ "modernc.org/sqlite"
)

// 真实账本 + 命令管线 + 材料 HTTP 路由；CLI 经真实 HTTP 调用。
type kernel struct {
	t      *testing.T
	x      *command.Executor
	st     *store.Store
	url    string
	tokens map[auth.Kind]string
	prj    string
}

func newKernel(t *testing.T) *kernel {
	t.Helper()
	reg := store.NewRegistry()
	for _, m := range []store.Module{eventlog.Module, auth.Module, policy.Module, command.Module, projects.Module, clock.Module,
		items.Module, kdelivery.Module, kcontext.Module, km.Module, search.Module, runner.Module, hosted.Module, proc.Module, core.Module, executors.Module, delegation.Module} {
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
	for _, err := range []error{projects.Register(x), items.Register(x, items.NewKinds()), km.Register(x), hosted.Register(x), blobs.Register(x, t.TempDir())} {
		if err != nil {
			t.Fatal(err)
		}
	}
	au := auth.New(nil)
	srv, err := core.New(core.Deps{Store: st, Auth: au, Groups: []core.RouteGroup{apimat.Routes(st, x, nil), apictx.Routes(st, nil, nil, nil), apiproj.Routes(st, x, nil), apisearch.Routes(st)}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	k := &kernel{t: t, st: st, x: x, url: ts.URL, tokens: map[auth.Kind]string{}}
	for _, kind := range []auth.Kind{auth.Observer, auth.Worker} {
		if err := st.Update(context.Background(), func(tx *store.Tx) error {
			_, s, err := au.Issue(tx, auth.Spec{Kind: kind})
			k.tokens[kind] = s
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	owner := command.Trusted{Actor: domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, Level: authz.LevelWeb, Fresh: true}
	// decider：归属 agent_d、本人放开到「也替我拍板」的 delegate 钥匙，改已有材料直接生效。
	if err := st.Update(context.Background(), func(tx *store.Tx) error {
		_, s, err := au.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_d", Harness: "h"})
		if err != nil {
			return err
		}
		k.tokens[decider] = s
		_, err = policy.Update(tx, owner.Actor, "test tier", func(p *policy.Policy) error {
			p.AgentCards["agent_d"] = policy.DefaultCard().With(policy.GroupDecide)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := x.Do(context.Background(), command.Request{Identity: owner, Command: "project.create", Input: []byte(`{"name":"Work","intro":"x"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var pr struct{ ID string }
	_ = json.Unmarshal(res.Value, &pr)
	k.prj = pr.ID
	return k
}

// decider 是测试里的伪种类：tokens 里放开了二档的那把 delegate 钥匙。
const decider auth.Kind = "decider"

type run struct {
	code        int
	out, errOut string
}

func (r run) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.out), &m); err != nil {
		t.Fatalf("stdout is not JSON: %q stderr=%q", r.out, r.errOut)
	}
	return m
}

func (k *kernel) apa(kind auth.Kind, args ...string) run {
	k.t.Helper()
	var out, errb bytes.Buffer
	vars := map[string]string{"APA_HOME": clienttest.Home(k.t, k.url, k.tokens[kind])}
	code := client.Main(args, client.Env{Getenv: func(s string) string { return vars[s] }, UserHome: k.t.TempDir(),
		Stdin: strings.NewReader("from stdin body"), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient})
	return run{code, out.String(), errb.String()}
}

func (k *kernel) ok(kind auth.Kind, args ...string) run {
	k.t.Helper()
	r := k.apa(kind, args...)
	if r.code != 0 {
		k.t.Fatalf("apa %v: exit %d stderr=%s", args, r.code, r.errOut)
	}
	return r
}

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.md")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// flow-material-owned：新建自有型（直接生效）、追加修订（只整理的钥匙留待确认，放开拍板的 Agent 直接生效）、
// 读回当前与指定修订、列表与检索。
func TestOwnedMaterialLifecycle(t *testing.T) {
	k := newKernel(t)
	r1 := k.ok(auth.Worker, "material", "commit", "--from", write(t, "alpha policy v1"), "--reason", "first", "--kind", "reference", "--title", "Policy", "--project", k.prj, "--tag", "ops").json(t)
	id, rev1 := r1["material"].(string), r1["revision"].(string)
	if id == "" || rev1 == "" {
		t.Fatalf("commit result: %v", r1)
	}
	if st := k.ok(auth.Worker, "material", "commit", id, "--from", write(t, "worker edit"), "--reason", "edit", "--based-on", rev1).json(t)["state"]; st != "proposed" {
		t.Fatalf("an organize-only key editing an existing material must leave it for confirmation: %v", st)
	}
	k.ok(decider, "material", "commit", id, "--from", "-", "--reason", "second", "--based-on", rev1)
	if r := k.apa(decider, "material", "commit", id, "--from", write(t, "late"), "--reason", "stale", "--based-on", rev1); r.code != domain.ExitConflict {
		t.Fatalf("stale base must exit 6: %d %s", r.code, r.errOut)
	}

	cur := k.ok(auth.Observer, "material", "show", id).json(t)
	if cur["revision"].(map[string]any)["content"] != "from stdin body" {
		t.Fatalf("current revision: %v", cur)
	}
	old := k.ok(auth.Observer, "material", "show", id, "--rev", rev1).json(t)
	if old["revision"].(map[string]any)["content"] != "alpha policy v1" {
		t.Fatalf("rev %s: %v", rev1, old)
	}
	if l := k.ok(auth.Observer, "material", "list", "--project", k.prj).json(t)["materials"].([]any); len(l) != 1 {
		t.Fatalf("list: %v", l)
	}
	if l := k.ok(auth.Observer, "material", "list", "--project", "prj_none").json(t)["materials"].([]any); len(l) != 0 {
		t.Fatalf("list other project: %v", l)
	}
	if h := k.ok(auth.Observer, "search", "stdin", "--type", "material", "--project", k.prj, "--limit", "5").json(t)["hits"].([]any); len(h) == 0 {
		t.Fatal("search found nothing")
	}
	if k.apa(auth.Observer, "material", "show", "mat_missing").code != domain.ExitNotFound {
		t.Fatal("missing material must exit 5")
	}

	// 长内容：默认给前 2000 字并写明总长，--offset 续读其余，--full 给全部。
	long := strings.Repeat("规", 2500) + "尾"
	lid := k.ok(auth.Worker, "material", "commit", "--from", write(t, long), "--reason", "r", "--kind", "reference", "--title", "Long", "--project", k.prj).json(t)["material"].(string)
	head := k.ok(auth.Observer, "material", "show", lid).json(t)
	if c := head["revision"].(map[string]any)["content"].(string); utf8.RuneCountInString(c) != 2000 ||
		head["parts"].(map[string]any)["content"].(map[string]any)["chars"] != float64(2501) || head["next"].([]any)[0] != "apa material show "+lid+" --offset 2000" {
		t.Fatalf("bounded show: %v", head["parts"])
	}
	if seg := k.ok(auth.Observer, "material", "show", lid, "--offset", "2000").json(t); seg["content"] != strings.Repeat("规", 500)+"尾" || len(seg["next"].([]any)) != 0 {
		t.Fatalf("segment: %v", seg)
	}
	if full := k.ok(auth.Observer, "material", "show", lid, "--full").json(t); full["revision"].(map[string]any)["content"] != long {
		t.Fatal("--full must give everything")
	}
}

// 授权由内核判定：observer 提交返回 4。
func TestObserverCannotCommit(t *testing.T) {
	k := newKernel(t)
	if r := k.apa(auth.Observer, "material", "commit", "--from", write(t, "x"), "--reason", "r", "--kind", "reference", "--title", "T"); r.code != domain.ExitPermissionDenied {
		t.Fatalf("observer commit: %d %s", r.code, r.errOut)
	}
}

// flow-material-hosted：登记托管型只回位置，不带正文；对托管型 commit 返回 6。
func TestHostedMaterialAddShowAndCommitConflict(t *testing.T) {
	k := newKernel(t)
	r := k.ok(auth.Worker, "material", "add", "--repo", "git@example.com:me/doc.git", "--path", "docs/design.md", "--project", k.prj, "--kind", "design", "--title", "Design").json(t)
	id := r["material"].(string)
	show := k.ok(auth.Observer, "material", "show", id)
	if sj := show.json(t); sj["revision"] != nil {
		t.Fatalf("hosted show must not carry a revision: %s", show.out)
	}
	if h := show.json(t)["hosted"].(map[string]any); h["path"] != "docs/design.md" || h["repo"] != "git@example.com:me/doc.git" {
		t.Fatalf("hosted location: %v", h)
	}
	if m := show.json(t)["material"].(map[string]any); m["title"] != "Design" || m["kind"] != "design" {
		t.Fatalf("hosted registration: %v", m)
	}
	// 托管型只索引元数据：路径片段命中并带位置，正文里才有的词不命中。
	hits := k.ok(auth.Observer, "search", "design.md", "--type", "material").json(t)["hits"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["path"] != "git@example.com:me/doc.git:docs/design.md" {
		t.Fatalf("hosted path search: %v", hits)
	}
	zero := k.ok(auth.Observer, "search", "zebracrossing", "--type", "material").json(t)
	if hits := zero["hits"].([]any); len(hits) != 0 {
		t.Fatalf("hosted body term must not hit: %v", hits)
	}
	// 零命中给出口：查已放弃的、查来源事件（apa search 的"下一步"）。
	if n := zero["next"].([]any); len(n) != 2 || !strings.Contains(n[0].(string), "--include-dropped") || !strings.HasSuffix(n[1].(string), "--type source") {
		t.Fatalf("zero-hit next: %v", n)
	}
	if c := k.apa(auth.Worker, "material", "commit", id, "--from", write(t, "x"), "--reason", "r"); c.code != domain.ExitConflict {
		t.Fatalf("commit on hosted: %d %s", c.code, c.errOut)
	}
	if a := k.apa(auth.Worker, "material", "add", "--repo", "r"); a.code != domain.ExitUsage {
		t.Fatalf("add without --path: %d", a.code)
	}
}

// 附件按内容哈希存取，字节原样往返。
func TestBlobPutGetRoundTrip(t *testing.T) {
	k := newKernel(t)
	data := []byte{0, 1, 2, 0xff, '\n', 'x'}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	p := filepath.Join(t.TempDir(), "a.bin")
	_ = os.WriteFile(p, data, 0o600)
	if put := k.ok(auth.Worker, "blob", "put", p).json(t); put["hash"] != hash || put["created"] != true {
		t.Fatalf("first put: %v", put)
	}
	if put := k.ok(auth.Worker, "blob", "put", p).json(t); put["hash"] != hash || put["created"] != false {
		t.Fatalf("second put of the same bytes must dedupe: %v", put)
	}
	if got := k.ok(auth.Observer, "blob", "get", hash); got.out != string(data) {
		t.Fatalf("get stdout: %q", got.out)
	}
	out := filepath.Join(t.TempDir(), "o.bin")
	k.ok(auth.Observer, "blob", "get", hash, "--out", out)
	if b, _ := os.ReadFile(out); !bytes.Equal(b, data) {
		t.Fatalf("get --out: %q", b)
	}
	if k.apa(auth.Observer, "blob", "put", p).code != domain.ExitPermissionDenied {
		t.Fatal("observer blob put must exit 4")
	}
	if k.apa(auth.Observer, "blob", "get", strings.Repeat("0", 64)).code != domain.ExitNotFound {
		t.Fatal("unknown blob must exit 5")
	}
}

func TestUsageErrors(t *testing.T) {
	k := newKernel(t)
	for _, a := range [][]string{{"material"}, {"material", "bogus"}, {"material", "list", "x"}, {"material", "show"}, {"material", "search"},
		{"material", "commit", "--reason", "r"}, {"material", "commit", "m1", "--from", "/nonexistent/f", "--reason", "r"},
		{"blob"}, {"blob", "put"}, {"blob", "get"}, {"blob", "zap"}} {
		if r := k.apa(auth.Observer, a...); r.code != domain.ExitUsage {
			t.Fatalf("%v: %d", a, r.code)
		}
	}
}

// 提议型（guideline）提交返回 state=proposed，修订不成为当前修订；show 仍读回正文，context 不带正文（§12.4–12.5）。
func TestGuidelineProposedShowReturnsBodyContextDoesNot(t *testing.T) {
	k := newKernel(t)
	const body = "distinctive-guideline-body-xyzzy"
	r := k.ok(auth.Worker, "material", "commit", "--from", write(t, body), "--reason", "rules", "--kind", "guideline", "--title", "Rules", "--project", k.prj).json(t)
	if r["state"] != "proposed" {
		t.Fatalf("guideline commit must be proposed: %v", r)
	}
	id, rev := r["material"].(string), r["revision"].(string)
	cur := k.ok(auth.Observer, "material", "show", id).json(t)
	if cur["revision"] != nil || cur["material"].(map[string]any)["current_rev"] != nil && cur["material"].(map[string]any)["current_rev"] != "" {
		t.Fatalf("proposed revision must not be current: %v", cur)
	}
	if got := k.ok(auth.Observer, "material", "show", id, "--rev", rev).json(t)["revision"].(map[string]any)["content"]; got != body {
		t.Fatalf("show --rev body: %v", got)
	}
	for _, args := range [][]string{{"context", "--scope", "project", "--project", k.prj}, {"context", "--scope", "all"}, {"context", "--format", "inject", "--scope", "all"}} {
		if c := k.ok(auth.Observer, args...); strings.Contains(c.out, body) {
			t.Fatalf("%v carries the material body: %s", args, c.out)
		}
	}
}

// 直接生效的自有型：show 读回正文，context 不带正文。
func TestOwnedBodyAbsentFromContext(t *testing.T) {
	k := newKernel(t)
	const body = "distinctive-owned-body-plugh"
	id := k.ok(auth.Worker, "material", "commit", "--from", write(t, body), "--reason", "r", "--kind", "reference", "--title", "Ref", "--project", k.prj).json(t)["material"].(string)
	if got := k.ok(auth.Observer, "material", "show", id).json(t)["revision"].(map[string]any)["content"]; got != body {
		t.Fatalf("show body: %v", got)
	}
	if c := k.ok(auth.Observer, "context", "--scope", "project", "--project", k.prj); strings.Contains(c.out, body) {
		t.Fatalf("context carries the material body: %s", c.out)
	}
}
