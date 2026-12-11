package runner

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CmdPull pulls one source now, outside its schedule (§9.2): the calendar page's "Refresh" and the sources page use it.
const CmdPull = "source.pull"

// EvPullRequested is an internal audit record (not in the stable event table): payload {"run"}.
const EvPullRequested = "source.pull_requested"

// PullResult says which run was queued; Already is true when the source already had a queued or running pull, which
// then counts as the refresh (nothing new is queued and no event is recorded).
type PullResult struct {
	Source  string `json:"source"`
	Run     string `json:"run,omitempty"`
	Already bool   `json:"already,omitempty"`
}

type pullInput struct {
	ID string `json:"id"`
}

func pullSpec(r *Runner) command.Spec {
	return command.Spec{Name: CmdPull, Action: authz.ActionManageSource, Group: authz.GroupSourceEvents, Page: "/sources",
		Object: func(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
			p, err := decodePull(in)
			return authz.Object{ID: p.ID}, err
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			p, err := decodePull(in)
			if err != nil {
				return err
			}
			_, err = pullable(tx, p.ID)
			return err
		},
		Apply: r.applyPull}
}

func decodePull(in json.RawMessage) (pullInput, error) {
	var p pullInput
	d := json.NewDecoder(bytes.NewReader(in))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, domain.NewError(domain.CodeInvalidRequest, "bad input: "+err.Error(), "fix the request and retry")
	}
	return p, nil
}

// pullable returns the source if it can be pulled now: a pull or script source that is enabled.
func pullable(tx *store.Tx, id string) (domain.Source, error) {
	s, err := registry.Get(tx, id)
	if err != nil {
		return s, err
	}
	if s.Type != domain.SourcePull && s.Type != domain.SourceScript {
		return s, domain.NewError(domain.CodeInvalidRequest, "only pull and script sources are pulled; "+id+" receives pushes", "nothing to refresh")
	}
	if !s.Enabled {
		return s, domain.NewError(domain.CodeConflict, "source "+id+" is disabled", "enable it first")
	}
	return s, nil
}

func (r *Runner) applyPull(c *command.Ctx) (any, error) {
	p, err := decodePull(c.Input)
	if err != nil {
		return nil, err
	}
	src, err := pullable(c.Tx, p.ID)
	if err != nil {
		return nil, err
	}
	st, err := StatsOf(src)
	if err != nil {
		return nil, err
	}
	now := r.o.Now()
	run, spec, err := r.pullPlan(c.Tx, src, st, now)
	if err != nil {
		return nil, err
	}
	_, err = proc.Enqueue(c.Tx, proc.Request{Run: run, Spec: spec}, now)
	var de *domain.Error
	if errors.As(err, &de) && de.Code == domain.CodeConflict {
		return PullResult{Source: src.ID, Already: true}, nil
	}
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]string{"run": run.ID})
	if err != nil {
		return nil, err
	}
	if _, err := c.Emit(domain.Event{Type: EvPullRequested, Object: src.ID, Payload: payload}); err != nil {
		return nil, err
	}
	r.dirty.Store(true) // dispatched on the next clock tick
	return PullResult{Source: src.ID, Run: run.ID}, nil
}
