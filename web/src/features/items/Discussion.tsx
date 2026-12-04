import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from "react";
import { Link } from "react-router-dom";
import { locale, useT } from "../../app/i18n";
import { useNamed, useNames } from "../../app/names";
import type { ApiClient } from "../../app/api";
import { useSession } from "../../app/session";
import { ErrorNote } from "../../app/errors";
import { Clamp, LongText, Skeleton, StatusTag, statusOf as toStatus } from "../../app/ui";
import { commentAnchor, near, What, type RunRef, type TraceData, type TraceEntry } from "../trace/Trace";
import { ExecutorLink, ModelLine, SteerNote, type SteerOutcome } from "../executors/RunBits";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// 事项的讨论（主文档 §6.3、界面设计 §9.4）：按时间的一条流。发言（经过里 kind 为 progress 的行）是评论，作者分本人与各 Agent，
// 显示名取 Agent 的名字、不露凭据 id；回复按 reply_to 挂在被回复的那条下面（楼中楼）；决定、本事项自己的派活与交回、后续消息作为流里的小字行。
// 子事项的派出与开工交给子事项区看现状、历次记录在完整经过；子事项的交回已写成同一时刻的一条发言时也不再另起一行，
// 没有对应发言的交回（如本事项已结束）仍留在流里并写子事项现在的阶段。本事项自己的交回行带回执全文。发言取 GET /items/{id} 的 progress[]（全文、reply_to、只到日的导入条目），
// 流里的其余行取 GET /items/{id}/trace（与讨论流同一份合成、不分页截断），写入走 POST /items/{id}/comments。
// 回复一条 @ 了执行者、那次运行还在跑且能递话的发言时，输入框下有「同时递给正在跑的 …」（默认勾选）：勾着时这条回复走
// POST /runs/{run}/steer（同样记成这条讨论里的回复，并递给那次运行），递没递到在发言下写一次（§13.6）。

/** GET /items/{id} 的 progress[] 的一条：actor 是 owner 或凭据 id。 */
export interface Said { id: string; text: string; on?: string; reply_to?: string; actor: string; at: string; precision?: string }

const EVENTS = new Set(["decision", "delegated", "dispatched", "reported", "follow"]);

/** 讨论里 @ 的一个对象（GET /items/{id}/mentionable）：主会话与名录里的执行者，含不在 APA 主机上的；ok 为假时 reason 是类别码。 */
export interface Candidate { id: string; kind: "main" | "executor"; label?: string; host?: string; remote?: boolean; ok: boolean; reason?: string }
/** 一条发言 @ 的对象现在怎样（讨论流发言行的 args.mentions）。 */
export interface MentionState { target: string; kind: "executor" | "main"; state: string; item?: string; run?: string; steerable?: boolean }
/** 回复时可以递给的那次运行：执行者与运行 id。 */
interface SteerTo { run: string; target: string }
/** 一条发言作为递话的现状：递给谁、到哪一步（经过里 kind 为 run、args.state 为 steered 与送达结果的行）。 */
interface Steered { executor?: string; state: string }
const MAX_MENTIONS = 3;

interface Comment { p: Said; kids: Comment[] }

/** 发言与流里其余行：顶层按时间排，回复挂到被回复的那条下（找不到被回复的那条时当顶层）。 */
export function thread(said: Said[], entries: TraceEntry[], self?: string): (Comment | TraceEntry)[] {
  const byId = new Map(said.map((p): [string, Comment] => [p.id, { p, kids: [] }]));
  const spoken = new Set(said.map((p) => Date.parse(p.at)));
  const child = (e: TraceEntry) => !!e.item && e.item.id !== self;
  // 有人停下了一次运行也进流（谁停的、何时；事项保持原样，可重跑或改派）。
  const top: (Comment | TraceEntry)[] = entries.filter((e) => {
    if (e.kind === "run") return e.args?.state === "stopped";
    if (!EVENTS.has(e.kind) || e.mech) return false;
    if (!child(e)) return true;
    if (e.kind === "delegated" || e.kind === "dispatched") return false;
    // 子事项交回时内核同一时刻把回执写成本事项的一条发言（§7.5）：有那条就不再重复。
    return e.kind !== "reported" || !spoken.has(Date.parse(e.at));
  });
  for (const c of [...byId.values()].sort((a, b) => Date.parse(a.p.at) - Date.parse(b.p.at))) {
    const parent = c.p.reply_to ? byId.get(c.p.reply_to) : undefined;
    if (parent && parent !== c) parent.kids.push(c);
    else top.push(c);
  }
  // 同一时刻的发言排在它引出的派活行之前（@ 一条发言与它建出的子事项同一时刻落账）。
  const at = (x: Comment | TraceEntry) => Date.parse(isComment(x) ? x.p.at : x.at);
  return top.sort((a, b) => at(a) - at(b) || Number(!isComment(a)) - Number(!isComment(b)));
}
const isComment = (x: Comment | TraceEntry): x is Comment => "kids" in x;
const OWNER = "owner";

