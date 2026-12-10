import { withSession } from "../../app/test-session";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { feature as models } from "../settings-models/index";
import { backlogReason } from "./shared";
import { setChoice } from "../../app/i18n";

// 测试边界替身：按 api/sources 的契约应答（/sources、PATCH enabled、webhook 密钥、ingests、replay、
// 来源事件按 disposition 分页、拒收记录分页、转建议；错误体见附录 B.3）。业务规则在服务端，这里只复现它的可观察行为。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const err = (status: number, code: string, why: string) => json(status, { code, why, next: "fix the request" });

interface Src { source_type?: string; name: string; default_project?: string; outbound?: { local: string; external: string | null }; id: string; type: string; command?: string; schedule?: string; cursor?: string; enabled: boolean; stats?: Record<string, unknown>; handling_mode?: string }
interface Rj { run_id: string; line: number; reason: string; raw: string; at: string }
interface Ev { score?: number; id: string; type: string; subject?: string; occurred_at: string; disposition: string; queue?: string; queue_level?: string; item?: string; unjudged_reason?: string }

interface Models { judge?: boolean; paused?: boolean }
interface RuleState { key: string; pack: string; group: string; id: string; mode: string; class?: string }
function backend(o: { createItem?: boolean; projects?: { id: string; name: string }[]; sources?: Src[]; events?: Ev[]; rejects?: Rj[]; ingests?: any[]; webOnly?: boolean; restorable?: { source: string; id: string }[]; outboundFails?: boolean; backlog?: { count: number; outbound_unset?: number; rejudge_days?: number }; models?: Models; release?: { requeued: number; deferred: number }; rules?: RuleState[]; packs?: unknown[]; observed?: { seq: number; object: string; actor: string; at: string }[] } = {}) {
  const sources = o.sources ?? [];
  const events = o.events ?? [];
  const ingests = o.ingests ?? [];
  const rejects = o.rejects ?? [];
  let keyed = false;
  const restorable = o.restorable ?? [];
  const restoreKeys: (string | undefined)[] = [];
  const calls: { method: string; path: string; body?: any; csrf: string | null }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    calls.push({ method, path: url, body, csrf: (init.headers as Record<string, string> | undefined)?.["X-CSRF-Token"] ?? null });
    const u = new URL(url, "http://x");
    if (u.pathname === "/v1/projects") return json(200, { projects: o.projects ?? [] });
    // 规则（api/packs 的 GET /v1/rules、PATCH /v1/rules/{id}/mode、GET /v1/packs）与试运行记录（GET /v1/audit/events）
    if (u.pathname === "/v1/rules") return json(200, { rules: o.rules ?? [] });
    if (u.pathname === "/v1/packs") return json(200, { packs: o.packs ?? [] });
    const rm = u.pathname.match(/^\/v1\/rules\/([^/]+)\/mode$/);
    if (rm && method === "PATCH") {
      const r = (o.rules ?? []).find((x) => x.key === decodeURIComponent(rm[1]));
      if (!r) return err(404, "not_found", "no such rule");
      r.mode = body.mode;
      return json(200, r);
    }
    if (u.pathname === "/v1/audit/events") return json(200, { events: (o.observed ?? []).filter((e) => "rule:" + e.actor === u.searchParams.get("actor")) });
    if (u.pathname.startsWith("/v1/items/")) return json(200, { item: { id: u.pathname.slice("/v1/items/".length), title: "跟进报销审批" } });
    if (u.pathname === "/v1/health") {
      const b = o.backlog ?? { count: 0 };
      return json(200, { healthy: true, signals: [{ id: "unjudged_backlog", ok: b.count === 0, count: b.count, next: "", detail: { outbound_unset: b.outbound_unset ?? 0, rejudge_days: b.rejudge_days } }] });
    }
    if (u.pathname === "/v1/settings/model-endpoints") {
      const m = o.models ?? {};
      return json(200, { judge_endpoint: m.judge ? { url: "http://127.0.0.1:1/judge" } : null, models_paused: !!m.paused });
    }
    if (u.pathname === "/v1/source-events/rules" && method === "POST") return json(200, { attached: 1, disposed: 1, remaining: 3 });
    if (u.pathname === "/v1/source-events/score" && method === "POST") {
      if (o.models?.paused) return err(409, "models_paused", "models are paused");
      return json(200, { scored: 3, skipped: 0 });
    }
    if (u.pathname === "/v1/source-events/rejudge" && method === "POST") {
      if (o.models?.paused) return err(409, "models_paused", "models are paused");
      return json(200, o.release ?? { requeued: 3, deferred: 0 });
    }
    const pv = u.pathname.match(/^\/v1\/source-events\/([^/]+)\/outbound-preview$/);
    if (pv) {
      const e = events.find((x) => x.id === pv[1]);
      if (!e) return err(404, "not_found", "event not found");
      const tier = (material: string, link: string) => ({ event_type: e.type, subject: e.subject ?? "", sender: "someone@example.com", occurred_at: e.occurred_at, link, material });
      return json(200, { full: tier("full body " + e.id + " and the rest", "https://example.com/x/1"), excerpt: tier("full body " + e.id, "example.com"), meta: tier("", "example.com") });
    }
    if (u.pathname === "/v1/sources/declared-name") {
      // 替身的接入声明：只有 apple-pim-source 声明了名字（按 source_type 选），其余程序没有
      const cmd = u.searchParams.get("command") ?? "";
      if (!cmd.endsWith("apple-pim-source")) return json(200, { name: null });
      return json(200, { name: u.searchParams.get("source_type") === "calendar" ? { zh: "Apple 日历", en: "Apple Calendar" } : { zh: "Apple 邮件", en: "Apple Mail" } });
    }
    if (u.pathname === "/v1/sources" && method === "GET") return json(200, { sources, create_item_allowed: o.createItem ?? false });
    if (u.pathname === "/v1/sources" && method === "POST") {
      if (o.webOnly) return err(403, "web_only", "custom commands can only be registered in the Web UI");
      if (body.outbound) return err(403, "web_only", "outbound is not part of the source registration");
      sources.push({ id: body.id, name: body.name, type: body.type, command: body.command, schedule: body.schedule, enabled: true, outbound: { local: "full", external: null } });
      return json(201, sources[sources.length - 1]);
    }
    const ob = u.pathname.match(/^\/v1\/settings\/sources\/([^/]+)\/outbound$/);
    if (ob && method === "PUT") {
      if (o.outboundFails) return err(500, "internal", "store is unavailable");
      const s = sources.find((x) => x.id === ob[1]);
      if (!s) return err(404, "not_found", "source not found");
      s.outbound = { local: body.local, external: body.external };
      return json(200, s.outbound);
    }
    if (u.pathname === "/v1/source-events/restorable" && method === "GET") {
      const src = u.searchParams.get("source");
      if (new Date(u.searchParams.get("from")!) >= new Date(u.searchParams.get("to")!)) return err(400, "invalid_request", "from must be earlier than to");
      const hit = restorable.filter((r) => !src || r.source === src);
      const by = [...new Set(hit.map((r) => r.source))].map((x) => ({ source: x, count: hit.filter((r) => r.source === x).length }));
      return json(200, { matched: hit.length, sources: by });
    }
    if (u.pathname === "/v1/source-events/restore" && method === "POST") {
      restoreKeys.push((init.headers as Record<string, string>)["Idempotency-Key"]);
      const hit = restorable.splice(0).filter((r) => !body.source || r.source === body.source);
      return json(200, { restored: hit.length });
    }
    const p = u.pathname.match(/^\/v1\/sources\/([^/]+)(\/.*)?$/);
    if (p) {
      const s = sources.find((x) => x.id === decodeURIComponent(p[1]));
      if (!s) return err(404, "not_found", "source not found");
      if (!p[2] && method === "PATCH") {
        if ("enabled" in body) s.enabled = body.enabled;
        if ("default_project" in body) s.default_project = body.default_project;
        if ("handling_mode" in body) s.handling_mode = body.handling_mode;
        if ("name" in body) {
          if (sources.some((x) => x !== s && x.name.toLowerCase() === String(body.name).trim().toLowerCase())) return err(409, "conflict", "another source is already named " + body.name);
          s.name = String(body.name).trim();
        }
        return json(200, s);
      }
      if (p[2] === "/webhook" && method === "POST") {
        const rotated = keyed;
        keyed = true;
        return json(rotated ? 200 : 201, { secret: "apa_whk_SECRET123", url: "/ingest/" + s.id, rotated });
      }
      if (p[2] === "/ingests") return json(200, { ingests });
      if (p[2] === "/rejects") {
        const after = Number(u.searchParams.get("after") ?? 0);
        const list = u.searchParams.get("sort") === "recent" ? [...rejects].reverse() : rejects; // after 是偏移
        const page = list.slice(after, after + 2);
        return json(200, after + 2 < list.length ? { rejects: page, next_after: after + 2 } : { rejects: page });
      }
      if (p[2] === "/events") {
        const d = u.searchParams.get("disposition");
        const after = Number(u.searchParams.get("after") ?? 0);
        const all = events.filter((e) => d === null || d.split(",").includes(e.disposition));
        if (u.searchParams.get("sort") === "recent") all.reverse(); // 从新到旧，after 是偏移
        if (u.searchParams.get("sort") === "score") all.sort((a, b) => (b.score ?? -1) - (a.score ?? -1)); // 没有分数的排最后
        const size = d === null ? 500 : 2; // 预览按最近一页取全部事件；积压列表两条一页，好测分页
        const page = all.slice(after, after + size);
        return json(200, after + size < all.length ? { events: page, next_after: after + size } : { events: page });
      }
    }
    const rp = u.pathname.match(/^\/v1\/ingests\/([^/]+)\/replay$/);
    if (rp && method === "POST") {
      const g = ingests.find((x) => x.id === rp[1]);
      if (!g) return err(404, "not_found", "ingest not found");
      g.state = "replayed";
      return json(200, g);
    }
    const pr = u.pathname.match(/^\/v1\/source-events\/([^/]+)\/propose$/);
    if (pr && method === "POST") {
      const e = events.find((x) => x.id === pr[1]);
      if (!e) return err(404, "not_found", "event not found");
      if (e.disposition !== "unjudged" && e.disposition !== "digest" && e.disposition !== "reminded") return err(409, "conflict", `event is ${e.disposition}, not unjudged or digest`);
      e.disposition = "proposed";
      e.item = "item_" + e.id;
      return json(200, e);
    }
    const ig = u.pathname.match(/^\/v1\/source-events\/([^/]+)\/ignore$/);
    if (ig && method === "POST") {
      const e = events.find((x) => x.id === ig[1]);
      if (!e) return err(404, "not_found", "event not found");
      if (e.disposition !== "unjudged" && e.disposition !== "expired") return err(409, "conflict", `event is ${e.disposition}, not unjudged`);
      e.disposition = "ignored";
      return json(200, e);
    }
    if (u.pathname === "/v1/source-events/ignore" && method === "POST") {
      const backlog = events.filter((e) => e.disposition === "unjudged" || e.disposition === "expired");
      backlog.forEach((e) => (e.disposition = "ignored")); // 替身只有一个来源，按来源与全部等价
      return json(200, { ignored: backlog.length });
    }
    return err(404, "not_found", "no such route");
  }) as unknown as typeof fetch;
  return { impl, calls, events, sources, ingests, restoreKeys };
}

