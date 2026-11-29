import { useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../app/errors";
import { useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { useNarrow } from "../../app/Shell";
import { DeleteItem } from "./DeleteItem";
import type { Item } from "./ItemsPage";
import { SlotFields, slotForm, slotValue } from "./ScheduleBlock";
import { useHostClock } from "./schedule";
import { ProgressForm } from "../today/ProgressForm";
import { Menu, StatusIcon, useStatusOf } from "../../app/ui";
import { strings as uiStrings } from "../../app/ui/strings";

/** 行上做了什么：done、plan、progress、edit（其余改动）。 */
export type RowAct = "done" | "plan" | "progress" | "edit" | "drop";
import { strings } from "./strings";

// 列表行上的快捷操作，放在 .act-row 里：按钮与标题同一行，展开的表单（.row-panel）换到下一行占满整行（界面设计 §5.2、§9.3）：排时间、记进展、更多，完成在行首圆圈；今天页与事项列表共用。
// 派活不在行上：在事项详情的讨论里 @ 执行者（或 apa delegate）。窄屏（<= 820px）下次要动作（记进展、删除…）收进「更多」弹出菜单，避免横向溢出。
// 写入走事项详情同样的接口（PATCH 带 If-Match、transition）；写完只重读这一件（GET /items/{id}）交给 onChange 原位替换，
// 不重读整页、不丢滚动位置。失败时显示服务端原因，并同样重读这一件，不留本地假状态。

const DATE = /^\d{4}-\d{2}-\d{2}$/;

/**
 * 行首的状态圆圈（Multica 式）：点一下就是「完成」，与行上的完成按钮同一个接口（调用方给 onDone）。
 * 委派完成要带证据（§6.14），圆圈不可点、悬停说明去详情；已结束或待接受的只画状态。
 */
export function DoneCircle({ item, onDone, busy }: { item: Item; onDone: () => void; busy?: boolean }) {
  const t = useT(strings);
  const u = useT(uiStrings);
  const status = useStatusOf()(item);
  const name = u.status[status];
  if (["proposed", "done", "dropped"].includes(item.phase)) return <span className="status-circle" data-status={status}><StatusIcon status={status} /></span>;
  if (item.kind === "delegation") return <span className="status-circle" data-status={status} data-off role="img" tabIndex={0} data-tip={`${name} · ${t.circleDelegation}`} aria-label={`${name} · ${t.circleDelegation}`}><StatusIcon status={status} label={false} /></span>;
  return (
    <button type="button" className="bare status-circle" data-status={status} aria-label={t.done} aria-description={name} data-tip={`${name} · ${t.circleDone}`} disabled={busy} onClick={onDone}>
      <StatusIcon status={status} label={false} />
    </button>
  );
}

/** 行上的其余操作（完成由行首圆圈做，见 DoneCircle）：宽屏悬停才浮出；窄屏全部收进「更多」。 */
export function RowActions({ item, where, onChange }: { item: Item; where: string; onChange: (it: Item, what: RowAct) => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const narrow = useNarrow();
  const [open, setOpen] = useState<"plan" | "progress" | "more" | "delete" | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const path = "/items/" + encodeURIComponent(item.id);
  const ifMatch = { "If-Match": String(item.version) };

  /** 写一次，再重读这一件；返回是否成功。what 告诉页面这次做了什么（今天页据此刷新计数、说明为什么离开了列表）。 */
  const write = async (fn: () => Promise<unknown>, what: RowAct = "edit"): Promise<boolean> => {
    setErr(null);
    setBusy(true);
    let ok = true;
    try {
      await fn();
    } catch (e) {
      ok = false;
      setErr(e);
    }
    await api.get<{ item: Item }>(path).then((r) => onChange(r.item, what), () => undefined);
    setBusy(false);
    return ok;
  };

  // 建议要先接受、已结束的事不再有行内操作（同工作台：完成的行不显示按钮）。
  if (["proposed", "done", "dropped"].includes(item.phase)) return null;

  return (
    <>
      {/* data-row-actions：桌面上悬停或聚焦到这一行才浮出（交互样式规格 §5.2）。 */}
      <span className="actions" role="group" aria-label={t.rowActions(item.title)} data-row-actions>
        {!narrow && <button type="button" aria-expanded={open === "plan"} onClick={() => setOpen(open === "plan" ? null : "plan")}>{t.rowPlan}</button>}
        {!narrow && <button type="button" aria-expanded={open === "progress"} onClick={() => setOpen(open === "progress" ? null : "progress")}>{t.rowProgress}</button>}
        {!narrow ? (
          <button type="button" aria-expanded={open === "more"} onClick={() => setOpen(open === "more" ? null : "more")}>{t.rowMore}</button>
        ) : (
          <Menu trigger={t.rowMore} label={t.rowMoreFor(item.title)} items={[
            { label: t.rowPlan, onSelect: () => setOpen(open === "plan" ? null : "plan") },
            { label: t.rowProgress, onSelect: () => setOpen(open === "progress" ? null : "progress") },
            { label: t.del, disabled: busy, onSelect: () => setOpen(open === "delete" ? null : "delete") },
          ]} />
        )}
      </span>
      {err != null && <div className="row-panel"><ErrorNote error={err} /></div>}
      {open === "more" && (
        <div className="row-panel">
          <DeleteItem title={item.title} busy={busy} onConfirm={() => void write(() => api.post(path + "/transition", { to: "dropped", reason: t.delReason(where) }, ifMatch), "drop")} />
        </div>
      )}
      {open === "delete" && (
        <DeleteItem initialAsking onCancel={() => setOpen(null)} title={item.title} busy={busy} onConfirm={() => void write(() => api.post(path + "/transition", { to: "dropped", reason: t.delReason(where) }, ifMatch), "drop")} />
      )}
      {open === "plan" && <PlanForm item={item} onCancel={() => setOpen(null)} onSubmit={async (b) => {
        if (await write(() => api.patch(path, { ...b, reason: t.rowPlanReason(where) }, ifMatch), "plan")) setOpen(null);
      }} />}
      {open === "progress" && (
        <div className="row-panel" role="group" aria-label={t.rowProgressFor(item.title)}>
          <ProgressForm autoFocus label={t.rowSave} onSubmit={async (b) => {
            const ok = await write(() => api.post(path + "/comments", b), "progress");
            if (ok) setOpen(null);
            return ok;
          }} />
        </div>
      )}
    </>
  );
}

/** 排时间：日期必填（缺省今天，主机时区），时段可选；写计划日期与时段两项，截止仍在事项详情的排期里改。 */
function PlanForm({ item, onSubmit, onCancel }: { item: Item; onSubmit: (b: { planned_for: string; planned_slot?: string | null }) => Promise<void>; onCancel: () => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { today } = useHostClock(api);
  const [date, setDate] = useState(item.planned_for ?? "");
  const touched = useRef(false);
  // 没排过的预填今天（主机时区，时钟到手后再对一次）；本人动过就不再改。
  useEffect(() => { if (!touched.current && !item.planned_for) setDate(today); }, [today, item.planned_for]);
  const [slot, setSlot] = useState(() => slotForm(item.planned_slot));
  const day = date;
  const v = slotValue(day, slot);
  const submit = () => {
    if (!DATE.test(day) || v.bad) return;
    // 只发变了的时段：原来没有、现在也不定时就不带这一项。
    const slotChange = v.slot !== (item.planned_slot || null) ? { planned_slot: v.slot } : {};
    void onSubmit({ planned_for: day, ...slotChange });
  };
  return (
    <form className="panel row-panel" aria-label={t.rowPlanFor(item.title)} onSubmit={(e) => { e.preventDefault(); submit(); }}>
      <label>{t.plannedDate} <input type="date" value={day} onChange={(e) => { touched.current = true; setDate(e.target.value); }} required /></label>
      <SlotFields date={day} {...slot} bad={v.bad} onChange={(p) => setSlot({ ...slot, ...p })} />
      <div className="actions">
        <button type="submit" className="primary" disabled={!DATE.test(day) || v.bad}>{t.rowOk}</button>
        <button type="button" onClick={onCancel}>{t.cancel}</button>
      </div>
    </form>
  );
}
