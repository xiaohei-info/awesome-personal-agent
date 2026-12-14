import { useCallback, useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { ConfirmDialog, EmptyState, ErrorBoundary, FilterTags, LongText, MarkdownInline, PeekPanel, SelectionBar, Skeleton, usePeek } from "../../app/ui";
import { Link, useLocation, useSearchParams } from "react-router-dom";
import { PageReminder, ProposalsMin } from "../settings-notify/Reminder";
import { ApiError, type ApiClient } from "../../app/api";
import { useSession } from "../../app/session";
import { useNarrow } from "../../app/Shell";
import { COUNTS_EVENT, PageHead } from "../../app/page";
import { RejectionNote, type Rejection } from "../decisions/RejectionNote";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { strings } from "./strings";
import { EntityPick, ItemPick, useItemTitle, useNamed, useNames } from "../../app/names";
import { Val } from "../../app/values";
import { ItemDetail } from "../items/ItemsPage";
import { acceptPlan, fallback, groupBy, objectName, type Group, type Origin } from "./groups";
import { deadlineText, deadlineValue, hostParts, useHostClock } from "../items/schedule";
import { SlotFields, slotForm, slotValue } from "../items/ScheduleBlock";

// 形状对应 GET /v1/items 返回的 domain.Item（只取本页用到的字段）。是否可接受/丢弃、授权与只认第一次处理都在服务端。
export interface Proposal {
  id: string;
  version?: number;
  tags?: string[];
  kind?: string;
  created_at?: string;
  title: string;
  summary?: string;
  priority?: string;
  project?: string;
  origin?: { source: string; actor?: string };
  // 来源与起草给出的时间（主文档 §6.3、§9.2）：接受前就在这里，可按 ext 的溯源标记显示来历、可就地改。
  deadline?: string | null;
  planned_for?: string;
  planned_slot?: string;
  // ext 是事项的扩展字段：来源给出的原值（source_*）与模型抽出的原值（model_*）在这里，用来标"来自来源/模型推断"。
  ext?: Record<string, string>;
  // 兴趣候选（§9.3，W30）：发现批引用的来源事件 id 在 spec.evidence，不进 proposal.sources。
  spec?: { evidence?: string[] };
  // 入站流水线写入的建议信息（主文档 §6.3）；agent 直接提出的建议没有 recommend。
  proposal?: { recommend?: "accept" | "attach" | "dismiss"; attach_to?: string; reason?: string; low_confidence: boolean; sources?: string[];
    merges?: Merge[]; absorbed?: Absorbed[]; integrated?: Integrated; similar?: { item: string; score: number }[]; split_from?: string; not_same?: string[]; sweep?: Sweep; urgent?: boolean };
}
/** 一次合并的留痕（§9.3 建议合并）：并入的来源事件、当时的内容、判断方与理由；item 是被折叠的那条建议（批量归类才有）。 */
interface Merge { event: string; source: string; title: string; summary?: string; by: string; score?: number; judgment?: string; why?: string; batch?: string; item?: string; at: string }
/** 归类折叠进这一条的建议本身（§9.3 proposal.absorbed）：撤销时服务端删掉，重新加载后随之消失。 */
interface Absorbed { item: string; title: string; summary?: string; events?: string[]; source?: string; ref?: string; created_at?: string; action: string; at: string }
/** 批内整合（§9.3 proposal.integrated）：只在整合的载体上；title、summary 是整合前它自己的原文，撤销时恢复。 */
interface Integrated { title: string; summary?: string; members: string[]; at: string }
/** 批量归类的记录：结论、去处、理由、判断方。 */
interface Sweep { state: string; action?: string; target?: string; why?: string; by?: string; at?: string; group?: string; topic?: string }
interface SourceRead { event: { id: string; source_id: string; subject: string; summary?: string; occurred_at: string; link?: string; disposition?: string; merge_key?: string } }

type Action = "accept" | "dismiss" | "attach" | "split" | "unmerge" | "project";
/** 处理完的一行回执：说清结果，并给去处（界面设计 §5.2、§7 路径一）。 */
interface Receipt { id: string; title: string; text: string; to?: string }
/** POST /proposals/batch 的一条结果；skip 是事先或执行中判定不处理的原因码，merge 的 into 是合进的那一条，undo_until 是接受的撤销截止。 */
interface BatchResult { id: string; do: string; ok: boolean; code?: string; why?: string; skip?: string; into?: string; batch?: string; undo_until?: string }
/** GET /items?phase=dropped 的 dismissals：这次忽略属于哪一批（逐条的没有）、理由、时刻。 */
interface Dismissal { batch?: string; reason?: string; at: string }



/** 时间的两种来源：来源给出的原值、模型抽出的原值；当前值等于哪一个就标哪一个，都不同说明已经改过（不标）。 */
const sameMoment = (a: string, b: string) => {
  const x = Date.parse(a), y = Date.parse(b);
  return !Number.isNaN(x) && !Number.isNaN(y) ? x === y : a === b;
};

const timeForm = (it: Proposal, offset: string) => {
  const due = it.deadline ? hostParts(it.deadline, offset) : null;
  const timedDue = !!due && due.time !== "23:59:59";
  const slot = slotForm(it.planned_slot);
  return { dueDate: due?.date ?? "", dueTimed: timedDue, dueTime: timedDue ? due!.time.slice(0, 5) : "18:00",
    date: it.planned_for ?? "", timed: slot.timed, start: slot.start, end: slot.end };
};

/** 建议卡片上的时间（主文档 §6.3、§9.2）：显示来源或起草带来的截止、计划日期与时段，标明来自来源还是模型推断，
 *  接受前可就地改（PATCH /items/{id} 带 If-Match，与事项详情同一口径）。 */
function ProposalTime({ item, onSaved }: { item: Proposal; onSaved: () => Promise<void> }) {
  const t = useT(strings);
  const { api } = useSession();
  const { utc_offset: offset } = useHostClock(api);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState(() => timeForm(item, offset));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  const [ok, setOk] = useState(false);
  useEffect(() => {
    if (!open) setF(timeForm(item, offset)); // 没在改时跟着服务端的最新值走
  }, [item, offset, open]);

  const ext = item.ext ?? {};
  const origin = (cur: string | null | undefined, src?: string, model?: string) => {
    if (!cur) return "";
    if (src && sameMoment(cur, src)) return t.timeFrom.source;
    if (model && sameMoment(cur, model)) return t.timeFrom.model;
    return "";
  };
  const rows = [
    item.deadline && [t.due, deadlineText(item.deadline, offset), origin(item.deadline, ext.source_deadline, ext.model_deadline)],
    item.planned_for && [t.plannedDay, item.planned_for, origin(item.planned_for, ext.source_planned_for, ext.model_planned_for)],
    item.planned_slot && [t.slotRange, item.planned_slot, origin(item.planned_slot, ext.source_planned_slot, ext.model_planned_slot)],
  ].filter(Boolean) as [string, string, string][];
  if (rows.length === 0 && !open && !ok) return null;

  const v = slotValue(f.date, f);
  const save = async () => {
    setBusy(true);
    setErr(null);
    try {
      const body: Record<string, unknown> = {
        deadline: f.dueDate ? deadlineValue(f.dueDate, f.dueTimed ? f.dueTime : null, offset) : null,
        planned_for: f.date || null,
        reason: t.timeReason,
      };
      if (f.date) body.planned_slot = v.slot; // 清日期时内核一起清时段，不必再发
      await api.patch("/items/" + encodeURIComponent(item.id), body, item.version ? { "If-Match": String(item.version) } : undefined);
      setOpen(false);
      setOk(true);
      await onSaved();
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="actions">
      {rows.length > 0 && (
        <p className="meta">
          {rows.map(([label, value, from], i) => (
            <span key={label}>{i > 0 && " · "}{label} {value}{from && <span className="sub"> · {from}</span>}</span>
          ))}
        </p>
      )}
      {!open && <button type="button" disabled={busy} onClick={() => { setOpen(true); setOk(false); }}>{t.editTime}</button>}
      {ok && !open && <span role="status">{t.timeSaved}</span>}
      {open && (
        <form className="panel" onSubmit={(e) => { e.preventDefault(); if (!v.bad) void save(); }}>
          <fieldset>
            <legend>{t.due}</legend>
            <label>{t.due} <input type="date" value={f.dueDate} onChange={(e) => setF({ ...f, dueDate: e.target.value })} /></label>
            {f.dueDate && <label><input type="checkbox" checked={f.dueTimed} onChange={(e) => setF({ ...f, dueTimed: e.target.checked })} /> {t.dueTimed}</label>}
            {f.dueDate && f.dueTimed && <label>{t.dueTime} <input type="time" step={60} value={f.dueTime} onChange={(e) => setF({ ...f, dueTime: e.target.value })} /></label>}
          </fieldset>
          <label>{t.plannedDay} <input type="date" value={f.date} onChange={(e) => setF({ ...f, date: e.target.value })} /></label>
          <SlotFields date={f.date} timed={f.timed} start={f.start} end={f.end} bad={v.bad} onChange={(p) => setF({ ...f, ...p })} />
          {err != null && <ErrorNote error={err} />}
          <div className="actions">
            <button type="submit" disabled={busy || v.bad}>{t.saveTime}</button>
            <button type="button" disabled={busy} onClick={() => setOpen(false)}>{t.cancel}</button>
          </div>
        </form>
      )}
    </div>
  );
}

/** 单条接受前的排期确认：回显建议已有的截止、计划日期与时段，可改可不填；有改动时先 PATCH（带 If-Match，与就地改时间同一口径）再接受，PATCH 失败留在框里不接受。 */
function AcceptDialog({ item, project, onCancel, onAccept }: { item: Proposal; project: string; onCancel: () => void; onAccept: () => Promise<void> }) {
  const t = useT(strings);
  const { api } = useSession();
  const { utc_offset: offset } = useHostClock(api);
  const [f, setF] = useState(() => timeForm(item, offset));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  const v = slotValue(f.date, f);
  const submit = async () => {
    if (busy || v.bad) return;
    setBusy(true);
    setErr(null);
    const was = timeForm(item, offset);
    const body: Record<string, unknown> = {};
    const deadline = f.dueDate ? deadlineValue(f.dueDate, f.dueTimed ? f.dueTime : null, offset) : null;
    if (f.dueDate !== was.dueDate || f.dueTimed !== was.dueTimed || (f.dueTimed && f.dueTime !== was.dueTime)) body.deadline = deadline;
    if (f.date !== was.date) body.planned_for = f.date || null;
    if (f.date && (f.date !== was.date || v.slot !== (item.planned_slot ?? null))) body.planned_slot = v.slot; // 清日期时内核一起清时段
    try {
      if (Object.keys(body).length) await api.patch("/items/" + encodeURIComponent(item.id), { ...body, reason: t.timeReason }, item.version ? { "If-Match": String(item.version) } : undefined);
    } catch (e) {
      setErr(e);
      setBusy(false);
      return;
    }
    await onAccept();
  };
  return (
    <ConfirmDialog role="dialog" title={t.acceptDialogTitle(item.title)} action={t.confirmAcceptOne} onCancel={() => !busy && onCancel()} onConfirm={() => void submit()}>
      <form onSubmit={(e) => { e.preventDefault(); void submit(); }}>
        <p className="sub">{t.acceptDialogWhy}</p>
        <p className="meta">{t.targetProjectField} {project}</p>
        <fieldset disabled={busy}>
          <legend>{t.due}</legend>
          <label>{t.due} <input type="date" value={f.dueDate} onChange={(e) => setF({ ...f, dueDate: e.target.value })} /></label>
          {f.dueDate && <label><input type="checkbox" checked={f.dueTimed} onChange={(e) => setF({ ...f, dueTimed: e.target.checked })} /> {t.dueTimed}</label>}
          {f.dueDate && f.dueTimed && <label>{t.dueTime} <input type="time" step={60} value={f.dueTime} onChange={(e) => setF({ ...f, dueTime: e.target.value })} /></label>}
        </fieldset>
        <label>{t.plannedDay} <input type="date" disabled={busy} value={f.date} onChange={(e) => setF({ ...f, date: e.target.value })} /></label>
        <SlotFields date={f.date} timed={f.timed} start={f.start} end={f.end} bad={v.bad} onChange={(p) => setF({ ...f, ...p })} />
        {err != null && <ErrorNote error={err} />}
      </form>
    </ConfirmDialog>
  );
}

function Card({ item, failure, rejection, candidates, onAct, onSaved, checked, onCheck, onPeek }: { item: Proposal; failure?: unknown; rejection?: Rejection; candidates: () => Promise<Proposal[]>; onAct: (id: string, action: Action, body: object) => Promise<void>; onSaved: () => Promise<void>; checked?: boolean; onCheck?: (on: boolean) => void; onPeek?: () => void }) {
  const t = useT(strings);
  const narrow = useNarrow();
  const [mode, setMode] = useState<"dismiss" | "attach" | "project" | null>(null);
  const [accepting, setAccepting] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [reason, setReason] = useState("");
  const [targets, setTargets] = useState<Proposal[] | null>(null);
  const [target, setTarget] = useState("");
  const [busy, setBusy] = useState(false);
  const menuId = useId();
  const moreWrapRef = useRef<HTMLSpanElement>(null);
  const moreBtnRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const focusEdgeRef = useRef<"first" | "last">("first");

  // 窄屏把次要动作收进「更多」弹出菜单（与事项行同一个 .row-more 模式与键盘操作）。
  useEffect(() => {
    if (!narrow) setMenuOpen(false);
  }, [narrow]);
  useEffect(() => {
    if (!menuOpen) return;
    const btns = [...(menuRef.current?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)') ?? [])];
    (focusEdgeRef.current === "last" ? btns[btns.length - 1] : btns[0])?.focus();
    const onDown = (e: MouseEvent) => {
      if (!moreWrapRef.current?.contains(e.target as Node)) setMenuOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [menuOpen]);
  const openMenu = (edge: "first" | "last") => {
    focusEdgeRef.current = edge;
    setMenuOpen(true);
  };
  const onTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      openMenu("first");
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      openMenu("last");
    } else if (e.key === "Escape" && menuOpen) {
      e.preventDefault();
      setMenuOpen(false);
    }
  };
  const onMenuKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const btns = [...(menuRef.current?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)') ?? [])];
    const idx = btns.indexOf(document.activeElement as HTMLButtonElement);
    if (e.key === "Escape") {
      e.preventDefault();
      setMenuOpen(false);
      moreBtnRef.current?.focus();
    } else if (e.key === "ArrowDown") {
      e.preventDefault();
      if (btns.length) btns[(idx + 1) % btns.length]?.focus();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      if (btns.length) btns[(idx - 1 + btns.length) % btns.length]?.focus();
    } else if (e.key === "Home") {
      e.preventDefault();
      btns[0]?.focus();
    } else if (e.key === "End") {
      e.preventDefault();
      btns[btns.length - 1]?.focus();
    } else if (e.key === "Tab") {
      setMenuOpen(false);
    }
  };

  const actOn = async (id: string, action: Action, body: object) => {
    setBusy(true);
    try {
      await onAct(id, action, body);
    } finally {
      setBusy(false);
    }
  };
  const act = (action: Action, body: object) => actOn(item.id, action, body);
  const openAttach = async () => {
    setMode("attach");
    const list = await candidates();
    setTargets(list);
    const rec = item.proposal?.attach_to;
    if (rec && list.some((t) => t.id === rec)) setTarget(rec);
  };
  const project = useNames("project");
  const projects = useNamed("project");
  const credential = useNames("credential");
  const sourceName = useNames("source");
  const here = useLocation();
  const p = item.proposal;
  const from = item.origin && t.from(item.origin.actor ? credential(item.origin.actor) : sourceName(item.origin.source));
  const targetProjectName = item.project ? project(item.project) : t.noProject;
  const pri = item.priority && item.priority !== "normal" ? item.priority : "";
  // 推荐行瘦身：推荐接受且不是把握低的不再占一行；补到已有事项、忽略与把握低各留一句提示。
  const hint = p && (p.recommend !== "accept" || p.low_confidence);
  const projectPick = projects.length > 0 && (
    <label className="sub">
      {t.targetProjectField}{" "}
      <EntityPick
        kind="project"
        label={t.changeProject(item.title)}
        value={item.project ?? ""}
        empty={item.project ? undefined : t.noProject}
        disabled={busy}
        autoFocus={narrow}
        onChange={(pid) => pid && pid !== item.project && void act("project", { project: pid })}
      />
    </label>
  );

  return (
    <article aria-label={item.title} data-item={item.id}>
      {onCheck && (
        <label className="sub">
          <input type="checkbox" checked={!!checked} onChange={(e) => onCheck(e.target.checked)} aria-label={t.select(item.title)} /> {t.selectLabel}
        </label>
      )}
      {/* 标题进这件事的详情（与事项页同一详情）；宽屏 Shift+点击在右侧速览，与事项列表同一手势。 */}
      <h3><Link to={"/items/" + encodeURIComponent(item.id)} state={{ back: here.pathname + here.search }}
        onClick={(e) => { if (e.shiftKey && onPeek) { e.preventDefault(); onPeek(); } }}>{item.title}</Link></h3>
      <div className="meta">
        <span>{targetProjectName}</span>
        {from && <span> · {from}</span>}
        {item.created_at && <span className="sub"> · {when(item.created_at)}</span>}
        <Val k="priority" id={pri} />
      </div>
      {item.summary && <LongText source={p?.integrated ? t.integratedLead(item.summary) : item.summary} lines={3} />}
      <ProposalTime item={item} onSaved={onSaved} />
      {hint && (
        <p className="meta">
          {p.recommend && p.recommend !== "accept" && (
            <span>
              {t.recommend(t.do[p.recommend] ?? p.recommend)}
              {p.reason ? <> — <MarkdownInline source={p.reason} /></> : ""}
            </span>
          )}
          {p.recommend && p.recommend !== "accept" && p.low_confidence && " · "}
          {p.low_confidence && <><strong title={t.lowConfidenceWhy}>{t.lowConfidence}</strong> <span className="sub">{t.lowConfidenceWhy}</span></>}
        </p>
      )}
      {p && <Similar p={p} />}
      {p && <MergedSources item={item} onSplit={(event) => act("split", { event })} onUnmerge={(member) => actOn(member, "unmerge", {})} />}
      {item.kind === "interest" && !!item.spec?.evidence?.length && <Evidence ids={item.spec.evidence} />}
      <RejectionNote rejection={rejection} what="handle" />
      {accepting && <AcceptDialog item={item} project={targetProjectName} onCancel={() => setAccepting(false)} onAccept={async () => { setAccepting(false); await act("accept", {}); }} />}
      <div className="actions card-actions">
        <button disabled={busy} onClick={() => setAccepting(true)}>{t.do.accept}</button>
        <button disabled={busy} onClick={() => setMode(mode === "dismiss" ? null : "dismiss")}>{t.do.dismiss}</button>
        {narrow ? (
          <span className="row-more" ref={moreWrapRef}>
            <button
              ref={moreBtnRef}
              type="button"
              aria-haspopup="menu"
              aria-expanded={menuOpen}
              aria-controls={menuOpen ? menuId : undefined}
              onClick={() => (menuOpen ? setMenuOpen(false) : openMenu("first"))}
              onKeyDown={onTriggerKeyDown}
            >
              {t.more}
            </button>
            {menuOpen && (
              <div id={menuId} ref={menuRef} className="row-more-menu" role="menu" aria-label={t.moreFor(item.title)} onKeyDown={onMenuKeyDown}>
                <button type="button" role="menuitem" disabled={busy} onClick={() => { setMenuOpen(false); void openAttach(); }}>{t.do.attach}</button>
                {projects.length > 0 && <button type="button" role="menuitem" disabled={busy} onClick={() => { setMenuOpen(false); setMode("project"); }}>{t.targetProjectField}</button>}
              </div>
            )}
          </span>
        ) : (
          <>
            <button disabled={busy} onClick={openAttach}>{t.do.attach}</button>
            {projectPick}
          </>
        )}
      </div>
      {mode === "project" && <div className="actions">{projectPick}</div>}
      {mode === "dismiss" && (
        <div>
          <label>
            {t.dismissReason}
            <input value={reason} placeholder={t.reasonPlaceholder} onChange={(e) => setReason(e.target.value)} />
          </label>
          <button disabled={busy} onClick={() => act("dismiss", reason.trim() ? { reason: reason.trim() } : {})}>{t.confirmDismiss}</button>
        </div>
      )}
      {mode === "attach" && (
        <div className="actions">
          <div className="item-field">
            <span>{t.attachTo}</span>
            <ItemPick
              label={t.attachTo}
              items={targets ?? []}
              loading={targets === null}
              disabled={busy || targets === null}
              value={target}
              onChange={setTarget}
              placeholder={t.chooseItem}
            />
          </div>
          <button disabled={busy || !target} onClick={() => act("attach", { to: target })}>{t.confirmAttach}</button>
        </div>
      )}
      {failure != null && <ErrorNote error={failure} reveal />}
    </article>
  );
}

/** 只提示、没自动合并的相似建议，以及拆分出来的出处：点名字去看那一条，由本人决定忽略哪条。 */
function Similar({ p }: { p: NonNullable<Proposal["proposal"]> }) {
  const t = useT(strings);
  return (
    <>
      {p.split_from && <p className="sub"><ItemName id={p.split_from} say={t.splitFrom} /></p>}
      {p.sweep?.action === "undone" && p.sweep.target && <p className="sub"><ItemName id={p.sweep.target} say={t.undoneFrom} /></p>}
      {p.similar?.map((x) => (
        <p key={x.item} className="sub">
          <Link to={"/items/" + encodeURIComponent(x.item)}><ItemName id={x.item} say={t.similar} /></Link> · {t.similarWhy(x.score)}
        </p>
      ))}
    </>
  );
}

function ItemName({ id, say }: { id: string; say: (title: string) => string }) {
  const title = useItemTitle(id);
  return <>{say(title || "…")}</>;
}

/** 合并进来的源建议：逐条列原始标题、来源、建立时间、原文链接与撤销合并；整合过的另有载体整合前的那一行。 */
function AbsorbedList({ list, integrated, onUnmerge }: { list: Absorbed[]; integrated?: Integrated; onUnmerge: (member: string) => Promise<void> }) {
  const t = useT(strings);
  const sourceName = useNames("source");
  const [busy, setBusy] = useState(false);
  const whole = (a: Absorbed) => !!integrated?.members.includes(a.item);
  return (
    <ul className="rows merged-list">
      {list.map((a) => (
        <li key={a.item} className="act-row" aria-label={a.title} title={a.ref || a.item}>
          <div>
            <span>
              <Link to={"/items/" + encodeURIComponent(a.item)}>{a.title}</Link>
              {a.ref && /^https?:\/\//.test(a.ref) && <> · <a href={a.ref} target="_blank" rel="noreferrer" title={a.ref}>{t.link}</a></>}
            </span>
            <span className="sub">{[a.source ? sourceName(a.source) : "", a.created_at ? t.createdAt(when(a.created_at)) : "", t.sweepAction[a.action] ?? a.action].filter(Boolean).join(" · ")}</span>
            {a.events?.length ? <span className="sub"><Link to={"/sources/events/" + encodeURIComponent(a.events[0])}>{t.seeMessage(a.events.length)}</Link></span> : null}
          </div>
          <button type="button" title={whole(a) ? t.unmergeIntegratedWhy : t.unmergeWhy} disabled={busy} onClick={async () => { setBusy(true); try { await onUnmerge(a.item); } finally { setBusy(false); } }}>{t.unmerge}</button>
        </li>
      ))}
      {integrated && (
        <li className="merged-lead" aria-label={t.integratedLeadLine(integrated.title)}>
          <span>{integrated.title}</span>
          <span className="sub">{[t.integratedLeadTag, when(integrated.at)].filter(Boolean).join(" · ")}</span>
        </li>
      )}
    </ul>
  );
}

/** 来源事件的读视图（GET /source-events/{id}）里本页用到的字段。 */
type Ev = SourceRead["event"];
/** 被折叠进来的那条建议此前自己怎么合成的：它的标题、来源与合并留痕。 */
interface Folded { title: string; sources: string[]; merges: Merge[] }

const when = (s?: string) => (s ? new Date(s).toLocaleString() : "");
// 页面只摆前若干个字，悬停看全文：理由常是一整段。
const clip = (s: string, n = 60) => ([...s].length > n ? [...s].slice(0, n).join("") + "…" : s);

/** 合并进来的那几条：卡上只有一个「合并自 N 条」展开区，点开原地列出来。
 *  有 absorbed（归类折叠进来的建议）时列那些建议，可逐条撤销合并；只有多条来源消息时按到达先后列出，可拆出来。 */
function MergedSources({ item, onSplit, onUnmerge }: { item: Proposal; onSplit: (event: string) => Promise<void>; onUnmerge: (member: string) => Promise<void> }) {
  const t = useT(strings);
  const { api } = useSession();
  const sourceName = useNames("source");
  const [rows, setRows] = useState<Ev[] | null>(null);
  const [folded, setFolded] = useState<Record<string, Folded>>({});
  const [busy, setBusy] = useState(false);
  const p = item.proposal!;
  const absorbed = p.absorbed ?? [];
  const n = absorbed.length ? absorbed.length + 1 : (p.sources?.length ?? 0);
  const merges = new Map((p.merges ?? []).map((m) => [m.event, m]));
  const load = () => {
    if (rows) return;
    Promise.all(p.sources!.map((id) => api.get<SourceRead>("/source-events/" + encodeURIComponent(id)).then((r) => r.event, () => ({ id, source_id: "", subject: "", occurred_at: "" }))))
      .then(setRows);
    const ids = [...new Set((p.merges ?? []).map((m) => m.item).filter((x): x is string => !!x))];
    Promise.all(ids.map((id) => api.get<{ item?: Proposal }>("/items/" + encodeURIComponent(id)).then((r) => r.item, () => undefined)))
      .then((xs) => setFolded(Object.fromEntries(xs.filter((x): x is Proposal => !!x).map((x) => [x.id, { title: x.title, sources: x.proposal?.sources ?? [], merges: x.proposal?.merges ?? [] }]))));
  };
  const run = (f: () => Promise<void>) => async () => { setBusy(true); try { await f(); } finally { setBusy(false); } };
  // 一条消息是怎么进到 to（「这条」或被折叠的那条）里的。
  const how = (ev: Ev, m: Merge | undefined, first: boolean, to: string) => {
    if (m?.item) return t.foldedInto(to);
    if (!m) return first ? t.first(to) : ev.disposition === "attached" ? t.followUp(to) : t.joined(to);
    if (m.by !== "merge_key") return t.mergedBy[m.by] ?? t.mergedBy.default;
    const k = ev.merge_key ?? "";
    return k.startsWith("link:") ? t.byLink(k.slice(5).replace(/^https?:\/\//, ""), to) : k.startsWith("title:") ? t.byTitle(to) : t.byKey(to);
  };
  const score = (m?: Merge) => (!m ? "" : m.by === "merge_key" ? t.keySame : m.score ? t.score(m.score) : "");
  const line = (ev: Ev, m: Merge | undefined, first: boolean, to: string, split?: boolean) => (
    <li key={ev.id} className="act-row" aria-label={sourceName(m?.source || ev.source_id) || ev.id} title={ev.id}>
      <div>
        <span>{sourceName(m?.source || ev.source_id)} · {when(ev.occurred_at)}</span>
        <span className="sub">{m?.title || ev.subject}{(m?.summary || ev.summary) ? <> — <MarkdownInline source={(m?.summary || ev.summary)!} /></> : ""}</span>
        <span className="sub">
          {[how(ev, m, first, to), score(m), m && !m.item ? t.mergedAt(when(m.at)) : ""].filter(Boolean).join(" · ")}
          {m?.judgment && <> · <Link to={"/judgment?id=" + encodeURIComponent(m.judgment)}>{t.seeJudgment}</Link></>}
          {" · "}<Link to={"/sources/events/" + encodeURIComponent(ev.id)}>{t.original}</Link>
          {ev.link && <> · <a href={ev.link} target="_blank" rel="noreferrer" title={ev.link}>{t.link}</a></>}
        </span>
        {m?.why && !m.item && <span className="sub" title={m.why}>{t.reasonIs(clip(m.why))}</span>}
      </div>
      {split && <button type="button" title={t.splitWhy} disabled={busy} onClick={run(() => onSplit(ev.id))}>{t.splitOut}</button>}
    </li>
  );
  const byId = new Map((rows ?? []).map((ev) => [ev.id, ev]));
  // 按到达先后排；同一条被折叠进来的建议带进来的几条收成一组，组放在它第一条出现的位置。
  const entries: ({ ev: Ev; i: number } | { fold: string; evs: Ev[] })[] = [];
  const groups = new Map<string, Ev[]>();
  (rows ?? []).forEach((ev, i) => {
    const f = merges.get(ev.id)?.item;
    if (!f) return entries.push({ ev, i });
    if (!groups.has(f)) entries.push({ fold: f, evs: groups.set(f, []).get(f)! });
    groups.get(f)!.push(ev);
  });
  const tally = Object.entries((rows ?? []).reduce<Record<string, number>>((a, ev) => {
    const n = sourceName(merges.get(ev.id)?.source || ev.source_id);
    return { ...a, [n]: (a[n] ?? 0) + 1 };
  }, {})).map(([n, k]) => t.partCount(n, k)).join(" · ");
  if (!absorbed.length && !(p.sources && p.sources.length > 1)) return null;
  return (
    <details className="merged" onToggle={(e) => (e.currentTarget as HTMLDetailsElement).open && !absorbed.length && load()}>
      <summary>{t.mergedFrom(n)}</summary>
      {absorbed.length ? <AbsorbedList list={absorbed} integrated={p.integrated} onUnmerge={onUnmerge} /> : !rows ? <p role="status">{t.loadingSources}</p> : (
        <>
          <p className="sub">{tally}</p>
          <ul className="rows">
            {entries.map((x) => {
              if ("ev" in x) {
                const m = merges.get(x.ev.id);
                return line(x.ev, m, x.i === 0, t.here, x.i > 0);
              }
              const m = merges.get(x.evs[0].id)!;
              const f = folded[x.fold];
              const name = f?.title || "…";
              const inner = new Map((f?.merges ?? []).map((y) => [y.event, y]));
              return (
                <li key={x.fold} className="act-row" aria-label={t.foldLabel(name)} title={x.fold}>
                  <div>
                    <span>{t.foldHead(name, x.evs.length)}</span>
                    <span className="sub">{[t.foldWhen(when(m.at)), t.mergedBy[m.by] ?? t.mergedBy.default, score(m)].filter(Boolean).join(" · ")}</span>
                    {m.why && <span className="sub" title={m.why}>{t.reasonIs(clip(m.why))}</span>}
                    <ul className="rows">
                      {x.evs.map((ev) => line(ev, inner.get(ev.id), f?.sources[0] === ev.id, t.quoted(name)))}
                    </ul>
                  </div>
                  <button type="button" title={t.unmergeWhy} disabled={busy} onClick={run(() => onUnmerge(x.fold))}>{t.unmerge}</button>
                </li>
              );
            })}
          </ul>
        </>
      )}
    </details>
  );
}

/** 兴趣候选的依据（§9.3，W30）：卡上一个「依据 N 条消息」展开区，点开按来源计数、写明跨几天，逐条列出并链到原文。
 * 重复的 id 只算一次；读取中再次展开不重复请求。 */
function Evidence({ ids: cited }: { ids: string[] }) {
  const t = useT(strings);
  const { api } = useSession();
  const sourceName = useNames("source");
  const ids = [...new Set(cited)];
  const [rows, setRows] = useState<Ev[] | null>(null);
  const loading = useRef(false);
  const load = () => {
    if (rows || loading.current) return;
    loading.current = true;
    Promise.all(ids.map((id) => api.get<SourceRead>("/source-events/" + encodeURIComponent(id)).then((r) => r.event, () => ({ id, source_id: "", subject: "", occurred_at: "" }))))
      .then((evs) => setRows(evs.sort((a, b) => a.occurred_at.localeCompare(b.occurred_at))));
  };
  const days = new Set((rows ?? []).filter((ev) => ev.occurred_at).map((ev) => new Date(ev.occurred_at).toDateString())).size;
  const tally = Object.entries((rows ?? []).reduce<Record<string, number>>((a, ev) => {
    const n = ev.source_id ? sourceName(ev.source_id) : t.goneSource;
    return { ...a, [n]: (a[n] ?? 0) + 1 };
  }, {})).map(([n, k]) => t.partCount(n, k)).join(" · ");
  return (
    <details className="merged" onToggle={(e) => (e.currentTarget as HTMLDetailsElement).open && load()}>
      <summary>{t.evidence(ids.length)}</summary>
      {!rows ? <p role="status">{t.loadingSources}</p> : (
        <>
          <p className="sub">{[tally, t.evidenceDays(days)].filter(Boolean).join(" · ")}</p>
          <ul className="rows">
            {rows.map((ev) => (
              <li key={ev.id} className="act-row" aria-label={ev.subject || ev.id} title={ev.id}>
                <div>
                  <span>{ev.source_id ? sourceName(ev.source_id) : t.goneSource}{ev.occurred_at ? ` · ${when(ev.occurred_at)}` : ""}</span>
                  {ev.subject && <span className="sub">{ev.subject}</span>}
                  <span className="sub"><Link to={"/sources/events/" + encodeURIComponent(ev.id)}>{t.original}</Link></span>
                </div>
              </li>
            ))}
          </ul>
        </>
      )}
    </details>
  );
}

/** 批量处理与按批撤销的两步：先写明会改几条、会怎样，再确认；忽略可选填原因。幂等键在确认前生成，同一次确认重发不多改，成功后换新键。 */
function Bulk({ label, plan, confirm, reason, onConfirm }: { label: string; plan: string; confirm: string; reason?: boolean; onConfirm: (key: string, reason: string) => Promise<boolean> }) {
  const t = useT(strings);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [why, setWhy] = useState("");
  const key = useRef(crypto.randomUUID());
  if (!asking) return <p><button type="button" onClick={() => setAsking(true)}>{label}</button></p>;
  return (
    <div role="group" aria-label={t.confirmHead} className="actions">
      <span>{plan}</span>
      {reason && (
        <label>
          {t.dismissReason}
          <input value={why} placeholder={t.reasonPlaceholder} onChange={(e) => setWhy(e.target.value)} />
        </label>
      )}
      <button type="button" disabled={busy} onClick={async () => { setBusy(true); try { if (await onConfirm(key.current, why.trim())) { key.current = crypto.randomUUID(); setAsking(false); setWhy(""); } } finally { setBusy(false); } }}>{confirm}</button>
      <button type="button" disabled={busy} onClick={() => setAsking(false)}>{t.cancel}</button>
    </div>
  );
}

/** 批量并入已有事项：先选目标（进行中的事项），写明会怎样，再确认；幂等键同 Bulk。 */
function BulkAttach({ n, candidates, onConfirm }: { n: number; candidates: () => Promise<Proposal[]>; onConfirm: (to: string, key: string) => Promise<boolean> }) {
  const t = useT(strings);
  const [targets, setTargets] = useState<Proposal[] | null>(null);
  const [asking, setAsking] = useState(false);
  const [to, setTo] = useState("");
  const [busy, setBusy] = useState(false);
  const key = useRef(crypto.randomUUID());
  if (!asking) return <p><button type="button" onClick={() => { setAsking(true); void candidates().then(setTargets); }}>{t.attachSelected(n)}</button></p>;
  return (
    <div role="group" aria-label={t.attachSelectedHead} className="actions">
      <div className="item-field">
        <span>{t.attachTo}</span>
        <ItemPick label={t.attachTo} items={targets ?? []} loading={targets === null} disabled={busy || targets === null} value={to} onChange={setTo} placeholder={t.chooseItem} />
      </div>
      <span className="sub">{t.attachPlan(n)}</span>
      <button type="button" disabled={busy || !to} onClick={async () => { setBusy(true); try { if (await onConfirm(to, key.current)) { key.current = crypto.randomUUID(); setAsking(false); setTo(""); } } finally { setBusy(false); } }}>{t.confirmAttachN(n)}</button>
      <button type="button" disabled={busy} onClick={() => setAsking(false)}>{t.cancel}</button>
    </div>
  );
}

/** 已忽略：按批列出被批量忽略的建议（哪一次、理由、时刻），每批可撤销；逐条忽略的只列出。撤销后它们回到原来的分组与折叠。 */
function Ignored({ undoBatch, tick }: { undoBatch: (batch: string, key: string) => Promise<boolean>; tick: number }) {
  const t = useT(strings);
  const { api } = useSession();
  const sourceName = useNames("source");
  const [data, setData] = useState<{ items: Proposal[]; dismissals: Record<string, Dismissal> } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const reload = useCallback(
    () => api.get<{ items: Proposal[]; dismissals?: Record<string, Dismissal> }>("/items?phase=dropped").then((r) => setData({ items: r.items, dismissals: r.dismissals ?? {} }), setError),
    [api],
  );
  useEffect(() => {
    reload();
  }, [reload, tick]);
  if (error != null) return <ErrorNote error={error} />;
  if (!data) return <Skeleton label={t.loading} />;
  const mine = data.items.filter((i) => data.dismissals[i.id]);
  if (mine.length === 0) return <EmptyState title={t.ignoredEmpty} />;
  const at = (i: Proposal) => data.dismissals[i.id].at;
  const batches = groupBy(mine, (i) => data.dismissals[i.id].batch ?? "")
    .sort((a, b) => (a[0] === "" ? 1 : b[0] === "" ? -1 : at(b[1][0]).localeCompare(at(a[1][0]))));
  return (
    <>
      {batches.map(([batch, its]) => {
        const reasons = [...new Set(its.map((i) => data.dismissals[i.id].reason ?? ""))];
        const head = batch ? t.batchIgnored(new Date(at(its[0])).toLocaleString(), its.length) : t.singleIgnored(its.length);
        return (
          <section key={batch || "single"} aria-label={head} className="group">
            <h3>{head}</h3>
            {batch && <p className="sub">{reasons.length === 1 ? t.reasonIs(reasons[0] || t.noReason) : t.reasonsVary}</p>}
            {batch && (
              <Bulk label={t.undoBatch(its.length)} plan={t.undoPlan(its.length)} confirm={t.confirmUndo(its.length)}
                onConfirm={async (key) => { const ok = await undoBatch(batch, key); await reload(); return ok; }} />
            )}
            <ul className="rows">
              {its.map((i) => (
                <li key={i.id} aria-label={i.title}>
                  <Link to={"/items/" + encodeURIComponent(i.id)}>{i.title}</Link>
                  <span className="sub"> · {sourceName(i.origin?.source ?? "") || t.noSource} · {new Date(at(i)).toLocaleString()}{(!batch || reasons.length > 1) && data.dismissals[i.id].reason ? " · " + t.reasonIs(data.dismissals[i.id].reason!) : ""}</span>
                </li>
              ))}
            </ul>
          </section>
        );
      })}
    </>
  );
}

/** 导航上建议流的数量：待处理的建议条数。 */
export const countProposals = (api: ApiClient) => api.get<{ items: Proposal[] }>("/items?phase=proposed").then((r) => r.items.length);

export function ProposalsPage() {
  const t = useT(strings);
  const { api } = useSession();
  const [items, setItems] = useState<Proposal[] | null>(null);
  const [origins, setOrigins] = useState<Record<string, Origin>>({});
  const [groups, setGroups] = useState<Group[] | null>(null);
  const [opened, setOpened] = useState<Record<string, boolean>>({});
  const [chosen, setChosen] = useState<string[]>([]);
  const [last, setLast] = useState<{ batch: string; n: number; until?: string } | null>(null);
  const [view, setView] = useState<"pending" | "ignored">("pending");
  const [ignoredTick, setIgnoredTick] = useState(0);
  const [rejections, setRejections] = useState<Record<string, Rejection>>({});
  const [error, setError] = useState<unknown>(null);
  // 单条操作的失败挂在发起它的那张卡上。
  const [failure, setFailure] = useState<{ id: string; error: unknown } | null>(null);
  // 来源与项目筛选写在地址里（?source=、?project=）：从看板、项目页等处点过来时直接是那一部分，链接可分享、后退保持。
  const [params, setParams] = useSearchParams();
  const source = params.get("source") ?? "";
  const project = params.get("project") ?? "";
  const setFilter = (next: { source?: string; project?: string }) => {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(next)) (v ? p.set(k, v) : p.delete(k));
    setParams(p, { replace: true });
  };
  const [outcome, setOutcome] = useState<{ done: number; skipped: { title: string; why: string; full?: string }[] } | null>(null);
  const [receipts, setReceipts] = useState<Receipt[]>([]);
  const [note, setNote] = useState("");
  const peek = usePeek();

  const load = useCallback(
    () =>
      api.get<{ items: Proposal[]; last_rejections?: Record<string, Rejection>; origins?: Record<string, Origin>; groups?: Group[] }>("/items?phase=proposed").then(
        (r) => {
          setRejections(r.last_rejections ?? {});
          setOrigins(r.origins ?? {});
          setGroups(r.groups ?? null);
          setItems(r.items);
          setChosen((c) => c.filter((id) => r.items.some((i) => i.id === id))); // 处理掉的不再算选中
        },
        (e) => setError(e),
      ),
    [api],
  );

  useEffect(() => {
    load();
  }, [load]);

  // 候选 = open 事项；失败时抛给调用方展示，不静默给空列表。
  const candidates = useCallback(
    (at: string) =>
      api.get<{ items: Proposal[] }>("/items?phase=open").then(
        (r) => r.items,
        (e) => {
          setFailure({ id: at, error: e });
          return [] as Proposal[];
        },
      ),
    [api],
  );

  // 处理完收成一行回执，带去处。派活不在这里：接受后在事项讨论里 @ 执行者。
  const act = async (id: string, action: Action, body: object, at = id) => {
    setError(null);
    setFailure(null);
    const item = (items ?? []).find((i) => i.id === id);
    const title = item?.title ?? id;
    const path = "/items/" + encodeURIComponent(id);
    try {
      if (action === "unmerge") {
        await api.post(path + "/unmerge", {});
        setReceipts((x) => [...x, { id, title: item?.title ?? t.foldedOne, text: t.unmergeDone, to: path }]);
      } else if (action === "split") {
        const r = await api.post<{ item: string }>("/source-events/" + encodeURIComponent((body as { event: string }).event) + "/split", { from: id });
        setReceipts((x) => [...x, { id, title, text: t.splitDone, to: "/items/" + encodeURIComponent(r.item) }]);
      } else if (action === "project") {
        const pid = (body as { project: string }).project;
        await api.patch(path, { project: pid, reason: t.moveProjectReason }, item?.version ? { "If-Match": String(item.version) } : undefined);
      } else {
        await api.post(path + "/" + action, body);
        const target = action === "attach" ? (body as { to: string }).to : id;
        setReceipts((r) => [...r, { id, title, text: t.did[action], to: action === "dismiss" ? undefined : "/items/" + encodeURIComponent(target) }]);
      }
    } catch (e) {
      setFailure({ id: at, error: e }); // 含 409：已有人先处理 / 目标已终结，刷新后以服务端为准
    }
    await load();
    window.dispatchEvent(new Event(COUNTS_EVENT));
  };

  const all = items ?? [];
  const byId = new Map(all.map((i) => [i.id, i]));
  const opts = (pick: (i: Proposal) => string | undefined) => [...new Set(all.map(pick).filter((v): v is string => !!v))].sort();
  const keep = (i?: Proposal) => !!i && (!source || i.origin?.source === source) && (!project || i.project === project);
  // 每组只留筛选范围内的；组的划分来自内核，同一条只在一组里。
  const shown = (groups ?? fallback(all.map((i) => i.id)))
    .map((g) => ({ ...g, its: g.items.map((id) => byId.get(id)).filter(keep) as Proposal[] }))
    .filter((g) => g.its.length > 0);
  const bundles = shown.flatMap((g) => g.bundles ?? []);
  const projectName = useNames("project");
  const sourceName = useNames("source");
  const titleOf = (id: string) => byId.get(id)?.title ?? t.goneOne;
  const why = (x: BatchResult) => (x.skip ? t.skipWhy[x.skip] : undefined) ?? (x.code ? t.codeWhy[x.code] : undefined) ?? t.notHandled;
  const report = (rs: BatchResult[], ended = false) =>
    setOutcome({
      done: rs.filter((x) => x.ok).length,
      skipped: rs.filter((x) => !x.ok).map((x) => ({ title: titleOf(x.id), why: ended && x.code === "conflict" ? t.notEnded : why(x), full: x.why })),
    });

  // 一次批量的回执里留撤销入口：有接受的，只在撤销截止前给；只有忽略的不限时（「已忽略」里也能按批撤销）。
  const remember = (rs: BatchResult[]) => {
    const ok = rs.filter((x) => x.ok && x.batch);
    const until = ok.map((x) => x.undo_until).filter((x): x is string => !!x).sort()[0];
    setLast(ok.length ? { batch: ok[0].batch!, n: ok.length, until } : null);
  };

  // 批量（按组、按所选、按上游已结束）：一次请求，每条各是一条命令；带幂等键，重发不多改。
  const send = async (body: object, key: string): Promise<boolean> => {
    let sent = false;
    setError(null);
    setOutcome(null);
    setLast(null);
    setNote("");
    try {
      const r = await api.post<{ results: BatchResult[] }>("/proposals/batch", body, { "Idempotency-Key": key });
      report(r.results, (body as { mode: string }).mode === "ended");
      remember(r.results);
      setChosen([]);
      sent = true;
    } catch (e) {
      setError(e); // 没有确知的结果：留在确认里，重发用同一个幂等键
    }
    await load();
    window.dispatchEvent(new Event(COUNTS_EVENT));
    return sent;
  };
  const selected = (ids: string[], what: "accept" | "dismiss", reason: string, key: string) =>
    send({ mode: "selected", do: what, filter: { ids }, ...(what === "dismiss" && reason && { reason }) }, key);
  // 批量并入同一件已有事项：explicit 方式逐条 attach（与单条「补到已有事项」同一命令）；并入不进批次，没有按批撤销。
  const attachSelected = (ids: string[], to: string, key: string) =>
    send({ mode: "explicit", actions: ids.map((id) => ({ id, do: "attach", to })) }, key);
  // 按批撤销：内核只改回这一批里此后没在别处改过的；接受的过了撤销截止不动；再撤一次是 0 条。回执与「已忽略」共用。
  const undoBatch = async (b: string, key: string): Promise<boolean> => {
    setError(null);
    setOutcome(null);
    try {
      const r = await api.post<{ results: BatchResult[] }>("/proposals/batch", { mode: "undo", batch: b }, { "Idempotency-Key": key });
      setLast(null);
      const left = r.results.filter((x) => !x.ok);
      setNote(t.undone(r.results.filter((x) => x.ok).length) + (left.length ? t.undoLeft(left.length, why(left[0])) : ""));
    } catch (e) {
      setError(e);
      return false;
    }
    await load();
    setIgnoredTick((n) => n + 1);
    window.dispatchEvent(new Event(COUNTS_EVENT));
    return true;
  };

  const pick = (id: string) => (on: boolean) => setChosen((c) => (on ? [...c.filter((x) => x !== id), id] : c.filter((x) => x !== id)));
  const card = (i: Proposal, selectable = true) => (
    // 每张建议卡各自一道错误边界：一张渲染出错只换掉这一张。
    <ErrorBoundary key={i.id}>
      <Card item={i} failure={failure?.id === i.id ? failure.error : undefined} rejection={rejections[i.id]} candidates={() => candidates(i.id)}
        onAct={(id, action, body) => act(id, action, body, i.id)} onSaved={load}
        checked={chosen.includes(i.id)} onCheck={selectable ? pick(i.id) : undefined} onPeek={peek.enabled ? () => peek.open(i.id) : undefined} />
    </ErrorBoundary>
  );
  const stamp = (s: string) => (s ? new Date(s).toLocaleString() : "");
  const range = (its: Proposal[]) => t.range(stamp(its[0].created_at ?? ""), stamp(its[its.length - 1].created_at ?? ""));
  const nameOf = (g: Group & { its: Proposal[] }) =>
    g.kind === "topic" ? t.topics[g.topic ?? ""] ?? t.topicOther : g.kind === "object" ? t.objectGroup(g.its[0].title) : g.kind === "hosted" ? t.hostedHead : t.historyHead;
  const whyOf = (g: Group & { its: Proposal[] }) =>
    g.kind === "topic" ? t.topicWhy[g.topic ?? ""] ?? "" : g.kind === "object" ? t.objectWhy : g.kind === "hosted" ? t.hostedWhy : t.historyWhy;
  const acceptText = (ids: string[]) => {
    const p = acceptPlan(ids, bundles);
    return t.acceptPlan(ids.length, p.items, p.merged, p.parts);
  };
  const chosenShown = chosen.filter((id) => keep(byId.get(id)));
  // 能勾选的：筛选范围内、不在「需要你拍板」组里的建议（那一组逐条处理，内核的批量也不收，§7.2）。
  const selectable = shown.filter((g) => g.kind !== "pinned").flatMap((g) => g.its.map((i) => i.id));
  const ended = shown.find((g) => g.kind === "hosted")?.its.filter((i) => origins[i.id]?.ended) ?? [];
  const undoable = last && (!last.until || Date.now() < new Date(last.until).getTime());

  const section = (g: Group & { its: Proposal[] }) => {
    if (g.kind === "pinned")
      return (
        <section key={g.key} aria-label={t.pinnedHead}>
          <h2>{t.pinnedHead} · {g.its.length}</h2>
          <p className="sub">{t.pinnedWhy}</p>
          {g.its.map((i) => card(i, false))}
        </section>
      );
    if (g.kind === "rest")
      return (
        <section key={g.key} aria-label={t.restHead}>
          {shown.length > 1 && <h2>{t.restHead} · {g.its.length}</h2>}
          {shown.length > 1 && <p className="sub">{t.restWhy}</p>}
          {g.its.map((i) => card(i))}
        </section>
      );
    const name = nameOf(g);
    const ids = g.its.map((i) => i.id);
    const first = stamp(g.its[0].created_at ?? ""), latest = stamp(g.its[g.its.length - 1].created_at ?? "");
    const inGroup = (g.bundles ?? []).filter((b) => b.some((id) => ids.includes(id)));
    return (
      <details key={g.key} className="group" aria-label={name} open={!!opened[g.key]} onToggle={(e) => { const open = (e.currentTarget as HTMLDetailsElement).open; setOpened((o) => (o[g.key] === open ? o : { ...o, [g.key]: open })); }}>
        <summary title={t.groupHover(name, whyOf(g), g.its.length, first, latest)}>{t.groupHead(name, g.its.length, range(g.its))}</summary>
        <p className="sub">{whyOf(g)}</p>
        {inGroup.map((b) => <p key={b[0]} className="sub" title={b.map(titleOf).join("\n")}>{t.bundleNote(b.filter((id) => ids.includes(id)).length, titleOf(b[0]))}</p>)}
        <Bulk label={t.acceptGroup(ids.length)} plan={acceptText(ids)} confirm={t.confirmAccept(ids.length)} onConfirm={(key) => selected(ids, "accept", "", key)} />
        <Bulk label={t.ignoreGroup(ids.length)} plan={t.ignorePlan(ids.length)} confirm={t.confirmIgnore(ids.length)} reason onConfirm={(key, r) => selected(ids, "dismiss", r, key)} />
        {g.kind === "hosted" && ended.length > 0 && (
          <Bulk label={t.ignoreEnded(ended.length)} confirm={t.confirmIgnore(ended.length)}
            plan={[t.endedPlan(ended.filter((i) => origins[i.id].ended!.type.endsWith(".merged")).length, ended.filter((i) => origins[i.id].ended!.type.endsWith(".closed")).length), g.its.length > ended.length ? t.endedUnsure(g.its.length - ended.length) : ""].filter(Boolean).join("；")}
            onConfirm={(key) => send({ mode: "ended", filter: { ids: ended.map((i) => i.id) } }, key)} />
        )}
        {g.kind === "hosted"
          ? groupBy(g.its, (i) => origins[i.id]?.object ?? "").map(([obj, its]) => {
              const end = its.map((i) => origins[i.id]?.ended).find(Boolean);
              const label = objectName(obj) || its[0].title;
              return (
                <section key={obj} aria-label={label} className="group">
                  <h3 title={obj}>{label} · {t.count(its.length)}{end && <span className="sub"> · {t.endedAs(end.type.endsWith(".merged"), stamp(end.at))}</span>}</h3>
                  {its.length > 1 && (
                    <ul className="rows" aria-label={t.groupSources}>
                      {its.map((i) => <li key={i.id}>{sourceName(i.origin?.source ?? "") || t.noSource} · {stamp(i.created_at ?? "")} · {i.title}</li>)}
                    </ul>
                  )}
                  {its.map((i) => card(i))}
                </section>
              );
            })
          : g.kind === "history"
            ? groupBy(g.its, (i) => i.origin?.source ?? "").map(([src, its]) => (
                <section key={src} aria-label={sourceName(src) || src} className="group">
                  <h3>{sourceName(src) || src} · {t.count(its.length)}</h3>
                  {its.map((i) => card(i))}
                </section>
              ))
            : g.its.map((i) => card(i))}
      </details>
    );
  };

  // 发起操作的卡片已经不在眼前（别处先处理掉了、被筛掉，或操作来自归类记录）：失败改在页面顶部显示。
  const orphan = failure && !(view === "pending" && keep(byId.get(failure.id))) ? failure.error : null;

  return (
    <main>
      <PageHead lede={t.lede}>{t.title}</PageHead>
      <PageReminder row="new_proposals"><ProposalsMin /></PageReminder>
      {orphan != null && <ErrorNote error={orphan} reveal />}
      {error != null && (
        <div>
          <ErrorNote error={error} reveal />
          <button
            onClick={() => {
              setError(null);
              load();
            }}
          >
            {t.retry}
          </button>
        </div>
      )}
      {outcome && (
        <div role="status" aria-label={t.batchResult}>
          <p>
            {t.handled(outcome.done)}
            {outcome.skipped.length > 0 && t.skipped(outcome.skipped.length)}
          </p>
          {outcome.skipped.length > 0 && (
            <ul>
              {outcome.skipped.map((x, n) => (
                <li key={n} title={x.full}>
                  {x.title}
                  {t.colon}
                  {x.why}
                </li>
              ))}
            </ul>
          )}
          {last && undoable && (
            <Bulk label={last.until ? t.undoUntil(new Date(last.until).toLocaleTimeString()) : t.undo} plan={t.undoPlan(last.n)} confirm={t.confirmUndo(last.n)} onConfirm={(key) => undoBatch(last.batch, key)} />
          )}
        </div>
      )}
      {/* 一行筛选：显示哪类，待处理时再按来源、项目筛 */}
      <div className="filters">
        <label>
          {t.show}
          <select value={view} onChange={(e) => { setView(e.target.value as "pending" | "ignored"); setNote(""); }}>
            <option value="pending">{t.showPending}</option>
            <option value="ignored">{t.showIgnored}</option>
          </select>
        </label>
        {view === "pending" && !!items?.length && (
          <>
            <label>
              {t.source}
              <select value={source} onChange={(e) => setFilter({ source: e.target.value })}>
                <option value="">{t.all}</option>
                {source && !opts((i) => i.origin?.source).includes(source) && <option value={source}>{sourceName(source)}</option>}
                {opts((i) => i.origin?.source).map((v) => (
                  <option key={v} value={v}>{sourceName(v)}</option>
                ))}
              </select>
            </label>
            <label>
              {t.project}
              <select value={project} onChange={(e) => setFilter({ project: e.target.value })}>
                <option value="">{t.all}</option>
                {project && !opts((i) => i.project).includes(project) && <option value={project}>{projectName(project)}</option>}
                {opts((i) => i.project).map((v) => (
                  <option key={v} value={v}>{projectName(v)}</option>
                ))}
              </select>
            </label>
          </>
        )}
      </div>
      {view === "pending" && (
        <FilterTags
          tags={[
            ...(project ? [{ key: "project", label: t.project + "：" + projectName(project), onClear: () => setFilter({ project: "" }) }] : []),
            ...(source ? [{ key: "source", label: t.source + "：" + sourceName(source), onClear: () => setFilter({ source: "" }) }] : []),
          ]}
          onClearAll={() => setFilter({ project: "", source: "" })}
        />
      )}
      {note && <p role="status" aria-label={t.undoHead}>{note}</p>}
      {receipts.length > 0 && (
        <ul className="rows" aria-label={t.receipts}>
          {receipts.map((r) => (
            <li key={r.id} role="status">
              {r.title}{t.colon}{r.text}{r.to && <> · <Link to={r.to}>{t.seeItem}</Link></>}
            </li>
          ))}
        </ul>
      )}
      {view === "ignored" ? (
        <Ignored undoBatch={undoBatch} tick={ignoredTick} />
      ) : items === null ? (
        error == null && <Skeleton label={t.loading} />
      ) : items.length === 0 ? (
        <EmptyState title={t.empty} />
      ) : shown.length === 0 ? (
        <EmptyState title={t.noMatch} action={<button type="button" onClick={() => setFilter({ project: "", source: "" })}>{t.clearFilters}</button>} />
      ) : (
        <>
          {shown.map(section)}
          {/* 批量操作条放在列表之后，才能吸在视口底部（见 SelectionBar）；须你拍板的建议没有勾选框，条上写明。 */}
          <SelectionBar label={t.selectedHead} count={chosenShown.length} total={selectable.length} onAll={() => setChosen(selectable)} onClear={() => setChosen([])}
            note={shown.some((g) => g.kind === "pinned") ? t.pinnedNotInBulk : undefined}>
            <Bulk key={"a" + chosenShown.join()} label={t.acceptSelected(chosenShown.length)} plan={acceptText(chosenShown)} confirm={t.confirmAccept(chosenShown.length)} onConfirm={(key) => selected(chosenShown, "accept", "", key)} />
            <Bulk key={"d" + chosenShown.join()} label={t.ignoreSelected(chosenShown.length)} plan={t.ignorePlan(chosenShown.length)} confirm={t.confirmIgnore(chosenShown.length)} reason onConfirm={(key, r) => selected(chosenShown, "dismiss", r, key)} />
            <BulkAttach key={"m" + chosenShown.join()} n={chosenShown.length} candidates={() => candidates("")} onConfirm={(to, key) => attachSelected(chosenShown, to, key)} />
          </SelectionBar>
        </>
      )}
      {peek.id && view === "pending" && (
        <PeekPanel key="peek" id={peek.id} ids={selectable} href={"/items/" + encodeURIComponent(peek.id)} title={byId.get(peek.id)?.title ?? ""} onOpen={peek.open} onClose={peek.close}>
          <ItemDetail key={peek.id} embedded={peek.id} />
        </PeekPanel>
      )}
    </main>
  );
}
