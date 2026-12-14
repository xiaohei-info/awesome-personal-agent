package background

// 递话（§13.6）：给正在跑的 Agent 后台运行追加要求。run.steer 只判权限，并在一个事务里把这段话写成讨论里的一条发言、
// 在运行的目标事项上记一条 run.steered（谁、何时、递给哪个运行、哪条发言）；递出去由外呼调用器跑声明的递话命令（proc.Dispatcher.Steer），
// 结果由本模块记一条 run.steer_delivered（送没送达、没送达的类别码）。运行还在排队时先存着，拉起后第一时间递（Service.Started）。
// 没送达不判运行失败、不改事项；直接递的结果当场交回发起人，排队后再递没送达的给本人发一条通知（kernel/attention）。

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Steerer 是外呼调用器的递话（*proc.Dispatcher 满足它）。
type Steerer interface {
	Steer(ctx context.Context, id, text string) error
}

// run.steered 载荷里递话的去向。
const (
	SteerSending = "sending" // 运行在跑，提交后当场递
	SteerPending = "queued"  // 运行还在排队，拉起后递
)

type steerIn struct {
	Run     string `json:"run"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to,omitempty"`
}

// SteerResult 是 run.steer 的结果：发言写在哪个事项（Item）的哪一条（Comment），运行是否还在排队。
type SteerResult struct {
	Run     string `json:"run"`
	Target  string `json:"target"`
	Item    string `json:"item"`
	Comment string `json:"comment"`
	Queued  bool   `json:"queued,omitempty"`
}

// steerPayload 是 run.steered 的载荷。
type steerPayload struct {
	Run      string `json:"run_id"`
	Comment  string `json:"comment"`
	Item     string `json:"item"` // 发言所在的事项（由 @ 建出的子事项是父事项的讨论，否则是目标事项自己）
	Executor string `json:"executor,omitempty"`
	Text     string `json:"text"`
	Delivery string `json:"delivery"`
}

// deliveredPayload 是 run.steer_delivered 的载荷。Deferred 为真表示是排队时存下、拉起后才递的；By 是发起递话的操作者。
type deliveredPayload struct {
	Run       string       `json:"run_id"`
	Comment   string       `json:"comment"`
	Delivered bool         `json:"delivered"`
	Fault     string       `json:"fault,omitempty"`
	Detail    string       `json:"detail,omitempty"`
	Deferred  bool         `json:"deferred,omitempty"`
	By        domain.Actor `json:"by"`
}

func parseSteer(tx *store.Tx, in json.RawMessage) (steerIn, proc.Record, error) {
	var v steerIn
	if err := json.Unmarshal(in, &v); err != nil || v.Run == "" {
		return v, proc.Record{}, domain.NewError(domain.CodeInvalidRequest, "run is required", "send the run id")
	}
	rec, err := proc.Get(tx, v.Run)
	if err != nil {
		return v, rec, err
	}
	if c := rec.Run.Category; c != domain.RunBackground && c != domain.RunTask {
		return v, rec, domain.NewError(domain.CodeInvalidRequest, "only Agent background runs take added instructions", "pick a background or task run")
	}
	return v, rec, nil
}

// steerSpec 是 run.steer（POST /runs/{id}/steer、apa run steer）：与中途停止同组（"改日常规则与提醒"，本人在 Web 恒可用）。
func steerSpec() command.Spec {
	return command.Spec{Name: "run.steer", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/running", KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			_, rec, err := parseSteer(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			it, err := items.Get(tx, rec.Run.Target)
			if err != nil {
				return authz.Object{}, err
			}
			return authz.Object{ID: it.ID, Assignee: it.Assignee, Kind: string(it.Kind), Project: it.Project}, nil
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, rec, err := parseSteer(tx, in)
			if err != nil {
				return err
			}
			if rec.Run.State.Terminal() {
				return domain.NewError(domain.CodeConflict, "run already ended as "+string(rec.Run.State)+"; nothing to hand the text to",
					"comment in the discussion instead, or @ the executor again to start a new run")
			}
			if len(rec.Spec.Steer) == 0 {
				who := rec.Run.Harness
				if rec.Run.AgentSnapshot != nil && rec.Run.Executor != "" {
					who = rec.Run.Executor + " (" + rec.Run.Harness + ")"
				}
				return domain.NewError(domain.CodeInvalidRequest, "this run cannot take added instructions: the declaration that started "+who+" has no headless.steer (or the run started before it was added)",
					"comment in the discussion without handing it over (apa item comment), or stop the run and @ the executor again; to enable it, add headless.steer to the declaration (appendix A.2)")
			}
			item, reply, err := steerPlace(tx, rec.Run.Target, v.ReplyTo)
			if err != nil {
				return err
			}
			return items.CheckComment(tx, item, v.Text, nil, reply)
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, rec, err := parseSteer(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			item, reply, err := steerPlace(c.Tx, rec.Run.Target, v.ReplyTo)
			if err != nil {
				return nil, err
			}
			w, err := items.AppendComment(c.Tx, item, domain.Progress{Text: v.Text, ReplyTo: reply, Actor: c.Caller.Actor.Principal}, c.Now())
			if err != nil {
				return nil, err
			}
			if _, err := command.Bump(c.Tx, item); err != nil { // 发言所在的事项变了；运行的目标事项本身不变（KeepVersion）
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: w.Type, Object: w.Object, Payload: w.Payload, Reason: "steer run " + v.Run}); err != nil {
				return nil, err
			}
			var written struct {
				Progress domain.Progress `json:"progress"`
			}
			if err := json.Unmarshal(w.Payload, &written); err != nil {
				return nil, err
			}
			out := SteerResult{Run: v.Run, Target: rec.Run.Target, Item: item, Comment: written.Progress.ID, Queued: rec.Run.State == domain.RunQueued}
			p := steerPayload{Run: v.Run, Comment: out.Comment, Item: item, Text: v.Text, Delivery: SteerSending}
			if out.Queued {
				p.Delivery = SteerPending
			}
			if rec.Run.AgentSnapshot != nil {
				p.Executor = rec.Run.Executor
			}
			b, _ := json.Marshal(p)
			_, err = c.Emit(domain.Event{Type: domain.EvRunSteered, Object: rec.Run.Target, Reason: "steer run " + v.Run, Payload: b})
			return out, err
		}}
}

