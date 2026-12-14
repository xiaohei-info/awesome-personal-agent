import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "./App";
import { ApiError, createClient } from "./api";
import { collectFeatures, features as registered, type Feature } from "./registry";
import { useSession } from "./session";

// 测试边界替身：按 api/core 的契约（/v1/auth/login、/v1/auth/logout、会话 Cookie + X-CSRF-Token）应答。
function fakeServer() {
  const calls: { method: string; path: string; csrf: string | null }[] = [];
  let sessionValid = false;
  const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  const unauth = () => json(401, { code: "unauthenticated", why: "credential is missing, unknown, revoked or expired", next: "obtain a valid credential in Web" });
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const csrf = (init.headers as Record<string, string> | undefined)?.["X-CSRF-Token"] ?? null;
    calls.push({ method, path: url, csrf });
    if (url === "/v1/auth/login") {
      const pw = JSON.parse(init.body as string).password;
      if (pw !== "correct-horse") return unauth();
      sessionValid = true;
      return json(200, { csrf_token: "tok-1", expires_at: "2030-01-01T00:00:00Z" });
    }
    if (!sessionValid) return unauth();
    if (url === "/v1/auth/session") return json(200, { csrf_token: "tok-1" });
    if (url === "/v1/auth/logout") {
      if (csrf !== "tok-1") return json(403, { code: "permission_denied", why: "CSRF token is missing or wrong", next: "x" });
      sessionValid = false;
      return json(200, { ok: true });
    }
    // 统一检索：⌘K 的事项段只认 q 里带「登录」的那一件。
    if (url.startsWith("/v1/search?")) {
      const q = new URL(url, "http://x").searchParams.get("q") ?? "";
      return json(200, { hits: q.includes("登录") ? [{ type: "item", id: "itm_9", title: "修登录超时", project_name: "工作", phase: "open" }] : [], total: 0 });
    }
    return json(200, { projects: [] });
  }) as unknown as typeof fetch;
  return { impl, calls, setValid: () => (sessionValid = true) };
}

const feat = (id: string, title: string, order?: number): Feature => ({ id, title: { zh: title, en: title }, path: id, order, element: <h2>{title} 页面</h2> });
const FEATURES = [feat("decisions", "决策待办", 1), feat("items", "事项", 2)];

function mount(fetchImpl: typeof fetch, features = FEATURES, at = "/") {
  return render(
    <MemoryRouter initialEntries={[at]}>
      <App features={features} fetchImpl={fetchImpl} />
    </MemoryRouter>,
  );
}

async function signIn(pw: string) {
  await userEvent.type(await screen.findByLabelText("口令"), pw);
  await userEvent.click(screen.getByRole("button", { name: "登录" }));
}

beforeEach(() => sessionStorage.clear());

