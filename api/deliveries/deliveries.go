// Package deliveries 是投递领取协议的 HTTP 路由（附录 B.2，设计 §10.3、§14.2）：
//
//	GET  /deliveries/next?wait=      长轮询领取（带租约）；唤醒路由的响应另带 act（承接类别）与 text：推进主会话的整段文字（kernel/inject）
//	POST /deliveries/{id}/ack        送达回报（带版本号与外部消息 ref）
//	POST /deliveries/{id}/fail       失败回报（内核退避重试，超限退回 Web 未读）
//	GET  /deliveries/unread?class=   Web 未读（查看）
//	GET  /deliveries/today           今天的推送计数（与日上限同口径，查看）
//	POST /deliveries/{id}/read       标已读（acknowledged）：本人在 Web 点击，或 Agent 写明理由替本人标提醒类
//	POST /deliveries/{id}/unread     撤销标已读：回到 Web 未读
//	GET  /source-results?date=       某天的来源处理结论卡与条目处理状态（查看）
//
// 路由里没有业务规则：租约、幂等、版本冲突、退避都在 kernel/delivery。本层只决定"这把凭据能碰哪条路由"：
//   - 渠道 ext 密钥（scope 为 channel.<名>）只碰路由 channel:<名>，渠道由密钥确定，请求里没有渠道参数；
//   - 网关插件 token（worker、delegate）只碰唤醒类路由；
//   - 其他凭据（observer、导出与转发 ext、webhook）一律拒绝；
//   - 未读、来源处理结论与今天的计数按"查看"读；标已读与撤销走命令管线（kernel/attention 的 delivery.read/unread）。
//
// 凭据在每个请求里重新校验，吊销下一次请求即生效。回答回流（/answer）不在这里。
package deliveries

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/api/readscope"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inbound"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/wake"
)

const (
	// MaxWait 是长轮询等待上限（秒）；更大的 wait 按它截断。
	MaxWait = 60
	// DefaultPoll 是长轮询内查看队列的间隔。
	DefaultPoll = 500 * time.Millisecond
	// ChannelScopePrefix 标明渠道 ext 密钥：scope 为 channel.<渠道名>。
	ChannelScopePrefix = "channel."
)

// Routes 返回投递路由分组，交给 core.Deps.Groups。poll 为 0 时取 DefaultPoll；x 上须已登记 attention.RegisterRead。
func Routes(st *store.Store, q *delivery.Queue, x *command.Executor, poll time.Duration) core.RouteGroup {
	if poll <= 0 {
		poll = DefaultPoll
	}
	h := &handlers{st: st, q: q, x: x, poll: poll}
	return func(r *core.Router) {
		r.Handle(core.Route{Method: "GET", Path: "/deliveries/next", Handler: h.next})
		r.Handle(core.Route{Method: "POST", Path: "/deliveries/{id}/ack", Handler: h.ack})
		r.Handle(core.Route{Method: "POST", Path: "/deliveries/{id}/fail", Handler: h.fail})
		r.Handle(core.Route{Method: "GET", Path: "/deliveries/unread", Handler: h.unread})
		r.Handle(core.Route{Method: "GET", Path: "/deliveries/today", Handler: h.today})
		r.Handle(core.Route{Method: "POST", Path: "/deliveries/{id}/read", MaxBody: 4 << 10, Handler: h.mark(attention.CmdRead)})
		r.Handle(core.Route{Method: "POST", Path: "/deliveries/{id}/unread", MaxBody: 4 << 10, Handler: h.mark(attention.CmdUnread)})
		r.Handle(core.Route{Method: "GET", Path: "/source-results", Handler: h.sourceResults})
	}
}

type handlers struct {
	st   *store.Store
	q    *delivery.Queue
	x    *command.Executor
	poll time.Duration
}

func denied(why, next string) error {
	return domain.NewError(domain.CodePermissionDenied, why, next)
}

// route 由凭据确定调用方能碰的投递路由。
func route(p *core.Principal) (string, error) {
	if p.Web {
		return "", denied("Web login cannot claim or report deliveries", "use a channel ext key or a gateway plugin token")
	}
	switch p.Caller.Kind {
	case auth.Ext:
		// Bearer 把 ext 密钥解析成 Actor{Principal: "ext:<scope>"}。
		name, ok := strings.CutPrefix(p.Caller.Actor.Principal, "ext:"+ChannelScopePrefix)
		if !ok || name == "" {
			return "", denied("this ext key is not a channel key", "issue a channel ext key in Web settings")
		}
		return delivery.ChannelRoute(name), nil
	case auth.Worker, auth.Delegate:
		return delivery.WakeRoute(p.Caller.CredentialAgentID), nil
	}
	return "", denied("credential kind cannot use the delivery protocol", "use a channel ext key or a gateway plugin token")
}