// trace, traceError: the item's trail when the page already read it (the item detail reads it once for the
// discussion and the full trail, and reads it again after a write; onPosted tells it). Left out, the discussion
// reads the trail itself. linked: summaries of related items the page has (their phases need no extra reads).
export function Discussion({ item, said, rev, onPosted, trace, traceError, linked }: { item: Item; said: Said[]; rev?: unknown; onPosted?: () => void; trace?: TraceData | null; traceError?: unknown; linked?: Item[] }) {
  const t = useT(strings);
  const { api } = useSession();
  const path = "/items/" + encodeURIComponent(item.id);
  const shared = trace !== undefined;
  const [own, setData] = useState<TraceData | null>(null);
  const [ownErr, setError] = useState<unknown>(null);
  const data = shared ? trace : own;
  const error = shared ? traceError ?? null : ownErr;
  const [phases, setPhases] = useState<Record<string, string>>({});
  const [replying, setReplying] = useState<string | null>(null);

  const load = useCallback(
    () => (shared ? Promise.resolve() : api.get<TraceData>(path + "/trace").then((d) => { setData(d); setError(null); }, setError)),
    [api, path, shared],
  );
  useEffect(() => { void load(); }, [load, rev]);
  const stream = data ? thread(said, data.entries, item.id) : [];
  // 流里留下的子事项行（没有对应发言的交回）写子事项现在的阶段：页面已有摘要的直接用，其余每个子事项取一次。
  const known = new Map((linked ?? []).map((i) => [i.id, i.phase]));
  const kidIds = [...new Set(stream.filter((x): x is TraceEntry => !isComment(x) && !!x.item && !x.item.gone && x.item.id !== item.id).map((e) => e.item!.id))]
    .filter((id) => !known.has(id)).join(",");
  useEffect(() => {
    const ids = kidIds ? kidIds.split(",") : [];
    if (!ids.length) return;
    let live = true;
    Promise.all(ids.map((id) => api.get<{ item: Item }>("/items/" + encodeURIComponent(id)).then((r) => [id, r.item.phase] as const, () => null)))
      .then((rs) => live && setPhases(Object.fromEntries(rs.filter((r): r is readonly [string, string] => !!r))));
    return () => { live = false; };
  }, [api, kidIds]);
  const phaseOf = (id: string) => known.get(id) ?? phases[id];

  /** 发一条（回复时带 reply_to，@ 了谁带 mentions）；成功后重读讨论并告诉详情（版本号变了）。返回是否写成；失败的原因交给输入框。 */
  const [steerOut, setSteerOut] = useState<SteerOutcome | null>(null);
  const post = async (text: string, replyTo?: string, mentions: string[] = [], steerRun?: string): Promise<boolean> => {
    if (steerRun) {
      const out = await api.post<SteerOutcome>("/runs/" + encodeURIComponent(steerRun) + "/steer", { text, ...(replyTo ? { reply_to: replyTo } : {}) });
      setSteerOut(out);
    } else {
      await api.post(path + "/comments", { text, ...(replyTo ? { reply_to: replyTo } : {}), ...(mentions.length ? { mentions } : {}) });
    }
    setReplying(null);
    await load();
    onPosted?.();
    return true;
  };

  if (!data) return error != null ? <ErrorNote error={error} /> : <Skeleton label={t.loading} n={3} />;
  // 每条发言 @ 的对象现在怎样：取经过里同一条发言（args.id）的 mentions。
  const states = new Map(data.entries.filter((e) => e.kind === "progress" && Array.isArray(e.args?.mentions)).map((e) => [String(e.args!.id), e.args!.mentions as MentionState[]]));
  // 运行写的发言：作者是那个执行者，旁边写这次回复用的模型与思考档。
  const runs = new Map(data.entries.filter((e) => e.kind === "progress" && e.run).map((e) => [String(e.args?.id), e.run!]));
  // 作为递话写下的发言：先是 steered（递给谁、sending 或 queued），之后的送达结果改写它的状态。
  const steered = new Map<string, Steered>();
  for (const e of data.entries) {
    if (e.kind !== "run" || !e.args?.comment) continue;
    const c = String(e.args.comment);
    if (e.args.state === "steered") steered.set(c, { executor: e.args.executor ? String(e.args.executor) : undefined, state: String(e.args.delivery ?? "sending") });
    else if (steered.has(c) && (e.args.state === "steer_delivered" || e.args.state === "steer_failed")) steered.get(c)!.state = e.args.state === "steer_delivered" ? "delivered" : "failed";
  }
  const ctx: Ctx = { itemId: item.id, states, runs, steered, replying, setReplying, post, steerOut };
  const n = said.length;
  return (
    <section aria-label={t.discussion} className="discussion" id="discussion">
      <h2>{t.discussion}{n > 0 && <span className="count-n"> {n}</span>}</h2>
      {error != null && <ErrorNote error={error} />}
      {stream.length === 0 && <p className="sub">{t.noDiscussion}</p>}
      <ol className="stream" aria-label={t.discussion}>
        {stream.map((x, i) => isComment(x)
          ? <CommentView key={x.p.id} c={x} ctx={ctx} />
          : <EventLine key={"e" + i} e={x} phase={x.item && phaseOf(x.item.id)} />)}
      </ol>
      <Composer itemId={item.id} onSubmit={(text, mentions) => post(text, undefined, mentions)} />
    </section>
  );
}

