// Package context 是上下文的 HTTP 路由（附录 B.2，设计 §7.6）：
//
//	GET /context[?session&project&path&host&scope&item&instruction&in_flight=1&agents_md_repo&agents_md_hash|agents_md_missing=1&format=inject]
//
// 路由里没有业务规则：增量投影、游标、注入渲染在 kernel/context；
// 本层只做认证后的参数搬运。会话取自 X-APA-Session 头（与审计同源），不带会话时不读不写游标。
// 捕获（/capture）属于 kernel-capture，不在这里。
package context

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/api/readscope"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Routes 返回上下文与注入路由（附录 B.2），交给 core.Deps.Groups：
//
//	GET  /context        增量投影（--format inject 为注入文本），本人在场的会话另带"等你处理"的变化
//	GET  /pending        现在等本人处理的全部条目：能否替办、提醒节奏（按调用者的会话）
//	POST /context/told   记下本会话已向本人提过这些条目（{"keys": [...]}）
//	GET  /instructions   按调用者的权限卡渲染的常驻说明（apa guide --template）
//	GET  /injections     注入清单：每处注入的时机、触发条件、长度、版本、内置还是自定义与全文
//
// x 判"等你处理"的能否替办（与真去执行时同一份判定）；packs 给后台运行提示词的生效正文（注入清单）；
// guides 判定项目规范怎么给（kernel/agentsmd.Service），nil 时不带规范。
func Routes(st *store.Store, x *command.Executor, packs PackSource, guides kcontext.Guides) core.RouteGroup {
	h := &handlers{st: st, x: x, packs: packs, guides: guides}
	return func(r *core.Router) {
		r.Handle(core.Route{Method: "GET", Path: "/context", Handler: readable(h.context)})
		r.Handle(core.Route{Method: "GET", Path: "/pending", Handler: readable(h.pending)})
		r.Handle(core.Route{Method: "POST", Path: "/context/told", MaxBody: 16 << 10, Handler: readable(h.told)})
		r.Handle(core.Route{Method: "GET", Path: "/instructions", Handler: readable(h.instructions)})
		r.Handle(core.Route{Method: "GET", Path: "/injections", Handler: readable(h.injections)})
	}
}

// PackSource 给生效的能力包（kernel/packs.Loader 满足它）。
type PackSource interface {
	Get(name string) (*kpacks.Pack, bool)
}

type handlers struct {
	st     *store.Store
	x      *command.Executor
	packs  PackSource
	guides kcontext.Guides
}

// sources 是"等你处理"借用的判定：能否替办绑到调用者上（没有执行器的单测不判），提醒卡条目按来源处理模块现算。
func (h *handlers) sources(p *core.Principal) kcontext.Sources {
	src := kcontext.Sources{Cards: func(tx *store.Tx, ds []domain.Delivery) ([]domain.Delivery, error) {
		ds, err := inbound.ResolveEntries(tx, ds)
		return slices.DeleteFunc(ds, inbound.AllHandled), err // 整卡条目都已处理的视同已读（§9.3）
	}}
	if h.x != nil {
		src.Check = func(tx *store.Tx, cmd string, in json.RawMessage) error { return h.x.Allowed(tx, p.Caller, cmd, in) }
	}
	return src
}

// readable：ext 与 webhook 凭据另有用途，不能读账本（与其他读路由一致）。
func readable(h core.Handler) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
			return domain.NewError(domain.CodePermissionDenied, "credential kind cannot read the ledger", "use an owner or agent credential")
		}
		return h(w, r, p)
	}
}

func invalid(why, next string) error { return domain.NewError(domain.CodeInvalidRequest, why, next) }

