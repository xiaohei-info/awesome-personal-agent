import { RejectionNote, type Rejection } from "../decisions/RejectionNote";
import { LastRunNote } from "./LastRunNote";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, Route, Routes, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { isMaterialId } from "../../app/relations";
import { AttachedMessages } from "../attached-messages";
import { BriefBody } from "../briefs/BriefBody";
import { FlowCard, isFlow } from "./Flow";
import { ObligationList } from "../flows/ObligationList";
import { ProgressForm } from "../today/ProgressForm";
import { locale, useT } from "../../app/i18n";
import { strings } from "./strings";
import { Pick, Val, useLabel } from "../../app/values";
import { ErrorNote } from "../../app/errors";
import { EntityPick, ItemPick, useItemTitle, useNamed, useNames } from "../../app/names";
import { ViewTable, useViews } from "./TypeViews";
import { QuestionCard, useAnswer, type Answer, type AskerInfo, type DecisionItem } from "../decisions/DecisionsPage";
import { TraceView, type TraceData } from "../trace/Trace";
import { useRaw } from "../../app/raw";
import { useRunning, type RunSnapshot } from "../../app/running";
import type { AttachedMessage } from "../attached-messages/AttachedMessages";
import { RunSide } from "./RunSide";
import { ItemMaterials, MATERIAL_RELATIONS, type MaterialRel, type MaterialRow } from "./ItemMaterials";
import { linkTitle, readPrefill, registrable, withLink, type Vault } from "./prefill";
import { ItemRow, useCircleDone } from "./ItemRow";
import { Discussion, type Said } from "./Discussion";
import { SearchResults } from "./SearchResults";
import { ParentLink, SubItems, childrenOf, parentOf } from "./SubItems";
import { Board, LayoutSwitch, WaitingFields, useLayout, waitingOf } from "./Board";
import { DeleteItem } from "./DeleteItem";
import { ScheduleBlock, SlotFields, slotForm, slotValue } from "./ScheduleBlock";
import { deadlineText, deadlineValue, isDeadlineOverdue, isPlanOverdue, useHostClock } from "./schedule";
import { ApiError } from "../../app/api";
import { Disclosure, EmptyState, ErrorBoundary, LIST_KEYS, LongText, PeekPanel, Skeleton, StatusLegend, StatusTag, useListKeys, usePageKeys, usePeek, useStatusOf } from "../../app/ui";

// 形状对应 GET /v1/items、/v1/items/{id}、/v1/why/{id}（附录 B.2）。校验、授权、版本冲突、阶段进入约束都在服务端，
// 本页只搬运输入并显示服务端的错误原因。
export interface Item {
  preferred_executor?: string;
  /** 委派子事项的执行者。 */
  assignee?: string;
  id: string;
  phase: string;
  version: number;
  kind: string;
  title: string;
  status_label?: string;
  priority?: string;
  project?: string;
  tags?: string[];
  deadline?: string | null;
  planned_for?: string;
  planned_slot?: string;
  daily_at?: string;
  body?: string;
  spec?: { sections?: { project?: string; title?: string; body: string }[] };
  waiting_on?: { kind: string; ref: string };
  ask?: DecisionItem["ask"];
  origin?: { source: string; ref?: string };
  created_at?: string;
  updated_at?: string;
}
interface Relation { type: string; from: string; to: string }
export interface Step {
  seq: number;
  type: string;
  actor: { type: string; principal: string; via: string };
  at: string;
  reason?: string;
}

const REL_TYPES = ["relates", "parent", "blocks", "derived_from", "supersedes"];


/** 每个变更的操作者徽章：谁、从哪个入口。 */
export function ActorBadge({ actor }: { actor: Step["actor"] }) {
  const t = useT(strings);
  const label = useLabel();
  const credential = useNames("credential");
  const key = useNames("key");
  // agent 显示它所属 Agent 的名字，钥匙名放在悬停里；本人与系统不再重复显示身份串。
  const who = actor.type === "agent" ? credential(actor.principal) : "";
  return (
    <span aria-label={t.actorLabel} data-actor={actor.type} className="badge plain" title={who ? key(actor.principal) : undefined}>
      {[label("actorType", actor.type), label("via", actor.via), who].filter(Boolean).join(" · ")}
    </span>
  );
}

export function ItemsPage() {
  return (
    <Routes>
      <Route index element={<ItemList />} />
      <Route path="new" element={<NewItem />} />
      <Route path=":id" element={<ItemDetail />} />
    </Routes>
  );
}

// 事项列表的筛选维度：全文、排序、计划日期在服务端做（与 CLI、HTTP 一致）；其余在取回的列表上筛和数。
// shortcut: 一次取回全部事项再分页，个人规模（数百条）够用；上万条时要服务端分页。
const PAGE_SIZE = 50;
const DIMS = ["project", "kind", "phase", "priority", "planned", "origin", "tag"] as const;
type Dim = (typeof DIMS)[number];
// 检索时服务端能筛的维度（GET /search 的 project、phase、kind、tag）。
const SEARCH_DIMS: Dim[] = ["project", "phase", "kind", "tag"];
const NONE = "-";
// 阶段默认「进行中」（open，不含等待中）：地址里没有 phase 就是它；选「全部」时写 phase=all，刷新与返回都保持所选。
const PHASE_DEFAULT = "open", PHASE_ALL = "all";
// 来源按 origin.source 归组；定时安排建的（instance:<实例>）合成一组。
const originKey = (s?: string) => (!s ? NONE : s.startsWith("instance:") ? "instance:" : s);
const valuesOf = (i: Item, d: Dim): string[] =>
  d === "tag" ? i.tags ?? []
  : d === "planned" ? [i.planned_for ? "yes" : "no"]
  : d === "origin" ? [originKey(i.origin?.source)]
  : [(i[d] as string | undefined) || NONE];
