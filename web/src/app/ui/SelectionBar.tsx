import type { ReactNode } from "react";
import { useT } from "../i18n";
import { strings } from "./strings";

/**
 * 列表多选后的批量操作条（全站同一个）：选中至少一条才出现，吸在视口底部（.sticky-bar）。
 * 放在列表之后渲染：sticky 的 bottom 只在元素本来的位置低于视口底边时才把它钉住，放在列表上方会随页面滚走。
 * 条上是已选数量、全选与取消，操作由调用方给（children）；note 写条上需要说明的事（如须本人拍板的不处理）。
 */
export function SelectionBar({ label, count, total, onAll, onClear, note, children }: {
  label: string;
  count: number;
  total: number;
  onAll: () => void;
  onClear: () => void;
  note?: ReactNode;
  children: ReactNode;
}) {
  const t = useT(strings);
  if (count === 0) return null;
  return (
    <div className="sticky-bar selection-bar" role="region" aria-label={label}>
      <span className="sel-count">{t.selCount(count)}</span>
      {count < total && <button type="button" className="link" onClick={onAll}>{t.selAll(total)}</button>}
      <button type="button" className="link" onClick={onClear}>{t.selClear}</button>
      <span className="sel-actions">{children}</span>
      {note && <span className="sub sel-note">{note}</span>}
    </div>
  );
}
