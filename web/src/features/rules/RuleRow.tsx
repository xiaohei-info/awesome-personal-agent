import { useCallback, useEffect, useState, type ReactNode } from "react";
import { useSession } from "../../app/session";
import { locale, useLang, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useItemTitle } from "../../app/names";
import { useRaw } from "../../app/raw";
import { entryOf } from "../../app/values";
import { RULE_MODE } from "../../app/ids";
import { strings } from "./strings";

// 有模式的能力包规则（§14.8）：一行是名字、「关 / 试运行 / 开」与试运行的本周记录，即改即存，旁边写「已保存」或被拒的原因。
// 设置 › Agent ›「替我动手」管不跟来源绑定的规则，消息来源页管来源规则（source_rules）；两处共用这里的读取、切换与行。
// 形状对应 GET /v1/rules（含 class、runner）、PATCH /v1/rules/{id}/mode（附录 B.2）、GET /v1/packs（含 source_rules 的 match）与 GET /v1/audit/events。
// 谁能切、切到什么、观察记录怎么产生都由服务端判定；被拒绝时模式保持原值。

export interface Rule { key: string; pack: string; group: string; id: string; mode: string; class?: "reminder" | "action"; runner?: string }
export interface Pack { name: string; description?: string; source_rules?: { id: string; match?: Record<string, unknown> }[] }
/** 一条规则上最近一次即改即存的结果：成功写「已保存」，失败写原因。 */
export type Note = { key: string; error?: unknown } | null;

export const SOURCE_RULES = "source_rules";

interface Observed { seq: number; object: string; at: string; reason?: string; payload?: { would_do?: unknown } }

const WEEK = 7 * 24 * 3600 * 1000;
const observed = (key: string) => "/audit/events?" + new URLSearchParams({ type: "rule.observed", actor: "rule:" + key, limit: "500" });
const values = (v: unknown) => (v === undefined ? null : (Array.isArray(v) ? v : [v]).map(String));

/**
 * 来源规则归哪个来源：match 的 source（来源 id）与 source_type 同时对上的已接入来源恰好一个时是它的 id；
 * 不限来源、对上多个或一个也没对上时为 null，由消息来源页集中放在一处。
 */
export function ownerOf(r: Rule, packs: Pack[], sources: { id: string; source_type?: string }[]): string | null {
  const m = packs.find((p) => p.name === r.pack)?.source_rules?.find((x) => x.id === r.id)?.match ?? {};
  const ids = values(m.source);
  const types = values(m.source_type);
  if (!ids && !types) return null;
  const hit = sources.filter((s) => (!ids || ids.includes(s.id)) && (!types || (s.source_type !== undefined && types.includes(s.source_type))));
  return hit.length === 1 ? hit[0].id : null;
}

