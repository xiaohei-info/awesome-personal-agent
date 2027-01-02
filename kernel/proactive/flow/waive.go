package flow

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// Waivers (§7.3, Decision 167): a step that sends the work back records what holds it (state.held: its open blockers and
// failed obligations, by key). Only an answer to a question that named those keys under the chosen option waives them
// (state.waivers, with the decision.resolved event); the gates findings_clear and obligations_met then pass over exactly
// these keys. Once nothing holds the step any more and the work is still what it judged, the flow goes on along the
// step's advance instead of judging the same work again.

// Bounds of the keys in spec.flow (MaxSpecBytes): those held by one step, and those waived in one flow.
const (
	heldBytes       = 1536
	waivedBytes     = 2 << 10
	waivesTextBytes = 1000
	maxFailedIDs    = 100 // ObligationsVerdict.FailedIDs
)

// ChoiceWaive is the option of a flow_idle{unchanged} hand-back that waives what holds the step.
const ChoiceWaive = "waive"

// ReasonUnchanged is the flow_idle reason when a step sent the same plan revision back a second time.
const ReasonUnchanged = "unchanged"

func findingKey(step string, f Finding) string { return step + "/" + findingID(f) }

func obligationKey(step, id string) string { return step + "/obligation:" + id }

func keysLen(keys []string) int {
	n := 0
	for _, k := range keys {
		n += jsonLen(k)
	}
	return n
}

func (st *State) waived(key string) bool {
	return slices.ContainsFunc(st.Waivers, func(w Waiver) bool { return slices.Contains(w.Keys, key) })
}

func (st *State) waivedKeys() []string {
	var out []string
	for _, w := range st.Waivers {
		out = append(out, w.Keys...)
	}
	return out
}

// blockers are the blocking findings of a turn of step that are not waived.
func (st *State) blockers(step string, fs []Finding) []Finding {
	return slices.DeleteFunc(blockingFindings(fs), func(f Finding) bool { return st.waived(findingKey(step, f)) })
}

// obligationsMet is the gate obligations_met for a turn of step: every obligation answered well, and none failed but
// waived ones.
func (st *State) obligationsMet(step string, v *ObligationsVerdict) bool {
	return v != nil && (v.Met || v.Missing == 0 && v.Invalid == 0 && len(v.FailedIDs) == v.Failed &&
		!slices.ContainsFunc(v.FailedIDs, func(id string) bool { return !st.waived(obligationKey(step, id)) }))
}

