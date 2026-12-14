import { withSession } from "../../app/test-session";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { traceRoute } from "../trace/testing";

// 流程摘要（界面设计 §9.4）：事项页不另设开流程表单；带 spec.flow 的事项收敛为紧凑摘要卡并指向 /flows/{id} 详情页。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, unknown> & { id: string };
const mk = (id: string, title: string, over: Record<string, unknown> = {}): It => ({ id, title, phase: "open", version: 1, kind: "task", updated_at: new Date().toISOString(), ...over });

const flowSpec = {
  driver: "coordinator", coordinator: "exe-a", until: "群里回了评审结论",
  budget: { max_turns: 20, max_again: 3, max_idle: 2, max_parallel: 3, deadline: "2026-12-05T09:00:00Z" },
  state: { step: "turn", gen: 2, seq: 7, turns: 3, idle: 1, again: { turn: 1 }, wait: { kind: "children", since: "2026-12-01T09:00:00Z", until: "2026-12-02T09:00:00Z" } },
};

function server(items: It[], view: Record<string, unknown> | null) {
  const impl = (async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/runs/active") return json(200, { runs: [] });
    if (url.startsWith("/v1/executors")) return json(200, { executors: [{ id: "exe-a", kind: "external-cli", harness: "a", label: "exe-a" }], selected: { executor: "exe-a", source: "main" } });
    if (url === "/v1/host-clock" || url.startsWith("/v1/clock")) return json(200, { utc_offset: "+00:00" });
    if (url === "/v1/instances") return json(200, { instances: [], agent_ready: true });
    const fv = url.match(/^\/v1\/flows\/([^/]+)$/);
    if (fv && method === "GET" && view) return json(200, view);
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items });
    const tr = traceRoute(url, []);
    if (tr) return tr;
    if (/\/messages$/.test(url)) return json(200, { messages: [] });
    const m = url.match(/^\/v1\/items\/([^/]+)$/);
    const it = m && items.find((i) => i.id === m[1]);
    if (it) return json(200, { item: it, relations: [], progress: [], linked: [] });
    return json(404, { code: "not_found", why: "no route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl };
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

  it("带流程的事项显示紧凑摘要并指向流程详情页（不再重复平铺控制与回合表）", async () => {
    const f = mk("f", "回复评审", { spec: { flow: flowSpec }, phase: "waiting" });
    const view = {
      id: "f", phase: "waiting", flow: flowSpec, subjects: ["chat:thread:t1"], guaranteed: true,
      turns: [],
      permits: [{ id: "pmt_1", effect: "notify_external", subject: "chat:thread:t1", state: "granted", via: "autonomy" }],
    };
    const s = server([f], view);
    mount("/items/f", s.impl);
    const card = await screen.findByRole("region", { name: "流程" });
    expect(within(card).getByText("回合 3/20 · 返工 1/3")).toBeInTheDocument();
    expect(within(card).getByText(/在等：子任务/)).toBeInTheDocument();
    expect(within(card).getByText(new RegExp("^截止 .*过了就交回给你$"))).toBeInTheDocument();
    expect(within(card).getByText(/对外动作的批准：1 条/)).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "打开流程详情" })).toHaveAttribute("href", "/flows/f");
    expect(within(card).queryByText(/世代|连续空转|连续无进展|效果许可/)).toBeNull();
    expect(within(card).queryByRole("button", { name: "暂停" })).toBeNull();
  });

  it("剧本流程摘要展示当前步骤进度与子单元完成度", async () => {
    const pb = {
      driver: "playbook", playbook: "plan-units", budget: { max_turns: 20, max_again: 3, max_idle: 2, max_parallel: 3 },
      graph: { steps: [{ id: "plan" }, { id: "units" }, { id: "accept" }] },
      state: { step: "units", gen: 1, seq: 4, turns: 1, idle: 0, wait: { kind: "units", since: "2026-12-01T09:00:00Z", ref: "units" } },
    };
    const f = mk("y", "订单 v2", { spec: { flow: pb }, phase: "waiting" });
    const view = {
      id: "y", phase: "waiting", flow: pb, subjects: [], guaranteed: true, permits: [], turns: [],
      units: [
        { id: "u1", title: "表结构", state: "done", item: "u1i", phase: "done" },
        { id: "u2", title: "接口", deps: ["u1"], state: "running", item: "u2i", phase: "needs_input" },
        { id: "u3", title: "界面", deps: ["u2"], state: "pending" },
      ],
    };
    mount("/items/y", server([f], view).impl);
    const card = await screen.findByRole("region", { name: "流程" });
    expect(within(card).getByText("剧本 plan-units")).toBeInTheDocument();
    expect(within(card).getByText("units · 2/3")).toBeInTheDocument();
    expect(within(card).getByText("子单元：1/3 完成 · 1 等你")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "打开流程详情" })).toHaveAttribute("href", "/flows/y");
  });
});
