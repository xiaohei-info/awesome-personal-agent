package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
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

// maxObligationIssueRunes caps one single-line derivation issue or verdict example summary.
const maxObligationIssueRunes = 200

// derivedObligations holds the output of deriveObligations before persisting to a blob and ObligationsRef.
type derivedObligations struct {
	Items      []DerivedObligation
	Truncated  int
	Unresolved []string
	Invalid    []string
}

// isUnsafeControlRune reports whether r is a control (Cc), line/paragraph separator (Zl/Zp),
// or format (Cf) character forbidden in obligation locators, derived ids, and single-line summaries.
func isUnsafeControlRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Cf, r)
}

// safeObligationLine normalizes s into bounded, single-line, shell-defused text free of control,
// format, and line/paragraph separator characters.
func safeObligationLine(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range strings.TrimSpace(s) {
		if isUnsafeControlRune(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := inject.Defuse(strings.TrimSpace(b.String()))
	if maxRunes > 0 {
		out = clip(out, maxRunes)
	}
	return out
}

// invalidDerivedObligationID validates an each-derived obligation id: at most MaxDerivedObligationIDBytes bytes,
// and free of whitespace, control, format, and line/paragraph separator characters.
func invalidDerivedObligationID(id string) string {
	if !utf8.ValidString(id) {
		return "invalid UTF-8"
	}
	if len(id) > MaxDerivedObligationIDBytes {
		return fmt.Sprintf("exceeds %d bytes", MaxDerivedObligationIDBytes)
	}
	for _, r := range id {
		if isUnsafeControlRune(r) {
			return "contains control/format character"
		}
		if unicode.IsSpace(r) {
			return "contains whitespace"
		}
	}
	return ""
}

func formatInvalidDerivedObligation(path, as, rawVal, reason string) string {
	snippet := rawVal
	if rs := []rune(snippet); len(rs) > 48 {
		snippet = string(rs[:48]) + "…"
	}
	quoted := strconv.QuoteToGraphic(snippet)
	return safeObligationLine(fmt.Sprintf("%s (as %s): %s (%s)", path, as, quoted, reason), maxObligationIssueRunes)
}

// deriveObligations deterministically derives the turn's obligations in static -> each order, deduplicated by id
// and capped at MaxObligations (N3, §3.6). Unresolved sources/paths and invalid derived ids are recorded on the
// result instead of being silently dropped; truncated unique items past MaxObligations are counted.
// declared is false when the step declares no obligations.
func (s *Service) deriveObligations(tx *store.Tx, flow domain.Item, sp Spec, step packs.Step) (derivedObligations, bool, error) {
	if sp.Driver != DriverPlaybook || step.Obligations == nil {
		return derivedObligations{}, false, nil
	}
	ob := step.Obligations
	res := derivedObligations{
		Items: make([]DerivedObligation, 0, len(ob.Static)),
	}
	seen := map[string]bool{}
	add := func(d DerivedObligation) {
		if seen[d.ID] {
			return
		}
		seen[d.ID] = true
		if len(res.Items) >= MaxObligations {
			res.Truncated++
			return
		}
		res.Items = append(res.Items, d)
	}
	addUnresolved := func(msg string) {
		if len(res.Unresolved) < MaxVerdictExamples {
			res.Unresolved = append(res.Unresolved, safeObligationLine(msg, maxObligationIssueRunes))
		}
	}
	addInvalid := func(msg string) {
		if len(res.Invalid) < MaxVerdictExamples {
			res.Invalid = append(res.Invalid, safeObligationLine(msg, maxObligationIssueRunes))
		}
	}

	for _, st := range ob.Static {
		add(DerivedObligation{ID: st.ID, Text: st.Text, Category: "static"})
	}
	if len(ob.Each) == 0 {
		return res, true, nil
	}

	var pk *packs.Pack
	if s.o.Packs != nil {
		pbPack, _, _ := strings.Cut(sp.Pack, "@")
		pk, _ = s.o.Packs.Get(pbPack)
	}
	sources := map[string]any{}
	sourceErrs := map[string]string{}
	loaded := map[string]bool{}

	for _, e := range ob.Each {
		p, err := integrity.ParsePath(e.Path)
		if err != nil {
			addUnresolved(fmt.Sprintf("%s: parse path: %v", e.Path, err))
			continue
		}
		if !loaded[p.Source] {
			loaded[p.Source] = true
			doc, reason, err := s.resolveObligationSource(tx, flow, sp, pk, p.Source)
			if err != nil {
				return derivedObligations{}, false, err
			}
			if reason != "" {
				sourceErrs[p.Source] = reason
			} else {
				sources[p.Source] = doc
			}
		}
		if reason := sourceErrs[p.Source]; reason != "" {
			addUnresolved(fmt.Sprintf("%s: %s", e.Path, reason))
			continue
		}
		vals, vs := integrity.EvalPath(p, sources)
		if len(vs) > 0 {
			addUnresolved(fmt.Sprintf("%s: %s", e.Path, vs[0].String()))
			continue
		}
		for _, v := range vals {
			if v == "" {
				continue
			}
			id := e.As + ":" + v
			if reason := invalidDerivedObligationID(id); reason != "" {
				addInvalid(formatInvalidDerivedObligation(e.Path, e.As, v, reason))
				continue
			}
			add(DerivedObligation{ID: id, Category: e.As, Source: e.Path})
		}
	}
	return res, true, nil
}

// resolveObligationSource resolves source ("unit", "plan", or a same-pack material kind) for each-path derivation.
// An empty reason indicates success.
func (s *Service) resolveObligationSource(tx *store.Tx, flow domain.Item, sp Spec, pk *packs.Pack, source string) (any, string, error) {
	switch source {
	case integrity.SourceUnit:
		us, ok := unitSpecOf(flow)
		if !ok {
			return nil, "unit spec not found on flow", nil
		}
		return integrity.UnitDocument(unitSpecToIntegrity(flow, us)), "", nil
	case integrity.SourcePlan:
		units, reason, err := s.planIntegrityUnits(tx, flow.ID, sp)
		if err != nil {
			return nil, "", err
		}
		if reason != "" {
			return nil, reason, nil
		}
		return integrity.PlanDocument(units), "", nil
	default:
		return resolveCheckSource(tx, flow, sp, pk, source, nil)
	}
}

func (s *Service) planIntegrityUnits(tx *store.Tx, flowID string, sp Spec) ([]integrity.Unit, string, error) {
	if sp.State.Plan == nil {
		return nil, "plan not found on flow", nil
	}
	if sp.State.Plan.Rev > 0 {
		us, err := items.UnitsOf(tx, flowID)
		if err != nil {
			return nil, "", err
		}
		out := make([]integrity.Unit, 0, len(us))
		for _, it := range us {
			spec, ok := unitSpecOf(it)
			if !ok {
				continue
			}
			out = append(out, unitSpecToIntegrity(it, spec))
		}
		return out, "", nil
	}
	if sp.State.Plan.Draft != nil {
		draft, reason := s.readDraftPlanUnits(sp.State.Plan.Draft.Blob)
		if reason != "" {
			return nil, reason, nil
		}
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
		return out, "", nil
	}
	return nil, "plan not found on flow", nil
}

func (s *Service) readDraftPlanUnits(ref string) ([]PlanUnit, string) {
	if s.o.Blobs == "" {
		return nil, "plan draft blob directory is not configured"
	}
	h, err := blobs.ParseRef(ref)
	if err != nil {
		return nil, fmt.Sprintf("plan draft blob ref invalid: %v", err)
	}
	got, err := blobs.Get(s.o.Blobs, h)
	if err != nil {
		return nil, fmt.Sprintf("plan draft blob unreadable: %v", err)
	}
	var p Plan
	if err := json.Unmarshal(got.Content, &p); err != nil {
		return nil, fmt.Sprintf("plan draft blob parse failed: %v", err)
	}
	return p.Units, ""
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
func (s *Service) storeObligations(res derivedObligations) (*ObligationsRef, error) {
	derived := res.Items
	if derived == nil {
		derived = []DerivedObligation{}
	}
	b, err := json.Marshal(derived)
	if err != nil {
		return nil, err
	}
	var ref *ObligationsRef
	if s.o.Blobs == "" {
		if len(derived) > 0 {
			return nil, conflict("obligations cannot be stored: the blob directory is not set", "configure the blob directory and retry")
		}
		sum := sha256.Sum256(b)
		ref = &ObligationsRef{Count: 0, Digest: hex.EncodeToString(sum[:])}
	} else {
		put, err := blobs.Put(s.o.Blobs, b)
		if err != nil {
			return nil, err
		}
		ref = &ObligationsRef{Blob: put.Ref, Count: len(derived), Digest: put.Hash}
	}
	ref.Truncated = res.Truncated
	ref.Unresolved = res.Unresolved
	ref.Invalid = res.Invalid
	return ref, nil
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
// strictly single-line with no control, format, or line/paragraph separator characters, without enumerating prefixes
// (N3, §3.6). The value part must contain at least one non-whitespace, non-control character.
func validObligationLocator(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxLocatorRunes {
		return false
	}
	for _, r := range s {
		if isUnsafeControlRune(r) {
			return false
		}
	}
	word, val, ok := strings.Cut(s, ":")
	if !ok || word == "" {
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
	for _, r := range val {
		if !unicode.IsSpace(r) && !isUnsafeControlRune(r) {
			return true
		}
	}
	return false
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
	ids := make([]string, len(derived))
	for i, d := range derived {
		ids[i] = d.ID
	}
	if unknown := unknownObligations(ids, res.Obligations); len(unknown) > 0 {
		return nil, obligationUnknownError(unknown)
	}
	verdict, counts := obligationsVerdict(ids, ts.Obligations, res.Obligations)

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
	return &counts, nil
}

// unknownObligations are the answered ids that were not derived for the turn.
func unknownObligations(derived []string, answers []ObligationAnswer) []string {
	known := make(map[string]bool, len(derived))
	for _, id := range derived {
		known[id] = true
	}
	var out []string
	for _, a := range answers {
		if !known[a.ID] {
			out = append(out, a.ID)
		}
	}
	return out
}

// obligationsVerdict is the deterministic verdict of answers against the derived obligation ids and the derivation
// issues of ref (N3, §3.6): every obligation answered, none fail, every pass with a valid locator and every na with a
// note of MinNANoteRunes or more; with the counts flow.turn_reported carries. flow.report and ValidateOffline share it.
func obligationsVerdict(derived []string, ref *ObligationsRef, answers []ObligationAnswer) (ObligationsVerdict, reportedObligations) {
	var verdict ObligationsVerdict
	counts := reportedObligations{Total: len(derived)}
	addEx := func(ex string) {
		if len(verdict.Examples) < MaxVerdictExamples {
			verdict.Examples = append(verdict.Examples, safeObligationLine(ex, maxObligationIssueRunes))
		}
	}
	if ref != nil {
		for _, u := range ref.Unresolved {
			verdict.Invalid++
			addEx("unresolved:" + u)
		}
		for _, inv := range ref.Invalid {
			verdict.Invalid++
			addEx("invalid_derived:" + inv)
		}
	}
	byID := make(map[string]ObligationAnswer, len(answers))
	for _, a := range answers {
		byID[a.ID] = a
	}
	for _, id := range derived {
		ans, ok := byID[id]
		if !ok {
			verdict.Missing++
			addEx("missing:" + id)
			continue
		}
		switch ans.Status {
		case ObligationPass:
			counts.Pass++
			if !validObligationLocator(ans.Locator) {
				verdict.Invalid++
				addEx("invalid:" + id + " (locator)")
			}
		case ObligationFail:
			counts.Fail++
			verdict.Failed++
			if len(verdict.FailedIDs) < maxFailedIDs {
				verdict.FailedIDs = append(verdict.FailedIDs, id)
			}
			addEx("failed:" + id)
		case ObligationNA:
			counts.NA++
			if utf8.RuneCountInString(strings.TrimSpace(ans.Note)) < MinNANoteRunes {
				verdict.Invalid++
				addEx("invalid:" + id + " (note)")
			}
		}
	}
	verdict.Met = verdict.Missing == 0 && verdict.Failed == 0 && verdict.Invalid == 0
	counts.Met = verdict.Met
	return verdict, counts
}

// formatObligationsBrief renders the turn's derived obligations and derivation notices for the turn brief (N3, §3.6):
// up to BriefObligationGroupAbove (200) items are listed one per line with text; above 200 items, all ids are
// grouped compactly by category and the brief points at the full list (ptrObligations: `apa flow obligations` on the
// APA host, the obligations.json companion file across hosts).
// Truncation, unresolved sources/paths and invalid derived ids are rendered as safe single-line notices.
func formatObligationsBrief(derived []DerivedObligation, ref *ObligationsRef) string {
	hasNotices := ref != nil && (ref.Truncated > 0 || len(ref.Unresolved) > 0 || len(ref.Invalid) > 0)
	if len(derived) == 0 && !hasNotices {
		return ""
	}
	var b strings.Builder
	switch {
	case len(derived) == 0:
		b.WriteByte('\n')
	case len(derived) <= BriefObligationGroupAbove:
		fmt.Fprintf(&b, domain.T("\n本回合义务清单（共 %d 条，须在结果 obligations[] 中逐条应答；全文见 %s）：\n",
			"\nObligations for this turn (%d items; answer each in obligations[]; full list: %s):\n"), len(derived), ptrObligations)
		for _, d := range derived {
			id := safeObligationLine(d.ID, MaxDerivedObligationIDBytes)
			if d.Text != "" {
				fmt.Fprintf(&b, "- %s (%s): %s\n", id, d.Category, safeObligationLine(d.Text, 0))
			} else {
				fmt.Fprintf(&b, "- %s (%s)\n", id, d.Category)
			}
		}
	default:
		// > 200: group by category in first-seen order and list all ids compactly.
		fmt.Fprintf(&b, domain.T("\n本回合义务清单（共 %d 条，超过 %d 条按类别分组压缩；全文见 %s）：\n",
			"\nObligations for this turn (%d items, grouped by category over %d; full list: %s):\n"),
			len(derived), BriefObligationGroupAbove, ptrObligations)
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
			byCat[cat] = append(byCat[cat], safeObligationLine(d.ID, MaxDerivedObligationIDBytes))
		}
		for _, cat := range cats {
			ids := byCat[cat]
			fmt.Fprintf(&b, "- %s (%d): %s\n", cat, len(ids), strings.Join(ids, ", "))
		}
	}
	if ref != nil && ref.Truncated > 0 {
		fmt.Fprintf(&b, domain.T("注意：派生义务超过上限 %d 条，已截断 %d 条。\n",
			"Note: derived obligations exceeded the %d cap; truncated %d items.\n"), MaxObligations, ref.Truncated)
	}
	if ref != nil && len(ref.Unresolved) > 0 {
		b.WriteString(domain.T("派生义务存在未解析的数据源/路径（将导致 obligations_met 不通过）：\n",
			"Obligation derivation had unresolved sources/paths (obligations_met will fail):\n"))
		for _, u := range ref.Unresolved {
			fmt.Fprintf(&b, "- %s\n", safeObligationLine(u, maxObligationIssueRunes))
		}
	}
	if ref != nil && len(ref.Invalid) > 0 {
		b.WriteString(domain.T("派生义务存在非法 ID（将导致 obligations_met 不通过）：\n",
			"Obligation derivation had invalid ids (obligations_met will fail):\n"))
		for _, inv := range ref.Invalid {
			fmt.Fprintf(&b, "- %s\n", safeObligationLine(inv, maxObligationIssueRunes))
		}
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
		safe := make([]string, n)
		for i := range n {
			safe[i] = safeObligationLine(v.Examples[i], maxObligationIssueRunes)
		}
		detail += ": " + clip(strings.Join(safe, ", "), 240)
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
		for i := range v.Answers { // a locator is checked trimmed (validObligationLocator) and shown the same way
			v.Answers[i].Locator = strings.TrimSpace(v.Answers[i].Locator)
		}
	}
	return v, nil
}
