import { Fragment, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, Navigate, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { BackBar, COUNTS_EVENT } from "./page";
import { AttentionProvider, useAttention } from "./attention";
import { LEDGER_EVENT, RunningProvider, useRunning } from "./running";
import { FlowsProvider, useFlows } from "./flows";
import { DIAG, MOBILE, SETTINGS, SETTINGS_HOME, buildNav, featureAt, settingsGroups, type Entry, type Feature, type NavModel } from "./registry";
import { SettingsHome } from "./SettingsHome";
import { useLang, useT } from "./i18n";
import { common } from "./strings";
import { useSession } from "./session";
import { toggleTheme } from "./theme";
import type { Status } from "./status";
import { useLeaveGuard } from "./leave";
import { BrandMark, EmptyState, ErrorBoundary, Highlight, ShortcutSheet, Toaster, typing } from "./ui";
import { useLabel } from "./values";

const MOD = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl";
// 与 styles.css 的窄屏断点一致：窄屏只渲染手机顶栏，宽屏只渲染侧栏，DOM 里不重复出现同名链接。
const NARROW = "(max-width: 820px)";

export function useNarrow() {
  const [narrow, setNarrow] = useState(() => typeof window !== "undefined" && !!window.matchMedia?.(NARROW).matches);
  useEffect(() => {
    const mq = window.matchMedia?.(NARROW);
    if (!mq) return;
    const on = () => setNarrow(mq.matches);
    mq.addEventListener?.("change", on);
    return () => mq.removeEventListener?.("change", on);
  }, []);
  return narrow;
}

export function Shell(props: { features: Feature[] }) {
  const { api } = useSession();
  const lang = useLang();
  return (
    <AttentionProvider api={api} lang={lang}>
      <RunningProvider api={api}>
        <FlowsProvider api={api}>
          <ShellBody {...props} />
        </FlowsProvider>
      </RunningProvider>
    </AttentionProvider>
  );
}

function ShellBody({ features: all }: { features: Feature[] }) {
  const features = useMemo(() => all.filter((f) => !f.hidden), [all]); // 稳定引用：下面的 effect 依赖它
  const lang = useLang();
  const t = useT(common);
  const nav = useMemo(() => buildNav(features, lang), [features, lang]);
  const entryOf = useMemo(() => new Map(nav.entries.flatMap((e) => e.features.map((f) => [f.id, e] as const))), [nav]);
  const { api, logout } = useSession();
  const { pathname, hash } = useLocation();
  const narrow = useNarrow();
  const [error, setError] = useState<string | null>(null);
  const [counts, setCounts] = useState<Record<string, number>>({});
  const [jumping, setJumping] = useState(false);
  const [more, setMore] = useState(false);
  const [help, setHelp] = useState(false);
  const attention = useAttention();
  const { active: running } = useRunning();
  const { topLevelCount: flowCount } = useFlows();
  const status = attention?.status ?? null;
  useHashLanding(pathname, hash);
  useLeaveGuard(t.leaveUnsaved);

  useEffect(() => {
    const refresh = () =>
      features.forEach((f) =>
        f.count?.(api).then(
          (n) => setCounts((c) => ({ ...c, [f.id]: n })),
          () => setCounts((c) => ({ ...c, [f.id]: 0 })), // 取不到就不显示
        ),
      );
    // Tab counts (spot checks) come from inbound handling: re-read after a write here or when the event feed brings
    // new dispositions or judgments, not on every page switch.
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onLedger = (e: Event) => {
      const types = ((e as CustomEvent<string[]>).detail ?? []) as string[];
      if (!types.some((x) => x.startsWith("inbound.") || x.startsWith("judgment."))) return;
      clearTimeout(timer);
      timer = setTimeout(refresh, 1000);
    };
    refresh();
    window.addEventListener(COUNTS_EVENT, refresh);
    window.addEventListener(LEDGER_EVENT, onLedger);
    return () => {
      clearTimeout(timer);
      window.removeEventListener(COUNTS_EVENT, refresh);
      window.removeEventListener(LEDGER_EVENT, onLedger);
    };
  }, [api, features]);

  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setJumping((o) => !o);
      } else if (e.key === "?" && !e.metaKey && !e.ctrlKey && !typing(e.target)) {
        e.preventDefault();
        setHelp((o) => !o);
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  const atHome = pathname.replace(/^\/+|\/+$/g, "") === SETTINGS_HOME;
  const current = atHome ? undefined : featureAt(features, pathname);
  const here = atHome ? nav.settings : current && entryOf.get(current.id);
  const inSettings = !!here && here.id === SETTINGS;
  const pageTitle = here?.title;
  useEffect(() => {
    document.title = pageTitle ? `${pageTitle} · APA` : "APA";
  }, [pageTitle]);
  // 入口上的数字只取注意力汇总：等你决定是红色，建议是灰色；页签上的灰色数量（抽查）不上浮到入口（界面设计 §5.1）。
  const badgeOf = (fs: Feature[]): { n: number; quiet: boolean } => {
    const b = fs.find((f) => f.badge)?.badge;
    if (b === "running") return { n: running?.length ?? 0, quiet: true };
    if (b === "flows") return { n: flowCount, quiet: true };
    if (!b || !attention) return { n: 0, quiet: true };
    return b === "decide" ? { n: attention.decide, quiet: false } : { n: attention.proposals, quiet: true };
  };
  const signOut = () => logout().catch((e: Error) => setError(e.message));
  const entryLink = (e: Entry, label: string = e.title, onClick?: () => void) => (
    <NavItem to={narrow && e.id === SETTINGS ? SETTINGS_HOME : e.features[0].path} active={e === here} badge={badgeOf(e.features)} onClick={onClick} quiet={e.id === DIAG}>
      {label}
    </NavItem>
  );
  const bar = nav.entries.filter((e) => (MOBILE as string[]).includes(e.id));
  // 路由级错误边界：页面渲染出错只换掉内容区，导航与工具条照常；换页（地址变了）自动重置。
  const routes = (
    <ErrorBoundary page resetKey={pathname}>
      <AppRoutes all={all} nav={nav} entryOf={entryOf} noPages={t.noPages} />
    </ErrorBoundary>
  );

  return (
    <div className="shell">
      <nav aria-label={t.navLabel}>
        <div className="brand">
          <BrandMark />
          <div>
            <b>APA</b>
            <small>{t.brand}</small>
          </div>
        </div>
        {narrow ? (
          <>
            <ul>
              {bar.map((e) => (
                <li key={e.id}>{entryLink(e, e.short ?? e.title)}</li>
              ))}
            </ul>
            <button
              className={"more" + (here && !bar.includes(here) ? " active" : "")}
              aria-expanded={more}
              aria-haspopup="dialog"
              onClick={() => setMore(true)}
            >
              {status && <span className={"dot " + status.kind} aria-hidden="true" />}
              {t.more}
            </button>
          </>
        ) : (
          <>
            {nav.groups.map((g) => (
              <Fragment key={g.group}>
                <h2>{g.group}</h2>
                <ul>
                  {g.entries.map((e) => (
                    <li key={e.id}>{entryLink(e)}</li>
                  ))}
                </ul>
              </Fragment>
            ))}
            <div className="nav-foot">
              {status && <StatusLight status={status} />}
              <ul>
                {nav.settings && <li>{entryLink(nav.settings)}</li>}
                {nav.diag && <li>{entryLink(nav.diag)}</li>}
              </ul>
              <div>
                <button className="quiet" aria-label={t.themeLabel} onClick={toggleTheme}>
                  {t.theme}
                </button>
                <button className="quiet" onClick={signOut}>
                  {t.logout}
                </button>
              </div>
            </div>
          </>
        )}
        {error && <p role="alert">{error}</p>}
      </nav>
      <section>
        {/* 紧凑工具条（Multica 的页头栏）：入口名 › 页签，右侧 ⌘K。 */}
        <header className="toolbar">
          {here && <span className="crumb">{here.title}</span>}
          {here && here.features.length > 1 && !inSettings && (
            <>
              <span className="crumb-sep" aria-hidden="true">›</span>
              <Tabs entry={here} current={current} counts={counts} />
            </>
          )}
          <button className="jump" aria-label={t.jumpLabel} onClick={() => setJumping(true)}>
            <span>{t.jump}</span>
            <span aria-hidden="true">
              <kbd>{MOD}</kbd>
              <kbd>K</kbd>
            </span>
          </button>
        </header>
        <BackBar />
        {inSettings && narrow && !atHome && (
          <Link className="back" to={"/" + SETTINGS_HOME}>
            ‹ {here.title}
          </Link>
        )}
        {inSettings && !narrow ? (
          <div className="settings-layout">
            <SettingsNav entry={here} current={current} />
            <div>{routes}</div>
          </div>
        ) : (
          routes
        )}
      </section>
      {jumping && <Palette nav={nav} onClose={() => setJumping(false)} />}
      {help && <ShortcutSheet onClose={() => setHelp(false)} />}
      <Toaster />
      {more && (
        <More
          nav={nav}
          skip={bar}
          onClose={() => setMore(false)}
          link={(e) => entryLink(e, e.title, () => setMore(false))}
          status={status && <StatusLight status={status} onClick={() => setMore(false)} />}
          onLogout={signOut}
        />
      )}
    </div>
  );
}

function AppRoutes({ all, nav, entryOf, noPages }: { all: Feature[]; nav: NavModel; entryOf: Map<string, Entry>; noPages: string }) {
  return (
        <Routes>
          {nav.settings && <Route path={SETTINGS_HOME + "/*"} element={<SettingsHome entry={nav.settings} />} />}
          {all.map((f) => (
            <Route key={f.id} path={f.path + "/*"} element={f.element} />
          ))}
          {all.flatMap((f) => (f.aliases ?? []).map((a) => <Route key={f.id + ":" + a} path={a + "/*"} element={<Alias to={f.path} />} />))}
          <Route
            path="*"
            element={
              nav.entries.length ? (
                <Navigate to={"/" + nav.entries[0].features[0].path} replace />
              ) : (
                <main>
                  <EmptyState title={noPages} />
                </main>
              )
            }
          />
        </Routes>
  );
}

/**
 * 导航底部的状态灯（界面设计 §5.1）：只有「要你处理」的行亮灯并计数（按对象计）；只有仅供知晓的提示时不亮，写「运行正常 · n 条提示」；
 * 模型已暂停是中性的。点开是诊断 › 状态。
 */
function StatusLight({ status, onClick }: { status: Status; onClick?: () => void }) {
  const t = useT(common);
  const text = status.act.length ? t.statusNeeds(status.act.length) : status.paused ? t.statusPaused : status.info.length ? t.statusNotes(status.info.length) : t.statusOk;
  return (
    <Link to="/health" className={"status-light " + status.kind} onClick={onClick}>
      <span className={"dot " + status.kind} aria-hidden="true" />
      {text}
    </Link>
  );
}

function NavItem({ to, active, badge, onClick, quiet, children }: { to: string; active: boolean; badge: { n: number; quiet: boolean }; onClick?: () => void; quiet?: boolean; children: ReactNode }) {
  return (
    <Link to={"/" + to} className={[active ? "active" : "", quiet ? "quiet" : ""].join(" ").trim() || undefined} aria-current={active ? "page" : undefined} onClick={onClick}>
      {children}
      {badge.n > 0 && <span className={"count" + (badge.quiet ? " quiet" : "")}>{badge.n}</span>}
    </Link>
  );
}

/** 带锚点的落点：数据是异步读的，目标区块出现后再滚过去，并展开它所在的折叠区（界面设计 §3.3）。 */
function useHashLanding(pathname: string, hash: string) {
  useEffect(() => {
    if (!hash || hash.length < 2) return;
    const id = decodeURIComponent(hash.slice(1));
    let tries = 0;
    const timer = window.setInterval(() => {
      const el = document.getElementById(id);
      if (el) {
        for (let p = el.parentElement; p; p = p.parentElement) if (p instanceof HTMLDetailsElement) p.open = true;
        if (el instanceof HTMLDetailsElement) el.open = true;
        el.scrollIntoView?.({ block: "start" });
        el.classList.add("landed");
      }
      if (el || ++tries > 20) window.clearInterval(timer);
    }, 150);
    return () => window.clearInterval(timer);
  }, [pathname, hash]);
}

/** 入口内的页签：每个页签就是一个页面的原地址，旧链接直接落到对应页签。 */
function Tabs({ entry, current, counts }: { entry: Entry; current?: Feature; counts: Record<string, number> }) {
  const lang = useLang();
  const t = useT(common);
  const on = useRef<HTMLAnchorElement>(null);
  useEffect(() => {
    on.current?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  }, [current]);
  return (
    <nav className="tabs" aria-label={t.tabs(entry.title)}>
      {entry.features.map((f) => (
        <Link key={f.id} ref={f === current ? on : undefined} to={"/" + f.path} className={f === current ? "on" : undefined} aria-current={f === current ? "page" : undefined}>
          {f.title[lang]}
          {(counts[f.id] ?? 0) > 0 && <span className="count quiet">{counts[f.id]}</span>}
        </Link>
      ))}
    </nav>
  );
}

/** 设置的第二列（桌面）：按「日常 / agent / 系统」分组列出设置页，永久删除排最后并标红。 */
function SettingsNav({ entry, current }: { entry: Entry; current?: Feature }) {
  const lang = useLang();
  const t = useT(common);
  return (
    <nav className="settings-nav" aria-label={t.tabs(entry.title)}>
      {settingsGroups(entry, lang).map((g) => (
        <Fragment key={g.title}>
          <h2>{g.title}</h2>
          {g.features.map((f) => (
            <Link
              key={f.id}
              to={"/" + f.path}
              className={[f === current ? "on" : "", f.id === "purge" ? "danger" : ""].join(" ").trim() || undefined}
              aria-current={f === current ? "page" : undefined}
            >
              {f.title[lang]}
            </Link>
          ))}
        </Fragment>
      ))}
    </nav>
  );
}

/** 别名地址改写到页面的正式地址，保留查询串与锚点（如 /judgments/spot-check?judgment=…）。 */
function Alias({ to }: { to: string }) {
  const { search, hash } = useLocation();
  return <Navigate to={"/" + to + search + hash} replace />;
}

/** 手机上的"更多"：顶栏放不下的入口、设置、明暗与退出。模态，Esc 或点遮罩关闭，焦点留在抽屉里，关闭后回到打开前的位置。 */
function More({ nav, skip, onClose, link, status, onLogout }: {
  nav: NavModel;
  skip: Entry[];
  onClose: () => void;
  link: (e: Entry) => ReactNode;
  status: ReactNode;
  onLogout: () => void;
}) {
  const lang = useLang();
  const t = useT(common);
  const box = useRef<HTMLDivElement>(null);
  const back = useRef(document.activeElement as HTMLElement | null);
  useEffect(() => {
    box.current?.querySelector<HTMLElement>("a, button")?.focus();
    const prev = back.current;
    return () => prev?.focus?.();
  }, []);
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    } else if (e.key === "Tab") {
      const all = [...(box.current?.querySelectorAll<HTMLElement>("a, button") ?? [])];
      const [first, last] = [all[0], all[all.length - 1]];
      if (e.shiftKey ? document.activeElement === first : document.activeElement === last) {
        e.preventDefault();
        (e.shiftKey ? last : first)?.focus();
      }
    }
  };
  const foot = [nav.settings, nav.diag].flatMap((e) => e ?? []);
  const groups = [...nav.groups.map((g) => ({ group: g.group, entries: g.entries.filter((e) => !skip.includes(e)) })), { group: "", entries: foot }];
  return (
    <div className="sheet-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="sheet" role="dialog" aria-modal="true" aria-label={t.allPages} ref={box} onKeyDown={onKey}>
        {groups.map(
          (g) =>
            g.entries.length > 0 && (
              <Fragment key={g.group}>
                {g.group && <h2>{g.group}</h2>}
                <ul>
                  {g.entries.map((e) => (
                    <li key={e.id}>
                      {link(e)}
                      {e.features.length > 1 && e.features.length <= 3 && <small>{e.features.map((f) => f.title[lang]).join(" · ")}</small>}
                    </li>
                  ))}
                </ul>
              </Fragment>
            ),
        )}
        {status}
        <div className="sheet-foot">
          <button className="quiet" aria-label={t.themeLabel} onClick={toggleTheme}>
            {t.theme}
          </button>
          <button className="quiet" onClick={onLogout}>
            {t.logout}
          </button>
        </div>
      </div>
    </div>
  );
}

