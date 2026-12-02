import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from "react";
import { Disclosure, EmptyState, Skeleton } from "../../app/ui";
import { Link, useLocation, useSearchParams } from "react-router-dom";
import { ErrorNote } from "../../app/errors";
import { useT } from "../../app/i18n";
import { useNamed } from "../../app/names";
import { Go, PageHead } from "../../app/page";
import { useRaw } from "../../app/raw";
import { useSession } from "../../app/session";
import { useNarrow } from "../../app/Shell";
import { useLabel } from "../../app/values";
import type { Item } from "../items/ItemsPage";
import { browserClock, hhmm, hostClock, hostParts, slotOf, type HostClock } from "../items/schedule";
import { DoneSection, loadDoneAll, type Done } from "./Done";
import { addDays, entries, extEntries, lanes, range, scrollStart, split, step, VIEWS, type CalendarEvent, type Entry, type Ext, type View } from "./layout";
import { Sidebar, toneOf, usePrefs, useSubscriptions, type Tone } from "./Subscriptions";
import { strings } from "./strings";
import "./calendar.css";

// 日历（界面设计 §9.12）：事项的只读读法。数据取自 GET /items?from=&to=，日界按主机时区；页面不写任何东西，
// 改期在事项详情的排期区块，新建去新建页（只预填）。地址带 view、date、project，可收藏、可回程还原。
// 日历下方列出选中的日、周（周一起）、月（自然月）里完成的事（界面设计 §9.13），有完成的那天在日期旁标完成件数。
// 左侧是迷你月历与日历列表：订阅的日历（处理方式"只上日历"的来源）取自 GET /calendar/events，只读、按订阅着色，
// 点开只出详情卡，不进事项；颜色与显示开关记在这台浏览器（Subscriptions.tsx）。

const VIEW_KEY = "apa.calendar.view"; // 视图选择只记在这台浏览器，与"上次打开今天页"同一类本地记忆
const SCROLL_KEY = "apa.calendar.scroll";
const DATE = /^\d{4}-\d{2}-\d{2}$/;

const isView = (v: string | null): v is View => !!v && (VIEWS as string[]).includes(v);

