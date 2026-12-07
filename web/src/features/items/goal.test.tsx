import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { traceRoute } from "../trace/testing";

// 目标（设计 §6.3、§7.3，界面设计 §9.4）：普通事项「升为目标」先 POST /items/{id}/promote，再 POST /instances 建 goal 包的跟进安排；
// 目标详情顶部是收敛后的最新状态与跟进频率，调整频率整体替换参数，暂停与恢复走 enabled。替身按 api/items、api/packs 的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, unknown> & { id: string };
const mk = (id: string, title: string, over: Record<string, unknown> = {}): It => ({ id, title, phase: "open", version: 1, kind: "task", updated_at: new Date().toISOString(), ...over });

interface Call { method: string; url: string; body: unknown }

function server(items: It[], instances: Record<string, unknown>[]) {
  const calls: Call[] = [];
  const impl = (async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    if (method !== "GET") calls.push({ method, url, body });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url.startsWith("/v1/executors")) return json(200, { executors: [{ id: "exe-a", kind: "external-cli", harness: "a", label: "exe-a" }, { id: "far-b", kind: "remote-agent", harness: "b", label: "far-b", host: "far", remote: true }], selected: { executor: "exe-a", source: "default" } });
    if (url === "/v1/host-clock" || url.startsWith("/v1/clock")) return json(200, { utc_offset: "+00:00" });
    if (url === "/v1/instances" && method === "GET") return json(200, { instances, agent_ready: true });
    if (url === "/v1/instances" && method === "POST") {
      const ins = { id: "ins_new", pack: "goal", enabled: true, ...body };
      instances.push(ins);
      return json(201, ins);
    }
    const pi = url.match(/^\/v1\/instances\/([^/]+)$/);
    if (pi && method === "PATCH") {
      const ins = instances.find((i) => i.id === pi[1])!;
      Object.assign(ins, body);
      return json(200, ins);
    }
    // The kernel turns a goal's schedule off when the goal ends; the stub does the same so the card has something to reload.
    const tp = url.match(/^\/v1\/items\/([^/]+)\/transition$/);
    if (tp && method === "POST") {
      const it = items.find((i) => i.id === tp[1])!;
      Object.assign(it, { phase: (body as { to: string }).to, version: (it.version as number) + 1 });
      for (const ins of instances) if ((ins.params as { goal?: string }).goal === it.id && it.phase === "done") ins.enabled = false;
      return json(200, { id: it.id });
    }
    const pr = url.match(/^\/v1\/items\/([^/]+)\/promote$/);
    if (pr) {
      const it = items.find((i) => i.id === pr[1])!;
      Object.assign(it, { kind: "goal", spec: (body as { spec: unknown }).spec, version: (it.version as number) + 1 });
      return json(200, { id: it.id });
    }
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items });
    const tr = traceRoute(url, []);
    if (tr) return tr;
    if (/\/messages$/.test(url)) return json(200, { messages: [] });
    const m = url.match(/^\/v1\/items\/([^/]+)$/);
    const it = m && items.find((i) => i.id === m[1]);
    if (it) return json(200, { item: it, relations: [], progress: [] });
    return json(404, { code: "not_found", why: "no route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(path: string, impl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[path]}><App features={[feature]} fetchImpl={withSession(impl)} /></MemoryRouter>);
}
beforeEach(() => sessionStorage.clear());

describe("目标", () => {
  it("普通事项升为目标：先改为目标，再建跟进安排（长期常驻不带截止）", async () => {
    const user = userEvent.setup();
    const s = server([mk("t", "APA 推广")], []);
    mount("/items/t", s.impl);
    await user.click(await screen.findByRole("button", { name: "升为目标" }));
    const form = screen.getByRole("region", { name: "升为目标" });
    await user.type(within(form).getByLabelText("想盯什么"), "stars 与反馈");
    await user.selectOptions(within(form).getByLabelText("多久跟一次"), "1-5");
    await user.click(within(form).getByLabelText("长期常驻"));
    await user.click(within(form).getByRole("button", { name: "升为目标" }));
    await waitFor(() => expect(s.calls).toHaveLength(2));
    expect(s.calls[0]).toMatchObject({ method: "POST", url: "/v1/items/t/promote", body: { spec: { watch: "stars 与反馈", standing: true }, deadline: null } });
    expect(s.calls[1]).toMatchObject({ method: "POST", url: "/v1/instances", body: { pack: "goal", params: { goal: "t" } } });
    expect((s.calls[1].body as { params: { schedule: string } }).params.schedule).toMatch(/0 9 \* \* 1-5$/);
    expect(await screen.findByRole("region", { name: "目标" })).toBeInTheDocument();
  });

  it("目标、委派与跟进轮次没有升为目标的入口", async () => {
    const s = server([mk("d", "委派的活", { kind: "delegation" }), mk("r", "某一轮", { kind: "goal_round" })], []);
    mount("/items/d", s.impl);
    await screen.findByRole("heading", { level: 1, name: "委派的活" });
    expect(screen.queryByRole("button", { name: "升为目标" })).toBeNull();
  });

  it("目标详情顶部显示最新状态、策略与下轮重点，可调整频率与暂停", async () => {
    const user = userEvent.setup();
    const goal = mk("g", "APA 推广", { kind: "goal", spec: { watch: "stars", idle_rounds: 2, state: { status: "120 stars（+20）", strategy: "每周发一帖", next_focus: "插件榜单", at: new Date().toISOString() } } });
    const s = server([goal], [{ id: "ins_g", pack: "goal", enabled: true, params: { goal: "g", schedule: "CRON_TZ=UTC 0 9 * * *", executor: "exe-a" } }]);
    mount("/items/g", s.impl);
    const card = await screen.findByRole("region", { name: "目标" });
    expect(within(card).getByText("120 stars（+20）")).toBeInTheDocument();
    expect(within(card).getByText("每周发一帖")).toBeInTheDocument();
    expect(within(card).getByText("插件榜单")).toBeInTheDocument();
    expect(within(card).getByText("已连续 2 轮没有推进")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "升为目标" })).toBeNull();

    await user.click(await within(card).findByRole("button", { name: "暂停" }));
    await waitFor(() => expect(s.calls.at(-1)).toMatchObject({ method: "PATCH", url: "/v1/instances/ins_g", body: { enabled: false } }));
    expect(await within(card).findByRole("button", { name: "恢复" })).toBeInTheDocument();

    await user.click(within(card).getByRole("button", { name: "调整跟进" }));
    await user.selectOptions(within(card).getByLabelText("多久跟一次"), "1");
    await user.click(within(card).getByRole("button", { name: "保存" }));
    await waitFor(() => expect(s.calls.at(-1)?.method).toBe("PATCH"));
    const p = (s.calls.at(-1)!.body as { params: Record<string, string> }).params;
    expect(p.goal).toBe("g");
    expect(p.executor).toBe("exe-a"); // 其余参数原样带回
    expect(p.schedule).toMatch(/0 9 \* \* 1$/);

    // A round can go to an executor on another machine (§13.6): the choice is written to the schedule parameter executor
    await user.click(within(card).getByRole("button", { name: "调整跟进" }));
    await user.selectOptions(await within(card).findByRole("combobox", { name: /执行者/ }), "far-b");
    await user.click(within(card).getByRole("button", { name: "保存" }));
    await waitFor(() => expect((s.calls.at(-1)!.body as { params: Record<string, string> }).params.executor).toBe("far-b"));
  });

  it("还没设跟进频率的目标可以补设", async () => {
    const user = userEvent.setup();
    const s = server([mk("g", "续保", { kind: "goal", spec: { watch: "报价" } })], []);
    mount("/items/g", s.impl);
    const card = await screen.findByRole("region", { name: "目标" });
    expect(await within(card).findByText("还没设跟进频率")).toBeInTheDocument();
    expect(within(card).getByText("还没跟进过，到点会自动跑第一轮")).toBeInTheDocument();
    await user.click(within(card).getByRole("button", { name: "设跟进频率" }));
    await user.click(within(card).getByRole("button", { name: "保存" }));
    await waitFor(() => expect(s.calls.at(-1)).toMatchObject({ method: "POST", url: "/v1/instances", body: { pack: "goal", params: { goal: "g" } } }));
  });

  it("同页标为完成再重开：状态卡重新读取跟进安排，暂停与恢复按钮跟着变", async () => {
    const user = userEvent.setup();
    const goal = mk("g", "APA 推广", { kind: "goal", spec: { watch: "stars" } });
    const s = server([goal], [{ id: "ins_g", pack: "goal", enabled: true, params: { goal: "g", schedule: "CRON_TZ=UTC 0 9 * * *" } }]);
    mount("/items/g", s.impl);
    const card = await screen.findByRole("region", { name: "目标" });
    expect(await within(card).findByRole("button", { name: "暂停" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "完成" }));
    expect(await within(card).findByText(/已暂停/)).toBeInTheDocument(); // 目标结束，安排被内核停用
    await user.click(await screen.findByRole("button", { name: "重新打开" }));
    expect(await within(card).findByRole("button", { name: "恢复" })).toBeInTheDocument(); // 重开不自动恢复；没重读时仍是「暂停」
  });
});
