// Package runs 是运行记录分组的 HTTP 路由（附录 B.2，设计 §6.11）：
// GET /runs（可按 state、category、target、agent、executor 筛选，before 翻页）、GET /runs/{id}、正在跑 GET /runs/active、
// 运行轨迹 GET /runs/{id}/trace、中途停止 POST /runs/{id}/stop、递话 POST /runs/{id}/steer、重新接管 POST /runs/{id}/reattach（§13.6）。
//
// 路由里没有业务规则：Run 的读取在 kernel/outcall/proc，授权判定在 kernel/authz；
// 本层只做认证后的参数校验与搬运。响应只含 §6.11 的字段（状态、执行统计、授权依据），
// 不返回命令规格、stdin 与失败附注——它们可能带账本内容或运行环境。
// 健康汇总（队列统计）属于 kernel-health，不在这里。
package runs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	kwhy "github.com/xiaohei-info/awesome-personal-agent/kernel/why"
)

const (
	defaultLimit    = 100
	maxLimit        = 500
	maxLivenessIDs  = 50
)

// Stopper 是外呼调用器的运行控制（proc.Dispatcher.Stop 与 Reattach）。
type Stopper interface {
	Stop(ctx context.Context, id, why string) (domain.Run, error)
	Reattach(ctx context.Context, id string) (domain.Run, bool, error)
}

// Steerer 是后台运行模块的递话（background.Service.SteerNow）：run.steer 提交之后递出，交回送达结果。
type Steerer interface {
	SteerNow(ctx context.Context, run, comment string, queued bool) (background.Delivery, error)
}

// LivenessQuerier queries on-demand run liveness (background.LivenessCache.Query).
type LivenessQuerier interface {
	Query(ctx context.Context, ids []string) (background.LivenessReport, error)
}

// Routes 返回运行记录路由分组，交给 core.Deps.Groups。x 执行 run.stop、run.steer、run.reattach 的授权与留痕，stop 在命令提交后真正停下或重新接管运行，steer 在命令提交后递出那段话。
func Routes(st *store.Store, x *command.Executor, stop Stopper, steer Steerer, live ...LivenessQuerier) core.RouteGroup {
	h := &handlers{st: st, x: x, stop: stop, steer: steer}
	if len(live) > 0 {
		h.live = live[0]
	}
	return func(r *core.Router) {
		r.Handle(core.Route{Method: "GET", Path: "/runs", Handler: h.list})
		r.Handle(core.Route{Method: "GET", Path: "/runs/active", Handler: h.active})
		r.Handle(core.Route{Method: "GET", Path: "/runs/liveness", Handler: h.liveness})
		r.Handle(core.Route{Method: "GET", Path: "/runs/{id}", Handler: h.get})
		r.Handle(core.Route{Method: "GET", Path: "/runs/{id}/trace", Handler: h.trace})
		r.Handle(core.Route{Method: "POST", Path: "/runs/{id}/stop", MaxBody: 1 << 10, Handler: h.stopRun})
		r.Handle(core.Route{Method: "POST", Path: "/runs/{id}/steer", MaxBody: 64 << 10, Handler: h.steerRun})
		r.Handle(core.Route{Method: "POST", Path: "/runs/{id}/reattach", MaxBody: 1 << 10, Handler: h.reattachRun})
	}
}

type handlers struct {
	st    *store.Store
	x     *command.Executor
	stop  Stopper
	steer Steerer
	live  LivenessQuerier
}

// level：外部钥匙只给信封（§14.14），运行轨迹的行里有进展正文。
func level(p *core.Principal) authz.Level {
	if p.Caller.External() {
		return authz.LevelObserver
	}
	return p.Caller.Level
}

