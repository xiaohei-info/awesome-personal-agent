import { useCallback, useEffect, useRef, useState } from "react";
import { EmptyState, Skeleton } from "../../app/ui";
import { Link, Route, Routes, useParams, useSearchParams } from "react-router-dom";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { locale, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useItemTitle, useNamed, useNames } from "../../app/names";
import { useRaw } from "../../app/raw";
import { useLabel, Val } from "../../app/values";
import { inFlight, took, type ItemRef, type Origin, type RunSnapshot } from "../../app/running";
import { ExecutorLink, ModelLine, StopRun } from "../executors/RunBits";
import { ActivityList, type Activity } from "../audit/AuditPage";
import { strings } from "./strings";

// 诊断 › 运行记录（设计 §6.11，附录 B.2）：GET /v1/runs?state=&category=&agent=&executor=&before=&limit=，按入队顺序升序，本页倒过来当日志读。
// 一行一次运行，点开是它的轨迹 /runs/<id>（GET /v1/runs/{id}/trace）：谁发起、为哪件事、哪个执行者、实际生效的模型与思考档、
// 这次运行写下的每一行；在途的可以停止。连续成功的同一来源拉取折成一组。
type Run = RunSnapshot & { runner?: string; harness?: string; session_id?: string; access?: string; selection_source?: string; basis?: { policy_version: number; rule_id?: string } };
interface Trail { run: Run; item?: ItemRef; origin?: Origin; host?: string; label?: string; entries: Activity[] }

const PAGE = 100;
const KINDS = { all: "", source: "source", agent: "task,background" } as const;
type Kind = keyof typeof KINDS;
const FAILED = "failed,timeout";

const at = (s?: string) => (s ? new Date(s).toLocaleString(locale()) : "—");
const tone = (state: string) => (state === "succeeded" ? " ok" : state === "failed" ? " bad" : state === "timeout" || state === "stopped" || state === "interrupted" ? " warn" : "");
const isItemRun = (r: Run) => r.category === "background" || r.category === "task";

/** 同一来源连续成功的拉取折成一组；失败、超时与其他运行永远单独一行。 */
function fold(runs: Run[]): Run[][] {
  const out: Run[][] = [];
  for (const r of runs) {
    const last = out[out.length - 1];
    const quiet = r.category === "source" && r.state === "succeeded";
    if (quiet && last && last[0].category === "source" && last[0].state === "succeeded" && last[0].target === r.target) last.push(r);
    else out.push([r]);
  }
  return out;
}

function What({ r, n }: { r: Run; n?: number }) {
  const t = useT(strings);
  const label = useLabel();
  const source = useNames("source");
  const title = useItemTitle(isItemRun(r) ? r.target : null);
  if (r.category === "source") return <>{t.pull(source(r.target))}{n ? ` · ${t.pullOk(n)}` : ""}</>;
  if (r.category === "background") return <>{t.background(title)}</>;
  if (r.category === "task") return <>{t.task(title)}</>;
  return <>{label("runCategory", r.category)}</>;
}

/** 一行日志：时间 · 做了什么 · 结果 · 用时；整行点进这次运行的轨迹。group 多于一条时是折叠的连续成功拉取，就地展开。 */
function Line({ runs }: { runs: Run[] }) {
  const [open, setOpen] = useState(false);
  const r = runs[0];
  const many = runs.length > 1;
  const body = (
    <>
      <time className="when" dateTime={r.started_at ?? r.finished_at}>{at(r.started_at ?? r.finished_at)}</time>
      <span className="what">{r.agent_name && r.agent_name + " · "}<What r={r} n={many ? runs.length : undefined} /></span>
      <strong className={"badge result" + tone(r.state)}><Val k="runState" id={r.state} /></strong>
      <span className="took">{many ? "" : took(r.started_at, r.finished_at)}</span>
    </>
  );
  return (
    <li>
      {many ? (
        <button type="button" className="quiet log-line" aria-expanded={open} onClick={() => setOpen(!open)}>{body}</button>
      ) : (
        <Link className="log-line" to={"/runs/" + encodeURIComponent(r.id)}>{body}</Link>
      )}
      {open && many && <ul className="log-children">{runs.map((x) => <Line key={x.id} runs={[x]} />)}</ul>}
    </li>
  );
}

