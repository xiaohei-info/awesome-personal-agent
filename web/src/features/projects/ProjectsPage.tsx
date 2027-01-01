import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Disclosure, EmptyState, Skeleton, StatusIcon, StatusLegend, statusOf } from "../../app/ui";
import { Link, Route, Routes, useLocation, useNavigate, useParams } from "react-router-dom";
import { useSession } from "../../app/session";
import { PageHead } from "../../app/page";
import { loadDone, type Done } from "../calendar/Done";
import { deadlineText, hostClock, isDeadlineOverdue, isPlanOverdue, useHostClock } from "../items/schedule";
import { ProjectMaterials } from "../materials-hosted/ProjectMaterials";
import type { Item } from "../items/ItemsPage";
import { ItemRow, useCircleDone } from "../items/ItemRow";
import { Board, LayoutSwitch, useLayout } from "../items/Board";
import { useT } from "../../app/i18n";
import { strings } from "./strings";
import { PROJECT_STATUS } from "../../app/ids";
import { Pick, Val } from "../../app/values";
import { ErrorNote } from "../../app/errors";
import { GuidelineCard } from "./GuidelineCard";
import { Automation } from "./Automation";

// 形状对应 GET/POST /v1/projects、GET/PATCH /v1/projects/{id}、POST /v1/projects/{id}/repos、PUT /v1/projects/{id}/notify-session、
// GET /v1/executors、PUT /v1/settings/projects/{id}/allowed-executors（附录 B.2；body 带 executors 与 match）。
// 校验、授权、事件都在服务端；本页只搬运输入并显示服务端的错误原因。
/** base：流程在这个仓库的基线分支；空为仓库默认分支（§6.5、§7.3）。 */
interface Repo { remote: string; base?: string; checkouts?: { host: string; path: string }[] }
export interface Project {
  id: string;
  name: string;
  intro?: string;
  tags?: string[];
  status: string;
  repos?: Repo[];
  allowed_executors: string[] | null;
  /** 按机器或宿主匹配的名单（§14.7）；与 allowed_executors 任一命中即允许。 */
  allowed_executor_match?: Match[];
  /** 系统角色标记（如 "inbox"）；外部不可写入（§6.5）。 */
  system_role?: string;
  /** Agent 提的自动推进草案（§6.5）；只用来提示，内容在自动推进栏读。 */
  automation_draft?: { id: string } | null;
  /** 收件会话：这个项目的通知送到哪个对话；空为默认对话（§7.4）。 */
  notify_session?: string;
}

const isInbox = (p: Project) => p.system_role === "inbox";

const splitTags = (s: string) => s.split(",").map((t) => t.trim()).filter(Boolean);

export function ProjectsPage() {
  return (
    <Routes>
      <Route index element={<ProjectList />} />
      <Route path=":id" element={<ProjectDetail />} />
    </Routes>
  );
}

