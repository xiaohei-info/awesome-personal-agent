package health

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/attention"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/chain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Module 登记健康告警的消费游标。游标从 chain 模块的旧游标接手（模块名排序保证 chain 先迁移），
// 已有账本里的历史告警不会被补发。
var Module = store.Module{Name: "health", Migrations: []store.Migration{{
	Version: 1, Name: "create-health-cursor",
	SQL: `CREATE TABLE health_cursor (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	seq INTEGER NOT NULL
);
INSERT INTO health_cursor (id, seq) SELECT id, seq FROM chain_cursor;`,
}}}

// ScreeningKind 是 web_only 初筛失败 health.alert 的 payload.kind。初筛失败按策略规则继续、逐事项发生，
// 设计（§14.4）只要求进健康视图，不产出投递；这是唯一不出投递的健康告警。
const ScreeningKind = "screening"

// DraftKind 是 decision-card 包的卡片文案、阈值判定与摘要起草失败的 payload.kind。与初筛失败同理：
// 逐事项发生、按规则继续，只进健康视图（"模型不可用"），不出投递。
const DraftKind = "decision-card"

// Notifier 是"健康告警 → 健康类投递"的唯一出口（设计 §15.2）：按游标读 health.alert，
// 每条以事件序号为幂等键产出一条 class=health 的投递，重复处理不会重复投递。
// 各模块只记 health.alert，不自建健康投递；本包只写自己的游标与投递队列。
// 送到哪按投递矩阵的 health 行，经触达（attention.Notify）入队；这一行不判静默、不合并，健康类不计日上限、不受暂停。
type Notifier struct{ att *attention.Attention }

// NewNotifier 返回 Notifier；att 必填。
func NewNotifier(att *attention.Attention) *Notifier { return &Notifier{att} }

