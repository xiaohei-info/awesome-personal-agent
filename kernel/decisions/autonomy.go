package decisions

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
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
// put to the owner as a question, person-only when its class is a red line (§14.3).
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
		return Routed{Routed: RoutedAsked, Class: a.Class, Phase: domain.PhaseNeedsInput, PersonOnly: a.Class.RedLine(), Basis: &b}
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

// Autonomous is one row of *Decided for you* (§7.2): an owner decision the autonomy policy settled without asking
// (kind decision, read from decision.routed), or an effect permit it granted (kind permit, read from decision_permit
// with via autonomy). Work-internal decisions are not listed.
type Autonomous struct {
	Seq     int64           `json:"seq"` // decision: the decision.routed event, which item.revert takes; 0 on a permit
	At      time.Time       `json:"at"`
	Kind    string          `json:"kind"` // decision | permit
	Item    string          `json:"item"` // the item decided on; a permit's flow
	Title   string          `json:"title"`
	Project string          `json:"project,omitempty"`
	Class   domain.AskClass `json:"class"` // a permit's effect
	Choice  string          `json:"choice"`
	Label   string          `json:"label,omitempty"`   // the chosen option's label
	Permit  string          `json:"permit,omitempty"`  // a permit's id, which permit.revoke takes
	Subject string          `json:"subject,omitempty"` // a permit's subject key
	Basis   *Basis          `json:"basis,omitempty"`
	State   string          `json:"state"` // active | reverted | happened (a used permit) | expired (a permit past its 24 hours)
}

// Kinds and states of a *Decided for you* row.
const (
	KindDecision  = "decision"
	KindPermit    = "permit"
	StateInEffect = "active"
	StateReverted = "reverted"
	StateHappened = "happened"
	StateExpired  = "expired"
)

// AutonomousFilter pages *Decided for you*: newest first, after a cursor (empty: from the newest; otherwise the next
// cursor of the previous page), not older than Since (zero: no bound), only one project when Project is set.
type AutonomousFilter struct {
	Since   time.Time
	Project string
	Cursor  string
	Limit   int
	Now     time.Time // when a granted permit counts as expired
}

// autonomousCursor is where each of the two sources stopped: the decisions before an event seq, the permits before a
// (created_at, rowid) of decision_permit; End marks a source read to its end.
type autonomousCursor struct {
	D    int64  `json:"d,omitempty"`
	DEnd bool   `json:"de,omitempty"`
	PAt  string `json:"pa,omitempty"`
	PRow int64  `json:"pr,omitempty"`
	PEnd bool   `json:"pe,omitempty"`
}

