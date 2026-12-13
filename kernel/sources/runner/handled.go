package runner

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Handled source events are the ones interest discovery counts and the ones its evidence check reads (main document
// §9.3, W30, Decision 140, 141): disposed by the inbound pipeline to anything but ignored. An event that is still
// pending (waiting for the judge or the queue) has not been handled yet, nor has one left unjudged (no judge, paused,
// no outbound scope, a failed batch) or expired from the backlog, nor one whose recording the live reading of the
// event log skips, so all of them stay out. The reads return metadata only, never bodies or messages.
//
// One predicate serves both reads (HandledSince, the counting window new discovery groups are read from, and
// HandledByID, the evidence check an interest's spec.evidence is read through), so counting and citing agree. It
// covers the external source events and the conversation windows the daily review has claimed: discovery is the one
// place interests are found in both, and the daily review only audits the ledger. A window counts once disposed to
// anything but ignored, and also while the daily queue's run holds it pending or after the review ignored it (nothing
// to do): the review reads the windows before discovery does. It excludes the retired conversation.delta type
// (Decision 133: no new event carries it, but old rows kept as data still can) and a window the pipeline ignored
// before queueing (an APA run's own session, inbound.OwnRunReason), which was never queued.

// HandledEvent is the metadata of one handled source event.
type HandledEvent struct {
	ID              string
	SourceID        string
	Type            string
	Subject         string
	Sender          string
	SenderVerified  bool
	CorrelationKeys []string
	// ListID is the mailing-list id from the event's List-Id header; empty without one.
	ListID     string
	OccurredAt time.Time
	// RecordedAt is when the event was written to the ledger (occurred_at for events stored before it was kept).
	RecordedAt time.Time
}

const (
	handledCols = `e.id, e.source_id, e.type, e.subject, e.sender, e.sender_verified, e.correlation_keys, e.occurred_at,
	COALESCE(NULLIF(e.ingested_at, 0), e.occurred_at),
	COALESCE((SELECT CASE WHEN json_valid(CAST(p.content AS TEXT)) THEN CAST(json_extract(CAST(p.content AS TEXT), '$."List-Id"') AS TEXT) END
		FROM sources_runner_event_part p WHERE p.event_id = e.id AND p.part = 'headers'), '')`
	handledDisposed = `e.disposition NOT IN ('` + string(domain.DispositionPending) + `', '` + string(domain.DispositionIgnored) + `', '` +
		string(domain.DispositionUnjudged) + `', '` + string(domain.DispositionExpired) + `')`
	// legacyConversationDelta is the retired event type conversation.delta (Decision 133): old ledgers may still carry
	// rows of it; it never qualifies, for counting or as evidence.
	legacyConversationDelta = `conversation.delta`
	// handledWhere is the predicate of both reads: disposed, plus a conversation.window claimed by a daily review run
	// that is still pending or was ignored by the review, excluding the retired type. Windows the pipeline ignored
	// before queueing (queue_level empty) stay out.
	handledWhere = `((` + handledDisposed + `) OR (e.type = '` + domain.ConversationWindow + `' AND e.disposition IN ('` +
		string(domain.DispositionPending) + `', '` + string(domain.DispositionIgnored) + `') AND e.queue_level = '` + LevelDaily + `' AND e.queue_run <> '')) AND e.type <> '` + legacyConversationDelta + `'`
)

// HandledSince returns the handled events that occurred at or after from, in recording order. The window is read as
// one range of the primary key (seqSince), so the event table is not scanned: the recording time grows with seq, and an
// event is recorded after it occurred.
func HandledSince(tx *store.Tx, from time.Time) ([]HandledEvent, error) {
	floor, err := seqSince(tx, from.UnixNano())
	if err != nil {
		return nil, err
	}
	return queryHandled(tx, `WHERE e.seq >= ? AND e.occurred_at >= ? AND `+handledWhere+` ORDER BY e.seq`, floor, from.UnixNano())
}

// HandledByID returns those of ids that are handled events, in no particular order; the others are left out.
func HandledByID(tx *store.Tx, ids []string) ([]HandledEvent, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return queryHandled(tx, `WHERE e.id IN (?`+strings.Repeat(", ?", len(ids)-1)+`) AND `+handledWhere, args...)
}

func queryHandled(tx *store.Tx, tail string, args ...any) ([]HandledEvent, error) {
	rows, err := tx.Query(`SELECT `+handledCols+` FROM sources_runner_event e `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HandledEvent
	for rows.Next() {
		var (
			e             HandledEvent
			verified      int64
			keys          string
			occurred, rec int64
			list          string
		)
		if err := rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Subject, &e.Sender, &verified, &keys, &occurred, &rec, &list); err != nil {
			return nil, err
		}
		if keys != "" {
			if err := json.Unmarshal([]byte(keys), &e.CorrelationKeys); err != nil {
				return nil, fmt.Errorf("runner: event %s correlation_keys: %w", e.ID, err)
			}
		}
		e.ListID = strings.TrimSpace(list)
		e.SenderVerified = verified != 0
		e.OccurredAt, e.RecordedAt = time.Unix(0, occurred).UTC(), time.Unix(0, rec).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// seqSince is the first seq whose recording time is at or after from (one past the last seq when there is none): a
// binary search of point reads on the primary key, since the event table has no time index and recording times grow
// with seq.
func seqSince(tx *store.Tx, from int64) (int64, error) {
	var lo, hi int64
	if _, err := scanFound(tx, []any{&lo, &hi}, `SELECT COALESCE(MIN(seq), 0), COALESCE(MAX(seq), 0) + 1 FROM sources_runner_event`); err != nil {
		return 0, err
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		var seq, at int64
		found, err := scanFound(tx, []any{&seq, &at}, `SELECT seq, COALESCE(NULLIF(ingested_at, 0), occurred_at) FROM sources_runner_event
			WHERE seq >= ? ORDER BY seq LIMIT 1`, mid)
		if err != nil {
			return 0, err
		}
		if !found || at >= from {
			hi = mid
		} else {
			lo = seq + 1
		}
	}
	return lo, nil
}

func scanFound(tx *store.Tx, dst []any, q string, args ...any) (bool, error) {
	r, err := tx.Query(q, args...)
	if err != nil {
		return false, err
	}
	defer r.Close()
	if !r.Next() {
		return false, r.Err()
	}
	return true, r.Scan(dst...)
}
