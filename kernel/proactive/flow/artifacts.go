package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/blobs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Artifact findings put into the next brief when a turn's artifact fails validation or its proposed revision is
// rejected by the owner (G3, §3.4, §5.5).
const (
	FindingArtifactInvalid  = "artifact_invalid:"
	FindingArtifactRejected = "artifact_rejected:"
	artifactErrorRunes      = 300
)

// Settled states reported by materialFact beyond materials.StateCurrent / materials.StateProposed.
const (
	materialStateRebased  = "rebased"
	materialStateRejected = "rejected"
	materialStateMissing  = "missing"
)

// reportedArtifact is one entry of flow.turn_reported's artifacts[] payload (§5.5).
type reportedArtifact struct {
	Kind     string `json:"kind"`
	Material string `json:"material,omitempty"`
	Revision string `json:"revision,omitempty"`
	Valid    bool   `json:"valid"`
}

type packMaterialSource struct {
	src PackSource
}

func (p packMaterialSource) MaterialKinds() map[string]string {
	out := map[string]string{}
	if p.src == nil {
		return out
	}
	for _, pk := range p.src.List() {
		for _, m := range pk.MaterialKinds {
			out[m.Name] = m.WritePolicy
		}
	}
	return out
}

// artifactInvalidFinding formats a kernel finding for one artifact that failed parse, schema or checks.
func artifactInvalidFinding(kind, detail string) string {
	if detail = strings.TrimSpace(detail); detail == "" {
		return FindingArtifactInvalid + kind
	}
	return FindingArtifactInvalid + kind + " " + clip(detail, artifactErrorRunes)
}

// parseArtifactContent parses structured artifact text into a JSON-normalized value (numbers as float64, objects as
// map[string]any, arrays as []any) according to format (json, yaml or front_matter).
func parseArtifactContent(format, content string) (any, error) {
	switch format {
	case packs.FormatJSON:
		dec := json.NewDecoder(strings.NewReader(content))
		var doc any
		if err := dec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return nil, errors.New("invalid JSON: trailing data after value")
		}
		return doc, nil
	case packs.FormatYAML:
		var raw any
		if err := yaml.Unmarshal([]byte(content), &raw); err != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
		return normalizeYAML(raw)
	case packs.FormatFrontMatter:
		head, ok := splitFrontMatter(content)
		if !ok {
			return nil, errors.New("front matter (--- ... ---) is required")
		}
		if strings.TrimSpace(head) == "" {
			return map[string]any{}, nil
		}
		var raw any
		if err := yaml.Unmarshal([]byte(head), &raw); err != nil {
			return nil, fmt.Errorf("invalid front matter YAML: %w", err)
		}
		if raw == nil {
			return map[string]any{}, nil
		}
		return normalizeYAML(raw)
	default:
		return nil, fmt.Errorf("unsupported artifact format %q", format)
	}
}

func splitFrontMatter(s string) (head string, ok bool) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return "", false
	}
	rest := s[4:]
	if rest == "---" || strings.HasPrefix(rest, "---\n") {
		return "", true
	}
	i := strings.Index(rest, "\n---")
	if i < 0 {
		return "", false
	}
	after := rest[i+4:]
	if after != "" && !strings.HasPrefix(after, "\n") {
		return "", false
	}
	return rest[:i], true
}

func normalizeYAML(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string, float64:
		return x, nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case int32:
		return float64(x), nil
	case uint:
		return float64(x), nil
	case uint64:
		return float64(x), nil
	case uint32:
		return float64(x), nil
	case time.Time:
		return x.UTC().Format(time.RFC3339), nil
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			n, err := normalizeYAML(el)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			n, err := normalizeYAML(val)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("YAML object key %v must be a string", k)
			}
			n, err := normalizeYAML(val)
			if err != nil {
				return nil, err
			}
			out[ks] = n
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported YAML value type %T", v)
	}
}

func parseMaterialSchema(s map[string]any) (map[string]any, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return jsonschema.Parse(b)
}

// flowChain returns [flow.ID, parent, ..., root] by walking spec.flow.parent_flow up to the root flow item.
func flowChain(tx *store.Tx, flow domain.Item, sp Spec) ([]string, error) {
	chain := []string{flow.ID}
	cur := sp
	for range items.MaxFlowHops {
		if cur.ParentFlow == "" || slices.Contains(chain, cur.ParentFlow) {
			break
		}
		p, err := items.Get(tx, cur.ParentFlow)
		if notFound(err) {
			break
		}
		if err != nil {
			return nil, err
		}
		chain = append(chain, p.ID)
		ps, ok := specOf(p)
		if !ok {
			break
		}
		cur = ps
	}
	return chain, nil
}