// Sync 在调用方事务内处理游标之后的全部 health.alert。
func (n *Notifier) Sync(tx *store.Tx) error {
	var after int64
	r, err := tx.Query(`SELECT seq FROM health_cursor WHERE id = 1`)
	if err != nil {
		return err
	}
	if r.Next() {
		err = r.Scan(&after)
	}
	if err == nil {
		err = r.Err()
	}
	r.Close()
	if err != nil {
		return err
	}
	head, err := eventlog.Head(tx)
	if err != nil {
		return err
	}
	if after > head { // 账本被恢复到较早状态：从头来，宁可重算也不漏（投递幂等）
		after = 0
	}
	for {
		es, err := eventlog.Query(tx, eventlog.Filter{Type: domain.EvHealthAlert}, after, 500)
		if err != nil {
			return err
		}
		if len(es) == 0 {
			break
		}
		for _, en := range es {
			after = en.Event.Seq
			d, ok, err := alertNotice(tx, en)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if err := n.att.Notify(tx, d); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(`INSERT INTO health_cursor (id, seq) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET seq = excluded.seq`, after)
	return err
}

// alertNotice 把一条 health.alert 按类别换成给本人看的健康类提醒：说清出了什么事、要做什么；原始原因只留健康页。
// 本人无事可做的类别（初筛与起草失败、时钟迟到、回执被拒——执行者自己应重报）不出投递；认不出的类别照样提醒去健康页看。
func alertNotice(tx *store.Tx, en eventlog.Entry) (attention.Notice, bool, error) {
	e := en.Event
	var p struct {
		Kind    string            `json:"kind"`
		Code    domain.NoticeCode `json:"code"`
		Item    string            `json:"item"`
		Pack    string            `json:"pack"`
		Dropped bool              `json:"dropped"`
	}
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &p) // 墓碑化后没有内容：按认不出的类别出投递
	}
	switch p.Kind {
	case ScreeningKind, DraftKind, ClockLagKind, command.ReceiptKind:
		return attention.Notice{}, false, nil
	}
	d := attention.Notice{ID: fmt.Sprintf("health:%d", e.Seq), Item: e.Object, Class: domain.DeliveryHealth}
	say := func(title, action, url string) {
		d.Content = domain.DeliveryContent{Title: title, Summary: action, WebURL: url}
	}
	say("APA 有一处异常", "去健康页看", "/health")

	// 告警说的是哪件事：有标题就用标题，链接指向它。
	subject, itemURL := "", ""
	for _, id := range []string{p.Item, e.Object} {
		if !strings.HasPrefix(id, "itm_") { // 没有对象的命令记在命令名下（如 executor.list），不是事项
			continue
		}
		it, err := items.Get(tx, id)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return d, false, err
		}
		subject, itemURL = "「"+it.Title+"」", "/items/"+it.ID
		break
	}
	named := cmp.Or(subject, "一条自动处理")

	if t, ok := chain.TripOf(en); ok {
		runURL := ""
		if t.Run != "" {
			runURL = "/runs/" + t.Run
		}
		say(named+"连着触发太多层，已停下", fmt.Sprintf("超过 %d 层就只记录不派发 —— 要继续就在页面上重新委派", t.Threshold), cmp.Or(itemURL, runURL, "/health"))
		return d, true, nil
	}
	switch {
	case p.Kind == "source":
		src, err := registry.Get(tx, e.Object)
		if isNotFound(err) {
			return d, true, nil
		} else if err != nil {
			return d, false, err
		}
		say("来源「"+cmp.Or(src.Name, src.ID)+"」已停用", "遇到无法自动恢复的问题 —— 去来源页看原因，修好后重新启用", "/sources/"+src.ID)
	case p.Kind == "pack":
		say("能力包「"+p.Pack+"」没加载上", "仍在用上一版 —— 去健康页看原因，改好后生效", "/health")
	case p.Kind == "source_batch_blocked":
		say("来源消息在排队，处理的 Agent 起不来", "去设置里检查处理来源的 Agent", "/settings/source-pipeline")
	case p.Kind == "source_names":
		say("有来源还没起名字", "先按类型命名了 —— 去来源页改成认得出的名字", "/sources")
	case p.Kind == "rules_upgrade":
		say("提醒类自动规则已改为自动执行", "不想要的可以到提醒设置里关掉", "/settings/notify")
	case e.Reason == RuleFallbackReason:
		say("一条自动处理规则改过内容，已暂停自动执行", "去设置里确认是否重新开启", "/settings/agents")
	case p.Code == domain.NoticeResumeRefused:
		say(named+"没能自动接着做", "去事项里决定是否重新派给 Agent", cmp.Or(itemURL, "/health"))
	case p.Code == domain.NoticeModelUnset:
		say(named+"没做：需要的模型还没接", "去模型设置接上", "/settings/models")
	case p.Code == domain.NoticeModelsPaused:
		say(named+"没做：模型已暂停", "去模型设置恢复", "/settings/models")
	case p.Code == domain.NoticeOutboundBlocked:
		say(named+"没做：内容不允许送给模型", "去来源页选外发范围", "/sources")
	case p.Code != "" && p.Dropped:
		say(named+"这一份没生成", "去定时安排点「立即跑一次」，或看事项里的原因", cmp.Or(itemURL, "/health"))
	case p.Code != "":
		say(named+"的自动处理没做成", "去事项里看原因，决定自己处理还是放弃", cmp.Or(itemURL, "/health"))
	}
	return d, true, nil
}

// PackRejected 记一条能力包加载失败的 health.alert，作为 packs.Options.OnReject 的落账函数；
// 加载器自己不写账本。同一包的同一内容只通知一次由加载器保证。
func PackRejected(tx *store.Tx, r packs.Rejection) error {
	p, _ := json.Marshal(map[string]string{"kind": "pack", "pack": r.Pack, "source": string(r.Source), "hash": r.Hash, "reason": r.Reason})
	_, err := eventlog.Append(tx, domain.Event{Type: domain.EvHealthAlert, Object: "pack:" + r.Pack, Payload: p,
		Actor:  domain.Actor{Type: domain.ActorSystem, Principal: "kernel:packs", Via: domain.ViaCLI},
		Reason: "capability pack " + r.Pack + " rejected, previous valid version kept: " + r.Reason})
	return err
}

// Attach 让命令提交后立即追赶健康告警。失败不丢告警：游标没推进，下一次 Sync 会重做。
// 不经命令提交写账本的模块（后台运行、规则、跟进、初筛、能力包加载）由组装处在落账后另调 Sync。
func (n *Notifier) Attach(x *command.Executor, st *store.Store, onErr func(error)) {
	x.OnCommit(func(command.Commit) {
		if err := st.Update(context.Background(), n.Sync); err != nil && onErr != nil {
			onErr(err)
		}
	})
}
