package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ReasonObligationUnknown is the conflict reason (exit code 6) when flow.report includes an obligation id
// that was not derived for the turn (N3, §3.6, §5.3).
const ReasonObligationUnknown = "obligation_unknown"

// reportedObligations is the obligations summary attached to flow.turn_reported's payload (§5.5).
type reportedObligations struct {
	Total int  `json:"total"`
	Pass  int  `json:"pass"`
	Fail  int  `json:"fail"`
	NA    int  `json:"na"`
	Met   bool `json:"met"`
}

// TurnObligationsView is the kernel read model for a turn's derived obligations, reported answers and verdict,
// exposed for HTTP/CLI read surfaces (WU15).
type TurnObligationsView struct {
	Turn        string              `json:"turn"`
	Flow        string              `json:"flow"`
	Step        string              `json:"step"`
	Ref         *ObligationsRef     `json:"ref,omitempty"`
	Obligations []DerivedObligation `json:"obligations"`
	Answers     []ObligationAnswer  `json:"answers,omitempty"`
	Verdict     *ObligationsVerdict `json:"verdict,omitempty"`
}

// deriveObligations deterministically derives the turn's obligations in static -> each order, deduplicated by id
// and capped at MaxObligations (N3, §3.6). declared is false when the step declares no obligations.
func (s *Service) deriveObligations(tx *store.Tx, flow domain.Item, sp Spec, step packs.Step) ([]DerivedObligation, bool, error) {
	if sp.Driver != DriverPlaybook || step.Obligations == nil {
		return nil, false, nil
	}
	ob := step.Obligations
	out := make([]DerivedObligation, 0, len(ob.Static))
	seen := map[string]bool{}
	add := func(d DerivedObligation) bool {
		if seen[d.ID] {
			return true
		}
		if len(out) >= MaxObligations {
			return false
		}
		seen[d.ID] = true
		out = append(out, d)
		return true
	}

	for _, st := range ob.Static {
		if !add(DerivedObligation{ID: st.ID, Text: st.Text, Category: "static"}) {
			return out, true, nil
		}
	}
	if len(ob.Each) == 0 {
		return out, true, nil
	}

	var pk *packs.Pack
	if s.o.Packs != nil {
		pbPack, _, _ := strings.Cut(sp.Pack, "@")
		pk, _ = s.o.Packs.Get(pbPack)
	}
	sources := map[string]any{}
	loaded := map[string]bool{}

	for _, e := range ob.Each {
		p, err := integrity.ParsePath(e.Path)
		if err != nil {
			continue
		}
		if !loaded[p.Source] {
			loaded[p.Source] = true
			doc, ok, err := s.resolveObligationSource(tx, flow, sp, pk, p.Source)
			if err != nil {
				return nil, false, err
			}
			if ok {
				sources[p.Source] = doc
			}
		}
		if _, ok := sources[p.Source]; !ok {
			continue
		}
		vals, vs := integrity.EvalPath(p, sources)
		if len(vs) > 0 {
			continue
		}
		for _, v := range vals {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if !add(DerivedObligation{ID: e.As + ":" + v, Category: e.As, Source: e.Path}) {
				return out, true, nil
			}
		}
	}
	return out, true, nil
}

// resolveObligationSource resolves source ("unit", "plan", or a same-pack material kind) for each-path derivation.
func (s *Service) resolveObligationSource(tx *store.Tx, flow domain.Item, sp Spec, pk *packs.Pack, source string) (any, bool, error) {
	switch source {
	case integrity.SourceUnit:
		us, ok := unitSpecOf(flow)
		if !ok {
			return nil, false, nil
		}
		return integrity.UnitDocument(unitSpecToIntegrity(flow, us)), true, nil
	case integrity.SourcePlan:
		units, err := s.planIntegrityUnits(tx, flow.ID, sp)
		if err != nil {
			return nil, false, err
		}
		return integrity.PlanDocument(units), true, nil
	default:
		if pk == nil {
			return nil, false, nil
		}
		return resolveCheckSource(tx, flow, sp, pk, source, nil)
	}
}

