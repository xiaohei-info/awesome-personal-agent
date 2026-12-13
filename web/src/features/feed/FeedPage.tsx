import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { Link, useLocation } from "react-router-dom";
import { ErrorBoundary, LongText, Skeleton, EmptyState } from "../../app/ui";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { locale, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useLabel } from "../../app/values";
import { Card, TagInput, useDraft } from "../../app/policy-cards";
import { ScheduleCard } from "../briefs/ScheduleCard";
import type { Instance } from "../briefs/Routine";
import { ReminderScope, useReminderScope, useScopeReady } from "../settings-notify/Reminder";
import { current, targetOf } from "../settings-notify/reminders";
import type { Delivery } from "../settings-notify/matrix";
import { rstrings } from "../settings-notify/strings";
import { strings } from "./strings";

// 资讯页（§7.3 "Interests and the feed"，W30，决定 140）。形状对应：GET/POST /v1/instances（pack feed，日程 0 8 * * *）、
// GET /v1/packs（default_instruction）、GET /v1/items?kind=interest、GET /v1/items?kind=brief&origin_source=instance:<id>
// （资讯期刊：spec.batch、spec.checked、spec.sections[{interest,title,body,sources}]）、POST /v1/items、PATCH /v1/items/{id}、
// POST /v1/items/{id}/transition、GET/PUT /v1/settings/interests（发现开关与屏蔽话题，§9.3）、GET /v1/settings/source-pipeline（谁跑发现）。日程卡与简报卡同一张（执行者控件 runner=task、
// 允许跨机，结果与没出来两个单选同定时安排页），下面固定显示安全提示；资讯通知（feed_notice，§7.4）只在设置 › 提醒与推送改，
// 这里显示当前选择并链过去。
// 续期只到「现在 + 14 天」（整理事项）；更长期限与复活已停止的兴趣要本人做（替我拍板），本页由本人操作。
const PACK = "feed";
const DAILY = "0 8 * * *";
const LIFE_MS = 14 * 24 * 3600 * 1000;

interface Interest { id: string; title: string; phase: string; version?: number; spec?: { focus?: string; avoid?: string; expires_at?: string } }
interface Section { interest: string; title: string; body: string; sources?: string[] }
interface Edition { id: string; phase: string; created_at?: string; updated_at?: string; spec?: { sections?: Section[] } }
interface Article extends Section { edition: string; at?: string }

const day = (at?: string) => (at ? new Date(at).toLocaleDateString(locale()) : "");

// hostOf is the host a source link is shown by; a link that does not parse is shown as written.
function hostOf(u: string): string {
  try {
    return new URL(u).host || u;
  } catch {
    return u;
  }
}