function mount(fetchImpl: typeof fetch, at = "/sources") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[at]}>
      <App features={[feature, models]} fetchImpl={withSession(fetchImpl)} />
    </MemoryRouter>,
  );
}

const hook: Src = { id: "src_hook", name: "仓库推送", type: "webhook", enabled: true };
const rss: Src = { id: "src_rss", name: "新闻订阅", type: "pull", schedule: "15m", cursor: "cur-42", enabled: true, stats: { consecutive_failures: 3, timeouts: 1, last_success_at: "2030-01-01T00:00:00Z", last_error: "boom" } };
const ev = (id: string, disposition = "unjudged"): Ev => ({ id, type: "issue.opened", subject: "subject-" + id, occurred_at: "2030-01-01T00:00:00Z", disposition });
const row = async (name: string) => within(await screen.findByRole("listitem", { name }));

beforeEach(() => {
  sessionStorage.clear();
  localStorage.removeItem("apa.backlog");
});
const details = async (name: string) => userEvent.click((await row(name)).getByRole("button", { name: "详情" }));
const openAdvanced = async (within_: ReturnType<typeof within> | typeof screen = screen) => {
  for (const s of within_.getAllByText("高级")) if (!(s.parentElement as HTMLDetailsElement).open) await userEvent.click(s);
};

describe("来源列表：类型、周期、状态与读取统计", () => {
  it("行上是类型、周期和一句状态；游标、最近成功、连续失败、超时和最近错误在详情的高级里", async () => {
    const b = backend({ sources: [rss] });
    mount(b.impl);
    const r = await row("新闻订阅");
    expect(r.getByText("定时拉取")).toBeInTheDocument();
    expect(r.getByText("每 15 分钟")).toBeInTheDocument();
    expect(r.getByText("连续 3 次没读到")).toBeInTheDocument();
    expect(r.getByText("读取失败")).toBeInTheDocument();
    expect(r.queryByText(/cur-42/)).not.toBeInTheDocument();
    await details("新闻订阅");
    const d = within(await screen.findByRole("region", { name: "来源 新闻订阅" }));
    await openAdvanced(d);
    expect(d.getByText(/读到 cur-42/)).toBeInTheDocument();
    expect(d.getByText(/连续失败 3 · 超时 1/)).toBeInTheDocument();
    expect(d.getByText(new RegExp("最近成功 " + new Date("2030-01-01T00:00:00Z").toLocaleString("zh-CN").replace(/[/:]/g, "."))))
      .toBeInTheDocument();
    expect(d.getByText(/最近错误 boom/)).toBeInTheDocument();
  });

  it("没有来源时显示空状态和下一步按钮", async () => {
    mount(backend().impl);
    expect(await screen.findByText("还没有来源")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "接入第一个来源" })).toBeInTheDocument();
  });

  it("启停：开关一拨就 PATCH enabled，带 CSRF，界面以服务端回读为准", async () => {
    const b = backend({ sources: [{ ...rss }] });
    mount(b.impl);
    // 启用是一个开关，即改即存
    const sw = within((await row("新闻订阅")).getByRole("group", { name: "操作 新闻订阅" })).getByRole("switch", { name: "启用 新闻订阅" });
    expect(sw).toBeChecked();
    await userEvent.click(sw);
    await waitFor(() => expect(b.calls.some((c) => c.method === "PATCH")).toBe(true));
    const patch = b.calls.find((c) => c.method === "PATCH")!;
    expect(patch.path).toBe("/v1/sources/src_rss");
    expect(patch.body).toEqual({ enabled: false });
    expect(patch.csrf).toBe("tok-1");
    expect(await (await row("新闻订阅")).findByText("已停用")).toBeInTheDocument();
    await userEvent.click((await row("新闻订阅")).getByRole("switch", { name: "启用 新闻订阅" }));
    await waitFor(async () => expect((await row("新闻订阅")).queryByText("已停用")).not.toBeInTheDocument());
  });
});

describe("读取失败", () => {
  it("来源列表读取失败：显示服务端原因，不显示空状态", async () => {
    mount((async (url: string) => (url === "/v1/projects" ? json(200, { projects: [] }) : err(500, "internal", "store is unavailable"))) as unknown as typeof fetch);
    expect((await screen.findAllByRole("alert"))[0]).toHaveTextContent("store is unavailable");
    expect(screen.queryByText("还没有来源")).not.toBeInTheDocument();
  });
});

