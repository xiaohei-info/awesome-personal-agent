package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Starter queues a turn's run through the one launch path of background runs (background.Service.StartTurn).
type Starter interface {
	StartTurn(tx *store.Tx, now time.Time, t background.TurnStart) (background.StartedTurn, error)
	// TurnRefusal is why an executor could not take a turn of runner with cwdMode in project now, nil when it can (the
	// check StartTurn makes): a role's pool passes over the executors it refuses.
	TurnRefusal(tx *store.Tx, pol policy.Policy, executor, runner, cwdMode string, project *domain.Project) (*background.TurnRefused, error)
}

// PackSource gives the loaded packs (the flow pack's templates, the playbooks and their step briefs).
type PackSource interface {
	Get(name string) (*packs.Pack, bool)
	List() []*packs.Pack
}

// OwnerAct reports whether a source event was done by the owner's account: a verified sender among the owner's
// identifiers on its source (§9.1, §9.3). Nil means unknown, which never counts as the owner.
type OwnerAct func(tx *store.Tx, ev domain.SourceEvent) bool

// Options configures the flow engine. Store, Exec and Starter are required.
type Options struct {
	Store   *store.Store
	Exec    *command.Executor
	Starter Starter
	Packs   PackSource
	Owner   string
	OwnerOf OwnerAct
	// Branch looks a branch up in a repository's remote (§7.3, the base branch of a flow): it runs a program, so it is
	// called outside transactions only. An error wrapping ErrRemoteUnreadable leaves the check to the executor. Required by
	// ResolveBases only.
	Branch func(ctx context.Context, repo, branch string) (exists, isDefault bool, err error)
	// Blobs is the content-addressed blob directory where turn results keep their plans (§7.3).
	Blobs   string
	Now     func() time.Time
	OnError func(error)
}

// Service is the flow engine. Sync, Scan and the commands may be called concurrently: every write goes through the
// single write channel of the store, and Sync runs one batch at a time.
type Service struct {
	o      Options
	nudge  chan struct{}
	syncMu chanMutex
}

// chanMutex serializes Sync without blocking the commit hook.
type chanMutex chan struct{}

func (m chanMutex) lock()   { m <- struct{}{} }
func (m chanMutex) unlock() { <-m }

// New returns the flow engine.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Exec == nil || o.Starter == nil {
		return nil, errors.New("flow: Store, Exec and Starter are required")
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.Owner == "" {
		o.Owner = "owner"
	}
	return &Service{o: o, nudge: make(chan struct{}, 1), syncMu: make(chanMutex, 1)}, nil
}

// system is the flow engine's kernel identity: flow.step, the timer and the migration act as it.
var system = command.Trusted{Actor: domain.Actor{Type: domain.ActorSystem, Principal: Principal, Via: domain.ViaClock}, Level: authz.LevelDelegate}

// Principal is the flow engine's actor principal.
const Principal = "kernel:flow"

func (s *Service) fail(err error) {
	if err != nil && s.o.OnError != nil {
		s.o.OnError(err)
	}
}

// specOf reads spec.flow of an item; ok is false when the item is not a flow.
func specOf(it domain.Item) (Spec, bool) {
	var w struct {
		Flow *Spec `json:"flow"`
	}
	if len(bytes.TrimSpace(it.Spec)) == 0 || json.Unmarshal(it.Spec, &w) != nil || w.Flow == nil || w.Flow.Driver == "" {
		return Spec{}, false
	}
	return *w.Flow, true
}

// withSpec writes spec.flow into an item's spec, keeping its other keys.
func withSpec(raw json.RawMessage, key string, v any) (json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		if m == nil {
			m = map[string]json.RawMessage{}
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	m[key] = b
	return json.Marshal(m)
}

// TurnSpec is spec.turn of a turn item (written by the flow engine).
type TurnSpec struct {
	Flow        string          `json:"flow"`
	No          int             `json:"no"`
	Gen         int             `json:"gen"`
	Step        string          `json:"step"`
	Role        string          `json:"role,omitempty"`
	Executor    string          `json:"executor"`
	Runner      string          `json:"runner"`
	Launch      string          `json:"launch,omitempty"`
	Supplement  bool            `json:"supplement,omitempty"`
	Retries     int             `json:"retries,omitempty"`
	Key         string          `json:"key"`
	Obligations *ObligationsRef `json:"obligations,omitempty"`
	// Handles are the parked reports an increment turn names (G2): a revision it reports handles them.
	Handles []Handle `json:"handles,omitempty"`
}

func turnOf(it domain.Item) (TurnSpec, *Result, bool) {
	var w struct {
		Turn   *TurnSpec `json:"turn"`
		Result *Result   `json:"result"`
	}
	if it.Kind != domain.KindFlowTurn || json.Unmarshal(it.Spec, &w) != nil || w.Turn == nil {
		return TurnSpec{}, nil, false
	}
	return *w.Turn, w.Result, true
}

// Register registers the flow commands on the executor.
func (s *Service) Register() error {
	for _, sp := range []command.Spec{s.start(), s.report(), s.turnEnded(), s.permit(), s.control("flow.pause", "pause"),
		s.control("flow.resume", "resume"), s.control("flow.stop", "stop"), s.budget(), s.failover(), s.roles(), s.amend(), s.stepSpec(), s.migrateSpec(), s.migratePlanSpec(), s.trainSpec()} {
		if err := s.o.Exec.Register(sp); err != nil {
			return err
		}
	}
	return nil
}

// Attach wakes Sync after every commit without blocking the committing caller: the hook only drops a token in a
// one-slot channel; Run consumes it.
func (s *Service) Attach() {
	s.o.Exec.OnCommit(func(command.Commit) { s.Nudge() })
}

// Nudge asks Run for one more Sync (events written outside the command model: run settlements, timers).
func (s *Service) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// Run serves nudges until ctx ends: one Sync at a time.
func (s *Service) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.nudge:
			if err := s.Sync(ctx); err != nil && ctx.Err() == nil { // shutting down cancels a Sync in progress: not an error
				s.fail(err)
			}
		}
	}
}
