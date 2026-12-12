// Package delivery 是投递队列（设计 §6.9、§10.2、§10.3）：触达产出投递，消费方来取。
// 状态机：pending → claimed（租约）→ delivered（ext 回报送达）→ acknowledged（本人确认）；
// 失败按退避重试（默认 1、3、7、15、30 分钟共 5 次），超限或无人领取转 fallback_web（Web 未读）；
// 本人确认只有 Confirm 一个入口（Web 点击、Web/聊天/渠道回答），任何未作废的状态都能转 acknowledged，包括退回 Web 的 fallback_web；
// 注入路由的投递没有领取方：不算积压，超过无人领取时限后注入过会话的收尾为 delivered，没注入过的转 Web 未读；
// 事项变化后旧版本转 superseded，被本人直接回答的那条记 acknowledged。注入只记 injections，不改状态。
// 本包只管投递表，在调用方事务内读写；内核不主动推送，何时产出投递由触达决定。
package delivery

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 路由约定：inject 由会话开始/消息前注入消费，wake 由网关插件领取，渠道路由用 ChannelRoute。
const (
	RouteInject = "inject"
	RouteWake   = "wake"
	// RouteWeb 是只在 Web 未读展示的路由：入队即 fallback_web，没有消费者。
	RouteWeb = "web"
)

// ChannelRoute 是渠道 ext 的路由；渠道由 ext 密钥确定（§10.3）。
func WakeRoute(agentID string) string {
	if agentID == "" {
		return RouteWake
	}
	return RouteWake + ":" + agentID
}

func ChannelRoute(name string) string { return "channel:" + name }

// 标已读与撤销的审计记录（命令在 kernel/attention）：不在对外稳定的事件类型表里，Object 是投递 id，Reason 是理由，载荷 {"ids": [...]} 是这次改了的投递。
const (
	EvRead   = "delivery.read"
	EvUnread = "delivery.unread"
)

// AgentSuffix 是两层都推时 Agent 层那条投递的 id 后缀（触达产出）；AgentAnswerPrefix 是"Agent 替你答了"提醒的 id 前缀。
const (
	AgentSuffix       = "@agent"
	AgentAnswerPrefix = "agent-answer:"
)

// AgentReadable 报告 Agent 能不能替本人把 d 标已读（§6.9）：只有提醒类，且不是"Agent 替你答了"（本人核对 Agent 替答的凭据）。
func AgentReadable(d domain.Delivery) bool {
	return d.Class == domain.DeliveryReminder && !strings.HasPrefix(strings.TrimSuffix(d.ID, AgentSuffix), AgentAnswerPrefix)
}

// AllVersions 传给 Supersede 表示作废该事项的所有未终结投递。
// It is only an upper bound for Supersede and never a stored version: Create rejects versions above MaxVersion.
const AllVersions = math.MaxInt64

// MaxVersion is the largest delivery version. Plugins and channel exts receive the version as a JSON number and send it
// back unchanged in their reports, so it must stay within the integers a double-precision JSON parser (such as
// JavaScript's) represents exactly, 2^53-1; a larger value comes back rounded and the report is refused.
const MaxVersion = 1<<53 - 1

// legacyWakeVersion is the version wake deliveries were stored with before they took version 1. Such rows read as
// version 1 so that plugins can report them (see list); nothing writes this value any more.
const legacyWakeVersion = math.MaxInt64

