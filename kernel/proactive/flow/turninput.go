package flow

import (
	"encoding/json"
	"slices"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Bounds of turn-input.json results (§4.3 of the flow delivery design).
const (
	turnInputSteps    = 16 // steps listed in results, the most recently reported first
	turnInputEvidence = 10 // evidence entries kept per step
)

// TurnInput is turn-input.json, the structured input of a turn written to its run directory ({turn_input}). The flow
// engine fills what the flow knows; background.StartTurn adds deadline, repo, checkout and base_branch, the values the
// run resolves (the same as the placeholders). V is 1, 2 when FlowBase is set, or 3 when FlowBases is: a program that does
// not know the field must refuse the input, not merge into the default branch.
type TurnInput struct {
	V           int    `json:"v"`
	Flow        string `json:"flow"` // the root of the turn: the parent flow of a unit, else the flow itself
	Item        string `json:"item"` // the flow item the turn belongs to ({item_id})
	Turn        string `json:"turn"`
	Step        string `json:"step"`
	Role        string `json:"role"`
	Gen         int    `json:"gen"`
	Integration string `json:"integration"`
	// FlowBase is the flow's base branch: in the unit's repository for a unit turn, in the project's only one otherwise;
	// empty is the default branch. FlowBases replaces it in the flow's own turns when the project has several repositories:
	// one entry for each of Repos and of the project's repositories, empty for the default branch.
	FlowBase  string                     `json:"flow_base"`
	FlowBases map[string]string          `json:"flow_bases,omitempty"`
	Repos     []string                   `json:"repos"`
	Unit      *TurnInputUnit             `json:"unit,omitempty"`
	Results   map[string]TurnInputResult `json:"results"`
}

// TurnInputUnit is the generic top-level fields of the unit a unit turn delivers; its contract is not passed on.
type TurnInputUnit struct {
	ID      string   `json:"id"`
	Repo    string   `json:"repo"`
	Outputs []string `json:"outputs"`
	Scope   []string `json:"scope"`
}

// TurnInputResult is the latest result of one step, verbatim: the kernel does not parse it.
type TurnInputResult struct {
	Conclusion     Conclusion `json:"conclusion"`
	Verification   string     `json:"verification,omitempty"`
	Evidence       []string   `json:"evidence,omitempty"`
	ReviewedCommit string     `json:"reviewed_commit,omitempty"`
}

// turnInput assembles turn-input.json of turn t of flow, and the repository the turn works in (TurnStart.Repo): a unit's
// own repository for a unit turn, empty (the project's first repository) for the flow's own turns. project are the
// repositories of the flow's project.
func turnInput(tx *store.Tx, flow domain.Item, sp Spec, project []string, turn string, t *Turn) (json.RawMessage, string, error) {
	in := TurnInput{V: 1, Flow: flow.ID, Item: flow.ID, Turn: turn, Step: t.Step, Role: t.Role, Gen: t.Gen, Integration: sp.Integration, Repos: []string{}}
	if sp.ParentFlow != "" {
		in.Flow = sp.ParentFlow
	}
	repo := ""
	if us, ok := unitSpecOf(flow); ok {
		repo = us.Repo
		in.Unit = &TurnInputUnit{ID: us.ID, Repo: us.Repo, Outputs: nonNil(us.Outputs), Scope: nonNil(us.Scope)}
		if repo != "" {
			in.Repos = []string{repo}
		}
	} else {
		units, err := unitFacts(tx, flow.ID)
		if err != nil {
			return nil, "", err
		}
		for _, u := range units { // the repositories of the units still alive, in submission order
			if u.State != UnitDropped && u.State != UnitSkipped && u.Repo != "" && !slices.Contains(in.Repos, u.Repo) {
				in.Repos = append(in.Repos, u.Repo)
			}
		}
	}
	if in.FlowBase = sp.BaseOf(repo); in.FlowBase != "" {
		in.V = 2
	} else if in.Unit == nil && len(sp.Bases) > 0 {
		in.V, in.FlowBases = 3, sp.basesOf(append(slices.Clone(project), in.Repos...))
	}
	turns, err := items.TurnsOf(tx, flow.ID)
	if err != nil {
		return nil, "", err
	}
	carried := ""
	if h := sp.State.Held; h != nil && h.Gen == t.Gen {
		carried = h.Turn
	}
	in.Results = latestResults(turns, t.Gen, carried)
	raw, err := json.Marshal(in)
	return raw, repo, err
}

// latestResults is the latest result of each step among the turns of generation gen and the turn carried into it (the
// one whose result waivers let the flow go on with, "" for none: the merge checks the commit it verified), for the
// turnInputSteps steps reported most recently, each with at most turnInputEvidence evidence entries.
func latestResults(turns []domain.Item, gen int, carried string) map[string]TurnInputResult {
	type latest struct {
		no  int
		res *Result
	}
	by := map[string]latest{}
	for _, it := range turns {
		ts, res, ok := turnOf(it)
		if !ok || res == nil || ts.Gen != gen && (carried == "" || it.ID != carried) || ts.Step == "" {
			continue
		}
		if l, seen := by[ts.Step]; !seen || ts.No > l.no {
			by[ts.Step] = latest{ts.No, res}
		}
	}
	steps := make([]string, 0, len(by))
	for s := range by {
		steps = append(steps, s)
	}
	slices.SortFunc(steps, func(a, b string) int { return by[b].no - by[a].no })
	out := make(map[string]TurnInputResult, min(len(steps), turnInputSteps))
	for _, s := range steps[:min(len(steps), turnInputSteps)] {
		r := by[s].res
		out[s] = TurnInputResult{Conclusion: r.Conclusion, Verification: r.Verification, Evidence: r.Evidence[:min(len(r.Evidence), turnInputEvidence)],
			ReviewedCommit: r.ReviewedCommit}
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
