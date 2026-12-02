package doctor

import (
	"context"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/connections"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delivery"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/secrets"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ExtKey 是一把未吊销的 ext 密钥（不含密钥本身和哈希）。
type ExtKey struct {
	ID    string
	Scope string
	Label string
}

// Facts 是自检在一个只读事务里读到的账本事实。检查本身不再碰账本，探测（外呼）因此不占着账本事务。
type Facts struct {
	Policy       policy.Policy
	Sources      []domain.Source
	Inbox        *domain.Project    // 内置 Inbox 项目（用于外部端点下检查对话捕获外发范围，§14.14）
	Declarations []executors.Record // 生效的声明
	ExtKeys      []ExtKey
	// AgentKeys 是每个 Agent（声明键，policy.AgentKey）名下没吊销、不在轮换到期中的 worker / delegate / observer 钥匙数。
	AgentKeys map[string]int
	Seen      map[string]time.Time // 见 Seen：subject → 最近一次见到
	Backlog   map[string]int       // 投递路由 → 还没送出的投递数
	// 连接与凭据（ReadConnections 填写；没读过时不出这两项检查）。
	ConnectionsRead bool
	Connections     []connections.Connection
	Secrets         secrets.Stats
	Key             KeyFact
	// 权限模型切换（§16.5）：账本里有没有 authz.switched，以及最新策略文档里还带着的旧段。
	AuthzSwitched bool
	LegacyPolicy  []string
	ActiveGrants  int // 还没撤销的授权单：切换会把它们全部撤掉
}

// ReadFacts 读取自检需要的账本事实；账本结构必须是当前二进制的结构（旧结构用 LegacySources）。
func ReadFacts(ctx context.Context, st *store.Store) (f Facts, err error) {
	err = st.View(ctx, func(tx *store.Tx) error {
		if _, f.Policy, err = policy.Current(tx); err != nil {
			return err
		}
		if f.Sources, err = registry.List(tx); err != nil {
			return err
		}
		if cols, err := columns(tx, "projects"); err != nil {
			return err
		} else if cols["system_role"] {
			if p, err := projects.Inbox(tx); err == nil {
				f.Inbox = &p
			}
		}
		// 只查生效的声明：本人停用的不再拉起，诊断也不再对它报错（§14.12）。
		if f.Declarations, err = executors.Records(tx, executors.StateActive); err != nil {
			return err
		}
		creds, err := auth.New(nil).List(tx)
		if err != nil {
			return err
		}
		f.AgentKeys = map[string]int{}
		for _, c := range creds {
			if c.Kind == auth.Ext && c.RevokedAt.IsZero() {
				f.ExtKeys = append(f.ExtKeys, ExtKey{ID: c.ID, Scope: c.Scope, Label: c.Label})
			}
			if (c.Kind == auth.Worker || c.Kind == auth.Delegate || c.Kind == auth.Observer) && c.RevokedAt.IsZero() && c.ExpiresAt.IsZero() {
				agent := c.AgentID // 与 command.Caller.Agent 同口径：绑定的另一份声明，否则所属程序
				if agent == "" {
					agent = c.Harness
				}
				if agent != "" {
					f.AgentKeys[policy.AgentKey(agent)]++
				}
			}
		}
		if f.AuthzSwitched, err = policy.Switched(tx); err != nil {
			return err
		}
		if f.LegacyPolicy, err = policy.LegacyKeys(tx); err != nil {
			return err
		}
		gs, err := policy.ListGrants(tx)
		if err != nil {
			return err
		}
		for _, g := range gs {
			if g.RevokedAt.IsZero() {
				f.ActiveGrants++
			}
		}
		if f.Seen, err = readSeen(tx); err != nil {
			return err
		}
		backlog, err := delivery.New(delivery.Options{}).Backlog(tx)
		if err != nil {
			return err
		}
		f.Backlog = map[string]int{}
		for _, d := range backlog {
			f.Backlog[d.Route]++
		}
		return nil
	})
	return f, err
}

// LegacySources 读来源登记，兼容还没迁到账本结构 3 的账本（没有外发范围列）：这时按迁移规则，
// 本机范围为 full、外部范围未选择（设计 §16.5 "已有来源"）。升级预检用它在不迁移的情况下报告将来会是什么样。
func LegacySources(ctx context.Context, st *store.Store) (out []domain.Source, err error) {
	err = st.View(ctx, func(tx *store.Tx) error {
		cols, err := columns(tx, "sources_registry_source")
		if err != nil {
			return err
		}
		if cols["name"] && cols["content_retention_days"] {
			out, err = registry.List(tx)
			return err
		}
		// 当前结构之前的账本（结构 4/5/7 只缺保留天数列）：外发范围列可能有也可能没有；名字列没有时为空（启动时补上）。
		name := `''`
		if cols["name"] {
			name = `name`
		}
		outbound := `'full', ''`
		if cols["outbound_external"] {
			outbound = `outbound_local, outbound_external`
		}
		r, err := tx.Query(`SELECT id, ` + name + `, type, source_type, command, enabled, stats, ` + outbound + ` FROM sources_registry_source ORDER BY id`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var s domain.Source
			var typ, stats, ext string
			var enabled int64
			if err := r.Scan(&s.ID, &s.Name, &typ, &s.SourceKind, &s.Command, &enabled, &stats, &s.Outbound.Local, &ext); err != nil {
				return err
			}
			s.Type, s.Enabled = domain.SourceType(typ), enabled != 0
			if ext != "" {
				s.Outbound.External = &ext
			}
			if stats != "" {
				s.Stats = []byte(stats)
			}
			out = append(out, s)
		}
		return r.Err()
	})
	return out, err
}

func columns(tx *store.Tx, table string) (map[string]bool, error) {
	r, err := tx.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]bool{}
	for r.Next() {
		var n string
		if err := r.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, r.Err()
}

// ExternalInUse 报告是否配置了位置为 external（含未声明）的模型端点：只有这时外部范围才起作用（设计 §14.14）。
func ExternalInUse(p policy.Policy) bool {
	if je := p.JudgeEndpoint; je != nil && je.URL != "" && policy.EffectiveLocality(je.Locality) == policy.LocalityExternal {
		return true
	}
	g := p.GenerateEndpoint
	return g.URL != "" && policy.EffectiveLocality(g.Locality) == policy.LocalityExternal
}

// ChannelName 取 ext 密钥 scope 里的渠道名；不是渠道密钥返回空。
func ChannelName(scope string) string {
	n, _ := strings.CutPrefix(scope, "channel.")
	if n == scope {
		return ""
	}
	return n
}