export function CalendarPage() {
  const { api } = useSession();
  const t = useT(strings);
  const narrow = useNarrow();
  const [params, setParams] = useSearchParams();
  const { pathname, search } = useLocation();
  const [clock, setClock] = useState<HostClock | null>(null);
  const [items, setItems] = useState<Item[] | null>(null);
  const [ext, setExt] = useState<CalendarEvent[]>([]);
  const { subs, reload: reloadSubs } = useSubscriptions(api);
  const [prefs, setPref] = usePrefs();
  const [overdue, setOverdue] = useState(0);
  const [done, setDone] = useState<{ done: Done[]; unknown: Item[] } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const grid = useRef<HTMLDivElement>(null);

  // 地址里带了参数就以地址为准；没带时视图取这台浏览器记住的，第一次打开桌面是周、窄屏是日；日期每次从今天开始。
  const stored = localStorage.getItem(VIEW_KEY);
  const view: View = isView(params.get("view")) ? (params.get("view") as View) : isView(stored) ? stored : narrow ? "day" : "week";
  const pDate = params.get("date");
  const date = pDate && DATE.test(pDate) ? pDate : clock?.today ?? "";
  const project = params.get("project") ?? "";
  const r = date ? range(view, date) : null;

  useEffect(() => void hostClock(api).then(setClock), [api]);

  const load = useCallback(() => {
    if (!r || !clock) return;
    setError(null);
    const qs = new URLSearchParams({ from: r.from, to: r.to });
    if (project) qs.set("project", project);
    api.get<{ items: Item[]; today?: string; utc_offset?: string }>("/items?" + qs).then((res) => {
      setItems(res.items);
      if (res.today && res.utc_offset && (res.today !== clock.today || res.utc_offset !== clock.utc_offset)) setClock({ today: res.today, utc_offset: res.utc_offset });
    }, setError);
    // 过期未办与今天页第一组同一口径（计划早于今天、仍未完成），不受这一段的范围限制。
    api.get<{ planned: Item[] }>("/today").then(
      (td) => setOverdue(td.planned.filter((i) => (i.planned_for ?? "") < clock.today && (!project || i.project === project)).length),
      () => setOverdue(0),
    );
    loadDoneAll(api, clock.utc_offset).then(setDone, setError);
    // 订阅的日历读不到不挡事项：照常显示事项，订阅那一栏为空。
    api.get<{ events?: CalendarEvent[] }>("/calendar/events?" + new URLSearchParams({ from: r.from, to: r.to })).then((res) => setExt(res.events ?? []), () => setExt([]));
  }, [api, r?.from, r?.to, project, clock]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(load, [load]);
  // 页面重新获得焦点时重读：日历不缓存状态，别处改过就跟着变。
  useEffect(() => {
    const on = () => {
      if (document.visibilityState === "hidden") return;
      load();
      reloadSubs();
    };
    window.addEventListener("focus", on);
    document.addEventListener("visibilitychange", on);
    return () => {
      window.removeEventListener("focus", on);
      document.removeEventListener("visibilitychange", on);
    };
  }, [load, reloadSubs]);

  const go = useCallback((next: { view?: View; date?: string; project?: string }) => {
    const v = next.view ?? view;
    if (next.view) localStorage.setItem(VIEW_KEY, next.view);
    const p = next.project ?? project;
    setParams({ view: v, date: next.date ?? date, ...(p ? { project: p } : {}) });
  }, [view, date, project, setParams]);

  // 键盘：左右翻段，T 回到今天，D、W、M 切换视图；焦点在输入框里时不生效。
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (e.metaKey || e.ctrlKey || e.altKey || !date || (el && (/^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName) || el.isContentEditable))) return;
      const k = e.key.toLowerCase();
      if (e.key === "ArrowLeft") go({ date: step(view, date, -1) });
      else if (e.key === "ArrowRight") go({ date: step(view, date, 1) });
      else if (k === "t" && clock) go({ date: clock.today });
      else if (k === "d") go({ view: "day" });
      else if (k === "w") go({ view: "week" });
      else if (k === "m") go({ view: "month" });
      else return;
      e.preventDefault();
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  }, [go, view, date, clock]);

  const byDay = clock && items ? entries(items, clock.today, clock.utc_offset, Date.now()) : null;
  // 订阅：关掉显示的不画；项目筛选只管事项，订阅不属于任何项目，照常显示。
  const shown = ext.filter((x) => !prefs[x.source]?.hidden);
  const byExt = extEntries(shown, clock?.utc_offset ?? browserClock().utc_offset);
  const total = byDay && r ? r.days.reduce((n, d) => n + (byDay.get(d)?.length ?? 0) + (byExt.get(d)?.length ?? 0), 0) : 0;
  // 已完成按选中的范围：日是那天，周是周一起七天，月是自然月（不含月格里前后月的那几天）。
  const doneFrom = !r ? "" : view === "month" ? date.slice(0, 8) + "01" : r.from;
  const doneTo = !r ? "" : view === "month" ? addDays(step("month", date, 1), -1) : r.to;
  const doneAll = done?.done.filter((d) => !project || d.item.project === project) ?? [];
  const doneN = new Map<string, number>();
  for (const d of doneAll) doneN.set(d.day, (doneN.get(d.day) ?? 0) + 1);

  // 回程还原滚动位置；没有可还原的时，时间格滚到 07:00 或最早一条前一小时。
  useLayoutEffect(() => {
    if (!byDay || !r) return;
    const saved = JSON.parse(sessionStorage.getItem(SCROLL_KEY) ?? "null") as { url: string; grid: number; win: number } | null;
    if (saved && saved.url === pathname + search) {
      sessionStorage.removeItem(SCROLL_KEY);
      if (grid.current) grid.current.scrollTop = saved.grid;
      window.scrollTo?.(0, saved.win);
    } else if (grid.current) {
      const timed = [...r.days.flatMap((d) => split(byDay.get(d)).timed), ...r.days.flatMap((d) => (byExt.get(d) ?? []).filter((x) => x.slot))];
      grid.current.scrollTop = (scrollStart(timed) / 30) * (narrow ? 44 : 24);
    }
  }, [items, view, r?.from, ext.length]); // eslint-disable-line react-hooks/exhaustive-deps

  const remember = () => sessionStorage.setItem(SCROLL_KEY, JSON.stringify({ url: pathname + search, grid: grid.current?.scrollTop ?? 0, win: window.scrollY }));
  const browserOff = browserClock().utc_offset;
  const subName = (id: string) => subs.find((x) => x.id === id)?.name ?? t.defaultName;
  const ctx: Ctx = { today: clock?.today ?? "", offset: clock?.utc_offset ?? browserOff, overdue, remember, go, narrow, row: narrow ? 44 : 24, doneN,
    ext: byExt, tone: (id) => toneOf(prefs, subs, id), subName };
  const side = r && clock && (
    <Sidebar api={api} date={date} days={r.days} today={clock.today} subs={subs} prefs={prefs} setPref={setPref} reload={() => { reloadSubs(); load(); }}
      onPick={(d) => go({ date: d })} />
  );

  return (
    <main className="cal">
      <PageHead>{t.title}</PageHead>
      <div className="cal-layout">
        {!narrow && side}
        <div className="cal-main">
          <header className="cal-top">
            {r && <h2 className="cal-period">{period(t, view, r.days)}</h2>}
            <div className="cal-bar">
              <div className="seg" role="group" aria-label={t.viewLabel}>
                {VIEWS.map((v) => (
                  <button key={v} type="button" aria-pressed={v === view} onClick={() => go({ view: v })}>{t.views[v]}</button>
                ))}
              </div>
              <div className="seg cal-nav">
                <button type="button" aria-label={t.prev} onClick={() => date && go({ date: step(view, date, -1) })}>‹</button>
                <button type="button" onClick={() => clock && go({ date: clock.today })}>{t.today}</button>
                <button type="button" aria-label={t.next} onClick={() => date && go({ date: step(view, date, 1) })}>›</button>
              </div>
              <span className="cal-bar-gap" />
              <ProjectPick value={project} onChange={(p) => go({ project: p })} />
              {date && <Go className="btn primary" to={"/new?" + new URLSearchParams({ planned_for: date, ...(project ? { project } : {}) })}>{t.newItem}</Go>}
            </div>
            {clock && clock.utc_offset !== browserOff && <p className="sub">{t.hostTime(clock.utc_offset)}</p>}
          </header>
          {narrow && side && <Disclosure className="cal-side-disc" summary={t.calendars} persistKey="calendar.side">{side}</Disclosure>}
          {error != null && <ErrorNote error={error} />}
          {!byDay || !r ? (
            error == null && <Skeleton label={t.loading} />
          ) : (
            <>
              {total === 0 && <EmptyState title={t.empty} />}
              {view === "day" && <DayView day={r.days[0]} byDay={byDay} grid={grid} ctx={ctx} />}
              {view === "week" && (narrow ? <WeekList days={r.days} byDay={byDay} ctx={ctx} /> : <WeekView days={r.days} byDay={byDay} grid={grid} ctx={ctx} />)}
              {view === "month" && <MonthView days={r.days} month={date.slice(0, 7)} byDay={byDay} ctx={ctx} />}
              {done && (
                <DoneSection list={doneAll.filter((d) => d.day >= doneFrom && d.day <= doneTo)} unknown={done.unknown.filter((i) => !project || i.project === project)}
                  from={doneFrom} to={doneTo} offset={ctx.offset} onLeave={remember} />
              )}
            </>
          )}
        </div>
      </div>
    </main>
  );
}