export function RunsPage() {
  return (
    <Routes>
      <Route index element={<RunList />} />
      <Route path=":id" element={<RunTrail />} />
    </Routes>
  );
}

function RunList() {
  const { api } = useSession();
  const t = useT(strings);
  const [runs, setRuns] = useState<Run[] | null>(null);
  const [more, setMore] = useState(false);
  const [params, setParams] = useSearchParams();
  const [kind, setKind] = useState<Kind>(() => (params.get("kind") ?? "all") in KINDS ? (params.get("kind") as Kind) : "all");
  const [failedOnly, setFailedOnly] = useState(false);
  const timeoutOnly = params.get("state") === "timeout";
  const executor = params.get("executor") ?? "";
  const agent = params.get("agent") ?? "";
  const agents = useNamed("agent");
  const executorName = useNames("executor");
  const selectedIds = (params.get("ids") ?? "").split(",").map((s) => s.trim()).filter(Boolean);
  const idsKey = selectedIds.join(",");
  const [error, setError] = useState<unknown>(null);
  const seq = useRef(0); // 换筛选后丢弃迟到的旧响应

  const drop = (...keys: string[]) => {
    const next = new URLSearchParams(params);
    for (const k of keys) next.delete(k);
    setParams(next);
  };

  const load = useCallback(async (before?: string) => {
    const me = ++seq.current;
    const p = new URLSearchParams({ limit: String(PAGE) });
    if (KINDS[kind]) p.set("category", KINDS[kind]);
    if (timeoutOnly) p.set("state", "timeout");
    else if (failedOnly) p.set("state", FAILED);
    if (executor) p.set("executor", executor);
    if (agent) p.set("agent", agent);
    if (before) p.set("before", before);
    try {
      const page = (await api.get<{ runs: Run[] }>("/runs?" + p)).runs;
      if (me !== seq.current) return;
      setError(null);
      setMore(page.length === PAGE && !idsKey);
      const idSet = idsKey ? new Set(idsKey.split(",")) : null;
      const filtered = idSet ? page.filter((r) => idSet.has(r.id)) : page;
      setRuns((prev) => (before ? [...(prev ?? []), ...filtered.reverse()] : filtered.reverse()));
    } catch (e) {
      if (me !== seq.current) return;
      setRuns(null); // 出错时不保留旧列表，避免把过期结果当成当前筛选的结果
      setMore(false);
      setError(e);
    }
  }, [api, kind, failedOnly, timeoutOnly, idsKey, executor, agent]);

  useEffect(() => {
    void load();
  }, [load]);

  const who = executor ? executorName(executor) : agent ? agents.find((a) => a.id === agent)?.name ?? agent : "";
  return (
    <main>
      <PageHead lede={t.lede2}>{t.title}</PageHead>
      {(timeoutOnly || selectedIds.length > 0) && (
        <p role="note" className="panel">
          {selectedIds.length > 0 ? t.timeoutFilter(selectedIds.length) : t.timeoutOnly}{" "}
          <span className="sub">{t.timeoutKept}</span>{" "}
          <button type="button" className="quiet" onClick={() => drop("state", "ids")}>{t.showAll}</button>
        </p>
      )}
      {who && (
        <p role="note" className="panel">
          {t.filterExecutor(who)} <button type="button" className="quiet" onClick={() => drop("executor", "agent")}>{t.showAll}</button>
        </p>
      )}
      <div className="filters">
        <label>
          {t.kind}
          <select value={kind} onChange={(e) => setKind(e.target.value as Kind)}>
            {(Object.keys(KINDS) as Kind[]).map((k) => <option key={k} value={k}>{t.kinds[k]}</option>)}
          </select>
        </label>
        <label>
          <input
            type="checkbox"
            checked={failedOnly || timeoutOnly}
            onChange={(e) => {
              if (timeoutOnly || selectedIds.length > 0) drop("state", "ids");
              setFailedOnly(e.target.checked);
            }}
          /> {t.failedOnly}
        </label>
      </div>
      {error != null && (
        <div>
          <ErrorNote error={error} /> <button onClick={() => void load()}>{t.reload}</button>
        </div>
      )}
      {runs === null ? (
        error == null && <Skeleton label={t.loading} />
      ) : runs.length === 0 ? (
        <EmptyState title={t.empty} />
      ) : (
        <ul aria-label={t.log} className="rows log">
          {fold(runs).map((g) => <Line key={g[0].id} runs={g} />)}
        </ul>
      )}
      {more && runs && <button onClick={() => void load(runs[runs.length - 1].id)}>{t.more}</button>}
    </main>
  );
}

