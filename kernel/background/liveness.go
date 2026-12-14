package background

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Liveness states returned by GET /runs/liveness (DESIGN §5.3).
const (
	LivenessFresh       = "fresh"
	LivenessStale       = "stale"
	LivenessPending     = "pending"
	LivenessUnsupported = "unsupported"
	LivenessUnreachable = "unreachable"
)

const (
	defaultLivenessTTL          = 45 * time.Second
	defaultLivenessSweepAge     = 10 * time.Minute
	defaultLivenessWaitBudget   = 4 * time.Second
	defaultLivenessProbeTimeout = 10 * time.Second
	defaultLivenessConcurrency  = 4
)

// Liveness is the on-demand activity snapshot for one running Agent run (memory only, never persisted).
type Liveness struct {
	State      string     `json:"state"`
	ActivityAt *time.Time `json:"last_activity_at,omitempty"`
	Action     string     `json:"last_action,omitempty"`
	ProbedAt   *time.Time `json:"probed_at,omitempty"`
	Silent     bool       `json:"silent,omitempty"`
}

// LivenessReport is the response payload of GET /runs/liveness.
type LivenessReport struct {
	SilentAfterSec int                 `json:"silent_after_sec"`
	Runs           map[string]Liveness `json:"runs"`
}

// LivenessProber is the outcall probe for one run (*proc.Dispatcher satisfies it).
type LivenessProber interface {
	ProbeLiveness(ctx context.Context, id string) (proc.LivenessResult, error)
}

// LivenessOptions configures an in-memory LivenessCache.
type LivenessOptions struct {
	Store               *store.Store
	Prober              LivenessProber
	FallbackSilentAfter time.Duration
	Now                 func() time.Time
	TTL                 time.Duration
	SweepAge            time.Duration
	WaitBudget          time.Duration
	ProbeTimeout        time.Duration
	MaxConcurrent       int
	BaseCtx             context.Context
}

type livenessEntry struct {
	probedAt   time.Time
	lastAccess time.Time
	value      proc.LivenessResult
	valueAt    time.Time
	hasValue   bool
	err        error
	inflight   chan struct{}
}

// LivenessCache serves on-demand run activity probes with a short in-memory TTL, per-run in-flight
// deduplication, and bounded global concurrency. It writes nothing to the ledger and triggers no events.
type LivenessCache struct {
	st           *store.Store
	prober       LivenessProber
	fallback     time.Duration
	now          func() time.Time
	ttl          time.Duration
	sweepAge     time.Duration
	waitBudget   time.Duration
	probeTimeout time.Duration
	baseCtx      context.Context
	sem          chan struct{}

	mu      sync.Mutex
	entries map[string]*livenessEntry
}

// NewLiveness constructs a LivenessCache with defaults from §13.6 (TTL 45s, 4 concurrent probes, 4s wait budget).
func NewLiveness(o LivenessOptions) *LivenessCache {
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.TTL <= 0 {
		o.TTL = defaultLivenessTTL
	}
	if o.SweepAge <= 0 {
		o.SweepAge = defaultLivenessSweepAge
	}
	if o.WaitBudget <= 0 {
		o.WaitBudget = defaultLivenessWaitBudget
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = defaultLivenessProbeTimeout
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = defaultLivenessConcurrency
	}
	if o.BaseCtx == nil {
		o.BaseCtx = context.Background()
	}
	return &LivenessCache{
		st:           o.Store,
		prober:       o.Prober,
		fallback:     o.FallbackSilentAfter,
		now:          o.Now,
		ttl:          o.TTL,
		sweepAge:     o.SweepAge,
		waitBudget:   o.WaitBudget,
		probeTimeout: o.ProbeTimeout,
		baseCtx:      o.BaseCtx,
		sem:          make(chan struct{}, o.MaxConcurrent),
		entries:      map[string]*livenessEntry{},
	}
}

