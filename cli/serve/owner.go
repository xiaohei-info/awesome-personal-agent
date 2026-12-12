package serve

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	sregistry "github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	srcdecl "github.com/xiaohei-info/awesome-personal-agent/sources"
)

const (
	// identityTTL is how long an identity-mode answer is used before it is asked again: the account behind a source's
	// credentials can change without its registration changing.
	identityTTL = time.Hour
	// identityRetry is how soon a failed identity run is tried again.
	identityRetry = 10 * time.Minute
	// identityWait bounds one refresh, queueing included.
	identityWait = 2 * time.Minute
)

// ownerAccounts knows the owner's account on each source whose declaration says sender.self: identity (§9.1, §9.2):
// the answer of the program's identity mode, kept in memory only. It tells the owner's own acts apart (from_owner,
// the source fact check) and never goes into prompts, which read ownerIDs alone.
//
// Lookups never wait: they run inside ledger transactions, so a missing, outdated or expired answer starts a
// refresh in the background and the lookup goes on with what is known. An answer belongs to the registration it was
// given for (command, credentials path and config); after any of them changes it is not used until asked again.
type ownerAccounts struct {
	st    *store.Store
	fetch func(ctx context.Context, s domain.Source) (string, error) // the identity mode, through the outcall invoker

	mu       sync.Mutex
	ctx      context.Context  // set by run; refreshes start only after the loops do
	now      func() time.Time // clock.Now unless a test sets it
	known    map[string]ownerAccount
	latest   map[string]domain.Source // the newest registration seen per source; refreshes for older ones are dropped
	inflight map[string]bool
	wg       sync.WaitGroup
}

type ownerAccount struct {
	key    string    // identityKey of the registration the answer was given for
	sender string    // the owner's account; "" while none is known
	next   time.Time // when to ask again
}

// selfIdentity reports whether the source's program declares identity mode and can be run for it.
func selfIdentity(s domain.Source) bool {
	if s.Command == "" {
		return false
	}
	d, ok := srcdecl.Find(sourceDecls, string(s.Type), s.Command, s.SourceKind)
	return ok && d.Sender.Self == "identity"
}

// identityKey is what an identity-mode answer depends on: the program reads the same stdin as a pull.
func identityKey(s domain.Source) string {
	return s.Command + "\x00" + s.CredentialsPath + "\x00" + string(s.Config)
}

// run lets refreshes start under ctx and refreshes every enabled source that needs it; it does not wait for them.
func (o *ownerAccounts) run(ctx context.Context) {
	o.mu.Lock()
	o.ctx = ctx
	o.mu.Unlock()
	o.warm()
}

// wait stops new refreshes and blocks until those in flight have returned.
func (o *ownerAccounts) wait() {
	o.mu.Lock()
	o.ctx = nil
	o.mu.Unlock()
	o.wg.Wait()
}

// warm looks up every enabled source declaring identity mode, which refreshes the missing, outdated and expired answers.
func (o *ownerAccounts) warm() {
	o.mu.Lock()
	ctx := o.ctx
	o.mu.Unlock()
	if ctx == nil {
		return
	}
	var srcs []domain.Source
	if err := o.st.View(ctx, func(tx *store.Tx) (err error) { srcs, err = sregistry.List(tx); return }); err != nil {
		if ctx.Err() == nil {
			slog.Error("owner identity refresh", "err", err)
		}
		return
	}
	for _, s := range srcs {
		if s.Enabled {
			o.account(s)
		}
	}
}

// onCommit refreshes after a source is registered, changed or enabled, so the next pull already finds the answer.
func (o *ownerAccounts) onCommit(c command.Commit) {
	switch c.Command {
	case sregistry.CmdRegister, sregistry.CmdUpdate, sregistry.CmdRegisterExec, sregistry.CmdUpdateExec, sregistry.CmdSetEnabled,
		runner.CmdTargetExclude: // writes the source's configuration
		o.mu.Lock()
		ok := o.ctx != nil
		if ok {
			o.wg.Add(1)
		}
		o.mu.Unlock()
		if ok {
			go func() { defer o.wg.Done(); o.warm() }() // commit consumers run synchronously; the read does not hold them
		}
	}
}

