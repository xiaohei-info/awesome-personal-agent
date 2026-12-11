import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { Clamp, EmptyState, Skeleton } from "../../app/ui";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { locale, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useNamed } from "../../app/names";
import { useRaw } from "../../app/raw";
import { useLabel, Val } from "../../app/values";
import { EVENT, EVENT_INTERNAL } from "../../app/ids";
import { near, useWho, What, type TraceEntry } from "../trace/Trace";
import { ExecutorLink } from "../executors/RunBits";
import { AutonomousList } from "./Autonomous";
import { strings } from "./strings";

// 诊断 › 操作记录（界面设计 §9.10，主文档 §15.3）：GET /v1/audit/activity 的一页，最新的在前。
// 一行是"谁 · 做了什么 · 在哪件事上 · 何时"，句子与事项经过同一份词表；运行写的行主语是那个执行者（点进执行者详情），
// 事项点进它的完整经过，运行点进运行轨迹。Agent 改动、规矩改动、被挡下的是这一份记录的视图；
// 能否撤销、撤不撤得回都由服务端判定（行上的 revert 与 change.revert），本页只显示并把撤销交给原有接口。
export interface Activity extends TraceEntry {
  seq: number;
  object: string;
  on?: { id: string; title?: string; gone?: boolean };
  agent?: string;
  change?: { seq: number; command: string; object: string; sections?: string[]; before?: unknown; after?: unknown; revert: { ok: boolean; why?: string } };
  revert?: { ok: boolean; why?: string };
  resumed?: boolean;
}
interface Page { entries: Activity[]; before?: number }
interface Filter { view: string; agent: string; actor: string; object: string; type: string; run: string }
const EMPTY: Filter = { view: "", agent: "", actor: "", object: "", type: "", run: "" };
const VIEWS = ["", "agents", "rules", "rejected", "autonomy"];
const PAGE = 50;
const OWNER = "owner";
const PROXY_KINDS = new Set(["accepted", "dismissed", "attach_to"]);

type Group = keyof (typeof strings)["zh"]["typeGroups"];
const groupOf = (type: string): Group => {
  const p = type.split(".")[0];
  if (["item", "proposal", "decision", "command"].includes(p)) return "items";
  if (["delegation", "run", "followmsg", "timer"].includes(p)) return "agents";
  if (["material", "guideline", "project"].includes(p)) return "projects";
  if (["rule", "policy", "allowlist", "grant", "executor", "instance", "authz"].includes(p)) return "settings";
  if (["source", "inbound", "health"].includes(p)) return "sources";
  if (p === "auth") return "login";
  return "other";
};
const GROUPS: Group[] = ["items", "agents", "projects", "settings", "sources", "login", "other"];
const show = (v: unknown, none: string) => (v === undefined || v === null ? none : JSON.stringify(v, null, 1));
/** 递话首行的显示上限（字），超过的与多行的全文折叠。 */
const STEER_LINE = 120;

/** 递话类变更（run.steer）：递给谁、内容首行，全文折叠；不铺原始 JSON（运行写的 run.steered 带执行者，讨论里的那条发言只有正文）。 */
function SteerChange({ after }: { after: unknown }) {
  const t = useT(strings);
  const a = (after ?? {}) as { executor?: string; text?: string; progress?: { text?: string } };
  const text = a.text ?? a.progress?.text ?? "";
  const first = text.split("\n")[0];
  const short = first.length > STEER_LINE ? first.slice(0, STEER_LINE) + "…" : first;
  return (
    <div className="steer-change">
      <p>{a.executor ? <>{t.steerTo} <ExecutorLink id={a.executor} /></> : t.steerToRun}：{short}</p>
      {short !== text && (
        <details>
          <summary>{t.steerFull}</summary>
          <p className="wrap">{text}</p>
        </details>
      )}
    </div>
  );
}

