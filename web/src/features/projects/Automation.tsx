import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useSession } from "../../app/session";
import { locale, useT } from "../../app/i18n";
import { ApiError } from "../../app/api";
import { ErrorNote } from "../../app/errors";
import { useLabel } from "../../app/values";
import { useNames } from "../../app/names";
import { LongText } from "../../app/ui";
import { Seg, TagInput } from "../../app/policy-cards";
import { DECISION_ROWS, EFFECT_ROWS } from "../../app/ids";
import { strings } from "./strings";
import type { Project } from "./ProjectsPage";

// 项目页 › 自动推进（界面设计 §9.5，主文档 §6.5、§13.6、§14.5，决定 138）：GET/PUT /settings/projects/{id}/automation。
// 角色 → 执行者池（角色从已加载剧本声明的 known_roles 里选，或选"自定义角色…"手填；每个角色是有序的一个或多个执行者，
// 排前的优先；不在项目允许名单内的执行者标出且不能保存）、与全局不同的自治覆盖、小改动规则、发版列车参数。
// 池在接口上是一个执行者 id 或 id 列表，只有一个时按单个 id 存取。
// PUT 整体替换；保存属"只有本人"：会话不新鲜时 api 层先弹口令框再重发。校验与授权都在服务端。
// Agent 提的草案（§6.5，决定 141）：表单装入草案的值，先列出它相对生效设置改了什么；本人可再改，
// "确认生效"即带草案 id 的 PUT，"丢弃草案"即 DELETE /projects/{id}/automation-draft?draft=。草案被换掉时确认报冲突并重读。
type Value = "auto" | "owner";
interface SmallChange { core_paths?: string[]; low_risk_paths?: string[]; max_files?: number; max_lines?: number }
interface ReleaseTrain { quiet_min?: number; max_wait_hours?: number; runtime_paths?: string[]; playbook?: string }
/** A role's executor pool on the wire: one executor id, or the ordered list of them (§6.5). */
type Pool = string | string[];
interface Settings {
  autonomy?: Record<string, Value>;
  role_executor?: Record<string, Pool>;
  small_change?: SmallChange | null;
  release_train?: ReleaseTrain | null;
}
interface Draft extends Settings { id: string; reason: string; by: string; agent?: string; at: string }
interface AutomationDoc extends Settings {
  autonomy: Record<string, Value>;
  role_executor: Record<string, Pool>;
  effective: { small_change: Required<SmallChange>; release_train: Required<ReleaseTrain> };
  draft?: Draft | null;
  /** 已加载剧本声明的角色（排序去重）；映射里也可以有不在其中的角色（自定义能力包未装时）。 */
  known_roles: string[];
}
/** 一行角色映射：角色与它按顺位排列的执行者；custom 时角色名手填，否则从 known_roles 里选。 */
interface RoleRow { role: string; executors: string[]; custom: boolean }
interface Executor { id: string; label?: string }
interface Global { table: { row: string; value: Value }[] }

const ROWS: string[] = [...DECISION_ROWS, ...EFFECT_ROWS];
/** 本人的执行者 id（服务端 Owner），在任何项目都允许。 */
const OWNER = "owner";
/** 下拉里"自定义角色…"的取值；角色名只含小写字母、数字与 _，不会与它重名。 */
const CUSTOM = ":custom";
const num = (s: string) => (s.trim() === "" ? undefined : Number(s));
/** A value as the draft note shows it; nothing set (absent, empty or an empty list) is undefined, shown as the default. */
const shown = (v: unknown) => (Array.isArray(v) ? (v.length > 0 ? v.join(", ") : undefined) : v == null || v === "" ? undefined : String(v));
/** The executors of a pool in their order. */
const poolOf = (v?: Pool) => (v == null ? [] : Array.isArray(v) ? v : [v]);
/** What PUT sends for a pool: the single id for a pool of one (as before pools), else the list. */
const wire = (es: string[]): Pool => (es.length === 1 ? es[0] : es);
/** At most this many executors per role (kernel domain.MaxExecutorPool); "Add an executor" is not offered beyond. */
const MAX_POOL = 16;