export function FeedPage() {
  const { api } = useSession();
  const t = useT(strings);
  const label = useLabel();
  const [inst, setInst] = useState<Instance | null | undefined>(undefined);
  const [fallback, setFallback] = useState("");
  const [agentReady, setAgentReady] = useState(false);
  const [interests, setInterests] = useState<Interest[] | null>(null);
  const [articles, setArticles] = useState<Article[]>([]);
  const [only, setOnly] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [title, setTitle] = useState("");
  const [focus, setFocus] = useState("");
  const [avoid, setAvoid] = useState("");
  // Arriving from the reminders overview on one of the schedule's instance rows opens its card.
  const fromReminder = /^#reminder-instance(_failed)?:/.test(useLocation().hash);

  const load = useCallback(async () => {
    try {
      const [i, p, its] = await Promise.all([
        api.get<{ instances: Instance[]; agent_ready?: boolean }>("/instances"),
        api.get<{ packs: { name: string; default_instruction?: string }[] }>("/packs"),
        api.get<{ items: Interest[] }>("/items?kind=interest"),
      ]);
      const feed = i.instances.find((x) => x.pack === PACK) ?? null;
      setInst(feed);
      setAgentReady(!!i.agent_ready);
      setFallback(p.packs.find((x) => x.name === PACK)?.default_instruction ?? "");
      setInterests(its.items);
      if (feed) {
        const eds = await api.get<{ items: Edition[] }>(`/items?kind=brief&phase=done&origin_source=${encodeURIComponent(`instance:${feed.id}`)}`);
        setArticles(eds.items.flatMap((e) => (e.spec?.sections ?? []).map((s) => ({ ...s, edition: e.id, at: e.updated_at ?? e.created_at })))
          .sort((a, b) => (b.at ?? "").localeCompare(a.at ?? "")));
      }
      setError(null);
    } catch (e) {
      setError(e);
    }
  }, [api]);
  useEffect(() => { void load(); }, [load]);

  // act runs one write and reloads; it resolves to whether the write went through, so a caller keeps what the reader typed on failure.
  const act = async (f: () => Promise<unknown>): Promise<boolean> => {
    try {
      await f();
      await load();
      return true;
    } catch (e) {
      setError(e);
      return false;
    }
  };
  // The version the interest was read at, so a write over a stale read is refused instead of overwriting a newer edit.
  const ifMatch = (it: Interest) => (it.version === undefined ? undefined : { "If-Match": String(it.version) });
  const turnOn = () => act(() => api.post("/instances", { pack: PACK, params: { schedule: DAILY } }));
  const renew = (it: Interest) => act(() => api.patch(`/items/${encodeURIComponent(it.id)}`, { spec: { ...it.spec, expires_at: new Date(Date.now() + LIFE_MS - 60000).toISOString().replace(/\.\d+Z$/, "Z") } }));
  const move = (it: Interest, to: string, reason: string) => act(() => api.post(`/items/${encodeURIComponent(it.id)}/transition`, { to, reason }, ifMatch(it)));
  // Appends the reader's note to the interest's existing avoid list (never overwrites it) so a line read in an
  // article can narrow what that interest's research looks for next time.
  const appendAvoid = (it: Interest, note: string) => act(() => {
    const cur = (it.spec?.avoid ?? "").trim();
    return api.patch(`/items/${encodeURIComponent(it.id)}`, { spec: { ...it.spec, avoid: cur ? cur + "\n" + note : note } }, ifMatch(it));
  });
  async function add(e: FormEvent) {
    e.preventDefault();
    if (!title.trim()) return;
    await act(() => api.post("/items", { kind: "interest", phase: "open", title: title.trim(), spec: { ...(focus.trim() ? { focus: focus.trim() } : {}), ...(avoid.trim() ? { avoid: avoid.trim() } : {}) } }));
    setTitle(""); setFocus(""); setAvoid("");
  }

  const names = useMemo(() => Object.fromEntries((interests ?? []).map((i) => [i.id, i.title])), [interests]);
  const interestById = useMemo(() => Object.fromEntries((interests ?? []).map((i) => [i.id, i])), [interests]);
  if (inst === undefined || !interests) return <main>{error != null ? <ErrorNote error={error} /> : <Skeleton shape="card" label={t.loading} />}</main>;
  const shown = articles.filter((a) => !only || a.interest === only);
  const live = [...interests];
  const order = ["open", "proposed", "done", "dropped"];
  live.sort((a, b) => order.indexOf(a.phase) - order.indexOf(b.phase) || a.title.localeCompare(b.title));

  return (
    <main>
      <PageHead lede={t.lede}>{t.title}</PageHead>
      {error != null && <ErrorNote error={error} />}
      {inst ? (
        <ErrorBoundary>
          <ReminderScope instances={[inst]}>
            <ScheduleCard i={inst} fallback={fallback} agentReady={agentReady} open={fromReminder} noProjects onChange={setInst}
              note={<p className="sub" role="note">{t.safety}</p>} />
            <NoticeChoice />
          </ReminderScope>
        </ErrorBoundary>
      ) : (
        <EmptyState boxed title={t.off} note={<>{t.offNote}<br />{t.safety}</>} action={<button type="button" onClick={() => void turnOn()}>{t.turnOn}</button>} />
      )}
      <section aria-label={t.interests}>
        <h2>{t.interests}</h2>
        {!live.length && <p className="sub">{t.noInterests}</p>}
        <ul aria-label={t.interestList} className="rows">
          {live.map((it) => (
            <li key={it.id}>
              <span><Link to={`/items/${encodeURIComponent(it.id)}`}>{it.title}</Link> <span className="sub">· {label("phase", it.phase)}{it.phase === "open" && it.spec?.expires_at ? ` · ${t.expires(day(it.spec.expires_at))}` : ""}</span></span>
              <span className="actions">
                {it.phase === "open" && <><button type="button" onClick={() => void renew(it)}>{t.renew}</button> <button type="button" onClick={() => void move(it, "dropped", "stop following")}>{t.stop}</button></>}
                {(it.phase === "done" || it.phase === "dropped") && <button type="button" onClick={() => void move(it, "open", "follow again")}>{t.revive}</button>}
                {it.phase === "proposed" && <Link to="/proposals">{t.proposals}</Link>}
              </span>
            </li>
          ))}
        </ul>
        <form className="panel" aria-label={t.addInterest} onSubmit={(e) => void add(e)}>
          <label>{t.topic}<input value={title} onChange={(e) => setTitle(e.target.value)} required /></label>
          <label>{t.focus}<input value={focus} onChange={(e) => setFocus(e.target.value)} /></label>
          <label>{t.avoid}<input value={avoid} onChange={(e) => setAvoid(e.target.value)} /></label>
          <button type="submit">{t.add}</button>
        </form>
        <Interests />
      </section>
      <section aria-label={t.articles}>
        <h2>{t.articles}</h2>
        {articles.length > 0 && (
          <label>{t.filterBy}
            <select value={only} onChange={(e) => setOnly(e.target.value)}>
              <option value="">{t.allInterests}</option>
              {[...new Set(articles.map((a) => a.interest))].map((id) => <option key={id} value={id}>{names[id] ?? id}</option>)}
            </select>
          </label>
        )}
        {!shown.length && <p className="sub">{t.noArticles}</p>}
        <div aria-label={t.articleList}>
          {shown.map((a, k) => (
            <article key={`${a.edition}:${k}`} className="brief-body" aria-label={a.title}>
              <h3>{a.title}</h3>
              <p className="meta">{[names[a.interest] ?? a.interest, day(a.at)].filter(Boolean).join(" · ")}</p>
              <LongText source={a.body ?? ""} from={4} />
              {!!a.sources?.length && (
                <p className="sub">{t.sources}: {a.sources.map((u, n) => <span key={u}>{n > 0 && " · "}<a href={u} target="_blank" rel="noreferrer noopener">{hostOf(u)}</a></span>)}</p>
              )}
              <ArticleFeedback a={a} it={interestById[a.interest]} onAvoid={appendAvoid} onStop={(it) => move(it, "dropped", "feedback: stop following")} />
            </article>
          ))}
        </div>
      </section>
    </main>
  );
}