// account is the owner's account on s as identity mode last reported it for this registration, or "".
func (o *ownerAccounts) account(s domain.Source) string {
	if !selfIdentity(s) {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.see(s)
	return o.lookup(s)
}

// see records s as the newest registration of its source; an answer for any other registration is not kept.
// Callers hold o.mu.
func (o *ownerAccounts) see(s domain.Source) {
	if o.latest == nil {
		o.latest = map[string]domain.Source{}
	}
	o.latest[s.ID] = s
}

// lookup returns the known answer for s's registration and starts a refresh when it is missing, outdated or expired
// and none is in flight for the source. Callers hold o.mu.
func (o *ownerAccounts) lookup(s domain.Source) string {
	key := identityKey(s)
	a, ok := o.known[s.ID]
	if ok && a.key != key {
		a, ok = ownerAccount{}, false
	}
	if (!ok || !o.clock().Before(a.next)) && o.ctx != nil && !o.inflight[s.ID] {
		if o.inflight == nil {
			o.inflight = map[string]bool{}
		}
		o.inflight[s.ID] = true
		o.wg.Add(1)
		go o.refresh(o.ctx, s, key)
	}
	return a.sender
}

func (o *ownerAccounts) refresh(ctx context.Context, s domain.Source, key string) {
	defer o.wg.Done()
	rctx, cancel := context.WithTimeout(ctx, identityWait)
	who, err := o.fetch(rctx, s)
	cancel()
	if err != nil && ctx.Err() == nil { // a timeout of this refresh is worth a warning; shutting down is not
		slog.Warn("owner identity", "source", s.ID, "err", err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.inflight, s.ID)
	if latest := o.latest[s.ID]; identityKey(latest) != key {
		// The registration changed while the program was asked: the answer belongs to the old one and is dropped;
		// the newest registration is asked unless it already has an answer (the self-sender route may have got one).
		o.lookup(latest)
		return
	}
	if err != nil {
		a := o.known[s.ID]
		if a.key != key {
			a = ownerAccount{key: key}
		}
		a.next = o.clock().Add(identityRetry) // a known answer stays in use through a failed retry
		o.set(s.ID, a)
		return
	}
	o.set(s.ID, ownerAccount{key: key, sender: who, next: o.clock().Add(identityTTL)})
}

// learned records an answer the owner's own identity request (the self-sender route) just got.
func (o *ownerAccounts) learned(s domain.Source, who string) {
	if !selfIdentity(s) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.see(s)
	o.set(s.ID, ownerAccount{key: identityKey(s), sender: who, next: o.clock().Add(identityTTL)})
}

func (o *ownerAccounts) clock() time.Time {
	if o.now != nil {
		return o.now()
	}
	return clock.Now()
}

func (o *ownerAccounts) set(id string, a ownerAccount) {
	if o.known == nil {
		o.known = map[string]ownerAccount{}
	}
	o.known[id] = a
}

// selfSender is the self-sender route's identity request: it also keeps the answer.
func (o *ownerAccounts) selfSender(ctx context.Context, s domain.Source) (string, error) {
	who, err := o.fetch(ctx, s)
	if err == nil {
		o.learned(s, who)
	}
	return who, err
}

// selfIDs is the owner's account on s from identity mode, for matching only (inbound from_owner).
func (o *ownerAccounts) selfIDs(s domain.Source) []string {
	if who := o.account(s); who != "" {
		return []string{who}
	}
	return nil
}

// ownerAct reports whether a source event was done by the owner's account (§9.1, §9.3): a verified sender among the
// owner's identifiers on its registration (owner_fields) or the account its program reports in identity mode. The
// flow engine's fact check reads it; source rules' from_owner decide the same way in the inbound pipeline.
func (o *ownerAccounts) ownerAct(tx *store.Tx, ev domain.SourceEvent) bool {
	if !ev.SenderVerified || ev.Sender == "" {
		return false
	}
	src, err := sregistry.Get(tx, ev.SourceID)
	return err == nil && (slices.Contains(ownerIDs(src), ev.Sender) || o.account(src) == ev.Sender)
}
