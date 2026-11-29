import { useEffect, useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { errorText, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { useNarrow } from "../../app/Shell";
import { Pick, Val, useLabel } from "../../app/values";
import { EntityPick, useNames } from "../../app/names";
import { WAITING } from "../../app/ids";
import { inFlight, useRunning } from "../../app/running";
import { Disclosure, Icon, Menu, StatusIcon, StatusTag, statusOf, toast, toastError, undoToast } from "../../app/ui";
import type { Item } from "./ItemsPage";
import { deadlineText, useHostClock } from "./schedule";
import { strings } from "./strings";

// 看板（界面设计 §9.4、决定 115）：列就是阶段，只改前端。拖放（原生 HTML5）与每张卡上的「移到…」走同一个阶段转移接口
// （POST /items/{id}/transition，带 If-Match）；进入条件（等待要等谁、委派完成要依据、进等你决定要先有问题）由内核判定，
// 待验收由执行者交回、在详情里验收通过或退回（退回要写意见），看板上不拖入拖出。
// 这里只在松手时补齐要填的并如实显示服务端的原因。撤销是反向转移回原阶段（本人自己的改动 item.revert 撤不了）。
// 列内顺序不持久化，按传进来的顺序显示。

/** 看板与列表的切换记在地址参数 layout=board；没有就是列表。 */
export function useLayout(): ["list" | "board", (l: "list" | "board") => void] {
  const [params, setParams] = useSearchParams();
  const layout = params.get("layout") === "board" ? "board" : "list";
  const set = (l: "list" | "board") => {
    const p = new URLSearchParams(params);
    if (l === "board") p.set("layout", "board");
    else p.delete("layout");
    p.delete("page");
    setParams(p, { replace: true });
  };
  return [layout, set];
}

export function LayoutSwitch() {
  const t = useT(strings);
  const [layout, set] = useLayout();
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
/** 能用「移到…」或拖放去的列；等你决定要先有问题卡，建议要在建议页接受或忽略。 */
const TARGETS: Col[] = ["open", "waiting", "done", "dropped"];
const fixed = (phase: string) => phase === "needs_input" || phase === "review" || phase === "proposed";

type Pending = { item: Item; to: "waiting" | "done" | "dropped" };

export function Board({ items, where, onChange, showProject = true, linkState }: {
  items: Item[];
  /** 写进处理经过的「在哪里做的」 */
  where: string;
  /** 一件事有了新值（先在本地移动，写完换成服务端的值） */
  onChange: (it: Item) => void;
  showProject?: boolean;
  linkState?: unknown;
}) {
  const t = useT(strings);
  const { api } = useSession();
  const label = useLabel();
  const narrow = useNarrow();
  const [showDropped, setShowDropped] = useState(false);
  const [over, setOver] = useState<Col | null>(null);
  const [pending, setPending] = useState<Pending | null>(null);
  // 已完成按完成时刻取最近的：列表接口只在 phase=done 时给 done_at。读不到就按传进来的顺序。
  const [doneAt, setDoneAt] = useState<Record<string, string>>({});
  useEffect(() => void api.get<{ done_at?: Record<string, string> }>("/items?phase=done").then((r) => setDoneAt(r.done_at ?? {}), () => setDoneAt({})), [api]);
  const { utc_offset: offset } = useHostClock(api);
  const { active } = useRunning();
  const running = new Set((active ?? []).filter((a) => inFlight(a.state) && a.item?.id).map((a) => a.item!.id));

  const byPhase = (ph: Col) => items.filter((i) => i.phase === ph);
  const done = byPhase("done").sort((a, b) => (doneAt[b.id] ?? "").localeCompare(doneAt[a.id] ?? ""));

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

  /** 拖到某列或从「移到…」选了某列：先按列规则拦下不能去的，要补信息的先问，其余直接转。 */
  const request = (it: Item, to: Col) => {
    if (it.phase === to) return;
    if (it.phase === "needs_input") return void toast(t.boardFromAsk);
    if (it.phase === "review") return void toast(t.boardFromReview);
    if (it.phase === "proposed") return void toast(t.boardFromProposed);
    if (to === "needs_input") return void toast(t.boardToAsk);
    if (to === "review") return void toast(t.boardToReview);
    if (to === "proposed") return void toast(t.boardToProposed);
    if (to === "waiting" || to === "dropped" || (to === "done" && it.kind === "delegation")) return setPending({ item: it, to });
    void move(it, to);
  };

  const onDrop = (to: Col) => (e: React.DragEvent) => {
    e.preventDefault();
    setOver(null);
    const it = items.find((i) => i.id === e.dataTransfer.getData("text/plain"));
    if (it) request(it, to);
  };
  const drop = (col: Col) => (narrow ? {} : {
    onDragOver: (e: React.DragEvent) => { e.preventDefault(); e.dataTransfer.dropEffect = "move"; setOver(col); },
    onDragLeave: () => setOver((o) => (o === col ? null : o)),
    onDrop: onDrop(col),
  });

  const card = (i: Item) => (
    <Card key={i.id} item={i} offset={offset} draggable={!narrow && !fixed(i.phase)} showProject={showProject} running={running.has(i.id)} linkState={linkState}
      targets={TARGETS.filter((c) => c !== i.phase)} onMove={(to) => request(i, to)} />
  );
  const head = (col: Col, n: number) => <h2><StatusIcon status={statusOf(col)} label={false} /> {t.boardCol[col]} <span className="count-n">{n}</span></h2>;
  const cols = COLUMNS.filter((c) => c !== "dropped" || showDropped);

  return (
    <div className="board-wrap">
      <div className="board-tools">
        <label className="check"><input type="checkbox" checked={showDropped} onChange={(e) => setShowDropped(e.target.checked)} />{t.boardShowDropped}</label>
        <span className="sub">{narrow ? t.boardNarrowHint : t.boardHint}</span>
      </div>
      {pending && <PendingForm p={pending} onCancel={() => setPending(null)} onSubmit={(extra) => { setPending(null); void move(pending.item, pending.to, extra); }} />}
      <div className={"board" + (narrow ? " narrow" : "")} role="group" aria-label={t.boardLabel}>
        {cols.map((col) => {
          const list = col === "done" ? done : byPhase(col);
          return (
            <section key={col} className="board-col" data-phase={col} data-over={over === col || undefined} aria-label={t.boardCol[col]} {...drop(col)}>
              {col === "proposed" ? (
                <>
                  {head(col, list.length)}
                  {list.length > 0 ? <p className="sub">{t.proposed(list.length)} · <Link to="/proposals">{t.toProposals}</Link></p> : <p className="sub">{t.boardEmpty}</p>}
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
    </div>
  );
}

function Card({ item: i, offset, draggable, showProject, running, targets, onMove, linkState }: {
  item: Item; offset: string; draggable: boolean; showProject: boolean; running: boolean; targets: Col[]; onMove: (to: Col) => void; linkState?: unknown;
}) {
  const t = useT(strings);
  const project = useNames("project");
  const executor = useNames("executor");
  const prio = i.priority === "urgent" || i.priority === "high" ? i.priority : null;
  const to = "/items/" + encodeURIComponent(i.id);
  return (
    <li className="board-card" data-item={i.id} draggable={draggable || undefined}
      onDragStart={draggable ? (e) => { e.dataTransfer.setData("text/plain", i.id); e.dataTransfer.effectAllowed = "move"; } : undefined}>
      <div className="board-card-title">
        {prio && <span className="prio" data-prio={prio}>{prio === "urgent" ? <Icon.PrioUrgent /> : <Icon.PrioHigh />}<span className="sr-only">{t.prio[prio]}</span></span>}
        <Link to={to} state={linkState}>{i.title}</Link>
      </div>
      <div className="sub reasons">
        {running && <StatusTag status="running" />}
        {showProject && i.project && <span>{project(i.project)}</span>}
        {i.kind !== "task" && <span><Val k="itemKind" id={i.kind} /></span>}
        {i.tags?.slice(0, 2).map((x) => <span key={x}>#{x}</span>)}
        {i.planned_for && <span className="slot">{t.planAt(i.planned_for, i.planned_slot)}</span>}
        {i.deadline && <span>{t.due(deadlineText(i.deadline, offset))}</span>}
        {i.assignee && <span>{executor(i.assignee)}</span>}
        {i.phase === "waiting" && i.waiting_on && <span>{t.boardWaitingOn(i.waiting_on.ref)}</span>}
      </div>
      {i.phase === "needs_input" || i.phase === "review" ? (
        <Link className="link" to={to} state={linkState}>{i.phase === "review" ? t.boardReview : t.boardAnswer}</Link>
      ) : i.phase !== "proposed" && (
        <Menu trigger={t.boardMoveTo} label={t.boardMoveFor(i.title)} items={targets.map((c) => ({ label: t.boardCol[c], onSelect: () => onMove(c) }))} />
      )}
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