interface Ctx {
  today: string;
  offset: string;
  overdue: number;
  remember: () => void;
  go: (n: { view?: View; date?: string }) => void;
  narrow: boolean;
  /** 半小时一行的高度（px）：窄屏按 44px 的触控高度。 */
  row: number;
  /** 每天完成的件数（按完成那天），日期旁的轻量标记。 */
  doneN: Map<string, number>;
  /** 订阅日历按天排好的条目、各订阅的颜色与名字。 */
  ext: Map<string, Ext[]>;
  tone: (source: string) => Tone;
  subName: (source: string) => string;
}
type T = (typeof strings)["zh"];
type ByDay = Map<string, Entry[]>;

function period(t: T, view: View, days: string[]): string {
  if (view === "month") {
    const mid = days[15];
    return t.monthTitle(Number(mid.slice(0, 4)), Number(mid.slice(5, 7)));
  }
  return view === "day" ? t.periodDay(days[0], t.weekdays[(new Date(days[0] + "T00:00:00Z").getUTCDay() + 6) % 7]) : t.periodWeek(days[0], days[6]);
}

function ProjectPick({ value, onChange }: { value: string; onChange: (p: string) => void }) {
  const t = useT(strings);
  const projects = useNamed("project");
  return (
    <label>
      {t.projectFilter}{" "}
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">{t.allProjects}</option>
        {projects.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
      </select>
    </label>
  );
}

/** 一条事项：点开直接进事项详情；悬停或聚焦出一张只读卡，读屏读同样几项。原始 id 只在"显示原始值"时出现。 */
function EntryLink({ e, ctx, children, className, style }: { e: Entry; ctx: Ctx; children: ReactNode; className?: string; style?: CSSProperties }) {
  const t = useT(strings);
  const label = useLabel();
  const raw = useRaw();
  const projects = useNamed("project");
  const it = e.item;
  const pname = it.project ? projects.find((p) => p.id === it.project)?.name ?? "" : "";
  const card = [
    it.title,
    it.planned_for && [t.planOn(it.planned_for), it.planned_slot].filter(Boolean).join(" "),
    pname,
    label("phase", it.phase),
    e.due && t.dueOn(e.due.time ? `${e.due.date} ${e.due.time}` : e.due.date),
    raw && t.rawId(it.id),
  ].filter(Boolean) as string[];
  const cls = ["cal-entry", "s-" + e.status, e.overdue && "is-overdue", e.pastDue && "is-pastdue", className].filter(Boolean).join(" ");
  return (
    <Go to={"/items/" + encodeURIComponent(it.id)} className={cls} style={style} aria-label={card.join(t.listSep)} onClick={ctx.remember}>
      {children}
      <span className="cal-card" aria-hidden="true">{card.map((c, i) => <span key={i}>{c}</span>)}</span>
    </Go>
  );
}

/** 状态标记：在等、等你决定、已完成、过期未办、已过截止、晚于截止、时间重叠；"要做"不标。 */
function Marks({ e, overlap }: { e: Entry; overlap?: boolean }) {
  const t = useT(strings);
  const m: [string, string][] = [];
  if (e.status !== "todo") m.push([e.status, t.status[e.status]]);
  if (e.overdue) m.push(["overdue", t.overdue]);
  if (e.dueHere && e.type === "plan") m.push([e.pastDue ? "pastdue" : "due", e.pastDue ? t.pastDue : e.due?.time ? t.dueAt(e.due.time) : t.due]);
  else if (e.pastDue) m.push(["pastdue", t.pastDue]);
  if (e.lateVsDue) m.push(["late", t.lateVsDue]);
  if (overlap) m.push(["overlap", t.overlap]);
  return <>{m.map(([k, v]) => <span key={k} className={"cal-mark line-1 m-" + k}>{v}</span>)}</>;
}

/** 一行：时间（有时段的写开始或起止）、标题、标记；项目名只在日视图写。 */
function Line({ e, ctx, range: showRange, project }: { e: Entry; ctx: Ctx; range?: boolean; project?: boolean }) {
  const t = useT(strings);
  const projects = useNamed("project");
  const time = e.type === "due" ? (e.due?.time ? t.dueAt(e.due.time) : t.due) : e.slot ? (showRange ? slotOf(e.slot[0], e.slot[1]) : hhmm(e.slot[0])) : "";
  const pname = project && e.item.project ? projects.find((p) => p.id === e.item.project)?.name : "";
  return (
    <EntryLink e={e} ctx={ctx}>
      {e.status === "done" && <span aria-hidden="true">✓ </span>}
      {time && <span className={e.type === "due" ? "cal-time cal-due" : "cal-time"}>{time}</span>}
      <span className="cal-title line-1">{e.item.title}</span>
      {pname && <span className="sub">{pname}</span>}
      <Marks e={e} />
    </EntryLink>
  );
}

/** 日期旁的完成件数：只是标记，明细在下方的已完成。 */
function DoneMark({ day, ctx }: { day: string; ctx: Ctx }) {
  const t = useT(strings);
  const n = ctx.doneN.get(day);
  return n ? <span className="cal-donemark" title={t.doneMark(n)}><span aria-hidden="true">✓{n}</span><span className="sr-only">{t.doneMark(n)}</span></span> : null;
}

function OverdueLine({ ctx }: { ctx: Ctx }) {
  const t = useT(strings);
  if (!ctx.overdue) return null;
  return <p className="cal-overdue">{t.overdueLine(ctx.overdue)} · <Link to="/today">{t.toToday}</Link></p>;
}

/** 截止栏或未定时栏：limit 之外写"还有 n 件"，点开进当天的日视图。 */
function Bar({ list, ctx, day, limit, project }: { list: Entry[]; ctx: Ctx; day: string; limit?: number; project?: boolean }) {
  const t = useT(strings);
  const shown = limit ? list.slice(0, limit) : list;
  return (
    <ul className="cal-list">
      {shown.map((e) => <li key={e.type + e.item.id}><Line e={e} ctx={ctx} project={project} /></li>)}
      {list.length > shown.length && <li><button type="button" className="link" onClick={() => ctx.go({ view: "day", date: day })}>{t.more(list.length - shown.length)}</button></li>}
    </ul>
  );
}

/** 订阅日历的一条：只读。点开出一张详情卡（时间、地点、来自哪个订阅、原日程链接），不进事项；Esc 或点外面关闭。 */
function ExtEntry({ x, ctx, className, style, range: showRange }: { x: Ext; ctx: Ctx; className?: string; style?: CSSProperties; range?: boolean }) {
  const t = useT(strings);
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    if (!open) return;
    const away = (e: MouseEvent) => !box.current?.contains(e.target as Node) && setOpen(false);
    document.addEventListener("mousedown", away);
    return () => document.removeEventListener("mousedown", away);
  }, [open]);
  const ev = x.ev;
  const time = extWhen(ev, ctx.offset);
  const short = x.slot ? (showRange && x.slot[1] > x.slot[0] ? slotOf(x.slot[0], x.slot[1]) : hhmm(x.slot[0])) : "";
  const cal = ctx.subName(ev.source);
  return (
    <span ref={box} className={["cal-ext-wrap", className].filter(Boolean).join(" ")} style={style}
      onKeyDown={(e) => { if (e.key === "Escape" && open) { e.preventDefault(); setOpen(false); } }}>
      <button type="button" className={"bare cal-entry cal-ext tone-" + ctx.tone(ev.source) + (x.slot ? "" : " is-allday") + (x.cont ? " is-cont" : "") + (x.more ? " is-more" : "")}
        aria-expanded={open} aria-label={t.extLabel(ev.title, time, cal)} onClick={() => setOpen(!open)}>
        {short && <span className="cal-time">{short}</span>}
        <span className="cal-title line-1">{ev.title}</span>
      </button>
      {open && (
        <span className="popover cal-pop" role="dialog" aria-label={ev.title}>
          <strong>{ev.title}</strong>
          <span>{time}</span>
          {ev.location && <span className="sub">{ev.location}</span>}
          <span className={"cal-pop-cal tone-" + ctx.tone(ev.source)}><span className="cal-swatch" aria-hidden="true" />{cal}</span>
          <span className="sub">{t.readOnly}</span>
          {ev.link && /^https?:\/\//i.test(ev.link) && <a href={ev.link} target="_blank" rel="noopener noreferrer">{t.openOriginal} ↗</a>}
        </span>
      )}
    </span>
  );
}

