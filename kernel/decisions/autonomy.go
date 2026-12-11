package decisions

import (
	"encoding/json"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Layers of the autonomy policy that can decide a row (§7.2), recorded in Basis.Layer.
const (
	LayerPreset  = "preset"
	LayerGlobal  = "global"
	LayerProject = "project"
	LayerFlow    = "flow"
)

// ReasonClassRequired and ReasonAutonomyLoosen are the stable reasons of the refusals in §7.2 (person_only is
// authz.ReasonPersonOnly).
const (
	ReasonClassRequired  = domain.ReasonClassRequired
	ReasonAutonomyLoosen = "autonomy_loosen"
)

// Basis is why a row came out as it did (§7.2): the preset, the layer that decided the value, whether the acting
// Agent's card turned an automatic row into the owner's, and the policy version. Written into every routed decision.
type Basis struct {
	Preset        string `json:"preset"`
	Layer         string `json:"layer"`
	CardClosed    bool   `json:"card_closed,omitempty"`
	PolicyVersion int    `json:"policy_version"`
}

// Scope is everything one judgment reads besides the policy: the project's and the flow's row overrides, and the
// permission card of the Agent doing the work. Card nil means no Agent is acting (the owner on the Web, or the kernel):
// the card layer does not apply.
type Scope struct {
	Project       string
	ProjectRows   map[string]string
	FlowRows      map[string]string
	Card          *policy.Card
	Now           time.Time
	PolicyVersion int
}

// Effective is the effective value of an autonomy row (auto or owner) and its basis, computed in five layers (§7.2):
// the preset; the global row; the project's override; the flow's override; and the intersection with the acting Agent's
// permission card: unless "Decide for me" is open for the project at now, an automatic row asks the owner. Pure.
func Effective(row domain.AskClass, pol policy.Policy, s Scope) (string, Basis) {
	a := pol.Autonomy
	b := Basis{Preset: a.Preset, Layer: LayerPreset, PolicyVersion: s.PolicyVersion}
	v, override := a.Global(row)
	if override {
		b.Layer = LayerGlobal
	}
	for _, l := range []struct {
		rows  map[string]string
		layer string
	}{{s.ProjectRows, LayerProject}, {s.FlowRows, LayerFlow}} {
		if x, ok := l.rows[string(row)]; ok {
			v, b.Layer = x, l.layer
		}
	}
	if v == policy.AutonomyAuto && s.Card != nil && !authz.DecideOpen(*s.Card, s.Project, s.Now) {
		v, b.CardClosed = policy.AutonomyOwner, true
	}
	return v, b
}

// RowValue is one row of EffectiveAll.
type RowValue struct {
	Row   domain.AskClass `json:"row"`
	Value string          `json:"value"`
	Basis Basis           `json:"basis"`
}

// EffectiveAll gives all 16 rows in panel order (turn briefs and the injected summary read them in one call).
func EffectiveAll(pol policy.Policy, s Scope) []RowValue {
	rows := domain.AutonomyRows()
	out := make([]RowValue, len(rows))
	for i, r := range rows {
		v, b := Effective(r, pol, s)
		out[i] = RowValue{Row: r, Value: v, Basis: b}
	}
	return out
}

// CheckTighten refuses flow-level overrides that loosen (§7.2): a row an Agent sets must not turn the value of layers
// 1–3 (preset, global, project) from owner into auto. Only the owner on the Web may loosen. Exit code 20
// (hard_line, autonomy_loosen); malformed rows are exit code 2.
func CheckTighten(pol policy.Policy, projectRows, flowRows map[string]string) error {
	if err := policy.CheckAutonomyRows("autonomy", flowRows); err != nil {
		return invalid(err.Error())
	}
	for k, v := range flowRows {
		base, _ := Effective(domain.AskClass(k), pol, Scope{ProjectRows: projectRows})
		if base == policy.AutonomyOwner && v == policy.AutonomyAuto {
			e := domain.NewError(domain.CodeWebOnly, "only the owner can loosen the autonomy policy: "+k+" asks the owner",
				"set the row to owner, or ask the owner to change it on the Web")
			e.Reason = ReasonAutonomyLoosen
			return e
		}
	}
	return nil
}

// Route outcomes (the "routed" field of the ask response, §7.2).
const (
	RoutedAuto  = "auto"
	RoutedAsked = "asked"
)

// Routed is the answer to an ask with a class: decided at once (work-internal, or a row the policy makes automatic) or
// put to the owner as a person-only question.
type Routed struct {
	Routed     string          `json:"routed"`
	Class      domain.AskClass `json:"class"`
	Choice     string          `json:"choice,omitempty"`
	Via        string          `json:"via,omitempty"`
	Basis      *Basis          `json:"basis,omitempty"`
	Phase      domain.Phase    `json:"phase,omitempty"`
	PersonOnly bool            `json:"person_only,omitempty"`
}

// Route decides where an ask with a class goes (§7.2 table): work-internal classes are always decided; a row is decided
// when its effective value is auto, otherwise it is asked. A decided ask takes the recommended option, else the first.
// Pure; the caller records the outcome. An ask without options cannot be decided and is asked.
func Route(a domain.AskInput, pol policy.Policy, s Scope) Routed {
	choice := a.Recommend
	if choice == "" && len(a.Options) > 0 {
		choice = a.Options[0].ID
	}
	switch {
	case a.Class.Work() && choice != "":
		return Routed{Routed: RoutedAuto, Class: a.Class, Choice: choice, Via: ViaWork}
	case a.Class.Row():
		v, b := Effective(a.Class, pol, s)
		if v == policy.AutonomyAuto && choice != "" {
			return Routed{Routed: RoutedAuto, Class: a.Class, Choice: choice, Via: ViaAutonomy, Basis: &b}
		}
		return Routed{Routed: RoutedAsked, Class: a.Class, Phase: domain.PhaseNeedsInput, PersonOnly: true, Basis: &b}
	}
	return Routed{Routed: RoutedAsked, Class: a.Class, Phase: domain.PhaseNeedsInput}
}

// Summary renders the autonomy policy for a reader (§11.6 item 9): the effective rows at the global layer, intersected
// with the reader's permission card (nil: no card layer), followed by the supplement. A card that opens "Decide for me"
// only in some projects lists the automatic rows as automatic in those projects, not as closed. Session standing instructions and
// the source batch and daily review prompts carry it.
func Summary(pol policy.Policy, card *policy.Card, now time.Time) string {
	all := EffectiveAll(pol, Scope{Card: card, Now: now})
	var limited []string // "Decide for me" open only in some projects: an automatic row is automatic there, not closed
	if card != nil && card.Allows(policy.GroupDecide, now) {
		limited = card.DecideProjects
	}
	rows := make([]inject.AutonomyRow, len(all))
	for i, r := range all {
		rows[i] = inject.AutonomyRow{Row: string(r.Row), Auto: r.Value == policy.AutonomyAuto, CardClosed: r.Basis.CardClosed}
		if r.Basis.CardClosed && len(limited) > 0 {
			rows[i].Auto, rows[i].CardClosed, rows[i].Projects = true, false, limited
		}
	}
	return inject.AutonomyText(rows, pol.Autonomy.Supplement)
}

// Autonomous is one row of *Decided for you* (§7.2): an owner decision the autonomy policy settled without asking.
// Effect permits join the list with the permit table (flows). Work-internal decisions are not listed.
type Autonomous struct {
	Seq     int64           `json:"seq"`
	At      time.Time       `json:"at"`
	Kind    string          `json:"kind"` // decision
	Item    string          `json:"item"`
	Title   string          `json:"title"`
	Project string          `json:"project,omitempty"`
	Class   domain.AskClass `json:"class"`
	Choice  string          `json:"choice"`
	Label   string          `json:"label,omitempty"` // the chosen option's label
	Basis   *Basis          `json:"basis,omitempty"`
	State   string          `json:"state"` // active | reverted
}

// States of a *Decided for you* row.
const (
	StateInEffect = "active"
	StateReverted = "reverted"
)

// AutonomousFilter pages *Decided for you*: newest first, before a cursor (0: from the newest), not older than Since
// (zero: no bound), only one project when Project is set.
type AutonomousFilter struct {
	Since   time.Time
	Project string
	Before  int64
	Limit   int
}

// ListAutonomous reads one page of *Decided for you* from the decision.routed events with resolved_via autonomy
// (through the type index; each row's item snapshot is in its own payload, so no item is read). The project filter is
// part of the query, so a page is never emptied after the fact. next is the cursor of the following page, 0 at the end.
func ListAutonomous(tx *store.Tx, f AutonomousFilter) (out []Autonomous, next int64, err error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	es, err := eventlog.QueryBefore(tx, eventlog.Filter{Type: domain.EvDecisionRouted, ResolvedVia: ViaAutonomy, ItemProject: f.Project, Live: true}, f.Before, f.Limit)
	if err != nil {
		return nil, 0, err
	}
	out = []Autonomous{}
	var objects []string
	for _, e := range es {
		ev := e.Event
		if !f.Since.IsZero() && ev.At.Before(f.Since) {
			return finish(tx, out, objects, 0)
		}
		next = ev.Seq
		var p struct {
			Item   domain.Item `json:"item"`
			Routed Routed      `json:"routed"`
		}
		if e.Tombstone || json.Unmarshal(ev.Payload, &p) != nil {
			continue
		}
		a := Autonomous{Seq: ev.Seq, At: ev.At, Kind: "decision", Item: ev.Object, Title: p.Item.Title, Project: p.Item.Project,
			Class: p.Routed.Class, Choice: p.Routed.Choice, Basis: p.Routed.Basis, State: StateInEffect}
		if p.Item.Ask != nil {
			for _, o := range p.Item.Ask.Options {
				if o.ID == a.Choice {
					a.Label = o.Label
				}
			}
		}
		out = append(out, a)
		objects = append(objects, ev.Object)
	}
	if len(es) < f.Limit {
		next = 0
	}
	return finish(tx, out, objects, next)
}

func finish(tx *store.Tx, out []Autonomous, objects []string, next int64) ([]Autonomous, int64, error) {
	rev, err := eventlog.Reverted(tx, objects)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		if rev[out[i].Seq] {
			out[i].State = StateReverted
		}
	}
	return out, next, nil
}
