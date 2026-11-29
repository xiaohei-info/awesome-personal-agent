import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { errorText, useT } from "../i18n";
import { Check, EmptyList, Spinner } from "./icons";
import { Markdown } from "./Markdown";
import { strings } from "./strings";

// 保存状态、骨架、空状态、长内容收起（规格 §4 第 7、8、9 件）。

export type Save = "idle" | "saving" | "saved" | { failed: unknown };

/** 控件旁一小块：保存中（转圈）→ 已保存（2 秒后淡出）→ 失败（常驻，写原因）。 */
export function SaveState({ state }: { state: Save }) {
  const t = useT(strings);
  const [fading, setFading] = useState(false);
  const [gone, setGone] = useState(false);
  useEffect(() => {
    setFading(false);
    setGone(false);
    if (state !== "saved") return;
    const a = setTimeout(() => setFading(true), 2000);
    const b = setTimeout(() => setGone(true), 2150);
    return () => { clearTimeout(a); clearTimeout(b); };
  }, [state]);
  if (state === "idle" || gone) return <span role="status" className="sr-only" />;
  if (state === "saving") return <span role="status" className="save-state" data-state="saving"><Spinner size="sm" spin />{t.saving}</span>;
  if (state === "saved") return <span role="status" className="save-state" data-state="saved" data-fading={fading || undefined}><Check size="sm" />{t.saved}</span>;
  return <span role="status" className="save-state" data-state="failed">{t.notSaved(errorText(state.failed))}</span>;
}

/** 第一次加载的占位：200ms 内不显示（快的请求不闪），之后按页面形状画几行并呼吸；读屏仍读到「加载中」。 */
export function Skeleton({ shape = "rows", n = 5, label }: { shape?: "rows" | "card" | "chart"; n?: number; label?: string }) {
  const t = useT(strings);
  return (
    <div className="skel-wrap" role="status" aria-label={label ?? t.loading}>
      <span className="sr-only">{label ?? t.loading}</span>
      {shape === "rows" && (
        <div className="skel-rows" aria-hidden="true">
          <span className="skel skel-bar" />
          {Array.from({ length: n }, (_, i) => <div key={i} className="skel-row"><span className="skel skel-dot" /><span className="skel" /><span className="skel skel-meta" /></div>)}
        </div>
      )}
      {shape === "card" && (
        <div className="panel skel-card" aria-hidden="true"><span className="skel" /><span className="skel" /><span className="skel" /><span className="skel" /></div>
      )}
      {shape === "chart" && <div className="panel" aria-hidden="true"><span className="skel skel-chart" /></div>}
    </div>
  );
}

/** 空状态：一句话加一个动作。filtered 区分"筛选后为空"和"真的为空"由调用方给文案与动作。 */
export function EmptyState({ title, note, action, boxed }: { title: string; note?: ReactNode; action?: ReactNode; boxed?: boolean }) {
  return (
    <div className={"empty-state" + (boxed ? " boxed" : "")}>
      <EmptyList size="lg" />
      <h2>{title}</h2>
      {note && <p>{note}</p>}
      {action}
    </div>
  );
}

/**
 * 长内容收起（全站唯一的一套，排版规则见 docs/web-ui.md §6.6）：超过 lines 行收起，给「展开全文」；没超过就原样显示。
 * 行高按实际样式量，宽度变了重量（窄屏换行变多时照样收起）。lines 为 1 时开关放在同一行右侧。
 */
export function Clamp({ lines = 4, more, className, children }: { lines?: number; more?: string; className?: string; children: ReactNode }) {
  const t = useT(strings);
  const body = useRef<HTMLDivElement>(null);
  const [lh, setLh] = useState(23);
  const [over, setOver] = useState(false);
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    const el = body.current;
    if (!el) return;
    const measure = () => {
      const cs = getComputedStyle(el);
      const h = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.65 || 23;
      setLh(h);
      // 4 行以上的块多留一行余量：只多出一行时不值得让人多点一下。
      setOver(el.scrollHeight > lines * h + (lines >= 4 ? h : 2));
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [children, lines]);
  const clamped = over && !open;
  return (
    <div className={"clamp" + (className ? " " + className : "")} data-lines={lines === 1 ? 1 : undefined} data-clamped={clamped || undefined} style={{ ["--clamp-h" as string]: lines * lh + "px" }}>
      <div ref={body} className="clamp-body">{children}</div>
      {over && <button type="button" className="link" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? t.collapse : more ?? t.expand}</button>}
    </div>
  );
}

/** 块级正文（Markdown）加收起：页面渲染长正文一律用它，不直接用 Markdown（例外清单见 long-text.check.test.ts）。 */
export function LongText({ source, lines = 4, from, className }: { source: string; lines?: number; from?: number; className?: string }) {
  return <Clamp lines={lines} className={className}><Markdown source={source} from={from} /></Clamp>;
}

/** 条数多的列表只先显示前 limit 条，其余点「还有 n 条」展开（Multica 右栏运行区的做法）。 */
export function CappedList<T>({ items, limit = 5, render, className, label }: { items: T[]; limit?: number; render: (x: T) => ReactNode; className?: string; label?: string }) {
  const t = useT(strings);
  const [all, setAll] = useState(false);
  const shown = all || items.length <= limit + 1 ? items : items.slice(0, limit);
  return (
    <>
      <ul className={className} aria-label={label}>{shown.map(render)}</ul>
      {items.length > shown.length && <button type="button" className="link more-link" aria-expanded={false} onClick={() => setAll(true)}>{t.moreItems(items.length - shown.length)}</button>}
      {all && items.length > limit + 1 && <button type="button" className="link more-link" aria-expanded onClick={() => setAll(false)}>{t.collapse}</button>}
    </>
  );
}