/** 订阅条目的完整时间：全天写日期，跨天写起止，同一天写日期与钟点。按主机时区。 */
function extWhen(ev: CalendarEvent, offset: string): string {
  if (ev.all_day || /^\d{4}-\d{2}-\d{2}$/.test(ev.starts_at)) {
    const from = ev.starts_at.slice(0, 10);
    const last = ev.ends_at && ev.ends_at.slice(0, 10) > from ? addDays(ev.ends_at.slice(0, 10), -1) : from;
    return last === from ? from : `${from} – ${last}`;
  }
  const s = hostParts(ev.starts_at, offset);
  if (!ev.ends_at) return `${s.date} ${s.time.slice(0, 5)}`;
  const e = hostParts(ev.ends_at, offset);
  return e.date === s.date ? `${s.date} ${s.time.slice(0, 5)} – ${e.time.slice(0, 5)}` : `${s.date} ${s.time.slice(0, 5)} – ${e.date} ${e.time.slice(0, 5)}`;
}

/** 全天栏：订阅日历里的全天日程与跨天日程中间的整天。limit 之外写"还有 n 件"。 */
function AllDayBar({ list, ctx, day, limit }: { list: Ext[]; ctx: Ctx; day: string; limit?: number }) {
  const t = useT(strings);
  const shown = limit ? list.slice(0, limit) : list;
  return (
    <ul className="cal-list">
      {shown.map((x) => <li key={x.ev.event}><ExtEntry x={x} ctx={ctx} /></li>)}
      {list.length > shown.length && <li><button type="button" className="link" onClick={() => ctx.go({ view: "day", date: day })}>{t.more(list.length - shown.length)}</button></li>}
    </ul>
  );
}