/** 资讯通知现在怎么送（只读）：唯一的编辑位置是设置 › 提醒与推送（§7.4）。取不到设置时不显示。 */
function NoticeChoice() {
  return useScopeReady() ? <NoticeChoiceLine /> : null;
}

function NoticeChoiceLine() {
  const t = useT(strings);
  const r = useT(rstrings);
  const { state, channels } = useReminderScope();
  const m = state.disturb.delivery as Delivery;
  const c = current(state, ROW);
  const user = targetOf(m, ROW, state.packs).user;
  const def = m.default_channel ? channels.plain[m.default_channel] ?? r.goneChannel : r.noDefault;
  const ch = user === "default" || user === "off" ? def : channels.plain[user] ?? r.goneChannel;
  const how = c === "phone" ? r.opts.phone(ch) : c === "both" ? r.opts.both(ch) : c === "off" ? r.opts.off(r.where.feed) : r.opts[c];
  return (
    <p className="sub" aria-label={t.notices} data-notice-choice={c}>
      {t.notices}: {how} · <Link to={"/settings/notify#reminder-" + ROW}>{t.changeNotices} ›</Link>
    </p>
  );
}

/** 资讯页每篇文章的就地反馈：少来这类（追加进该兴趣的 spec.avoid，不丢已有内容；提交成功才关表单，失败保留输入）、
 * 停止这个兴趣（转 dropped，仅 open 时可按）、去讨论（跳到该期刊事项的讨论视图，复用 Discussion.tsx 的 #discussion 锚点）。
 * 提交中禁用按钮防连点；找不到对应兴趣（已被删）时只隐藏依赖兴趣的两项，去讨论只依赖期刊事项，照常显示。 */