func (h *handlers) next(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	rt, err := route(p)
	if err != nil {
		return err
	}
	wait := 0
	if v := r.URL.Query().Get("wait"); v != "" {
		if wait, err = strconv.Atoi(v); err != nil || wait < 0 {
			return domain.NewError(domain.CodeInvalidRequest, "wait must be a non-negative number of seconds", "send wait=50 or omit it")
		}
	}
	deadline := clock.Now().Add(time.Duration(min(wait, MaxWait)) * time.Second)
	for {
		var (
			d          *domain.Delivery
			act        string
			turn, flow string
		)
		agent := p.Caller.Kind == auth.Worker || p.Caller.Kind == auth.Delegate
		if err := h.st.Update(r.Context(), func(tx *store.Tx) (err error) {
			if d, err = h.q.Claim(tx, rt); err != nil || d == nil {
				return err
			}
			if agent { // 承接类别在领取时由触达现算，不落账（§7.4，决定 137）
				if act, err = attention.Act(tx, *d); err != nil {
					return err
				}
			}
			if d.Class == domain.DeliveryWake && d.Item != "" { // a flow turn's wake carries turn and flow (W29): the plugin reports its end
				if it, err := kitems.Get(tx, d.Item); err == nil && it.Kind == domain.KindFlowTurn {
					turn = it.ID
					flow, _, _ = kitems.ParentOf(tx, it.ID)
				}
			}
			return wake.Lease(tx, p.Caller, *d, clock.Now()) // 租约只供观测（§13.6）
		}); err != nil {
			return err
		}
		if d != nil {
			if agent { // 唤醒路由：推进主会话的整段文字由内核渲染，插件原样注入（§11.6）
				text := inject.PushText(*d, act)
				if turn != "" {
					text = inject.FlowTurnText(*d, flow)
				}
				return core.WriteJSON(w, http.StatusOK, struct {
					*domain.Delivery
					Act  string `json:"act"`
					Text string `json:"text"`
					Turn string `json:"turn,omitempty"`
					Flow string `json:"flow,omitempty"`
				}{d, act, text, turn, flow})
			}
			return core.WriteJSON(w, http.StatusOK, d)
		}
		left := deadline.Sub(clock.Now())
		if left <= 0 {
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		case <-time.After(min(h.poll, left)):
		}
	}
}

type report struct {
	Version     int64  `json:"version"`
	ExternalRef string `json:"external_ref"`
	Reason      string `json:"reason"`
}

// ack 与 fail 同形：校验调用方对这条投递有权（路由一致），再交给队列。
// 版本已作废时队列回 Stale，这里转成 409，ext 不应再发。
func (h *handlers) report(apply func(tx *store.Tx, id string, in report) (domain.Delivery, delivery.Result, error)) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		rt, err := route(p)
		if err != nil {
			return err
		}
		var in report
		if err := core.DecodeJSON(r, &in); err != nil {
			return err
		}
		if in.Version < 1 {
			return domain.NewError(domain.CodeInvalidRequest, "version is required", "send the version from the claimed delivery")
		}
		id := r.PathValue("id")
		var d domain.Delivery
		var res delivery.Result
		err = h.st.Update(r.Context(), func(tx *store.Tx) error {
			cur, err := h.q.Get(tx, id)
			if err != nil {
				return err
			}
			if cur.Route != rt { // 别的渠道的投递对这把密钥等同不存在
				return domain.NewError(domain.CodeNotFound, "delivery "+id+" not found", "check the delivery id")
			}
			d, res, err = apply(tx, id, in)
			return err
		})
		if err != nil {
			return err
		}
		if res == delivery.Stale {
			return domain.NewError(domain.CodeConflict, "delivery version is no longer current", "do not send it; claim the next delivery")
		}
		return core.WriteJSON(w, http.StatusOK, d)
	}
}

func (h *handlers) ack(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	return h.report(func(tx *store.Tx, id string, in report) (domain.Delivery, delivery.Result, error) {
		return h.q.Ack(tx, id, in.Version, in.ExternalRef)
	})(w, r, p)
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	return h.report(func(tx *store.Tx, id string, in report) (domain.Delivery, delivery.Result, error) {
		return h.q.Fail(tx, id, in.Version, in.Reason)
	})(w, r, p)
}