// steerPlace 定递话写在哪条讨论里：由 @ 建出的委派子事项，写在父事项的讨论里、默认回复发起的那条发言（执行者的回执也挂在那里）；
// 其余写在目标事项自己的讨论里。reply 非空时必须是那条讨论里已有的发言。
func steerPlace(tx *store.Tx, target, reply string) (item, replyTo string, err error) {
	it, err := items.Get(tx, target)
	if err != nil {
		return "", "", err
	}
	item, replyTo = it.ID, reply
	if it.Origin != nil && it.Origin.Source == delegation.OriginMention {
		parent, ok, err := items.ParentOf(tx, it.ID)
		if err != nil {
			return "", "", err
		}
		if ok {
			item = parent
			if replyTo == "" {
				replyTo = it.Origin.Ref
			}
		}
	}
	return item, replyTo, items.CheckReplyTo(tx, item, replyTo)
}

// Delivery 是一次递话的结果：送达、还在排队（拉起后递），或没送达（Fault 是类别码）。
type Delivery struct {
	Delivered bool   `json:"delivered"`
	Queued    bool   `json:"queued,omitempty"`
	Fault     string `json:"fault,omitempty"`
}

// steerRetry 是拉起后递排队时存下的话的重试间隔：执行者那边的会话可能还没登记好（按运行 id 找不到）。
var steerRetry = []time.Duration{0, 2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}

// steering 记本进程正在递的发言，同一条不会同时由提交方与拉起回调各递一次。
var steering sync.Map

// SteerNow 在 run.steer 提交之后递出。提交时运行在跑（queued 为假）：当场递这次运行所有还没递的话（只试一次），返回 comment 那一条的结果。
// 提交时还在排队：不等，另起一次带重试的递送（运行恰在提交前后拉起时，拉起回调可能读不到这条），交回 Queued；仍在排队的留给 Started。
func (s *Service) SteerNow(ctx context.Context, run, comment string, queued bool) (Delivery, error) {
	if queued {
		go func() {
			if _, err := s.deliverPending(context.Background(), run, true); err != nil {
				s.fail(run, err)
			}
		}()
		return Delivery{Queued: true}, nil
	}
	ds, err := s.deliverPending(ctx, run, false)
	if err != nil {
		return Delivery{}, err
	}
	if d, ok := ds[comment]; ok {
		return d, nil
	}
	return Delivery{Queued: true}, nil // 正在由拉起回调递
}

// Started 供 proc.Options.OnStarted：运行拉起后递出排队时存下的话，找不到会话时按 steerRetry 退避再试；
// 同时另起一次回读实际模型与思考档（readBack）。
func (s *Service) Started(r domain.Run) {
	if r.Category != domain.RunBackground && r.Category != domain.RunTask {
		return
	}
	if s.o.Inspect != nil && r.AgentSnapshot != nil && r.ReportedModel == "" && r.ReportedThinking == "" {
		go s.readBack(r.ID)
	}
	if _, err := s.deliverPending(context.Background(), r.ID, true); err != nil {
		s.fail(r.ID, err)
	}
}

// Inspector 是外呼调用器的回读（*proc.Dispatcher 满足它）。
type Inspector interface {
	Inspect(ctx context.Context, id string) (model, thinking string, err error)
}

// inspectRetry 是回读的重试间隔：刚拉起时执行者那边的会话可能还没登记好（按运行 id 找不到）。
var inspectRetry = []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second}