/** 一行操作记录。onChanged 在撤销之后调用（重取这一页）。 */
export function ActivityRow({ a, onChanged }: { a: Activity; onChanged: () => void }) {
  const t = useT(strings);
  const who = useWho();
  const raw = useRaw();
  const { api } = useSession();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const unread = a.steps[0]?.type === "delivery.read"; // Agent 替本人标的已读：撤销即放回未读
  // Agent 替本人处理了等本人处理的事（接受、忽略、挂靠建议，代答问题，标已读）：标出来并写明它给的依据（§11.6）。
  const handled = a.who.kind === "agent" && (PROXY_KINDS.has(a.kind) || (a.kind === "decision" && a.args?.state === "resolved") || unread);
  const basis = handled ? a.steps.find((s) => s.reason)?.reason : undefined;
  const undo = async () => {
    setBusy(true);
    setError(null);
    try {
      if (a.change) await api.post("/audit/rule-changes/" + a.seq + "/revert");
      else if (unread) await api.post("/deliveries/" + encodeURIComponent(a.object) + "/unread", { reason: t.unreadReason });
      else await api.post("/items/" + encodeURIComponent(a.object) + "/revert", { event: a.seq });
      setAsking(false);
      onChanged();
    } catch (e) {
      setError(e); // 403/409 以服务端为准
    } finally {
      setBusy(false);
    }
  };
  const c = a.change;
  const can = c ? c.revert.ok : a.revert?.ok;
  const why = c && !c.revert.ok ? <Val k="revertWhy" id={c.revert.why} /> : a.revert && !a.revert.ok ? t.reverted : null;
  const what = c ? (c.command === "policy" ? (c.sections ?? []).map((s) => t.section[s] ?? s).join(t.listSep) : t.command[c.command] ?? null) : null;
  return (
    <li className="activity-row" data-kind={a.kind}>
      <div className="trace-line">
        <span className="who">{a.run?.executor ? <ExecutorLink id={a.run.executor} name={a.run.name} /> : who(a.who)}</span>
        <Clamp lines={2} className="what">
          {what ?? <What e={a} />}
          {a.on && <> · {a.on.gone ? `「${a.on.title || "—"}」` : <Link to={"/items/" + encodeURIComponent(a.on.id)}>{a.on.title || a.on.id}</Link>}</>}
          {a.run && <> · <Link className="run-chip" to={"/runs/" + encodeURIComponent(a.run.id)}>{t.runLink}</Link></>}
          {a.steps.some((s) => s.tombstone) && ` · ${t.hidden}`}
        </Clamp>
        <time className="when" dateTime={a.at} title={new Date(a.at).toLocaleString(locale())}>{near(a.at)}</time>
      </div>
      {handled && (
        <p className="sub" data-testid={"proxy-" + a.seq}>
          <span className="chip">{t.proxyTag}</span>
          {basis && <> {t.basis(basis)}</>}
        </p>
      )}
      {c?.command === "run.steer" && <SteerChange after={c.after} />}
      {c && c.command !== "run.steer" && (
        <dl className="pair">
          <div><dt>{t.before}</dt><dd><Clamp lines={2}><code>{show(c.before, t.none)}</code></Clamp></dd></div>
          <div><dt>{t.after}</dt><dd><Clamp lines={2}><code>{show(c.after, t.none)}</code></Clamp></dd></div>
        </dl>
      )}
      {a.resumed && <p className="sub">{t.resumed}</p>}
      {why && <p className="sub" data-testid={"why-" + a.seq}>{why}</p>}
      {can && !asking && <button type="button" onClick={() => setAsking(true)}>{c ? t.revertRule : t.revert}</button>}
      {can && asking && (
        <div className="actions">
          {!c && <p className="sub">{unread ? t.unreadWhat : t.revertWhat}</p>}
          <button type="button" className="primary" disabled={busy} onClick={() => void undo()}>{t.confirm}</button>
          <button type="button" onClick={() => setAsking(false)}>{t.cancel}</button>
        </div>
      )}
      {error != null && <ErrorNote error={error} />}
      {raw && <code className="raw-id">{[`#${a.seq}`, a.object, a.steps[0]?.type].filter(Boolean).join(" · ")}</code>}
    </li>
  );
}

/** 一组操作记录行（操作记录页与运行轨迹共用）。 */
export function ActivityList({ rows, onChanged, label }: { rows: Activity[]; onChanged: () => void; label: string }) {
  return <ul aria-label={label} className="rows trace activity">{rows.map((a) => <ActivityRow key={a.seq} a={a} onChanged={onChanged} />)}</ul>;
}

function query(f: Filter, before: number) {
  const p = new URLSearchParams({ limit: String(PAGE) });
  if (before) p.set("before", String(before));
  for (const [k, v] of Object.entries(f)) if (v.trim()) p.set(k, v.trim());
  return "/audit/activity?" + p;
}