const RUN = "run:";
const runExecutors = new WeakMap<ApiClient, Map<string, Promise<{ executor?: string; agent_name?: string }>>>();

/** 运行凭据写的（actor 为 run:<运行>，执行者的回执与回复）：取运行快照里的执行者，按次缓存。 */
function useRunExecutor(actor?: string): { executor?: string; agent_name?: string } {
  const { api } = useSession();
  const [snap, setSnap] = useState<{ executor?: string; agent_name?: string }>({});
  const run = actor?.startsWith(RUN) ? actor.slice(RUN.length) : "";
  useEffect(() => {
    if (!run) return;
    let m = runExecutors.get(api);
    if (!m) runExecutors.set(api, (m = new Map()));
    let p = m.get(run);
    if (!p) {
      p = api.get<{ executor?: string; agent_name?: string }>("/runs/" + encodeURIComponent(run));
      p.catch(() => m!.delete(run));
      m.set(run, p);
    }
    let live = true;
    p.then((r) => live && setSnap(r), () => undefined);
    return () => { live = false; };
  }, [api, run]);
  return snap;
}

/** 作者的显示名：本人写「你」；钥匙写所属 Agent 的名字，运行凭据写那次运行的执行者（不露 id）。 */
function useAuthor(actor?: string): string {
  const t = useT(strings);
  const credential = useNames("credential");
  const executor = useNames("executor");
  const run = useRunExecutor(actor);
  if (actor === OWNER) return t.you;
  if (actor?.startsWith(RUN)) return (run.executor && executor(run.executor)) || run.agent_name || t.agentFallback;
  // 凭据还没归到哪个 Agent 时名单里只有它的 id：写「Agent」，不露 id（悬停在头像行上有全 id）。
  const n = actor ? credential(actor) : "";
  return n && n !== actor ? n : t.agentFallback;
}