const allDay = (ctx: Ctx, d: string) => (ctx.ext.get(d) ?? []).filter((x) => !x.slot);
const timedExt = (ctx: Ctx, d: string) => (ctx.ext.get(d) ?? []).filter((x) => x.slot);

function DayView({ day, byDay, grid, ctx }: { day: string; byDay: ByDay; grid: RefObject<HTMLDivElement>; ctx: Ctx }) {
  const t = useT(strings);
  const s = split(byDay.get(day));
  return (
    <section aria-label={day}>
      {day === ctx.today && <OverdueLine ctx={ctx} />}
      {allDay(ctx, day).length > 0 && <div className="cal-row"><span className="cal-head">{t.allDay}</span><AllDayBar list={allDay(ctx, day)} ctx={ctx} day={day} /></div>}
      {s.due.length > 0 && <div className="cal-row"><span className="cal-head">{t.dueBar}</span><Bar list={s.due} ctx={ctx} day={day} project /></div>}
      {s.untimed.length > 0 && <div className="cal-row"><span className="cal-head">{t.untimedBar}</span><Bar list={s.untimed} ctx={ctx} day={day} project /></div>}
      <TimeGrid days={[day]} byDay={byDay} grid={grid} ctx={ctx} detail />
    </section>
  );
}

function WeekView({ days, byDay, grid, ctx }: { days: string[]; byDay: ByDay; grid: RefObject<HTMLDivElement>; ctx: Ctx }) {
  const t = useT(strings);
  const s = days.map((d) => split(byDay.get(d)));
  return (
    <section aria-label={`${days[0]} – ${days[6]}`}>
      <div className="cal-week cal-week-head">
        <span />
        {days.map((d, i) => (
          <button key={d} type="button" className={"link cal-dayhead" + (d === ctx.today ? " is-today" : "") + (i >= 5 ? " is-weekend" : "")} onClick={() => ctx.go({ view: "day", date: d })}>
            <span className="cal-wd">{t.weekdays[i]}</span> <span className="cal-dnum">{Number(d.slice(8))}</span> <DoneMark day={d} ctx={ctx} />
          </button>
        ))}
      </div>
      {days.includes(ctx.today) && ctx.overdue > 0 && (
        <div className="cal-week"><span />{days.map((d) => <div key={d}>{d === ctx.today && <OverdueLine ctx={ctx} />}</div>)}</div>
      )}
      {days.some((d) => allDay(ctx, d).length) && (
        <div className="cal-week"><span className="cal-head">{t.allDay}</span>{days.map((d) => <div key={d}><AllDayBar list={allDay(ctx, d)} ctx={ctx} day={d} limit={3} /></div>)}</div>
      )}
      {s.some((x) => x.due.length) && (
        <div className="cal-week"><span className="cal-head">{t.dueBar}</span>{days.map((d, i) => <div key={d}><Bar list={s[i].due} ctx={ctx} day={d} limit={3} /></div>)}</div>
      )}
      {s.some((x) => x.untimed.length) && (
        <div className="cal-week"><span className="cal-head">{t.untimedBar}</span>{days.map((d, i) => <div key={d}><Bar list={s[i].untimed} ctx={ctx} day={d} limit={3} /></div>)}</div>
      )}
      <TimeGrid days={days} byDay={byDay} grid={grid} ctx={ctx} />
    </section>
  );
}