// active 是正在跑（§15.3）：排队与在跑的 Agent 运行，以及执行者自己派出、还在跟的派活。
func (h *handlers) active(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var out []kwhy.Active
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) {
		if err := authorize(tx, p); err != nil {
			return err
		}
		out, err = kwhy.ActiveOf(tx, kwhy.Request{Actor: p.Caller.Actor, Level: level(p)})
		return err
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// liveness probes on-demand activity for up to 50 running Agent runs (memory only, no ledger writes).
// External keys (envelope level, §14.14) do not receive last_action because it may contain command lines.
func (h *handlers) liveness(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var (
		ids  []string
		seen = map[string]bool{}
	)
	for _, raw := range strings.Split(r.URL.Query().Get("ids"), ",") {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) > maxLivenessIDs {
		return invalid("too many run ids", "pass at most "+strconv.Itoa(maxLivenessIDs)+" comma-separated ids")
	}
	if err := h.st.View(r.Context(), func(tx *store.Tx) error { return authorize(tx, p) }); err != nil {
		return err
	}
	var (
		report background.LivenessReport
		err    error
	)
	if h.live != nil {
		report, err = h.live.Query(r.Context(), ids)
	} else {
		report = background.LivenessReport{
			SilentAfterSec: policy.DefaultRunSilentAfterSec,
			Runs:           make(map[string]background.Liveness, len(ids)),
		}
		for _, id := range ids {
			report.Runs[id] = background.Liveness{State: background.LivenessUnsupported}
		}
	}
	if err != nil {
		return err
	}
	if p.Caller.External() {
		for id, v := range report.Runs {
			if v.Action != "" {
				v.Action = ""
				report.Runs[id] = v
			}
		}
	}
	return core.WriteJSON(w, http.StatusOK, report)
}

// trace 是一次运行的轨迹：运行记录、为哪件事跑、谁发起，以及这次运行写下的每一行。规矩改动的前值后值只给 Web 本人。
func (h *handlers) trace(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var out kwhy.RunTrail
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		if err := authorize(tx, p); err != nil {
			return err
		}
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		out, err = kwhy.RunTrailOf(tx, pol, kwhy.Request{Actor: p.Caller.Actor, Level: level(p), ID: r.PathValue("id")}, p.Web)
		return err
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, out)
}

// stopRun 中途停下一次运行（§13.6）：先经命令管线判权限并记 run.stopped（与重跑同组），再由外呼调用器停下。
// 已停过的不再记，照样确认一次停下（幂等）。返回停下之后的运行记录。
func (h *handlers) stopRun(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	id := r.PathValue("id")
	in, _ := json.Marshal(map[string]string{"run": id})
	ctx := context.WithoutCancel(r.Context())
	res, err := h.x.Do(ctx, command.Request{Identity: p.Identity, Command: "run.stop", Input: in, WebURL: p.WebURL})
	if err != nil {
		return err
	}
	var sr background.StopResult
	if err := json.Unmarshal(res.Value, &sr); err != nil {
		return err
	}
	run, err := h.stop.Stop(ctx, id, "stopped by "+p.Caller.Actor.Principal)
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"run": run, "item": sr.Item, "already": sr.Already})
}

// steerRun 给在跑的运行递一段话（§13.6）：先经命令管线判权限，把这段话记成讨论里的一条发言并记 run.steered（与中途停止同组），
// 再递给执行者。运行在跑时当场递、交回送达结果；还在排队时存着，拉起后递。没送达不是错误：响应照常 200，delivered 为假并带类别码。
func (h *handlers) steerRun(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var body struct {
		Text    string `json:"text"`
		ReplyTo string `json:"reply_to,omitempty"`
	}
	if err := core.DecodeJSON(r, &body); err != nil {
		return err
	}
	in, _ := json.Marshal(map[string]string{"run": r.PathValue("id"), "text": body.Text, "reply_to": body.ReplyTo})
	ctx := context.WithoutCancel(r.Context())
	res, err := h.x.Do(ctx, command.Request{Identity: p.Identity, Command: "run.steer", Input: in, WebURL: p.WebURL})
	if err != nil {
		return err
	}
	var sr background.SteerResult
	if err := json.Unmarshal(res.Value, &sr); err != nil {
		return err
	}
	d, err := h.steer.SteerNow(ctx, sr.Run, sr.Comment, sr.Queued)
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"run": sr.Run, "item": sr.Item, "target": sr.Target, "comment": sr.Comment,
		"delivered": d.Delivered, "queued": d.Queued, "fault": d.Fault})
}

