import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { traceRoute } from "../trace/testing";

// 流程（设计 §7.3「流程推进器」，界面设计 §9.4）：页面不另设开流程的表单；带 spec.flow 的事项显示流程视图
// （GET /flows/{id}：预算、等待、回合摘要、许可），控制走 /flows/{id}/pause|resume|stop|budget。替身按 api/flows 的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, unknown> & { id: string };
const mk = (id: string, title: string, over: Record<string, unknown> = {}): It => ({ id, title, phase: "open", version: 1, kind: "task", updated_at: new Date().toISOString(), ...over });

interface Call { method: string; url: string; body: unknown }

const flowSpec = {
  driver: "coordinator", coordinator: "exe-a", until: "群里回了评审结论",
  budget: { max_turns: 20, max_again: 3, max_idle: 2, max_parallel: 3 },
  state: { step: "turn", gen: 2, seq: 7, turns: 3, idle: 1, again: { turn: 1 }, wait: { kind: "children", since: "2026-12-01T09:00:00Z", until: "2026-12-02T09:00:00Z" } },
};

function server(items: It[], view: Record<string, unknown> | null) {
  const calls: Call[] = [];
  const impl = (async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    if (method !== "GET") calls.push({ method, url, body });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/runs/active") return json(200, { runs: [] });
    if (url.startsWith("/v1/executors")) return json(200, { executors: [{ id: "exe-a", kind: "external-cli", harness: "a", label: "exe-a" }], selected: { executor: "exe-a", source: "main" } });
    if (url === "/v1/host-clock" || url.startsWith("/v1/clock")) return json(200, { utc_offset: "+00:00" });
    if (url === "/v1/instances") return json(200, { instances: [], agent_ready: true });
    if (url === "/v1/flows" && method === "POST") {
      const it = items.find((i) => i.id === (body as { item: string }).item)!;
      Object.assign(it, { spec: { flow: flowSpec }, version: (it.version as number) + 1 });
      return json(201, { id: it.id });
    }
    const fv = url.match(/^\/v1\/flows\/([^/]+)$/);
    if (fv && method === "GET" && view) return json(200, view);
    const fc = url.match(/^\/v1\/flows\/([^/]+)\/(pause|resume|stop|budget)$/);
    if (fc && method === "POST") return json(200, { id: fc[1] });
    if (/^\/v1\/permits\/[^/]+\/revoke$/.test(url) && method === "POST") return json(200, { state: "revoked" });
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items });
    const tr = traceRoute(url, []);
    if (tr) return tr;
    if (/\/messages$/.test(url)) return json(200, { messages: [] });
    const m = url.match(/^\/v1\/items\/([^/]+)$/);
    const it = m && items.find((i) => i.id === m[1]);
    if (it) return json(200, { item: it, relations: [], progress: [], linked: [] });
    return json(404, { code: "not_found", why: "no route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(path: string, impl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[path]}><App features={[feature]} fetchImpl={withSession(impl)} /></MemoryRouter>);
}
beforeEach(() => sessionStorage.clear());

describe("流程", () => {
  it("事项页不另设开流程的表单", async () => {
    const s = server([mk("t", "回复评审"), mk("d", "委派的活", { kind: "delegation" })], null);
    mount("/items/t", s.impl);
    await screen.findByRole("heading", { level: 1, name: "回复评审" });
    expect(screen.queryByRole("region", { name: "流程" })).toBeNull();
    expect(screen.queryByRole("button", { name: /流程/ })).toBeNull();
  });

  it("流程视图显示预算、等待、回合与许可，可暂停、加预算与撤回许可", async () => {
    const user = userEvent.setup();
    const f = mk("f", "回复评审", { spec: { flow: flowSpec }, phase: "waiting" });
    const view = {
      id: "f", phase: "waiting", flow: flowSpec, subjects: ["chat:thread:t1"], guaranteed: true,
      turns: [
        { id: "t1", no: 1, gen: 1, executor: "exe-a", phase: "done", conclusion: "wait", summary: "派了评审", created_at: "2026-12-01T09:00:00Z", older: true },
        { id: "t2", no: 2, gen: 2, executor: "exe-a", phase: "done", conclusion: "advance", summary: "评审完成", created_at: "2026-12-01T10:00:00Z" },
      ],
      permits: [{ id: "pmt_1", effect: "notify_external", subject: "chat:thread:t1", state: "granted", via: "autonomy" }],
    };
    const s = server([f], view);
    mount("/items/f", s.impl);
    const card = await screen.findByRole("region", { name: "流程" });
    expect(within(card).getByText("回合 3/20 · 返工 1/3 · 连续无进展 1/2")).toBeInTheDocument();
    expect(within(card).getByText(/在等：子任务/)).toBeInTheDocument();
    expect(within(card).getByText("早前记录（仅供参考）")).toBeInTheDocument();
    expect(within(card).getByText("评审完成")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "打开流程详情" })).toHaveAttribute("href", "/flows/f");
    expect(screen.queryByRole("button", { name: "开流程推进" })).toBeNull();

    await user.click(within(card).getByRole("button", { name: "暂停" }));
    await waitFor(() => expect(s.calls.at(-1)).toMatchObject({ method: "POST", url: "/v1/flows/f/pause" }));
    await user.click(within(card).getByRole("button", { name: "再给 5 回合" }));
    await waitFor(() => expect(s.calls.at(-1)).toMatchObject({ method: "POST", url: "/v1/flows/f/budget", body: { add_turns: 5 } }));
    await user.click(within(card).getByText("对外动作的批准"));
    await user.click(within(card).getByRole("button", { name: "撤回" }));
    await waitFor(() => expect(s.calls.at(-1)).toMatchObject({ method: "POST", url: "/v1/permits/pmt_1/revoke" }));
  });

  it("剧本流程列出环节并标出当前环节，展开环节列出单元与依赖", async () => {
    const pb = {
      driver: "playbook", playbook: "plan-units", budget: { max_turns: 20, max_again: 3, max_idle: 2, max_parallel: 3 },
      graph: { steps: [{ id: "plan", role: "planner" }, { id: "units", expand: { unit: "unit-delivery" } }, { id: "accept", role: "acceptor" }] },
      state: { step: "units", gen: 1, seq: 4, turns: 1, idle: 0, wait: { kind: "units", since: "2026-12-01T09:00:00Z", ref: "units" } },
    };
    const f = mk("y", "订单 v2", { spec: { flow: pb }, phase: "waiting" });
    const view = {
      id: "y", phase: "waiting", flow: pb, subjects: [], guaranteed: true, permits: [],
      turns: [{ id: "t1", no: 1, gen: 1, step: "plan", executor: "exe-a", phase: "done", conclusion: "advance", summary: "拆成三个单元", created_at: "2026-12-01T09:00:00Z" }],
      units: [
        { id: "u1", title: "表结构", state: "done", item: "u1i", phase: "done" },
        { id: "u2", title: "接口", deps: ["u1"], state: "running", item: "u2i", phase: "needs_input" },
        { id: "u3", title: "界面", deps: ["u2"], state: "pending" },
      ],
    };
    mount("/items/y", server([f], view).impl);
    const card = await screen.findByRole("region", { name: "流程" });
    expect(within(card).getByText("剧本 plan-units")).toBeInTheDocument();
    const steps = within(card).getByRole("list", { name: "环节" });
    const current = within(steps).getAllByRole("listitem").find((li) => li.getAttribute("aria-current") === "step");
    expect(current?.textContent).toContain("units");
    expect(within(card).getByText(/在等：子单元完成/)).toBeInTheDocument();
    const units = within(card).getByRole("list", { name: "单元" });
    expect(within(units).getByRole("link", { name: "u2" })).toHaveAttribute("href", "/items/u2i");
    expect(within(units).getByText("依赖 u1")).toBeInTheDocument();
    expect(within(units).getByText("等你决定")).toBeInTheDocument();
    expect(within(units).getByText("待开始")).toBeInTheDocument();
    expect(within(within(card).getByRole("list", { name: "回合" })).getByText("plan")).toBeInTheDocument();
  });

  it("许可按词表说效果、预算行带截止时间，回合链接在页内跳转", async () => {
    const user = userEvent.setup();
    const spec = { ...flowSpec, budget: { ...flowSpec.budget, deadline: "2026-12-05T09:00:00Z" } };
    const f = mk("f", "回复评审", { spec: { flow: spec }, phase: "waiting" });
    const view = {
      id: "f", phase: "waiting", flow: spec, subjects: [], guaranteed: true,
      turns: [{ id: "t2", no: 2, gen: 2, executor: "exe-a", phase: "done", conclusion: "advance", summary: "评审完成", created_at: "2026-12-01T10:00:00Z" }],
      permits: [{ id: "pmt_1", effect: "notify_external", subject: "chat:thread:t1", state: "granted", via: "autonomy" }],
    };
    const s = server([f, mk("t2", "回复评审 · 第 2 回合", { kind: "flow_turn" })], view);
    mount("/items/f", s.impl);
    const card = await screen.findByRole("region", { name: "流程" });
    expect(within(card).getByText(new RegExp("^截止 .*过了就交回给你$"))).toBeInTheDocument();
    await user.click(within(card).getByText("对外动作的批准"));
    expect(within(card).getByText("在正在处理的 PR 与群线程里回复")).toBeInTheDocument();
    expect(within(card).queryByText("notify_external")).toBeNull();
    await user.click(within(card).getByRole("link", { name: "第 2 回合" }));
    expect(await screen.findByRole("heading", { level: 1, name: "回复评审 · 第 2 回合" })).toBeInTheDocument();
  });
});