export function Automation({ p, onDraftSettled }: { p: Project; onDraftSettled?: () => void }) {
  const t = useT(strings).automation;
  const label = useLabel();
  const { api } = useSession();
  const [doc, setDoc] = useState<AutomationDoc | null>(null);
  const [roles, setRoles] = useState<RoleRow[]>([]);
  const [rows, setRows] = useState<Record<string, Value>>({});
  const [small, setSmall] = useState<SmallChange>({});
  const [train, setTrain] = useState<ReleaseTrain>({});
  const [executors, setExecutors] = useState<Executor[]>([]);
  const [global, setGlobal] = useState<Record<string, Value>>({});
  const [addRow, setAddRow] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);
  /** 保存了评审相关配置、而评审评测复盘安排仍关着时，它的实例 id：只提示，从不代本人开启。 */
  const [evalHint, setEvalHint] = useState("");

  const names = useNames("agent");
  // 有草案时表单装入草案的值，否则装入生效的设置。
  const fill = (d: AutomationDoc) => {
    const v: Settings = d.draft ?? d;
    setDoc(d);
    setRoles(Object.entries(v.role_executor ?? {}).sort(([a], [b]) => a.localeCompare(b))
      .map(([role, pool]) => ({ role, executors: poolOf(pool), custom: !d.known_roles.includes(role) })));
    setRows({ ...(v.autonomy ?? {}) });
    setSmall(v.small_change ?? {});
    setTrain(v.release_train ?? {});
  };
  const load = useCallback(
    () => api.get<AutomationDoc>(`/settings/projects/${encodeURIComponent(p.id)}/automation`),
    [api, p.id],
  );
  useEffect(() => {
    load().then(fill, setError);
    api.get<{ executors: Executor[] }>("/executors").then((r) => setExecutors(r.executors), () => setExecutors([]));
    api.get<Global>("/settings/autonomy").then((g) => setGlobal(Object.fromEntries(g.table.map((r) => [r.row, r.value]))), () => setGlobal({}));
  }, [api, load]);

  // 与服务端 ExecutorAllowed 同口径：不限制（名单为 null 且没有旧的按维度匹配规则）、本人、或名单里的 id。
  const restricted = p.allowed_executors !== null || (p.allowed_executor_match?.length ?? 0) > 0;
  const allowed = (id: string) => !restricted || id === OWNER || (p.allowed_executors ?? []).includes(id);
  const bad = [...new Set(roles.flatMap((x) => x.executors.filter((e) => e && !allowed(e))))];
  const blankRole = roles.some((x) => !x.role.trim() || x.executors.length === 0 || x.executors.some((e) => !e));
  const setRow = (i: number, patch: Partial<RoleRow>) => setRoles(roles.map((y, j) => (j === i ? { ...y, ...patch } : y)));
  /** Changes the executors of role row i. */
  const setPool = (i: number, f: (es: string[]) => string[]) => setRow(i, { executors: f(roles[i].executors) });
  const swap = (es: string[], a: number, b: number) => es.map((x, k) => (k === a ? es[b] : k === b ? es[a] : x));
  const roleName = (r: string) => (t.roleHelp[r] ? `${r} · ${t.roleHelp[r]}` : r);

  // 草案在此期间被换掉或去掉（409）：重读，表单换成最新的草案（或生效的设置），页头的草案提示随之同步。
  const onConflict = (e: unknown) => {
    if (e instanceof ApiError && e.code === "conflict")
      load().then((d) => { fill(d); onDraftSettled?.(); }, () => undefined);
  };

  const save = async () => {
    setBusy(true);
    setError(null);
    setSaved(false);
    setEvalHint("");
    try {
      const d = await api.put<AutomationDoc>(`/settings/projects/${encodeURIComponent(p.id)}/automation`, {
        autonomy: rows,
        role_executor: Object.fromEntries(roles.map((x) => [x.role.trim(), wire(x.executors)])),
        small_change: small,
        release_train: train,
        ...(doc?.draft ? { draft: doc.draft.id } : {}),
      });
      setDoc(d);
      setSaved(true);
      const touchesReview = roles.some((x) => ["reviewer", "reviewer_light"].includes(x.role.trim())) ||
        Object.values(small).some((v) => v != null && (!Array.isArray(v) || v.length > 0)) ||
        Object.values(train).some((v) => v != null && (!Array.isArray(v) || v.length > 0));
      if (touchesReview) {
        api.get<{ instances: { id: string; pack: string; enabled: boolean }[] }>("/instances").then(
          (r) => setEvalHint(r.instances.find((i) => i.pack === "review-eval" && !i.enabled)?.id ?? ""),
          () => undefined,
        );
      }
      if (doc?.draft) onDraftSettled?.();
    } catch (e) {
      setError(e); // 被拒时什么都没存，表单里的值保留
      onConflict(e);
    } finally {
      setBusy(false);
    }
  };

  const discard = async () => {
    if (!doc?.draft) return;
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      await api.del(`/projects/${encodeURIComponent(p.id)}/automation-draft?draft=${encodeURIComponent(doc.draft.id)}`);
      fill(await load());
      onDraftSettled?.();
    } catch (e) {
      setError(e);
      onConflict(e);
    } finally {
      setBusy(false);
    }
  };

  if (!doc) return error != null ? <section aria-label={t.title}><h2>{t.title}</h2><ErrorNote error={error} /></section> : null;
  const eff = doc.effective;
  const draft = doc.draft;
  return (
    <section id="automation" aria-label={t.title} className="stack">
      <h2>{t.title}</h2>
      <p className="sub">{t.lede}</p>
      {draft && (
        <div className="panel stack" role="note" aria-label={t.draftTitle}>
          <p><span className="badge warn">{t.draftTitle}</span></p>
          <p className="sub">{t.draftBy(draft.agent ? names(draft.agent) : draft.by, new Date(draft.at).toLocaleString(locale()))}</p>
          <LongText source={draft.reason} lines={3} />
          <DraftChanges current={doc} draft={draft} />
          <p className="sub">{t.draftHint}</p>
        </div>
      )}
      <fieldset className="panel stack">
        <legend>{t.roles}</legend>
        <p className="sub">{t.rolesHint}</p>
        <p className="sub">{t.poolHint}</p>
        <ul className="rows">
          {roles.map(({ role: r, executors: es, custom }, i) => (
            <li key={i} className="stack" data-testid={"project-role-" + i}>
              <div className="actions">
              <label>{t.role}{" "}
                <select value={custom ? CUSTOM : r}
                  onChange={(x) => setRow(i, x.target.value === CUSTOM ? { role: "", custom: true } : { role: x.target.value, custom: false })}>
                  <option value="">{t.pickRole}</option>
                  {/* 别的行已映射的角色不再列出，免得一个角色写两行、保存时后一行悄悄盖掉前一行。 */}
                  {doc.known_roles.filter((k) => k === r || !roles.some((y, j) => j !== i && y.role.trim() === k)).map((k) => (
                    <option key={k} value={k}>{roleName(k)}</option>
                  ))}
                  <option value={CUSTOM}>{t.customRole}</option>
                </select>
              </label>
              {custom && <input aria-label={t.customRoleName} value={r} onChange={(x) => setRow(i, { role: x.target.value })} />}
              <button type="button" className="quiet" onClick={() => setRoles(roles.filter((_, j) => j !== i))}>{t.remove}</button>
              </div>
              <ol className="rows">
                {es.map((e, k) => (
                  <li key={k} className="actions">
                    <label>{t.priority(k + 1)}{" "}
                      <select aria-label={`${t.executor} ${r} ${k + 1}`} value={e} onChange={(x) => setPool(i, (p) => p.map((y, n) => (n === k ? x.target.value : y)))}>
                        <option value="">{t.pick}</option>
                        {/* 同一角色里已在别的顺位的执行者不再列出。 */}
                        {[...new Set([...executors.map((x) => x.id), ...(e ? [e] : [])])].filter((id) => id === e || !es.includes(id)).map((id) => (
                          <option key={id} value={id}>{executors.find((x) => x.id === id)?.label || id}</option>
                        ))}
                      </select>
                    </label>
                    {e && !allowed(e) && <span className="badge warn">{t.notAllowed}</span>}
                    {es.length > 1 && (
                      <>
                        <button type="button" className="quiet" disabled={k === 0} onClick={() => setPool(i, (p) => swap(p, k, k - 1))}>{t.moveUp}</button>
                        <button type="button" className="quiet" disabled={k === es.length - 1} onClick={() => setPool(i, (p) => swap(p, k, k + 1))}>{t.moveDown}</button>
                        <button type="button" className="quiet" onClick={() => setPool(i, (p) => p.filter((_, n) => n !== k))}>{t.remove}</button>
                      </>
                    )}
                  </li>
                ))}
              </ol>
              {es.length < MAX_POOL && <p><button type="button" className="quiet" onClick={() => setPool(i, (p) => [...p, ""])}>{t.addExecutor}</button></p>}
            </li>
          ))}
        </ul>
        <p><button type="button" onClick={() => setRoles([...roles, { role: "", executors: [""], custom: false }])}>{t.addRole}</button></p>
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
        <button type="button" className="primary" disabled={busy || bad.length > 0 || blankRole} onClick={() => void save()}>{draft ? t.confirmDraft : t.save}</button>
        {draft && <button type="button" disabled={busy} onClick={() => void discard()}>{t.discardDraft}</button>}
        {saved && <span className="sub" role="status">{t.saved}</span>}
      </div>
      {saved && evalHint && <p className="sub" role="note">{t.evalHint} <Link to="/briefs/schedule" state={{ open: evalHint }}>{t.evalHintLink}</Link></p>}
      {error != null && <ErrorNote error={error} />}
    </section>
  );
}