// Module 是本模块在存储层登记的迁移。
var Module = store.Module{Name: "delivery", Migrations: []store.Migration{{
	Version: 1, Name: "create-delivery",
	SQL: `CREATE TABLE delivery_delivery (
	id TEXT PRIMARY KEY,
	item TEXT NOT NULL,
	class TEXT NOT NULL,
	route TEXT NOT NULL,
	content TEXT NOT NULL,
	version INTEGER NOT NULL,
	state TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	claims INTEGER NOT NULL DEFAULT 0,
	next_attempt_at INTEGER NOT NULL DEFAULT 0,
	lease_until INTEGER NOT NULL DEFAULT 0,
	external_ref TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	read_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX delivery_delivery_route ON delivery_delivery(route, state);
CREATE INDEX delivery_delivery_item ON delivery_delivery(item);
CREATE TABLE delivery_injection (
	delivery_id TEXT NOT NULL REFERENCES delivery_delivery(id),
	session TEXT NOT NULL,
	at INTEGER NOT NULL,
	PRIMARY KEY (delivery_id, session)
) WITHOUT ROWID;`,
}, {
	Version: 2, Name: "add-delivery-run",
	SQL: `ALTER TABLE delivery_delivery ADD COLUMN run TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 3（§6.9、§7.4）：规则 alert 出口的提醒没有事项，记触发它的来源事件与规则（origin）；
	// 被日上限或静音压成“只留 Web 未读”的投递记原因（suppressed：daily_cap 或 muted）。
	Version: 3, Ledger: 3, Name: "ledger-v3-origin-suppressed",
	SQL: `ALTER TABLE delivery_delivery ADD COLUMN origin TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_delivery ADD COLUMN suppressed TEXT NOT NULL DEFAULT '';`,
}, {
	// Ledger structure version 22 (§6.9, §7.4, §13.6): originating conversation session id for wake-routed delegation results.
	Version: 4, Ledger: 22, Name: "ledger-v22-delivery-origin-session",
	SQL: `ALTER TABLE delivery_delivery ADD COLUMN origin_session TEXT NOT NULL DEFAULT '';`,
}}}

// DefaultBackoff 是失败退避：第 n 次失败后 Backoff[n-1] 再可领；第 len+1 次失败转 fallback_web。
var DefaultBackoff = []time.Duration{time.Minute, 3 * time.Minute, 7 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// Options 配置队列；零值字段取默认。
type Options struct {
	Backoff        []time.Duration // 默认 DefaultBackoff；可调小用于验收
	Lease          time.Duration   // 领取租约，默认 60 秒
	UnclaimedAfter time.Duration   // 无人领取多久转 fallback_web，默认 30 分钟
	Now            func() time.Time
	// Deliverable 非空时，入队前据它判断路由有没有消费方：为假时路由改为 web、直接落 Web 未读，
	// 不等无人领取（路由指向已停用或已删除的渠道连接，§2.3）。由装配方接到连接登记。
	Deliverable func(tx *store.Tx, route string) (bool, error)
}

// Queue 是投递队列；无状态，所有状态在账本里。
type Queue struct{ o Options }

// New 返回队列。
func New(o Options) *Queue {
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	}
	if o.Lease <= 0 {
		o.Lease = time.Minute
	}
	if o.UnclaimedAfter <= 0 {
		o.UnclaimedAfter = 30 * time.Minute
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	return &Queue{o}
}

// Result 区分一次回报的结果；Stale 表示版本已作废，调用方应回 409，ext 不应再发。
type Result int

const (
	Applied   Result = iota // 状态已推进
	Duplicate               // 幂等重复，返回首次结果，无变更
	Stale                   // 版本已作废或投递已 superseded
)

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request")
}
func conflict(why string) error {
	return domain.NewError(domain.CodeConflict, why, "re-read the delivery state")
}
func notFound(id string) error {
	return domain.NewError(domain.CodeNotFound, "delivery "+id+" not found", "check the delivery id")
}

const cols = "id, item, run, class, route, content, version, state, attempts, next_attempt_at, external_ref, suppressed, origin, origin_session, created_at"

func ns(t time.Time) int64 { return t.UnixNano() }

func query(tx *store.Tx, each func(*store.Rows) error, sql string, args ...any) error {
	r, err := tx.Query(sql, args...)
	if err != nil {
		return err
	}
	defer r.Close()
	for r.Next() {
		if err := each(r); err != nil {
			return err
		}
	}
	return r.Err()
}

func (q *Queue) list(tx *store.Tx, where string, args ...any) ([]domain.Delivery, error) {
	var out []domain.Delivery
	err := query(tx, func(r *store.Rows) error {
		var (
			d                          domain.Delivery
			class, content, st, origin string
			attempts, next, created    int64
		)
		if err := r.Scan(&d.ID, &d.Item, &d.Run, &class, &d.Route, &content, &d.Version, &st, &attempts, &next, &d.ExternalRef, &d.Suppressed, &origin, &d.OriginSession, &created); err != nil {
			return err
		}
		d.CreatedAt = time.Unix(0, created).UTC()
		if origin != "" {
			if err := json.Unmarshal([]byte(origin), &d.Origin); err != nil {
				return fmt.Errorf("delivery %s origin: %w", d.ID, err)
			}
		}
		d.Class, d.State, d.Attempts = domain.DeliveryClass(class), domain.DeliveryState(st), int(attempts)
		if d.Class == domain.DeliveryWake && d.Version == legacyWakeVersion {
			d.Version = 1
		}
		if err := json.Unmarshal([]byte(content), &d.Content); err != nil {
			return fmt.Errorf("delivery %s content: %w", d.ID, err)
		}
		if next > 0 && d.State == domain.DeliveryPending {
			t := time.Unix(0, next).UTC()
			d.NextAttemptAt = &t
		}
		out = append(out, d)
		return nil
	}, "SELECT "+cols+" FROM delivery_delivery "+where, args...)
	if err != nil {
		return nil, err
	}
	for i := range out {
		err := query(tx, func(r *store.Rows) error {
			var in domain.Injection
			var at int64
			if err := r.Scan(&in.Session, &at); err != nil {
				return err
			}
			in.At = time.Unix(0, at).UTC()
			out[i].Injections = append(out[i].Injections, in)
			return nil
		}, "SELECT session, at FROM delivery_injection WHERE delivery_id = ? ORDER BY at, session", out[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get 按 id 读取投递；不存在返回 not_found。
func (q *Queue) Get(tx *store.Tx, id string) (domain.Delivery, error) {
	ds, err := q.list(tx, "WHERE id = ?", id)
	if err != nil {
		return domain.Delivery{}, err
	}
	if len(ds) == 0 {
		return domain.Delivery{}, notFound(id)
	}
	return ds[0], nil
}

// Create 以 d.ID 为幂等键入队：已存在则原样返回首次结果（created=false），不覆盖。
// 新投递立即可领；State、Attempts 等运行态字段由队列设置。
func (q *Queue) Create(tx *store.Tx, d domain.Delivery) (domain.Delivery, bool, error) {
	switch {
	case d.ID == "" || d.Route == "":
		return d, false, invalid("delivery id and route are required")
	case d.Item == "" && (d.Origin == nil || d.Origin.SourceEvent == "" || d.Origin.Rule == ""):
		return d, false, invalid("a delivery without an item needs an origin (source_event and rule)")
	case d.Item != "" && d.Origin != nil:
		return d, false, invalid("origin is only for deliveries without an item")
	case d.Version < 1 || d.Version > MaxVersion:
		return d, false, invalid("delivery version must be between 1 and 2^53-1")
	case d.Content.Title == "":
		return d, false, invalid("delivery content title is required")
	}
	switch d.Class {
	case domain.DeliveryDecision, domain.DeliveryBrief, domain.DeliveryReminder, domain.DeliveryHealth, domain.DeliveryWake:
	default:
		return d, false, invalid("delivery class " + string(d.Class))
	}
	if old, err := q.Get(tx, d.ID); err == nil {
		return old, false, nil
	} else if e, ok := err.(*domain.Error); !ok || e.Code != domain.CodeNotFound {
		return d, false, err
	}
	content, err := json.Marshal(d.Content)
	if err != nil {
		return d, false, err
	}
	origin := ""
	if d.Origin != nil {
		b, err := json.Marshal(d.Origin)
		if err != nil {
			return d, false, err
		}
		origin = string(b)
	}
	if d.Route != RouteWeb && q.o.Deliverable != nil {
		ok, err := q.o.Deliverable(tx, d.Route)
		if err != nil {
			return d, false, err
		}
		if !ok {
			d.Route = RouteWeb
		}
	}
	now := ns(q.o.Now())
	state := domain.DeliveryPending
	if d.Route == RouteWeb {
		state = domain.DeliveryFallbackWeb
	}
	if _, err := tx.Exec(`INSERT INTO delivery_delivery
		(id, item, run, class, route, content, version, state, next_attempt_at, created_at, suppressed, origin, origin_session)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Item, d.Run, string(d.Class), d.Route, string(content), d.Version, string(state), now, now, d.Suppressed, origin, strings.TrimSpace(d.OriginSession)); err != nil {
		return d, false, err
	}
	got, err := q.Get(tx, d.ID)
	return got, true, err
}

// Claim 领取 route 上下一条可领投递并加租约：pending 且到了重试时间，或租约已到期未回报的 claimed。
// 同一租约内其他消费者领不到；没有可领返回 nil。注入路由不经领取，见 Injectable。
func (q *Queue) Claim(tx *store.Tx, route string) (*domain.Delivery, error) {
	if route == "" || route == RouteInject {
		return nil, invalid("route " + route + " cannot be claimed")
	}
	now := q.o.Now()
	var id string
	err := query(tx, func(r *store.Rows) error { return r.Scan(&id) }, `SELECT id FROM delivery_delivery
		WHERE route = ? AND ((state = 'pending' AND next_attempt_at <= ?) OR (state = 'claimed' AND lease_until <= ?))
		ORDER BY created_at, rowid LIMIT 1`, route, ns(now), ns(now))
	if err != nil || id == "" {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE delivery_delivery SET state = 'claimed', lease_until = ?, claims = claims + 1 WHERE id = ?`,
		ns(now.Add(q.o.Lease)), id); err != nil {
		return nil, err
	}
	d, err := q.Get(tx, id)
	return &d, err
}

// check 读取投递并判断回报是否针对当前版本；Stale 时不改任何东西。
func (q *Queue) check(tx *store.Tx, id string, version int64) (domain.Delivery, bool, error) {
	d, err := q.Get(tx, id)
	if err != nil {
		return d, false, err
	}
	return d, d.State == domain.DeliverySuperseded || d.Version != version, nil
}

func (q *Queue) setState(tx *store.Tx, d *domain.Delivery, to domain.DeliveryState, set string, args ...any) error {
	if !d.State.CanTransition(to) {
		return conflict(fmt.Sprintf("delivery %s cannot go %s → %s", d.ID, d.State, to))
	}
	args = append(args, string(to), d.ID)
	if _, err := tx.Exec("UPDATE delivery_delivery SET "+set+"state = ? WHERE id = ?", args...); err != nil {
		return err
	}
	d.State = to
	return nil
}

// Ack 是 ext 的送达回报（claimed → delivered，记 external_ref）。同版本同 ref 重复回报幂等；
// 版本已作废返回 Stale 且不改状态，ext 不应再发。
func (q *Queue) Ack(tx *store.Tx, id string, version int64, externalRef string) (domain.Delivery, Result, error) {
	d, stale, err := q.check(tx, id, version)
	if err != nil || stale {
		return d, Stale, err
	}
	if externalRef == "" {
		return d, Applied, invalid("external_ref is required")
	}
	switch d.State {
	case domain.DeliveryDelivered, domain.DeliveryAcknowledged:
		if d.ExternalRef == "" { // 本人先确认、ext 后回报：消息确已发出，补记 ref
			if _, err := tx.Exec("UPDATE delivery_delivery SET external_ref = ? WHERE id = ?", externalRef, id); err != nil {
				return d, Applied, err
			}
			d.ExternalRef = externalRef
			return d, Duplicate, nil
		}
		if d.ExternalRef != externalRef {
			return d, Applied, conflict("delivery already delivered with a different external_ref")
		}
		return d, Duplicate, nil
	}
	if err := q.setState(tx, &d, domain.DeliveryDelivered, "external_ref = ?, lease_until = 0, ", externalRef); err != nil {
		return d, Applied, err
	}
	return q.reload(tx, id)
}

func (q *Queue) reload(tx *store.Tx, id string) (domain.Delivery, Result, error) {
	d, err := q.Get(tx, id)
	return d, Applied, err
}

// Fail 是 ext 的失败回报：第 n 次失败按 Backoff[n-1] 退避后重新可领；超过退避表长度转 fallback_web。
// 版本已作废返回 Stale；已在退避中的重复回报返回 Duplicate。
func (q *Queue) Fail(tx *store.Tx, id string, version int64, reason string) (domain.Delivery, Result, error) {
	d, stale, err := q.check(tx, id, version)
	if err != nil || stale {
		return d, Stale, err
	}
	switch d.State {
	case domain.DeliveryPending, domain.DeliveryFallbackWeb:
		return d, Duplicate, nil
	case domain.DeliveryClaimed:
	default:
		return d, Applied, conflict(fmt.Sprintf("delivery %s is %s, cannot fail", id, d.State))
	}
	attempts := d.Attempts + 1
	if attempts > len(q.o.Backoff) {
		err = q.setState(tx, &d, domain.DeliveryFallbackWeb, "attempts = ?, last_error = ?, lease_until = 0, next_attempt_at = 0, ", attempts, reason)
	} else {
		next := ns(q.o.Now().Add(q.o.Backoff[attempts-1]))
		err = q.setState(tx, &d, domain.DeliveryPending, "attempts = ?, last_error = ?, lease_until = 0, next_attempt_at = ?, ", attempts, reason, next)
	}
	if err != nil {
		return d, Applied, err
	}
	return q.reload(tx, id)
}

// Confirm 是本人确认的唯一入口（Web 点击、聊天代答、Web 或渠道回答）：未送达与退回 Web 的投递都直接转 acknowledged，
// 已读时间保留（没有则记现在）。重复确认幂等；版本已作废返回 Stale。
func (q *Queue) Confirm(tx *store.Tx, id string, version int64) (domain.Delivery, Result, error) {
	d, stale, err := q.check(tx, id, version)
	if err != nil || stale {
		return d, Stale, err
	}
	if d.State == domain.DeliveryAcknowledged {
		return d, Duplicate, nil
	}
	if _, err := tx.Exec("UPDATE delivery_delivery SET state = 'acknowledged', lease_until = 0, read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END WHERE id = ?",
		ns(q.o.Now()), id); err != nil {
		return d, Applied, err
	}
	return q.reload(tx, id)
}

// Unconfirm 撤销一次标已读（§6.9）：已确认的投递回到 Web 未读（fallback_web、清掉已读时间），返回是否改了。
// 不是 acknowledged 的不动；撤销不重新推送，只回到今天页的提醒里。
func (q *Queue) Unconfirm(tx *store.Tx, id string) (bool, error) {
	n, err := tx.Exec(`UPDATE delivery_delivery SET state = 'fallback_web', read_at = 0, lease_until = 0, next_attempt_at = 0
		WHERE id = ? AND state = 'acknowledged'`, id)
	return n > 0, err
}

// ConfirmAnswered 确认事项上被本人回答的那份决策投递：未终结的决策投递中版本最高的那一版（回答针对的是当时最新的版本），
// 两层都推时同一版有两条（推给本人与推给 Agent），一并确认。
// 回答之后的作废只针对更低版本，所以要在 Supersede 之前调用；没有可确认的投递是正常情况，返回 false。
func (q *Queue) ConfirmAnswered(tx *store.Tx, item string) (bool, error) {
	const open = `item = ? AND class = 'decision' AND state IN ('pending', 'claimed', 'delivered', 'fallback_web')`
	var ver int64
	if err := query(tx, func(r *store.Rows) error { return r.Scan(&ver) },
		`SELECT COALESCE(MAX(version), 0) FROM delivery_delivery WHERE `+open, item); err != nil || ver == 0 {
		return false, err
	}
	var ids []string
	if err := query(tx, func(r *store.Rows) error {
		var id string
		if err := r.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
		return nil
	}, `SELECT id FROM delivery_delivery WHERE `+open+` AND version = ? ORDER BY rowid`, item, ver); err != nil {
		return false, err
	}
	for _, id := range ids {
		if _, _, err := q.Confirm(tx, id, ver); err != nil {
			return false, err
		}
	}
	return len(ids) > 0, nil
}

// ResultPrefix 是委派结果通知的投递 id 前缀（§13.6）：一次回执一条，事项之后的变化不作废它（结果已经发生）。
const ResultPrefix = "delegation:"

// MentionPrefix 是讨论里 @ 主会话的唤醒投递 id 前缀（§6.3）：一次 @ 一条，同样不随事项之后的变化作废。
const MentionPrefix = "mention:"

// Supersede 作废该事项中版本小于 below 的未终结投递（含退回 Web 未读的：已变化的事项不再展示旧提醒；事项变化的命令在同一事务调用）。
// 委派结果通知（ResultPrefix）与 @ 的唤醒（MentionPrefix）不作废。
// Wake deliveries (class wake) are never superseded either: they end with the gateway plugin's report or by moving to
// Web unread, and the wake run itself ends when its item leaves open or it times out (§13.6).
func (q *Queue) Supersede(tx *store.Tx, item string, below int64) (int64, error) {
	return tx.Exec(`UPDATE delivery_delivery SET state = 'superseded', lease_until = 0
		WHERE item = ? AND version < ? AND state IN ('pending', 'claimed', 'delivered', 'fallback_web') AND class != 'wake' AND id NOT LIKE ? AND id NOT LIKE ?`,
		item, below, ResultPrefix+"%", MentionPrefix+"%")
}

// Sweep 把可领已超过 UnclaimedAfter 仍无人领取的投递转 fallback_web，返回条数：
// pending 的可领时间（新建为创建时间，失败后为退避到期时间）已过期太久，
// 以及领取后租约过期仍不回报的 claimed（消费者崩溃）。
// 注入路由上已经带进过对话的不算无人领取：同样过了时限就收尾为 delivered（不再带给新会话，也不进 Web 未读），不计入返回值。
func (q *Queue) Sweep(tx *store.Tx) (int64, error) {
	if _, err := tx.Exec(`UPDATE delivery_delivery SET state = 'delivered', next_attempt_at = 0
		WHERE route = ? AND state = 'pending' AND next_attempt_at <= ?
		AND EXISTS (SELECT 1 FROM delivery_injection WHERE delivery_id = delivery_delivery.id)`,
		RouteInject, ns(q.o.Now().Add(-q.o.UnclaimedAfter))); err != nil {
		return 0, err
	}
	return tx.Exec(`UPDATE delivery_delivery SET state = 'fallback_web', next_attempt_at = 0, lease_until = 0
		WHERE (state = 'pending' AND next_attempt_at <= ?) OR (state = 'claimed' AND lease_until <= ? AND created_at <= ?)`,
		ns(q.o.Now().Add(-q.o.UnclaimedAfter)), ns(q.o.Now()), ns(q.o.Now().Add(-q.o.UnclaimedAfter)))
}

// Inject 记录注入到某会话，只写 injections、不改状态；同一会话重复注入幂等。已作废或已确认的投递不可再注入。
func (q *Queue) Inject(tx *store.Tx, id, session string) (domain.Delivery, error) {
	if session == "" {
		return domain.Delivery{}, invalid("session is required")
	}
	d, err := q.Get(tx, id)
	if err != nil {
		return d, err
	}
	if d.State == domain.DeliverySuperseded || d.State == domain.DeliveryAcknowledged {
		return d, conflict(fmt.Sprintf("delivery %s is %s, cannot inject", id, d.State))
	}
	if _, err := tx.Exec("INSERT OR IGNORE INTO delivery_injection (delivery_id, session, at) VALUES (?, ?, ?)",
		id, session, ns(q.o.Now())); err != nil {
		return d, err
	}
	return q.Get(tx, id)
}

// Injectable 返回注入路由上尚未确认或作废的投递，供 apa context 带上。"下次对话时带上"不因一直没有对话而丢：
// 无人领取转了 Web 未读（Sweep）但还没注入过任何会话、本人也没在 Web 读过的，下一次对话照样带上一次。
func (q *Queue) Injectable(tx *store.Tx) ([]domain.Delivery, error) {
	return q.list(tx, `WHERE route = ? AND (state IN ('pending', 'claimed')
		OR state = 'fallback_web' AND read_at = 0 AND NOT EXISTS (SELECT 1 FROM delivery_injection WHERE delivery_id = delivery_delivery.id))
		ORDER BY created_at, rowid`, RouteInject)
}

// Unread 返回 Web 未读：退回 Web 且本人还没确认的投递，按创建顺序。
func (q *Queue) Unread(tx *store.Tx) ([]domain.Delivery, error) {
	return q.list(tx, "WHERE state = 'fallback_web' AND read_at = 0 ORDER BY created_at, rowid")
}

// Created 返回 id 以 prefix 开头、创建于 [from, to) 且没作废的投递，按创建顺序；只读。
func (q *Queue) Created(tx *store.Tx, prefix string, from, to time.Time) ([]domain.Delivery, error) {
	return q.list(tx, "WHERE substr(id, 1, ?) = ? AND created_at >= ? AND created_at < ? AND state != 'superseded' ORDER BY created_at, rowid",
		len(prefix), prefix, ns(from), ns(to))
}

// Backlog 返回还没送出的投递（pending 与 claimed），按创建顺序；健康视图只读。
// 注入路由在等下一次对话，不是积压。
func (q *Queue) Backlog(tx *store.Tx) ([]domain.Delivery, error) {
	return q.list(tx, "WHERE state IN ('pending','claimed') AND route != ? ORDER BY created_at, rowid", RouteInject)
}

// Withdraw 撤回一条还没送出的投递：没被领取的（pending），或退回 Web 而本人还没读的；已领取、已送达的不动。
func (q *Queue) Withdraw(tx *store.Tx, id string) (int64, error) {
	return tx.Exec(`UPDATE delivery_delivery SET state = 'superseded', lease_until = 0
		WHERE id = ? AND (state = 'pending' OR state = 'fallback_web' AND read_at = 0)`, id)
}

// SupersedeID 作废一条还没被领取的投递（pending，含退避等待中的），返回条数；已领取、已送达或已终结的不动。
// 不属于单个事项的合并投递在成员变化时由触达调用。
func (q *Queue) SupersedeID(tx *store.Tx, id string) (int64, error) {
	return tx.Exec(`UPDATE delivery_delivery SET state = 'superseded', lease_until = 0 WHERE id = ? AND state = 'pending'`, id)
}

// StateOf 读一条投递的状态；没有这条时 ok 为假。只读，供讨论流标出 @ 的去向。
func StateOf(tx *store.Tx, id string) (state string, ok bool, err error) {
	r, err := tx.Query(`SELECT state FROM delivery_delivery WHERE id = ?`, id)
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	if r.Next() {
		err = r.Scan(&state)
		return state, err == nil, err
	}
	return "", false, r.Err()
}