func (h *handlers) context(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	req := kcontext.Request{Session: p.Caller.Actor.Session,
		Scope:   projects.Scope{Flag: q.Get("project"), Cwd: q.Get("path"), Host: q.Get("host")},
		Item:    q.Get("item"),
		Reader:  kcontext.Reader{Level: p.Caller.Level, Principal: p.Caller.Actor.Principal, Harness: p.Caller.Actor.Harness, Agent: p.Caller.Agent(), Unattended: p.Caller.Unattended, Targets: runTargets(p.Caller.Runs)},
		Pending: h.sources(p)}
	if req.Scope.Cwd != "" && req.Scope.Host == "" {
		return invalid("host is required with path", "send the machine's host name")
	}
	switch q.Get("scope") {
	case "", "project", "cwd":
	case "all":
		req.All = true
	case "item":
		req.ItemScope = true
	default:
		return invalid("scope must be project, cwd, item or all", "use --scope project, cwd, item or all")
	}
	if req.Item != "" && !req.ItemScope {
		return invalid("item is only valid with scope=item", "add --scope item or remove --item")
	}
	if v := q.Get("instruction"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return invalid("instruction must be a non-negative integer", "send the instruction version the plugin holds")
		}
		req.Instruction = n
	}
	switch q.Get("in_flight") {
	case "":
	case "1", "true":
		req.InFlight = true
	default:
		return invalid("in_flight must be 1 or omitted", "send in_flight=1 on the first read after the plugin process restarted")
	}
	// 工作目录 AGENTS.md 的上报（CLI 读文件、算 hash）：有 repo 时 hash 与 missing 恰好给一个。
	req.AgentsMD.Repo, req.AgentsMD.Hash = q.Get("agents_md_repo"), q.Get("agents_md_hash")
	switch q.Get("agents_md_missing") {
	case "":
	case "1", "true":
		req.AgentsMD.Missing = true
	default:
		return invalid("agents_md_missing must be 1 or omitted", "send agents_md_missing=1 when the checkout has no AGENTS.md")
	}
	if a := req.AgentsMD; (a.Repo == "") != (a.Hash == "" && !a.Missing) || (a.Hash != "" && a.Missing) {
		return invalid("agents_md_repo needs exactly one of agents_md_hash or agents_md_missing", "report the checkout's origin with the AGENTS.md hash, or with agents_md_missing=1")
	}
	req.Guides = h.guides
	if f := q.Get("format"); f != "" && f != "inject" && f != "json" {
		return invalid("format must be json or inject", "use --format inject or omit it")
	}

	var res kcontext.Result
	run := func(tx *store.Tx) (err error) {
		if res, err = kcontext.Build(tx, req); err != nil {
			return err
		}
		return scoped(tx, p, &res)
	}
	var err error
	if req.Session != "" || req.ItemScope { // 要推进游标或挂靠消息，需要写事务
		err = h.st.Update(r.Context(), run)
	} else {
		err = h.st.View(r.Context(), run)
	}
	if err != nil {
		return err
	}
	if q.Get("format") == "inject" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err := w.Write([]byte(res.Inject()))
		return err
	}
	return core.WriteJSON(w, http.StatusOK, res)
}

// scoped 按外部钥匙的来源档位裁上下文（§14.14）：够不到的事项连同它的投递、挂靠消息、委派记录一起去掉；
// 只有元信息的事项，投递不带摘要与选项；挂靠消息各按自己来源的档位裁。内部钥匙与运行凭据不变。
func scoped(tx *store.Tx, p *core.Principal, res *kcontext.Result) error {
	rs := readscope.New(tx, p.Caller)
	if rs.All() {
		return nil
	}
	tiers := map[string]string{}
	tier := func(id string) (string, error) {
		if t, ok := tiers[id]; ok {
			return t, nil
		}
		it, err := kitems.Get(tx, id)
		var de *domain.Error
		if id == "" || (errors.As(err, &de) && de.Code == domain.CodeNotFound) {
			return readscope.Full, nil // 不挂事项的投递、已不在的事项：没有出自来源的内容可裁
		}
		if err != nil {
			return readscope.None, err
		}
		t, err := rs.ItemTier(it)
		tiers[id] = t
		return t, err
	}
	items := res.Items[:0]
	for _, e := range res.Items {
		t, err := tier(e.ID)
		if err != nil {
			return err
		}
		if t != readscope.None {
			items = append(items, e)
		}
	}
	res.Items = items
	var ds []kcontext.DeliveryEntry
	for _, d := range res.Deliveries {
		t, err := tier(d.Item)
		if err != nil {
			return err
		}
		switch t {
		case readscope.None:
			continue
		case readscope.Meta:
			d.Summary, d.Options = "", nil
		}
		ds = append(ds, d)
	}
	res.Deliveries = ds
	var ms []kcontext.ItemMessages
	for _, m := range res.Messages {
		t, err := tier(m.Item)
		if err != nil {
			return err
		}
		if t == readscope.None {
			continue
		}
		m.Forwarded.Messages = rs.Messages(m.Forwarded.Messages)
		ms = append(ms, m)
	}
	res.Messages = ms
	var hs []kcontext.ItemHistory
	for _, h := range res.History {
		t, err := tier(h.Item)
		if err != nil {
			return err
		}
		if t != readscope.None {
			hs = append(hs, h)
		}
	}
	res.History = hs
	if res.Pending != nil {
		rows, err := scopedPending(rs, tier, res.Pending.Rows)
		if err != nil {
			return err
		}
		res.Pending.Rows = rows
	}
	return nil
}

// scopedPending 按外部钥匙的来源档位裁"等你处理"：够不到的事项与投递不列，只有元信息的去掉条目明细。
func scopedPending(rs *readscope.Reader, tier func(string) (string, error), ps []kcontext.Pending) ([]kcontext.Pending, error) {
	if rs.All() {
		return ps, nil
	}
	var out []kcontext.Pending
	for _, p := range ps {
		if p.Kind == kcontext.PendingConfirm { // 文档修改与启动方式不出自来源；外部钥匙不看
			continue
		}
		t, err := tier(p.Item)
		if err != nil {
			return nil, err
		}
		switch t {
		case readscope.None:
			continue
		case readscope.Meta:
			p.Entries = nil
		}
		out = append(out, p)
	}
	return out, nil
}

// runTargets 是在途运行的目标事项（没有目标的运行不算）。
func runTargets(runs []domain.Run) []string {
	var out []string
	for _, r := range runs {
		if r.Target != "" {
			out = append(out, r.Target)
		}
	}
	return out
}