const keep = (i: Item, f: Partial<Record<Dim, string>>, skip?: Dim) => DIMS.every((d) => d === skip || !f[d] || valuesOf(i, d).includes(f[d]!));
// 列表按项目分组（同工作台任务库「按业务」）：组按项目列表的顺序，没归项目的排最后。
// 默认排序同任务库：先按阶段（进行中 → 等你决定 → 在等 → 建议 → 已完成 → 不做了），再按优先级；选了别的排序就照服务端的顺序。
const PHASE_RANK = ["open", "needs_input", "review", "waiting", "proposed", "done", "dropped"];
const PRIORITY_RANK = ["urgent", "high", "normal", "low"];
const rank = (list: string[], v: string) => (list.indexOf(v) + list.length + 1) % (list.length + 1);
export function arrange(items: Item[], projects: string[], serverSort: boolean): Item[] {
  const group = (i: Item) => (i.project ? rank(projects, i.project) : projects.length + 1);
  return [...items].sort((a, b) => group(a) - group(b)
    || (serverSort ? 0 : rank(PHASE_RANK, a.phase) - rank(PHASE_RANK, b.phase) || rank(PRIORITY_RANK, a.priority || "normal") - rank(PRIORITY_RANK, b.priority || "normal")));
}

function ItemList() {
  const t = useT(strings);
  const { api } = useSession();
  const location = useLocation();
  const [params, setParams] = useSearchParams();
  const [items, setItems] = useState<Item[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const views = useViews(api);
  const label = useLabel();
  const project = useNames("project");
  const source = useNames("source");
  const { utc_offset: offset, today } = useHostClock(api);
  const get = (k: string) => params.get(k) ?? "";
  const q = get("q"), sort = get("sort"), plannedFor = get("date"), after = get("after"), before = get("before");
  // 搜索框有字时进入检索：列表换成统一检索的命中（SearchResults），筛选只留检索支持的项目、阶段、类型与变更时间。
  const searching = !!q.trim();
  const view = views.find((x) => x.key === get("view"));
  // 看板（layout=board）：列就是阶段，阶段筛选不生效、不分页，其余筛选与列表共用。
  const [layout] = useLayout("items");
  const board = layout === "board" && !view && !searching;
  const rawPhase = params.get("phase");
  const f = { ...Object.fromEntries(DIMS.map((d) => [d, get(d)])), phase: board ? "" : rawPhase === null ? PHASE_DEFAULT : rawPhase === PHASE_ALL ? "" : rawPhase } as Record<Dim, string>;
  // 改任何筛选都回到第一页；值为空即去掉这一项（阶段去掉就是「全部」，记成 phase=all，免得落回默认）。
  const set = (next: Record<string, string>) => {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(next)) (v ? p.set(k, v) : k === "phase" ? p.set(k, PHASE_ALL) : p.delete(k));
    if (!("page" in next)) p.delete("page");
    setParams(p, { replace: true });
  };

  useEffect(() => {
    setError(null);
    // The list never shows bodies or specs: the summary view leaves them out (most of the list's size).
    const qs = new URLSearchParams({ fields: "summary" });
    for (const [k, v] of [["sort", sort], ["planned_for", plannedFor]]) if (v) qs.set(k, v);
    api.get<{ items: Item[] }>("/items?" + qs).then(
      (r) => setItems(r.items),
      (e) => setError(e),
    );
  }, [api, sort, plannedFor]);
  // A typed view reads fields by path (spec included): only its kind is read in full, when it is chosen.
  const [viewItems, setViewItems] = useState<Item[] | null>(null);
  const viewKind = view?.v.kind ?? "";
  useEffect(() => {
    setViewItems(null);
    if (!viewKind) return;
    let live = true;
    api.get<{ items: Item[] }>("/items?kind=" + encodeURIComponent(viewKind)).then((r) => live && setViewItems(r.items), (e) => live && setError(e));
    return () => { live = false; };
  }, [api, viewKind]);

  const all = useMemo(() => items ?? [], [items]);
  const projectOrder = useNamed("project").map((p) => p.id);
  // 行上操作之后把这一件换成服务端的最新值，分组、排序与筛选当场按新值重算（都在前端，口径就是 arrange 与七维筛选）：
  // 完成的移到组尾，筛掉的就不再显示；不重读整个列表，页面不卸载，滚动位置不动。
  const replace = (it: Item) => setItems((l) => l && l.map((x) => (x.id === it.id ? it : x)));
  const done = useCircleDone(t.listWhere, replace);
  // 默认不显示已放弃（删除就是转到已放弃）：没选阶段时先去掉；选了「已放弃」就是切出来看。阶段筛选的选项仍数全部，所以「已放弃」始终可选。
  // Interests are research instructions, not to-dos (§6.3, W30): the default view leaves them out; choosing the kind shows them.
  const hide = (i: Item) => (!f.phase && i.phase === "dropped") || (!f.kind && i.kind === "interest");
  // Filtering, sorting and the facet counts go over every item: computed once per change of the list or the
  // filters, not on every render (moving the keyboard cursor or opening the peek re-renders the page).
  const fKey = JSON.stringify(f);
  const orderKey = projectOrder.join(","); // f and projectOrder are new objects each render: the keys stand for them
  const hidden = useMemo(() => all.filter((i) => hide(i) && keep(i, f)).length, [all, fKey]);
  const shown = useMemo(() => arrange(all.filter((i) => keep(i, f) && !hide(i)), projectOrder, !!sort), [all, fKey, orderKey, sort]);
  const counts = useMemo(() => DIMS.map((d) => {
    const n = new Map<string, number>();
    for (const i of all) if (keep(i, f, d) && (d === "phase" || !hide(i))) for (const v of valuesOf(i, d)) n.set(v, (n.get(v) ?? 0) + 1);
    return { d, n };
  }), [all, fKey]);
  const boardItems = useMemo(() => arrange(all.filter((i) => keep(i, f)), projectOrder, !!sort), [all, fKey, orderKey, sort]);
  const name = (d: Dim, v: string): string =>
    v === NONE ? t.none[d] ?? t.notSet
    : d === "project" ? project(v)
    : d === "kind" ? label("itemKind", v)
    : d === "phase" ? label("phase", v)
    : d === "priority" ? label("priority", v)
    : d === "planned" ? t.plannedHas[v as "yes" | "no"]
    : d === "origin" ? (v === "instance:" ? t.fromSchedule : source(v))
    : v;
  // 每个维度的选项按「其余筛选都生效时」的条数从多到少排；只剩一种取值且没被选中的维度不显示。
  const facets = counts.map(({ d, n }) => {
    return { d, opts: [...n.entries()].sort((a, b) => b[1] - a[1] || name(d, a[0]).localeCompare(name(d, b[0]))) };
  }).filter((x) => (x.opts.length > 1 || f[x.d] || (x.d === "phase" && hidden > 0)) && !(board && x.d === "phase"));
  const active = DIMS.filter((d) => f[d]);
  // 清除全部：所有筛选去掉，阶段也是「全部」（不是落回默认的进行中）；排序保留。
  const clearAll = () => setParams({ ...(sort ? { sort } : {}), phase: PHASE_ALL }, { replace: true });
  const filtered = active.length > 0 || !!q || !!plannedFor || !!after || !!before || !!view;
  const pages = Math.max(1, Math.ceil(shown.length / PAGE_SIZE));
  const page = Math.min(pages, Math.max(1, Number(get("page")) || 1));
  const rows = shown.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE);
  const peek = usePeek();
  const navigate = useNavigate();
  usePageKeys(LIST_KEYS);
  const ids = rows.map((i) => i.id);
  const cursor = useListKeys({
    ids,
    onOpen: (id) => navigate(encodeURIComponent(id), { state: { list: location.search } }),
    onPeek: (id) => (peek.enabled ? (peek.id === id ? peek.close() : peek.open(id)) : navigate(encodeURIComponent(id), { state: { list: location.search } })),
    onDone: (id) => { const it = rows.find((i) => i.id === id); if (it && it.kind !== "delegation" && !["proposed", "done", "dropped"].includes(it.phase)) void done(it); },
    onMove: (id) => peek.id && peek.open(id),
    onEscape: () => !!peek.id && (peek.close(), true),
  });
  // 行上靠右的次要字：状态标签、标签、计划、截止；阶段由行首的状态图标表示（悬停看状态名）。
  const meta = (i: Item) => (
    <>
      {[i.status_label, i.tags?.map((x) => "#" + x).join(" ")].filter(Boolean).map((x) => <span key={x}>{x}</span>)}
      {i.planned_for && (isPlanOverdue(i, today)
        ? <span className="badge warn">{t.planOverdue(t.planAt(i.planned_for, i.planned_slot))}</span>
        : <span className="slot">{t.planAt(i.planned_for, i.planned_slot)}</span>)}
      {i.deadline && (isDeadlineOverdue(i)
        ? <span className="badge bad">{t.dueOverdue(deadlineText(i.deadline, offset))}</span>
        : <span>{t.due(deadlineText(i.deadline, offset))}</span>)}
    </>
  );

  return (
    <main>
      <PageHead>{t.title}</PageHead>
      {views.length > 0 && (
        <nav className="chips" aria-label={t.quick}>
          <button type="button" aria-pressed={!view} onClick={() => set({ view: "" })}>{t.allTypes}</button>
          {views.map((x) => (
            // 快捷视图按能力包声明的列与筛选显示（TypeViews），通用筛选随之清空，免得两套同名筛选叠在一起。
            <button key={x.key} type="button" aria-pressed={x === view} onClick={() => set({ view: x === view ? "" : x.key, ...Object.fromEntries(DIMS.map((d) => [d, ""])) })}>
              {label("itemKind", x.v.kind)}
            </button>
          ))}
        </nav>
      )}
      <div className="filters">
        {!view && facets.filter(({ d }) => !searching || SEARCH_DIMS.includes(d)).map(({ d, opts }) => (
          <label key={d} className={f[d] ? "on" : undefined}>
            {t.dims[d]}
            <select value={f[d]} onChange={(e) => set({ [d]: e.target.value })}>
              <option value="">{t.all}</option>
              {f[d] && !opts.some(([v]) => v === f[d]) && <option value={f[d]}>{name(d, f[d])} (0)</option>}
              {opts.map(([v, n]) => <option key={v} value={v}>{name(d, v)} ({n})</option>)}
            </select>
          </label>
        ))}
        <label className={q ? "on" : undefined}>
          {t.search}
          <input type="search" value={q} onChange={(e) => set({ q: e.target.value })} placeholder={t.searchPlaceholder} />
        </label>
        {searching ? (
          <>
            <label className={after ? "on" : undefined}>{t.changedFrom} <input type="date" value={after} onChange={(e) => set({ after: e.target.value })} /></label>
            <label className={before ? "on" : undefined}>{t.changedTo} <input type="date" value={before} onChange={(e) => set({ before: e.target.value })} /></label>
          </>
        ) : (
          <>
            <label>
              {t.sort}
              <select value={sort} onChange={(e) => set({ sort: e.target.value })}>
                {Object.entries(t.sorts).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
              </select>
            </label>
            <label className={plannedFor ? "on" : undefined}>
              {t.plannedDate}
              <input type="date" value={plannedFor} onChange={(e) => set({ date: e.target.value })} />
            </label>
          </>
        )}
        {!view && !searching && <LayoutSwitch scope="items" />}
        <Link className="btn primary filters-end" to="new">{t.create}</Link>
      </div>
      {filtered && (
        <p className="active-filters" aria-label={t.filtering}>
          <span className="sub">{t.filtering}</span>
          {view && <button type="button" className="badge" onClick={() => set({ view: "" })} aria-label={t.removeFilter(label("itemKind", view.v.kind))}>{label("itemKind", view.v.kind)} ✕</button>}
          {active.map((d) => (
            <button key={d} type="button" className="badge" onClick={() => set({ [d]: "" })} aria-label={t.removeFilter(t.dims[d])}>{t.dims[d]}：{name(d, f[d])} ✕</button>
          ))}
          {q && <button type="button" className="badge" onClick={() => set({ q: "" })} aria-label={t.removeFilter(t.search)}>{t.search}：{q} ✕</button>}
          {plannedFor && <button type="button" className="badge" onClick={() => set({ date: "" })} aria-label={t.removeFilter(t.plannedDate)}>{t.plannedDate}：{plannedFor} ✕</button>}
          {after && <button type="button" className="badge" onClick={() => set({ after: "" })} aria-label={t.removeFilter(t.changedFrom)}>{t.changedFrom}：{after} ✕</button>}
          {before && <button type="button" className="badge" onClick={() => set({ before: "" })} aria-label={t.removeFilter(t.changedTo)}>{t.changedTo}：{before} ✕</button>}
          <button type="button" className="link" onClick={clearAll}>{t.clearAll}</button>
        </p>
      )}
      {error != null && <ErrorNote error={error} />}
      {view && viewItems && <ViewTable view={view} items={viewItems} />}
      {!view && searching && <SearchResults query={{ q, project: f.project === NONE ? "" : f.project, phase: f.phase, kind: f.kind, tag: f.tag, after, before }} />}
      {!items && error == null && !searching && <Skeleton label={t.loading} />}
      {board && items && <Board items={boardItems} where={t.listWhere} onChange={replace} linkState={{ list: location.search }} project={f.project && f.project !== NONE ? f.project : undefined} />}
      {!board && !view && !searching && items && !shown.length && error == null && (filtered
        ? <EmptyState title={t.noMatch} action={<button type="button" onClick={clearAll}>{t.clearFilters}</button>} />
        : <EmptyState title={t.noItems} note={t.noItemsNote} action={<Link className="btn" to="new">{t.create}</Link>} />)}
      {!board && !view && !searching && hidden > 0 && <p className="sub">{t.hiddenDropped(hidden)}</p>}
      {!board && !view && !searching && items && shown.length > 0 && <StatusLegend />}
      {!board && !view && !searching && items && (
        <div aria-label={t.list} role="group">
          {pageGroups(rows).map(([pid, list]) => {
            const name = pid ? project(pid) : t.none.project;
            return (
              // 每个项目组各自一道错误边界：一组渲染出错只换掉这一组。
              <ErrorBoundary key={pid}>
                <section aria-label={name}>
                  <Disclosure head defaultOpen persistKey={"items.group." + (pid || "-")}
                    summary={<h2>{name} <span className="count-n">{shown.filter((i) => (i.project ?? "") === pid).length}</span></h2>}>
                    <ul className="rows">
                      {list.map((i) => (
                        <ItemRow key={i.id} item={i} where={t.listWhere} to={encodeURIComponent(i.id)} state={{ list: location.search }} meta={meta(i)}
                          cursor={cursor === i.id} peeked={peek.id === i.id} onPeek={peek.enabled ? () => peek.open(i.id) : undefined}
                          onChange={replace} onDone={() => void done(i)} />
                      ))}
                    </ul>
                  </Disclosure>
                </section>
              </ErrorBoundary>
            );
          })}
        </div>
      )}
      {!board && !view && !searching && shown.length > PAGE_SIZE && (
        <nav className="pager" aria-label={t.pager}>
          <button type="button" disabled={page <= 1} onClick={() => set({ page: String(page - 1) })}>{t.prev}</button>
          <span className="sub">{t.range((page - 1) * PAGE_SIZE + 1, (page - 1) * PAGE_SIZE + rows.length, shown.length)}</span>
          <button type="button" disabled={page >= pages} onClick={() => set({ page: String(page + 1) })}>{t.next}</button>
        </nav>
      )}
      {peek.id && (
        <PeekPanel key="peek" id={peek.id} ids={ids} href={"/items/" + encodeURIComponent(peek.id)} title={all.find((i) => i.id === peek.id)?.title ?? ""} onOpen={peek.open} onClose={peek.close}>
          <ItemDetail key={peek.id} embedded={peek.id} />
        </PeekPanel>
      )}
    </main>
  );
}