// outputMaterialOf finds the existing owned output material of kind on flowID, if any.
func outputMaterialOf(tx *store.Tx, flowID, kind string) (*materials.Material, error) {
	ids, err := items.RelatedTo(tx, flowID, domain.RelOutput)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		m, err := materials.Get(tx, id)
		if notFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.Kind == kind && m.Form == materials.FormOwned {
			return &m, nil
		}
	}
	return nil, nil
}

// processArtifacts validates all submitted artifacts in res (parse -> schema -> checks) and, when every artifact in
// the turn passes, commits content artifacts to the flow's output material of each kind and links output relations
// inside flow.report's write transaction (G3, §3.4).
func (s *Service) processArtifacts(c *command.Ctx, cur domain.Item, ts TurnSpec, res *Result) ([]reportedArtifact, error) {
	if len(res.Artifacts) == 0 {
		return nil, nil
	}
	flowItem, err := items.Get(c.Tx, ts.Flow)
	if err != nil {
		return nil, err
	}
	sp, isFlow := specOf(flowItem)
	var (
		step  packs.Step
		hasSt bool
		pk    *packs.Pack
		hasPk bool
	)
	if isFlow && sp.Driver == DriverPlaybook && sp.Graph != nil {
		step, _, hasSt = sp.Graph.Step(ts.Step)
		if s.o.Packs != nil {
			pbPack, _, _ := strings.Cut(sp.Pack, "@")
			pk, hasPk = s.o.Packs.Get(pbPack)
		}
	}

	type pendingArtifact struct {
		idx     int
		mk      packs.MaterialKind
		content string // non-empty when submitted with content
		refMat  materials.Material
		refRev  materials.Revision
		byRev   bool
		valid   bool
	}
	pending := make([]pendingArtifact, len(res.Artifacts))
	parsedBatch := map[string]any{}
	allValid := true

	for i := range res.Artifacts {
		a := &res.Artifacts[i]
		rawContent := a.Content
		if rawContent != "" {
			rawBytes := []byte(rawContent)
			if s.o.Blobs != "" {
				put, err := blobs.Put(s.o.Blobs, rawBytes)
				if err != nil {
					return nil, err
				}
				a.Blob, a.Digest, a.Bytes = put.Ref, put.Hash, len(rawBytes)
			} else {
				sum := sha256.Sum256(rawBytes)
				a.Digest, a.Bytes = hex.EncodeToString(sum[:]), len(rawBytes)
			}
			a.Content = ""
		}

		fail := func(msg string) {
			a.Valid = false
			a.Error = clip(msg, artifactErrorRunes)
			allValid = false
		}

		if !isFlow || sp.Driver != DriverPlaybook || !hasSt {
			fail("artifacts require a playbook turn step")
			continue
		}
		if !slices.Contains(step.Produces, a.Kind) {
			fail("step " + step.ID + " does not produce material kind " + a.Kind)
			continue
		}
		if !hasPk {
			fail("playbook pack " + sp.Pack + " is not loaded")
			continue
		}
		mk, ok := pk.MaterialKind(a.Kind)
		if !ok || mk.Schema == nil || mk.Format == "" {
			fail("material kind " + a.Kind + " has no structured schema and format in pack " + pk.Name)
			continue
		}

		content := rawContent
		p := pendingArtifact{idx: i, mk: mk, content: rawContent}
		if a.Revision != "" {
			p.byRev = true
			rev, err := materials.GetRevision(c.Tx, a.Revision)
			if err != nil {
				if notFound(err) {
					fail("revision " + a.Revision + " does not exist")
					continue
				}
				return nil, err
			}
			mat, err := materials.Get(c.Tx, rev.Material)
			if err != nil {
				return nil, err
			}
			if mat.Kind != a.Kind {
				fail("revision " + a.Revision + " belongs to kind " + mat.Kind + ", not " + a.Kind)
				continue
			}
			if mat.Project != flowItem.Project {
				fail("revision " + a.Revision + " belongs to another project")
				continue
			}
			if rev.State == materials.StateSuperseded {
				fail("revision " + a.Revision + " is already superseded")
				continue
			}
			existing, err := outputMaterialOf(c.Tx, flowItem.ID, a.Kind)
			if err != nil {
				return nil, err
			}
			if existing != nil && existing.ID != mat.ID {
				fail("flow already has output material " + existing.ID + " for kind " + a.Kind)
				continue
			}
			content = rev.Content
			p.refMat, p.refRev = mat, rev
			a.Material = mat.ID
		}

		doc, why, err := checkArtifact(mk, a.Kind, content, func(src string) (any, string, error) {
			return resolveCheckSource(c.Tx, flowItem, sp, pk, src, parsedBatch)
		})
		if err != nil {
			return nil, err
		}
		if why != "" {
			fail(why)
			continue
		}

		p.valid = true
		a.Valid = true
		pending[i] = p
		parsedBatch[a.Kind] = doc
	}

	if allValid {
		matSrc := packMaterialSource{s.o.Packs}
		for _, p := range pending {
			a := &res.Artifacts[p.idx]
			var matID, revID, state string
			if !p.byRev {
				existing, err := outputMaterialOf(c.Tx, flowItem.ID, a.Kind)
				if err != nil {
					return nil, err
				}
				in := materials.CommitIn{
					Content:     p.content,
					Reason:      "flow " + flowItem.ID + " turn " + cur.ID + " artifact " + a.Kind,
					PackDefault: p.mk.WritePolicy,
				}
				if existing != nil {
					in.ID = existing.ID
					in.BasedOn = existing.CurrentRev
				} else {
					in.Project = flowItem.Project
					in.Kind = a.Kind
					in.Title = artifactTitle(flowItem, p.mk)
				}
				mr, err := materials.CommitTx(c, matSrc, in)
				if err != nil {
					return nil, err
				}
				matID, revID, state = mr.Material, mr.Revision, mr.State
			} else {
				matID, revID, state = p.refMat.ID, p.refRev.ID, p.refRev.State
			}
			snap, added, err := items.Relate(c.Tx, flowItem.ID, matID, domain.RelOutput, c.Now())
			if err != nil {
				return nil, err
			}
			if added {
				if _, err := command.Bump(c.Tx, flowItem.ID); err != nil {
					return nil, err
				}
				if _, err := c.Emit(domain.Event{Type: domain.EvItemUpdated, Object: flowItem.ID,
					Reason: "artifact output " + a.Kind, Payload: snap}); err != nil {
					return nil, err
				}
			}
			a.Material, a.Revision, a.State, a.Valid = matID, revID, state, true
		}
	}

	summary := make([]reportedArtifact, len(res.Artifacts))
	for i, a := range res.Artifacts {
		summary[i] = reportedArtifact{Kind: a.Kind, Material: a.Material, Revision: a.Revision, Valid: a.Valid}
	}
	return summary, nil
}

