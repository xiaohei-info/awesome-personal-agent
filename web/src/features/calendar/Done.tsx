import { useNavigate, Link } from "react-router-dom";
import type { ApiClient } from "../../app/api";
import { useT } from "../../app/i18n";
import { useNamed } from "../../app/names";
import { Disclosure, EmptyState, PeekPanel, useListKeys, usePeek } from "../../app/ui";
import { Val } from "../../app/values";
import { ItemDetail, type Item } from "../items/ItemsPage";
import { hostParts } from "../items/schedule";
import { strings } from "./strings";

// 日历下方的「已完成」（界面设计 §9.13）：选中的日、周、月里做成了哪些事，按完成那天（主机时区）算。只读。
// 完成时刻取自 GET /items?phase=done 的 done_at（附录 B.2），在页面上按范围筛（个人规模，与项目页、今天页的完成计数同一份）。
// 不含简报（APA 自己写的），委派完成的算、标"委派"。按项目分组可折叠，组与组内都是最近完成的在前，没归项目的排最后。

export interface Done { item: Item; at: string; day: string }

/** 全部已完成的事（不含简报），最近完成的在前；day 是完成那天（主机时区）。今天页的完成计数、项目页的已完成组用同一份。 */
export async function loadDone(api: ApiClient, offset: string): Promise<Done[]> {
  return (await loadDoneAll(api, offset)).done;
}

/** 同 loadDone，另给完成日期不详的事（工作台迁移来、没记完成日期；不按任何一天算，不计入完成数）。 */
export async function loadDoneAll(api: ApiClient, offset: string): Promise<{ done: Done[]; unknown: Item[] }> {
  const r = await api.get<{ items: Item[]; done_at?: Record<string, string>; done_unknown?: string[] }>("/items?phase=done");
  const at = r.done_at ?? {};
  const undated = new Set(r.done_unknown ?? []);
  return {
    done: r.items
      .filter((i) => i.kind !== "brief" && at[i.id])
      .map((i) => ({ item: i, at: at[i.id], day: hostParts(at[i.id], offset).date }))
      .sort((a, b) => Date.parse(b.at) - Date.parse(a.at)),
    unknown: r.items.filter((i) => i.kind !== "brief" && undated.has(i.id)),
  };
}

interface Progress { id: string; text: string; on?: string; at: string }
/** 一条进展记录：同一件事同一天的几条算一条（迁移来的一篇笔记会拆成同日几条），与工作台本周回顾、周报取材同一口径。 */
export interface DayRecord { day: string; lines: string[] }

/** 一段日子里有进展的事（不含简报），GET /items?progress_from&progress_to（附录 B.2）；进展日是 on，没写 on 的取记录那天（主机时区）。今天页的进展计数用它。 */
export async function loadProgress(api: ApiClient, from: string, to: string, offset: string): Promise<{ item: Item; records: DayRecord[]; last: string }[]> {
  const r = await api.get<{ items: Item[]; progress?: { [id: string]: Progress[] } }>(`/items?progress_from=${from}&progress_to=${to}`);
  return r.items.filter((i) => i.kind !== "brief").map((i) => {
    const days = new Map<string, string[]>();
    for (const p of r.progress?.[i.id] ?? []) {
      const day = p.on || hostParts(p.at, offset).date;
      days.set(day, [...(days.get(day) ?? []), p.text]);
    }
    const ps = r.progress?.[i.id] ?? [];
    return { item: i, records: [...days].sort(([a], [b]) => a.localeCompare(b)).map(([day, lines]) => ({ day, lines })), last: ps.length ? ps[ps.length - 1].at : "" };
  });
}

/** 按项目分组：组按组内最近一次完成排，没归项目的排最后；组内最近完成的在前（list 已是这个顺序）。 */
export function byProject(list: Done[]): [string, Done[]][] {
  const groups = new Map<string, Done[]>();
  for (const d of list) groups.set(d.item.project ?? "", [...(groups.get(d.item.project ?? "") ?? []), d]);
  return [...groups].sort(([a], [b]) => Number(!a) - Number(!b));
}