/** 0–24 点、每行半小时的时间格；点空白格去新建页，预填那天与"该格开始、往后一小时"（最晚 24:00）。 */
function TimeGrid({ days, byDay, grid, ctx, detail }: { days: string[]; byDay: ByDay; grid: RefObject<HTMLDivElement>; ctx: Ctx; detail?: boolean }) {
  const t = useT(strings);
  const nowMin = (() => {
    const p = hostParts(Date.now(), ctx.offset).time;
    return Number(p.slice(0, 2)) * 60 + Number(p.slice(3, 5));
  })();
  const ROW = ctx.row;
  const rows = Array.from({ length: 48 }, (_, i) => i * 30);
  return (
    <div className="cal-grid" ref={grid} style={{ ["--cols" as string]: days.length }}>
      <div className="cal-hours" aria-hidden="true">{rows.map((m) => <span key={m} style={{ height: ROW }}>{m % 60 === 0 ? hhmm(m) : ""}</span>)}</div>
      {days.map((d, di) => {
        const { blocks, overflow } = lanes<Entry | Ext>([...split(byDay.get(d)).timed, ...timedExt(ctx, d)]);
        return (
          <div key={d} className={"cal-col" + (d === ctx.today ? " is-today" : "") + (days.length === 7 && di >= 5 ? " is-weekend" : "")} style={{ height: 48 * ROW }}>
            {rows.map((m) => (
              <Go key={m} className="cal-slot" style={{ top: (m / 30) * ROW, height: ROW }} aria-label={t.newAt(d, hhmm(m))}
                to={"/new?" + new URLSearchParams({ planned_for: d, planned_slot: slotOf(m, Math.min(m + 60, 1440)) })} onClick={ctx.remember} />
            ))}
            {blocks.map((b) => {
              const [s, e] = b.entry.slot!;
              const short = e - s <= 30;
              const place = { top: (s / 30) * ROW, height: (Math.max(e - s, 30) / 30) * ROW - 2, left: `${(b.col / b.cols) * 100}%`, width: `calc(${100 / b.cols}% - 2px)` };
              if ("ev" in b.entry) return <ExtEntry key={"x" + b.entry.ev.event} x={b.entry} ctx={ctx} className={"cal-block" + (short ? " short" : "")} style={place} range />;
              const it = b.entry;
              return (
                <EntryLink key={it.item.id} e={it} ctx={ctx} className={"cal-block" + (short ? " short" : "")} style={place}>
                  {it.status === "done" && <span aria-hidden="true">✓ </span>}
                  <span className="cal-time">{slotOf(s, e)}</span> <span className="cal-title line-1">{it.item.title}</span>
                  {detail && !short && <ProjectName id={it.item.project} />}
                  <Marks e={it} overlap={b.overlap} />
                </EntryLink>
              );
            })}
            {overflow.map((o) => (
              <details key={o.start} className="cal-overflow" style={{ top: (o.start / 30) * ROW, left: "66.6%", width: "33.3%" }}>
                <summary>{t.plus(o.entries.length)}</summary>
                <ul className="cal-list">{[...o.entries].sort((a, b) => a.slot![0] - b.slot![0]).map((e) => "ev" in e
                  ? <li key={"x" + e.ev.event}><ExtEntry x={e} ctx={ctx} range /></li>
                  : <li key={e.item.id}><Line e={e} ctx={ctx} range /></li>)}</ul>
              </details>
            ))}
            {d === ctx.today && <div className="cal-now" style={{ top: (nowMin / 30) * ROW }} aria-label={t.now} />}
          </div>
        );
      })}
    </div>
  );
}

