import { useAttention } from "../attention";
import { useT } from "../i18n";
import { useRunning } from "../running";
import { strings } from "./strings";

// 事项状态图标（docs/web-ui.md §6.6）：全站显示事项状态只用这一套。形状分阶段，颜色分要不要人处理：
// 朱砂 = 等你决定、待验收或卡住，琥珀 = 有运行在跑，墨灰 = 进行中，浅灰 = 建议、等待、已完成、已放弃。悬停与读屏给中文状态名。
// 几何参照 Multica 的 issue 状态图标（packages/views/issues/components/status-icon.tsx）：14 格、外圈半径 6、内饼半径 3.5。
// review（待验收）为另一批要加的阶段或验收标记预留：属于要你处理，朱砂。
export const STATUSES = ["proposed", "open", "running", "waiting", "needs_input", "review", "stuck", "done", "dropped"] as const;
export type ItemStatus = (typeof STATUSES)[number];

/** 阶段加旁证（有运行在跑、运行没做完、待验收标记）合成一个状态：结束与建议看阶段，其余卡住 > 等你决定 > 待验收 > 在跑 > 等待 > 进行中。 */
export function statusOf(phase: string, flags: { running?: boolean; stuck?: boolean; review?: boolean } = {}): ItemStatus {
  if (phase === "done" || phase === "dropped" || phase === "proposed") return phase;
  if (flags.stuck) return "stuck";
  if (phase === "needs_input") return "needs_input";
  if (phase === "review" || flags.review) return "review";
  if (flags.running) return "running";
  return phase === "waiting" ? "waiting" : "open";
}

/** 按此刻正在跑的运行与状态页的运行故障，给事项算状态（外壳已取的两份，不另发请求）。 */
export function useStatusOf() {
  const { active } = useRunning();
  const status = useAttention()?.status;
  const running = new Set((active ?? []).map((a) => a.item?.id).filter(Boolean));
  const stuck = new Set((status?.act ?? []).filter((r) => r.kind === "runFail").map((r) => r.obj));
  return (it: { id: string; phase: string }) => statusOf(it.phase, { running: running.has(it.id), stuck: stuck.has(it.id) });
}

const C = 7, R = 6, F = 3.5;
const pie = (p: number) => {
  const a = 2 * Math.PI * p;
  return `M${C},${C} L${C},${C - F} A${F},${F} 0 ${p > 0.5 ? 1 : 0},1 ${C + F * Math.sin(a)},${C - F * Math.cos(a)} Z`;
};
const ring = <circle cx={C} cy={C} r={R} fill="none" stroke="currentColor" strokeWidth={1.5} />;
const SHAPES: Record<ItemStatus, JSX.Element> = {
  proposed: <g>{Array.from({ length: 12 }, (_, i) => { const a = (i / 12) * 2 * Math.PI; return <circle key={i} cx={C + R * Math.sin(a)} cy={C - R * Math.cos(a)} r={0.7} fill="currentColor" />; })}</g>,
  open: ring,
  running: <>{ring}<path d={pie(0.5)} fill="currentColor" /></>,
  waiting: <>{ring}<path d={pie(0.75)} fill="currentColor" /></>,
  needs_input: <>{ring}<circle cx={C} cy={C} r={2.6} fill="currentColor" /></>,
  review: <>{ring}<path d="M4.4 7.2 L6.2 9 L9.6 5.4" fill="none" stroke="currentColor" strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" /></>,
  stuck: <>{ring}<path d="M4.5 9.5 L9.5 4.5" stroke="currentColor" strokeWidth={1.5} strokeLinecap="round" /></>,
  done: <><circle cx={C} cy={C} r={R + 0.75} fill="currentColor" /><path d="M4.3 7.2 L6.1 9 L9.8 5.2" fill="none" stroke="var(--surface)" strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" /></>,
  dropped: <>{ring}<path d="M5 5 L9 9 M9 5 L5 9" stroke="currentColor" strokeWidth={1.5} strokeLinecap="round" /></>,
};

/** 一个状态图标。label 为假时只画图（旁边已有文字的地方），否则带 role=img 与悬停文字。 */
export function StatusIcon({ status, label = true }: { status: ItemStatus; label?: boolean }) {
  const t = useT(strings);
  const name = t.status[status];
  return (
    <svg className="status-icon" data-status={status} viewBox="0 0 14 14" width="14" height="14" focusable="false"
      {...(label ? { role: "img", "aria-label": name } : { "aria-hidden": true })}>
      {label && <title>{name}</title>}
      {SHAPES[status]}
    </svg>
  );
}

/** 图标加中文状态名（属性栏、讨论流里的小字状态）。 */
export function StatusTag({ status }: { status: ItemStatus }) {
  const t = useT(strings);
  return <span className="status-tag" data-status={status}><StatusIcon status={status} label={false} />{t.status[status]}</span>;
}

/** 图例：列表顶部可展开查看，每个状态一行图标加名字。 */
export function StatusLegend() {
  const t = useT(strings);
  return (
    <details className="status-legend">
      <summary>{t.legend}</summary>
      <ul aria-label={t.legend}>{STATUSES.map((s) => <li key={s}><StatusTag status={s} /></li>)}</ul>
    </details>
  );
}
