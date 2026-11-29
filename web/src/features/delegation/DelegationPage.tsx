import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { EmptyState, MarkdownInline, Skeleton, StatusTag, statusOf } from "../../app/ui";
import { ApiError } from "../../app/api";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { common } from "../../app/strings";
import { codeText, lang, locale, useT } from "../../app/i18n";
import { strings } from "./strings";
import { Val, useLabel } from "../../app/values";
import { useNames } from "../../app/names";
import { evidenceEntries, type Evidence } from "../../app/evidence";

// 形状对应 GET /v1/items?kind=delegation、GET /v1/audit/events?type=delegation.reported、GET /v1/executors?project=、
// PATCH /v1/items/{id}（改派，If-Match）、POST /v1/delegations（重新委派）。
// 项目允许的执行者（§14.7）由服务端校验；本页只显示"是否允许"提示与服务端拒绝的原因，不在前端做判定。
interface Child {
  id: string;
  phase: string;
  version: number;
  title: string;
  status_label?: string;
  project?: string;
  assignee?: string;
}
interface Report { outcome: string; summary: string; evidence: Evidence }
interface Step { seq: number; type: string; object: string; at: string; payload?: { report?: Report } }
interface Executor { id: string; kind: string; host?: string; allowed?: boolean }

const PAGE = 500;
const TERMINAL = new Set(["done", "dropped"]);

const msg = (e: unknown) => {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : "request failed";
  const t = strings[lang()];
  const allowed = e.body.allowed ? t.allowedTail(e.body.allowed.length ? e.body.allowed.join(common[lang()].listSep) : t.ownerOnly) : "";
  return codeText(e.body) + allowed;
};

function Row({ c, report, kinds, stalled, onDone }: { c: Child; report?: Step; kinds: Map<string, string>; stalled: boolean; onDone: () => Promise<void> }) {
  const { api } = useSession();
  const t = useT(strings);
  const label = useLabel();
  const projectName = useNames("project");
  const [mode, setMode] = useState<"reassign" | "redelegate" | null>(null);
  const [execs, setExecs] = useState<Executor[]>([]);
  const [pick, setPick] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const r = report?.payload?.report;
  const ev = evidenceEntries(r?.evidence);
  const terminal = TERMINAL.has(c.phase);

  const open = async (m: "reassign" | "redelegate") => {
    setError(null);
    setMode(m);
    setPick("");
    try {
      const q = c.project ? `?project=${encodeURIComponent(c.project)}` : "";
      setExecs((await api.get<{ executors: Executor[] }>("/executors" + q)).executors);
    } catch (e) {
      setError(msg(e));
    }
  };

  const submit = async () => {
    setBusy(true);
    setError(null);
    try {
      if (mode === "reassign") {
        await api.patch(`/items/${encodeURIComponent(c.id)}`, { assignee: pick, reason: "reassigned from web" }, { "If-Match": String(c.version) });
      } else {
        const { relations } = await api.get<{ relations: { type: string; from: string; to: string }[] }>(`/items/${encodeURIComponent(c.id)}`);
        const parent = relations.find((x) => x.type === "parent" && x.from === c.id)?.to;
        if (!parent) throw new Error(t.noParent);
        await api.post("/delegations", { parent, assignee: pick, title: c.title, reason: "re-delegated from web" });
      }
      setMode(null);
      await onDone();
    } catch (e) {
      setError(msg(e)); // 含 21（名单外）、409（版本冲突）：以服务端判定为准
    } finally {
      setBusy(false);
    }
  };

  return (
    <article aria-label={c.title} id={"d-" + c.id}>
      <h3><Link to={"/items/" + encodeURIComponent(c.id)}>{c.title}</Link></h3>
      <p className="meta">
        {t.executor}
        <strong>{c.assignee ?? t.unassigned}</strong>
        {c.assignee && kinds.get(c.assignee) && <span className="sub"> · <Val k="executorKind" id={kinds.get(c.assignee)} /></span>}
        {t.state}
        <StatusTag status={statusOf(c.phase)} />
        {c.project && t.project(projectName(c.project))}
        {stalled && <> <span className="badge warn">{t.stalled}</span></>}
      </p>
      <p>
        {t.progress}
        {c.status_label ? <MarkdownInline source={c.status_label} /> : t.noReport}
        {r && t.report(label("outcome", r.outcome), new Date(report!.at).toLocaleString(locale()))}
      </p>
      {ev.length > 0 && (
        <ul aria-label={t.evidence}>
          {ev.map(([k, v], i) => <li key={i}>{k === "branch" ? t.branch : k === "link" ? t.link : k === "pr" ? "PR" : k}{t.colon}{v}</li>)}
        </ul>
      )}
      {!mode && (
        <div className="actions">
          <button onClick={() => open(terminal ? "redelegate" : "reassign")}>{terminal ? t.redelegate : t.reassign}</button>
        </div>
      )}
      {mode && (
        <div className="actions">
          <select aria-label={t.target} value={pick} onChange={(e) => setPick(e.target.value)}>
            <option value="">{t.pickExecutor}</option>
            {execs.map((x) => (
              // 名单外的仍可选：是否允许由服务端判定（§14.7），这里只标出来。
              <option key={x.id} value={x.id}>
                {[x.id, x.kind && label("executorKind", x.kind), x.host].filter(Boolean).join(" · ")}
                {x.allowed === false ? t.notAllowed : ""}
              </option>
            ))}
          </select>
          <button disabled={!pick || busy} onClick={submit}>
            {t.confirm(mode === "reassign" ? t.reassign : t.redelegate)}
          </button>
          <button disabled={busy} onClick={() => setMode(null)}>
            {t.cancel}
          </button>
        </div>
      )}
      {error && <div role="alert">{error}</div>}
    </article>
  );
}