/** 谁发起的一句话。 */
export function useOriginText() {
  const t = useT(strings);
  const agents = useNamed("agent");
  return (o?: Origin) => {
    if (!o) return t.origins.unknown;
    if (o.kind === "session" && o.agent) return t.originAgent(agents.find((a) => a.id === o.agent)?.name ?? o.agent);
    return t.origins[o.kind] ?? t.origins.unknown;
  };
}

/** /runs/<id>：一次运行的轨迹。 */
function RunTrail() {
  const { id = "" } = useParams();
  const t = useT(strings);
  const label = useLabel();
  const raw = useRaw();
  const origin = useOriginText();
  const { api } = useSession();
  const [data, setData] = useState<Trail | null>(null);
  const [error, setError] = useState<unknown>(null);
  const load = useCallback(() => {
    api.get<Trail>("/runs/" + encodeURIComponent(id) + "/trace").then((d) => { setData(d); setError(null); }, setError);
  }, [api, id]);
  useEffect(load, [load]);
  if (error != null) return <main><p className="backbar"><Link to="/runs">{t.back}</Link></p><ErrorNote error={error} /></main>;
  if (!data) return <main><Skeleton shape="card" label={t.loading} /></main>;
  const r = data.run;
  const stoppable = inFlight(r.state) && isItemRun(r);
  return (
    <main>
      <p className="backbar"><Link to="/runs">{t.back}</Link></p>
      <PageHead>
        {data.item ? <Link to={"/items/" + encodeURIComponent(data.item.id)}>{data.item.title || data.item.id}</Link> : <What r={r} />}
      </PageHead>
      <div className="detail-cols">
        <div className="detail-main">
          <section aria-label={t.did} className="panel stack">
            <h2>{t.did}</h2>
            {data.entries.length ? <ActivityList rows={data.entries} label={t.did} onChanged={load} /> : <p className="sub">{t.didNothing}</p>}
          </section>
        </div>
        <aside className="detail-side" aria-label={t.log}>
          <dl className="props">
            <dt>{t.stateField}</dt>
            <dd><strong className={"badge result" + tone(r.state)}><Val k="runState" id={r.state} /></strong>{stoppable && <> <StopRun run={r.id} onStopped={load} /></>}</dd>
            <dt>{t.origin}</dt><dd>{origin(data.origin)}</dd>
            {r.executor && <><dt>{t.executorField}</dt><dd><ExecutorLink id={r.executor} name={data.label || r.agent_name} /></dd></>}
            {(r.executor || data.host) && <><dt>{t.hostField}</dt><dd>{data.host || t.thisHost}</dd></>}
            {r.agent_id && <><dt>{t.modelField}</dt><dd><ModelLine run={r} /></dd></>}
            {r.permission_cap && <><dt>{t.capField}</dt><dd>{label("perm", r.permission_cap)}</dd></>}
            {r.started_at && <><dt>{t.startedField}</dt><dd>{at(r.started_at)}</dd></>}
            {r.finished_at && <><dt>{t.tookField}</dt><dd>{took(r.started_at, r.finished_at)}</dd></>}
            {r.exit_code !== undefined && <><dt>{t.exitField}</dt><dd>{r.exit_code}</dd></>}
            {r.timeout ? <><dt>{t.limitField}</dt><dd>{t.runLimit(r.timeout)}</dd></> : null}
            {(r.chain_depth ?? 0) > 0 && <><dt>{t.depthField}</dt><dd>{r.chain_depth}</dd></>}
          </dl>
          {r.state === "timeout" && <p className="sub">{t.timeoutKept}</p>}
          {raw && <code className="raw-id">{[r.id, r.target, r.harness, r.runner, r.launch, r.session_id, r.basis ? `policy v${r.basis.policy_version}` : ""].filter(Boolean).join(" · ")}</code>}
        </aside>
      </div>
    </main>
  );
}
