package background

// 事项结束即停运行（§13.6）：一条命令让事项进入终态（done、dropped，不论经转阶段、回执、回答、并入还是撤销）时，
// 同一事务里给该事项与它全部后代上排队中、运行中的 Agent 运行各记一条 run.stopped（谁结束的事项、为什么），
// 提交后交外呼调用器逐个停下：排队的出队，在跑的结束进程组并调声明的取消命令，落账与收尾同中途停止。
// 让事项结束的那次运行自己（回执 done 的运行者）不停，它正在收尾。

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CauseItemEnded 是 run.stopped 载荷的 cause：事项进入终态时由内核停下（没有 cause 的是有人按"停止"停下的）。
const CauseItemEnded = "item_ended"

// Stopper 是外呼调用器的中途停止（*proc.Dispatcher 满足它）。
type Stopper interface {
	Stop(ctx context.Context, id, why string) (domain.Run, error)
}

// stopOnEnd 是同事务回调：本命令让哪些事项从非终态进入了终态，就给它们与后代上在途的运行记 run.stopped。
func (s *Service) stopOnEnd(c *command.Ctx) error {
	seen := map[string]bool{}
	for _, e := range c.Events() {
		if seen[e.Object] || !endedBy(e) {
			continue
		}
		seen[e.Object] = true
		it, err := items.Get(c.Tx, e.Object)
		if err != nil {
			return err
		}
		if !it.Phase.Terminal() { // 同一命令里又被改回来了
			continue
		}
		if err := s.stopUnder(c, it); err != nil {
			return err
		}
	}
	return nil
}

// endedBy 认出一条把事项从非终态带进终态的事项事件（载荷里的前后快照，items 的事件载荷）。
func endedBy(e domain.Event) bool {
	var p struct {
		Before *struct{ Phase domain.Phase } `json:"before"`
		Item   *struct{ Phase domain.Phase } `json:"item"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.Before == nil || p.Item == nil {
		return false
	}
	return !p.Before.Phase.Terminal() && p.Item.Phase.Terminal()
}

func (s *Service) stopUnder(c *command.Ctx, ended domain.Item) error {
	queue, seen := []string{ended.ID}, map[string]bool{ended.ID: true}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		runs, err := proc.Active(c.Tx, id)
		if err != nil {
			return err
		}
		for _, rec := range runs {
			if slices.ContainsFunc(c.Caller.Runs, func(r domain.Run) bool { return r.ID == rec.Run.ID }) {
				continue // 不停掉发起结束的那一方自己在途的运行：它正在收尾
			}
			if done, err := Stopped(c.Tx, id, rec.Run.ID); err != nil || done {
				if err != nil {
					return err
				}
				continue
			}
			b, _ := json.Marshal(map[string]any{"run_id": rec.Run.ID, "category": rec.Run.Category, "from": rec.Run.State,
				"cause": CauseItemEnded, "item": ended.ID, "phase": ended.Phase})
			if _, err := c.Emit(domain.Event{Type: domain.EvRunStopped, Object: id, Reason: "item " + ended.ID + " " + string(ended.Phase), Payload: b}); err != nil {
				return err
			}
		}
		kids, err := items.Children(c.Tx, id)
		if err != nil {
			return err
		}
		for _, k := range kids {
			if !seen[k.ID] {
				seen[k.ID] = true
				queue = append(queue, k.ID)
			}
		}
	}
	return nil
}

// stopCommitted 在命令提交后停下本命令记了 run.stopped（cause=item_ended）的运行。停止要等在跑的进程收尾，
// 不占命令的响应；停不下（取消命令失败、执行者那边联系不上）时运行照样以 stopped 落账，原因里带上取消失败的说明。
func (s *Service) stopCommitted(cm command.Commit) {
	if s.o.Stop == nil || len(cm.Seqs) == 0 {
		return
	}
	lo, hi := cm.Seqs[0], cm.Seqs[len(cm.Seqs)-1]
	var (
		runs []string
		why  = map[string]string{}
	)
	if err := s.o.Store.View(context.Background(), func(tx *store.Tx) error {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvRunStopped}, lo-1, int(hi-lo+1))
		for _, en := range es {
			var p struct {
				Run   string `json:"run_id"`
				Cause string `json:"cause"`
			}
			if en.Event.Seq > hi || json.Unmarshal(en.Event.Payload, &p) != nil || p.Cause != CauseItemEnded {
				continue
			}
			runs, why[p.Run] = append(runs, p.Run), en.Event.Reason+" by "+en.Event.Actor.Principal
		}
		return err
	}); err != nil {
		s.fail("", err)
		return
	}
	if len(runs) == 0 {
		return
	}
	go func() {
		for _, id := range runs {
			var de *domain.Error
			if _, err := s.o.Stop.Stop(context.Background(), id, why[id]); err != nil && !(errors.As(err, &de) && de.Code == domain.CodeConflict) { // conflict：停止送到前它自己结束了
				s.fail(id, err)
			}
		}
	}()
}
