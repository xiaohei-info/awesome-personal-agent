package runner

import (
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ---- 来源处理线的队列状态（§9.3） ----
// judge 判"处理"或规则直通的事件进待处理；取批与运行入队在同一事务里转处理中；运行成功转已处理，失败放回待处理并计次。
// 队列只存在事件表的四列里，不另建批次表；这一批的记录是运行记录本身。不记事件，调用方自己负责留痕。

// 队列状态与等级（domain.SourceEvent.Queue、QueueLevel）。
const (
	QueueQueued  = "queued"
	QueueRunning = "running"
	QueueDone    = "done"

	LevelUrgent = "urgent"
	LevelNormal = "normal"
	// LevelDaily is the daily queue of daily-review sources (§9.3): its events are taken only by the daily review run,
	// never by the source batches.
	LevelDaily = "daily"
)

// The queue reads below repeat the predicate of the partial index sources_runner_event_queue (a non-empty queue_state):
// with the state bound as a parameter SQLite cannot prove the predicate itself and would scan the whole event table.
const (
	queuedSQL = `SELECT
		COALESCE(SUM(CASE WHEN queue_level = ? THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queue_level <> ? THEN 1 ELSE 0 END), 0),
		COALESCE(MIN(CASE WHEN COALESCE(ingested_at, 0) > 0 THEN ingested_at ELSE occurred_at END), 0)
		FROM sources_runner_event WHERE queue_state = ? AND queue_state <> '' AND queue_level <> ?`
	claimWhere = `WHERE id IN (SELECT id FROM sources_runner_event WHERE queue_state = ? AND queue_state <> '' AND queue_level <> ?
		ORDER BY CASE WHEN queue_level = ? THEN 0 ELSE 1 END, seq LIMIT ?)`
	dailyDueSQL = `SELECT COUNT(*) FROM sources_runner_event WHERE queue_state = ? AND queue_state <> '' AND queue_level = ?
		AND COALESCE(NULLIF(ingested_at, 0), occurred_at) < ?`
	claimAllDailySQL = `UPDATE sources_runner_event SET queue_state = ?, queue_run = ?
		WHERE queue_state = ? AND queue_state <> '' AND queue_level = ?
		AND COALESCE(NULLIF(ingested_at, 0), occurred_at) < ?`
	dailyQueueCountSQL = `SELECT COUNT(*) FROM sources_runner_event
		WHERE queue_state = ? AND queue_state <> '' AND queue_level = ? AND disposition = ?`
	dailyQueuePageWhere = `WHERE queue_state = ? AND queue_state <> '' AND queue_level = ? AND disposition = ? AND seq > ?`
)

// Enqueue 把一条 pending、不在队列里的事件放进待处理。
func Enqueue(tx *store.Tx, id, level string) error {
	if level != LevelUrgent && level != LevelNormal && level != LevelDaily {
		return domain.NewError(domain.CodeInvalidRequest, "queue level "+level+" is unknown", "use urgent, normal or daily")
	}
	n, err := tx.Exec(`UPDATE sources_runner_event SET queue_state = ?, queue_level = ?, queue_run = '', queue_tries = 0
		WHERE id = ? AND disposition = ? AND queue_state = ''`, QueueQueued, level, id, string(domain.DispositionPending))
	if err == nil && n == 0 {
		return domain.NewError(domain.CodeConflict, "source event "+id+" is not pending outside the queue", "re-read the source event")
	}
	return err
}

// QueueStat 是待处理的条数（按等级）与最早一条待处理事件的入账时刻（攒批的等待从入账算起，包含急件关闭立即开关时的场景）。
type QueueStat struct {
	Urgent, Normal int
	Oldest         time.Time
}

// Queued 读待处理的统计（不含每日回看队列）。
func Queued(tx *store.Tx) (QueueStat, error) {
	var st QueueStat
	var u, n, oldest int64
	r, err := tx.Query(queuedSQL, LevelUrgent, LevelUrgent, QueueQueued, LevelDaily)
	if err != nil {
		return st, err
	}
	defer r.Close()
	if r.Next() {
		if err := r.Scan(&u, &n, &oldest); err != nil {
			return st, err
		}
	}
	st.Urgent, st.Normal = int(u), int(n)
	if oldest > 0 {
		st.Oldest = time.Unix(0, oldest)
	}
	return st, r.Err()
}

// Claim 在调用方事务内取至多 limit 条待处理事件转处理中并记下运行 id：立即的在前，同等级按落盘顺序。
// 调用方在同一事务里把运行入队，事务串行化保证同一事件只被一批取到。
func Claim(tx *store.Tx, run string, limit int) ([]domain.SourceEvent, error) {
	evs, err := queryEvents(tx, claimWhere, QueueQueued, LevelDaily, LevelUrgent, limit)
	if err != nil {
		return nil, err
	}
	return claim(tx, run, evs)
}

// DailyDue counts the events of the daily queue recorded before cut: the ones today's daily review takes (§9.3).
func DailyDue(tx *store.Tx, cut time.Time) (int, error) {
	var n int64
	r, err := tx.Query(dailyDueSQL, QueueQueued, LevelDaily, cut.UnixNano())
	if err != nil {
		return 0, err
	}
	defer r.Close()
	if r.Next() {
		if err := r.Scan(&n); err != nil {
			return 0, err
		}
	}
	return int(n), r.Err()
}

// ClaimAllDaily claims every event of the daily queue recorded before cut under run in the caller's transaction, with no
// batch-size cap (§9.3). Returns how many events were claimed.
func ClaimAllDaily(tx *store.Tx, run string, cut time.Time) (int, error) {
	n, err := tx.Exec(claimAllDailySQL, QueueRunning, run, QueueQueued, LevelDaily, cut.UnixNano())
	return int(n), err
}

// DailyQueuePage returns one page of pending daily-review events in the given queue state (QueueRunning or QueueQueued),
// ordered by seq after cursor `after`, along with the next cursor (0 if no more pages) and the total remaining count.
// When sources is non-empty, only events from those sources are returned.
func DailyQueuePage(tx *store.Tx, state string, sources []string, after int64, limit int) (events []domain.SourceEvent, next int64, remaining int, err error) {
	if limit <= 0 {
		limit = 20
	}
	countSQL := dailyQueueCountSQL
	countArgs := []any{state, LevelDaily, string(domain.DispositionPending)}
	where := dailyQueuePageWhere
	pageArgs := []any{state, LevelDaily, string(domain.DispositionPending), after}
	if len(sources) > 0 {
		in := ` AND source_id IN (?` + strings.Repeat(`,?`, len(sources)-1) + `)`
		countSQL += in
		where += in
		for _, id := range sources {
			countArgs = append(countArgs, id)
			pageArgs = append(pageArgs, id)
		}
	}
	var total int64
	r, err := tx.Query(countSQL, countArgs...)
	if err != nil {
		return nil, 0, 0, err
	}
	if r.Next() {
		if err := r.Scan(&total); err != nil {
			r.Close()
			return nil, 0, 0, err
		}
	}
	if err := r.Close(); err != nil {
		return nil, 0, 0, err
	}
	as, err := querySeq(tx, where+` ORDER BY seq LIMIT ?`, append(pageArgs, limit+1)...)
	if err != nil {
		return nil, 0, 0, err
	}
	if len(as) > limit {
		next, as = as[limit-1].Seq, as[:limit]
	}
	events = make([]domain.SourceEvent, len(as))
	for i, a := range as {
		events[i] = a.SourceEvent
	}
	return events, next, int(total), nil
}

func claim(tx *store.Tx, run string, evs []domain.SourceEvent) ([]domain.SourceEvent, error) {
	for i := range evs {
		if _, err := tx.Exec(`UPDATE sources_runner_event SET queue_state = ?, queue_run = ? WHERE id = ? AND queue_state = ?`,
			QueueRunning, run, evs[i].ID, QueueQueued); err != nil {
			return nil, err
		}
		evs[i].Queue = QueueRunning
	}
	return evs, nil
}

// Thread 按落盘顺序返回与 ev 同属一段会话、发生在 since 之后、还没落成事项的其他事件：排队中的（pending）与只口头提醒过的（reminded）（§9.3）。
// 同一段会话 = 同一来源、都没有关联键、subject 与 sender 都相同：按会话聚合的来源把会话名写在 subject，且不带关联键（§9.1）；
// 带关联键的事件已由 §9.4 按来源对象接回，这里不再成组。ev 自己有关联键或没有 subject 时没有会话。
func Thread(tx *store.Tx, ev domain.SourceEvent, since time.Time) ([]domain.SourceEvent, error) {
	if len(ev.CorrelationKeys) > 0 || ev.Subject == "" {
		return nil, nil
	}
	return queryEvents(tx, `WHERE source_id = ? AND id <> ? AND subject = ? AND sender = ? AND correlation_keys IN ('', '[]')
		AND occurred_at >= ? AND item = '' AND (disposition = ? OR (disposition = ? AND queue_state IN (?, ?)))`,
		ev.SourceID, ev.ID, ev.Subject, ev.Sender, since.UnixNano(),
		string(domain.DispositionReminded), string(domain.DispositionPending), QueueQueued, QueueRunning)
}

// KindChat is the conventional source type of instant-messaging sources (§9.1): their `subject` names the chat.
const KindChat = "chat"

// SessionItems returns the items that other events of ev's conversation landed on, most recently recorded first (§9.3).
// kind is the source type of ev's source. For a chat source the conversation is the chat named by `subject`: every
// event of the same source and subject, whatever its sender and whether or not it carries correlation keys (a source
// that emits one event per message keys each message, and different people answer in one group). For other sources it
// is the aggregated conversation of Thread: same source, subject and sender, no correlation keys.
// Only events that currently hold their item count, as in Held: the proposal's sources and live attachments. An event
// handed back or released after an attach falls back to pending and keeps the old item id, so it counts again only once
// it becomes a proposal or an attachment anew. The caller reads the items and filters by phase.
func SessionItems(tx *store.Tx, ev domain.SourceEvent, kind string) ([]string, error) {
	if ev.Subject == "" || (kind != KindChat && len(ev.CorrelationKeys) > 0) {
		return nil, nil
	}
	scope, args := `source_id = ? AND id <> ? AND subject = ?`, []any{ev.SourceID, ev.ID, ev.Subject}
	if kind != KindChat {
		scope += ` AND sender = ? AND correlation_keys IN ('', '[]')`
		args = append(args, ev.Sender)
	}
	rows, err := tx.Query(`SELECT item FROM sources_runner_event WHERE `+scope+`
		AND item <> '' AND disposition IN (?, ?)
		GROUP BY item ORDER BY MAX(seq) DESC`,
		append(args, string(domain.DispositionProposed), string(domain.DispositionAttached))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ClaimQueued 把一条待处理事件并进运行 run（同一会话合并处置，§9.3）；已不在待处理时返回 false。
func ClaimQueued(tx *store.Tx, run, id string) (bool, error) {
	n, err := tx.Exec(`UPDATE sources_runner_event SET queue_state = ?, queue_run = ? WHERE id = ? AND queue_state = ?`, QueueRunning, run, id, QueueQueued)
	return n > 0, err
}

// RunningRuns 返回当前有"处理中"事件的去重运行 id 列表（内核启动恢复时用于检查无存活进程的孤儿批）。
func RunningRuns(tx *store.Tx) ([]string, error) {
	r, err := tx.Query(`SELECT DISTINCT queue_run FROM sources_runner_event WHERE queue_state = ? AND queue_run <> '' ORDER BY queue_run`, QueueRunning)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var runs []string
	for r.Next() {
		var id string
		if err := r.Scan(&id); err != nil {
			return nil, err
		}
		runs = append(runs, id)
	}
	return runs, r.Err()
}

// InRun 按落盘顺序返回某次运行取走的事件（处理中或已处理）。
func InRun(tx *store.Tx, run string) ([]domain.SourceEvent, error) {
	return queryEvents(tx, `WHERE queue_run = ? AND queue_state IN (?, ?)`, run, QueueRunning, QueueDone)
}

// Finished 是一次运行收尾的结果：Requeued 放回待处理，Dropped 到了重试上限、转入积压（unjudged，原因 process_failed）。
type Finished struct {
	Done, Requeued, Dropped []string
}

// Finish 在调用方事务内收尾运行 run 取走的事件：无论运行退出是否成功，只有已经有了去向（不再是 pending）的
// 事件才算已处理（运行中途的处置命令可能已把它标为 done，同样计入 Done）；仍为 pending 的未处理事件一律计次放回待处理，
// 计次超过 maxTries 的离开队列、转入积压；maxTries < 0 时（每日对话回看）永不转入积压，一律放回待处理供下次续读。
func Finish(tx *store.Tx, run string, _ bool, maxTries int) (Finished, error) {
	var f Finished
	r, err := tx.Query(`SELECT id, disposition, queue_tries FROM sources_runner_event WHERE queue_run = ? AND queue_state IN (?, ?) ORDER BY seq`, run, QueueRunning, QueueDone)
	if err != nil {
		return f, err
	}
	type row struct {
		id, disp string
		tries    int64
	}
	var rows []row
	for r.Next() {
		var x row
		if err := r.Scan(&x.id, &x.disp, &x.tries); err != nil {
			r.Close()
			return f, err
		}
		rows = append(rows, x)
	}
	if err := r.Close(); err != nil {
		return f, err
	}
	for _, x := range rows {
		var q string
		var args []any
		switch {
		case x.disp != string(domain.DispositionPending):
			q, args = `UPDATE sources_runner_event SET queue_state = ? WHERE id = ?`, []any{QueueDone, x.id}
			f.Done = append(f.Done, x.id)
		case maxTries < 0 || int(x.tries)+1 <= maxTries:
			q, args = `UPDATE sources_runner_event SET queue_state = ?, queue_run = '', queue_tries = queue_tries + 1 WHERE id = ?`, []any{QueueQueued, x.id}
			f.Requeued = append(f.Requeued, x.id)
		default:
			q = `UPDATE sources_runner_event SET queue_state = '', queue_run = '', queue_tries = queue_tries + 1,
				disposition = ?, unjudged_reason = ? WHERE id = ?`
			args = []any{string(domain.DispositionUnjudged), domain.UnjudgedProcessFailed, x.id}
			f.Dropped = append(f.Dropped, x.id)
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return f, err
		}
	}
	return f, nil
}

// Running 报告事件是否正被一次批处理运行处理（处理中）：事件去向命令接受这种 pending 事件（§9.3）。
func Running(ev domain.SourceEvent) bool {
	return ev.Disposition == domain.DispositionPending && ev.Queue == QueueRunning
}