/** 一页里的行按项目切成几段（行已按项目排好）。 */
function pageGroups(rows: Item[]): [string, Item[]][] {
  const out: [string, Item[]][] = [];
  for (const i of rows) {
    const pid = i.project ?? "";
    if (out.length && out[out.length - 1][0] === pid) out[out.length - 1][1].push(i);
    else out.push([pid, [i]]);
  }
  return out;
}

// 导入的条目只知道日期时 precision 为 day：只显示到日，不显示约定的 12:00 或 18:00（§7.1）。
const when = (at: string, precision?: string) => (precision === "day" ? new Date(at).toLocaleDateString(locale()) : new Date(at).toLocaleString(locale()));
const grouped = (r: Relation, from: string) => r.from === from && isMaterialId(r.to) && (MATERIAL_RELATIONS as readonly string[]).includes(r.type);

interface Detail { rejection?: Rejection; item: Item; relations: Relation[]; keys: { key: string; domain?: string }[]; linked: Item[]; progress: Said[]; materials: MaterialRel[]; asker?: AskerInfo }

/** 事项详情。embedded：放在速览侧栏里（没有页面外框与返回链接，id 由速览给）。 */
export function ItemDetail({ embedded }: { embedded?: string } = {}) {
  const t = useT(strings);
  const label = useLabel();
  const statusOf = useStatusOf();
  const { id: routeId = "" } = useParams();
  const id = embedded ?? routeId;
  const Wrap = embedded ? "div" : "main";
  const { api } = useSession();
  const [d, setD] = useState<Detail | null>(null);
  const [loadErr, setLoadErr] = useState<unknown>(null);
  const [actErr, setActErr] = useState<unknown>(null);
  const projectName = useNames("project");
  const projects = useNamed("project");
  const credential = useNames("credential");
  const [editing, setEditing] = useState(false);
  const post = useAnswer(setActErr);
  const { utc_offset: offset, today } = useHostClock(api);
  // 回到来处：从事项列表来时带回原来的筛选与页码（list）；从别的列表（如建议页）点进来时回到那一页（back）。
  const from = useLocation().state as { list?: string; back?: string } | null;
  const back = from?.back ?? ".." + (from?.list ?? "");

  // One wave: the item (with summaries of its parent, children and related items), its trail, its last run and
  // its attached messages are requested together; the trail and the last run are shared by the discussion,
  // the full trail, the run note and the run side panel instead of each fetching its own copy.
  const raw = useRaw();
  const { active } = useRunning();
  const eid = encodeURIComponent(id);
  const [trace, setTrace] = useState<TraceData | null>(null);
  const [traceErr, setTraceErr] = useState<unknown>(null);
  const [lastRun, setLastRun] = useState<RunSnapshot | null>(null);
  const [messages, setMessages] = useState<AttachedMessage[] | null>(null);
  const [messagesErr, setMessagesErr] = useState<unknown>(null);
  const [runTick, setRunTick] = useState(0);
  const loadTrace = useCallback(
    () => api.get<TraceData>("/items/" + eid + "/trace" + (raw ? "?raw=1" : "")).then((t) => { setTrace(t); setTraceErr(null); }, setTraceErr),
    [api, eid, raw],
  );
  // The last run is re-read when one of this item's runs starts, changes state or ends, or after a write here.
  const runKey = (active ?? []).filter((a) => a.run?.target === id).map((a) => a.run!.id + ":" + a.run!.state).join(",");
  useEffect(() => {
    let live = true;
    api.get<{ runs: RunSnapshot[] }>("/runs?category=task,background&limit=1&target=" + eid).then(
      (r) => live && setLastRun(r.runs[r.runs.length - 1] ?? null),
      () => live && setLastRun(null),
    );
    return () => { live = false; };
  }, [api, eid, runKey, runTick]);
  useEffect(() => {
    setTrace(null);
    setTraceErr(null);
    void loadTrace();
  }, [loadTrace]);
  useEffect(() => {
    let live = true;
    setMessages(null);
    setMessagesErr(null);
    api.get<{ messages: AttachedMessage[] }>("/items/" + eid + "/messages").then((r) => live && setMessages(r.messages), (e) => live && setMessagesErr(e));
    return () => { live = false; };
  }, [api, eid]);

  const load = useCallback(async () => {
    const it = await api.get<{ item: Item; relations: Relation[]; linked?: Item[]; asker?: AskerInfo; correlation_keys?: { key: string; domain?: string }[]; progress?: Detail["progress"]; last_rejection?: Rejection | null }>("/items/" + eid);
    // 材料区的关系：依据、产出、纪要三类指向材料的边；材料读不到时按 id 显示，不丢这条关系。
    const materials = await Promise.all(
      it.relations.filter((r) => grouped(r, it.item.id)).map(async (r): Promise<MaterialRel> => {
        const material = await api.get<{ material: MaterialRow }>("/materials/" + encodeURIComponent(r.to)).then((m) => m.material, (): MaterialRow => ({ id: r.to, title: r.to }));
        return { type: r.type, to: r.to, material };
      }),
    );
    // 进展按发生时刻排：导入的历史条目不按写入顺序。
    const progress = [...(it.progress ?? [])].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
    setD({ rejection: it.last_rejection ?? undefined, item: it.item, relations: it.relations, keys: it.correlation_keys ?? [], progress, materials, linked: it.linked ?? [], asker: it.asker });
  }, [api, eid]);
  // After a write: the item, its trail and its last run are read again (the trail and the run were keyed on the version before).
  const reload = useCallback(async () => {
    void loadTrace();
    setRunTick((n) => n + 1);
    await load();
  }, [load, loadTrace]);

  useEffect(() => {
    setD(null);
    setLoadErr(null);
    load().catch((e) => setLoadErr(e));
  }, [load]);

  // 写入后整页重读：显示的永远是服务端状态，冲突/拒绝时不留下本地假状态。
  const act = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
      setActErr(null);
      setEditing(false);
      await reload();
    } catch (e) {
      setActErr(e);
    }
  };

  if (loadErr != null) return <Wrap><ErrorNote error={loadErr} /></Wrap>;
  if (!d) return <Wrap><Skeleton shape="card" label={t.loading} /></Wrap>;
  const { item } = d;
  const path = "/items/" + encodeURIComponent(id);
  const ifMatch = { "If-Match": String(item.version) };

  const answer = async (iid: string, body: Answer) => {
    const ok = await post(iid, body);
    await reload().catch(() => undefined);
    return ok;
  };
  const ended = ["done", "dropped"].includes(item.phase);
  // 父子关系在子事项区与顶部的父事项里显示，「关联」里不再重复列。
  const parent = parentOf(item.id, d.relations);
  const kids = childrenOf(item.id, d.relations);
  const linkedTitle = (lid: string) => d.linked.find((i) => i.id === lid)?.title;

  // 两栏（Multica 的事项详情）：左栏自上而下是标题、随阶段变化的主操作（等你决定时直接是问题卡）、正文、讨论与经过、
  // 「更多操作」折叠（状态标签、关联、材料、关联键）；右栏是属性（阶段、项目、优先级、计划、截止、标签）与排期、删除。
  // 标题横跨两栏；速览侧栏与窄屏放不下两栏，属性叠在标题下面。
  return (
    <Wrap className="item-detail">
      {!embedded && <p className="backbar"><Link to={back}>{from?.back ? t.backPrev : t.back}</Link></p>}
      {parent && <ParentLink id={parent} title={linkedTitle(parent)} />}
      <h1>{item.title}</h1>
      <div className="detail-cols">
        <div className="detail-main">
          {actErr != null && <ErrorNote error={actErr} reveal />}
          {item.phase === "needs_input" && item.ask && !item.ask.resolution ? (
            <QuestionCard item={item as DecisionItem} rejection={d.rejection} onAnswer={answer} inItem asker={d.asker ?? null} />
          ) : (
            <RejectionNote rejection={d.rejection} what="edit" item={item.id} />
          )}
          {!ended && <LastRunNote item={item.id} last={lastRun} />}
          {/* 建议的接受与忽略：一行说明加两个按钮，与讨论输入框同一套边框与圆角，不单独顶在标题下 */}
          {item.phase === "proposed" && (
            <div className="proposal-strip" role="group" aria-label={t.proposalStrip}>
              <span className="sub">{t.proposalHint}</span>
              <span className="actions">
                <button type="button" className="primary" onClick={() => act(() => api.post(path + "/accept", {}))}>{t.accept}</button>
                <button type="button" onClick={() => act(() => api.post(path + "/dismiss", {}))}>{t.dismiss}</button>
              </span>
            </div>
          )}
          {item.phase !== "proposed" && <PhaseActions key={"p" + item.version} item={item} onSubmit={(b) => act(() => api.post(path + "/transition", b, ifMatch))} />}

          {isFlow(item) && <ErrorBoundary resetKey={item.version}><FlowCard item={item} /></ErrorBoundary>}
          {item.kind === "flow_turn" && <ErrorBoundary resetKey={item.version}><ObligationList turnId={item.id} hideWhenEmpty /></ErrorBoundary>}

          {/* 正文：编辑时用编辑框替换正文，不并排两份 */}
          {editing ? (
            <ContentForm
              initial={{ title: item.title, body: item.body ?? "" }}
              submitLabel={t.save}
              onCancel={() => setEditing(false)}
              onSubmit={(v) => act(() => api.patch(path, { title: v.title, body: v.body }, ifMatch))}
            />
          ) : (
            <div className="item-body">
              {item.body ? <LongText source={item.body} lines={12} /> : null}
              {item.kind === "brief" && <BriefBody spec={item.spec} />}
              <p><button type="button" onClick={() => setEditing(true)}>{t.edit}</button></p>
            </div>
          )}

          <ErrorBoundary resetKey={item.version}><SubItems ids={kids} items={d.linked} /></ErrorBoundary>

          <ErrorBoundary><AttachedMessages itemId={id} list={messages} error={messagesErr} /></ErrorBoundary>

          <ErrorBoundary resetKey={item.version}><Discussion item={item} said={d.progress} trace={trace} traceError={traceErr} linked={d.linked} onPosted={() => void reload()} /></ErrorBoundary>

          {/* 完整经过：发生过的每件事按时间排；讨论里已有的发言缩成一行链过去，子事项的历次派出与交回只在这里。
              Closed by default and mounted only when opened; it shows the trail already read for the discussion. */}
          <Disclosure summary={<h2>{t.fullTrace}</h2>} aria-label={t.changes} persistKey="item.trace" lazy>
            <ErrorBoundary resetKey={item.version}><TraceView data={trace} error={traceErr} said={new Set(d.progress.map((p) => p.id))} /></ErrorBoundary>
          </Disclosure>

          <Disclosure summary={<h2>{t.moreActions}</h2>} aria-label={t.moreActions} persistKey="item.more" lazy>
            <div className="facts">
              <p>{t.label(item.status_label || t.notSet)}</p>
              {item.tags?.length ? <p>{t.tags(item.tags.join(t.listSep))}</p> : null}
            </div>
            {item.kind === "delegation" && <p><Link to={"/delegation#d-" + encodeURIComponent(item.id)}>{t.reassignLink}</Link></p>}
            <LabelForm key={"l" + item.version} item={item} onSave={(v) => act(() => api.patch(path, { status_label: v }, ifMatch))} />

            <section aria-label={t.relationsLabel}>
              <h2>{t.relations}</h2>
              <ul aria-label={t.relations} className="rows">
                {d.relations.filter((r) => !grouped(r, item.id) && r.type !== "parent").map((r, n) => {
                  const out = r.from === item.id;
                  const other = out ? r.to : r.from;
                  const type = label("relation", r.type);
                  const to = isMaterialId(other) ? "/materials?id=" + encodeURIComponent(other) : "../" + encodeURIComponent(other);
                  return <li key={n}>{out ? `${type} →` : `← ${type}`} <Link to={to}>{isMaterialId(other) ? other : <ItemTitle id={other} title={linkedTitle(other)} />}</Link></li>;
                })}
              </ul>
              <RelateForm self={item.id} onSubmit={(b) => act(() => api.post(path + "/relations", b))} />
            </section>

            <ItemMaterials rels={d.materials} onRemove={(r) => act(() => api.post(path + "/relations", { to: r.to, type: r.type, remove: true }))} />

            {/* 关联键是来源线程或对象的标识（§9.4），平时用不到，收在高级里。 */}
            <Disclosure summary={<h3>{t.advancedKeys}</h3>} aria-label={t.sourcesLabel}>
              <ul aria-label={t.keys} className="rows">
                {d.keys.map((k, n) => <li key={n}>{k.key}</li>)}
              </ul>
              <KeyForm key={"k" + item.version} onSubmit={(key) => act(() => api.post(path + "/correlation-keys", { key }, ifMatch))} />
            </Disclosure>
          </Disclosure>
        </div>

        {/* 右栏一道错误边界：属性或排期渲染出错只换掉右栏 */}
        <ErrorBoundary resetKey={item.version}>
        <aside className="detail-side" aria-label={t.props}>
          <h2>{t.props}</h2>
          <dl className="props">
            <dt>{t.dims.phase}</dt>
            <dd><StatusTag status={statusOf(item)} /></dd>
            <dt>{t.projectField}</dt>
            <dd>
              {item.kind !== "delegation" && projects.length > 0 ? (
                <EntityPick
                  kind="project"
                  label={t.projectField}
                  value={item.project ?? ""}
                  empty={item.project ? undefined : t.noProject}
                  onChange={(pid) => pid && pid !== item.project && void act(() => api.patch(path, { project: pid, reason: t.projectReason }, ifMatch))}
                />
              ) : (item.project ? projectName(item.project) : t.noProject)}
            </dd>
            {item.priority && <><dt>{t.dims.priority}</dt><dd><Val k="priority" id={item.priority} /></dd></>}
            <dt>{t.dims.planned}</dt>
            <dd>
              {item.planned_for ? t.planAt(item.planned_for, item.planned_slot) : t.notSet}
              {isPlanOverdue(item, today) && <> <span className="badge warn">{t.planOverdueTag}</span></>}
            </dd>
            <dt>{t.deadlineField}</dt>
            <dd>
              {item.deadline ? deadlineText(item.deadline, offset) : t.notSet}
              {isDeadlineOverdue(item) && <> <span className="badge bad">{t.dueOverdueTag}</span></>}
            </dd>
            {item.status_label && <><dt>{t.statusLabel}</dt><dd>{item.status_label}</dd></>}
            {item.tags?.length ? <><dt>{t.dims.tag}</dt><dd>{item.tags.map((x) => "#" + x).join(" ")}</dd></> : null}
          </dl>
          {item.kind !== "brief" && <ScheduleBlock item={item} path={path} onSaved={reload} />}
          <RunSide item={item} last={lastRun} />
          {item.phase !== "dropped" && (
            <div className="actions" aria-label={t.delFor(item.title)} role="group">
              <DeleteItem key={"x" + item.version} title={item.title} onConfirm={() => act(() => api.post(path + "/transition", { to: "dropped", reason: t.delReason(t.detailWhere) }, ifMatch))} />
            </div>
          )}
        </aside>
        </ErrorBoundary>
      </div>
    </Wrap>
  );
}

