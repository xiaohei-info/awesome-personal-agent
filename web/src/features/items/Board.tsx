import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { errorText, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { useNarrow } from "../../app/Shell";
import { Pick, useLabel } from "../../app/values";
import { EntityPick, useNames } from "../../app/names";
import { WAITING } from "../../app/ids";
import { inFlight, useRunning } from "../../app/running";
import { Disclosure, Icon, StatusIcon, StatusTag, statusOf, toast, toastError, undoToast } from "../../app/ui";
import type { Item } from "./ItemsPage";
import { deadlineText, useHostClock } from "./schedule";
import { strings } from "./strings";

// 看板（界面设计 §9.4、决定 115）：列就是阶段，只改前端。拖放走指针事件（桌面鼠标按住拖，触屏长按再拖），
// 键盘在卡片上空格拿起、←→ 选列、回车放下；都走同一个阶段转移接口（POST /items/{id}/transition，带 If-Match）。
// 进入条件（等待要等谁、委派完成要依据、进等你决定要先有问题）由内核判定，待验收由执行者交回、在详情里验收通过或退回，
// 看板上不拖入拖出。这里只在松手时补齐要填的并如实显示服务端的原因。撤销是反向转移回原阶段（本人自己的改动 item.revert 撤不了）。
// 列内顺序不持久化，按传进来的顺序显示。

/** 视图记在哪一类页面上：事项页一份，项目页一份（不按项目各记）。 */
export type LayoutScope = "items" | "project";
const LAYOUT_KEY = (scope: LayoutScope) => "apa.layout." + scope;

/** 列表或看板：地址参数 layout 优先（链接可分享、后退正确），没有就取这台浏览器上次在这类页面选的。 */
export function useLayout(scope: LayoutScope): ["list" | "board", (l: "list" | "board") => void] {
  const [params, setParams] = useSearchParams();
  const p = params.get("layout");
  const layout = p === "board" || p === "list" ? p : localStorage.getItem(LAYOUT_KEY(scope)) === "board" ? "board" : "list";
  const set = (l: "list" | "board") => {
    localStorage.setItem(LAYOUT_KEY(scope), l);
    const next = new URLSearchParams(params);
    next.set("layout", l);
    next.delete("page");
    setParams(next, { replace: true });
  };
  return [layout, set];
}

export function LayoutSwitch({ scope }: { scope: LayoutScope }) {
  const t = useT(strings);
  const [layout, set] = useLayout(scope);
  return (
    <span className="chips layout-switch" role="group" aria-label={t.layout}>
      <button type="button" aria-pressed={layout === "list"} onClick={() => set("list")}>{t.layoutList}</button>
      <button type="button" aria-pressed={layout === "board"} onClick={() => set("board")}>{t.layoutBoard}</button>
    </span>
  );
}

/** 列的先后：要你处理的（等你决定、待验收）在最左。 */
export const COLUMNS = ["needs_input", "review", "open", "waiting", "done", "proposed", "dropped"] as const;
type Col = (typeof COLUMNS)[number];
/** 已完成只显示最近这么多条。 */
export const DONE_SHOWN = 20;
const fixed = (phase: string) => phase === "needs_input" || phase === "review" || phase === "proposed";
/** 触屏按住这么久才拿起（之前手指移动就是滚动页面）；鼠标移动超过这么多像素才算拖。 */
const LONG_PRESS = 400, SLOP_TOUCH = 8, SLOP_MOUSE = 4;
/** 拖到离视口或看板边缘这么近时自动滚动。 */
const EDGE = 48;

type Pending = { item: Item; to: "waiting" | "done" | "dropped" };
type Drag = { id: string; x: number; y: number; dx: number; dy: number; w: number };

export function Board({ items, where, onChange, showProject = true, linkState, project }: {
  items: Item[];
  /** 写进处理经过的「在哪里做的」 */
  where: string;
  /** 一件事有了新值（先在本地移动，写完换成服务端的值） */
  onChange: (it: Item) => void;
  showProject?: boolean;
  linkState?: unknown;
  /** 看板所属的项目（项目页，或事项页筛了项目）：「去看建议」带上它 */
  project?: string;
}) {
  const t = useT(strings);
  const { api } = useSession();
  const label = useLabel();
  const narrow = useNarrow();
  const [showDropped, setShowDropped] = useState(false);
  const [over, setOver] = useState<Col | null>(null);
  const [drag, setDrag] = useState<Drag | null>(null);
  // 键盘拿起的卡片与当前选中的列
  const [lifted, setLifted] = useState<{ id: string; to: Col } | null>(null);
  const [say, setSay] = useState("");
  const [pending, setPending] = useState<Pending | null>(null);
  const boardRef = useRef<HTMLDivElement>(null);
  // 已完成按完成时刻取最近的：列表接口只在 phase=done 时给 done_at。读不到就按传进来的顺序。
  const [doneAt, setDoneAt] = useState<Record<string, string>>({});
  useEffect(() => void api.get<{ done_at?: Record<string, string> }>("/items?phase=done").then((r) => setDoneAt(r.done_at ?? {}), () => setDoneAt({})), [api]);
  const { utc_offset: offset } = useHostClock(api);
  const { active } = useRunning();
  const running = new Set((active ?? []).filter((a) => inFlight(a.state) && a.item?.id).map((a) => a.item!.id));

  const byPhase = (ph: Col) => items.filter((i) => i.phase === ph);
  const done = byPhase("done").sort((a, b) => (doneAt[b.id] ?? "").localeCompare(doneAt[a.id] ?? ""));
  const cols = COLUMNS.filter((c) => c !== "dropped" || showDropped);

  const move = async (it: Item, to: string, extra: Record<string, unknown> = {}) => {
    const path = "/items/" + encodeURIComponent(it.id);
    onChange({ ...it, phase: to, ...(extra.waiting_on ? { waiting_on: extra.waiting_on as Item["waiting_on"] } : {}) });
    let ok = true;
    try {
      await api.post(path + "/transition", { to, reason: t.boardReason(where), ...extra }, { "If-Match": String(it.version) });
    } catch (e) {
      ok = false;
      toastError(e);
    }
    // 成败都重读这一件：失败（版本冲突、进入条件不满足）时卡片回到服务端的阶段。
    const after = await api.get<{ item: Item }>(path).then((r) => r.item, () => null);
    onChange(after ?? it);
    if (!ok || !after || after.phase !== to) return;
    const back = { to: it.phase, reason: t.rowUndoReason(where), ...(it.phase === "waiting" && it.waiting_on ? { waiting_on: it.waiting_on } : {}) };
    undoToast(t.boardMoved(after.title, label("phase", to)), async () => {
      try {
        await api.post(path + "/transition", back, { "If-Match": String(after.version) });
        toast(t.undone(label("phase", it.phase)));
      } catch (e) {
        toastError(t.undoFailed(errorText(e)));
      }
      await api.get<{ item: Item }>(path).then((r) => onChange(r.item), () => undefined);
    });
  };

  /** 拖不进去的原因（按列规则）；能去就是 null。 */
  const blocked = (it: Item, to: Col): string | null =>
    it.phase === "needs_input" ? t.boardFromAsk
    : it.phase === "review" ? t.boardFromReview
    : it.phase === "proposed" ? t.boardFromProposed
    : to === "needs_input" ? t.boardToAsk
    : to === "review" ? t.boardToReview
    : to === "proposed" ? t.boardToProposed
    : null;

  /** 放到某列：拦下不能去的并说明原因，要补信息的先问，其余直接转。 */
  const request = (it: Item, to: Col) => {
    if (it.phase === to) return;
    const no = blocked(it, to);
    if (no) return void toast(no);
    if (to === "waiting" || to === "dropped" || (to === "done" && it.kind === "delegation")) return setPending({ item: it, to });
    void move(it, to);
  };

  // 指针拖放：一次手势的现场放在 ref 里，监听挂在 window 上（指针移出卡片、移出看板都还收得到）。
  const g = useRef<{ id: string; pid: number; touch: boolean; sx: number; sy: number; x: number; y: number; started: boolean; timer?: number; el: HTMLElement; over: Col | null; raf?: number } | null>(null);
  const live = useRef({ items, request });
  live.current = { items, request };
  const colAt = (x: number, y: number) => (document.elementFromPoint?.(x, y)?.closest<HTMLElement>(".board-col")?.dataset.phase as Col | undefined) ?? null;
  const track = (x: number, y: number) => {
    const c = g.current!;
    c.x = x; c.y = y;
    c.over = colAt(x, y);
    setOver(c.over);
    setDrag((d) => d && { ...d, x, y });
  };
  const end = () => {
    const c = g.current;
    if (!c) return;
    window.clearTimeout(c.timer);
    if (c.raf) cancelAnimationFrame(c.raf);
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", onUp);
    window.removeEventListener("pointercancel", onCancel);
    window.removeEventListener("touchend", onTouchEnd);
    window.removeEventListener("touchcancel", onTouchCancel);
    window.removeEventListener("keydown", onEsc, true);
    g.current = null;
    setDrag(null);
    setOver(null);
  };
  const begin = () => {
    const c = g.current!;
    const r = c.el.getBoundingClientRect();
    c.started = true;
    setDrag({ id: c.id, x: c.x, y: c.y, dx: c.x - r.left, dy: c.y - r.top, w: r.width });
    track(c.x, c.y);
    // 靠近边缘时自动滚动：窄屏各列竖排要滚页面，宽屏各列横排要滚看板。
    const step = () => {
      const k = g.current;
      if (!k?.started) return;
      const vy = k.y < EDGE ? -(EDGE - k.y) / 3 : k.y > innerHeight - EDGE ? (k.y - innerHeight + EDGE) / 3 : 0;
      if (vy) window.scrollBy(0, vy);
      const b = boardRef.current, br = b?.getBoundingClientRect();
      const vx = !b || !br ? 0 : k.x < br.left + EDGE ? -(br.left + EDGE - k.x) / 3 : k.x > br.right - EDGE ? (k.x - br.right + EDGE) / 3 : 0;
      if (vx && b) b.scrollLeft += vx;
      if (vx || vy) track(k.x, k.y);
      k.raf = requestAnimationFrame(step);
    };
    if (typeof requestAnimationFrame === "function") c.raf = requestAnimationFrame(step);
  };
  function onMove(e: PointerEvent) {
    const c = g.current;
    if (!c || e.pointerId !== c.pid) return;
    if (c.started) return track(e.clientX, e.clientY);
    const far = Math.hypot(e.clientX - c.sx, e.clientY - c.sy);
    c.x = e.clientX; c.y = e.clientY;
    if (c.touch) { if (far > SLOP_TOUCH) end(); } // 长按前手指动了：这是在滚动页面
    else if (far > SLOP_MOUSE) begin();
  }
  /** 松手：started 时放到 to 列（拖完不算点了卡上的链接）。 */
  const finish = (to: Col | null) => {
    const c = g.current;
    if (!c) return;
    const { started, id } = c;
    end();
    if (!started) return;
    // 拖完松手不算点了卡上的链接。
    const stop = (ev: Event) => { ev.preventDefault(); ev.stopPropagation(); };
    window.addEventListener("click", stop, { capture: true, once: true });
    setTimeout(() => window.removeEventListener("click", stop, { capture: true }), 0);
    const it = live.current.items.find((i) => i.id === id);
    if (it && to) live.current.request(it, to);
  };
  // 触屏拿起之后以 touchend 为准：有的浏览器在长按后的松手只发 pointercancel、不发 pointerup。
  function onUp(e: PointerEvent) {
    const c = g.current;
    if (!c || e.pointerId !== c.pid || (c.touch && c.started)) return;
    finish(c.started ? colAt(e.clientX, e.clientY) ?? c.over : null);
  }
  function onCancel(e: PointerEvent) {
    const c = g.current;
    if (c && e.pointerId === c.pid && !(c.touch && c.started)) end();
  }
  function onTouchEnd() {
    const c = g.current;
    if (c?.touch && c.started) finish(colAt(c.x, c.y) ?? c.over);
  }
  function onTouchCancel() {
    if (g.current?.touch && g.current.started) end();
  }
  // 拿起之后不让触屏滚动页面（滚动由靠边自动滚动代替）。
  function onTouchMove(e: TouchEvent) {
    if (g.current?.started && e.cancelable) e.preventDefault();
  }
  function onEsc(e: KeyboardEvent) {
    if (e.key === "Escape" && g.current) { e.preventDefault(); e.stopPropagation(); end(); }
  }
  useEffect(() => end, []); // eslint-disable-line react-hooks/exhaustive-deps
  // 不让拿起后的触屏滚动页面：非被动的 touchmove 要在按下之前就挂在看板上，浏览器才会等它决定（按下后才挂的不能取消滚动）。
  useEffect(() => {
    const b = boardRef.current;
    b?.addEventListener("touchmove", onTouchMove, { passive: false });
    return () => b?.removeEventListener("touchmove", onTouchMove);
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const onPointerDown = (it: Item) => (e: React.PointerEvent<HTMLLIElement>) => {
    if (fixed(it.phase) || g.current || (e.pointerType === "mouse" && e.button !== 0)) return;
    if ((e.target as HTMLElement).closest("button, input, select, textarea")) return;
    const touch = e.pointerType !== "mouse";
    g.current = { id: it.id, pid: e.pointerId, touch, sx: e.clientX, sy: e.clientY, x: e.clientX, y: e.clientY, started: false, el: e.currentTarget, over: null };
    if (touch) g.current.timer = window.setTimeout(() => g.current && !g.current.started && begin(), LONG_PRESS);
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onCancel);
    if (touch) {
      window.addEventListener("touchend", onTouchEnd);
      window.addEventListener("touchcancel", onTouchCancel);
    }
    window.addEventListener("keydown", onEsc, true);
  };

  // 键盘：聚焦卡片，空格（或回车）拿起，←→（窄屏也可 ↑↓）选列，回车或空格放下，Esc 取消。
  const onCardKey = (it: Item) => (e: React.KeyboardEvent<HTMLLIElement>) => {
    if (e.target !== e.currentTarget || fixed(it.phase)) return;
    const here = lifted?.id === it.id ? lifted : null;
    if (!here) {
      if (e.key !== " " && e.key !== "Enter") return;
      e.preventDefault();
      setLifted({ id: it.id, to: it.phase as Col });
      setSay(t.boardLifted(it.title, t.boardCol[it.phase]));
      return;
    }
    const step = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key];
    if (step) {
      e.preventDefault();
      const n = cols.indexOf(here.to);
      const to = cols[Math.min(cols.length - 1, Math.max(0, n + step))];
      setLifted({ id: it.id, to });
      setSay(t.boardLifted(it.title, t.boardCol[to]) + (blocked(it, to) && to !== it.phase ? " · " + t.boardNoDrop : ""));
    } else if (e.key === " " || e.key === "Enter") {
      e.preventDefault();
      setLifted(null);
      setSay("");
      request(it, here.to);
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      setLifted(null);
      setSay(t.boardCanceled);
    }
  };

  // 正在拖（或键盘拿起）的那张卡与它此刻指着的列：列上标出能不能放，不能放的写原因。
  const moving = drag ? items.find((i) => i.id === drag.id) : lifted ? items.find((i) => i.id === lifted.id) : undefined;
  const target = drag ? over : lifted?.to ?? null;
  const verdict = (col: Col) => (!moving || target !== col || moving.phase === col ? null : blocked(moving, col) ?? "ok");

  const card = (i: Item) => (
    <Card key={i.id} item={i} offset={offset} draggable={!fixed(i.phase)} showProject={showProject} running={running.has(i.id)} linkState={linkState}
      dragging={drag?.id === i.id} lifted={lifted?.id === i.id} onPointerDown={onPointerDown(i)} onKeyDown={onCardKey(i)} onBlur={() => lifted?.id === i.id && setLifted(null)} />
  );
  const head = (col: Col, n: number) => <h2><StatusIcon status={statusOf(col)} label={false} /> {t.boardCol[col]} <span className="count-n">{n}</span></h2>;
  const proposals = "/proposals" + (project ? "?project=" + encodeURIComponent(project) : "");

  return (
    <div className="board-wrap">
      <div className="board-tools">
        <label className="check"><input type="checkbox" checked={showDropped} onChange={(e) => setShowDropped(e.target.checked)} />{t.boardShowDropped}</label>
        <span className="sub">{narrow ? t.boardNarrowHint : t.boardHint}</span>
        <span className="sr-only" role="status">{say}</span>
      </div>
      {pending && <PendingForm p={pending} onCancel={() => setPending(null)} onSubmit={(extra) => { setPending(null); void move(pending.item, pending.to, extra); }} />}
      <div ref={boardRef} className={"board" + (narrow ? " narrow" : "") + (drag ? " dragging" : "")} role="group" aria-label={t.boardLabel}>
        {cols.map((col) => {
          const list = col === "done" ? done : byPhase(col);
          const v = verdict(col);
          return (
            <section key={col} className="board-col" data-phase={col} data-over={v ? (v === "ok" ? "ok" : "no") : undefined} aria-label={t.boardCol[col]}>
              {v && v !== "ok" && <p className="board-no" role="note">{v}</p>}
              {col === "proposed" ? (
                <>
                  {head(col, list.length)}
                  {list.length > 0 ? <p className="sub">{t.proposed(list.length)} · <Link to={proposals}>{t.toProposals}</Link></p> : <p className="sub">{t.boardEmpty}</p>}
                </>
              ) : col === "done" ? (
                <Disclosure summary={head(col, list.length)} persistKey="board.done">
                  <ul className="board-cards">{list.slice(0, DONE_SHOWN).map(card)}</ul>
                  {list.length > DONE_SHOWN && <p className="sub">{t.boardDoneMore(list.length, DONE_SHOWN)}</p>}
                </Disclosure>
              ) : (
                <>
                  {head(col, list.length)}
                  {list.length ? <ul className="board-cards">{list.map(card)}</ul> : <p className="sub">{t.boardEmpty}</p>}
                </>
              )}
            </section>
          );
        })}
      </div>
      {drag && moving && (
        <div className="board-card board-ghost" aria-hidden="true" style={{ left: drag.x - drag.dx, top: drag.y - drag.dy, width: drag.w }}>
          <div className="board-card-title">{moving.title}</div>
        </div>
      )}
    </div>
  );
}

function Card({ item: i, offset, draggable, showProject, running, linkState, dragging, lifted, onPointerDown, onKeyDown, onBlur }: {
  item: Item; offset: string; draggable: boolean; showProject: boolean; running: boolean; linkState?: unknown;
  dragging: boolean; lifted: boolean;
  onPointerDown: (e: React.PointerEvent<HTMLLIElement>) => void; onKeyDown: (e: React.KeyboardEvent<HTMLLIElement>) => void; onBlur: () => void;
}) {
  const t = useT(strings);
  const project = useNames("project");
  const executor = useNames("executor");
  const label = useLabel();
  const prio = i.priority === "urgent" || i.priority === "high" ? i.priority : null;
  const to = "/items/" + encodeURIComponent(i.id);
  const hint = useId();
  const chips = [showProject && i.project ? project(i.project) : "", i.kind !== "task" ? label("itemKind", i.kind) : "", ...(i.tags?.slice(0, 2).map((x) => "#" + x) ?? [])].filter(Boolean);
  const who = [i.assignee ? executor(i.assignee) : "", i.phase === "waiting" && i.waiting_on ? t.boardWaitingOn(i.waiting_on.ref) : ""].filter(Boolean).join(" · ");
  const when = [i.planned_for ? t.planAt(i.planned_for, i.planned_slot) : "", i.deadline ? t.due(deadlineText(i.deadline, offset)) : ""].filter(Boolean).join(" · ");
  // 版式固定（照 Multica 看板卡片）：顶行标记、标题至多 2 行、底行元信息，三行各占定高，同列卡片一样高；截断的全文在悬停提示里。
  return (
    <li className="board-card" data-item={i.id} data-draggable={draggable || undefined} data-dragging={dragging || undefined} data-lifted={lifted || undefined}
      {...(draggable ? { tabIndex: 0, "aria-describedby": hint, onPointerDown, onKeyDown, onBlur, onDragStart: (e: React.DragEvent) => e.preventDefault() } : {})}>
      {draggable && <span id={hint} className="sr-only">{t.boardCardHint}</span>}
      <div className="board-card-top sub">
        {prio && <span className="prio" data-prio={prio}>{prio === "urgent" ? <Icon.PrioUrgent /> : <Icon.PrioHigh />}<span className="sr-only">{t.prio[prio]}</span></span>}
        {chips.length > 0 && <span className="line-1" title={chips.join(" · ")}>{chips.join(" · ")}</span>}
      </div>
      <div className="board-card-title">
        <Link className="line-2" to={to} state={linkState} draggable={false} title={i.title}>{i.title}</Link>
      </div>
      <div className="board-card-meta sub">
        {running ? <StatusTag status="running" /> : <StatusIcon status={statusOf(i.phase)} />}
        {who && <span className="line-1 who" title={who}>{who}</span>}
        {when && <span className="line-1 when" title={when}>{when}</span>}
        {(i.phase === "needs_input" || i.phase === "review") && (
          <Link className="link" to={to} state={linkState}>{i.phase === "review" ? t.boardReview : t.boardAnswer}</Link>
        )}
      </div>
    </li>
  );
}

/** 松手后要补的：等谁（等待）、完成依据（委派事项完成）、确认放下。取消就什么都不做，卡片留在原处。 */
function PendingForm({ p, onSubmit, onCancel }: { p: Pending; onSubmit: (extra: Record<string, unknown>) => void; onCancel: () => void }) {
  const t = useT(strings);
  const [evidence, setEvidence] = useState("");
  const [wKind, setWKind] = useState("human");
  const [wRef, setWRef] = useState("");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (p.to === "waiting") onSubmit({ waiting_on: waitingOf(wKind, wRef) });
    else if (p.to === "done") onSubmit({ evidence: evidence.trim() });
    else onSubmit({});
  };
  return (
    <form className="panel board-pending" role="dialog" aria-label={t.boardPendingFor(p.item.title, t.boardCol[p.to])} onSubmit={submit}>
      <p>{t.boardPendingFor(p.item.title, t.boardCol[p.to])}</p>
      {p.to === "waiting" && <WaitingFields kind={wKind} value={wRef} onKind={setWKind} onValue={setWRef} />}
      {p.to === "done" && <label>{t.evidence} <input autoFocus value={evidence} onChange={(e) => setEvidence(e.target.value)} required /></label>}
      {p.to === "dropped" && <p className="sub">{t.boardDropNote}</p>}
      <div className="actions">
        <button type="submit" className="primary">{t.boardConfirm(t.boardCol[p.to])}</button>
        <button type="button" onClick={onCancel}>{t.cancel}</button>
      </div>
    </form>
  );
}

/** 等谁：等待对象随类别换控件——时间用日期时间（发 RFC 3339），执行者用名单，其余写一句话。详情的主操作区与看板共用。 */
export function WaitingFields({ kind, value, onKind, onValue }: { kind: string; value: string; onKind: (k: string) => void; onValue: (v: string) => void }) {
  const t = useT(strings);
  return (
    <>
      <label>{t.waitKind} <Pick k="waiting" value={kind} onChange={(k) => { onKind(k); onValue(""); }} ids={WAITING} /></label>
      {kind === "time" ? (
        <label>{t.waitUntil} <input type="datetime-local" value={value} onChange={(e) => onValue(e.target.value)} required /></label>
      ) : kind === "executor" ? (
        <label>{t.waitRef} <EntityPick kind="executor" value={value} onChange={onValue} empty={t.choose} /></label>
      ) : (
        <label>{t.waitRef} <input value={value} onChange={(e) => onValue(e.target.value)} required /></label>
      )}
    </>
  );
}

export const waitingOf = (kind: string, raw: string) => ({ kind, ref: kind === "time" && raw ? new Date(raw).toISOString() : raw.trim() });