/** 草案相对生效设置改了什么：每个变了的角色、自治行与参数一行，前 → 后；没有变化时说一句。 */
function DraftChanges({ current, draft }: { current: AutomationDoc; draft: Draft }) {
  const t = useT(strings).automation;
  const label = useLabel();
  const lines: [string, string | undefined, string | undefined][] = [];
  const keys = (a?: Record<string, unknown> | null, b?: Record<string, unknown> | null) => [...new Set([...Object.keys(a ?? {}), ...Object.keys(b ?? {})])].sort();
  for (const r of keys(current.role_executor, draft.role_executor))
    lines.push([`${t.role} ${r}`, shown(poolOf(current.role_executor[r])), shown(poolOf(draft.role_executor?.[r]))]);
  const val = (v?: string) => (v ? t.value[v] ?? v : undefined);
  for (const r of keys(current.autonomy, draft.autonomy)) lines.push([label("askClass", r), val(current.autonomy[r]), val(draft.autonomy?.[r])]);
  const fields: [keyof SmallChange | keyof ReleaseTrain, string, "small_change" | "release_train"][] = [
    ["core_paths", t.corePaths, "small_change"], ["low_risk_paths", t.lowRiskPaths, "small_change"], ["max_files", t.maxFiles, "small_change"], ["max_lines", t.maxLines, "small_change"],
    ["quiet_min", t.quietMin, "release_train"], ["max_wait_hours", t.maxWait, "release_train"], ["runtime_paths", t.runtimePaths, "release_train"], ["playbook", t.playbook, "release_train"],
  ];
  for (const [k, name, group] of fields) {
    const of = (s?: Settings | null) => shown((s?.[group] as Record<string, unknown> | null | undefined)?.[k]);
    lines.push([name, of(current), of(draft)]);
  }
  const changed = lines.filter(([, a, b]) => a !== b);
  if (changed.length === 0) return <p className="sub">{t.noChange}</p>;
  return (
    <ul className="rows" aria-label={t.changes}>
      {changed.map(([name, a, b]) => (
        <li key={name}><strong>{name}</strong> <span className="sub">{a ?? t.unset} → {b ?? t.unset}</span></li>
      ))}
    </ul>
  );
}