// checkArtifact is an artifact's own validation (G3, §3.4): parse in its kind's format, the kind's schema, then the
// kind's checks, reading the other kinds they name through resolve (an empty reason: found; a source not found is left
// out, and the checks that read it fail). why is the failure, empty when the artifact holds; err is a read error.
// flow.report and the offline check (ValidateOffline) share it.
func checkArtifact(mk packs.MaterialKind, kind, content string, resolve func(kind string) (any, string, error)) (doc any, why string, err error) {
	doc, perr := parseArtifactContent(mk.Format, content)
	if perr != nil {
		return nil, "parse: " + perr.Error(), nil
	}
	schema, serr := parseMaterialSchema(mk.Schema)
	if serr != nil {
		return nil, "schema: " + serr.Error(), nil
	}
	if verr := jsonschema.Validate(schema, doc, kind); verr != nil {
		return nil, "schema: " + verr.Error(), nil
	}
	preds := make([]integrity.Predicate, len(mk.Checks))
	sources := map[string]any{integrity.SourceThis: doc, kind: doc}
	for j, raw := range mk.Checks {
		pred, perr := integrity.ParsePredicate(raw)
		if perr != nil {
			return nil, "checks: " + perr.Error(), nil
		}
		preds[j] = pred
		for _, path := range []integrity.Path{pred.Left, pred.Right} {
			if _, loaded := sources[path.Source]; path.Source == "" || loaded {
				continue
			}
			d, reason, err := resolve(path.Source)
			if err != nil {
				return nil, "", err
			}
			if reason == "" {
				sources[path.Source] = d
			}
		}
	}
	if vs := integrity.EvalPredicates(preds, sources); len(vs) > 0 {
		return nil, "checks: " + formatViolations(vs), nil
	}
	return doc, "", nil
}

func artifactTitle(flow domain.Item, mk packs.MaterialKind) string {
	label := strings.TrimSpace(mk.Title)
	if label == "" {
		label = mk.Name
	}
	if t := firstLine(flow.Title); t != "" {
		return label + " · " + t
	}
	return label
}