function LabelForm({ item, onSave }: { item: Item; onSave: (v: string) => void }) {
  const t = useT(strings);
  const [v, setV] = useState(item.status_label ?? "");
  return (
    <form className="panel" onSubmit={(e) => { e.preventDefault(); onSave(v); }}>
      <label>{t.statusLabel} <input value={v} onChange={(e) => setV(e.target.value)} /></label>
      <button type="submit">{t.saveLabel}</button>
    </form>
  );
}

// 主操作区的阶段变更（界面设计 §9.5）：按当前阶段列出能去的阶段，一键改；理由写明是在网页上改的。
// 要补信息的就地展开再确认：等待要说等什么，委派完成要带证据（内核要求，§6.14）。放弃只有「删除…」一个入口（DeleteItem，转到已放弃，二次确认）。
function PhaseActions({ item, onSubmit }: { item: Item; onSubmit: (b: Record<string, unknown>) => void }) {
  const t = useT(strings);
  const label = useLabel();
  const [to, setTo] = useState<string | null>(null);
  const [evidence, setEvidence] = useState("");
  const [wKind, setWKind] = useState("human");
  const [wRef, setWRef] = useState("");
  const ended = ["done", "dropped"].includes(item.phase);
  // 待验收：通过转完成，不通过退回进行中并写意见（意见就是这次转移的理由）。
  const review = item.phase === "review";
  const [note, setNote] = useState("");
  const targets = ended ? ["open"] : review ? ["done", "open"] : ["done", "open", "waiting"].filter((p) => p !== item.phase);
  const text = (p: string) => (review ? (p === "done" ? t.acceptReview : t.returnReview) : p === "open" ? (ended ? t.reopen : t.backToOpen) : p === "waiting" ? t.toWaiting : t.done);
  const reason = (p: string) => (review ? (p === "done" ? t.acceptReviewReason : note.trim()) : p === "done" ? t.doneReason : t.phaseReason(label("phase", p)));
  const needs = (p: string) => p === "waiting" || (p === "done" && item.kind === "delegation" && !review) || (review && p === "open");
  const submit = (p: string) => onSubmit({ to: p, reason: reason(p), ...(p === "done" ? (evidence.trim() ? { evidence: evidence.trim() } : review ? { evidence: t.acceptReviewReason } : {}) : {}), ...(p === "waiting" ? { waiting_on: waitingOf(wKind, wRef) } : {}) });
  return (
    <div className="stack" aria-label={t.phaseActions} role="group">
      <div className="actions">
        {targets.map((p, n) => (
          <button key={p} type="button" className={n === 0 ? "primary" : undefined} aria-expanded={needs(p) ? to === p : undefined} onClick={() => (needs(p) ? setTo(to === p ? null : p) : submit(p))}>{text(p)}</button>
        ))}
      </div>
      {to && (
        <form className="panel" onSubmit={(e) => { e.preventDefault(); submit(to); }}>
          {to === "done" && <label>{t.evidence} <input value={evidence} onChange={(e) => setEvidence(e.target.value)} required /></label>}
          {review && to === "open" && <label>{t.reviewNote} <textarea rows={3} value={note} onChange={(e) => setNote(e.target.value)} required /></label>}
          {to === "waiting" && <WaitingFields kind={wKind} value={wRef} onKind={setWKind} onValue={setWRef} />}
          <div className="actions">
            <button type="submit" className="primary">{t.confirmPhase(text(to))}</button>
            <button type="button" onClick={() => setTo(null)}>{t.cancel}</button>
          </div>
        </form>
      )}
    </div>
  );
}