// unread 是 Web 未读（今天页的提醒、诊断里的健康卡都从这里取）：按"查看"读，Agent 据它找本人还没看的提醒；
// class 非空时只列这一类（如 reminder）。
func (h *handlers) unread(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
		return denied("credential kind cannot read unread deliveries", "use an owner or agent credential")
	}
	class := domain.DeliveryClass(r.URL.Query().Get("class"))
	ds := []domain.Delivery{}
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		all, err := h.q.Unread(tx)
		if err == nil {
			all, err = inbound.ResolveEntries(tx, all)
		}
		if err != nil {
			return err
		}
		rs := readscope.New(tx, p.Caller)
		for _, d := range all {
			if inbound.AllHandled(d) || class != "" && d.Class != class { // 整卡条目都已处理的视同已读（§9.3）
				continue
			}
			if !rs.All() { // 外部钥匙按来源档位裁，与 apa context 里的投递同一口径（§14.14）
				t, err := tierOf(tx, rs, d)
				if err != nil {
					return err
				}
				if t == readscope.None {
					continue
				}
				if t == readscope.Meta {
					d.Content.Summary, d.Content.Options = "", nil
				}
			}
			ds = append(ds, d)
		}
		return nil
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": ds})
}

// tierOf 是外部钥匙对一条投递的档位：挂事项的按事项，只出自一个来源的按那个来源；
// 出自多个来源的（来源处理结论等）没有单一档位可比，只给元信息。
func tierOf(tx *store.Tx, rs *readscope.Reader, d domain.Delivery) (string, error) {
	if d.Item != "" {
		it, err := kitems.Get(tx, d.Item)
		var de *domain.Error
		if errors.As(err, &de) && de.Code == domain.CodeNotFound {
			return readscope.Meta, nil // 占位事项（合并摘要等）
		}
		if err != nil {
			return readscope.None, err
		}
		return rs.ItemTier(it)
	}
	if d.Origin != nil && d.Origin.Source != "" {
		return rs.Tier(d.Origin.Source), nil
	}
	return readscope.Meta, nil
}

type sourceResult struct {
	domain.Delivery
	Handled bool `json:"handled"`
}

// sourceResults 返回某个本地日（默认今天）的来源处理结论卡：条目与处理状态按与 Web 未读同一处判定现算，
// handled 为真的卡在 Web 已视同已读。两层都推时只列基础那份，不列 <id>@agent。
func (h *handlers) sourceResults(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
		return denied("credential kind cannot read source results", "use an owner or agent credential")
	}
	day := clock.Now().In(time.Local)
	if v := r.URL.Query().Get("date"); v != "" {
		var err error
		if day, err = time.ParseInLocation(time.DateOnly, v, time.Local); err != nil {
			return domain.NewError(domain.CodeInvalidRequest, "date must be YYYY-MM-DD", "send date=2026-01-31 or omit it")
		}
	}
	from := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.Local)
	out := []sourceResult{}
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		ds, err := h.q.Created(tx, attention.BatchResultID(""), from, from.AddDate(0, 0, 1))
		if err != nil {
			return err
		}
		ids := map[string]bool{}
		for _, d := range ds {
			ids[d.ID] = true
		}
		ds = slices.DeleteFunc(ds, func(d domain.Delivery) bool {
			base, _, two := strings.Cut(d.ID, "@")
			return two && ids[base]
		})
		if ds, err = inbound.ResolveEntries(tx, ds); err != nil {
			return err
		}
		for _, d := range ds {
			out = append(out, sourceResult{Delivery: d, Handled: inbound.AllHandled(d)})
		}
		return nil
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"date": from.Format(time.DateOnly), "results": out})
}

// today 返回当前自然日的推送计数（delivery.TodayCounts）：只读，不写 Event；按"查看"读，Agent 据它说清今天推了多少。
func (h *handlers) today(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
		return denied("credential kind cannot read push counts", "use an owner or agent credential")
	}
	var c delivery.TodayCounts
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		c, err = h.q.Today(tx, pol)
		return err
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, c)
}

// mark 是标已读与撤销：请求体可带 {"reason"}（Agent 必填），交给命令管线判组、校验与留痕；返回命令结果。
func (h *handlers) mark(cmd string) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var in struct {
			Reason string `json:"reason"`
		}
		if r.ContentLength != 0 {
			if err := core.DecodeJSON(r, &in); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(map[string]string{"id": r.PathValue("id"), "reason": in.Reason})
		if err != nil {
			return err
		}
		res, err := h.x.Do(r.Context(), command.Request{Identity: p.Identity, Command: cmd, Input: raw, WebURL: p.WebURL})
		if err != nil {
			return err
		}
		return core.WriteJSON(w, http.StatusOK, res.Value)
	}
}
