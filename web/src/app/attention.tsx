import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import type { ApiClient } from "./api";
import { COUNTS_EVENT } from "./page";
import { loadStatus, type Status } from "./status";
import type { DeclRec } from "./declaration";
import { LEDGER_EVENT } from "./running";

// 注意力汇总（界面设计 §5）：一处算出「等你决定、建议、系统要你处理、提醒」，导航角标、状态灯、今天页顶部都取它，数字永远一致。
// 每一项都是服务端的现状：本页不缓存事项状态做判断依据，换页面或页面里数据变了（COUNTS_EVENT）就重取。

/** 等你决定的问题：needs_input 且还没回答（与「等你决定」页同一个接口、同一个过滤）。 */
export interface Question {
  id: string;
  title: string;
  ask?: { resolution?: unknown };
}
/** 待确认的一行：Agent 的启动请求、文档修改。确认动作仍在权威位置完成，这里只是摘要加链接。 */
export interface Confirm {
  kind: "launch" | "revision";
  id: string;
  name: string;
  to: string;
  /** 启动请求：待确认的声明本身（声明名、命令、提交者、警示，declaration.tsx）。 */
  decl?: DeclRec;
}
/** 来源处理结论的一条（§9.3）：要你定指向建议（item），知道一下指向来源事件（event）；state 由服务端现算，页面不自己判。 */
export interface ReminderEntry {
  kind: "decide" | "notice";
  item?: string;
  event?: string;
  title: string;
  state?: "pending" | "accepted" | "dropped" | "converted";
}
/** 提醒：退回网页、还没确认的投递，扣除决策类、系统类与简报类（它们各在问题卡、状态页、简报页出现，不在这里再算）。 */
export interface Reminder {
  id: string;
  item: string;
  class: string;
  content: { title: string; summary?: string; web_url?: string; entries?: ReminderEntry[] };
  injections?: { injected_to_session: string; at: string }[];
  suppressed?: string;
}

/** 待验收：做完了等本人验收的事项（review），与问题、待确认同属「等你决定」的红色数字。 */
export interface Review {
  id: string;
  title: string;
  version: number;
}

/** GET /items?phase=needs_input as read for the summary: the For you to decide page shows it without reading it again. */
export interface NeedsInput { items: unknown[]; last_rejections?: Record<string, unknown>; askers?: Record<string, unknown> }

export interface Attention {
  /** The needs_input read itself; null when it could not be read. */
  needsInput: NeedsInput | null;
  questions: number;
  reviews: Review[];
  /** 还没回答的问题本身（今天页「要你处理」只列最前面几条的标题）。 */
  asks: Question[];
  confirms: Confirm[];
  /** 等你决定的红色数字：问题数、待确认与待验收的条数。 */
  decide: number;
  proposals: number;
  reminders: Reminder[];
  status: Status | null;
}

// 决策类随问题卡、系统类随状态页、简报类就是简报本身（在简报页），都不在「提醒」里再列一遍。
const OWN_CLASSES = new Set(["decision", "health", "brief"]);
const unanswered = (i: Question) => !!i.ask && !i.ask.resolution;

interface PendingRevision { revision: { id: string }; material: { id: string; title: string } }

/** 待确认的行：每一项取不到就当作没有，不影响其余几项。 */
export async function loadConfirms(api: ApiClient, lang: "zh" | "en"): Promise<Confirm[]> {
  const [decls, revs] = await Promise.all([
    api.get<{ declarations: DeclRec[] }>("/settings/declarations").then((r) => r.declarations ?? []).catch(() => [] as DeclRec[]),
    api.get<{ pending: PendingRevision[] }>("/revisions/pending").then((r) => r.pending ?? []).catch(() => [] as PendingRevision[]),
  ]);
  return [
    ...decls.map((d): Confirm => ({ kind: "launch", id: d.harness, name: d.declaration.name?.[lang] || d.harness, to: "/settings/agents/" + encodeURIComponent(d.harness) + "#connect", decl: d })),
    ...revs.map((p): Confirm => ({ kind: "revision", id: p.revision.id, name: p.material.title, to: "/materials?id=" + encodeURIComponent(p.material.id) })),
  ];
}

