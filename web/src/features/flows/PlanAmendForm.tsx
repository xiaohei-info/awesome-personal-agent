import { useState, type FormEvent } from "react";
import { useT } from "../../app/i18n";
import { strings } from "./strings";
import type { Claim, PlanOp } from "./types";

const splitCSV = (raw: string) => raw.split(",").map((s) => s.trim()).filter(Boolean);

const CONTRACT_PLACEHOLDER = '{"objective":"","source_of_truth":[],"non_goals":[],"verification_notes":""}';
const CLAIMS_PLACEHOLDER = '[{"kind":"flow","id":"F1"}]';

function parseContract(raw: string): { value?: Record<string, unknown>; error: boolean } {
  const trimmed = raw.trim();
  if (!trimmed) return { error: false };
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)) {
      return { value: parsed as Record<string, unknown>, error: false };
    }
  } catch {
    // invalid JSON handled below
  }
  return { error: true };
}

function parseClaims(raw: string): { value?: Claim[]; error: boolean } {
  const trimmed = raw.trim();
  if (!trimmed) return { error: false };
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (Array.isArray(parsed)) {
      const claims: Claim[] = [];
      for (const item of parsed) {
        if (item === null || typeof item !== "object" || Array.isArray(item)) return { error: true };
        const { kind, id } = item as { kind?: unknown; id?: unknown };
        if (typeof kind !== "string" || !kind.trim() || typeof id !== "string" || !id.trim()) return { error: true };
        claims.push({ kind: kind.trim(), id: id.trim() });
      }
      return { value: claims.length > 0 ? claims : undefined, error: false };
    }
  } catch {
    // invalid JSON handled below
  }
  return { error: true };
}

/** Form to stage a new add_unit op into the pending plan revision batch. */
export function PlanAmendForm({ repos, onStage, onCancel }: {
  repos: string[];
  onStage: (op: PlanOp) => void;
  onCancel: () => void;
}) {
  const t = useT(strings);
  const tp = t.plan;

  const [id, setId] = useState("");
  const [title, setTitle] = useState("");
  const [brief, setBrief] = useState("");
  const [purpose, setPurpose] = useState<"scope" | "fix">("scope");
  const [fixOf, setFixOf] = useState("");
  const [repo, setRepo] = useState("");
  const [deps, setDeps] = useState("");
  const [inputs, setInputs] = useState("");
  const [outputs, setOutputs] = useState("");
  const [areas, setAreas] = useState("");
  const [contract, setContract] = useState("");
  const [claims, setClaims] = useState("");
  const [held, setHeld] = useState(false);
  const [warn, setWarn] = useState("");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const uid = id.trim();
    const utitle = title.trim();
    const ubrief = brief.trim();
    if (!uid || !utitle || !ubrief) {
      setWarn(tp.formIncomplete);
      return;
    }
    const parsedContract = parseContract(contract);
    if (parsedContract.error) {
      setWarn(tp.formBadContract);
      return;
    }
    const parsedClaims = parseClaims(claims);
    if (parsedClaims.error) {
      setWarn(tp.formBadClaims);
      return;
    }
    setWarn("");
    const depList = splitCSV(deps);
    const inList = splitCSV(inputs);
    const outList = splitCSV(outputs);
    const scopeList = splitCSV(areas);
    const fixList = purpose === "fix" ? splitCSV(fixOf) : [];
    const op: PlanOp = {
      op: "add_unit",
      id: uid,
      title: utitle,
      brief: ubrief,
      purpose,
      ...(repo.trim() ? { repo: repo.trim() } : {}),
      ...(depList.length > 0 ? { deps: depList } : {}),
      ...(inList.length > 0 ? { inputs: inList } : {}),
      ...(outList.length > 0 ? { outputs: outList } : {}),
      ...(scopeList.length > 0 ? { scope: scopeList } : {}),
      ...(parsedClaims.value ? { claims: parsedClaims.value } : {}),
      ...(parsedContract.value ? { contract: parsedContract.value } : {}),
      ...(held ? { held: true } : {}),
      ...(fixList.length > 0 ? { fix_of: fixList } : {}),
    };
    onStage(op);
  };

  return (
    <form className="flow-card-box flow-amend-form" aria-label={tp.formTitle} onSubmit={submit}>
      <h3>{tp.formTitle}</h3>
      <div className="flow-amend-grid">
        <label>
          <span>{tp.fieldId}</span>
          <input value={id} onChange={(e) => setId(e.target.value)} required />
        </label>
        <label>
          <span>{tp.fieldTitle}</span>
          <input value={title} onChange={(e) => setTitle(e.target.value)} required />
        </label>
        <label>
          <span>{tp.fieldPurpose}</span>
          <select value={purpose} onChange={(e) => setPurpose(e.target.value as "scope" | "fix")}>
            <option value="scope">{tp.purposeScope}</option>
            <option value="fix">{tp.purposeFix}</option>
          </select>
        </label>
        <label>
          <span>{tp.fieldRepo}</span>
          {repos.length > 0 ? (
            <select value={repo} onChange={(e) => setRepo(e.target.value)}>
              <option value="">—</option>
              {repos.map((r) => <option key={r} value={r}>{r}</option>)}
            </select>
          ) : (
            <input value={repo} onChange={(e) => setRepo(e.target.value)} />
          )}
        </label>
      </div>

      {purpose === "fix" && (
        <label className="flow-amend-field">
          <span>{tp.fieldFixOf}</span>
          <input value={fixOf} onChange={(e) => setFixOf(e.target.value)} placeholder="review/dfx-..." />
        </label>
      )}

      <label className="flow-amend-field">
        <span>{tp.fieldBrief}</span>
        <textarea rows={3} value={brief} onChange={(e) => setBrief(e.target.value)} required />
      </label>

      <div className="flow-amend-grid">
        <label>
          <span>{tp.fieldDeps}</span>
          <input value={deps} onChange={(e) => setDeps(e.target.value)} />
        </label>
        <label>
          <span>{tp.fieldAreas}</span>
          <input value={areas} onChange={(e) => setAreas(e.target.value)} />
        </label>
        <label>
          <span>{tp.fieldInputs}</span>
          <input value={inputs} onChange={(e) => setInputs(e.target.value)} />
        </label>
        <label>
          <span>{tp.fieldOutputs}</span>
          <input value={outputs} onChange={(e) => setOutputs(e.target.value)} />
        </label>
      </div>

      <label className="flow-amend-field">
        <span>{tp.fieldContract}</span>
        <textarea
          rows={4}
          spellCheck={false}
          placeholder={CONTRACT_PLACEHOLDER}
          value={contract}
          onChange={(e) => setContract(e.target.value)}
        />
      </label>

      <label className="flow-amend-field">
        <span>{tp.fieldClaims}</span>
        <textarea
          rows={2}
          spellCheck={false}
          placeholder={CLAIMS_PLACEHOLDER}
          value={claims}
          onChange={(e) => setClaims(e.target.value)}
        />
      </label>

      <label className="flow-amend-check">
        <input type="checkbox" checked={held} onChange={(e) => setHeld(e.target.checked)} />
        <span>{tp.fieldHeld}</span>
      </label>

      {warn && <p className="sub bad" role="alert">{warn}</p>}

      <div className="actions">
        <button type="submit" className="primary">{tp.stageAdd}</button>
        <button type="button" onClick={onCancel}>{t.cancel}</button>
      </div>
    </form>
  );
}
