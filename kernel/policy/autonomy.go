package policy

import (
	"encoding/json"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Autonomy is the autonomy policy (§7.2, Decision 138): which owner decisions and outward effects the kernel settles
// without asking. Only the owner changes it, on the Web (owner-only, §14.3). It replaces the owner's standing rules:
// the free text moved into Supplement once (§16.5).
type Autonomy struct {
	// Preset is ask_me, routine or full. An older document without the key reads as ask_me; an upgraded deployment is
	// migrated once to routine at startup (D1, §16.5), a new install keeps ask_me.
	Preset string `json:"preset"`
	// Rows are per-row overrides of the preset: row (an autonomy row class) → auto or owner.
	Rows map[string]string `json:"rows,omitempty"`
	// Supplement is free text (at most MaxSupplementRunes characters) the kernel never reads; it only renders it into
	// standing instructions and batch prompts after the summary.
	Supplement string `json:"supplement,omitempty"`
}

// Presets and row values.
const (
	PresetAskMe   = "ask_me"
	PresetRoutine = "routine"
	PresetFull    = "full"

	AutonomyAuto  = "auto"
	AutonomyOwner = "owner"

	MaxSupplementRunes = 4000
)

// PresetNames lists the presets in panel order.
var PresetNames = []string{PresetAskMe, PresetRoutine, PresetFull}

// presetAuto are the rows each preset makes automatic; every other row asks the owner (§7.2 table).
var presetAuto = map[string][]domain.AskClass{
	PresetAskMe: nil,
	PresetRoutine: {domain.ClassAcceptReview, domain.ClassClose, domain.ClassPushBranch, domain.ClassMergeOwn, domain.ClassDeploy,
		domain.ClassRelease, domain.ClassNotifyExternal, domain.ClassConfigChange},
	PresetFull: {domain.ClassAcceptReview, domain.ClassAcceptProposal, domain.ClassAcceptResult, domain.ClassClose, domain.ClassPushBranch,
		domain.ClassMergeOwn, domain.ClassDeploy, domain.ClassRelease, domain.ClassNotifyExternal, domain.ClassSendAsOwner, domain.ClassConfigChange},
}

// PresetValue is the value preset gives row: auto or owner. An unknown preset asks the owner.
func PresetValue(preset string, row domain.AskClass) string {
	for _, r := range presetAuto[preset] {
		if r == row {
			return AutonomyAuto
		}
	}
	return AutonomyOwner
}

// Global is row's value at the global layer (the preset, then the global override) and whether the override decided it.
func (a Autonomy) Global(row domain.AskClass) (value string, override bool) {
	if v, ok := a.Rows[string(row)]; ok {
		return v, true
	}
	return PresetValue(a.Preset, row), false
}

// CheckAutonomyRows validates a map of row overrides (the global rows, a project's or a flow's): every key is an
// autonomy row and every value auto or owner. Returns a wrapped ErrInvalid.
func CheckAutonomyRows(field string, rows map[string]string) error {
	for k, v := range rows {
		if !domain.AskClass(k).Row() {
			return invalid("%s: %q is not an autonomy row", field, k)
		}
		if v != AutonomyAuto && v != AutonomyOwner {
			return invalid("%s %q: value %q must be auto or owner", field, k, v)
		}
	}
	return nil
}

func normalizeAutonomy(a *Autonomy) error {
	if a.Preset == "" {
		a.Preset = PresetAskMe
	}
	if !oneOf(a.Preset, PresetNames...) {
		return invalid("autonomy preset %q: use ask_me, routine or full", a.Preset)
	}
	if len(a.Rows) == 0 {
		a.Rows = nil
	}
	if err := CheckAutonomyRows("autonomy rows", a.Rows); err != nil {
		return err
	}
	a.Supplement = strings.TrimSpace(a.Supplement)
	if len([]rune(a.Supplement)) > MaxSupplementRunes {
		return invalid("autonomy supplement exceeds %d characters", MaxSupplementRunes)
	}
	return nil
}

// MigrateAutonomyReason is the reason of the one-off write that turns the owner's standing rules into the autonomy
// policy (§16.5); the "defaults:" prefix marks it as a default change.
const MigrateAutonomyReason = "defaults: migrate_standing_rules: standing rules become the autonomy policy"

// MigrateToAutonomy is the one-off move from the owner's standing rules to the autonomy policy (§16.5, D1). It runs at
// startup before any other policy write: when the latest stored document has no autonomy key yet, the deployment
// predates W29, so a new version is written with preset routine, no row overrides and injection.standing_rules copied
// word for word into the supplement (policy.changed records it). A ledger with no stored version is a new install and
// keeps the default ask_me; once the key exists nothing is done, so it runs once. Older versions keep the original text.
// Returns the new version and whether it wrote one.
func MigrateToAutonomy(tx *store.Tx, actor domain.Actor) (int, bool, error) {
	raw, err := StoredRaw(tx, "autonomy", "injection")
	if err != nil {
		return 0, false, err
	}
	if _, ok := raw["autonomy"]; ok {
		return 0, false, nil
	}
	v, err := Version(tx)
	if err != nil || v == 0 {
		return v, false, err
	}
	var old struct {
		Rules string `json:"standing_rules"` // the retired injection.standing_rules, read only here
	}
	if b, ok := raw["injection"]; ok {
		if err := json.Unmarshal(b, &old); err != nil {
			return v, false, err
		}
	}
	nv, err := Update(tx, actor, MigrateAutonomyReason, func(np *Policy) error {
		np.Autonomy = Autonomy{Preset: PresetRoutine, Supplement: old.Rules}
		return nil
	})
	return nv, err == nil && nv != v, err
}
