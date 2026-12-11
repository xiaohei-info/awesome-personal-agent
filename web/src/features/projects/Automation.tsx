import { useEffect, useState } from "react";
import { useSession } from "../../app/session";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useLabel } from "../../app/values";
import { Seg, TagInput } from "../../app/policy-cards";
import { DECISION_ROWS, EFFECT_ROWS } from "../../app/ids";
import { strings } from "./strings";
import type { Project } from "./ProjectsPage";

// 项目页 › 自动推进（界面设计 §9.5，主文档 §6.5、§13.6、§14.5，决定 138）：GET/PUT /settings/projects/{id}/automation。
// 角色 → 执行者（不在项目允许名单内的标出且不能保存）、与全局不同的自治覆盖、小改动规则、发版列车参数。
// PUT 整体替换；保存属"只有本人"：会话不新鲜时 api 层先弹口令框再重发。校验与授权都在服务端。
type Value = "auto" | "owner";
interface SmallChange { core_paths?: string[]; low_risk_paths?: string[]; max_files?: number; max_lines?: number }
interface ReleaseTrain { quiet_min?: number; max_wait_hours?: number; runtime_paths?: string[]; playbook?: string }
interface AutomationDoc {
  autonomy: Record<string, Value>;
  role_executor: Record<string, string>;
  small_change?: SmallChange | null;
  release_train?: ReleaseTrain | null;
  effective: { small_change: Required<SmallChange>; release_train: Required<ReleaseTrain> };
}
interface Executor { id: string; label?: string }
interface Global { table: { row: string; value: Value }[] }

const ROWS: string[] = [...DECISION_ROWS, ...EFFECT_ROWS];
/** 本人的执行者 id（服务端 Owner），在任何项目都允许。 */
const OWNER = "owner";
const num = (s: string) => (s.trim() === "" ? undefined : Number(s));