// readBack 回读这次运行实际用的模型与思考档并记到运行上（出处"执行者回报"，§13.6）。声明没有模型/思考档回读时什么都不做；
// 重试用完仍取不到就作罢，界面照旧显示拉起时的生效值或"执行者自带"。回读不判运行成败。
func (s *Service) readBack(run string) {
	var hasModelInspect bool
	if err := s.o.Store.View(context.Background(), func(tx *store.Tx) error {
		rec, err := proc.Get(tx, run)
		if err != nil {
			return err
		}
		in := rec.Spec.Inspect
		hasModelInspect = in != nil && len(in.Command) > 0 && (in.Model != "" || in.Thinking != "")
		return nil
	}); err != nil || !hasModelInspect {
		return
	}
	for _, wait := range inspectRetry {
		time.Sleep(wait)
		model, thinking, err := s.o.Inspect.Inspect(context.Background(), run)
		if errors.Is(err, proc.ErrNoInspect) {
			return
		}
		if err != nil {
			continue
		}
		if err := s.o.Store.Update(context.Background(), func(tx *store.Tx) error { return proc.SetReported(tx, run, model, thinking) }); err != nil {
			s.fail(run, err)
		}
		return
	}
}

// pendingSteer 是一条还没记送达结果的递话。
type pendingSteer struct {
	steerPayload
	target string
	by     domain.Actor
}

// pendingSteers 返回运行 run 上还没记送达结果的递话，按记录先后。
func pendingSteers(tx *store.Tx, run string) ([]pendingSteer, error) {
	rec, err := proc.Get(tx, run)
	if err != nil {
		return nil, err
	}
	es, err := eventlog.Query(tx, eventlog.Filter{Object: rec.Run.Target, Run: run}, 0, 1000)
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	var all []pendingSteer
	for _, en := range es {
		switch en.Event.Type {
		case domain.EvRunSteered:
			var p steerPayload
			if json.Unmarshal(en.Event.Payload, &p) == nil && p.Run == run {
				all = append(all, pendingSteer{steerPayload: p, target: en.Event.Object, by: en.Event.Actor})
			}
		case domain.EvRunSteerDelivered:
			var p deliveredPayload
			if json.Unmarshal(en.Event.Payload, &p) == nil {
				done[p.Comment] = true
			}
		}
	}
	var out []pendingSteer
	for _, p := range all {
		if !done[p.Comment] {
			out = append(out, p)
		}
	}
	return out, nil
}

// deliverPending 递出运行 run 上还没递的话。运行还在排队时什么都不做（Queued）；retry 为真时找不到会话按 steerRetry 再试。
func (s *Service) deliverPending(ctx context.Context, run string, retry bool) (map[string]Delivery, error) {
	var ps []pendingSteer
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		ps, err = pendingSteers(tx, run)
		return err
	}); err != nil {
		return nil, err
	}
	out := map[string]Delivery{}
	for _, p := range ps {
		if _, busy := steering.LoadOrStore(p.Comment, true); busy {
			continue
		}
		d, err := s.deliver(ctx, p, retry)
		steering.Delete(p.Comment)
		if err != nil {
			return out, err
		}
		out[p.Comment] = d
	}
	return out, nil
}

func (s *Service) deliver(ctx context.Context, p pendingSteer, retry bool) (Delivery, error) {
	if s.o.Steer == nil {
		return s.settleSteer(ctx, p, &proc.SteerError{Code: proc.SteerUndeclared, Detail: "no steer outcall configured"})
	}
	delays := steerRetry[:1]
	if retry {
		delays = steerRetry
	}
	var err error
	for _, wait := range delays {
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return Delivery{}, ctx.Err()
			}
		}
		err = s.o.Steer.Steer(ctx, p.Run, p.Text)
		var se *proc.SteerError
		switch {
		case err == nil:
			return s.settleSteer(ctx, p, nil)
		case errors.As(err, &se) && se.Code == proc.SteerQueued:
			return Delivery{Queued: true}, nil // 拉起后再递
		case errors.As(err, &se) && se.Code == proc.SteerFailed:
			continue // 会话可能还没登记好
		case errors.As(err, &se):
			return s.settleSteer(ctx, p, se)
		default:
			return Delivery{}, err
		}
	}
	var se *proc.SteerError
	errors.As(err, &se)
	return s.settleSteer(ctx, p, se)
}

// settleSteer 记一条 run.steer_delivered；se 为空是送达。
func (s *Service) settleSteer(ctx context.Context, p pendingSteer, se *proc.SteerError) (Delivery, error) {
	d := deliveredPayload{Run: p.Run, Comment: p.Comment, Delivered: se == nil, Deferred: p.Delivery == SteerPending, By: p.by}
	if se != nil {
		d.Fault, d.Detail = se.Code, se.Detail
	}
	body, _ := json.Marshal(d)
	err := s.o.Store.Update(ctx, func(tx *store.Tx) error {
		depth, err := items.ChainDepth(tx, p.target)
		if err != nil {
			return err
		}
		_, err = eventlog.Append(tx, domain.Event{Type: domain.EvRunSteerDelivered, Object: p.target, Actor: system,
			Reason: "steer " + p.Comment, Payload: body, ChainDepth: depth, At: s.o.Now()})
		return err
	})
	return Delivery{Delivered: d.Delivered, Fault: d.Fault}, err
}