export async function loadAttention(api: ApiClient, lang: "zh" | "en"): Promise<Attention> {
  const [needsInput, confirms, proposals, reminders, status, reviews] = await Promise.all([
    // 每一项取不到（或形状不对）就当作没有，不拖累其余几项。
    api.get<NeedsInput>("/items?phase=needs_input").then((r) => (Array.isArray(r.items) ? r : null)).catch(() => null),
    loadConfirms(api, lang),
    api.get<{ items: unknown[] }>("/items?phase=proposed").then((r) => r.items.length).catch(() => 0),
    api.get<{ deliveries: Reminder[] }>("/deliveries/unread").then((r) => [...r.deliveries].reverse().filter((d) => !OWN_CLASSES.has(d.class))).catch(() => [] as Reminder[]),
    loadStatus(api),
    api.get<{ items: Review[] }>("/items?phase=review").then((r) => r.items ?? []).catch(() => [] as Review[]),
  ]);
  const asks = ((needsInput?.items ?? []) as Question[]).filter(unanswered);
  return { needsInput, questions: asks.length, asks, reviews, confirms, decide: asks.length + confirms.length + reviews.length, proposals, reminders, status };
}

const Ctx = createContext<Attention | null>(null);

// Registered event types (kernel/domain/event.go, Appendix B.4) that can change the summary: questions and decisions,
// proposals, reminders and confirmations (delegations, material revisions, rules), review, status. Prefixes match the
// registered names only; a prefix with no registered event never fires.
export const ATTENTION_EVENTS = [
  "item.", "decision.", "proposal.", "delegation.", "material.revision", "rule.", "health.", "source.failed", "inbound.capture_failed", "command.rejected", "run.finished",
];
/** Safety net for a missed event: re-read when the page becomes visible again and at most this often while it is. */
export const FALLBACK_REFRESH = 60_000;
const DEBOUNCE = 1000;

/** 外壳在最外层取一次，下面的导航、状态灯、今天页都读同一份。
 *  Re-read after a write on a page (COUNTS_EVENT) and when the event feed brings a change it shows, not on every
 *  page switch (which used to re-send all of its requests). */
export function AttentionProvider({ api, lang, children }: { api: ApiClient; lang: "zh" | "en"; children: ReactNode }) {
  const [a, setA] = useState<Attention | null>(null);
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const load = () => loadAttention(api, lang).then((x) => live && setA(x));
    const onLedger = (e: Event) => {
      const types = ((e as CustomEvent<string[]>).detail ?? []) as string[];
      if (!types.some((t) => ATTENTION_EVENTS.some((p) => t.startsWith(p)))) return;
      clearTimeout(timer);
      timer = setTimeout(load, DEBOUNCE);
    };
    load();
    const onVisible = () => document.visibilityState === "visible" && load();
    const poll = setInterval(onVisible, FALLBACK_REFRESH);
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener(COUNTS_EVENT, load);
    window.addEventListener(LEDGER_EVENT, onLedger);
    return () => {
      live = false;
      clearTimeout(timer);
      clearInterval(poll);
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener(COUNTS_EVENT, load);
      window.removeEventListener(LEDGER_EVENT, onLedger);
    };
  }, [api, lang]);
  return <Ctx.Provider value={a}>{children}</Ctx.Provider>;
}

/** 当前的注意力汇总；还没取到时为 null（不显示数字）。 */
export const useAttention = () => useContext(Ctx);

/** 页面里的数据变了（答完、处理完）：让汇总重取。 */
export const refreshCounts = () => window.dispatchEvent(new Event(COUNTS_EVENT));