// holding are the keys a turn of step holds the work back with: its blockers and failed obligations not waived. A step
// without pass gates judges nothing, and what a step with an outward effect reports open is work not done (a merge
// conflict): neither can be waived.
func (st *State) holding(step packs.Step, fs []Finding, failed []string) []string {
	if len(step.Pass) == 0 || len(step.Effects) > 0 {
		return nil
	}
	var out []string
	for _, f := range st.blockers(step.ID, fs) {
		out = append(out, findingKey(step.ID, f))
	}
	for _, id := range failed {
		if k := obligationKey(step.ID, id); !st.waived(k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// hold records what the turn just reported holds its step back with, or that it no longer holds it.
func (d *decider) hold(t *Turn, step packs.Step, res *Result) {
	st := d.st()
	if res.Conclusion == ResWait || res.Conclusion == ResFail {
		return
	}
	prev := st.Held
	if prev != nil && prev.Step == step.ID {
		st.Held = nil
	}
	var failed []string
	v := res.ObligationsVerdict
	if v != nil {
		failed = v.FailedIDs
	}
	keys := st.holding(step, res.Findings, failed)
	reads := slices.DeleteFunc(slices.Clone(step.Pass), func(g string) bool { return g != packs.GateFindingsClear && g != packs.GateObligationsMet })
	if len(keys) == 0 || (res.Conclusion == ResAdvance || res.Conclusion == ResDone) && len(d.failed(reads, res)) == 0 {
		return
	}
	h := &HeldState{Step: step.ID, Turn: t.ID, Verified: strings.TrimSpace(res.Verification) != "",
		Answered: v != nil && v.Missing == 0 && v.Invalid == 0 && len(v.FailedIDs) == v.Failed}
	if d.planned() {
		h.Rev = st.Plan.Rev
		h.Unchanged = prev != nil && prev.Step == step.ID && len(prev.Keys) > 0 && prev.Rev == h.Rev
	}
	left := heldBytes
	for _, k := range keys {
		if left -= jsonLen(k); left < 0 {
			h.More++
			continue
		}
		h.Keys = append(h.Keys, k)
	}
	st.Held = h
}

// waive applies the owner's answer that accepts blockers: they are recorded with the answer's event and no longer count
// as open. When nothing else holds the step and its result still stands (no work since: the turn that asked is the one
// that judged it, or the plan, which all work of a planned flow goes through, is at the same revision), the flow goes on
// along the step's advance; otherwise it goes on where it is and the step judges the work again.
func (d *decider) waive(w Waive, ev int64) {
	st := d.st()
	h := st.Held
	if h == nil { // what the question was about has changed since: the answer waives nothing
		return
	}
	for _, k := range w.Blockers {
		delete(st.Fingerprints, k)
	}
	st.Waivers = append(st.Waivers, Waiver{Keys: w.Blockers, Choice: w.Option, Event: ev, Turn: h.Turn})
	h.Keys = slices.DeleteFunc(h.Keys, st.waived)
	if len(h.Keys) > 0 || h.More > 0 {
		return
	}
	// What the step recorded holds in the generation the answer started, as a met obligation verdict does (newGen).
	if rv := st.Review; rv != nil && rv.ReviewedTurn == h.Turn {
		rv.Open, rv.Gen = 0, st.Gen
	}
	if h.Answered {
		st.Obligations = &ObligationsState{Gen: st.Gen, Turn: h.Turn, Met: true}
	}
	if !(st.Last != nil && st.Last.Turn == h.Turn || d.planned() && st.Plan.Rev == h.Rev) {
		return
	}
	step, _, ok := d.s.Graph.Step(h.Step)
	pass := slices.DeleteFunc(slices.Clone(step.Pass), func(g string) bool { return g == packs.GateHasVerification && h.Verified })
	if !ok || len(d.failed(pass, nil)) > 0 {
		return
	}
	h.Gen = st.Gen
	st.Gates = nil
	d.move(d.s.Graph.Next(h.Step, "advance"))
}

// handBackUnchanged asks the owner when a step sent the same plan revision back again: another round would judge the
// same work once more. The owner can waive what holds it here, whatever the turns asked.
func (d *decider) handBackUnchanged(h *HeldState) {
	var waives []Waive
	if h.More == 0 && keysLen(h.Keys)+keysLen(d.st().waivedKeys()) <= waivedBytes {
		waives = []Waive{{Option: ChoiceWaive, Blockers: slices.Clone(h.Keys)}}
	}
	params := map[string]string{"reason": ReasonUnchanged, "step": h.Step, "blockers": clipJSON(oneLine(strings.Join(h.Keys, ", ")), waivesTextBytes),
		"idle": strconv.Itoa(d.st().Idle)}
	if len(waives) > 0 {
		params["waivable"] = "1" // the question offers ChoiceWaive
	}
	d.handBack(domain.AskFlowIdle, params, waives...)
}

// waivesText names for the owner what each option waives (ask params.waives), cut at waivesTextBytes; the keys are whole
// in state.asked.waives.
func waivesText(dec *Decision) string {
	var out []string
	for _, w := range dec.Waives {
		for _, o := range dec.Options {
			if o.ID == w.Option {
				out = append(out, o.Label+": "+strings.Join(w.Blockers, ", "))
			}
		}
	}
	return clipJSON(oneLine(strings.Join(out, "; ")), waivesTextBytes)
}

// checkWaives checks a decision's waives against what holds the flow (§7.3): the keys recorded in state.held and those of
// the turn itself. A question about accepting the result while something holds it has to say what its options waive:
// otherwise the answer would change nothing and the same work would be sent back again.
func checkWaives(st *State, step packs.Step, r Result) error {
	if r.Conclusion != ResDecide || r.Decision == nil {
		return nil
	}
	var failed []string
	for _, o := range r.Obligations {
		if o.Status == ObligationFail {
			failed = append(failed, o.ID)
		}
	}
	open := st.holding(step, r.Findings, failed)
	if st.Held != nil {
		open = append(open, st.Held.Keys...)
	}
	if len(r.Decision.Waives) == 0 {
		if r.Decision.Class == domain.ClassAcceptResult && len(open) > 0 {
			return resultInvalid("decision.waives is required: these blockers hold the flow and accepting the result has to name the ones an option waives: " +
				clip(oneLine(strings.Join(open, ", ")), 1000))
		}
		return nil
	}
	total := keysLen(st.waivedKeys())
	for _, w := range r.Decision.Waives {
		total += keysLen(w.Blockers)
		for _, k := range w.Blockers {
			if !slices.Contains(open, k) {
				return resultInvalid("decision.waives: " + strconv.Quote(k) + " does not hold the flow; name keys the brief lists")
			}
		}
	}
	if total > waivedBytes {
		return resultInvalid(fmt.Sprintf("decision.waives: the keys waived in one flow take at most %d bytes", waivedBytes))
	}
	return nil
}