function Author({ actor, run }: { actor?: string; run?: RunRef }) {
  const t = useT(strings);
  const name = useAuthor(actor);
  const owner = actor === OWNER;
  const shown = run?.name || name;
  return (
    <span className="author" title={owner ? undefined : actor}>
      <span className="avatar" data-kind={owner ? "owner" : "agent"} aria-hidden="true">{[...shown][0] ?? "?"}</span>
      <b>{run?.executor ? <ExecutorLink id={run.executor} name={shown} /> : shown}</b>
      {!owner && <span className="badge plain">{t.agentTag}</span>}
      {run && <ModelLine run={run} />}
    </span>
  );
}

// 只知道日期的导入条目只显示到日（§7.1）。
const stamp = (p: Said) => (p.precision === "day" ? new Date(p.at).toLocaleDateString(locale()) : near(p.at));

interface Ctx {
  itemId: string;
  states: Map<string, MentionState[]>;
  runs: Map<string, RunRef>;
  steered: Map<string, Steered>;
  replying: string | null;
  setReplying: (id: string | null) => void;
  post: (text: string, replyTo?: string, mentions?: string[], steerRun?: string) => Promise<boolean>;
  steerOut: SteerOutcome | null;
}

/** 顶层发言 @ 的执行者里，运行还在跑、能递话的第一个；它下面的回复都可以递给它。 */
const steerTarget = (ms?: MentionState[]): SteerTo | undefined => {
  const m = ms?.find((x) => x.kind === "executor" && x.state === "running" && x.steerable && x.run);
  return m ? { run: m.run!, target: m.target } : undefined;
};

function CommentView({ c, ctx, depth = 0, steerTo }: { c: Comment; ctx: Ctx; depth?: number; steerTo?: SteerTo }) {
  const t = useT(strings);
  const { itemId, states, runs, steered, replying, setReplying, post, steerOut } = ctx;
  const { p } = c;
  const author = useAuthor(p.actor);
  const targetName = useTargetName();
  const to = depth === 0 ? steerTarget(states.get(p.id)) : steerTo;
  const st = steered.get(p.id);
  return (
    <li className="comment" id={commentAnchor(p.id)} data-comment={p.id} data-depth={Math.min(depth, 2)}>
      <div className="comment-head">
        <Author actor={p.actor} run={runs.get(p.id)} />
        <time dateTime={p.at} title={p.precision === "day" ? undefined : new Date(p.at).toLocaleString(locale())}>{stamp(p)}</time>
        {p.on && <span className="sub">{t.pointsTo(p.on)}</span>}
      </div>
      <LongText className="comment-text" source={p.text} lines={6} />
      {states.get(p.id)?.length ? <Mentions list={states.get(p.id)!} /> : null}
      {st && <p className={"sub steer-badge" + (st.state === "failed" ? " bad" : "")} data-state={st.state}>{t.steerBadge(st.executor ? targetName(st.executor) : t.unnamedExecutor, t.steerState[st.state] ?? st.state)}</p>}
      {steerOut && steerOut.comment === p.id && !steerOut.delivered && !steerOut.queued && <SteerNote out={steerOut} />}
      <div className="comment-acts">
        <button type="button" className="quiet" aria-expanded={replying === p.id} onClick={() => setReplying(replying === p.id ? null : p.id)}>{t.reply}</button>
      </div>
      {replying === p.id && <Composer itemId={itemId} autoFocus label={t.replyTo(author)} steer={to && { name: targetName(to.target) }}
        onSubmit={(text, mentions, handOver) => post(text, p.id, mentions, handOver && to ? to.run : undefined)} onCancel={() => setReplying(null)} />}
      {c.kids.length > 0 && (
        <ol className="replies" aria-label={t.repliesOf(author)}>
          {c.kids.map((k) => <CommentView key={k.p.id} c={k} ctx={ctx} depth={depth + 1} steerTo={to} />)}
        </ol>
      )}
    </li>
  );
}