function ProjectName({ id }: { id?: string }) {
  const projects = useNamed("project");
  const n = id ? projects.find((p) => p.id === id)?.name : "";
  return n ? <span className="sub"> {n}</span> : null;
}

/** 窄屏的周：七天的列表，没有安排的一天写"没有安排"。 */
function WeekList({ days, byDay, ctx }: { days: string[]; byDay: ByDay; ctx: Ctx }) {
  const t = useT(strings);
  return (
    <section aria-label={`${days[0]} – ${days[6]}`}>
      {days.map((d, i) => {
        const list = cells(byDay.get(d), ctx.ext.get(d));
        return (
          <div key={d} className={"cal-day" + (d === ctx.today ? " is-today" : "")}>
            <h2><button type="button" className="link" onClick={() => ctx.go({ view: "day", date: d })}>{t.dayTitle(d, t.weekdays[i])}</button> <DoneMark day={d} ctx={ctx} /></h2>
            {d === ctx.today && <OverdueLine ctx={ctx} />}
            {list.length ? <CellList list={list} ctx={ctx} day={d} /> : <p className="sub">{t.nothing}</p>}
          </div>
        );
      })}
    </section>
  );
}

/** 月：6×7 格，周一开始；每格最多 3 条，多的写"还有 n 件"；窄屏只给圆点与条数。 */
function MonthView({ days, month, byDay, ctx }: { days: string[]; month: string; byDay: ByDay; ctx: Ctx }) {
  const t = useT(strings);
  return (
    <section aria-label={month}>
      <div className="cal-month cal-month-head" aria-hidden="true">{t.weekdays.map((w) => <span key={w}>{w}</span>)}</div>
      <div className="cal-month">
        {days.map((d, i) => {
          const list = cells(byDay.get(d), ctx.ext.get(d));
          const cls = ["cal-cell", d.slice(0, 7) !== month && "is-other", d === ctx.today && "is-today", i % 7 >= 5 && "is-weekend"].filter(Boolean).join(" ");
          if (ctx.narrow) {
            return (
              <button key={d} type="button" className={cls} aria-label={`${d} ${t.count(list.length)}`} onClick={() => ctx.go({ view: "day", date: d })}>
                <span className="cal-num">{Number(d.slice(8))}</span>
                {list.length > 0 && <span className="cal-dots">{"•".repeat(Math.min(list.length, 3))} {list.length}</span>}
                <DoneMark day={d} ctx={ctx} />
              </button>
            );
          }
          return (
            <div key={d} className={cls}>
              <div className="cal-cellhead">
                <span><button type="button" className="link cal-num" onClick={() => ctx.go({ view: "day", date: d })}>{Number(d.slice(8))}</button> <DoneMark day={d} ctx={ctx} /></span>
                <Go className="cal-add" to={"/new?planned_for=" + d} aria-label={t.newOn(d)} onClick={ctx.remember}>+</Go>
              </div>
              {d === ctx.today && <OverdueLine ctx={ctx} />}
              <CellList list={list} ctx={ctx} day={d} limit={3} />
            </div>
          );
        })}
      </div>
    </section>
  );
}

