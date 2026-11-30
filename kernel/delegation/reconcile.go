package delegation

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 对账收尾的原因（delegation.dispatch_updated 的 reason，§6.17）。
const (
	ReasonRunFinished = "reconcile: run already finished"          // APA 拉起的运行已终结，收尾漏掉了
	ReasonCheckGone   = "reconcile: harness reports it ended"      // 核对命令说对方那边已结束或已不在
	ReasonUnconfirmed = "reconcile: not confirmed running in time" // 统一时限内没能确认还在跑（没有核对命令、没有句柄或一直核对不出）
)

// runSettleGrace 是 APA 拉起的运行终结之后留给正常收尾（kernel/background 的 FinishRun）的时间，过了仍在跑才由对账收尾。
const runSettleGrace = 10 * time.Minute

// Reconciler 是在跟派活的对账（§6.17）：APA 跟踪的每一条派活都能收尾，不靠结束事件必达。
// 启动时与之后每个维护间隔调一次 Reconcile：
//   - APA 拉起的（有 run）：运行已终结而记录仍在跑，转 ended；
//   - 宿主自己派出的（没有 run）：写下它的宿主的生效声明有 headless.check、记录有句柄或会话句柄时，按 Every 的间隔跑一次核对：
//     零退出为还在跑，exit_codes.gone 转 ended；从开始（或上次确认还在跑）起超过统一时限（策略 background_run_timeout_sec）
//     仍没确认还在跑的，转 lost。没有核对命令或句柄的只按时限。
//
// 核对命令只来自本人确认过的声明，句柄作为参数原样交出，内核不解释句柄；外呼经 Probe（kernel/outcall/proc），本模块不起进程。
type Reconciler struct {
	Store *store.Store
	Probe func(ctx context.Context, argv []string) (int, error)
	Every time.Duration
	Now   func() time.Time

	mu    sync.Mutex
	seen  map[string]time.Time // 记录 id → 上次核对时刻
	alive map[string]time.Time // 记录 id → 上次确认还在跑的时刻（进程内；重启后从开始时刻算）
}

type probeJob struct {
	d    Dispatch
	argv []string
	gone []int
}

// Reconcile 做一轮对账。单条核对失败只让这一条这轮核对不出，不中断其他记录。
func (r *Reconciler) Reconcile(ctx context.Context) error {
	now := r.Now()
	var (
		limit time.Duration
		done  = map[string]string{} // 记录 id → 转 ended 的原因
		jobs  []probeJob
		rest  []Dispatch // 没核对、要按时限看的
	)
	r.mu.Lock()
	if r.seen == nil {
		r.seen, r.alive = map[string]time.Time{}, map[string]time.Time{}
	}
	r.mu.Unlock()
	if err := r.Store.View(ctx, func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		limit = pol.BackgroundRunTimeout()
		ds, err := Running(tx)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if d.Run != "" {
				rec, err := proc.Get(tx, d.Run)
				if de, ok := err.(*domain.Error); ok && de.Code == domain.CodeNotFound {
					done[d.ID] = ReasonRunFinished
					continue
				}
				if err != nil {
					return err
				}
				if f := rec.Run.FinishedAt; rec.Run.State.Terminal() && (f == nil || now.Sub(*f) > runSettleGrace) {
					done[d.ID] = ReasonRunFinished
				}
				continue // 还在跑的由运行自己收尾（FinishRun）
			}
			hl, ok, err := executors.ActiveHeadless(tx, d.Harness)
			if err != nil {
				return err
			}
			if ok && hl.Check != nil && (len(d.Handle) > 0 || d.Session != "") && r.due(d.ID, now) {
				jobs = append(jobs, probeJob{d: d, argv: hl.CheckArgv(string(d.Handle), d.Session), gone: hl.ExitCodes[executors.ExitGone]})
				continue
			}
			rest = append(rest, d)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, j := range jobs {
		code, err := r.Probe(ctx, j.argv)
		r.mu.Lock()
		r.seen[j.d.ID] = now
		switch {
		case err == nil && code == 0:
			r.alive[j.d.ID] = now
		case err == nil && slices.Contains(j.gone, code):
			done[j.d.ID] = ReasonCheckGone
		}
		r.mu.Unlock()
		if done[j.d.ID] == "" {
			rest = append(rest, j.d)
		}
	}
	lost := map[string]bool{}
	r.mu.Lock()
	for _, d := range rest {
		since := d.StartedAt
		if a, ok := r.alive[d.ID]; ok && a.After(since) {
			since = a
		}
		if now.Sub(since) > limit {
			lost[d.ID] = true
		}
	}
	r.mu.Unlock()
	if len(done) == 0 && len(lost) == 0 {
		return nil
	}
	return r.Store.Update(ctx, func(tx *store.Tx) error {
		for id, reason := range done {
			if err := closeDispatch(tx, id, DispatchEnded, reason, now); err != nil {
				return err
			}
		}
		for id := range lost {
			if err := closeDispatch(tx, id, DispatchLost, ReasonUnconfirmed, now); err != nil {
				return err
			}
		}
		r.forget(done, lost)
		return nil
	})
}

// forget 丢掉已收尾记录的核对时刻。
func (r *Reconciler) forget(done map[string]string, lost map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range done {
		delete(r.seen, id)
		delete(r.alive, id)
	}
	for id := range lost {
		delete(r.seen, id)
		delete(r.alive, id)
	}
}

// due 报告这条记录这轮该不该核对（距上次核对满 Every）。
func (r *Reconciler) due(id string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	last, ok := r.seen[id]
	return !ok || now.Sub(last) >= r.Every
}

// closeDispatch 把仍在跑的记录 id 转到终态 state，记 delegation.dispatch_updated（内核身份）；已不在跑的不动（并发收尾在先）。
func closeDispatch(tx *store.Tx, id, state, reason string, at time.Time) error {
	d, err := GetDispatch(tx, id)
	if err != nil || d.State != DispatchRunning {
		return err
	}
	d.State, d.EndedAt = state, &at
	if state == DispatchLost {
		d.Resumable = false
	}
	if err := putDispatch(tx, d); err != nil {
		return err
	}
	object, depth := unattachedObject, 0
	if d.Attached() {
		object = d.Item
		if depth, err = items.ChainDepth(tx, d.Item); err != nil {
			return err
		}
	}
	_, err = eventlog.Append(tx, domain.Event{Type: EvDispatchUpdated, Object: object, Reason: reason, Payload: dispatchPayload(d), ChainDepth: depth, At: at,
		Actor: domain.Actor{Type: domain.ActorSystem, Principal: "delegation:reconcile", Via: domain.ViaClock}})
	return err
}