describe("接收密钥与入站记录重放", () => {
  it("创建后只显示一次明文，带地址与复制；再次点击是更换并提示旧密钥短期可用；换来源后明文不残留", async () => {
    const b = backend({ sources: [hook, rss] });
    mount(b.impl);
    await details("仓库推送");
    await userEvent.click(await screen.findByRole("button", { name: "创建或更换密钥" }));
    expect(await screen.findByTestId("webhook-secret")).toHaveTextContent("apa_whk_SECRET123");
    expect(screen.getByText("/ingest/src_hook")).toBeInTheDocument();
    expect(screen.getByText(/已创建 · 只显示这一次/)).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "复制" })).toHaveLength(2);
    expect(b.calls.find((c) => c.path === "/v1/sources/src_hook/webhook")!.csrf).toBe("tok-1");
    await userEvent.click(screen.getByRole("button", { name: "创建或更换密钥" }));
    expect(await screen.findByText(/已更换，旧密钥短期内仍能用/)).toBeInTheDocument();
    await details("新闻订阅");
    expect(screen.queryByTestId("webhook-secret")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "创建或更换密钥" })).not.toBeInTheDocument();
  });

  it("入站记录在高级里：列出校验结果并可看原始内容；重放后状态以服务端为准", async () => {
    const b = backend({ sources: [hook], ingests: [{ id: "ing_1", received_at: "2030-01-01T00:00:00Z", state: "rejected", signed: false, events: 0, reason: "bad signature", body: "{\"a\":1}" }] });
    mount(b.impl);
    await details("仓库推送");
    await openAdvanced(within(await screen.findByRole("region", { name: "来源 仓库推送" })));
    const region = within(await screen.findByRole("region", { name: "入站记录" }));
    expect(await region.findByText(/bad signature/)).toBeInTheDocument();
    expect(region.getByText(/已拒收 · 未验签 · 产出 0 条/)).toBeInTheDocument();
    await userEvent.click(region.getByRole("button", { name: "查看" }));
    expect(screen.getByTestId("ingest-body-ing_1")).toHaveTextContent('{"a":1}');
    await userEvent.click(region.getByRole("button", { name: "重放" }));
    expect(await region.findByText("replayed")).toBeInTheDocument(); // 词表外的状态原样显示
    expect(b.calls.find((c) => c.path === "/v1/ingests/ing_1/replay")!.csrf).toBe("tok-1");
    expect(region.getByRole("status")).toHaveTextContent("已重放");
  });
});

