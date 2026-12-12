package decisions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// States of an effect permit (§7.2, W29). Expiry is read from expires_at, never written.
const (
	PermitAsked   = "asked"
	PermitGranted = "granted"
	PermitDenied  = "denied"
	PermitUsed    = "used"
	PermitRevoked = "revoked"
)

// Ways a permit was decided (decision_permit.via).
const (
	ViaOwner      = "owner"
	ViaOwnerReuse = "owner_reuse"
)

// Permit lifetimes (§7.2): a granted permit lasts 24 hours; an owner answer on the same subject, effect and version is
// reused for 30 days.
const (
	PermitTTL   = 24 * time.Hour
	AnswerReuse = 30 * 24 * time.Hour
)

// PermitRow is one row of decision_permit.
type PermitRow struct {
	ID        string          `json:"id"`
	Flow      string          `json:"flow"`
	Turn      string          `json:"turn,omitempty"`
	Effect    domain.AskClass `json:"effect"`
	Subject   string          `json:"subject"`
	Version   string          `json:"subject_version,omitempty"`
	Gen       int             `json:"gen"`
	State     string          `json:"state"`
	Via       string          `json:"via"`
	Basis     Basis           `json:"basis"`
	CreatedAt time.Time       `json:"created_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
	UsedEvent int64           `json:"used_event,omitempty"`
	RevokedAt *time.Time      `json:"revoked_at,omitempty"`
}

// Live reports whether a granted permit can still be used at now.
func (p PermitRow) Live(now time.Time) bool {
	return p.State == PermitGranted && p.ExpiresAt != nil && now.Before(*p.ExpiresAt)
}

// PermitRequest is one ask for an effect (flow.permit, or an effect a step declares).
type PermitRequest struct {
	Flow, Turn string
	Gen        int
	Effect     domain.AskClass
	Subject    string
	Version    string
	// AuthorIsOwner is true only when the subject's author is known to be the owner's account (a verified sender of
	// the source event that opened it); otherwise merge_own is judged as merge_external.
	AuthorIsOwner bool
	Policy        policy.Policy
	Scope         Scope
}

// PermitResult is what flow.permit answers: granted, asked or denied.
type PermitResult struct {
	State     string          `json:"state"`
	Permit    string          `json:"permit,omitempty"`
	Effect    domain.AskClass `json:"effect"`
	Via       string          `json:"via,omitempty"`
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
}

// Permit decides an effect in the caller's transaction (§7.2, W29) and records it in decision_permit with its event
// (permit.granted or permit.asked). In order: merge_own is tightened to merge_external unless the subject's author is
// the owner's account; an owner answer on the same subject, effect and version within 30 days is reused ("do" grants
// again, "do not" is denied); then the effective autonomy row decides: automatic grants for 24 hours (listed in
// Decided for you), the owner's asks (the flow engine puts the question on the flow after the turn). The flow must be
// active; the caller checks that.
func Permit(c *command.Ctx, r PermitRequest) (PermitResult, error) {
	if !r.Effect.Effect() {
		return PermitResult{}, invalid("effect " + string(r.Effect) + " is not one of the effect classes")
	}
	if r.Subject == "" {
		return PermitResult{}, invalid("subject is required: the correlation key of what the effect touches")
	}
	if r.Effect == domain.ClassMergeOwn && !r.AuthorIsOwner {
		r.Effect = domain.ClassMergeExternal
	}
	now := c.Now()
	// The same ask again in the same generation (a second call in one turn, or a later turn before anything changed)
	// returns the permit already asked or still granted: one row, one event, one question to the owner.
	if same, ok, err := openPermit(c.Tx, r, now); err != nil || ok {
		if err != nil {
			return PermitResult{}, err
		}
		return PermitResult{State: same.State, Permit: same.ID, Effect: same.Effect, Via: same.Via, ExpiresAt: same.ExpiresAt}, nil
	}
	prev, ok, err := lastAnswer(c.Tx, r.Subject, r.Effect, r.Version, now.Add(-AnswerReuse))
	if err != nil {
		return PermitResult{}, err
	}
	v, b := Effective(r.Effect, r.Policy, r.Scope)
	row := PermitRow{Flow: r.Flow, Turn: r.Turn, Effect: r.Effect, Subject: r.Subject, Version: r.Version, Gen: r.Gen, Basis: b, CreatedAt: now}
	switch {
	case ok && prev.State == PermitDenied:
		return PermitResult{State: PermitDenied, Effect: r.Effect, Reason: "owner_declined", DecidedAt: prev.DecidedAt}, nil
	case ok:
		row.State, row.Via = PermitGranted, ViaOwnerReuse
	case v == policy.AutonomyAuto:
		row.State, row.Via = PermitGranted, ViaAutonomy
	default:
		row.State, row.Via = PermitAsked, ViaOwner
	}
	if row.State == PermitGranted {
		exp := now.Add(PermitTTL)
		row.DecidedAt, row.ExpiresAt = &now, &exp
	}
	if row.ID, err = newPermitID(); err != nil {
		return PermitResult{}, err
	}
	if err := insertPermit(c.Tx, row); err != nil {
		return PermitResult{}, err
	}
	typ := domain.EvPermitGranted
	if row.State == PermitAsked {
		typ = domain.EvPermitAsked
	}
	if err := emitPermit(c, typ, row); err != nil {
		return PermitResult{}, err
	}
	return PermitResult{State: row.State, Permit: row.ID, Effect: row.Effect, Via: row.Via, ExpiresAt: row.ExpiresAt}, nil
}

// SettlePermit records the owner's answer to an asked permit (yes grants for 24 hours, no denies) with its event.
func SettlePermit(c *command.Ctx, id string, granted bool) error {
	row, err := GetPermit(c.Tx, id)
	if err != nil || row.State != PermitAsked {
		return err
	}
	now := c.Now()
	row.DecidedAt, row.State, row.Via = &now, PermitDenied, ViaOwner
	typ := domain.EvPermitDenied
	if granted {
		exp := now.Add(PermitTTL)
		row.State, row.ExpiresAt, typ = PermitGranted, &exp, domain.EvPermitGranted
	}
	if _, err := c.Tx.Exec(`UPDATE decision_permit SET state = ?, via = ?, decided_at = ?, expires_at = ? WHERE id = ?`,
		row.State, row.Via, stamp(row.DecidedAt), stamp(row.ExpiresAt), id); err != nil {
		return err
	}
	return emitPermit(c, typ, row)
}

// UsePermit records that a source fact used a granted permit (the fact check, §7.2).
func UsePermit(c *command.Ctx, id string, event int64) error {
	row, err := GetPermit(c.Tx, id)
	if err != nil || row.State != PermitGranted {
		return err
	}
	row.State, row.UsedEvent = PermitUsed, event
	if _, err := c.Tx.Exec(`UPDATE decision_permit SET state = ?, used_event = ? WHERE id = ?`, row.State, event, id); err != nil {
		return err
	}
	return emitPermit(c, domain.EvPermitUsed, row)
}

// Outcomes of the source fact check (§7.2).
const (
	FactRecorded  = ""          // not checked: only a fact for the flow
	FactUsed      = "used"      // a live permit covered the effect
	FactViolation = "violation" // the owner's account did it without a permit
)

// MergeFact is a merge of a subject governed by a flow, as a source event reported it.
type MergeFact struct {
	Subject string // the correlation key of the subject on the flow
	Version string // the merged subject version; empty when unknown
	// ByOwner is true only when the merger is known and is the owner's account (a verified sender among the owner's
	// identifiers); a merge by someone else, or by an unknown merger, is only a fact.
	ByOwner bool
}

// CheckFact is the source fact check (§7.2) for a flow: a merge by the owner's account uses the flow's live granted
// permit for the subject (merge_own or merge_external, versions equal when both are known) and otherwise is a violation;
// a merge by someone else or by an unknown merger is not checked (nothing can tell them apart). It only reads: the
// flow engine records the use or the violation in its step.
func CheckFact(tx *store.Tx, flow string, f MergeFact, now time.Time) (outcome, permit string, err error) {
	if !f.ByOwner || f.Subject == "" {
		return FactRecorded, "", nil
	}
	rows, err := queryPermits(tx, whereMatch, f.Subject, PermitGranted, flow)
	if err != nil {
		return "", "", err
	}
	for _, p := range rows {
		merge := p.Effect == domain.ClassMergeOwn || p.Effect == domain.ClassMergeExternal
		if merge && p.Live(now) && (f.Version == "" || p.Version == "" || p.Version == f.Version) {
			return FactUsed, p.ID, nil
		}
	}
	return FactViolation, "", nil
}

// FlowPermits returns the permits of a flow, newest first.
func FlowPermits(tx *store.Tx, flow string) ([]PermitRow, error) {
	return queryPermits(tx, whereFlow, flow)
}

// GetPermit reads one permit; not_found when there is none.
func GetPermit(tx *store.Tx, id string) (PermitRow, error) {
	rows, err := queryPermits(tx, whereID, id)
	if err != nil {
		return PermitRow{}, err
	}
	if len(rows) == 0 {
		return PermitRow{}, domain.NewError(domain.CodeNotFound, "permit "+id+" does not exist", "list the flow's permits with apa flow show")
	}
	return rows[0], nil
}

// revoke is permit.revoke (§7.2): an unused permit turns revoked and the flow's next brief says so; a permit already
// used cannot be revoked (the effect happened, exit code 6). "Change everyday rules and reminders", like item.revert.
func revokePermit() command.Spec {
	parse := func(in json.RawMessage) (ref, error) {
		var v ref
		if err := decode(in, &v); err != nil {
			return v, err
		}
		if blank(v.ID) {
			return v, invalid("permit id is required")
		}
		return v, nil
	}
	return command.Spec{Name: "permit.revoke", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/audit?view=autonomy",
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			v, err := parse(in)
			if err != nil {
				return authz.Object{}, err
			}
			p, err := GetPermit(tx, v.ID)
			if err != nil {
				return authz.Object{}, err
			}
			o, _, err := object(tx, p.Flow)
			return o, err
		},
		KeepVersion: true, // the permit is a record under the flow; the flow item itself does not change
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			v, _ := parse(in)
			p, err := GetPermit(tx, v.ID)
			if err != nil {
				return err
			}
			switch p.State {
			case PermitUsed:
				return conflict("the effect already happened; a used permit cannot be revoked", "nothing to undo in APA")
			case PermitRevoked, PermitDenied:
				return conflict("the permit is already "+p.State, "read the flow's permits")
			}
			return nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, _ := parse(c.Input)
			p, err := GetPermit(c.Tx, v.ID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"permit": p.ID, "state": PermitRevoked}, revoke(c, p)
		}}
}

// RevokeGrant revokes a granted permit the flow engine finds no longer holds (an automatic grant a turn on another
// executor's permission card is not covered by, §7.2) with its event; a permit in any other state is left as it is.
func RevokeGrant(c *command.Ctx, id string) error {
	p, err := GetPermit(c.Tx, id)
	if err != nil || p.State != PermitGranted {
		return err
	}
	return revoke(c, p)
}

func revoke(c *command.Ctx, p PermitRow) error {
	now := c.Now()
	p.State, p.RevokedAt = PermitRevoked, &now
	if _, err := c.Tx.Exec(`UPDATE decision_permit SET state = ?, revoked_at = ? WHERE id = ?`, p.State, stamp(&now), p.ID); err != nil {
		return err
	}
	return emitPermit(c, domain.EvPermitRevoked, p)
}

// openPermit is the flow's permit for the same generation, effect, subject and version that is still asked or granted
// and live (through decision_permit_flow).
func openPermit(tx *store.Tx, r PermitRequest, now time.Time) (PermitRow, bool, error) {
	rows, err := queryPermits(tx, whereOpen, r.Flow, r.Gen, string(r.Effect), r.Subject, r.Version, PermitAsked, PermitGranted)
	if err != nil {
		return PermitRow{}, false, err
	}
	for _, p := range rows {
		if p.State == PermitAsked || p.Live(now) {
			return p, true, nil
		}
	}
	return PermitRow{}, false, nil
}

// lastAnswer is the owner's latest answer (granted by owner, or denied) on subject, effect and version since since.
func lastAnswer(tx *store.Tx, subject string, effect domain.AskClass, version string, since time.Time) (PermitRow, bool, error) {
	rows, err := queryPermits(tx, whereLastAnswer, subject, effect, PermitGranted, PermitUsed, PermitDenied, ViaOwner, version, stamp(&since))
	if err != nil || len(rows) == 0 {
		return PermitRow{}, false, err
	}
	return rows[0], true, nil
}

func emitPermit(c *command.Ctx, typ string, p PermitRow) error {
	b, err := json.Marshal(map[string]any{"permit": p.ID, "effect": p.Effect, "subject": p.Subject, "version": p.Version, "via": p.Via,
		"state": p.State, "basis": p.Basis})
	if err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: typ, Object: p.Flow, Reason: string(p.Effect) + " " + p.Subject, Payload: b})
	return err
}

func newPermitID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "pmt_" + hex.EncodeToString(b[:]), nil
}

// stampLayout writes every time of decision_permit in UTC with exactly nine fraction digits, so that the stored text
// sorts and compares as the time does: RFC 3339 with trimmed zeros does not ("…:00Z" sorts after "…:00.1Z").
const stampLayout = "2006-01-02T15:04:05.000000000Z"

func stamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(stampLayout)
}

func unstamp(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &t
}

func insertPermit(tx *store.Tx, p PermitRow) error {
	basis, err := json.Marshal(p.Basis)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO decision_permit (id, flow, turn, effect, subject, version, gen, state, via, basis, created_at, decided_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, p.Flow, p.Turn, string(p.Effect), p.Subject, p.Version, p.Gen, p.State, p.Via,
		string(basis), stamp(&p.CreatedAt), stamp(p.DecidedAt), stamp(p.ExpiresAt))
	return err
}

// The queries of decision_permit (each one's plan is checked in permit_test.go): the flow's permits and the fact check
// through decision_permit_flow, an owner's earlier answer through decision_permit_subject, one permit by its key.
const (
	selectPermits = `SELECT rowid, id, flow, turn, effect, subject, version, gen, state, via, basis, created_at, decided_at, expires_at, used_event, revoked_at
		FROM decision_permit `
	whereFlow       = `WHERE flow = ? ORDER BY created_at DESC, rowid DESC`
	whereMatch      = `WHERE subject = ? AND state = ? AND flow = ? ORDER BY created_at DESC`
	whereOpen       = `WHERE flow = ? AND gen = ? AND effect = ? AND subject = ? AND version = ? AND state IN (?, ?) ORDER BY created_at DESC`
	whereLastAnswer = `WHERE subject = ? AND effect = ? AND state IN (?, ?, ?) AND via = ? AND version = ? AND decided_at >= ?
		ORDER BY decided_at DESC LIMIT 1`
	whereID = `WHERE id = ?`
)

func queryPermits(tx *store.Tx, where string, args ...any) ([]PermitRow, error) {
	rows, _, err := queryPermitsAt(tx, where, args...)
	return rows, err
}

// queryPermitsAt is queryPermits that also gives each row's place in decision_permit_via order: its stored created_at
// and rowid (the cursor of *Decided for you*).
func queryPermitsAt(tx *store.Tx, where string, args ...any) ([]PermitRow, []permitPos, error) {
	r, err := tx.Query(selectPermits+where, args...)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	var out []PermitRow
	var pos []permitPos
	for r.Next() {
		var p PermitRow
		var effect, basis, created, decided, expires, revoked string
		var gen, rowid int64
		if err := r.Scan(&rowid, &p.ID, &p.Flow, &p.Turn, &effect, &p.Subject, &p.Version, &gen, &p.State, &p.Via, &basis, &created, &decided, &expires,
			&p.UsedEvent, &revoked); err != nil {
			return nil, nil, err
		}
		pos = append(pos, permitPos{at: created, rowid: rowid})
		p.Gen = int(gen)
		p.Effect = domain.AskClass(effect)
		_ = json.Unmarshal([]byte(basis), &p.Basis)
		if t := unstamp(created); t != nil {
			p.CreatedAt = *t
		}
		p.DecidedAt, p.ExpiresAt, p.RevokedAt = unstamp(decided), unstamp(expires), unstamp(revoked)
		out = append(out, p)
	}
	return out, pos, r.Err()
}
