import { useCallback, useEffect, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { EmptyState, Skeleton } from "../../app/ui";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { errorText as msg, locale, useLang, useT } from "../../app/i18n";
import { Val } from "../../app/values";
import { useRunning, type RunSnapshot } from "../../app/running";
import { executorName, type Executor } from "./ExecutorPick";
import { ModelLine } from "./RunBits";
import { runBits, strings as pageStrings } from "./strings";

// 执行者详情（/executors/<id>，界面设计 §9.6）：任何地方点执行者名都到这里。声明与主机、默认的模型与思考档（可覆盖项即改即存）、
// 工具档、在跑的活、最近的运行与用量。数据来自 GET /v1/executors、/v1/runs?executor=、/v1/runs/active 与 /v1/usage，只按服务端字段显示。
interface UsageRow { part: string; agent?: string; requests: number; input_tokens: number; output_tokens: number }

export function ExecutorDetail() {
  const { id = "" } = useParams();
  const t = useT(runBits);
  const p = useT(pageStrings);
  const lang = useLang();
  const { api } = useSession();
  const { active } = useRunning();
  const [e, setE] = useState<Executor | null | undefined>(undefined);
  const [runs, setRuns] = useState<RunSnapshot[] | null>(null);
  const [usage, setUsage] = useState<UsageRow[]>([]);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const { executors } = await api.get<{ executors: Executor[] }>("/executors");
      setE(executors.find((x) => x.id === id) ?? null);
      setError(null);
    } catch (err) {
      setError(msg(err));
    }
  }, [api, id]);
  useEffect(() => { void load(); }, [load]);
  useEffect(() => {
    api.get<{ runs: RunSnapshot[] }>("/runs?executor=" + encodeURIComponent(id) + "&limit=10").then((r) => setRuns([...r.runs].reverse()), () => setRuns([]));
    api.get<{ rows: UsageRow[] }>("/usage?days=7").then((r) => setUsage(r.rows ?? []), () => setUsage([]));
  }, [api, id]);

  const setDefault = async (key: string, value: string) => {
    if (!e) return;
    try {
      await api.put("/executors/" + encodeURIComponent(e.id) + "/overrides", { values: { ...(e.overrides ?? {}), [key]: value } });
      await load();
    } catch (err) {
      setError(msg(err));
    }
  };

  if (e === undefined && !error) return <main><Skeleton shape="card" label={p.loading} /></main>;
  if (e === null) return <main><p className="backbar"><Link to="/executors">{t.back}</Link></p><EmptyState title={t.notFound} /></main>;
  const name = e ? executorName(e) : id;
  const mine = (active ?? []).filter((a) => a.executor === id);
  // 用量按显示名归：运行快照记的是执行者的显示名（kernel/usage 的 agent）。
  const used = usage.filter((u) => u.part === "agent" && u.agent === name);
  const tokens = used.reduce((n, u) => n + u.input_tokens + u.output_tokens, 0);
  const cap = runs?.find((r) => r.permission_cap)?.permission_cap;
  const when = (s?: string) => (s ? new Date(s).toLocaleString(locale(), { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" }) : "");
  return (
    <main>
      <p className="backbar"><Link to="/executors">{t.back}</Link></p>
      <PageHead>{name}</PageHead>
      {error && <div role="alert">{error}</div>}
      {e && (
        <div className="detail-cols">
          <div className="detail-main">
            <section aria-label={t.defaults} className="panel stack">
              <h2>{t.defaults}</h2>
              {e.startable && Object.keys(e.overridable ?? {}).length > 0 ? (
                <>
                  <p className="sub">{t.defaultsHint}</p>
                  <div className="row">
                    {Object.entries(e.overridable!).sort(([a], [b]) => a.localeCompare(b)).map(([key, o]) => (
                      <label key={key}>
                        {lang === "zh" ? o.label.zh : o.label.en}{" "}
                        <select value={e.overrides?.[key] ?? ""} onChange={(ev) => void setDefault(key, ev.target.value)}>
                          <option value="">{p.asDeclared}</option>
                          {o.choices.map((c) => <option key={c} value={c}>{c}</option>)}
                        </select>
                      </label>
                    ))}
                  </div>
                </>
              ) : <p className="sub">{t.noOverrides}</p>}
            </section>
            <section aria-label={t.running} className="panel stack">
              <h2>{t.running}</h2>
              {mine.length ? (
                <ul className="rows">
                  {mine.map((a) => (
                    <li key={a.run?.id ?? a.dispatch}>
                      {a.item ? <Link to={"/items/" + encodeURIComponent(a.item.id)}>{a.item.title || a.item.id}</Link> : a.dispatch}
                      {a.run && <> · <Link to={"/runs/" + encodeURIComponent(a.run.id)}><Val k="runState" id={a.run.state} /></Link></>}
                    </li>
                  ))}
                </ul>
              ) : <p className="sub">{t.noneRunning}</p>}
            </section>
            <section aria-label={t.recent} className="panel stack">
              <h2>{t.recent}</h2>
              {runs === null ? <Skeleton label={p.loading} /> : runs.length ? (
                <ul className="rows">
                  {runs.map((r) => (
                    <li key={r.id}>
                      <Link to={"/runs/" + encodeURIComponent(r.id)}>{when(r.started_at ?? r.finished_at)}</Link>{" "}
                      <span className="badge plain"><Val k="runState" id={r.state} /></span> <ModelLine run={r} />
                    </li>
                  ))}
                </ul>
              ) : <p className="sub">{t.noRuns}</p>}
              <Link to={"/runs?executor=" + encodeURIComponent(id)}>{t.seeAllRuns}</Link>
            </section>
          </div>
          <aside className="detail-side" aria-label={name}>
            <dl className="props">
              {e.agent && <><dt>{t.agent}</dt><dd>{e.harness ? <Link to={"/settings/agents/" + encodeURIComponent(e.harness)}>{e.agent}</Link> : e.agent}</dd></>}
              <dt>{t.host}</dt><dd>{e.remote ? p.remote(e.host ?? "") : e.host || t.thisHost}</dd>
              {e.kind && <><dt>{t.kind}</dt><dd><Val k="executorKind" id={e.kind} /></dd></>}
              {cap && <><dt>{t.cap}</dt><dd><Val k="perm" id={cap} /></dd></>}
              <dt>{t.usage}</dt><dd>{tokens ? tokens.toLocaleString(locale()) : "—"} <Link to="/usage">{t.seeUsage}</Link></dd>
            </dl>
          </aside>
        </div>
      )}
    </main>
  );
}