export function Automation({ p }: { p: Project }) {
  const t = useT(strings).automation;
  const label = useLabel();
  const { api } = useSession();
  const [doc, setDoc] = useState<AutomationDoc | null>(null);
  const [roles, setRoles] = useState<[string, string][]>([]);
  const [rows, setRows] = useState<Record<string, Value>>({});
  const [small, setSmall] = useState<SmallChange>({});
  const [train, setTrain] = useState<ReleaseTrain>({});
  const [executors, setExecutors] = useState<Executor[]>([]);
  const [global, setGlobal] = useState<Record<string, Value>>({});
  const [addRow, setAddRow] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const path = `/settings/projects/${encodeURIComponent(p.id)}/automation`;
    api.get<AutomationDoc>(path).then((d) => {
      setDoc(d);
      setRoles(Object.entries(d.role_executor ?? {}).sort());
      setRows({ ...d.autonomy });
      setSmall(d.small_change ?? {});
      setTrain(d.release_train ?? {});
    }, setError);
    api.get<{ executors: Executor[] }>("/executors").then((r) => setExecutors(r.executors), () => setExecutors([]));
    api.get<Global>("/settings/autonomy").then((g) => setGlobal(Object.fromEntries(g.table.map((r) => [r.row, r.value]))), () => setGlobal({}));
  }, [api, p.id]);

  // 与服务端 ExecutorAllowed 同口径：不限制（名单为 null 且没有旧的按维度匹配规则）、本人、或名单里的 id。
  const restricted = p.allowed_executors !== null || (p.allowed_executor_match?.length ?? 0) > 0;
  const allowed = (id: string) => !restricted || id === OWNER || (p.allowed_executors ?? []).includes(id);
  const bad = roles.filter(([, e]) => e && !allowed(e)).map(([, e]) => e);
  const blankRole = roles.some(([r, e]) => !r.trim() || !e);

  const save = async () => {
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      const d = await api.put<AutomationDoc>(`/settings/projects/${encodeURIComponent(p.id)}/automation`, {
        autonomy: rows,
        role_executor: Object.fromEntries(roles.map(([r, e]) => [r.trim(), e])),
        small_change: small,
        release_train: train,
      });
      setDoc(d);
      setSaved(true);
    } catch (e) {
      setError(e); // 被拒时什么都没存，草稿保留
    } finally {
      setBusy(false);
    }
  };

  if (!doc) return error != null ? <section aria-label={t.title}><h2>{t.title}</h2><ErrorNote error={error} /></section> : null;
  const eff = doc.effective;
  return (
    <section aria-label={t.title} className="stack">
      <h2>{t.title}</h2>
      <p className="sub">{t.lede}</p>
      <fieldset className="panel stack">
        <legend>{t.roles}</legend>
        <p className="sub">{t.rolesHint}</p>
        <ul className="rows">
          {roles.map(([r, e], i) => (
            <li key={i} className="actions">
              <label>{t.role} <input value={r} onChange={(x) => setRoles(roles.map((y, j) => (j === i ? [x.target.value, y[1]] : y)))} /></label>
              <label>{t.executor}{" "}
                <select value={e} onChange={(x) => setRoles(roles.map((y, j) => (j === i ? [y[0], x.target.value] : y)))}>
                  <option value="">{t.pick}</option>
                  {[...new Set([...executors.map((x) => x.id), ...(e ? [e] : [])])].map((id) => (
                    <option key={id} value={id}>{executors.find((x) => x.id === id)?.label || id}</option>
                  ))}
                </select>
              </label>
              {e && !allowed(e) && <span className="badge warn">{t.notAllowed}</span>}
              <button type="button" className="quiet" onClick={() => setRoles(roles.filter((_, j) => j !== i))}>{t.remove}</button>
            </li>
          ))}
        </ul>
        <p><button type="button" onClick={() => setRoles([...roles, ["", ""]])}>{t.addRole}</button></p>
      </fieldset>
      <fieldset className="panel stack">
        <legend>{t.autonomy}</legend>
        <p className="sub">{t.autonomyHint}</p>
        <ul className="rows">
          {Object.entries(rows).map(([row, v]) => (
            <li key={row} className="actions" data-testid={"project-autonomy-" + row}>
              <strong>{label("askClass", row)}</strong>
              <Seg label={label("askClass", row)} value={v} options={[["auto", t.value.auto], ["owner", t.value.owner]]}
                onChange={(x) => setRows({ ...rows, [row]: x as Value })} />
              {global[row] && <span className="sub">{t.global(t.value[global[row]])}</span>}
              <button type="button" className="quiet" onClick={() => { const n = { ...rows }; delete n[row]; setRows(n); }}>{t.remove}</button>
            </li>
          ))}
        </ul>
        <div className="actions">
          <select aria-label={t.addOverride} value={addRow} onChange={(x) => setAddRow(x.target.value)}>
            <option value="">{t.addOverride}</option>
            {ROWS.filter((r) => !(r in rows)).map((r) => <option key={r} value={r}>{label("askClass", r)}</option>)}
          </select>
          <button type="button" disabled={!addRow} onClick={() => {
            setRows({ ...rows, [addRow]: global[addRow] === "auto" ? "owner" : "auto" });
            setAddRow("");
          }}>{t.add}</button>
        </div>
      </fieldset>
      <fieldset className="panel stack">
        <legend>{t.small}</legend>
        <p className="sub">{t.smallHint}</p>
        <TagInput label={t.corePaths} values={small.core_paths ?? []} onChange={(v) => setSmall({ ...small, core_paths: v })} placeholder="kernel/**" />
        <TagInput label={t.lowRiskPaths} values={small.low_risk_paths ?? []} onChange={(v) => setSmall({ ...small, low_risk_paths: v })} placeholder="docs/**" />
        <div className="actions">
          <label>{t.maxFiles} <input type="number" min={0} value={small.max_files ?? ""} placeholder={String(eff.small_change.max_files)}
            onChange={(x) => setSmall({ ...small, max_files: num(x.target.value) })} /></label>
          <label>{t.maxLines} <input type="number" min={0} value={small.max_lines ?? ""} placeholder={String(eff.small_change.max_lines)}
            onChange={(x) => setSmall({ ...small, max_lines: num(x.target.value) })} /></label>
        </div>
      </fieldset>
      <fieldset className="panel stack">
        <legend>{t.train}</legend>
        <p className="sub">{t.trainHint}</p>
        <div className="actions">
          <label>{t.quietMin} <input type="number" min={0} value={train.quiet_min ?? ""} placeholder={String(eff.release_train.quiet_min)}
            onChange={(x) => setTrain({ ...train, quiet_min: num(x.target.value) })} /></label>
          <label>{t.maxWait} <input type="number" min={0} value={train.max_wait_hours ?? ""} placeholder={String(eff.release_train.max_wait_hours)}
            onChange={(x) => setTrain({ ...train, max_wait_hours: num(x.target.value) })} /></label>
          <label>{t.playbook} <input value={train.playbook ?? ""} placeholder={eff.release_train.playbook}
            onChange={(x) => setTrain({ ...train, playbook: x.target.value.trim() || undefined })} /></label>
        </div>
        <TagInput label={t.runtimePaths} values={train.runtime_paths ?? []} onChange={(v) => setTrain({ ...train, runtime_paths: v })} placeholder="deploy/**" />
      </fieldset>
      {bad.length > 0 && <p className="sub" role="alert">{t.cannotSave(bad.join(", "))}</p>}
      <div className="actions">
        <button type="button" className="primary" disabled={busy || bad.length > 0 || blankRole} onClick={() => void save()}>{t.save}</button>
        {saved && <span className="sub" role="status">{t.saved}</span>}
      </div>
      {error != null && <ErrorNote error={error} />}
    </section>
  );
}