func (s *Service) planIntegrityUnits(tx *store.Tx, flowID string, sp Spec) ([]integrity.Unit, error) {
	if sp.State.Plan != nil && sp.State.Plan.Rev > 0 {
		us, err := items.UnitsOf(tx, flowID)
		if err != nil {
			return nil, err
		}
		out := make([]integrity.Unit, 0, len(us))
		for _, it := range us {
			spec, ok := unitSpecOf(it)
			if !ok {
				continue
			}
			out = append(out, unitSpecToIntegrity(it, spec))
		}
		return out, nil
	}
	if sp.State.Plan != nil && sp.State.Plan.Draft != nil {
		draft := s.planUnits(sp.State.Plan.Draft.Blob)
		out := make([]integrity.Unit, len(draft))
		for i, u := range draft {
			out[i] = integrity.Unit{
				ID:      u.ID,
				Repo:    u.Repo,
				Inputs:  u.Inputs,
				Outputs: u.Outputs,
				Scope:   u.Scope,
				Claims:  toIntegrityClaims(u.Claims),
				Status:  integrity.StatusPending,
			}
		}
		return out, nil
	}
	return nil, nil
}

func unitSpecToIntegrity(it domain.Item, us UnitSpec) integrity.Unit {
	st, _ := unitState(it, us)
	var status integrity.UnitStatus
	switch st {
	case UnitRunning:
		status = integrity.StatusRunning
	case UnitDone:
		status = integrity.StatusDone
	case UnitDropped:
		status = integrity.StatusAbandoned
	case UnitSkipped:
		status = integrity.StatusSkipped
	default:
		status = integrity.StatusPending
	}
	return integrity.Unit{
		ID:      us.ID,
		Repo:    us.Repo,
		Inputs:  us.Inputs,
		Outputs: us.Outputs,
		Scope:   us.Scope,
		Claims:  toIntegrityClaims(us.Claims),
		FixOf:   us.FixOf,
		Status:  status,
	}
}

func toIntegrityClaims(in []Claim) []integrity.Claim {
	if len(in) == 0 {
		return nil
	}
	out := make([]integrity.Claim, len(in))
	for i, c := range in {
		out[i] = integrity.Claim{Kind: c.Kind, ID: c.ID}
	}
	return out
}

// storeObligations persists derived obligations in a content-addressed blob and returns spec.turn.obligations.
func (s *Service) storeObligations(derived []DerivedObligation) (*ObligationsRef, error) {
	if derived == nil {
		derived = []DerivedObligation{}
	}
	b, err := json.Marshal(derived)
	if err != nil {
		return nil, err
	}
	if s.o.Blobs == "" {
		if len(derived) > 0 {
			return nil, conflict("obligations cannot be stored: the blob directory is not set", "configure the blob directory and retry")
		}
		sum := sha256.Sum256(b)
		return &ObligationsRef{Count: 0, Digest: hex.EncodeToString(sum[:])}, nil
	}
	put, err := blobs.Put(s.o.Blobs, b)
	if err != nil {
		return nil, err
	}
	return &ObligationsRef{Blob: put.Ref, Count: len(derived), Digest: put.Hash}, nil
}

func (s *Service) loadDerivedObligations(ref *ObligationsRef) ([]DerivedObligation, error) {
	if ref == nil || ref.Count == 0 {
		return []DerivedObligation{}, nil
	}
	if s.o.Blobs == "" {
		return nil, domain.NewError(domain.CodeInternal, "obligations blob directory is not set", "check server configuration")
	}
	h, err := blobs.ParseRef(ref.Blob)
	if err != nil {
		return nil, fmt.Errorf("obligations blob ref %q: %w", ref.Blob, err)
	}
	got, err := blobs.Get(s.o.Blobs, h)
	if err != nil {
		return nil, err
	}
	var out []DerivedObligation
	if err := json.Unmarshal(got.Content, &out); err != nil {
		return nil, fmt.Errorf("obligations blob %s: %w", ref.Blob, err)
	}
	return out, nil
}

func (s *Service) loadObligationAnswers(ref *ObligationsBlobRef) ([]ObligationAnswer, error) {
	if ref == nil || ref.Blob == "" {
		return nil, nil
	}
	if s.o.Blobs == "" {
		return nil, domain.NewError(domain.CodeInternal, "obligations blob directory is not set", "check server configuration")
	}
	h, err := blobs.ParseRef(ref.Blob)
	if err != nil {
		return nil, fmt.Errorf("obligation answers blob ref %q: %w", ref.Blob, err)
	}
	got, err := blobs.Get(s.o.Blobs, h)
	if err != nil {
		return nil, err
	}
	var out []ObligationAnswer
	if err := json.Unmarshal(got.Content, &out); err != nil {
		return nil, fmt.Errorf("obligation answers blob %s: %w", ref.Blob, err)
	}
	return out, nil
}