function ArticleFeedback({ a, it, onAvoid, onStop }: { a: Article; it?: Interest; onAvoid: (it: Interest, note: string) => Promise<boolean>; onStop: (it: Interest) => Promise<boolean> }) {
  const t = useT(strings);
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const run = async (f: () => Promise<boolean>) => {
    setBusy(true);
    try {
      return await f();
    } finally {
      setBusy(false);
    }
  };
  if (open && it) {
    return (
      <form className="actions" aria-label={t.lessOfThis} aria-busy={busy} onSubmit={async (e) => {
        e.preventDefault();
        if (busy || !text.trim()) return;
        if (await run(() => onAvoid(it, text.trim()))) {
          setOpen(false);
          setText("");
        }
      }}>
        <label>{t.lessOfThisHint}<input value={text} onChange={(e) => setText(e.target.value)} autoFocus /></label>
        <button type="submit" disabled={busy}>{t.sendFeedback}</button>
        <button type="button" disabled={busy} onClick={() => { setOpen(false); setText(""); }}>{t.cancel}</button>
      </form>
    );
  }
  return (
    <p className="actions">
      {it && <button type="button" disabled={busy} onClick={() => setOpen(true)}>{t.lessOfThis}</button>}
      {it?.phase === "open" && <button type="button" disabled={busy} onClick={() => void run(() => onStop(it))}>{t.stopInterest}</button>}
      <Link to={`/items/${encodeURIComponent(a.edition)}#discussion`}>{t.goToDiscussion}</Link>
    </p>
  );
}

const ROW = "feed_notice";

interface InterestsDoc { version: number; interests: { discover: boolean; blocked_topics: string[] } }

/** 发现开关与屏蔽话题（policy 段 interests，§9.3，改日常规则与提醒）：本页唯一的 interests 状态源，一份草稿整段 PUT。
 * 保存失败时草稿原样保留并显示失败原因；发现由来源处理的执行者运行（GET /settings/source-pipeline）。 */
function Interests() {
  const { api } = useSession();
  const [doc, setDoc] = useState<InterestsDoc | null>(null);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    api.get<InterestsDoc>("/settings/interests").then(setDoc, setError);
  }, [api]);
  if (error != null) return <ErrorNote error={error} />;
  return doc ? <InterestsCard doc={doc} onSaved={setDoc} /> : null;
}

function InterestsCard({ doc, onSaved }: { doc: InterestsDoc; onSaved: (d: InterestsDoc) => void }) {
  const { api } = useSession();
  const t = useT(strings);
  const [draft, setDraft, dirty] = useDraft(doc.interests, () => doc.interests);
  const [executor, setExecutor] = useState<string | null>(null);
  useEffect(() => {
    api.get<{ source_pipeline: { executor?: string } }>("/settings/source-pipeline").then((r) => setExecutor(r.source_pipeline.executor ?? ""), () => setExecutor(null));
  }, [api]);
  const save = async () => onSaved(await api.put<InterestsDoc>("/settings/interests", { interests: draft }));
  return (
    <Card title={t.discovery} hint={t.blockedHint} onSave={save} dirty={dirty}>
      <label>
        <input type="checkbox" checked={draft.discover} onChange={(e) => setDraft({ ...draft, discover: e.target.checked })} /> {t.discover}
      </label>
      <p className="sub">
        {t.discoverNote} {executor !== null && <Link to="/settings/source-pipeline">{executor ? t.runBy(executor) : t.runByDaily}</Link>}
      </p>
      <TagInput label={t.blocked} values={draft.blocked_topics} onChange={(v) => setDraft({ ...draft, blocked_topics: v })} placeholder={t.blockedAdd} split={/[,，\n]+/} />
    </Card>
  );
}