// The candidates are read when the form mounts, i.e. when "More actions" is first opened (a lazy disclosure).
function RelateForm({ self, onSubmit }: { self: string; onSubmit: (b: { to: string; type: string }) => void }) {
  const t = useT(strings);
  const [to, setTo] = useState("");
  const [type, setType] = useState("relates");
  return (
    <form className="panel" onSubmit={(e) => { e.preventDefault(); if (to) onSubmit({ to, type }); }}>
      <div className="item-field">
        <span>{t.relateTo}</span>
        <ItemPick label={t.relateTo} exclude={self} value={to} onChange={setTo} placeholder={t.choose} />
      </div>
      <label>{t.relType} <Pick k="relation" value={type} onChange={setType} ids={REL_TYPES} /></label>
      <button type="submit" disabled={!to}>{t.relate}</button>
    </form>
  );
}

interface Content { title: string; body: string }

function ContentForm({ initial, submitLabel, onSubmit, onCancel, extra }: {
  initial: Content;
  submitLabel: string;
  onSubmit: (v: Content) => void;
  onCancel?: () => void;
  extra?: ReactNode;
}) {
  const t = useT(strings);
  const [v, setV] = useState(initial);
  const [err, setErr] = useState<string | null>(null);
  return (
    <form
      className="panel stack"
      onSubmit={(e) => {
        e.preventDefault();
        if (!v.title.trim()) return setErr(t.emptyTitle);
        setErr(null);
        onSubmit({ title: v.title.trim(), body: v.body });
      }}
    >
      <label>{t.titleField} <input value={v.title} onChange={(e) => setV({ ...v, title: e.target.value })} /></label>
      {extra}
      <label>{t.body} <textarea placeholder={t.markdown} rows={8} value={v.body} onChange={(e) => setV({ ...v, body: e.target.value })} /></label>
      {err && <p role="alert">{err}</p>}
      <div className="actions">
        <button type="submit">{submitLabel}</button>
        {onCancel && <button type="button" onClick={onCancel}>{t.cancel}</button>}
      </div>
    </form>
  );
}