/** 月格与窄屏周列表里一天的条目：事项的截止 → 订阅的全天 → 有时段的（事项与订阅按开始时间混排）→ 事项的未定时。 */
type Cell = { k: "item"; e: Entry } | { k: "ext"; x: Ext };
function cells(list: Entry[] | undefined, xs: Ext[] | undefined): Cell[] {
  const s = split(list);
  const ext = xs ?? [];
  const timed: Cell[] = [...s.timed.map((e): Cell => ({ k: "item", e })), ...ext.filter((x) => x.slot).map((x): Cell => ({ k: "ext", x }))];
  const start = (c: Cell) => (c.k === "item" ? c.e.slot![0] : c.x.slot![0]);
  timed.sort((a, b) => start(a) - start(b));
  return [...s.due.map((e): Cell => ({ k: "item", e })), ...ext.filter((x) => !x.slot).map((x): Cell => ({ k: "ext", x })), ...timed, ...s.untimed.map((e): Cell => ({ k: "item", e }))];
}

function CellList({ list, ctx, day, limit }: { list: Cell[]; ctx: Ctx; day: string; limit?: number }) {
  const t = useT(strings);
  const shown = limit ? list.slice(0, limit) : list;
  return (
    <ul className="cal-list">
      {shown.map((c) => c.k === "item"
        ? <li key={c.e.type + c.e.item.id}><Line e={c.e} ctx={ctx} /></li>
        : <li key={"x" + c.x.ev.event}><ExtEntry x={c.x} ctx={ctx} /></li>)}
      {list.length > shown.length && <li><button type="button" className="link" onClick={() => ctx.go({ view: "day", date: day })}>{t.more(list.length - shown.length)}</button></li>}
    </ul>
  );
}