function ProjectList() {
  const t = useT(strings);
  const { api } = useSession();
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [name, setName] = useState("");
  const [intro, setIntro] = useState("");
  const [tags, setTags] = useState("");

  const load = useCallback(
    () => api.get<{ projects: Project[] }>("/projects").then((r) => setProjects(r.projects), (e) => setError(e)),
    [api],
  );
  useEffect(() => void load(), [load]);
  // 每行靠右两个数：进行中几件、等你决定几件（等你决定大于 0 用醒目色）；取不到就不显示。
  const [items, setItems] = useState<Item[] | null>(null);
  useEffect(() => void api.get<{ items: Item[] }>("/items?fields=summary").then((r) => setItems(r.items), () => setItems(null)), [api]);
  const count = (pid: string, phase: string) => items?.filter((i) => i.project === pid && i.phase === phase).length ?? 0;

  // 新建项目：点开再填；建好直接进新项目的页面（界面设计 §6.2 第 5 条）。
  const [creating, setCreating] = useState(false);
  const navigate = useNavigate();
  const create = async (e: FormEvent) => {
    e.preventDefault();
    try {
      const p = await api.post<Project>("/projects", { name, intro, tags: splitTags(tags) });
      setError(null);
      navigate("/projects/" + encodeURIComponent(p.id));
    } catch (err) {
      setError(err);
    }
  };

  return (
    <main>
      <PageHead>{t.title}</PageHead>
      {error != null && <ErrorNote error={error} />}
      {projects && !projects.length && error == null && <EmptyState title={t.none} />}
      {!!projects?.length && (
        <ul aria-label={t.list} className="rows">
          {[...projects]
            .sort((a, b) => Number(isInbox(b)) - Number(isInbox(a)))
            .map((p) => (
              <li key={p.id} className="project-row">
                <Link className="trow-title" to={p.id}>{p.name}</Link>
                {isInbox(p) && <span className="badge plain">{t.builtin}</span>}
                {p.status !== "active" && <span className="badge plain"><Val k="projectStatus" id={p.status} /></span>}
                <span className="sub">{isInbox(p) ? t.inboxHint : p.intro}</span>
                <span className="sub reasons">
                  {p.tags?.length ? <span>{p.tags.map((t) => "#" + t).join(" ")}</span> : null}
                  {items && <span>{t.openN(count(p.id, "open"))}</span>}
                  {items && <span className={count(p.id, "needs_input") + count(p.id, "review") ? "bad" : undefined}>{t.decideN(count(p.id, "needs_input") + count(p.id, "review"))}</span>}
                </span>
              </li>
            ))}
        </ul>
      )}
      {creating ? (
        <form className="panel new-project" aria-label={t.create} onSubmit={create}>
          <label>{t.name} <input autoFocus value={name} onChange={(e) => setName(e.target.value)} /></label>
          <label>{t.intro} <input value={intro} onChange={(e) => setIntro(e.target.value)} /></label>
          <label>{t.tags} <input value={tags} onChange={(e) => setTags(e.target.value)} /></label>
          <div className="actions">
            <button type="submit">{t.createSubmit}</button>
            <button type="button" onClick={() => setCreating(false)}>{t.cancel}</button>
          </div>
        </form>
      ) : (
        <p><button type="button" onClick={() => setCreating(true)}>{t.newProject}</button></p>
      )}
    </main>
  );
}

function ProjectDetail() {
  const t = useT(strings);
  const { id = "" } = useParams();
  const { api } = useSession();
  const [p, setP] = useState<Project | null>(null);
  const [loadErr, setLoadErr] = useState<unknown>(null);

  const load = useCallback(
    () => api.get<Project>("/projects/" + encodeURIComponent(id)).then(setP),
    [api, id],
  );
  useEffect(() => {
    setP(null);
    setLoadErr(null);
    load().catch((e) => setLoadErr(e));
  }, [load]);

  if (loadErr != null) return <main><ErrorNote error={loadErr} /><Link to="/projects">{t.back}</Link></main>;
  if (!p) return <main><Skeleton shape="card" label={t.loading} /></main>;
  const inbox = isInbox(p);
  return (
    <main>
      <p className="backbar"><Link to="/projects">{t.back}</Link></p>
      <h1>{p.name} {inbox && <span className="badge">{t.builtin}</span>}</h1>
      {p.intro ? <p className="lede">{p.intro}</p> : inbox && <p className="lede">{t.inboxHint}</p>}
      {!inbox && p.automation_draft && (
        <p><span className="badge warn">{t.automation.draftBanner}</span> <Link to="#automation">{t.automation.review}</Link></p>
      )}
      <GuidelineCard key={p.id} p={p} />
      <ProjectItems id={p.id} />
      <ProjectMaterials project={p.id} />
      {/* 进项目是来看事的：名称、仓库、执行者这些设置低频，收在页底，仍是它们唯一的编辑处。 */}
      <Disclosure summary={<h2>{inbox ? t.inboxSettings : t.settings}</h2>} persistKey="project.settings">
        <EditForm key={p.id + p.name} p={p} onSaved={setP} />
        <NotifySession key={p.id + "/" + (p.notify_session ?? "")} p={p} onSaved={setP} />
        {!inbox && <Repos p={p} onChange={setP} />}
        <Executors p={p} onSaved={setP} />
        {!inbox && <Automation key={p.id + JSON.stringify(p.allowed_executors)} p={p} onDraftSettled={() => void load().catch(() => undefined)} />}
      </Disclosure>
    </main>
  );
}

// 每个写操作的错误显示在各自区块，成功后用服务端返回值覆盖本地状态。
function useAct() {
  const [error, setError] = useState<unknown>(null);
  const run = async (fn: () => Promise<void>) => {
    try {
      await fn();
      setError(null);
    } catch (e) {
      setError(e);
    }
  };
  return { error, run };
}