describe("登录与导航框架", () => {
  it("口令错误：显示服务端原因并留在登录页", async () => {
    mount(fakeServer().impl);
    await signIn("wrong-pass");
    expect(await screen.findByRole("alert")).toHaveTextContent("credential is missing");
    expect(screen.queryByRole("navigation")).not.toBeInTheDocument();
  });

  it("登录成功进入外壳：导航来自注册的页面，默认落到第一个页面", async () => {
    mount(fakeServer().impl);
    await screen.findByLabelText("口令");
    expect(document.title).toBe("登录 · APA");
    await signIn("correct-horse");
    const nav = await screen.findByRole("navigation", { name: "主导航" });
    expect(nav).toHaveTextContent("决策待办");
    expect(nav).toHaveTextContent("事项");
    expect(await screen.findByRole("heading", { name: "决策待办 页面" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("link", { name: "事项" }));
    expect(await screen.findByRole("heading", { name: "事项 页面" })).toBeInTheDocument();
    expect(document.title).toBe("事项 · APA");
    expect(sessionStorage.getItem("apa.csrf")).toBe("tok-1");
  });

  it("刷新后保持会话：csrf 与有效 Cookie 都在则直接进入外壳", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    mount(srv.impl);
    expect(await screen.findByRole("navigation", { name: "主导航" })).toBeInTheDocument();
    expect(srv.calls[0]).toMatchObject({ method: "GET", path: "/v1/auth/session" });
  });

  it("Cookie 已过期：探针 401 回登录页并清掉 csrf", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    mount(fakeServer().impl);
    expect(await screen.findByLabelText("口令")).toBeInTheDocument();
    expect(sessionStorage.getItem("apa.csrf")).toBeNull();
  });

  it("探针网络失败不冒充未登录：显示错误并可重试", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    let down = true;
    const impl = ((u: string, i: RequestInit) => (down ? Promise.reject(new TypeError("network down")) : srv.impl(u, i))) as typeof fetch;
    mount(impl);
    expect(await screen.findByRole("alert")).toHaveTextContent("network down");
    down = false;
    await userEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByRole("navigation", { name: "主导航" })).toBeInTheDocument();
  });

  it("退出登录带 CSRF 令牌，成功后回登录页", async () => {
    const srv = fakeServer();
    mount(srv.impl);
    await signIn("correct-horse");
    await userEvent.click(await screen.findByRole("button", { name: "退出登录" }));
    expect(await screen.findByLabelText("口令")).toBeInTheDocument();
    expect(srv.calls.find((c) => c.path === "/v1/auth/logout")?.csrf).toBe("tok-1");
    expect(sessionStorage.getItem("apa.csrf")).toBeNull();
  });

  it("未声明入口的页面各自成为一个入口，排在最后一组；入口上的数字取自注意力汇总：等你决定是红色，建议是灰色，为 0 不显示（界面设计 §5.1）", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
    const asked = { id: "i", title: "t", ask: { question: "q" } };
    const impl = ((u: string, i: RequestInit) =>
      u === "/v1/items?phase=needs_input" ? json({ items: [asked, asked, { ...asked, ask: { question: "q", resolution: {} } }] })
        : u === "/v1/revisions/pending" ? json({ pending: [{ revision: { id: "r1" }, material: { id: "m1", title: "设计" } }] })
          : u === "/v1/items?phase=proposed" ? json({ items: [{}, {}] })
            : srv.impl(u, i)) as typeof fetch;
    mount(impl, [
      { ...feat("decisions", "等你决定", 1), section: "decisions", badge: "decide" },
      { ...feat("proposals", "建议", 2), section: "proposals", badge: "proposals" },
      { ...feat("items", "事项", 3), count: () => Promise.reject(new Error("down")) },
    ]);
    const nav = await screen.findByRole("navigation", { name: "主导航" });
    expect(within(nav).getAllByRole("heading").map((h) => h.textContent)).toEqual(["处理", "自动化"]);
    // 两个还没答的问题 + 一处等你确认的文档修改；答过的不算
    const decide = await within(nav).findByRole("link", { name: "等你决定 3" });
    expect(decide.querySelector(".count")).not.toHaveClass("quiet");
    expect(within(nav).getByRole("link", { name: "建议 2" }).querySelector(".count")).toHaveClass("quiet");
    expect(within(nav).getByRole("link", { name: "事项" })).toBeInTheDocument();
  });

  it("⌘K / Ctrl+K 跳转面板：过滤、上下键选择、回车跳转，Esc 关闭并归还焦点", async () => {
    mount(fakeServer().impl);
    await signIn("correct-horse");
    await screen.findByRole("heading", { name: "决策待办 页面" });
    const jump = screen.getByRole("button", { name: "跳转到页面" });
    jump.focus();

    await userEvent.keyboard("{Control>}k{/Control}");
    const dialog = await screen.findByRole("dialog", { name: "跳转" });
    const input = within(dialog).getByRole("combobox", { name: "跳转到页面" });
    expect(input).toHaveFocus();
    const opts = within(dialog).getAllByRole("option");
    expect(opts.map((o) => o.textContent)).toEqual(["决策待办", "事项"]);
    expect(opts[0]).toHaveAttribute("aria-selected", "true");
    await userEvent.keyboard("{ArrowDown}");
    expect(within(dialog).getAllByRole("option")[1]).toHaveAttribute("aria-selected", "true");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(jump).toHaveFocus();

    await userEvent.click(jump);
    await userEvent.type(screen.getByRole("combobox", { name: "跳转到页面" }), "事项");
    // 一个页面，加最后一项「在事项里搜全部」
    expect(within(screen.getByRole("dialog")).getAllByRole("option").map((o) => o.textContent)).toEqual(["事项", "在事项里搜“事项”的全部结果"]);
    await userEvent.keyboard("{Enter}");
    expect(await screen.findByRole("heading", { name: "事项 页面" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("⌘K 的事项段：停手后检索事项，命中的词标出来，回车打开那件事；最后一项落到事项页的检索", async () => {
    const srv = fakeServer();
    mount(srv.impl);
    await signIn("correct-horse");
    await screen.findByRole("heading", { name: "决策待办 页面" });
    await userEvent.keyboard("{Control>}k{/Control}");
    await userEvent.type(screen.getByRole("combobox", { name: "跳转到页面" }), "登录");
    const dialog = screen.getByRole("dialog");
    await waitFor(() => expect(within(dialog).getAllByRole("option").map((o) => o.textContent)).toEqual(["修登录超时工作 · 进行中", "在事项里搜“登录”的全部结果"]));
    const hit = within(dialog).getAllByRole("option")[0];
    expect(hit.querySelector("mark")).toHaveTextContent("登录");
    expect(srv.calls.filter((c) => c.path.startsWith("/v1/search?")).map((c) => c.path)).toEqual(["/v1/search?q=%E7%99%BB%E5%BD%95&type=item&limit=8"]);
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(await screen.findByRole("heading", { name: "事项 页面" })).toBeInTheDocument();
  });

  it("没有注册页面时给出空状态而不是白屏", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    mount(srv.impl, []);
    expect(await screen.findByText("暂无可用页面")).toBeInTheDocument();
  });
});

// 真实注册的页面，只把内容换成标题与当前地址：验证入口、页签与旧地址，不依赖各页面的接口。
function Probe({ title }: { title: string }) {
  const { pathname, search, hash } = useLocation();
  return (
    <main>
      <h2>{title} 页面</h2>
      <p data-testid="at">{pathname + search + hash}</p>
    </main>
  );
}
const REAL = registered.map((f) => ({ ...f, count: undefined, element: <Probe title={f.title.zh} /> }));

async function openAt(at: string) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  const srv = fakeServer();
  srv.setValid();
  mount(srv.impl, REAL, at);
  return screen.findByRole("navigation", { name: "主导航" });
}

describe("导航：入口、页签与旧地址（界面设计 §3.1）", () => {
  it("三组十一个入口，设置与诊断在底部；默认落到今天", async () => {
    const nav = await openAt("/");
    expect(within(nav).getAllByRole("heading").map((h) => h.textContent)).toEqual(["处理", "工作", "自动化"]);
    expect(within(nav).getAllByRole("link").map((a) => a.textContent)).toEqual([
      "今天", "等你决定", "建议", "事项", "项目", "流程", "正在跑", "消息来源", "定时安排", "执行者", "用量", "设置", "诊断",
    ]);
    expect(await screen.findByRole("heading", { name: "今天 页面" })).toBeInTheDocument();
  });

  // 旧地址一个不改：每个原页面仍在原地址，落到所属入口并高亮对应页签。
  const OLD: [string, string, string][] = [
    ["/today", "今天", "今天"], ["/briefs", "今天", "简报"], ["/unread", "今天", "今天"], ["/briefs/schedule", "定时安排", "定时安排"],
    ["/decisions", "等你决定", "等你决定"], ["/proposals", "建议", "建议"],
    ["/items", "事项", "事项"], ["/items/itm_1", "事项", "事项"], ["/pack-views", "事项", "事项"],
    ["/projects", "项目", "项目"], ["/materials", "项目", "材料"],
    ["/flows", "流程", "流程"], ["/flows/flw_1", "流程", "流程"],
    ["/agent-changes", "诊断", "操作记录"], ["/rule-changes", "诊断", "操作记录"], ["/runs", "诊断", "运行记录"], ["/runs/run_1", "诊断", "运行记录"],
    ["/running", "正在跑", "正在跑"], ["/executors/ex_1", "执行者", "执行者"],
    ["/sources", "消息来源", "来源"], ["/spot-check", "消息来源", "抽查"], ["/judgment", "消息来源", "筛选门槛"],
    ["/health", "诊断", "状态"], ["/audit", "诊断", "操作记录"], ["/usage", "用量", "总览"], ["/usage/delegated", "用量", "任务型 Agent"],
    ["/executors", "执行者", "执行者"], ["/delegation", "执行者", "委派"], ["/delegation#d-itm_1", "执行者", "委派"],
    ["/settings/channels", "设置", "提醒渠道"], ["/settings/outward-api", "设置", "对外接口"], ["/settings-exec", "设置", "Agent"],
    ["/settings/grants", "设置", "Agent"], ["/settings/agents", "设置", "Agent"], ["/settings-security", "设置", "登录与会话"], ["/purge", "设置", "永久删除"],
    ["/settings/general", "设置", "通用"], ["/settings/notify", "设置", "提醒与推送"], ["/settings/access", "设置", "Agent"], ["/settings/models", "设置", "模型"], ["/settings/note-vaults", "设置", "笔记库"], ["/settings/storage", "设置", "存储"],
  ];
  it.each(OLD)("%s → 入口「%s」页签「%s」", async (at, entry, tab) => {
    const nav = await openAt(at);
    expect(await screen.findByRole("heading", { name: tab + " 页面" })).toBeInTheDocument();
    expect(within(nav).getByRole("link", { name: entry })).toHaveAttribute("aria-current", "page");
    const tabs = screen.queryByRole("navigation", { name: entry + "页签" });
    if (tabs) expect(within(tabs).getByRole("link", { name: tab })).toHaveAttribute("aria-current", "page");
    else expect(entry).toBe(tab); // 只有一个页面的入口没有页签
  });

  it("简报抽检链接 /judgments/… 改写到消息来源 › 抽查，保留查询串", async () => {
    await openAt("/judgments/spot-check?judgment=jdg_1");
    expect(await screen.findByRole("heading", { name: "抽查 页面" })).toBeInTheDocument();
    expect(screen.getByTestId("at")).toHaveTextContent("/spot-check?judgment=jdg_1");
  });

  it("原「能力包视图」地址改写到事项，保留查询串", async () => {
    await openAt("/pack-views?view=brief/brief");
    expect(await screen.findByRole("heading", { name: "事项 页面" })).toBeInTheDocument();
    expect(screen.getByTestId("at")).toHaveTextContent("/items?view=brief/brief");
  });

  it("久未推进提醒的锚点保留", async () => {
    await openAt("/today#stale");
    expect(await screen.findByTestId("at")).toHaveTextContent("/today#stale");
  });


  it("动作链接照常可用；动作确认页不高亮任何入口", async () => {
    const nav = await openAt("/act/itm_1?do=done");
    expect(await screen.findByRole("heading", { name: "动作确认 页面" })).toBeInTheDocument();
    expect(within(nav).queryAllByRole("link").filter((a) => a.getAttribute("aria-current"))).toHaveLength(0);
  });

  it("窄屏：顶栏只有四个主路径和「更多」；抽屉列出其余入口，Esc 关闭并归还焦点，点链接跳转后关闭", async () => {
    const mm = window.matchMedia;
    window.matchMedia = ((q: string) => ({ matches: true, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
    try {
      const nav = await openAt("/today");
      expect(within(nav).getAllByRole("link").map((a) => a.textContent)).toEqual(["今天", "决定", "建议", "事项"]);
      const more = within(nav).getByRole("button", { name: "更多" });
      await userEvent.click(more);
      const sheet = screen.getByRole("dialog", { name: "全部页面" });
      expect(within(sheet).getAllByRole("link").map((a) => a.textContent)).toEqual(["项目", "流程", "正在跑", "消息来源", "定时安排", "执行者", "用量", "设置", "诊断"]);
      expect(within(sheet).getAllByRole("link")[0]).toHaveFocus();
      await userEvent.keyboard("{Escape}");
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(more).toHaveFocus();
      await userEvent.click(more);
      await userEvent.click(within(screen.getByRole("dialog")).getByRole("link", { name: "消息来源" }));
      expect(await screen.findByRole("heading", { name: "来源 页面" })).toBeInTheDocument();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    } finally {
      window.matchMedia = mm;
    }
  });
});

// 导航底部的状态灯：取自 GET /v1/health 的十三项信号；本人暂停了模型是中性的「模型已暂停」，不算要处理（§8.7）。
describe("状态灯（界面设计 §5.1）", () => {
  const ok = (id: string) => ({ id, ok: true, count: 0, next: "" });
  const IDS = ["source_failures", "outcall", "delivery_backlog", "chain_trips", "agentsmd_drift", "pack_rejections", "model_unavailable",
    "unjudged_backlog", "rule_fallbacks", "receipt_failures", "other_alerts", "stalled_delegations", "clock_lag"];
  const report = (over: Record<string, object>) => ({ healthy: true, signals: IDS.map((id) => ({ ...ok(id), ...over[id] })) });
  async function light(body: unknown) {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    const impl = ((u: string, i: RequestInit) =>
      u === "/v1/health" ? Promise.resolve(new Response(JSON.stringify(body), { status: 200 })) : srv.impl(u, i)) as typeof fetch;
    mount(impl, REAL, "/today");
    const nav = await screen.findByRole("navigation", { name: "主导航" });
    return within(nav);
  }

  it("一切正常：显示「运行正常」，点开是诊断 › 状态", async () => {
    const nav = await light(report({}));
    expect(await nav.findByRole("link", { name: "运行正常" })).toHaveAttribute("href", "/health");
  });

  it("模型已暂停：中性的「模型已暂停」；暂停期间积下的积压不算要处理", async () => {
    const nav = await light(report({
      model_unavailable: { detail: { judge: "paused", generate: "paused", endpoint: "", paused: true } },
      unjudged_backlog: { ok: false, count: 4, severity: "warning", detail: { models_paused: 4, model_unavailable: 0, outbound_unset: 0, undecided: 0, restored: 0, expired: 0, sources: [] } },
    }));
    const link = await nav.findByRole("link", { name: "模型已暂停" });
    expect(link.querySelector(".dot")).toHaveClass("paused");
  });

  it("有要处理的：按对象计数显示件数；暂停时其他积压照样算", async () => {
    const nav = await light(report({
      model_unavailable: { detail: { judge: "paused", generate: "paused", endpoint: "", paused: true } },
      unjudged_backlog: { ok: false, count: 5, severity: "warning", detail: { models_paused: 4, outbound_unset: 1, model_unavailable: 0, undecided: 0, restored: 0, expired: 0, sources: [] } },
      source_failures: { ok: false, count: 1, severity: "error", detail: [{ source: "mail", enabled: true, consecutive_failures: 3 }] },
    }));
    expect(await nav.findByRole("link", { name: "2 件要处理" })).toBeInTheDocument();
  });

  it("本人停用的来源只是仅供知晓：不亮灯，写「运行正常 · 1 条提示」（界面设计 §5.1）", async () => {
    const nav = await light(report({
      source_failures: { ok: false, count: 1, severity: "error", detail: [{ source: "mail", enabled: false, consecutive_failures: 0 }] },
    }));
    const link = await nav.findByRole("link", { name: "运行正常 · 1 条提示" });
    expect(link.querySelector(".dot")).toHaveClass("ok");
  });
});

describe("设置的分组（界面设计 §3.1）", () => {
  it("桌面：设置页左侧按 日常 / Agent 与模型 / 连接 / 数据与安全 分组列出，当前页高亮，永久删除排最后", async () => {
    await openAt("/settings/notify");
    const sub = await screen.findByRole("navigation", { name: "设置页签" });
    expect(within(sub).getAllByRole("heading").map((h) => h.textContent)).toEqual(["日常", "Agent 与模型", "连接", "数据与安全"]);
    expect(within(sub).getAllByRole("link").map((a) => a.textContent)).toEqual([
      "通用", "提醒与推送", "Agent", "模型", "自治约定", "来源处理", "给 Agent 的说明", "提醒渠道", "笔记库", "对外接口", "登录与会话", "存储", "永久删除",
    ]);
    expect(within(sub).getByRole("link", { name: "提醒与推送" })).toHaveAttribute("aria-current", "page");
  });

  it("窄屏：设置入口落到设置首页，按组列出各页；进到某页后有返回设置首页的链接", async () => {
    const mm = window.matchMedia;
    window.matchMedia = ((q: string) => ({ matches: true, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
    try {
      const nav = await openAt("/today");
      await userEvent.click(within(nav).getByRole("button", { name: "更多" }));
      await userEvent.click(within(screen.getByRole("dialog")).getByRole("link", { name: "设置" }));
      expect(await screen.findByRole("heading", { level: 1 })).toHaveTextContent("设置");
      expect(screen.getAllByRole("list").filter((l) => ["日常", "Agent 与模型", "连接", "数据与安全"].includes(l.getAttribute("aria-label") ?? ""))).toHaveLength(4);
      await userEvent.click(within(screen.getByRole("list", { name: "日常" })).getByRole("link", { name: /提醒与推送/ }));
      expect(await screen.findByRole("heading", { name: "提醒与推送 页面" })).toBeInTheDocument();
      await userEvent.click(screen.getByRole("link", { name: /‹ 设置/ }));
      expect(await screen.findByRole("list", { name: "数据与安全" })).toBeInTheDocument();
    } finally {
      window.matchMedia = mm;
    }
  });
});

describe("界面语言（界面设计 §10）", () => {
  it("设置 › 通用 选 English：导航与页面切到英文，记在本机，<html lang> 随之改变；选跟随浏览器则清掉记录", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    const srv = fakeServer();
    srv.setValid();
    const general = registered.filter((f) => f.id === "settings-general");
    mount(srv.impl, [...REAL.filter((f) => f.id !== "settings-general"), ...general], "/settings/general");
    await userEvent.click(await screen.findByRole("radio", { name: "English" }));
    const nav = await screen.findByRole("navigation", { name: "Main navigation" });
    expect(within(nav).getAllByRole("heading").map((h) => h.textContent)).toEqual(["Act", "Work", "Automate"]);
    expect(within(nav).getByRole("link", { name: "Settings" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("General");
    expect(localStorage.getItem("apa.lang")).toBe("en");
    expect(document.documentElement.lang).toBe("en");
    await userEvent.click(screen.getByRole("radio", { name: /Follow the browser/ }));
    expect(localStorage.getItem("apa.lang")).toBeNull();
  });

  it("登录页自带语言切换（未登录进不了设置）", async () => {
    mount(fakeServer().impl);
    await userEvent.click(await screen.findByRole("button", { name: /English/ }));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.getByLabelText("Password")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /中文/ }));
    expect(await screen.findByRole("heading", { name: "登录" })).toBeInTheDocument();
  });
});

describe("类型化 API 客户端", () => {
  it("写请求带 X-CSRF-Token，读请求不带", async () => {
    const srv = fakeServer();
    srv.setValid();
    const c = createClient({ fetch: srv.impl, getCsrf: () => "tok-1", onUnauthenticated: () => {} });
    await c.get("/items");
    await c.post("/items", { title: "x" });
    expect(srv.calls.map((x) => x.csrf)).toEqual([null, "tok-1"]);
  });

  it("会话中途失效（401）通知外壳；错误体保留 code/why/next", async () => {
    let dropped = 0;
    const c = createClient({ fetch: fakeServer().impl, getCsrf: () => null, onUnauthenticated: () => dropped++ });
    const err = (await c.get("/items").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 401, code: "unauthenticated" });
    expect(err.body.next).toContain("Web");
    expect(dropped).toBe(1);
  });

  it("登录口令错误的 401 不触发会话失效回调", async () => {
    let dropped = 0;
    const c = createClient({ fetch: fakeServer().impl, getCsrf: () => null, onUnauthenticated: () => dropped++ });
    await expect(c.login("bad")).rejects.toMatchObject({ status: 401 });
    expect(dropped).toBe(0);
  });

  it("非 JSON 错误响应（反向代理错误页）落到 internal 兜底", async () => {
    const impl = (async () => new Response("<html>bad gateway</html>", { status: 502 })) as unknown as typeof fetch;
    const c = createClient({ fetch: impl, getCsrf: () => null, onUnauthenticated: () => {} });
    await expect(c.get("/items")).rejects.toMatchObject({ status: 502, code: "internal" });
  });

  it("useSession 在 Provider 外使用直接报错", () => {
    function Bad() {
      useSession();
      return null;
    }
    expect(() => render(<Bad />)).toThrow("outside SessionProvider");
  });
});

describe("页面注册", () => {
  it("按 order、再按 id 排序，忽略没有 feature 导出的模块", () => {
    const got = collectFeatures({ a: { feature: feat("b", "B") }, b: { feature: feat("a", "A") }, c: {}, d: { feature: feat("z", "Z", 1) } });
    expect(got.map((f) => f.id)).toEqual(["z", "a", "b"]);
  });

  it("重复 id 在启动时报错", () => {
    expect(() => collectFeatures({ a: { feature: feat("x", "X") }, b: { feature: feat("x", "X2") } })).toThrow("duplicate feature id: x");
  });
});