func formatViolations(vs []integrity.Violation) string {
	n := min(len(vs), 3)
	parts := make([]string, n)
	for i := range n {
		parts[i] = vs[i].String()
	}
	out := strings.Join(parts, "; ")
	if len(vs) > n {
		out += fmt.Sprintf(" (+%d more)", len(vs)-n)
	}
	return out
}

// resolveCheckSource finds and parses a referenced material kind for N2 checks: current batch first, then flow/parent
// chain output, then root flow basis, then project latest owned. An empty reason indicates success.
func resolveCheckSource(tx *store.Tx, flow domain.Item, sp Spec, pk *packs.Pack, kind string, batch map[string]any) (any, string, error) {
	if doc, ok := batch[kind]; ok {
		return doc, "", nil
	}
	if pk == nil {
		return nil, fmt.Sprintf("pack not loaded for source %q", kind), nil
	}
	mk, ok := pk.MaterialKind(kind)
	if !ok || mk.Format == "" {
		return nil, fmt.Sprintf("material kind %q has no structured format", kind), nil
	}
	chain, err := flowChain(tx, flow, sp)
	if err != nil {
		return nil, "", err
	}
	// 1. Flow and parent chain outputs (nearest flow first, effective current revision).
	for _, id := range chain {
		m, err := outputMaterialOf(tx, id, kind)
		if err != nil {
			return nil, "", err
		}
		if m != nil && m.CurrentRev != "" {
			v, err := materials.GetRevision(tx, m.CurrentRev)
			if err != nil {
				return nil, "", err
			}
			doc, err := parseArtifactContent(mk.Format, v.Content)
			if err != nil {
				return nil, fmt.Sprintf("material %q parse failed: %v", kind, err), nil
			}
			return doc, "", nil
		}
	}
	// 2. Root flow basis materials (owned, effective current revision).
	rootID := chain[len(chain)-1]
	basisIDs, err := items.RelatedTo(tx, rootID, domain.RelBasis)
	if err != nil {
		return nil, "", err
	}
	for _, id := range basisIDs {
		m, err := materials.Get(tx, id)
		if notFound(err) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		if m.Kind == kind && m.Form == materials.FormOwned && m.CurrentRev != "" {
			v, err := materials.GetRevision(tx, m.CurrentRev)
			if err != nil {
				return nil, "", err
			}
			doc, err := parseArtifactContent(mk.Format, v.Content)
			if err != nil {
				return nil, fmt.Sprintf("material %q parse failed: %v", kind, err), nil
			}
			return doc, "", nil
		}
	}
	// 3. Project's latest owned material of that kind.
	if flow.Project != "" {
		_, v, found, err := materials.LatestOwned(tx, flow.Project, kind)
		if err != nil {
			return nil, "", err
		}
		if found {
			doc, err := parseArtifactContent(mk.Format, v.Content)
			if err != nil {
				return nil, fmt.Sprintf("material %q parse failed: %v", kind, err), nil
			}
			return doc, "", nil
		}
	}
	return nil, fmt.Sprintf("material %q not found", kind), nil
}

// focusMaterial is one resolved material for a step's focus_materials brief section.
type focusMaterial struct {
	Material materials.Material
	Content  string // current revision text for owned materials; empty for hosted/link
}

// resolveFocusMaterials resolves focus materials for kind in the G3 priority order (§3.4):
//  1. All materials of kind related via basis to the root flow item (owned, hosted or link);
//  2. Output materials of kind on the current flow or its parent flow chain (nearest flow first);
//  3. The project's latest owned material of kind (materials.LatestOwned).
func resolveFocusMaterials(tx *store.Tx, flow domain.Item, sp Spec, kind string) ([]focusMaterial, error) {
	chain, err := flowChain(tx, flow, sp)
	if err != nil {
		return nil, err
	}
	rootID := chain[len(chain)-1]

	// Priority 1: root flow's basis materials of kind (all of them, any form).
	basisIDs, err := items.RelatedTo(tx, rootID, domain.RelBasis)
	if err != nil {
		return nil, err
	}
	var basis []focusMaterial
	for _, id := range basisIDs {
		m, err := materials.Get(tx, id)
		if notFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.Kind != kind {
			continue
		}
		var content string
		if m.Form == materials.FormOwned && m.CurrentRev != "" {
			v, err := materials.GetRevision(tx, m.CurrentRev)
			if err != nil {
				return nil, err
			}
			content = v.Content
		}
		basis = append(basis, focusMaterial{Material: m, Content: content})
	}
	if len(basis) > 0 {
		return basis, nil
	}

	// Priority 2: current flow and parent chain outputs of kind (nearest flow first).
	for _, id := range chain {
		outIDs, err := items.RelatedTo(tx, id, domain.RelOutput)
		if err != nil {
			return nil, err
		}
		var outputs []focusMaterial
		for _, mid := range outIDs {
			m, err := materials.Get(tx, mid)
			if notFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if m.Kind != kind {
				continue
			}
			if m.Form == materials.FormOwned {
				if m.CurrentRev == "" {
					continue
				}
				v, err := materials.GetRevision(tx, m.CurrentRev)
				if err != nil {
					return nil, err
				}
				outputs = append(outputs, focusMaterial{Material: m, Content: v.Content})
			} else {
				outputs = append(outputs, focusMaterial{Material: m})
			}
		}
		if len(outputs) > 0 {
			return outputs, nil
		}
	}

	// Priority 3: project's latest owned material of kind.
	if flow.Project == "" {
		return nil, nil
	}
	m, v, ok, err := materials.LatestOwned(tx, flow.Project, kind)
	if err != nil || !ok {
		return nil, err
	}
	return []focusMaterial{{Material: m, Content: v.Content}}, nil
}

