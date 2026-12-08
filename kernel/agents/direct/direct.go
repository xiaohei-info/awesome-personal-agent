// Package direct 是专属 agent 的判断型（设计 §8.1、§8.3–§8.6）：按能力包的判断模板组织一道是非题，
// 经外呼调用器交给分类端点（判断端点），按不确定带定案（judge.go：Judge、JudgeBatch、Prefetch）。
// 内核只有这一个模型端点，不内置生成型调用：摘要、卡片文案按确定性规则组装，材料由宿主的后台运行写（§8.1）。
// 同一输入指纹复用结果；Event 统计进资料段、不进指纹；分类端点的整批故障进健康视图。
//
// 本包不给模型工具或上下文，不起子进程（任务型归 kernel/agents/task），不直写其他模块的数据：
// 只写自己的复用表与健康行，以及判断记录（kernel/judgment/record）。结论由调用方经命令模型写回账本。
package direct

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	kusage "github.com/xiaohei-info/awesome-personal-agent/kernel/usage"
)

// ErrBadTemplate 表示提示词模板不存在，或不是本包能执行的判断型。
var ErrBadTemplate = errors.New("direct: bad prompt template")

// Module 是本模块在存储层登记的迁移：输入指纹到结果的复用表，以及端点可用性的单行健康记录。
// direct_health 是已取消的生成端点的健康行（结构只增不改，§16.5）：不再读写。
var Module = store.Module{Name: "direct", Migrations: []store.Migration{{
	Version: 1, Name: "create-result-and-health",
	SQL: `CREATE TABLE direct_result (
	fingerprint TEXT PRIMARY KEY,
	result TEXT NOT NULL,
	created_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE direct_health (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	since INTEGER NOT NULL,
	last_error TEXT NOT NULL
);`,
}, {
	Version: 2, Ledger: 3, Name: "ledger-v3-judge-health",
	// 判断端点（分类端点）的可用性（§8.8、§15.2）。
	SQL: `CREATE TABLE direct_judge_health (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	since INTEGER NOT NULL,
	last_error TEXT NOT NULL
);`,
}}}

// PackSource 取已加载的能力包（packs.Loader 满足它）。
type PackSource interface {
	Get(name string) (*packs.Pack, bool)
}

// Options 配置 Service。Now、StatsWindow 为零值时取默认。
type Options struct {
	Store       *store.Store
	Packs       PackSource
	Classifier  Classifier // 分类端点客户端（model.Client 满足它）
	Now         func() time.Time
	StatsWindow time.Duration // Event 统计窗口，默认 90 天（§8.4）
}

// Service 是判断型调用入口，可并发使用。
type Service struct {
	o Options
	// warm 是 Prefetch 问到、还没被某次判断认领的分类端点结果（指纹 → 结果）。认领的那次判断把它记成真实调用，
	// 之后同一指纹才是复用（§8.5、§8.6）。只在内存里：重启后丢失，退化为按复用记，不影响判断结果。
	warmMu sync.Mutex
	warm   map[string][]*classAns
}

// New 返回 Service。Store、Packs、Classifier 必须给出。
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Packs == nil || o.Classifier == nil {
		return nil, errors.New("direct: Store, Packs and Classifier are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.StatsWindow <= 0 {
		o.StatsWindow = 90 * 24 * time.Hour
	}
	return &Service{o: o}, nil
}

// countUsage 记一次模型请求的用量（kernel/usage）。统计写失败只记日志，不影响本次调用。
func (s *Service) countUsage(ctx context.Context, key kusage.Key, requests, reported int, u model.Usage) {
	r := kusage.Record{Key: key, Counts: kusage.Counts{Requests: int64(requests), Reported: int64(reported),
		InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens + u.ThoughtsTokens), CacheReadTokens: int64(u.CacheReadTokens),
		CacheWriteTokens: int64(u.CacheWriteTokens)}}
	if err := s.o.Store.Update(context.WithoutCancel(ctx), func(tx *store.Tx) error { return kusage.Add(tx, s.o.Now(), r) }); err != nil {
		slog.Error("record model usage", "err", err)
	}
}

// render 把模板正文里的占位符换成这道题的对象。
func render(body, subject, project string) string {
	pairs := []string{}
	for k, v := range map[string]string{"item_id": subject, "project_id": project, "materials_path": domain.T("(下方资料段)", "(material section below)")} {
		pairs = append(pairs, "{"+k+"}", v, "{ "+k+" }", v)
	}
	return strings.NewReplacer(pairs...).Replace(body)
}

// ---- 复用、健康 ----

// ExpireResults deletes the reusable results written before cut and returns how many; a later call with the same
// input asks the model again.
func ExpireResults(tx *store.Tx, cut time.Time) (int64, error) {
	return tx.Exec(`DELETE FROM direct_result WHERE created_at < ?`, cut.UnixNano())
}

func cachedResult(tx *store.Tx, fp string) (json.RawMessage, error) {
	r, err := tx.Query(`SELECT result FROM direct_result WHERE fingerprint = ?`, fp)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if !r.Next() {
		return nil, r.Err()
	}
	var s string
	if err := r.Scan(&s); err != nil {
		return nil, err
	}
	return json.RawMessage(s), nil
}

// Health 是判断端点的可用性：Unavailable 为真表示最近一次调用整批失败（含 401/403、协议错误、self_reported），且之后没有成功。
type Health struct {
	Unavailable bool
	Since       time.Time
	LastError   string
}

// JudgeHealthIn 在调用方事务内读判断端点（分类端点）的可用性（健康视图在自己的只读事务里汇总）。
func JudgeHealthIn(tx *store.Tx) (h Health, err error) {
	r, err := tx.Query(`SELECT since, last_error FROM direct_judge_health WHERE id = 1`)
	if err != nil {
		return h, err
	}
	defer r.Close()
	if !r.Next() {
		return h, r.Err()
	}
	var since int64
	if err := r.Scan(&since, &h.LastError); err != nil {
		return h, err
	}
	h.Unavailable, h.Since = true, time.Unix(0, since)
	return h, nil
}

// setJudgeHealth 记下判断端点不可用（errMsg 非空，保留最早的 since）或清除。
func (s *Service) setJudgeHealth(ctx context.Context, errMsg string) error {
	return s.o.Store.Update(ctx, func(tx *store.Tx) error {
		if errMsg == "" {
			_, err := tx.Exec(`DELETE FROM direct_judge_health WHERE id = 1`)
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO direct_judge_health (id, since, last_error) VALUES (1, ?, ?)`,
			s.o.Now().UnixNano(), errMsg); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE direct_judge_health SET last_error = ? WHERE id = 1`, errMsg)
		return err
	})
}

// ProbeObject 是测试连接留痕的对象。
const ProbeObject = "models:judge"

// RecordProbe 记下本人测试连接或自检对已保存的判断端点的探测通过：清除端点的故障标记，
// 并追加一条 run.finished（category judge、probe 为真、state succeeded）。健康视图据此清除此前的失败（§15.2）。
// 调用方只在确有要清除的故障时调用，免得每次查看都写一条。
func RecordProbe(tx *store.Tx, actor domain.Actor, at time.Time) error {
	if _, err := tx.Exec(`DELETE FROM direct_judge_health WHERE id = 1`); err != nil {
		return err
	}
	p, _ := json.Marshal(map[string]any{"category": domain.RunJudge, "state": domain.RunSucceeded, "probe": true})
	_, err := eventlog.Append(tx, domain.Event{Type: domain.EvRunFinished, Object: ProbeObject, Actor: actor,
		Reason: "judge endpoint probe succeeded", Payload: p, At: at})
	return err
}