// 新建直接进 open（本人创建，不走建议流）；校验与授权在服务端，这里只拦空标题。
// /new 与 /items/new 的查询参数只作初值（§4.1）：不提交、不带凭据，点"创建"才写入。
export function NewItemPage() {
  return <NewItem />;
}

function NewItem() {
  const t = useT(strings);
  const { api } = useSession();
  const nav = useNavigate();
  const [params] = useSearchParams();
  const pre = useMemo(() => readPrefill(params), [params]);
  const [projects, setProjects] = useState<{ id: string; name?: string; system_role?: string }[]>([]);
  const [vaults, setVaults] = useState<Vault[]>([]);
  // null：本人还没动过项目选择，显示预填认出的那个。
  const [picked, setPicked] = useState<string | null>(null);
  const [deadline, setDeadline] = useState(pre.deadline);
  const [plannedFor, setPlannedFor] = useState(pre.plannedFor);
  const [slot, setSlot] = useState(() => slotForm(pre.plannedSlot));
  const [err, setErr] = useState<unknown>(null);
  const [created, setCreated] = useState<string | null>(null);
  const { utc_offset: offset, today } = useHostClock(api);
  const from = (useLocation().state as { from?: string } | null)?.from;
  // 每次打开新建页一个幂等键：连点两次、网络重试都只建出一件（§3.2）；被服务端拒绝（4xx）后换新键，改过的输入不算重放。
  const idem = useRef(crypto.randomUUID());
  const slotV = slotValue(plannedFor, slot);
  const badSlot = slotV.bad;
  useEffect(() => void api.get<{ projects: { id: string; name?: string; system_role?: string }[] }>("/projects").then((r) => setProjects(r.projects), () => {}), [api]);
  useEffect(() => void api.get<{ vaults: Vault[] }>("/note-vaults").then((r) => setVaults(r.vaults ?? []), () => {}), [api]);

  // project 可以是 id 或名字，认不出时默认选中内置 Inbox（没有 Inbox 时留空）。
  const known = projects.find((p) => p.id === pre.project) ?? projects.find((p) => p.name === pre.project);
  const inbox = projects.find((p) => p.system_role === "inbox");
  const project = picked ?? known?.id ?? inbox?.id ?? "";

  const create = async (c: Content) => {
    if (badSlot) return;
    setErr(null);
    setCreated(null);
    const asMaterial = !!pre.link && !!project && registrable(pre.link, vaults);
    let id: string;
    try {
      const r = await api.post<{ id: string }>("/items", {
        kind: "task",
        phase: "open",
        title: c.title,
        ...(asMaterial ? (c.body ? { body: c.body } : {}) : withLink(c.body, pre.link) ? { body: withLink(c.body, pre.link) } : {}),
        ...(project ? { project } : {}),
        ...(deadline ? { deadline: deadlineValue(deadline.slice(0, 10), deadline.slice(11) === "23:59" ? null : deadline.slice(11), offset) } : {}),
        ...(plannedFor ? { planned_for: plannedFor } : {}),
        ...(slotV.slot ? { planned_slot: slotV.slot } : {}),
      }, { "Idempotency-Key": idem.current });
      id = r.id;
    } catch (e) {
      if (e instanceof ApiError && e.status >= 400 && e.status < 500) idem.current = crypto.randomUUID();
      return setErr(e);
    }
    if (asMaterial) {
      try {
        const m = await api.post<{ material: string }>("/materials", { link: pre.link, title: linkTitle(pre.link), project });
        await api.post("/items/" + encodeURIComponent(id) + "/relations", { to: m.material, type: "basis" });
      } catch (e) {
        // 事项已经写入：不重复创建，说明链接没登记上并给出新事项的入口。
        setErr(e);
        return setCreated(id);
      }
    }
    // 新事项页顶部的"返回刚才的页面"回到打开新建页之前的地方（如日历）。
    nav("/items/" + encodeURIComponent(id), from ? { state: { from } } : undefined);
  };

  return (
    <main>
      <p className="backbar"><Link to="/items">{t.back}</Link></p>
      <PageHead>{t.newItem}</PageHead>
      {pre.any && <p className="badge plain" role="status">{t.prefilled}</p>}
      {pre.cutTitle && <p role="status">{t.cutTitle}</p>}
      {pre.cutBody && <p role="status">{t.cutBody}</p>}
      {err != null && <ErrorNote error={err} />}
      {created && <p role="alert">{t.linkNotSaved} · <Link to={"/items/" + encodeURIComponent(created)}>{t.openCreated}</Link></p>}
      <ContentForm
        initial={{ title: pre.title, body: pre.body }}
        submitLabel={t.createSubmit}
        onSubmit={create}
        extra={
          <>
            {pre.link && <p>{t.linkField}: <code>{pre.link}</code></p>}
            <label>{t.projectField} <select value={project} onChange={(e) => setPicked(e.target.value)}><option value="">{t.noProject}</option>{projects.map((p) => <option key={p.id} value={p.id}>{p.name ?? p.id}</option>)}</select></label>
            <label>{t.deadlineField} <input type="datetime-local" value={deadline} onChange={(e) => setDeadline(e.target.value)} /></label>
            <label>{t.plannedDate} <input type="date" value={plannedFor} onChange={(e) => setPlannedFor(e.target.value)} /></label>
            <SlotFields date={plannedFor} {...slot} bad={slotV.bad} onChange={(p) => setSlot({ ...slot, ...p })} />
          </>
        }
      />
    </main>
  );
}

function ItemTitle({ id, title }: { id: string; title?: string }) {
  const fetched = useItemTitle(title ? null : id);
  return <>{title || fetched}</>;
}

function KeyForm({ onSubmit }: { onSubmit: (key: string) => void }) {
  const t = useT(strings);
  const [key, setKey] = useState("");
  return (
    <form className="panel" onSubmit={(e) => { e.preventDefault(); if (key.trim()) onSubmit(key.trim()); }}>
      <label>{t.sourceThreads} <input value={key} onChange={(e) => setKey(e.target.value)} /></label>
      <button type="submit" disabled={!key.trim()}>{t.registerKey}</button>
    </form>
  );
}