// validObligationLocator validates a pass answer's locator: <word>:<value>, at most MaxLocatorRunes (300) characters,
// single line, without enumerating prefixes (N3, §3.6).
func validObligationLocator(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n") || utf8.RuneCountInString(s) > MaxLocatorRunes {
		return false
	}
	word, val, ok := strings.Cut(s, ":")
	if !ok || word == "" || strings.TrimSpace(val) == "" {
		return false
	}
	for i, r := range word {
		alnum := unicode.IsLetter(r) || unicode.IsDigit(r)
		if i == 0 && !alnum {
			return false
		}
		if i > 0 && !alnum && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func obligationUnknownError(unknown []string) error {
	shown := unknown
	more := ""
	if len(shown) > MaxVerdictExamples {
		more = fmt.Sprintf(" (+%d more)", len(shown)-MaxVerdictExamples)
		shown = shown[:MaxVerdictExamples]
	}
	e := domain.NewError(domain.CodeConflict,
		"unknown obligation id(s): "+strings.Join(shown, ", ")+more,
		"answer only obligation ids derived for this turn and report again; the turn stays open")
	e.Reason = ReasonObligationUnknown
	return e
}

// processObligations validates res.Obligations against the turn's derived obligations, stores raw answers in a blob
// (clearing res.Obligations and setting res.ObligationsBlob), and writes res.ObligationsVerdict (N3, §3.6).
// Unknown ids are rejected with exit code 6 (obligation_unknown) before any blob write.
func (s *Service) processObligations(ts TurnSpec, res *Result) (*reportedObligations, error) {
	if ts.Obligations == nil {
		if len(res.Obligations) > 0 {
			ids := make([]string, len(res.Obligations))
			for i, o := range res.Obligations {
				ids[i] = o.ID
			}
			return nil, obligationUnknownError(ids)
		}
		return nil, nil
	}
	derived, err := s.loadDerivedObligations(ts.Obligations)
	if err != nil {
		return nil, err
	}
	derivedSet := make(map[string]bool, len(derived))
	for _, d := range derived {
		derivedSet[d.ID] = true
	}
	var unknown []string
	for _, ans := range res.Obligations {
		if !derivedSet[ans.ID] {
			unknown = append(unknown, ans.ID)
		}
	}
	if len(unknown) > 0 {
		return nil, obligationUnknownError(unknown)
	}

	byID := make(map[string]ObligationAnswer, len(res.Obligations))
	for _, ans := range res.Obligations {
		byID[ans.ID] = ans
	}

	var (
		verdict                    ObligationsVerdict
		passCnt, failCnt, naCnt    int
	)
	addEx := func(ex string) {
		if len(verdict.Examples) < MaxVerdictExamples {
			verdict.Examples = append(verdict.Examples, ex)
		}
	}
	for _, obl := range derived {
		ans, ok := byID[obl.ID]
		if !ok {
			verdict.Missing++
			addEx("missing:" + obl.ID)
			continue
		}
		switch ans.Status {
		case ObligationPass:
			passCnt++
			if !validObligationLocator(ans.Locator) {
				verdict.Invalid++
				addEx("invalid:" + obl.ID + " (locator)")
			}
		case ObligationFail:
			failCnt++
			verdict.Failed++
			addEx("failed:" + obl.ID)
		case ObligationNA:
			naCnt++
			if utf8.RuneCountInString(strings.TrimSpace(ans.Note)) < MinNANoteRunes {
				verdict.Invalid++
				addEx("invalid:" + obl.ID + " (note)")
			}
		}
	}
	verdict.Met = verdict.Missing == 0 && verdict.Failed == 0 && verdict.Invalid == 0

	if len(res.Obligations) > 0 {
		rawBytes, err := json.Marshal(res.Obligations)
		if err != nil {
			return nil, err
		}
		if s.o.Blobs != "" {
			put, err := blobs.Put(s.o.Blobs, rawBytes)
			if err != nil {
				return nil, err
			}
			res.ObligationsBlob = &ObligationsBlobRef{Blob: put.Ref, Digest: put.Hash, Bytes: len(rawBytes)}
		} else {
			sum := sha256.Sum256(rawBytes)
			res.ObligationsBlob = &ObligationsBlobRef{Digest: hex.EncodeToString(sum[:]), Bytes: len(rawBytes)}
		}
		res.Obligations = nil
	}
	res.ObligationsVerdict = &verdict
	return &reportedObligations{
		Total: len(derived),
		Pass:  passCnt,
		Fail:  failCnt,
		NA:    naCnt,
		Met:   verdict.Met,
	}, nil
}

// formatObligationsBrief renders the turn's derived obligations for the turn brief (N3, §3.6):
// up to BriefObligationGroupAbove (200) items are listed one per line with text; above 200 items, all ids are
// grouped compactly by category and the brief directs the reader to `apa flow obligations` for full details.
func formatObligationsBrief(derived []DerivedObligation) string {
	if len(derived) == 0 {
		return ""
	}
	var b strings.Builder
	if len(derived) <= BriefObligationGroupAbove {
		fmt.Fprintf(&b, domain.T("\n本回合义务清单（共 %d 条，须在结果 obligations[] 中逐条应答；全文可用 apa flow obligations 查看）：\n",
			"\nObligations for this turn (%d items; answer each in obligations[]; full list: apa flow obligations):\n"), len(derived))
		for _, d := range derived {
			id := inject.Defuse(d.ID)
			if d.Text != "" {
				fmt.Fprintf(&b, "- %s (%s): %s\n", id, d.Category, oneLine(d.Text))
			} else {
				fmt.Fprintf(&b, "- %s (%s)\n", id, d.Category)
			}
		}
		return strings.TrimRight(b.String(), "\n")
	}
	// > 200: group by category in first-seen order and list all ids compactly.
	fmt.Fprintf(&b, domain.T("\n本回合义务清单（共 %d 条，超过 %d 条按类别分组压缩；全文可用 apa flow obligations 查看）：\n",
		"\nObligations for this turn (%d items, grouped by category over %d; full list: apa flow obligations):\n"),
		len(derived), BriefObligationGroupAbove)
	var cats []string
	byCat := map[string][]string{}
	for _, d := range derived {
		cat := d.Category
		if cat == "" {
			cat = "static"
		}
		if _, exists := byCat[cat]; !exists {
			cats = append(cats, cat)
		}
		byCat[cat] = append(byCat[cat], inject.Defuse(d.ID))
	}
	for _, cat := range cats {
		ids := byCat[cat]
		fmt.Fprintf(&b, "- %s (%d): %s\n", cat, len(ids), strings.Join(ids, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// formatObligationsVerdictFinding enriches a failed obligations_met gate finding with counts and up to 5 examples
// so the next rework brief points directly at missing, failed or invalid items while keeping spec.flow small.
func formatObligationsVerdictFinding(v *ObligationsVerdict) string {
	base := FindingGatePrefix + packs.GateObligationsMet
	if v == nil {
		return base
	}
	detail := fmt.Sprintf("missing=%d, failed=%d, invalid=%d", v.Missing, v.Failed, v.Invalid)
	if len(v.Examples) > 0 {
		n := min(len(v.Examples), 5)
		detail += ": " + clip(strings.Join(v.Examples[:n], ", "), 240)
	}
	return base + " (" + detail + ")"
}

// TurnObligations reads a turn's derived obligations, reported answers and verdict from the ledger and blobs (for WU15).
func (s *Service) TurnObligations(tx *store.Tx, turnID string) (TurnObligationsView, error) {
	it, err := items.Get(tx, turnID)
	if err != nil {
		return TurnObligationsView{}, err
	}
	ts, res, ok := turnOf(it)
	if !ok {
		return TurnObligationsView{}, domain.NewError(domain.CodeNotFound, turnID+" is not a flow turn", "check the turn id")
	}
	derived, err := s.loadDerivedObligations(ts.Obligations)
	if err != nil {
		return TurnObligationsView{}, err
	}
	v := TurnObligationsView{
		Turn:        it.ID,
		Flow:        ts.Flow,
		Step:        ts.Step,
		Ref:         ts.Obligations,
		Obligations: derived,
	}
	if res != nil {
		v.Verdict = res.ObligationsVerdict
		if res.ObligationsBlob != nil {
			ans, err := s.loadObligationAnswers(res.ObligationsBlob)
			if err != nil {
				return TurnObligationsView{}, err
			}
			v.Answers = ans
		} else if len(res.Obligations) > 0 {
			v.Answers = res.Obligations
		}
	}
	return v, nil
}