// materialFact reads the current ledger state of an awaited proposed revision (WaitMaterial, G3).
// When the revision is superseded, it inspects the material's event history (indexed by object) to distinguish:
// confirmed then later superseded (current), confirmed with on_stale=rebase (rebased, following the chain), and
// rejected.
func materialFact(tx *store.Tx, matID, revID string) (MaterialFact, error) {
	v, err := materials.GetRevision(tx, revID)
	if err != nil {
		if notFound(err) {
			return MaterialFact{Revision: revID, State: materialStateMissing}, nil
		}
		return MaterialFact{}, err
	}
	switch v.State {
	case materials.StateCurrent:
		return MaterialFact{Revision: revID, State: materials.StateCurrent}, nil
	case materials.StateProposed:
		return MaterialFact{Revision: revID, State: materials.StateProposed}, nil
	}
	// Superseded: look up the awaited revision's outcome event via eventlog_event_object (newest first, no 500-event
	// truncation and no full payload transfer into Go), following any rebase chain.
	if matID == "" {
		matID = v.Material
	}
	seen := map[string]bool{revID: true}
	cur := revID
	for hop := 0; hop <= 50; hop++ {
		typ, nextRev, ok, err := eventlog.MaterialRevisionOutcome(tx, matID, cur)
		if err != nil {
			return MaterialFact{}, err
		}
		if !ok {
			return MaterialFact{Revision: revID, State: materialStateRejected}, nil
		}
		switch typ {
		case domain.EvMaterialRevised:
			fact := MaterialFact{Revision: revID, State: materials.StateCurrent}
			if cur != revID {
				fact.RebasedTo = cur
			}
			return fact, nil
		case materials.EvRevisionRejected:
			return MaterialFact{Revision: revID, State: materialStateRejected}, nil
		case domain.EvMaterialRevisionProposed:
			if hop == 50 || nextRev == "" || seen[nextRev] {
				return MaterialFact{Revision: revID, State: materialStateRejected}, nil
			}
			seen[nextRev] = true
			cur = nextRev
			rv, err := materials.GetRevision(tx, cur)
			if err != nil {
				if notFound(err) {
					return MaterialFact{Revision: revID, State: materialStateMissing}, nil
				}
				return MaterialFact{}, err
			}
			switch rv.State {
			case materials.StateProposed:
				return MaterialFact{Revision: revID, State: materialStateRebased, RebasedTo: cur}, nil
			case materials.StateCurrent:
				return MaterialFact{Revision: revID, State: materials.StateCurrent, RebasedTo: cur}, nil
			}
		default:
			return MaterialFact{Revision: revID, State: materialStateRejected}, nil
		}
	}
	return MaterialFact{Revision: revID, State: materialStateRejected}, nil
}

// materialGuaranteed reports whether a WaitMaterial flow still has its kernel wake guarantee (§6.14 item 24, §3.4):
// every awaited revision is still proposed and waiting for the owner to confirm or reject it.
func materialGuaranteed(tx *store.Tx, w *WaitState) (bool, error) {
	if w == nil || len(w.Materials) == 0 {
		return false, nil
	}
	for _, mw := range w.Materials {
		v, err := materials.GetRevision(tx, mw.Revision)
		if err != nil {
			if notFound(err) {
				return false, nil
			}
			return false, err
		}
		if v.State != materials.StateProposed {
			return false, nil
		}
	}
	return true, nil
}