/** 流里的小字行：决定、派活、交回、后续消息；子事项的交回写它现在的阶段；本事项自己的交回带回执全文。 */
function EventLine({ e, phase }: { e: TraceEntry; phase?: string }) {
  const t = useT(strings);
  const who = e.who.kind === "agent" || e.run ? <Author actor={e.who.name} run={e.run} /> : e.who.kind === "owner" && e.kind === "run" ? <Author actor={OWNER} /> : null; // 停下运行的那一行写明是谁停的
  return (
    <li className="stream-event" data-kind={e.kind}>
      <span className="dot paused" aria-hidden="true" />
      {who}
      <Clamp lines={2} className="what"><What e={e} /></Clamp>
      {phase && <StatusTag status={toStatus(phase)} />}
      {e.args?.outcome === "blocked" && <span className="badge">{t.reportBlocked}</span>}
      <time dateTime={e.at} title={new Date(e.at).toLocaleString(locale())}>{near(e.at)}</time>
      {e.kind === "reported" && !e.item && typeof e.args?.text === "string" && <LongText className="comment-text report-text" source={e.args.text} lines={6} />}
    </li>
  );
}

/** @ 对象的显示名：主会话写「主 Agent」，执行者写名录里的名字（名字可以就是 id）；名录里没有也没给名字的写「未命名执行者」，全 id 只在悬停里。 */
function useTargetName() {
  const t = useT(strings);
  const known = new Map(useNamed("executor").map((x) => [x.id, x.name]));
  return (id: string, label?: string) => (id === "session:main" ? t.mainSession : label || known.get(id) || t.unnamedExecutor);
}

/** 一条发言 @ 了谁、各自现在怎样；建出了子事项的链过去。 */
function Mentions({ list }: { list: MentionState[] }) {
  const t = useT(strings);
  const name = useTargetName();
  return (
    <ul className="mention-states" aria-label={t.mentionStates}>
      {list.map((m) => {
        const text = <>@{name(m.target)} · {t.mentionState[m.state] ?? m.state}</>;
        return (
          <li key={m.target} className="badge" data-state={m.state} title={m.target}>
            {m.item ? <Link to={"/items/" + encodeURIComponent(m.item)}>{text}</Link> : text}
          </li>
        );
      })}
    </ul>
  );
}

/**
 * 写一条：多行输入，⌘/Ctrl+Enter 发送；发送失败保留输入并写原因。输入 @ 弹出候选（主会话与执行者，含别的机器上的），
 * ↑↓ 选、回车或 Tab 选中、Esc 关；选中的成为输入框上方的小标签，至多 3 个；叫不动的（在跑、不在名单……）置灰并写原因。
 */