function EditForm({ p, onSaved }: { p: Project; onSaved: (p: Project) => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { error, run } = useAct();
  const [name, setName] = useState(p.name);
  const [intro, setIntro] = useState(p.intro ?? "");
  const [tags, setTags] = useState((p.tags ?? []).join(", "));
  const [status, setStatus] = useState(p.status);

  const inbox = isInbox(p);
  const save = (e: FormEvent) => {
    e.preventDefault();
    // 不带 allowed_executors：它只能经 settings 路由修改（§14.7）；内置 Inbox 保持 active 不改状态。
    const body = inbox ? { name, intro, tags: splitTags(tags) } : { name, intro, tags: splitTags(tags), status };
    return run(async () => onSaved(await api.patch<Project>("/projects/" + p.id, body)));
  };
  return (
    <form className="panel" onSubmit={save} aria-label={t.props}>
      <label>{t.name} <input value={name} onChange={(e) => setName(e.target.value)} /></label>
      <label>{t.intro} <input value={intro} onChange={(e) => setIntro(e.target.value)} /></label>
      <label>{t.tags} <input value={tags} onChange={(e) => setTags(e.target.value)} /></label>
      {inbox ? (
        <p className="sub">{t.inboxStatusLocked}</p>
      ) : (
        <label>
          {t.status}
          <Pick k="projectStatus" value={status} onChange={setStatus} ids={PROJECT_STATUS} />
        </label>
      )}
      <button type="submit">{t.saveProject}</button>
      {error != null && <ErrorNote error={error} />}
    </form>
  );
}

/** 收件会话（§7.4）：单独的命令与权限组（改日常规则与提醒），所以不并进项目属性表单。 */
function NotifySession({ p, onSaved }: { p: Project; onSaved: (p: Project) => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { error, run } = useAct();
  const [session, setSession] = useState(p.notify_session ?? "");
  const save = (e: FormEvent) => {
    e.preventDefault();
    return run(async () => onSaved(await api.put<Project>(`/projects/${p.id}/notify-session`, { session: session.trim() })));
  };
  return (
    <form className="panel" onSubmit={save} aria-label={t.notifySession}>
      <label>{t.notifySession} <input value={session} onChange={(e) => setSession(e.target.value)} maxLength={128} autoComplete="off" spellCheck={false} aria-describedby="notify-session-hint" /></label>
      <p className="sub" id="notify-session-hint">{t.notifySessionHint}</p>
      <button type="submit">{t.saveNotifySession}</button>
      {error != null && <ErrorNote error={error} />}
    </form>
  );
}

function Repos({ p, onChange }: { p: Project; onChange: (p: Project) => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { error, run } = useAct();
  const [remote, setRemote] = useState("");
  const op = (body: Record<string, string>) => run(async () => onChange(await api.post<Project>(`/projects/${p.id}/repos`, body)));

  return (
    <section aria-label={t.repos}>
      <h2>{t.repos}</h2>
      {error != null && <ErrorNote error={error} />}
      {!!p.repos?.length && (
        <ul className="rows">
          {p.repos.map((r) => <RepoRow key={r.remote} r={r} op={op} />)}
        </ul>
      )}
      <div className="actions">
        <label>{t.remote} <input value={remote} onChange={(e) => setRemote(e.target.value)} /></label>
        <button onClick={() => op({ op: "add_remote", remote }).then(() => setRemote(""))}>{t.addRepo}</button>
      </div>
    </section>
  );
}

function RepoRow({ r, op }: { r: Repo; op: (b: Record<string, string>) => Promise<void> }) {
  const t = useT(strings);
  const [host, setHost] = useState("");
  const [path, setPath] = useState("");
  const [base, setBase] = useState(r.base ?? "");
  return (
    <li>
      <code>{r.remote}</code>
      <button className="danger" onClick={() => op({ op: "remove_remote", remote: r.remote })}>{t.removeRepo}</button>
      <div className="actions">
        <label>{t.repoBase} <input value={base} onChange={(e) => setBase(e.target.value)} placeholder={t.repoBaseDefault} autoComplete="off" spellCheck={false} /></label>
        <button onClick={() => op({ op: "update_remote", remote: r.remote, base: base.trim() })}>{t.saveRepoBase}</button>
      </div>
      {!!r.checkouts?.length && (
        <ul className="plain">
          {r.checkouts.map((c) => (
            <li key={c.host + c.path}>
              <span>{c.host}:{c.path}</span>{" "}
              <button className="quiet" onClick={() => op({ op: "remove_checkout", remote: r.remote, host: c.host, path: c.path })}>{t.removeCheckout}</button>
            </li>
          ))}
        </ul>
      )}
      {/* 本机检出：主机名须等于该机的主机名（§6.5），平时由 agent 维护，收在高级里。 */}
      <details>
        <summary>{t.advancedCheckout}</summary>
        <div className="actions">
          <label>{t.host} <input value={host} onChange={(e) => setHost(e.target.value)} /></label>
          <label>{t.path} <input value={path} onChange={(e) => setPath(e.target.value)} /></label>
          <button onClick={() => op({ op: "set_checkout", remote: r.remote, host, path })}>{t.setCheckout}</button>
        </div>
      </details>
    </li>
  );
}

interface Executor { id: string; kind: string; host?: string; harness?: string; label?: string }
interface Match { host?: string; harness?: string }

function Executors({ p, onSaved }: { p: Project; onSaved: (p: Project) => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { error, run } = useAct();
  const [list, setList] = useState<Executor[] | null>(null);
  const match = p.allowed_executor_match ?? [];
  const [limited, setLimited] = useState(p.allowed_executors !== null || match.length > 0);
  const [sel, setSel] = useState<string[]>(p.allowed_executors ?? []);
  const [hosts, setHosts] = useState<string[]>(match.filter((m) => m.host && !m.harness).map((m) => m.host!));
  const [harnesses, setHarnesses] = useState<string[]>(match.filter((m) => m.harness && !m.host).map((m) => m.harness!));
  const both = match.filter((m) => m.host && m.harness); // 页面不新建这种组合，原样保留
  const [loadErr, setLoadErr] = useState<unknown>(null);

  useEffect(() => {
    api.get<{ executors: Executor[] }>("/executors").then((r) => setList(r.executors), (e) => setLoadErr(e));
  }, [api]);

  // 名单里已有但名录里没有的 id、机器、宿主也要显示，否则保存会悄悄丢掉它。
  const ids = [...new Set([...(list ?? []).map((e) => e.id), ...(p.allowed_executors ?? [])])];
  const allHosts = [...new Set([...(list ?? []).map((e) => e.host ?? ""), ...hosts].filter(Boolean))].sort();
  const allHarnesses = [...new Set([...(list ?? []).map((e) => e.harness ?? ""), ...harnesses].filter(Boolean))].sort();
  const byId = new Map((list ?? []).map((e) => [e.id, e]));
  const flip = (set: (f: (s: string[]) => string[]) => void, v: string) => set((s) => (s.includes(v) ? s.filter((x) => x !== v) : [...s, v]));
  const save = () =>
    run(async () => {
      const m: Match[] = limited ? [...hosts.map((host) => ({ host })), ...harnesses.map((harness) => ({ harness })), ...both] : [];
      await api.put(`/settings/projects/${p.id}/allowed-executors`, { executors: limited ? sel : null, match: m });
      onSaved(await api.get<Project>("/projects/" + p.id));
    });
  const group = (title: string, values: string[], picked: string[], set: (f: (s: string[]) => string[]) => void, show: (v: string) => ReactNode) =>
    values.length > 0 && (
      <fieldset className="plain">
        <legend>{title}</legend>
        <ul className="plain">
          {values.map((v) => (
            <li key={v}><label><input type="checkbox" checked={picked.includes(v)} onChange={() => flip(set, v)} />{show(v)}</label></li>
          ))}
        </ul>
      </fieldset>
    );

  return (
    <section aria-label={t.executors}>
      <h2>{t.executors}</h2>
      {loadErr != null && <ErrorNote error={loadErr} />}
      <div className="panel">
      <label><input type="radio" name="lim" checked={!limited} onChange={() => setLimited(false)} />{t.unlimited}</label>
      <label><input type="radio" name="lim" checked={limited} onChange={() => setLimited(true)} />{t.limited}</label>
      {limited && group(t.byHost, allHosts, hosts, setHosts, (v) => v)}
      {limited && group(t.byHarness, allHarnesses, harnesses, setHarnesses, (v) => v)}
      {limited && group(t.byExecutor, ids, sel, setSel, (id) => <ExecutorName e={byId.get(id) ?? { id, kind: "" }} />)}
      {limited && both.length > 0 && <p className="sub">{both.map((m) => `${m.harness} @ ${m.host}`).join(", ")}</p>}
      {limited && sel.length === 0 && hosts.length === 0 && harnesses.length === 0 && both.length === 0 && <p className="sub">{t.onlyYou}</p>}
      {limited && (hosts.length > 0 || harnesses.length > 0) && <p className="sub">{t.selfReported}</p>}
      <div><button className="primary" onClick={save}>{t.saveExecutors}</button></div>
      </div>
      {error != null && <ErrorNote error={error} />}
    </section>
  );
}

/** 执行者：显示名 · 种类 · 机器（机器由宿主自报，§6.17）。 */
function ExecutorName({ e }: { e: Executor }) {
  return (
    <>
      {e.label || e.id}
      {e.kind && <span className="sub"> · <Val k="executorKind" id={e.kind} /></span>}
      {e.host && <span className="sub"> · {e.host}</span>}
    </>
  );
}

// 项目里的事按阶段分组（界面设计 §9.13）：等你决定、待验收、进行中、在等在前；已完成默认收起，最近完成的在前。
// 建议不在这里处理，只给条数并指向建议页；不做了的不列。
const GROUPS = ["needs_input", "review", "open", "waiting"] as const;

function ProjectItems({ id }: { id: string }) {
  const t = useT(strings);
  const { api } = useSession();
  const { utc_offset: offset, today } = useHostClock(api);
  const [items, setItems] = useState<Item[] | null>(null);
  const [done, setDone] = useState<Done[]>([]);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    api.get<{ items: Item[] }>("/items?project=" + encodeURIComponent(id)).then((r) => setItems(r.items), (e) => setError(e));
    hostClock(api).then((c) => loadDone(api, c.utc_offset)).then((ds) => setDone(ds.filter((d) => d.item.project === id)), () => setDone([]));
  }, [api, id]);
  const proposed = items?.filter((i) => i.phase === "proposed").length ?? 0;
  const active = GROUPS.map((ph) => [ph, items?.filter((i) => i.phase === ph) ?? []] as const).filter(([, l]) => l.length);
  // 行上操作之后只换这一件；离开了这个阶段的照新阶段重新归组（都在前端，不重读整页）。
  const replace = (it: Item) => setItems((l) => l && l.map((x) => (x.id === it.id ? it : x)));
  const finish = useCircleDone(t.where, replace);
  const location = useLocation();
  const from = { from: location.pathname + location.search };
  const [layout] = useLayout("project");
  const row = (i: Item, meta?: ReactNode) => (
    <ItemRow key={i.id} item={i} where={t.where} to={"/items/" + encodeURIComponent(i.id)} state={from} meta={meta} onChange={replace} onDone={() => void finish(i)} />
  );
  const activeMeta = (i: Item) => (
    <>
      {i.planned_for && (isPlanOverdue(i, today)
        ? <span className="badge warn">{t.planOverdue(i.planned_for)}</span>
        : <span>{t.planned(i.planned_for)}</span>)}
      {i.deadline && isDeadlineOverdue(i) && <span className="badge bad">{t.dueOverdue(deadlineText(i.deadline, offset))}</span>}
    </>
  );
  // 看板（layout=board）把这几组横过来，项目页的卡片不再写项目名。
  if (layout === "board" && items)
    return (
      <section aria-label={t.items}>
        <LayoutSwitch scope="project" />
        <Board items={items} where={t.where} onChange={(it) => setItems((l) => l && l.map((x) => (x.id === it.id ? it : x)))} showProject={false} linkState={from} project={id} />
      </section>
    );
  return (
    <section aria-label={t.items}>
      {items && items.length > 0 && <LayoutSwitch scope="project" />}
      {error != null && <ErrorNote error={error} />}
      {!items && error == null && <Skeleton label={t.loading} n={3} />}
      {items && !items.length && <EmptyState title={t.noItems} />}
      {!!items?.length && !active.length && <p className="sub">{t.noActive}</p>}
      {active.length > 0 && <StatusLegend />}
      {active.map(([ph, l]) => (
        <section key={ph} aria-label={t.phaseGroup[ph]}>
          <Disclosure head defaultOpen persistKey={"project.group." + ph} summary={<h2 className="icon-line"><StatusIcon status={statusOf(ph)} label={false} />{t.phaseGroup[ph]} <span className="count-n">{l.length}</span></h2>}>
            <ul className="rows">{l.map((i) => row(i, activeMeta(i)))}</ul>
          </Disclosure>
        </section>
      ))}
      {proposed > 0 && <p className="sub">{t.proposed(proposed)} · <Link to={"/proposals?project=" + encodeURIComponent(id)}>{t.toProposals}</Link></p>}
      {done.length > 0 && (
        <Disclosure head summary={<h2>{t.doneGroup(done.length)}</h2>} persistKey="project.done">
          <ul className="rows">{done.map((d) => row(d.item, <span>{t.doneOn(d.day)}</span>))}</ul>
        </Disclosure>
      )}
    </section>
  );
}
