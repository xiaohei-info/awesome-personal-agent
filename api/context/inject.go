package context

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/api/readscope"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	kitems "github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// pending 是 GET /pending：现在等本人处理的全部条目（apa pending list），带能否替办与按调用者会话算的提醒节奏；只读。
func (h *handlers) pending(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var out []kcontext.Pending
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		if out, err = kcontext.PendingList(tx, p.Caller.Actor.Session, pol, h.sources(p)); err != nil {
			return err
		}
		rs := readscope.New(tx, p.Caller)
		out, err = scopedPending(rs, func(id string) (string, error) {
			it, err := kitems.Get(tx, id)
			if id == "" || isNotFound(err) {
				return readscope.Full, nil
			}
			if err != nil {
				return readscope.None, err
			}
			return rs.ItemTier(it)
		}, out)
		return err
	}); err != nil {
		return err
	}
	if out == nil {
		out = []kcontext.Pending{}
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"pending": out})
}

// told 是 POST /context/told：调用者的会话已向本人提过这些条目，之后不再标"没提过"，直到条目变化、临近截止或到了再提间隔。
// 写的只是本模块的会话记录（同游标），不是账本里的业务数据，所以和读上下文一样按"查看"。
func (h *handlers) told(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var in struct {
		Keys []string `json:"keys"`
	}
	if err := core.DecodeJSON(r, &in); err != nil {
		return err
	}
	if len(in.Keys) == 0 || len(in.Keys) > 50 {
		return invalid("keys must list 1 to 50 pending keys", "pass the keys shown in the injection, e.g. apa pending told proposal:itm_1")
	}
	var keys []string
	if err := h.st.Update(r.Context(), func(tx *store.Tx) (err error) {
		keys, err = kcontext.Told(tx, p.Caller.Actor.Session, in.Keys, h.sources(p))
		return err
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"told": keys})
}

// instructions 是 GET /instructions：按调用者的权限卡渲染的常驻说明（设置里自定义了就用自定义），带版本；
// 后面接自治约定摘要与补充说明（决定 138，跟随内置与自定义都接；按调用者的权限卡标出被卡收紧的行），version 仍只是常驻说明模板的版本。
func (h *handlers) instructions(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var out map[string]any
	if err := h.st.View(r.Context(), func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		tmpl, custom := inject.StandingText(pol)
		card := pol.Card(p.Caller.Agent())
		if p.Web {
			card = policy.DefaultCard()
		}
		now := clock.Now()
		var reader *policy.Card // Web 本人不是 Agent：摘要不经权限卡这一层
		if !p.Web {
			reader = &card
		}
		text := inject.RenderStanding(tmpl, card, now) + decisions.Summary(pol, reader, now)
		out = map[string]any{"text": text, "version": inject.Version(tmpl), "custom": custom,
			"instruction_version": kcontext.InstructionVersion}
		return nil
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, out)
}

// Injection 是注入清单的一行（设置 › 给 Agent 的说明）。Text 是生效的模板全文；Length 是实际注入的字数：
// 常驻说明按默认权限卡渲染（各 Agent 按自己的卡增减），其余是固定文字的字数（每轮与推送另加数据）。
type Injection struct {
	inject.Entry
	Text    string `json:"text"`
	Builtin string `json:"builtin"`
	Custom  bool   `json:"custom"`
	Length  int    `json:"length"`
	Version string `json:"version"`
}

// injections 是 GET /injections：全部登记的注入，顺序即清单顺序；只读。
func (h *handlers) injections(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var pol policy.Policy
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) { _, pol, err = policy.Current(tx); return }); err != nil {
		return err
	}
	out, err := Injections(pol, h.packs)
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"injections": out, "turn_budget": kcontext.InjectBudget})
}

// Injections 列出生效的全部注入；数据与实际渲染用同一组函数（kernel/inject）。
func Injections(pol policy.Policy, packs PackSource) ([]Injection, error) {
	var out []Injection
	for _, e := range inject.Entries {
		row := Injection{Entry: e}
		switch {
		case e.ID == inject.Standing:
			row.Text, row.Custom = inject.StandingText(pol)
			row.Builtin = inject.Template(e.ID)
			row.Length = utf8.RuneCountInString(inject.RenderStanding(row.Text, policy.DefaultCard(), clock.Now()))
		case e.Pack == inject.Pack:
			row.Text = inject.Template(e.ID)
		default:
			pk, ok := packs.Get(e.Pack)
			name := strings.TrimSuffix(strings.TrimPrefix(e.File, "prompts/"), ".md")
			pr, found := pk.Prompts[name]
			if !ok || !found {
				return nil, domain.NewError(domain.CodeInternal, "pack "+e.Pack+" has no "+e.File, "check the pack health view")
			}
			row.Text = pr.Body
		}
		if row.Builtin == "" {
			row.Builtin = row.Text
		}
		if row.Length == 0 {
			row.Length = utf8.RuneCountInString(row.Text)
		}
		row.Version = inject.Version(row.Text)
		out = append(out, row)
	}
	return out, nil
}

func isNotFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}