describe("积压的消息（flow-triage-failure / ACT-TRI-02）", () => {
  it("只列未判定的；转为建议后该事件离开列表且服务端处置为 proposed", async () => {
    const b = backend({ sources: [rss], events: [ev("e1"), ev("e2", "ignored"), ev("e3")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    expect(await region.findByText(/subject-e1/)).toBeInTheDocument();
    expect(region.getByText(/subject-e3/)).toBeInTheDocument();
    expect(region.queryByText(/subject-e2/)).not.toBeInTheDocument();
    await userEvent.click(region.getAllByRole("button", { name: "转为建议" })[0]);
    await region.findByText(/subject-e3/);
    expect(region.queryByText(/subject-e1/)).not.toBeInTheDocument();
    expect(b.events.find((e) => e.id === "e1")).toMatchObject({ disposition: "proposed", item: "item_e1" });
    expect(b.calls.find((c) => c.method === "POST" && c.path === "/v1/source-events/e1/propose")!.csrf).toBe("tok-1");
  });

  it("分页用 next_after 加载更多", async () => {
    const b = backend({ sources: [rss, hook], events: [ev("e1"), ev("e2"), ev("e3")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-e1/);
    expect(region.queryByText(/subject-e3/)).not.toBeInTheDocument();
    await userEvent.click(region.getByRole("button", { name: "加载更多" }));
    expect(await region.findByText(/subject-e3/)).toBeInTheDocument();
    expect(b.calls.some((c) => c.path.includes("after=2"))).toBe(true);
    expect(region.queryByRole("button", { name: "加载更多" })).not.toBeInTheDocument();
  });

  it("转换被拒绝（事件已不是未判定）：显示服务端原因，不假装成功", async () => {
    const b = backend({ sources: [rss], events: [ev("e1")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-e1/);
    b.events[0].disposition = "ignored"; // 别处已处置
    await userEvent.click(region.getByRole("button", { name: "转为建议" }));
    expect(await region.findByRole("alert")).toHaveTextContent("event is ignored, not unjudged");
  });

  it("打过分时才出现按预估排序：请求带 sort=score，按服务端顺序显示预估值得看的百分比", async () => {
    const b = backend({ sources: [rss], events: [ev("e1"), { ...ev("e2"), score: 0.05 }, { ...ev("e3"), score: 0.9 }] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-e1/);
    expect(b.calls.some((c) => c.path.includes("sort=score"))).toBe(false);
    await userEvent.click(region.getByRole("checkbox", { name: "按预估值得看排序" }));
    await region.findByText("预估值得看 90%");
    expect(b.calls.some((c) => c.path.includes("sort=score"))).toBe(true);
    expect(region.getAllByText(/^subject-/).map((x) => x.textContent)).toEqual(["subject-e3", "subject-e2"]);
    expect(region.getByText("预估值得看 5%")).toBeInTheDocument();
  });

  it("没打过分时没有分数，也没有按预估排序", async () => {
    mount(backend({ sources: [rss], events: [ev("e1")] }).impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-e1/);
    expect(region.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(region.queryByText(/预估值得看/)).not.toBeInTheDocument();
  });

  it("可逐条忽略，也可两步确认后忽略本来源全部（含已过期的）", async () => {
    const b = backend({ sources: [rss], events: [ev("e1"), ev("e2"), ev("e3", "expired"), ev("e4")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-e1/);
    expect(region.queryByText(/unjudged|expired/)).not.toBeInTheDocument();
    await userEvent.click(within(region.getByRole("group", { name: "处理 e1" })).getByRole("button", { name: "忽略" }));
    await region.findByText("已过期");
    expect(b.events.find((e) => e.id === "e1")!.disposition).toBe("ignored");
    await userEvent.click(region.getByRole("button", { name: "忽略这个来源的全部积压" }));
    expect(b.calls.some((c) => c.path === "/v1/source-events/ignore")).toBe(false); // 第一次点击只展开确认
    await userEvent.click(region.getByRole("button", { name: "确认忽略这个来源的全部积压" }));
    expect(await region.findByText("没有积压的消息")).toBeInTheDocument();
    expect(b.calls.find((c) => c.path === "/v1/source-events/ignore")!.body).toEqual({ source: "src_rss" });
    expect(b.events.every((e) => e.disposition === "ignored")).toBe(true);
  });

  it("空状态", async () => {
    mount(backend({ sources: [rss] }).impl);
    await details("新闻订阅");
    expect(await screen.findByText("没有积压的消息")).toBeInTheDocument();
  });
});

describe("来源归到哪个项目、只进了简报的（§9.1、§9.3）", () => {
  it("默认项目：PATCH 只带 default_project，按名字选；选「不归项目」发空串清除", async () => {
    const b = backend({ sources: [{ ...rss }], projects: [{ id: "prj_home", name: "家务" }] });
    mount(b.impl);
    await details("新闻订阅");
    const pick = await screen.findByRole("combobox", { name: "归到哪个项目" });
    await screen.findByRole("option", { name: "家务" });
    await userEvent.selectOptions(pick, "prj_home");
    await waitFor(() => expect(b.calls.some((c) => c.method === "PATCH" && c.path === "/v1/sources/src_rss")).toBe(true));
    const patch = b.calls.filter((c) => c.method === "PATCH" && c.path === "/v1/sources/src_rss");
    expect(patch[0].body).toEqual({ default_project: "prj_home" });
    expect(patch[0].csrf).toBe("tok-1");
    await waitFor(() => expect(screen.getByRole("combobox", { name: "归到哪个项目" })).toHaveValue("prj_home"));
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "归到哪个项目" }), "");
    await waitFor(() => expect(b.calls.filter((c) => c.method === "PATCH").at(-1)!.body).toEqual({ default_project: "" }));
  });

  it("只进了简报的：只列 digest，可逐条转成建议，转后离开列表", async () => {
    const b = backend({ sources: [rss], events: [ev("d1", "digest"), ev("e1"), ev("d2", "digest")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "只进了简报的" }));
    expect(await region.findByText(/subject-d1/)).toBeInTheDocument();
    expect(region.getByText(/subject-d2/)).toBeInTheDocument();
    expect(region.queryByText(/subject-e1/)).not.toBeInTheDocument();
    expect(region.getAllByText(/subject-d/).map((n) => n.textContent)[0]).toMatch(/subject-d2/); // 最新在前
    expect(b.calls.some((c) => c.path === "/v1/sources/src_rss/events?disposition=digest&sort=recent")).toBe(true);
    // 知会条目链到该事件的原文与处理经过页（ACT-WRP-04）
    expect(region.getAllByRole("link", { name: "原文与处理经过" }).map((a) => a.getAttribute("href")).sort()).toEqual(["/sources/events/d1", "/sources/events/d2"]);
    await userEvent.click(within(region.getByRole("group", { name: "处理 d1" })).getByRole("button", { name: "转为建议" }));
    await waitFor(() => expect(region.queryByText(/subject-d1/)).not.toBeInTheDocument());
    expect(b.events.find((e) => e.id === "d1")).toMatchObject({ disposition: "proposed" });
  });
});

describe("只口头提醒（§9.3）", () => {
  it("处理方式默认常规处理；切成只口头提醒时 PATCH 只带 handling_mode，以服务端回读为准", async () => {
    const b = backend({ sources: [{ ...rss }] });
    mount(b.impl);
    await details("新闻订阅");
    const group = within(await screen.findByRole("group", { name: "处理方式" }));
    expect(group.getByRole("button", { name: "常规处理" })).toHaveAttribute("aria-pressed", "true");
    await userEvent.click(group.getByRole("button", { name: "只口头提醒" }));
    await waitFor(() => expect(within(screen.getByRole("group", { name: "处理方式" })).getByRole("button", { name: "只口头提醒" })).toHaveAttribute("aria-pressed", "true"));
    expect(b.calls.find((c) => c.method === "PATCH")!.body).toEqual({ handling_mode: "remind_only" });
  });

  it("最近的消息标「已口头提醒」，可事后补建建议", async () => {
    const b = backend({ sources: [rss], events: [ev("m1", "reminded")] });
    mount(b.impl);
    await details("新闻订阅");
    const recent = within(await screen.findByRole("list", { name: "最近的消息" }));
    expect(recent.getByText("已口头提醒")).toBeInTheDocument();
    await userEvent.click(recent.getByRole("button", { name: "补建建议" }));
    await waitFor(() => expect(b.events[0].disposition).toBe("proposed"));
    await waitFor(() => expect(screen.queryByRole("button", { name: "补建建议" })).not.toBeInTheDocument());
  });

  it("点详情就在这一行下面展开并滚到可见处，处理方式排在最前，行上标出只口头提醒；再点收起", async () => {
    const scrolled: string[] = [];
    Element.prototype.scrollIntoView = function (this: Element) { scrolled.push(this.id); };
    try {
      const b = backend({ sources: [{ ...rss, handling_mode: "remind_only" }, hook] });
      mount(b.impl);
      const li = await row("新闻订阅");
      expect(li.getByText("只口头提醒")).toBeInTheDocument();
      await userEvent.click(li.getByRole("button", { name: "详情" }));
      const detail = await li.findByRole("region", { name: "来源 新闻订阅" });
      expect(detail.querySelector("h3 + .row")).toHaveTextContent("处理方式");
      expect(scrolled).toContain("source-src_rss");
      await userEvent.click(li.getByRole("button", { name: "详情" }));
      expect(li.queryByRole("region", { name: "来源 新闻订阅" })).not.toBeInTheDocument();
    } finally {
      delete (Element.prototype as Partial<Element>).scrollIntoView;
    }
  });

  it("消息来源处理方式不含已独立出去的「每日回看」", async () => {
    const b = backend({ sources: [rss] });
    mount(b.impl);
    const li = await row("新闻订阅");
    await userEvent.click(li.getByRole("button", { name: "详情" }));
    const group = within(await li.findByRole("group", { name: "处理方式" }));
    expect(group.queryByRole("button", { name: "每日回看" })).not.toBeInTheDocument();
  });
});

describe("直接立项（§9.3）", () => {
  it("处理消息的 Agent 没开「替我拍板」时置灰并说明；开了才能选，PATCH 只带 handling_mode", async () => {
    const closed = backend({ sources: [rss] });
    const view = mount(closed.impl);
    let li = await row("新闻订阅");
    await userEvent.click(li.getByRole("button", { name: "详情" }));
    expect(within(await li.findByRole("group", { name: "处理方式" })).getByRole("button", { name: "直接立项" })).toBeDisabled();
    expect(li.getByText(/要开「替我拍板」才能直接立项/)).toBeInTheDocument();
    view.unmount();

    const open = backend({ createItem: true, sources: [rss] });
    mount(open.impl);
    li = await row("新闻订阅");
    await userEvent.click(li.getByRole("button", { name: "详情" }));
    await userEvent.click(within(await li.findByRole("group", { name: "处理方式" })).getByRole("button", { name: "直接立项" }));
    await waitFor(() => expect(open.calls.find((c) => c.method === "PATCH")).toMatchObject({ body: { handling_mode: "create_item" } }));
    expect(li.queryByText(/要开「替我拍板」才能直接立项/)).not.toBeInTheDocument();
  });
});

describe("积压的状态与未判定原因一一对应", () => {
  it("backlogReason：空原因与 v0.1 的 undecided 按等模型恢复（内核同样对待）；其余原因各自保留；已过期优先", () => {
    const r = (unjudged_reason?: string, disposition = "unjudged") => backlogReason({ disposition, unjudged_reason });
    expect(r()).toBe("model_unavailable");
    expect(r("undecided")).toBe("model_unavailable");
    expect(r("model_unavailable")).toBe("model_unavailable");
    expect(r("models_paused")).toBe("models_paused");
    expect(r("outbound_unset")).toBe("outbound_unset");
    expect(r("restored")).toBe("restored");
    expect(r("outbound_unset", "expired")).toBe("expired");
  });

  it("每种原因显示自己的状态，不再把等外发范围、已放回标成等模型恢复；等外发范围的可点去选", async () => {
    const reasons = ["model_unavailable", "models_paused", "outbound_unset", "restored"];
    const b = backend({ sources: [{ ...rss, outbound: { local: "full", external: "meta" } }], events: [...reasons.map((x, i): Ev => ({ ...ev("r" + i), unjudged_reason: x })), ev("x", "expired")] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-r0/);
    while (region.queryByRole("button", { name: "加载更多" })) {
      await userEvent.click(region.getByRole("button", { name: "加载更多" }));
      await new Promise((r) => setTimeout(r, 0));
    }
    await region.findByText(/subject-x/);
    expect(region.getByText("等模型恢复")).toBeInTheDocument();
    expect(region.getByText("模型已暂停")).toBeInTheDocument();
    expect(region.getByText("已放回，等你放开")).toBeInTheDocument();
    expect(region.getByText("已过期")).toBeInTheDocument();
    // 来源页不再逐个配外发：点「等你选外发范围」去「设置 › 模型」的「模型端点能收哪些来源」（§14.14）。
    const r = await row("新闻订阅");
    expect(r.queryByRole("radiogroup", { name: "发给外部模型时" })).not.toBeInTheDocument();
    await userEvent.click(region.getByRole("button", { name: "等你选外发范围" }));
    expect(await screen.findByRole("region", { name: "模型端点能收哪些来源" })).toBeInTheDocument();
  });
});

describe("积压徽章的去向随 rejudge_days", () => {
  it.each([
    [7, { model_unavailable: "恢复后自动判断（最近 7 天的）", models_paused: "恢复后自动判断（最近 7 天的）", outbound_unset: "选好后自动判断（最近 7 天的）" }],
    [0, { model_unavailable: "恢复后在积压里放开", models_paused: "恢复后在积压里放开", outbound_unset: "选好后在积压里放开" }],
    [undefined, { model_unavailable: null, models_paused: null, outbound_unset: null }],
  ])("rejudge_days=%s", async (days, want) => {
    const reasons = Object.keys(want) as (keyof typeof want)[];
    const b = backend({ sources: [rss], backlog: { count: 3, rejudge_days: days }, events: [...reasons.map((x, i): Ev => ({ ...ev("r" + i), unjudged_reason: x })), { ...ev("u"), unjudged_reason: "undecided" }] });
    mount(b.impl);
    await details("新闻订阅");
    const region = within(await screen.findByRole("region", { name: "积压的消息" }));
    await region.findByText(/subject-r0/);
    while (region.queryByRole("button", { name: "加载更多" })) {
      await userEvent.click(region.getByRole("button", { name: "加载更多" }));
      await new Promise((r) => setTimeout(r, 0));
    }
    await region.findByText(/subject-u/);
    reasons.forEach((x, i) => {
      const badge = region.getByText(new RegExp(`subject-r${i}`)).closest("li")!.querySelector("[class*=badge]");
      expect(badge?.getAttribute("title"), x).toBe(want[x]);
    });
    // v0.1 的 undecided 按 model_unavailable 对待（§6.10），提示与它一致
    expect(region.getByText(/subject-u/).closest("li")!.querySelector("[class*=badge]")?.getAttribute("title")).toBe(want.model_unavailable);
  });
});

describe("读取失败的记录（ACT-SRC-04）", () => {
  const rj = (n: number): Rj => ({ run_id: "run_1", line: n, reason: "reason-" + n, raw: "{bad-" + n, at: "2030-01-01T00:00:00Z" });

  it("在高级里列出原因与原始行；分页用 next_after 加载更多", async () => {
    const b = backend({ sources: [rss], rejects: [rj(1), rj(2), rj(3)] });
    mount(b.impl);
    await details("新闻订阅");
    await openAdvanced(within(await screen.findByRole("region", { name: "来源 新闻订阅" })));
    const region = within(await screen.findByRole("region", { name: "读取失败的记录" }));
    expect(await region.findByText(/reason-3/)).toBeInTheDocument(); // 最新在前
    expect(region.getByText("{bad-3")).toBeInTheDocument();
    expect(region.getByText(/第 2 行 · reason-2/)).toBeInTheDocument();
    expect(region.queryByText(/reason-1/)).not.toBeInTheDocument();
    await userEvent.click(region.getByRole("button", { name: "加载更多" }));
    expect(await region.findByText(/reason-1/)).toBeInTheDocument();
    expect(b.calls.some((c) => c.path === "/v1/sources/src_rss/rejects?sort=recent&after=2")).toBe(true);
    expect(region.queryByRole("button", { name: "加载更多" })).not.toBeInTheDocument();
  });

  it("没有记录时显示空状态", async () => {
    mount(backend({ sources: [rss] }).impl);
    await details("新闻订阅");
    expect(await screen.findByText("没有读取失败的记录")).toBeInTheDocument();
  });
});

describe("自定义命令来源（flow-command-registration / ACT-CMD-04）", () => {
  async function fill(id: string, cmd: string) {
    await screen.findByText("高级");
    await openAdvanced();
    const f = await screen.findByRole("region", { name: "自定义命令来源" });
    await userEvent.type(within(f).getByLabelText("名字"), "巡检"); // 替身程序没有接入声明，要本人起名
    await userEvent.type(within(f).getByLabelText("内部标识"), id);
    await userEvent.type(within(f).getByLabelText("命令"), cmd);
    return f;
  }

  it("在 Web 登记 script 来源：POST 带 type=script、命令、由「每 n 分钟」得到的周期与 CSRF，成功后出现在列表", async () => {
    const b = backend();
    mount(b.impl);
    const f = await fill("src_check", "/opt/check.sh");
    await userEvent.type(within(f).getByLabelText("超时（秒）"), "30");
    await userEvent.click(within(f).getByRole("button", { name: "登记" }));
    const post = b.calls.find((c) => c.method === "POST" && c.path === "/v1/sources")!;
    expect(post.body).toEqual({ id: "src_check", name: "巡检", type: "script", command: "/opt/check.sh", schedule: "15m", timeout: 30 });
    expect(post.csrf).toBe("tok-1");
    await row("巡检");
    expect(within(f).getByLabelText("内部标识")).toHaveValue("");
  });

  it("周期按小时：每 2 小时得到 2h；间隔不是正整数时不能提交", async () => {
    const b = backend();
    mount(b.impl);
    const f = await fill("src_h", "/opt/h.sh");
    await userEvent.clear(within(f).getByLabelText("间隔"));
    expect(within(f).getByRole("button", { name: "登记" })).toBeDisabled();
    await userEvent.type(within(f).getByLabelText("间隔"), "2");
    await userEvent.selectOptions(within(f).getByLabelText("单位"), "h");
    await userEvent.click(within(f).getByRole("button", { name: "登记" }));
    await row("巡检");
    expect(b.calls.find((c) => c.method === "POST" && c.path === "/v1/sources")!.body.schedule).toBe("2h");
  });

  it("服务端拒绝时显示原因并保留输入，列表不出现该来源", async () => {
    const b = backend({ webOnly: true });
    mount(b.impl);
    const f = await fill("src_x", "/tmp/evil.sh");
    await userEvent.click(within(f).getByRole("button", { name: "登记" }));
    expect(await within(f).findByRole("alert")).toHaveTextContent("only be registered in the Web UI");
    expect(within(f).getByLabelText("命令")).toHaveValue("/tmp/evil.sh");
    expect(screen.queryByRole("listitem", { name: "巡检" })).not.toBeInTheDocument();
  });

  it("缺必填项时不能提交", async () => {
    mount(backend().impl);
    await screen.findByText("高级");
    await openAdvanced();
    const f = await screen.findByRole("region", { name: "自定义命令来源" });
    expect(within(f).getByRole("button", { name: "登记" })).toBeDisabled();
  });
});

describe("外发范围（flow-outbound-scope / ACT-OBD-02、ACT-OBD-15）：在「设置 › 模型」里按来源选", () => {
  it("登记来源不再选外发范围：表单里没有，只发 POST /sources、不写范围；新来源在「设置 › 模型」里标还没选", async () => {
    const b = backend();
    mount(b.impl);
    await screen.findByText("高级");
    await openAdvanced();
    const f = await screen.findByRole("region", { name: "自定义命令来源" });
    await userEvent.type(within(f).getByLabelText("名字"), "验收来源");
    await userEvent.type(within(f).getByLabelText("内部标识"), "src_obd");
    await userEvent.selectOptions(within(f).getByLabelText("这是什么"), "其他…");
    await userEvent.type(within(f).getByLabelText("类型名"), "acc-obd");
    await userEvent.type(within(f).getByLabelText("命令"), "/opt/obd.sh");
    expect(within(f).queryByLabelText("发给外部模型时")).not.toBeInTheDocument();
    expect(within(f).queryByLabelText("发给本机模型时")).not.toBeInTheDocument();
    await userEvent.click(within(f).getByRole("button", { name: "登记" }));
    await row("验收来源");
    expect(b.calls.find((c) => c.method === "POST" && c.path === "/v1/sources")!.body).toMatchObject({ source_type: "acc-obd" });
    expect(b.calls.some((c) => c.method === "PUT")).toBe(false);
    expect((await row("验收来源")).queryByRole("group", { name: "验收来源 的外发范围" })).not.toBeInTheDocument();
  });

  it("显示服务端的两个范围；外部未选的直接展开且标「还没选 · n 条在等」；已选的点修改才展开", async () => {
    const b = backend({ sources: [{ ...rss, outbound: { local: "full", external: null } }, { ...hook, outbound: { local: "meta", external: "excerpt" } }], backlog: { count: 7, outbound_unset: 4 } });
    mount(b.impl, "/settings/models");
    const a = await row("新闻订阅");
    const ext = within(a.getByRole("radiogroup", { name: "发给外部模型时" }));
    expect(ext.getAllByRole("radio").every((x) => !(x as HTMLInputElement).checked)).toBe(true);
    expect(within(a.getByRole("radiogroup", { name: "发给本机模型时" })).getByRole("radio", { name: "全部内容" })).toBeChecked();
    expect(await a.findByText("还没选")).toBeInTheDocument();
    const h = await row("仓库推送");
    expect(h.getByRole("group", { name: "仓库推送 的外发范围" })).toHaveTextContent("发给本机模型时 只有标题 · 发给外部模型时 摘要和开头");
    expect(h.queryByRole("radiogroup")).not.toBeInTheDocument();
  });

  it("改了先预览一条真实消息会发出什么，点「就这样发」才写回，以服务端回读为准", async () => {
    const b = backend({ sources: [{ ...hook, outbound: { local: "meta", external: "excerpt" } }], events: [ev("e1", "ignored"), ev("e2", "proposed")] });
    mount(b.impl, "/settings/models");
    const h = await row("仓库推送");
    await userEvent.click(h.getByRole("button", { name: "修改" }));
    const ext = within(h.getByRole("radiogroup", { name: "发给外部模型时" }));
    await userEvent.click(ext.getByRole("radio", { name: "摘要和开头" }));
    expect(h.getByRole("button", { name: "就这样发" })).toBeDisabled(); // 与已存的相同
    await userEvent.click(ext.getByRole("radio", { name: "只有标题" }));
    const pv = within(await h.findByLabelText("用一条真实消息预览"));
    expect(pv.getByText(/subject-e2/)).toBeInTheDocument(); // 最近一条
    expect(pv.queryByText(/full body/)).not.toBeInTheDocument();
    expect(pv.getByText("正文、完整链接")).toBeInTheDocument(); // 划线标出不发送的部分
    expect(b.calls.some((c) => c.path === "/v1/source-events/e2/outbound-preview")).toBe(true);
    await userEvent.click(ext.getByRole("radio", { name: "摘要和开头" }));
    await userEvent.click(ext.getByRole("radio", { name: "全部内容" }));
    expect(within(await h.findByLabelText("用一条真实消息预览")).getByText("full body e2 and the rest")).toBeInTheDocument();
    expect(b.calls.filter((c) => c.path.endsWith("/outbound-preview"))).toHaveLength(1); // 预览只取一次，各档在本地切换
    expect(b.calls.some((c) => c.method === "PUT")).toBe(false); // 选了还没写
    await userEvent.click(h.getByRole("button", { name: "就这样发" }));
    await waitFor(() => expect(b.sources[0].outbound).toEqual({ local: "meta", external: "full" }));
    expect(b.calls.filter((c) => c.method === "PUT")).toHaveLength(1);
    await waitFor(async () => expect((await row("仓库推送")).getByRole("group", { name: "仓库推送 的外发范围" })).toHaveTextContent("发给外部模型时 全部内容"));
  });

  it("选「不发送」时预览说明不会发出去；还没有消息时说没有可预览的", async () => {
    const b = backend({ sources: [{ ...rss, outbound: { local: "full", external: null } }] });
    const first = mount(b.impl, "/settings/models");
    const a = await row("新闻订阅");
    await userEvent.click(within(a.getByRole("radiogroup", { name: "发给外部模型时" })).getByRole("radio", { name: "不发送" }));
    expect(await a.findByText("还没有消息可预览")).toBeInTheDocument();
    first.unmount();
    b.events.push(ev("e9", "ignored"));
    mount(b.impl, "/settings/models");
    const a2 = await row("新闻订阅");
    await userEvent.click(within(a2.getByRole("radiogroup", { name: "发给外部模型时" })).getByRole("radio", { name: "不发送" }));
    expect(await a2.findByText("这个来源的消息不会发出去")).toBeInTheDocument();
  });
});

describe("处理积压四步（§9.3、界面设计 §9.7）", () => {
  const flow = async () => within(await screen.findByRole("region", { name: /积压的 \d+ 条/ }));
  const posts = (b: ReturnType<typeof backend>) => b.calls.filter((c) => c.method === "POST" && /source-events\/(rules|score|rejudge)$/.test(c.path)).map((c) => c.path.split("/").pop());

  it("没有积压时不出现", async () => {
    mount(backend({ sources: [rss], models: { judge: true } }).impl);
    await row("新闻订阅");
    expect(screen.queryByRole("region", { name: /积压的/ })).not.toBeInTheDocument();
  });

  it("按顺序走完：规则 → 试打分 → 定线 → 放进建议；当天放不完时说余下明天", async () => {
    const b = backend({ sources: [rss], backlog: { count: 5 }, models: { judge: true }, release: { requeued: 2, deferred: 1 } });
    mount(b.impl);
    const f = await flow();
    expect(f.getByText("剩 5 条")).toBeInTheDocument();
    expect(f.getByText("第 1 步：先按规则处理")).toHaveAttribute("aria-current", "step");
    await userEvent.click(f.getByRole("button", { name: "开始" }));
    expect(await f.findByText("剩 3 条")).toBeInTheDocument();
    expect(f.getByText("规则处理了 2 条，没用模型")).toBeInTheDocument();
    await userEvent.click(f.getByRole("button", { name: "开始试打分" }));
    expect(await f.findByText("打了 3 条分")).toBeInTheDocument();
    expect(f.getByRole("link", { name: "去定这条线" })).toHaveAttribute("href", "/judgment");
    await userEvent.click(f.getByRole("button", { name: "定好了" }));
    await userEvent.click(f.getByRole("button", { name: "放进建议" }));
    expect(await f.findByText("今天先放 2 条，余下 1 条明天")).toBeInTheDocument();
    expect(posts(b)).toEqual(["rules", "score", "rejudge"]);
    expect(b.calls.find((c) => c.path === "/v1/source-events/rules")!.csrf).toBe("tok-1");
  });

  it("刷新后从上一步的结果接着走", async () => {
    const b = backend({ sources: [rss], backlog: { count: 5 }, models: { judge: true } });
    const first = mount(b.impl);
    await userEvent.click((await flow()).getByRole("button", { name: "开始" }));
    await (await flow()).findByText("剩 3 条");
    first.unmount();
    mount(b.impl);
    const f = await flow();
    expect(f.getByText("剩 3 条")).toBeInTheDocument();
    expect(f.getByText("第 2 步：试打分")).toHaveAttribute("aria-current", "step");
    expect(f.getByRole("button", { name: "开始试打分" })).toBeEnabled();
    expect(posts(b)).toEqual(["rules"]);
  });

  it("没有打分模型：第 2 步可跳过；第 4 步放进建议置灰并给去接模型的入口，只跑了规则", async () => {
    const b = backend({ sources: [rss], backlog: { count: 5 }, models: {} });
    mount(b.impl);
    const f = await flow();
    await userEvent.click(f.getByRole("button", { name: "开始" }));
    expect(await f.findByText("没有打分模型")).toBeInTheDocument();
    await userEvent.click(f.getByRole("button", { name: "跳过" }));
    expect(f.getByText("第 4 步：放进建议")).toHaveAttribute("aria-current", "step");
    expect(f.getByRole("button", { name: "放进建议" })).toBeDisabled();
    expect(f.getByRole("link", { name: "去接模型" })).toHaveAttribute("href", "/settings/models");
    expect(posts(b)).toEqual(["rules"]);
  });

  it("模型已暂停：第 1 步照常，第 2、4 步置灰并给去恢复的入口", async () => {
    const b = backend({ sources: [rss], backlog: { count: 5 }, models: { judge: true, paused: true } });
    const first = mount(b.impl);
    const f = await flow();
    await userEvent.click(f.getByRole("button", { name: "开始" }));
    expect(await f.findByRole("button", { name: "开始试打分" })).toBeDisabled();
    expect(f.getByRole("link", { name: "去恢复" })).toHaveAttribute("href", "/settings/models");
    first.unmount();
    localStorage.setItem("apa.backlog", JSON.stringify({ step: 3, rules: { done: 2, remaining: 3 } }));
    mount(b.impl);
    const f2 = await flow();
    expect(f2.getByRole("button", { name: "放进建议" })).toBeDisabled();
    expect(f2.getByRole("link", { name: "去恢复" })).toBeInTheDocument();
    expect(posts(b)).toEqual(["rules"]);
  });

  it("全部忽略带条数，两步确认", async () => {
    const b = backend({ sources: [rss], backlog: { count: 5 }, models: { judge: true } });
    mount(b.impl);
    const f = await flow();
    await userEvent.click(f.getByRole("button", { name: "全部忽略（5）" }));
    expect(b.calls.some((c) => c.path === "/v1/source-events/ignore")).toBe(false);
    await userEvent.click(f.getByRole("button", { name: "确认全部忽略（5）" }));
    await waitFor(() => expect(b.calls.find((c) => c.path === "/v1/source-events/ignore")!.body).toEqual({ all: true }));
  });
});

describe("找回升级前被自动忽略的消息（flow-backlog-restore / ACT-RST-07）", () => {
  const fill = async (src?: string) => {
    await screen.findByText("高级");
    await openAdvanced();
    const r = within(await screen.findByRole("region", { name: "找回升级前被自动忽略的消息" }));
    await userEvent.type(r.getByLabelText("从"), "2030-01-01T00:00");
    await userEvent.type(r.getByLabelText("到"), "2030-01-02T00:00");
    if (src) await userEvent.selectOptions(r.getByLabelText("来源"), src);
    return r;
  };

  it("先看条数（按来源分布，不写入）再执行；执行条数与预览一致，带 Idempotency-Key 与 CSRF", async () => {
    const b = backend({ sources: [rss, hook], restorable: [{ source: "src_rss", id: "a" }, { source: "src_rss", id: "b" }, { source: "src_hook", id: "c" }] });
    mount(b.impl);
    await row("新闻订阅");
    const r = await fill();
    expect(r.getByRole("button", { name: "放回积压" })).toBeDisabled(); // 没看条数不能执行
    await userEvent.click(r.getByRole("button", { name: "先看有几条" }));
    const pv = within(await r.findByRole("status", { name: "可找回" }));
    expect(pv.getByText("找到 3 条")).toBeInTheDocument();
    expect(pv.getByText("新闻订阅 · 2 条")).toBeInTheDocument();
    expect(pv.getByText("仓库推送 · 1 条")).toBeInTheDocument();
    const q = new URL(b.calls.find((c) => c.path.startsWith("/v1/source-events/restorable"))!.path, "http://x").searchParams;
    expect(q.get("from")).toBe(new Date("2030-01-01T00:00").toISOString());
    expect(q.get("source")).toBeNull();
    expect(b.calls.some((c) => c.path === "/v1/source-events/restore")).toBe(false);

    await userEvent.click(r.getByRole("button", { name: "放回积压" }));
    expect(await r.findByText("已放回 3 条")).toBeInTheDocument();
    const post = b.calls.find((c) => c.path === "/v1/source-events/restore")!;
    expect(post.body).toEqual({ from: new Date("2030-01-01T00:00").toISOString(), to: new Date("2030-01-02T00:00").toISOString() });
    expect(post.csrf).toBe("tok-1");
    expect(b.restoreKeys[0]).toBeTruthy();
    expect(r.queryByRole("status", { name: "可找回" })).not.toBeInTheDocument();
    expect(r.getByRole("button", { name: "放回积压" })).toBeDisabled();
  });

  it("可限定来源；改条件后条数作废，必须重看", async () => {
    const b = backend({ sources: [rss, hook], restorable: [{ source: "src_rss", id: "a" }, { source: "src_hook", id: "c" }] });
    mount(b.impl);
    await row("新闻订阅");
    const r = await fill("src_hook");
    await userEvent.click(r.getByRole("button", { name: "先看有几条" }));
    await r.findByText("找到 1 条");
    await userEvent.selectOptions(r.getByLabelText("来源"), "src_rss");
    expect(r.queryByText("找到 1 条")).not.toBeInTheDocument();
    expect(r.getByRole("button", { name: "放回积压" })).toBeDisabled();
    await userEvent.click(r.getByRole("button", { name: "先看有几条" }));
    await r.findByText("找到 1 条");
    await userEvent.click(r.getByRole("button", { name: "放回积压" }));
    await r.findByText("已放回 1 条");
    expect(b.calls.find((c) => c.path === "/v1/source-events/restore")!.body.source).toBe("src_rss");
  });

  it("没有命中时不能执行；被服务端拒绝时显示原因", async () => {
    const b = backend({ sources: [rss] });
    mount(b.impl);
    await row("新闻订阅");
    const r = await fill();
    await userEvent.click(r.getByRole("button", { name: "先看有几条" }));
    await r.findByText("找到 0 条");
    expect(r.getByRole("button", { name: "放回积压" })).toBeDisabled();
    await userEvent.clear(r.getByLabelText("到"));
    await userEvent.type(r.getByLabelText("到"), "2029-12-31T00:00");
    await userEvent.click(r.getByRole("button", { name: "先看有几条" }));
    expect(await r.findByRole("alert")).toHaveTextContent("from must be earlier than to");
  });
});

describe("来源的显示名（§9.1）", () => {
  it("列表与详情按名字称呼，id 只在「显示原始值」里", async () => {
    mount(backend({ sources: [rss, hook] }).impl);
    await row("新闻订阅");
    await details("新闻订阅");
    await screen.findByRole("region", { name: "来源 新闻订阅" });
    expect(document.querySelector("main")!.textContent, "主界面不出现来源 id").not.toMatch(/src_/);
  });

  it("「显示原始值」打开后名字旁出现 id", async () => {
    localStorage.setItem("apa.raw", "1");
    try {
      mount(backend({ sources: [rss] }).impl);
      expect((await row("新闻订阅")).getByText("src_rss")).toHaveClass("raw-id");
    } finally {
      localStorage.removeItem("apa.raw");
    }
  });

  it("行内改名：PATCH 只带 name，以服务端回读为准；重名被拒时原地说明原因，名字不变", async () => {
    const b = backend({ sources: [rss, hook] });
    mount(b.impl);
    const r = await row("新闻订阅");
    await userEvent.click(r.getByRole("button", { name: "给新闻订阅改名" }));
    const input = r.getByLabelText("名字");
    expect(input).toHaveValue("新闻订阅");
    await userEvent.clear(input);
    await userEvent.type(input, "仓库推送");
    await userEvent.click(r.getByRole("button", { name: "保存" }));
    expect(await r.findByRole("alert")).toHaveTextContent("already named");
    await userEvent.click(r.getByRole("button", { name: "取消" }));
    expect(r.getByText("新闻订阅")).toBeInTheDocument();
    await userEvent.click(r.getByRole("button", { name: "给新闻订阅改名" }));
    await userEvent.clear(r.getByLabelText("名字"));
    await userEvent.type(r.getByLabelText("名字"), "早报订阅");
    await userEvent.click(r.getByRole("button", { name: "保存" }));
    await row("早报订阅");
    const patches = b.calls.filter((c) => c.method === "PATCH" && c.path === "/v1/sources/src_rss");
    expect(patches.map((c) => c.body)).toEqual([{ name: "仓库推送" }, { name: "早报订阅" }]);
    expect(patches.every((c) => c.csrf === "tok-1")).toBe(true);
  });

  it("新登记第一步起名：按界面语言预填来源程序声明的名字，随命令与类型变化；改过就以本人写的为准；没有声明时必须自己起", async () => {
    const b = backend({ sources: [{ id: "src_mail", name: "邮件", type: "script", enabled: true }] });
    mount(b.impl);
    await screen.findByText("高级");
    await openAdvanced();
    const f = within(await screen.findByRole("region", { name: "自定义命令来源" }));
    const name = f.getByLabelText("名字");
    // 没有声明的程序：名字留空并提示，不起名就不发登记请求
    await userEvent.type(f.getByLabelText("命令"), "/opt/qq.sh");
    await waitFor(() => expect(b.calls.some((c) => c.path.startsWith("/v1/sources/declared-name?") && c.path.includes("command=%2Fopt%2Fqq.sh"))).toBe(true));
    expect(name).toHaveValue("");
    expect(name).toHaveAttribute("placeholder", "这个程序没有声明名字，请起一个");
    await userEvent.type(f.getByLabelText("内部标识"), "src_mail_qq");
    await userEvent.click(f.getByRole("button", { name: "登记" }));
    expect(await f.findByRole("alert")).toHaveTextContent("请给这个来源起个名字");
    expect(b.calls.some((c) => c.method === "POST" && c.path === "/v1/sources")).toBe(false);
    // 有声明的程序：预填声明名，随类型变化；界面切到英文时预填英文那一份
    await userEvent.clear(f.getByLabelText("命令"));
    await userEvent.type(f.getByLabelText("命令"), "apple-pim-source");
    await waitFor(() => expect(name).toHaveValue("Apple 邮件"));
    await userEvent.selectOptions(f.getByLabelText("这是什么"), "日历");
    await waitFor(() => expect(name).toHaveValue("Apple 日历"));
    act(() => setChoice("en"));
    try {
      await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue("Apple Calendar"));
    } finally {
      act(() => setChoice("zh"));
    }
    // 本人改过就以本人写的为准，换命令也不覆盖
    await userEvent.clear(name);
    await userEvent.type(name, "QQ 邮箱");
    await userEvent.clear(f.getByLabelText("命令"));
    await userEvent.type(f.getByLabelText("命令"), "/opt/qq.sh");
    expect(name).toHaveValue("QQ 邮箱");
    await userEvent.click(f.getByRole("button", { name: "登记" }));
    await row("QQ 邮箱");
    expect(b.calls.find((c) => c.method === "POST" && c.path === "/v1/sources")!.body).toMatchObject({ id: "src_mail_qq", name: "QQ 邮箱", source_type: "calendar", command: "/opt/qq.sh" });
  });

  it("最近的消息显示队列状态（待处理 / 处理中 / 已处理）与去向链接，不显示裸 id", async () => {
    const b = backend({
      sources: [{ id: "src_mail_q", name: "工作邮件", type: "pull", schedule: "15m", enabled: true }],
      events: [
        { id: "e_q", type: "mail", subject: "待处理邮件", occurred_at: "2030-01-01T00:00:00Z", disposition: "pending", queue: "queued" },
        { id: "e_r", type: "mail", subject: "处理中邮件", occurred_at: "2030-01-01T00:01:00Z", disposition: "pending", queue: "running" },
        { id: "e_d", type: "mail", subject: "已处理邮件", occurred_at: "2030-01-01T00:02:00Z", disposition: "proposed", queue: "done", item: "itm_reimburse" },
      ],
    });
    mount(b.impl);
    await userEvent.click((await row("工作邮件")).getByRole("button", { name: "详情" }));
    const recent = await screen.findByRole("list", { name: "最近的消息" });
    expect(within(recent).getByText("待处理")).toBeInTheDocument();
    expect(within(recent).getByText("处理中")).toBeInTheDocument();
    expect(within(recent).getByText("已处理")).toBeInTheDocument();
    const link = await within(recent).findByRole("link", { name: "去向：跟进报销审批" });
    expect(link).toHaveAttribute("href", "/items/itm_reimburse");
    expect(recent).not.toHaveTextContent("itm_reimburse");
  });
});

describe("来源规则随来源管理（界面设计 §9.7）", () => {
  const mail: Src = { id: "src_mail", name: "工作邮箱", type: "pull", source_type: "mail", enabled: true };
  const cal1: Src = { id: "src_cal1", name: "家庭日历", type: "pull", source_type: "calendar", enabled: true };
  const cal2: Src = { id: "src_cal2", name: "公司日历", type: "pull", source_type: "calendar", enabled: true };
  const VIP = "vip/source_rules/boss";
  const rule = (pack: string, id: string, mode: string, group = "source_rules"): RuleState => ({ key: `${pack}/${group}/${id}`, pack, group, id, mode, class: "action" });
  const setup = () =>
    backend({
      sources: [mail, cal1, cal2],
      rules: [rule("vip", "boss", "observe"), rule("mailtype", "all-mail", "auto"), rule("cal", "invites", "off"), rule("other", "x", "auto", "event_rules")],
      packs: [
        { name: "vip", description: "老板来信", source_rules: [{ id: "boss", match: { source: "src_mail" }, then: "alert" }] },
        { name: "mailtype", description: "邮件即时提醒", source_rules: [{ id: "all-mail", match: { source_type: "mail" }, then: "alert" }] },
        { name: "cal", description: "日程自动接受", source_rules: [{ id: "invites", match: { source_type: ["calendar"] }, then: "proposed", accept: "auto" }] },
        { name: "other", description: "不跟来源绑定的规则" },
      ],
      observed: [{ seq: 5, object: "itm_a", actor: VIP, at: new Date(Date.now() - 3600e3).toISOString() }],
    });

  it("对上一个来源的规则在它的详情里切「关 / 试运行 / 开」、看本周试运行记录；按类型对上几个来源的集中在一块；不跟来源绑定的规则不在这页", async () => {
    const b = setup();
    mount(b.impl);
    const shared = within(await screen.findByRole("region", { name: "跟多个来源有关的规则" }));
    expect(shared.getByText("日程自动接受")).toBeInTheDocument();
    expect(shared.queryByText("老板来信")).toBeNull();
    expect(screen.queryByText("不跟来源绑定的规则")).toBeNull();

    await details("工作邮箱");
    const own = within(await screen.findByRole("region", { name: "这个来源的规则" }));
    expect(own.getByText("邮件即时提醒")).toBeInTheDocument(); // 按类型只对上这一个来源
    const modes = within(own.getByRole("radiogroup", { name: "老板来信：开关" }));
    expect((modes.getByRole("radio", { name: "试运行" }) as HTMLInputElement).checked).toBe(true);
    await userEvent.click(own.getByRole("button", { name: "本周本来会做 1 次 ›" }));
    expect(await own.findByText(/跟进报销审批/)).toBeInTheDocument();

    await userEvent.click(modes.getByRole("radio", { name: "开" }));
    expect(await own.findByText("已保存")).toBeInTheDocument();
    expect(b.calls.find((c) => c.method === "PATCH" && c.path.startsWith("/v1/rules/"))).toMatchObject({ path: `/v1/rules/${encodeURIComponent(VIP)}/mode`, body: { mode: "auto" }, csrf: "tok-1" });
  });

  it("状态页带 #rule-<规则键> 落到这页时，展开规则所属来源的详情", async () => {
    mount(setup().impl, "/sources#rule-" + encodeURIComponent(VIP));
    const d = within(await screen.findByRole("region", { name: "来源 工作邮箱" }));
    expect(d.getByRole("radiogroup", { name: "老板来信：开关" }).closest("li")).toHaveAttribute("id", "rule-" + VIP);
  });
});