func (c autonomousCursor) encode() string {
	if c.DEnd && c.PEnd {
		return ""
	}
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseAutonomousCursor(s string) (autonomousCursor, error) {
	var c autonomousCursor
	if s == "" {
		return c, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.D < 0 || c.PRow < 0 {
		return c, domain.NewError(domain.CodeInvalidRequest, "cursor must be the next_cursor of the previous page", "drop it to read from the newest")
	}
	return c, nil
}

// ListAutonomous reads one page of *Decided for you*. Decisions come from the decision.routed events with resolved_via
// autonomy (through the type index; each row's item snapshot is in its own payload, so no item is read); permits from
// decision_permit with via autonomy (through decision_permit_via, their flows read in one query per batch). The two are
// merged newest first, and the cursor keeps the place in each. The project filter is applied while reading, so a page
// is never emptied after the fact. next is the cursor of the following page, empty at the end.
func ListAutonomous(tx *store.Tx, f AutonomousFilter) (out []Autonomous, next string, err error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	cur, err := parseAutonomousCursor(f.Cursor)
	if err != nil {
		return nil, "", err
	}
	ds, dScanned, dMore, err := autonomousDecisions(tx, f, cur)
	if err != nil {
		return nil, "", err
	}
	ps, pScanned, pMore, err := autonomousPermits(tx, f, cur)
	if err != nil {
		return nil, "", err
	}
	out = []Autonomous{}
	var objects []string
	i, j := 0, 0
	for len(out) < f.Limit && (i < len(ds) || j < len(ps)) {
		if j >= len(ps) || (i < len(ds) && !ds[i].At.Before(ps[j].row.At)) {
			out = append(out, ds[i])
			objects = append(objects, ds[i].Item)
			i++
			continue
		}
		out = append(out, ps[j].row)
		j++
	}
	nc := cur
	// Each source moves past what this page shows; a source whose rows all made the page moves past everything it read.
	switch {
	case i == len(ds):
		nc.D, nc.DEnd = dScanned, !dMore
	case i > 0:
		nc.D = ds[i-1].Seq
	}
	switch {
	case j == len(ps):
		nc.PAt, nc.PRow, nc.PEnd = pScanned.at, pScanned.rowid, !pMore
	case j > 0:
		nc.PAt, nc.PRow = ps[j-1].at, ps[j-1].rowid
	}
	rev, err := eventlog.Reverted(tx, objects)
	if err != nil {
		return nil, "", err
	}
	for k := range out {
		if out[k].Kind == KindDecision && rev[out[k].Seq] {
			out[k].State = StateReverted
		}
	}
	return out, nc.encode(), nil
}

// autonomousDecisions reads up to f.Limit decisions before the cursor; scanned is the seq of the last event read
// (tombstones included), more whether older ones may remain.
func autonomousDecisions(tx *store.Tx, f AutonomousFilter, cur autonomousCursor) (out []Autonomous, scanned int64, more bool, err error) {
	if cur.DEnd {
		return nil, cur.D, false, nil
	}
	es, err := eventlog.QueryBefore(tx, eventlog.Filter{Type: domain.EvDecisionRouted, ResolvedVia: ViaAutonomy, ItemProject: f.Project, Live: true}, cur.D, f.Limit)
	if err != nil {
		return nil, 0, false, err
	}
	scanned = cur.D
	for _, e := range es {
		ev := e.Event
		if !f.Since.IsZero() && ev.At.Before(f.Since) {
			return out, scanned, false, nil
		}
		scanned = ev.Seq
		var p struct {
			Item   domain.Item `json:"item"`
			Routed Routed      `json:"routed"`
		}
		if e.Tombstone || json.Unmarshal(ev.Payload, &p) != nil {
			continue
		}
		a := Autonomous{Seq: ev.Seq, At: ev.At, Kind: KindDecision, Item: ev.Object, Title: p.Item.Title, Project: p.Item.Project,
			Class: p.Routed.Class, Choice: p.Routed.Choice, Basis: p.Routed.Basis, State: StateInEffect}
		if p.Item.Ask != nil {
			for _, o := range p.Item.Ask.Options {
				if o.ID == a.Choice {
					a.Label = o.Label
				}
			}
		}
		out = append(out, a)
	}
	return out, scanned, len(es) == f.Limit, nil
}

// whereAutonomous reads the permits granted by the autonomy policy newest first through decision_permit_via, not older
// than since when bounded, before a (created_at, rowid) place when after.
func whereAutonomous(since, after bool) string {
	w := `WHERE via = ?`
	if since {
		w += ` AND created_at >= ?`
	}
	if after {
		w += ` AND created_at <= ? AND (created_at < ? OR rowid < ?)`
	}
	return w + ` ORDER BY created_at DESC, rowid DESC LIMIT ?`
}

type permitPos struct {
	at    string
	rowid int64
}

type autonomousPermit struct {
	row   Autonomous
	at    string
	rowid int64
}

// autonomousPermits reads up to f.Limit permits granted by the autonomy policy before the cursor, newest first,
// through decision_permit_via; with a project filter it reads on in batches until the page is full or the rows end.
func autonomousPermits(tx *store.Tx, f AutonomousFilter, cur autonomousCursor) (out []autonomousPermit, scanned permitPos, more bool, err error) {
	scanned = permitPos{at: cur.PAt, rowid: cur.PRow}
	if cur.PEnd {
		return nil, scanned, false, nil
	}
	for {
		args := []any{ViaAutonomy}
		if !f.Since.IsZero() {
			args = append(args, stamp(&f.Since))
		}
		if scanned.at != "" {
			args = append(args, scanned.at, scanned.at, scanned.rowid)
		}
		rows, pos, err := queryPermitsAt(tx, whereAutonomous(!f.Since.IsZero(), scanned.at != ""), append(args, f.Limit)...)
		if err != nil {
			return nil, scanned, false, err
		}
		flows := make([]string, 0, len(rows))
		for _, p := range rows {
			flows = append(flows, p.Flow)
		}
		its, err := items.GetMany(tx, flows)
		if err != nil {
			return nil, scanned, false, err
		}
		for k, p := range rows {
			scanned = pos[k]
			it := its[p.Flow]
			if f.Project != "" && it.Project != f.Project {
				continue
			}
			state := StateInEffect
			switch {
			case p.State == PermitUsed:
				state = StateHappened
			case p.State == PermitRevoked:
				state = StateReverted
			case !p.Live(f.Now):
				state = StateExpired
			}
			b := p.Basis
			out = append(out, autonomousPermit{row: Autonomous{At: p.CreatedAt, Kind: KindPermit, Item: p.Flow, Title: it.Title, Project: it.Project,
				Class: p.Effect, Permit: p.ID, Subject: p.Subject, Basis: &b, State: state}, at: pos[k].at, rowid: pos[k].rowid})
			if len(out) == f.Limit {
				return out, scanned, true, nil
			}
		}
		if len(rows) < f.Limit {
			return out, scanned, false, nil
		}
	}
}