/** 读规则与包（packs 读到前为 null，读不到为空表），切模式；note 记下最近一次即改即存的那条规则。 */
export function useRules() {
  const { api } = useSession();
  const lang = useLang();
  const [rules, setRules] = useState<Rule[] | null>(null);
  const [packs, setPacks] = useState<Pack[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [note, setNote] = useState<Note>(null);

  const load = useCallback(async () => {
    try {
      setRules((await api.get<{ rules: Rule[] }>("/rules")).rules);
      setError(null);
    } catch (e) {
      setRules(null);
      setError(e);
    }
  }, [api]);
  useEffect(() => { void load(); }, [load]);
  useEffect(() => { api.get<{ packs: Pack[] }>("/packs").then((r) => setPacks(r.packs), () => setPacks([])); }, [api]);

  const setMode = async (r: Rule, mode: string) => {
    try {
      const next = await api.patch<Rule>(`/rules/${encodeURIComponent(r.key)}/mode`, { mode });
      setRules((l) => l!.map((x) => (x.key === r.key ? { ...x, ...next } : x)));
      setNote({ key: r.key });
    } catch (e) {
      setNote({ key: r.key, error: e }); // 单选的值仍是 r.mode，即服务端未改动的原模式
    }
  };
  // 规则名：词表按「包/规则 id」查；查不到时用包的说明。
  const nameOf = (r: Rule) => entryOf(lang, "rule", `${r.pack}/${r.id}`)?.label ?? packs?.find((p) => p.name === r.pack)?.description ?? r.id;
  return { rules, packs, error, note, setNote, setMode, nameOf };
}
export type Rules = ReturnType<typeof useRules>;

function Line({ e }: { e: Observed }) {
  const t = useT(strings);
  const raw = useRaw();
  const title = useItemTitle(e.object);
  return (
    <li>
      {t.observed(title, new Date(e.at).toLocaleString(locale()))}
      {raw && <code className="raw-id">{`#${e.seq} ${e.reason ?? ""} ${JSON.stringify(e.payload?.would_do ?? null)}`}</code>}
    </li>
  );
}

/** 试运行的规则：本周本来会做几次，点开是一句话列表。 */
function Trial({ rule, name }: { rule: Rule; name: string }) {
  const t = useT(strings);
  const { api } = useSession();
  const [events, setEvents] = useState<Observed[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [open, setOpen] = useState(false);
  useEffect(() => {
    api.get<{ events: Observed[] }>(observed(rule.key)).then((r) => setEvents(r.events), setError);
  }, [api, rule.key]);
  if (error != null) return <ErrorNote error={error} />;
  if (!events) return null;
  const week = events.filter((e) => Date.now() - new Date(e.at).getTime() < WEEK);
  return (
    <>
      <button type="button" className="quiet" aria-expanded={open} disabled={!week.length} onClick={() => setOpen(!open)}>
        {open ? t.hide : t.week(week.length)}
      </button>
      {open && (
        <ul aria-label={t.observations(name)} className="sub-list">
          {[...week].reverse().map((e) => <Line key={e.seq} e={e} />)}
        </ul>
      )}
    </>
  );
}

function Modes({ id, name, value, onChange }: { id: string; name: string; value: string; onChange: (m: string) => void }) {
  const lang = useLang();
  const t = useT(strings);
  return (
    <fieldset className="seg-radio" role="radiogroup" aria-label={t.mode(name)}>
      {RULE_MODE.map((m) => (
        <label key={m}>
          <input type="radio" name={"mode-" + id} value={m} checked={value === m} onChange={() => onChange(m)} />
          {entryOf(lang, "ruleMode", m)?.label ?? m}
        </label>
      ))}
    </fieldset>
  );
}

/** 一条规则（锚点 #rule-<规则键>，状态页的「去重新打开」落到这里）；children 是这条规则的其他即改即存项（执行者、在哪里做）。 */
export function RuleRow({ r, rules, sub, children }: { r: Rule; rules: Rules; sub?: ReactNode; children?: ReactNode }) {
  const t = useT(strings);
  const raw = useRaw();
  const name = rules.nameOf(r);
  const note = rules.note?.key === r.key ? rules.note : null;
  return (
    <li className="rule" id={"rule-" + r.key}>
      <div>
        <strong>{name}</strong>
        {(sub || raw) && (
          <p className="sub">
            {sub}
            {raw && <code className="raw-id">{r.key}</code>}
          </p>
        )}
        {r.mode === "observe" && <Trial rule={r} name={name} />}
        {children}
      </div>
      <div>
        <Modes id={r.key} name={name} value={r.mode} onChange={(m) => void rules.setMode(r, m)} />
        {note && (note.error != null ? <ErrorNote error={note.error} /> : <span role="status" className="saved-note">{t.saved()}</span>)}
      </div>
    </li>
  );
}

/** 一组规则，下面一句「试运行只记录，不动手」。 */
export function RuleList({ list, rules }: { list: Rule[]; rules: Rules }) {
  const t = useT(strings);
  return (
    <>
      <ul className="rows">{list.map((r) => <RuleRow key={r.key} r={r} rules={rules} />)}</ul>
      <p className="sub">{t.hint}</p>
    </>
  );
}
