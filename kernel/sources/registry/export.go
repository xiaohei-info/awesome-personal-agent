package registry

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ExportTimeout is the run timeout (seconds) of a conversation exporter source.
const ExportTimeout = 300

// Exporter describes a conversation exporter declared by an active Agent declaration (§9.3, Appendix A.2).
// Once the owner confirms the declaration, APA automatically registers it as an enabled script source (if no source
// already runs it), and its conversation.window events flow into the built-in daily review by default.
type Exporter struct {
	Harness     string           `json:"harness"`
	Agent       executors.Label  `json:"agent"`
	Name        *executors.Label `json:"name,omitempty"`
	Description *executors.Label `json:"description,omitempty"`
	SourceID    string           `json:"source_id"`
	Command     string           `json:"command"`
	Schedule    string           `json:"schedule"`
	// Source is the source id running this exporter (auto-registered or manually registered); empty if none yet.
	Source  string `json:"source,omitempty"`
	Enabled bool   `json:"enabled"`
}

// Exporters lists all active declarations that declare a conversation exporter, ordered by harness.
func Exporters(tx *store.Tx) ([]Exporter, error) {
	recs, err := executors.Records(tx, executors.StateActive)
	if err != nil {
		return nil, err
	}
	var srcs []domain.Source
	out := []Exporter{}
	for _, rec := range recs {
		d := rec.Declaration
		c := d.ConversationExport
		if c == nil || d.Base != "" { // Isolated declarations do not own a second exporter for the same program.
			continue
		}
		if srcs == nil {
			if srcs, err = List(tx); err != nil {
				return nil, err
			}
		}
		agent := executors.Label{Zh: d.Harness, En: d.Harness}
		if d.Name != nil {
			agent = *d.Name
		}
		e := Exporter{
			Harness:     d.Harness,
			Agent:       agent,
			Name:        c.Name,
			Description: c.Description,
			SourceID:    executors.ExportSourceID(d.Harness),
			Command:     c.Command,
			Schedule:    c.Every(),
		}
		if src, ok := runningExport(srcs, e); ok {
			e.Source = src.ID
			e.Enabled = src.Enabled
		}
		out = append(out, e)
	}
	return out, nil
}

// runningExport finds an existing source running this exporter (whether enabled or disabled), first by the standard
// source id and then by matching the script command so manually registered exporters are never duplicated.
func runningExport(srcs []domain.Source, e Exporter) (domain.Source, bool) {
	for _, s := range srcs {
		if s.ID == e.SourceID {
			return s, true
		}
	}
	want := strings.Fields(e.Command)
	for _, s := range srcs {
		if s.Type != domain.SourceScript {
			continue
		}
		got := strings.Fields(s.Command)
		if len(want) > 1 {
			if slices.Equal(got, want) {
				return s, true
			}
			continue
		}
		for _, a := range got {
			if filepath.Base(a) == filepath.Base(want[0]) {
				return s, true
			}
		}
	}
	return domain.Source{}, false
}

// EnsureExporters registers conversation exporter sources for every active Agent declaration that declares
// conversation_export and does not yet have a source running it (§9.3). Idempotent: existing sources (even if disabled
// by the owner) are left untouched.
func EnsureExporters(ctx context.Context, st *store.Store, at time.Time) (int, error) {
	n := 0
	err := st.Update(ctx, func(tx *store.Tx) error {
		var err error
		n, err = EnsureExportersTx(tx, at)
		return err
	})
	return n, err
}

// EnsureExportersTx is the transactional core of EnsureExporters.
func EnsureExportersTx(tx *store.Tx, at time.Time) (int, error) {
	es, err := Exporters(tx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range es {
		if e.Source != "" {
			continue
		}
		label := e.Agent
		if e.Name != nil {
			label = *e.Name
		}
		name, err := cleanName(domain.T(label.Zh, label.En))
		if err != nil {
			return n, err
		}
		if name, err = numbered(tx, name, e.SourceID); err != nil {
			return n, err
		}
		s := domain.Source{
			ID:           e.SourceID,
			Name:         name,
			Type:         domain.SourceScript,
			Command:      e.Command,
			Schedule:     e.Schedule,
			Timeout:      ExportTimeout,
			Outbound:     domain.Outbound{Local: ScopeFull},
			Enabled:      true,
			HandlingMode: domain.HandlingNormal,
		}
		if err := save(tx, s, true); err != nil {
			return n, err
		}
		if _, err := eventlog.Append(tx, domain.Event{
			Type:    EvRegistered,
			Object:  s.ID,
			Actor:   namer,
			Payload: snapshot(s),
			Reason:  "auto-enabled conversation exporter from confirmed Agent declaration",
			At:      at,
		}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ClearDailyReviewHandling is a one-time idempotent upgrade step (§16.5): resets sources that carried the retired
// handling_mode "daily_review" back to "normal". Conversation windows route to the built-in daily review by event type.
func ClearDailyReviewHandling(ctx context.Context, st *store.Store) (int, error) {
	var n int64
	err := st.Update(ctx, func(tx *store.Tx) error {
		var err error
		n, err = tx.Exec(`UPDATE sources_registry_source SET handling_mode = ? WHERE handling_mode = 'daily_review'`, domain.HandlingNormal)
		return err
	})
	return int(n), err
}