export function AuditPage() {
  const { api } = useSession();
  const t = useT(strings);
  const label = useLabel();
  const credentials = useNamed("key");
  const agents = useNamed("agent");
  const [params, setParams] = useSearchParams();
  const applied: Filter = { ...EMPTY, ...Object.fromEntries(Object.keys(EMPTY).map((k) => [k, params.get(k) ?? ""])) };
  if (!VIEWS.includes(applied.view)) applied.view = "";
  const key = JSON.stringify(applied);
  const [draft, setDraft] = useState<Filter>(applied);
  const [rows, setRows] = useState<Activity[] | null>(null);
  const [before, setBefore] = useState(0);
  const [error, setError] = useState<unknown>(null);
  const [asking, setAsking] = useState(false);
  const [done, setDone] = useState<string | null>(null);
  const seq = useRef(0); // 换筛选后丢弃迟到的旧响应

  const load = useCallback(async (from: number) => {
    const me = ++seq.current;
    try {
      const r = await api.get<Page>(query(JSON.parse(key) as Filter, from));
      if (me !== seq.current) return;
      setError(null);
      setBefore(r.before ?? 0);
      setRows((prev) => (from ? [...(prev ?? []), ...r.entries] : r.entries));
    } catch (e) {
      if (me !== seq.current) return;
      setRows(null); // 出错时不保留旧列表，避免把过期结果当成当前筛选的结果
      setError(e);
    }
  }, [api, key]);
  const autonomy = applied.view === "autonomy"; // 替你定的：另一份数据（GET /decisions/autonomous），不走操作记录的筛选
  useEffect(() => { setDraft(JSON.parse(key)); if (!autonomy) void load(0); }, [load, key, autonomy]);

  const apply = (f: Filter) => {
    setDone(null);
    setAsking(false);
    setParams(Object.fromEntries(Object.entries(f).filter(([, v]) => v.trim())), { replace: true });
  };
  const submit = (e: FormEvent) => { e.preventDefault(); apply(draft); };
  const revertAll = async () => {
    setAsking(false);
    setError(null);
    try {
      const r = await api.post<{ results: { seq: number; ok: boolean }[] }>("/audit/rule-changes/revert", { agent: applied.agent });
      const ok = r.results.filter((x) => x.ok).length;
      setDone(t.allDone(ok, r.results.length - ok));
      await load(0);
    } catch (e) {
      setError(e);
    }
  };
  const types = [...EVENT, ...EVENT_INTERNAL];
  const picked = agents.find((a) => a.id === applied.agent);

  return (
    <main>
      <PageHead lede={t.lede}>{t.title}</PageHead>
      <div className="seg" role="group" aria-label={t.events}>
        {VIEWS.map((v) => (
          <button key={v || "all"} type="button" aria-pressed={applied.view === v} onClick={() => apply({ ...applied, view: v })}>{t.views[v || "all"]}</button>
        ))}
      </div>
      {t.viewHint[applied.view || "all"] && <p className="sub">{t.viewHint[applied.view || "all"]}</p>}
      {autonomy && <AutonomousList />}
      {!autonomy && (<>
      <form className="panel inline" onSubmit={submit}>
        <label>
          {t.agent}
          <select value={draft.agent} onChange={(e) => apply({ ...applied, agent: e.target.value })}>
            <option value="">{t.allAgents}</option>
            {draft.agent && !agents.some((a) => a.id === draft.agent) && <option value={draft.agent}>{draft.agent}</option>}
            {agents.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
          </select>
        </label>
        <details open={!!(draft.actor || draft.object || draft.type || draft.run)}>
          <summary>{t.advanced}</summary>
          <label>
            {t.actor}
            <select value={draft.actor} onChange={(e) => setDraft({ ...draft, actor: e.target.value })}>
              <option value="">{t.anyone}</option>
              <option value={OWNER}>{t.you}</option>
              {credentials.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
            </select>
          </label>
          <label>
            {t.type}
            <select value={draft.type} onChange={(e) => setDraft({ ...draft, type: e.target.value })}>
              <option value="">{t.anything}</option>
              {GROUPS.map((g) => {
                const list = types.filter((x) => groupOf(x) === g);
                return list.length ? (
                  <optgroup key={g} label={t.typeGroups[g]}>
                    {list.map((x) => <option key={x} value={x}>{label("event", x)}</option>)}
                  </optgroup>
                ) : null;
              })}
            </select>
          </label>
          <label>
            {t.object}
            <input value={draft.object} onChange={(e) => setDraft({ ...draft, object: e.target.value })} />
          </label>
          <div className="actions">
            <button type="submit">{t.filter}</button>
            <button type="button" onClick={() => apply({ ...EMPTY, view: applied.view })}>{t.clear}</button>
          </div>
        </details>
        {applied.view === "rules" && applied.agent && !asking && <button type="button" onClick={() => setAsking(true)}>{t.revertAll(picked?.name || applied.agent)}</button>}
        {applied.view === "rules" && applied.agent && asking && (
          <span className="actions">
            <button type="button" className="danger" onClick={() => void revertAll()}>{t.confirmAll}</button>
            <button type="button" onClick={() => setAsking(false)}>{t.cancel}</button>
          </span>
        )}
      </form>
      {done && <p role="status">{done}</p>}
      {error != null && <ErrorNote error={error} />}
      {!rows && error == null && <Skeleton label={t.loading} />}
      {rows && !rows.length && <EmptyState title={t.empty} />}
      {rows && rows.length > 0 && <ActivityList rows={rows} label={t.events} onChanged={() => void load(0)} />}
      {rows && before > 0 && <button type="button" onClick={() => void load(before)}>{t.more}</button>}
      </>)}
    </main>
  );
}
