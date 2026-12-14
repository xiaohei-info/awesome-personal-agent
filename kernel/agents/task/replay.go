package task

// Read-only replay spot check before a review change (review-eval pack, prompt replay-eval): the kernel picks the
// samples from the ledger (known misses and clean baselines of one project), creates a one-time brief item and launches
// the run through the one launch path (Launch). The run itself is told to stay read-only; the kernel writes nothing but
// the brief item.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const (
	replayPack         = "review-eval"
	replayTemplate     = "replay-eval"
	replayMax          = 20  // samples per group
	replayMaxPages     = 20  // index pages (of reviewEvalPage events) read looking for samples
	replayBodyClip     = 300 // runes of an incident's body in the material
	ReplayDefaultMiss  = 5
	ReplayDefaultClean = 3
)

// ReplayIn is one request: the project the samples come from, the executor to run it (empty: the usual pick), and how
// many missed and clean samples to take.
type ReplayIn struct {
	Project  string
	Executor string
	Limit    int // missed samples; 0 takes ReplayDefaultMiss
	Clean    int // clean baseline samples; 0 takes ReplayDefaultClean
}

// ReplayOut is what Replay hands back: the one-time brief item, the run (empty when none started) and the sample counts.
type ReplayOut struct {
	Item   string `json:"item"`
	Run    string `json:"run,omitempty"`
	Misses int    `json:"misses"`
	Clean  int    `json:"clean"`
}

type replayMiss struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Tags  []string `json:"tags"`
	Body  string   `json:"body,omitempty"`
}

type replayClean struct {
	Flow  string `json:"flow"`
	Title string `json:"title"`
}

// Replay picks the samples, creates the brief item and launches the run. It is an error to ask for no project, for more
// than replayMax samples of a group, or for a project without any missed sample (nothing to replay).
func (s *Service) Replay(ctx context.Context, in ReplayIn) (ReplayOut, error) {
	if in.Project == "" {
		return ReplayOut{}, invalid("project is required")
	}
	if in.Limit == 0 {
		in.Limit = ReplayDefaultMiss
	}
	if in.Clean == 0 {
		in.Clean = ReplayDefaultClean
	}
	if in.Limit < 0 || in.Limit > replayMax || in.Clean < 0 || in.Clean > replayMax {
		return ReplayOut{}, invalid(fmt.Sprintf("limit and clean must be between 1 and %d", replayMax))
	}
	var misses []replayMiss
	var clean []replayClean
	if err := s.o.Store.View(ctx, func(tx *store.Tx) (err error) {
		if misses, err = replayMisses(tx, in.Project, in.Limit); err != nil {
			return err
		}
		clean, err = replayCleans(tx, in.Project, in.Clean)
		return err
	}); err != nil {
		return ReplayOut{}, err
	}
	if len(misses) == 0 {
		return ReplayOut{}, invalid("the project has no missed sample (items tagged incident or review-miss)")
	}
	body, err := json.Marshal(map[string]any{"project": in.Project, "limit": in.Limit, "clean_limit": in.Clean, "misses": misses, "clean_baseline": clean})
	if err != nil {
		return ReplayOut{}, err
	}
	title := domain.T("评审回放抽检 ", "Review replay check ") + s.o.Now().Format("2006-01-02 15:04")
	b, _ := json.Marshal(map[string]any{"kind": domain.KindBrief, "title": title, "phase": domain.PhaseOpen, "project": in.Project,
		"assignee": systemPrincipal, "reason": "review-eval replay"})
	res, err := s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.create", Input: b})
	if err != nil {
		return ReplayOut{}, err
	}
	var ref struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Value, &ref); err != nil || ref.ID == "" {
		return ReplayOut{}, fmt.Errorf("task: item.create returned no id: %v", err)
	}
	out, err := s.Launch(ctx, Task{Selection: executors.Selection{Schedule: in.Executor, Runner: executors.RunnerTask}, Pack: replayPack, Template: replayTemplate,
		Target: ref.ID, Materials: []Material{{Name: "replay_samples", Body: string(body)}},
		Actor: domain.Actor{Type: domain.ActorAgent, Principal: "review-eval:replay", Via: domain.ViaWeb}})
	if err != nil { // not started: do not leave an empty one-time brief behind
		d, _ := json.Marshal(map[string]any{"id": ref.ID, "to": domain.PhaseDropped, "reason": "review-eval replay not started"})
		_, _ = s.o.Exec.Do(ctx, command.Request{Identity: system, Command: "item.transition", Input: d})
	}
	return ReplayOut{Item: ref.ID, Run: out.Run, Misses: len(misses), Clean: len(clean)}, err
}

// newestFirst reads events of typ from the newest on through eventlog_event_type, a bounded number of pages, until each returns false.
func newestFirst(tx *store.Tx, typ string, each func(e domain.Event) (stop bool)) error {
	var before int64
	for range replayMaxPages {
		es, err := eventlog.QueryBefore(tx, eventlog.Filter{Type: typ}, before, reviewEvalPage)
		if err != nil || len(es) == 0 {
			return err
		}
		for _, e := range es {
			before = e.Event.Seq
			if e.Tombstone || e.Event.Imported != "" {
				continue
			}
			if each(e.Event) {
				return nil
			}
		}
	}
	return nil
}

func replayMisses(tx *store.Tx, project string, limit int) ([]replayMiss, error) {
	out := []replayMiss{}
	err := newestFirst(tx, domain.EvItemCreated, func(e domain.Event) bool {
		var p struct {
			Item struct {
				ID, Title, Body, Project string
				Tags                     []string
			}
		}
		if json.Unmarshal(e.Payload, &p) != nil || p.Item.Project != project || !hasMissTag(p.Item.Tags) {
			return false
		}
		body := []rune(p.Item.Body)
		out = append(out, replayMiss{ID: p.Item.ID, Title: p.Item.Title, Tags: p.Item.Tags, Body: string(body[:min(len(body), replayBodyClip)])})
		return len(out) >= limit
	})
	return out, err
}

func hasMissTag(tags []string) bool {
	for _, t := range tags {
		if t == "incident" || t == "review-miss" {
			return true
		}
	}
	return false
}

// replayCleans takes flows of the project that ended done and never rolled back.
func replayCleans(tx *store.Tx, project string, limit int) ([]replayClean, error) {
	out := []replayClean{}
	var failed error
	err := newestFirst(tx, domain.EvFlowFinished, func(e domain.Event) bool {
		fi, err := items.Get(tx, e.Object)
		if err != nil || fi.Project != project || fi.Phase != domain.PhaseDone {
			return false
		}
		es, err := eventlog.ReadObjectLive(tx, e.Object)
		if err != nil {
			failed = err
			return true
		}
		for _, x := range es {
			var p struct{ Step string }
			if x.Event.Type == domain.EvFlowTurnStarted && json.Unmarshal(x.Event.Payload, &p) == nil && strings.EqualFold(p.Step, "rollback") {
				return false
			}
		}
		out = append(out, replayClean{Flow: fi.ID, Title: fi.Title})
		return len(out) >= limit
	})
	if err == nil {
		err = failed
	}
	return out, err
}