/** ⌘K / Ctrl+K 跳转面板：从注册的页面生成，输入过滤、上下键选择、回车跳转、Esc 关闭；关闭后焦点回到打开前的位置。 */
/** ⌘K 面板的一条事项命中（GET /search?type=item）。 */
interface ItemHit { id: string; title: string; project_name?: string; phase?: string; snippet?: string }

function Palette({ nav, onClose }: { nav: NavModel; onClose: () => void }) {
  const lang = useLang();
  const t = useT(common);
  const { api } = useSession();
  const navigate = useNavigate();
  const [q, setQ] = useState("");
  const [sel, setSel] = useState(0);
  const [hits, setHits] = useState<{ q: string; list: ItemHit[] } | null>(null);
  const back = useRef(document.activeElement as HTMLElement | null);
  useEffect(() => () => back.current?.focus?.(), []);

  const needle = q.trim().toLowerCase();
  // 事项段：停手 250ms 后检索，过时的响应丢掉（只认与当前输入一致的那次）。
  useEffect(() => {
    const query = q.trim();
    if (!query) return setHits(null);
    let live = true;
    const timer = setTimeout(() => {
      api.get<{ hits: ItemHit[] }>("/search?" + new URLSearchParams({ q: query, type: "item", limit: "8" }))
        .then((r) => live && setHits({ q: query, list: r.hits ?? [] }), () => live && setHits({ q: query, list: [] }));
    }, 250);
    return () => { live = false; clearTimeout(timer); };
  }, [api, q]);
  // 按导航顺序列出全部页面；小字是所在入口（与页面同名时不重复）。
  // 两种语言的页面名都能搜到，英文界面下输中文名也能跳转。
  const all = nav.entries.flatMap((e) => e.features.map((f) => ({ f, where: e.title === f.title[lang] ? "" : e.title })));
  const pages = all.filter(({ f, where }) => !needle || [f.title.zh, f.title.en, where, f.path].some((s) => s.toLowerCase().includes(needle)));
  const items = hits && hits.q === q.trim() ? hits.list : [];
  const searching = !!needle && (!hits || hits.q !== q.trim());
  // 一张列表两段：页面在前，事项在后；最后一项是「在事项里搜全部」，落到事项页的检索。
  type Opt = { key: string; go: () => void };
  const opts: Opt[] = [
    ...pages.map((x) => ({ key: "palette-" + x.f.id, go: () => navigate("/" + x.f.path) })),
    ...items.map((h) => ({ key: "palette-item-" + h.id, go: () => navigate("/items/" + encodeURIComponent(h.id)) })),
    ...(needle ? [{ key: "palette-all-items", go: () => navigate("/items?" + new URLSearchParams({ q: q.trim() })) }] : []),
  ];
  const at = Math.min(sel, Math.max(opts.length - 1, 0));
  const go = (o: Opt) => {
    onClose();
    o.go();
  };

  const onKey = (e: KeyboardEvent) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (opts.length) setSel((at + (e.key === "ArrowDown" ? 1 : opts.length - 1)) % opts.length);
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (opts[at]) go(opts[at]);
    } else if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    } else if (e.key === "Tab") {
      e.preventDefault(); // 面板是模态的，焦点留在输入框
    }
  };
  const label = useLabel();
  const opt = (n: number, children: ReactNode) => (
    <li key={opts[n].key} id={opts[n].key} role="option" aria-selected={n === at} onMouseEnter={() => setSel(n)} onClick={() => go(opts[n])}>{children}</li>
  );

  return (
    <div className="palette-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="palette" role="dialog" aria-modal="true" aria-label={t.jumpDialog}>
        <input
          autoFocus
          role="combobox"
          aria-label={t.jumpLabel}
          aria-expanded="true"
          aria-controls="palette-list"
          aria-activedescendant={opts[at]?.key}
          placeholder={t.jumpPlaceholder}
          value={q}
          onChange={(e) => {
            setQ(e.target.value);
            setSel(0);
          }}
          onKeyDown={onKey}
        />
        <ul id="palette-list" role="listbox" aria-label={t.jumpList}>
          {pages.length > 0 && needle && <li role="presentation" className="palette-head">{t.jumpList}</li>}
          {pages.map((x, n) => opt(n, <>{x.f.title[lang]}{x.where && <small> {x.where}</small>}</>))}
          {needle && <li role="presentation" className="palette-head">{t.jumpItems}{searching && <small> {t.jumpSearching}</small>}</li>}
          {items.map((h, i) => opt(pages.length + i, (
            <>
              <span className="palette-title"><Highlight text={h.title} q={q} /></span>
              <small>{[h.project_name, h.phase && label("phase", h.phase)].filter(Boolean).join(" · ")}</small>
            </>
          )))}
          {needle && opt(opts.length - 1, <span className="palette-title">{t.jumpAllItems(q.trim())}</span>)}
        </ul>
        {!needle && !pages.length && <p className="palette-empty">{t.jumpEmpty}</p>}
        <footer aria-hidden="true">
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> {t.jumpSelect}
          </span>
          <span>
            <kbd>↵</kbd> {t.jumpOpen}
          </span>
          <span>
            <kbd>Esc</kbd> {t.jumpClose}
          </span>
        </footer>
      </div>
    </div>
  );
}
