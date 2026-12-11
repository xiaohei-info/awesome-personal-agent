import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useSession } from "../../app/session";
import { errorText as msg, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useNames } from "../../app/names";
import { useLabel } from "../../app/values";
import { DECISION_ROWS, EFFECT_ROWS, type AskClass } from "../../app/ids";
import { PolicyPage, Seg } from "../../app/policy-cards";
import { strings } from "./strings";

// 设置 › 自治约定（界面设计 §9.9，主文档 §7.2、§14.5，决定 138）：GET/PUT /settings/autonomy。
// 读取 → 本地草稿 → 显示差异 → 保存。保存属"只有本人"：会话不新鲜时 api 层先弹口令框再重发；成功后显示新的策略版本。
// 每行的生效值、来源、被权限卡收紧的 Agent 与单独设置的项目数都由服务端给，页面不自己判定。
type Value = "auto" | "owner";
export interface AutonomyRow {
  row: AskClass;
  group: "decision" | "effect";
  preset_value: Value;
  value: Value;
  source: "preset" | "override";
  card_closed_agents: string[];
  project_overrides: number;
}
export interface AutonomyDoc {
  preset: string;
  rows: Record<string, Value>;
  supplement: string;
  policy_version: number;
  table: AutonomyRow[];
  presets: Record<string, Record<string, Value>>;
  card_closed_agents: string[];
}
interface Draft {
  preset: string;
  rows: Record<string, Value>;
  supplement: string;
}

const MAX_SUPPLEMENT = 4000;
const PRESETS = ["ask_me", "routine", "full"];
const draftOf = (d: AutonomyDoc): Draft => ({ preset: d.preset, rows: { ...d.rows }, supplement: d.supplement });
const valueOf = (doc: AutonomyDoc, d: Draft, row: string): Value => d.rows[row] ?? doc.presets[d.preset]?.[row] ?? "owner";

export function SettingsAutonomyPage() {
  const t = useT(strings);
  const label = useLabel();
  const agentName = useNames("agent");
  const { api } = useSession();
  const [doc, setDoc] = useState<AutonomyDoc | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState<number | null>(null);

  const load = useCallback(async () => {
    setError(null);
    try {
      const d = await api.get<AutonomyDoc>("/settings/autonomy");
      setDoc(d);
      setDraft(draftOf(d));
    } catch (e) {
      setError(msg(e));
    }
  }, [api]);
  useEffect(() => {
    void load();
  }, [load]);

  const changed = doc && draft ? doc.table.filter((r) => valueOf(doc, draft, r.row) !== r.value) : [];
  const supplementChanged = !!doc && !!draft && draft.supplement.trim() !== doc.supplement;
  const dirty = !!doc && !!draft && (changed.length > 0 || supplementChanged || draft.preset !== doc.preset ||
    JSON.stringify(Object.entries(draft.rows).sort()) !== JSON.stringify(Object.entries(doc.rows).sort()));
  const tooLong = !!draft && draft.supplement.trim().length > MAX_SUPPLEMENT;

  const save = async () => {
    if (!doc || !draft || tooLong) return;
    setBusy(true);
    setSaveError(null);
    try {
      const r = await api.put<{ policy_version: number }>("/settings/autonomy", {
        preset: draft.preset, rows: draft.rows, supplement: draft.supplement.trim(), version: doc.policy_version,
      });
      setSaved(r.policy_version);
      await load();
    } catch (e) {
      setSaveError(e); // 被拒时什么都没存，草稿保留
    } finally {
      setBusy(false);
    }
  };

  const setRow = (row: string, v: Value | null) => {
    if (!draft) return;
    const rows = { ...draft.rows };
    if (v === null) delete rows[row];
    else rows[row] = v;
    setDraft({ ...draft, rows });
    setSaved(null);
  };

  const presetRows = (p: string) =>
    doc && draft ? doc.table.filter((r) => !(r.row in draft.rows) && doc.presets[p]?.[r.row] !== valueOf(doc, draft, r.row)).map((r) => label("askClass", r.row)) : [];

  return (
    <PolicyPage title={t.title} lede={t.lede} error={error} ready={!!doc && !!draft} onRetry={() => void load()}>
      {doc && draft && (
        <>
          <section aria-label={t.presetTitle} className="panel stack">
            <h2>{t.presetTitle}</h2>
            <Seg label={t.presetTitle} value={draft.preset} options={PRESETS.map((p) => [p, t.preset[p]])}
              onChange={(p) => { setDraft({ ...draft, preset: p }); setSaved(null); }} />
            <p className="sub">{t.presetHint}</p>
            {PRESETS.filter((p) => p !== draft.preset && presetRows(p).length > 0).map((p) => (
              <p key={p} className="sub" data-testid={"preset-diff-" + p}>{t.preset[p]}{" · "}{t.presetChanges(presetRows(p).join(t.listSep))}</p>
            ))}
          </section>
          {(["decision", "effect"] as const).map((g) => (
            <section key={g} aria-label={t.groups[g]} className="panel stack">
              <h2>{t.groups[g]}</h2>
              <ul className="rows">
                {(g === "decision" ? DECISION_ROWS : EFFECT_ROWS).map((row) => {
                  const r = doc.table.find((x) => x.row === row);
                  const v = valueOf(doc, draft, row);
                  const own = row in draft.rows;
                  // 草稿里改成自动的行也提示：被权限卡关掉「替我拍板」的 Agent 与行无关，取顶层列表，不等保存后的表格行。
                  const names = doc.card_closed_agents.map((a) => agentName(a));
                  return (
                    <li key={row} data-testid={"autonomy-" + row}>
                      <strong>{label("askClass", row)}</strong>
                      <Seg label={label("askClass", row)} value={v} options={[["auto", t.value.auto], ["owner", t.value.owner]]}
                        onChange={(x) => setRow(row, x as Value)} />
                      <p className="sub">
                        {own ? t.override : t.fromPreset}
                        {own && <> · <button type="button" className="quiet" onClick={() => setRow(row, null)}>{t.backToPreset}</button></>}
                      </p>
                      {v === "auto" && names.length > 0 && <p className="sub">{t.cardClosed(names.join(t.listSep))}</p>}
                      {r && r.project_overrides > 0 && <p className="sub"><Link to="/projects">{t.projects(r.project_overrides)}</Link></p>}
                    </li>
                  );
                })}
              </ul>
            </section>
          ))}
          <section aria-label={t.supplementTitle} className="panel stack">
            <h2>{t.supplementTitle}</h2>
            <textarea rows={6} aria-label={t.supplementTitle} value={draft.supplement}
              onChange={(e) => { setDraft({ ...draft, supplement: e.target.value }); setSaved(null); }} />
            <p className="sub">{t.supplementHint}</p>
            {tooLong && <p role="alert">{t.tooLong(MAX_SUPPLEMENT)}</p>}
          </section>
          <section aria-label={t.save} className="panel stack">
            <p role="status">
              {saved !== null ? t.saved(saved) : dirty ? [changed.length > 0 && t.diff(changed.length), supplementChanged && t.supplementChanged].filter(Boolean).join(" · ") || t.diff(0) : t.nothing}
            </p>
            <div className="actions">
              <button type="button" className="primary" disabled={!dirty || busy || tooLong} onClick={() => void save()}>{busy ? t.saving : t.save}</button>
              {dirty && <button type="button" className="quiet" onClick={() => { setDraft(draftOf(doc)); setSaveError(null); }}>{t.reset}</button>}
            </div>
            {saveError != null && <ErrorNote error={saveError} reveal />}
          </section>
        </>
      )}
    </PolicyPage>
  );
}