// 派给执行者的活（界面设计 §9.6）：「执行者」入口的「委派」页签；状态页「久无回音」、委派事项详情也链到这里。
// Agent 后台运行看诊断 › 运行记录与事项详情的讨论。判定都在服务端，本页只读并提供改派、重新委派。
export function DelegationPage() {
  const { api } = useSession();
  const t = useT(strings);
  const [items, setItems] = useState<Child[] | null>(null);
  const [reports, setReports] = useState<Map<string, Step>>(new Map());
  const [kinds, setKinds] = useState<Map<string, string>>(new Map());
  const [stalled, setStalled] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const { items } = await api.get<{ items: Child[] }>("/items?kind=delegation");
      const latest = new Map<string, Step>();
      for (let after = 0; ; ) {
        const { events } = await api.get<{ events: Step[] }>(`/audit/events?type=delegation.reported&after=${after}&limit=${PAGE}`);
        for (const s of events) latest.set(s.object, s); // 序号升序，后者覆盖前者
        if (events.length < PAGE) break;
        after = events[events.length - 1].seq;
      }
      setReports(latest);
      setItems(items);
      setError(null);
    } catch (e) {
      setError(msg(e));
    }
  }, [api]);

  useEffect(() => {
    load();
  }, [load]);
  // 执行者种类与「久无回音」只是显示上的补充：取不到就不显示，不挡列表。久无回音的判定在内核（健康信号 stalled_delegations）。
  useEffect(() => {
    api.get<{ executors: Executor[] }>("/executors").then((r) => setKinds(new Map(r.executors.map((x) => [x.id, x.kind]))), () => {});
    api.get<{ signals: { id: string; detail?: unknown }[] }>("/health").then((r) => {
      const d = r.signals.find((s) => s.id === "stalled_delegations")?.detail;
      setStalled(new Set(Array.isArray(d) ? d.filter((x): x is string => typeof x === "string") : []));
    }, () => {});
  }, [api]);

  return (
    <main>
      <PageHead>{t.title}</PageHead>
      {error && (
        <div role="alert">
          {error} <button onClick={load}>{t.retry}</button>
        </div>
      )}
      {items === null ? (
        !error && <Skeleton label={t.loading} />
      ) : items.length === 0 ? (
        <EmptyState title={t.empty} />
      ) : (
        items.map((c) => <Row key={c.id} c={c} report={reports.get(c.id)} kinds={kinds} stalled={stalled.has(c.id)} onDone={load} />)
      )}
    </main>
  );
}