// reattachRun reattaches a detached, failed, interrupted, or timed-out external Agent run to its
// underlying session via headless.await (§13.6). Idempotent when already watched in this process.
func (h *handlers) reattachRun(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	id := r.PathValue("id")
	in, _ := json.Marshal(map[string]string{"run": id})
	ctx := context.WithoutCancel(r.Context())
	res, err := h.x.Do(ctx, command.Request{Identity: p.Identity, Command: "run.reattach", Input: in, WebURL: p.WebURL})
	if err != nil {
		return err
	}
	var rr background.ReattachResult
	if err := json.Unmarshal(res.Value, &rr); err != nil {
		return err
	}
	run, already, err := h.stop.Reattach(ctx, id)
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"run": run, "item": rr.Item, "already": already})
}

// authorize：observer 及以上可读；ext 与 webhook 凭据另有用途，不能读账本。判定交给 authz。
func authorize(tx *store.Tx, p *core.Principal) error {
	if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
		return domain.NewError(domain.CodePermissionDenied, "credential kind cannot read the ledger", "use an owner or agent credential")
	}
	// Decision.Err 是 *domain.Error：直接返回会把 nil 指针包成非空 error。
	if d := authz.CanRead(authz.Request{Actor: p.Caller.Actor, Level: p.Caller.Level}); d.Err != nil {
		return d.Err
	}
	return nil
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var run domain.Run
	err := h.st.View(r.Context(), func(tx *store.Tx) error {
		if err := authorize(tx, p); err != nil {
			return err
		}
		rec, err := proc.Get(tx, r.PathValue("id"))
		run = rec.Run
		return err
	})
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, run)
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	// state、category 可逗号分隔多个（任一匹配）；before 是上一页最旧一条的 id，只取它之前入队的。
	states, categories, target, before := q.Get("state"), q.Get("category"), q.Get("target"), q.Get("before")
	agent, executor := q.Get("agent"), q.Get("executor") // 所属 Agent（声明 id）、执行者 id：运行快照里记下的
	stateSet, categorySet := map[domain.RunState]bool{}, map[domain.RunCategory]bool{}
	for _, s := range strings.Split(states, ",") {
		if s == "" {
			continue
		}
		if !validState(domain.RunState(s)) {
			return invalid("state is not a run state", "use queued, running, succeeded, failed, timeout, stopped or interrupted, comma separated")
		}
		stateSet[domain.RunState(s)] = true
	}
	for _, c := range strings.Split(categories, ",") {
		if c == "" {
			continue
		}
		if !validCategory(domain.RunCategory(c)) {
			return invalid("category is not a run category", "use judge, generate, task, background, source, transform or reader, comma separated")
		}
		categorySet[domain.RunCategory(c)] = true
	}
	limit := defaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return invalid("limit is out of range", "use 1 <= limit <= "+strconv.Itoa(maxLimit))
		}
		limit = n
	}
	f := proc.Filter{Target: target, Before: before, Newest: true, Limit: limit}
	for st := range stateSet {
		f.States = append(f.States, st)
	}
	for c := range categorySet {
		f.Categories = append(f.Categories, c)
	}
	if agent != "" || executor != "" {
		f.Match = func(rec proc.Record) bool {
			run := rec.Run
			return (agent == "" || run.AgentSnapshot != nil && policy.AgentKey(run.AgentID) == policy.AgentKey(agent)) &&
				(executor == "" || run.AgentSnapshot != nil && run.Executor == executor)
		}
	}
	out := []domain.Run{}
	err := h.st.View(r.Context(), func(tx *store.Tx) error {
		if err := authorize(tx, p); err != nil {
			return err
		}
		recs, err := proc.Query(tx, f)
		if errors.Is(err, proc.ErrNoSuchRun) {
			return invalid("before is not a run id", "use the id of the oldest run on the previous page")
		}
		if err != nil {
			return err
		}
		// The newest limit runs, returned in enqueue order.
		for i := len(recs) - 1; i >= 0; i-- {
			out = append(out, recs[i].Run)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func invalid(why, next string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, next)
}

func validState(s domain.RunState) bool {
	switch s {
	case domain.RunQueued, domain.RunRunning, domain.RunSucceeded, domain.RunFailed, domain.RunTimeout, domain.RunStopped, domain.RunInterrupted:
		return true
	}
	return false
}

func validCategory(c domain.RunCategory) bool {
	switch c {
	case domain.RunJudge, domain.RunGenerate, domain.RunTask, domain.RunBackground, domain.RunSourceBatch, domain.RunSource, domain.RunTransform, domain.RunReader:
		return true
	}
	return false
}
