import { Link } from "react-router-dom";
import { useT } from "../../app/i18n";
import { useItemTitle, useNames } from "../../app/names";
import { CappedList, StatusIcon, useStatusOf } from "../../app/ui";
import { ago } from "../sources/shared";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// 子事项（界面设计 §9.4，对齐 Multica 任务页的子任务区）：父子取自事项关系 parent（子 → 父），数据就是详情已读的
// GET /items/{id} 的 relations 与 linked（两端事项的摘要），不另发请求。只列直接子级；多层的在子级自己的详情里再列。
// 进度是「已完成 / 不含已放弃的件数」：放弃的照样列出，但不让进度永远凑不满。

type Rel = { type: string; from: string; to: string };
const path = (id: string) => "/items/" + encodeURIComponent(id);

/** 这件事的父事项（关系 parent 的另一端）；没有就是 undefined。 */
export const parentOf = (id: string, rels: Rel[]) => rels.find((r) => r.type === "parent" && r.from === id)?.to;
/** 这件事的直接子事项 id。 */
export const childrenOf = (id: string, rels: Rel[]) => rels.filter((r) => r.type === "parent" && r.to === id).map((r) => r.from);

/** 子事项详情顶部：所属父事项，点回去。 */
export function ParentLink({ id, title }: { id: string; title?: string }) {
  const t = useT(strings);
  const fetched = useItemTitle(title ? null : id);
  return <p className="parent-link sub">{t.parentItem} <Link to={path(id)}>{title || fetched}</Link></p>;
}

export function SubItems({ ids, items }: { ids: string[]; items: Item[] }) {
  const t = useT(strings);
  const statusOf = useStatusOf();
  const executor = useNames("executor");
  const byId = new Map(items.map((i) => [i.id, i]));
  // 列表里读不到的（不在本人可见范围或刚建出）只按 id 显示一行，不丢这条关系。
  // 按建立先后排（先派的在上），读不到的排最后。
  const kids = ids.map((id) => byId.get(id) ?? ({ id, phase: "open", title: "", kind: "task", version: 0 } as Item))
    .sort((a, b) => (a.created_at ?? "\uffff").localeCompare(b.created_at ?? "\uffff"));
  if (!kids.length) return null;
  const counted = kids.filter((k) => k.phase !== "dropped");
  const done = counted.filter((k) => k.phase === "done").length;
  return (
    <section className="sub-items" aria-label={t.subItems}>
      <h2>{t.subItems} <span className="count-n" aria-label={t.subProgress(done, counted.length)}>{done}/{counted.length}</span></h2>
      <CappedList className="rows" items={kids} limit={5} render={(k) => (
        <li key={k.id}>
          <Link className="sub-item" to={path(k.id)}>
            <StatusIcon status={statusOf(k)} />
            <Title item={k} />
            <span className="sub line-1">{[k.assignee && executor(k.assignee), ago(k.updated_at)].filter(Boolean).join(" · ")}</span>
          </Link>
        </li>
      )} />
    </section>
  );
}

function Title({ item }: { item: Item }) {
  // Only an item the summaries did not cover (no title) is fetched by id.
  const fallback = useItemTitle(item.title ? null : item.id);
  return <span className="line-1">{item.title || fallback}</span>;
}