// Query returns liveness for the requested run ids, waiting at most WaitBudget for in-flight probes.
// Unknown, ended, or non-probing runs are reported as unsupported without making an outcall.
func (c *LivenessCache) Query(ctx context.Context, ids []string) (LivenessReport, error) {
	unique := dedupIDs(ids)
	out := LivenessReport{Runs: make(map[string]Liveness, len(unique))}

	var (
		threshold time.Duration
		probeable []string
		ended     []string
	)
	if err := c.st.View(ctx, func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		threshold = pol.RunSilentAfter(c.fallback)
		for _, id := range unique {
			rec, err := proc.Get(tx, id)
			if isNotFound(err) {
				out.Runs[id] = Liveness{State: LivenessUnsupported}
				ended = append(ended, id)
				continue
			}
			if err != nil {
				return err
			}
			in := rec.Spec.Inspect
			if rec.Run.State != domain.RunRunning || in == nil || len(in.Command) == 0 || in.LastActivityAt == "" {
				out.Runs[id] = Liveness{State: LivenessUnsupported}
				ended = append(ended, id)
				continue
			}
			probeable = append(probeable, id)
		}
		return nil
	}); err != nil {
		return LivenessReport{}, err
	}
	out.SilentAfterSec = int(threshold / time.Second)

	type pendingWait struct {
		id string
		e  *livenessEntry
		ch chan struct{}
	}
	var waits []pendingWait

	now := c.now().UTC()
	c.mu.Lock()
	for _, id := range ended {
		if e, ok := c.entries[id]; ok && e.inflight == nil {
			delete(c.entries, id)
		}
	}
	for id, e := range c.entries {
		if e.inflight == nil && now.Sub(e.lastAccess) > c.sweepAge {
			delete(c.entries, id)
		}
	}
	for _, id := range probeable {
		if c.prober == nil {
			out.Runs[id] = Liveness{State: LivenessUnsupported}
			continue
		}
		e := c.entries[id]
		if e != nil {
			e.lastAccess = now
		}
		if e != nil && e.inflight == nil && !e.probedAt.IsZero() && now.Sub(e.probedAt) < c.ttl {
			out.Runs[id] = snapshot(e, now, threshold)
			continue
		}
		if e == nil {
			e = &livenessEntry{lastAccess: now}
			c.entries[id] = e
		}
		if e.inflight == nil {
			ch := make(chan struct{})
			e.inflight = ch
			go c.probe(id, e, ch)
		}
		waits = append(waits, pendingWait{id: id, e: e, ch: e.inflight})
	}
	c.mu.Unlock()

	if len(waits) > 0 {
		timer := time.NewTimer(c.waitBudget)
		defer timer.Stop()
	waitLoop:
		for _, w := range waits {
			select {
			case <-w.ch:
			case <-timer.C:
				break waitLoop
			case <-ctx.Done():
				break waitLoop
			}
		}
		now = c.now().UTC()
		c.mu.Lock()
		for _, w := range waits {
			out.Runs[w.id] = snapshot(w.e, now, threshold)
		}
		c.mu.Unlock()
	}
	return out, nil
}

func (c *LivenessCache) probe(id string, e *livenessEntry, ch chan struct{}) {
	probeCtx, cancel := context.WithTimeout(c.baseCtx, c.probeTimeout)
	defer cancel()

	var (
		res proc.LivenessResult
		err error
	)
	select {
	case c.sem <- struct{}{}:
		res, err = c.prober.ProbeLiveness(probeCtx, id)
		<-c.sem
	case <-probeCtx.Done():
		err = probeCtx.Err()
	}

	now := c.now().UTC()
	c.mu.Lock()
	e.probedAt = now
	e.lastAccess = now
	if err == nil {
		e.value = res
		e.hasValue = true
		e.valueAt = now
		e.err = nil
	} else {
		e.err = err
	}
	e.inflight = nil
	c.mu.Unlock()
	close(ch)
}

func snapshot(e *livenessEntry, now time.Time, threshold time.Duration) Liveness {
	if e.inflight != nil {
		if e.hasValue {
			return staleOf(e, now, threshold)
		}
		return Liveness{State: LivenessPending}
	}
	if e.err != nil {
		if e.hasValue {
			return staleOf(e, now, threshold)
		}
		if errors.Is(e.err, proc.ErrNoProbe) {
			return Liveness{State: LivenessUnsupported}
		}
		t := e.probedAt
		return Liveness{State: LivenessUnreachable, ProbedAt: &t}
	}
	if !e.hasValue {
		return Liveness{State: LivenessPending}
	}
	t := e.valueAt
	return Liveness{
		State:      LivenessFresh,
		ActivityAt: copyTime(e.value.ActivityAt),
		Action:     e.value.Action,
		ProbedAt:   &t,
		Silent:     isSilent(e.value.ActivityAt, now, threshold),
	}
}

func staleOf(e *livenessEntry, now time.Time, threshold time.Duration) Liveness {
	t := e.valueAt
	return Liveness{
		State:      LivenessStale,
		ActivityAt: copyTime(e.value.ActivityAt),
		Action:     e.value.Action,
		ProbedAt:   &t,
		Silent:     isSilent(e.value.ActivityAt, now, threshold),
	}
}

func isSilent(activityAt *time.Time, now time.Time, threshold time.Duration) bool {
	return activityAt != nil && threshold > 0 && now.Sub(*activityAt) > threshold
}

func copyTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func isNotFound(err error) bool {
	if errors.Is(err, proc.ErrNoSuchRun) {
		return true
	}
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}

func dedupIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