function Composer({ itemId, onSubmit, onCancel, label, autoFocus, steer }: {
  itemId: string;
  /** handOver：勾着「同时递给正在跑的 …」且没有新 @ 任何人。 */
  onSubmit: (text: string, mentions: string[], handOver: boolean) => Promise<boolean>;
  onCancel?: () => void;
  label?: string;
  autoFocus?: boolean;
  /** 回复的这条讨论里有能递话的在跑运行：给出默认勾选的「同时递给」。 */
  steer?: { name: string };
}) {
  const t = useT(strings);
  const { api } = useSession();
  const name = useTargetName();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  const [picked, setPicked] = useState<Candidate[]>([]);
  const [cands, setCands] = useState<Candidate[] | null>(null);
  const [query, setQuery] = useState<{ at: number; q: string } | null>(null);
  const [sel, setSel] = useState(0);
  const [handOver, setHandOver] = useState(true);
  const box = useRef<HTMLTextAreaElement>(null);
  // 候选在第一次输入 @ 时取一次。
  useEffect(() => {
    if (!query || cands) return;
    api.get<{ candidates: Candidate[] }>("/items/" + encodeURIComponent(itemId) + "/mentionable").then((r) => setCands(r.candidates ?? []), () => setCands([]));
  }, [api, itemId, query, cands]);
  const shown = query && cands ? cands.filter((c) => !picked.some((p) => p.id === c.id) && (name(c.id, c.label) + " " + (c.host ?? "")).toLowerCase().includes(query.q.toLowerCase())) : [];
  const full = picked.length >= MAX_MENTIONS;

  /** 光标前是「@词」时进入候选；否则收起。 */
  const track = (v: string, caret: number) => {
    const m = /(^|\s)@([^\s@]*)$/.exec(v.slice(0, caret));
    setQuery(m ? { at: caret - m[2].length - 1, q: m[2] } : null);
    setSel(0);
  };
  const choose = (c: Candidate) => {
    if (!c.ok || full || !query) return;
    const caret = query.at + 1 + query.q.length;
    setText(text.slice(0, query.at) + text.slice(caret));
    setPicked([...picked, c]);
    setQuery(null);
    box.current?.focus();
  };
  const send = async () => {
    if (!text.trim() || busy) return;
    setBusy(true);
    setErr(null);
    try {
      if (await onSubmit(text.trim(), picked.map((p) => p.id), !!steer && handOver && picked.length === 0)) {
        setText("");
        setPicked([]);
      }
    } catch (e) {
      setErr(e);
    }
    setBusy(false);
  };
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (query && shown.length) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        setSel((sel + (e.key === "ArrowDown" ? 1 : shown.length - 1)) % shown.length);
        return;
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault();
        choose(shown[Math.min(sel, shown.length - 1)]);
        return;
      }
    }
    if (e.key === "Escape") {
      if (query) { e.preventDefault(); setQuery(null); return; }
      if (onCancel) { e.preventDefault(); onCancel(); }
    }
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); void send(); }
  };
  const listId = "mention-" + itemId + (label ? "-r" : "");
  // 候选多时弹层有最大高度、内部滚动：键盘移到的那项滚进可见区。
  useEffect(() => { if (query) document.getElementById(listId + "-" + sel)?.scrollIntoView?.({ block: "nearest" }); }, [query, sel, listId]);
  return (
    <form className="composer" aria-label={label ?? t.comment} onSubmit={(e) => { e.preventDefault(); void send(); }}>
      {picked.length > 0 && (
        <ul className="chips mention-picked" aria-label={t.mentioning}>
          {picked.map((p) => (
            <li key={p.id} className="badge plain" title={p.id}>
              @{name(p.id, p.label)}
              <button type="button" className="link" aria-label={t.unmention(name(p.id, p.label))} onClick={() => setPicked(picked.filter((x) => x.id !== p.id))}>✕</button>
            </li>
          ))}
        </ul>
      )}
      <div className="composer-box">
        <textarea ref={box} rows={2} aria-label={label ?? t.comment} placeholder={t.commentPlaceholder} value={text} autoFocus={autoFocus}
          role="combobox" aria-expanded={!!query} aria-controls={listId} aria-autocomplete="list"
          aria-activedescendant={query && shown[sel] ? listId + "-" + sel : undefined}
          onChange={(e) => { setText(e.target.value); track(e.target.value, e.target.selectionStart ?? e.target.value.length); }}
          onKeyDown={onKey} />
        {query && (
          <ul id={listId} role="listbox" className="menu-pop mention-pop" aria-label={t.mentionPick}>
            {cands === null && <li className="sub">{t.loading}</li>}
            {full && <li className="sub">{t.mentionFull(MAX_MENTIONS)}</li>}
            {cands !== null && !shown.length && !full && <li className="sub">{t.mentionNone}</li>}
            {!full && shown.map((c, i) => (
              <li key={c.id} id={listId + "-" + i} role="option" aria-selected={i === sel} aria-disabled={!c.ok || undefined} title={c.id}
                onMouseEnter={() => setSel(i)} onMouseDown={(e) => { e.preventDefault(); choose(c); }}>
                <span className="avatar" data-kind={c.kind === "main" ? "owner" : "agent"} aria-hidden="true">{[...name(c.id, c.label)][0]}</span>
                <span className="grow">{name(c.id, c.label)}</span>
                <small>{!c.ok ? t.mentionReason[c.reason ?? ""] ?? t.mentionUnavailable : c.remote ? t.remoteHost(c.host ?? "") : c.host}</small>
              </li>
            ))}
          </ul>
        )}
      </div>
      {err != null && <ErrorNote error={err} />}
      {steer && picked.length === 0 && (
        <label className="hand-over"><input type="checkbox" checked={handOver} onChange={(e) => setHandOver(e.target.checked)} /> {t.handOver(steer.name)}</label>
      )}
      <div className="actions">
        <span className="sub">{t.mentionHint}</span>
        {onCancel && <button type="button" onClick={onCancel}>{t.cancel}</button>}
        <button type="submit" className="primary" disabled={!text.trim() || busy}>{picked.length ? t.sendMention(picked.length) : t.send}</button>
      </div>
    </form>
  );
}
