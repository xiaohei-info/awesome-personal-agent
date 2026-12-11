package policy

import (
	"errors"
	"net/http"
	"sort"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	kpolicy "github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// /settings/autonomy is the autonomy policy (§7.2, §14.3, Decision 138): the preset, the row overrides and the
// supplement. Owner-only, for reading too: it decides what Agents may do without asking, and Agents read it as the
// summary in their standing instructions. Writing needs a recently entered password (reauth_required otherwise).

const autonomyPage = "/settings/autonomy"

// autonomyRow is one row of the GET table: the preset value, the global value and where it comes from, the Agents whose
// permission card turns an automatic row into the owner's, and how many projects set the row separately.
type autonomyRow struct {
	Row              domain.AskClass `json:"row"`
	Group            string          `json:"group"` // decision | effect
	PresetValue      string          `json:"preset_value"`
	Value            string          `json:"value"`
	Source           string          `json:"source"` // preset | override
	CardClosedAgents []string        `json:"card_closed_agents"`
	ProjectOverrides int             `json:"project_overrides"`
}

func autonomyView(tx *store.Tx) (map[string]any, error) {
	v, pol, err := kpolicy.Stored(tx)
	if err != nil {
		return nil, err
	}
	ps, err := projects.List(tx)
	if err != nil {
		return nil, err
	}
	now := clock.Now()
	// Agents whose card does not open "Decide for me" at all (§14.5): every automatic row asks the owner for them. A card
	// that opens it only in some projects is not listed: in those projects its automatic rows are decided.
	closed := []string{}
	for agent, c := range pol.AgentCards {
		if !c.Allows(kpolicy.GroupDecide, now) {
			closed = append(closed, agent)
		}
	}
	sort.Strings(closed)
	a := pol.Autonomy
	table := []autonomyRow{}
	for _, r := range domain.AutonomyRows() {
		val, override := a.Global(r)
		row := autonomyRow{Row: r, Group: "decision", PresetValue: kpolicy.PresetValue(a.Preset, r), Value: val, Source: "preset", CardClosedAgents: []string{}}
		if r.Effect() {
			row.Group = "effect"
		}
		if override {
			row.Source = "override"
		}
		if val == kpolicy.AutonomyAuto {
			row.CardClosedAgents = append(row.CardClosedAgents, closed...)
		}
		for _, p := range ps {
			if _, ok := p.Autonomy[string(r)]; ok {
				row.ProjectOverrides++
			}
		}
		table = append(table, row)
	}
	presets := map[string]map[domain.AskClass]string{}
	for _, name := range kpolicy.PresetNames {
		m := map[domain.AskClass]string{}
		for _, r := range domain.AutonomyRows() {
			m[r] = kpolicy.PresetValue(name, r)
		}
		presets[name] = m
	}
	rows := a.Rows
	if rows == nil {
		rows = map[string]string{}
	}
	// card_closed_agents at the top level serves a row the page switches to automatic before saving (its table row lists
	// none while it is the owner's).
	return map[string]any{"preset": a.Preset, "rows": rows, "supplement": a.Supplement, "policy_version": v, "table": table, "presets": presets,
		"card_closed_agents": closed}, nil
}

func readAutonomy(st *store.Store) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		if !p.Web {
			if _, err := Authorize(st, r, p, authz.GroupOwner, autonomyPage, "settings:"+autonomyPage); err != nil {
				return err
			}
		}
		var out map[string]any
		if err := st.View(r.Context(), func(tx *store.Tx) (err error) {
			out, err = autonomyView(tx)
			return err
		}); err != nil {
			return err
		}
		return core.WriteJSON(w, http.StatusOK, out)
	}
}

// autonomyIn is the PUT body: fields left out stay as they are; rows, when present, replace all overrides.
// from_question names the question whose "From now on handle this kind as recommended" made the change (UI §9.9).
type autonomyIn struct {
	Preset       *string            `json:"preset"`
	Rows         *map[string]string `json:"rows"`
	Supplement   *string            `json:"supplement"`
	Reason       string             `json:"reason"`
	FromQuestion string             `json:"from_question"`
	Version      *int               `json:"version"`
}

func writeAutonomy(st *store.Store) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		basis, err := Authorize(st, r, p, authz.GroupOwner, autonomyPage, "settings:"+autonomyPage)
		if err != nil {
			return err
		}
		raw, err := readBody(r)
		if err != nil {
			return err
		}
		var in autonomyIn
		if err := strictDecode(raw, &in); err != nil {
			return err
		}
		if in.Preset == nil && in.Rows == nil && in.Supplement == nil {
			return domain.NewError(domain.CodeInvalidRequest, "nothing to change", "send preset, rows or supplement")
		}
		reason := "settings: PUT " + autonomyPage
		if in.FromQuestion != "" {
			reason += " from question " + in.FromQuestion
		}
		if in.Reason != "" {
			reason += ": " + in.Reason
		}
		var v int
		err = st.Update(detached(r), func(tx *store.Tx) error {
			cur, _, err := kpolicy.Stored(tx)
			if err != nil {
				return err
			}
			if in.Version != nil && cur != *in.Version {
				return domain.NewError(domain.CodeConflict, "settings changed", "reload the autonomy policy")
			}
			v, err = kpolicy.UpdateWith(tx, p.Caller.Actor, basis, reason, func(np *kpolicy.Policy) error {
				if in.Preset != nil {
					np.Autonomy.Preset = *in.Preset
				}
				if in.Rows != nil {
					np.Autonomy.Rows = *in.Rows
				}
				if in.Supplement != nil {
					np.Autonomy.Supplement = *in.Supplement
				}
				return nil
			})
			return err
		})
		if errors.Is(err, kpolicy.ErrInvalid) {
			return domain.NewError(domain.CodeInvalidRequest, err.Error(), "fix the setting and send it again; nothing was saved")
		}
		if err != nil {
			return err
		}
		return core.WriteJSON(w, http.StatusOK, map[string]any{"policy_version": v})
	}
}