/** 选中范围（含首尾）里完成的事。range 外的、完成日期不详的不列；unknown 只在页尾折起来给出。 */
export function DoneSection({ list, unknown, from, to, offset, onLeave }: { list: Done[]; unknown: Item[]; from: string; to: string; offset: string; onLeave: () => void }) {
  const t = useT(strings);
  const projects = useNamed("project");
  const navigate = useNavigate();
  const peek = usePeek();
  const groups = byProject(list);
  const ids = groups.flatMap(([, ds]) => ds.map((d) => d.item.id));
  const path = (id: string) => "/items/" + encodeURIComponent(id);
  const cursor = useListKeys({
    ids,
    onOpen: (id) => (onLeave(), navigate(path(id))),
    onPeek: (id) => (peek.enabled ? (peek.id === id ? peek.close() : peek.open(id)) : (onLeave(), navigate(path(id)))),
    onMove: (id) => peek.id && peek.open(id),
    onEscape: () => !!peek.id && (peek.close(), true),
  });
  const name = (pid: string) => (pid ? projects.find((p) => p.id === pid)?.name ?? "" : t.noProject);
  const when = (d: Done) => {
    const time = hostParts(d.at, offset).time;
    // 迁移来的只有完成那天，时刻记作当天 00:00:00，不写这个假时刻。
    return t.doneAt(d.day, t.weekdays[(new Date(d.day + "T00:00:00Z").getUTCDay() + 6) % 7], time === "00:00:00" ? null : time.slice(0, 5));
  };
  return (
    <section id="done" className="cal-done" aria-label={t.doneTitle}>
      <h2>{t.doneTitle} <span className="count-n">{t.doneRange(from, to, list.length)}</span></h2>
      {!list.length ? (
        <EmptyState title={t.doneEmpty} />
      ) : (
        groups.map(([pid, ds]) => (
          <section key={pid} aria-label={name(pid)}>
            <Disclosure head defaultOpen persistKey={"calendar.done." + (pid || "-")}
              summary={<h3>{pid ? <Link to={"/projects/" + encodeURIComponent(pid)}>{name(pid)}</Link> : name(pid)} <span className="count-n">{ds.length}</span></h3>}>
              <ul className="rows">
                {ds.map((d) => (
                  <li key={d.item.id} data-item={d.item.id} data-cursor={cursor === d.item.id || undefined} data-peeked={peek.id === d.item.id || undefined} className="trow">
                    <div className="act-row trow-line">
                      <Link className="trow-title" to={path(d.item.id)}
                        onClick={(e) => { if (e.shiftKey && peek.enabled) { e.preventDefault(); peek.open(d.item.id); } else onLeave(); }}>{d.item.title}</Link>
                      <span className="sub reasons">{when(d)}{d.item.kind === "delegation" && <> · <Val k="itemKind" id="delegation" /></>}</span>
                    </div>
                  </li>
                ))}
              </ul>
            </Disclosure>
          </section>
        ))
      )}
      {unknown.length > 0 && (
        <Disclosure head aria-label={t.unknownTitle} persistKey="calendar.done.unknown" summary={<h3>{t.unknownTitle} <span className="count-n">{unknown.length}</span></h3>}>
          <p className="sub">{t.unknownNote(unknown.length)}</p>
          <ul className="rows">{unknown.map((i) => <li key={i.id} className="act-row"><div><Link to={path(i.id)} onClick={onLeave}>{i.title}</Link></div></li>)}</ul>
        </Disclosure>
      )}
      {peek.id && (
        <PeekPanel key="peek" id={peek.id} ids={ids} href={path(peek.id)} title={list.find((d) => d.item.id === peek.id)?.item.title ?? ""} onOpen={peek.open} onClose={peek.close}>
          <ItemDetail key={peek.id} embedded={peek.id} />
        </PeekPanel>
      )}
    </section>
  );
}
