import { useT } from "../i18n";
import { strings } from "./strings";

/**
 * 「正在筛：」一行（界面设计 §3.3）：从别处带着筛选跳进来、或本人选了筛选时，逐项显示并可去掉，另有「清除全部」回到全部。
 * 没有生效的筛选时不渲染。
 */
export function FilterTags({ tags, onClearAll }: { tags: { key: string; label: string; onClear: () => void }[]; onClearAll: () => void }) {
  const t = useT(strings);
  if (!tags.length) return null;
  return (
    <p className="active-filters" aria-label={t.filtering}>
      <span className="sub">{t.filtering}</span>
      {tags.map((x) => (
        <button key={x.key} type="button" className="badge" onClick={x.onClear} aria-label={t.removeFilter(x.label)}>{x.label} ✕</button>
      ))}
      <button type="button" className="link" onClick={onClearAll}>{t.clearAll}</button>
    </p>
  );
}
