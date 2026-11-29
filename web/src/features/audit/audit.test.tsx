import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 测试边界替身：按 api/why 的 GET /v1/audit/activity 契约应答（view、agent、actor、object、type 由服务端筛，before 游标翻页，最新在前），
// 撤销走 POST /v1/items/{id}/revert 与 POST /v1/audit/rule-changes/{seq}/revert；错误体见附录 B.3。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const who = (kind: string, name?: string) => ({ kind, ...(name ? { name } : {}) });
type Row = Record<string, unknown> & { seq: number };
const row = (seq: number, extra: Record<string, unknown>): Row => ({ seq, at: "2030-01-01T00:00:00Z", object: "itm_a", who: who("owner"), kind: "event", steps: [{ seq, type: "item.updated" }], ...extra });

const ROWS: Row[] = [
  row(9, { kind: "rejected", who: who("agent", "cred_x"), on: { id: "itm_b", title: "整理发票" }, object: "itm_b" }),
  row(8, { kind: "event", args: { type: "rule.mode_changed" }, object: "rule:x", who: who("agent", "cred_x"), agent: "hermes",
    change: { seq: 8, command: "rule.set_mode", object: "rule:x", before: { mode: "off" }, after: { mode: "auto" }, revert: { ok: true } } }),
  row(7, { kind: "edited", args: { fields: ["summary"] }, who: who("agent", "run:run_1"), agent: "paseo", on: { id: "itm_a", title: "写周报" },
    run: { id: "run_1", executor: "team", name: "团队执行者", model: "m1", model_from: "executor", state: "running" }, revert: { ok: true } }),
  row(6, { kind: "phase", args: { to: "open" }, on: { id: "itm_a", title: "写周报" } }),
];

function server(fail = false) {
  const queries: URLSearchParams[] = [];
  const posts: { url: string; body: unknown }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/settings/commands" || url === "/v1/settings/declarations") return json(200, { declarations: [{ harness: "hermes", declaration: { name: { zh: "Hermes", en: "Hermes" } } }] });
    const u = new URL(url, "http://x");
    if ((init.method ?? "GET") === "POST") {
      posts.push({ url: u.pathname, body: init.body ? JSON.parse(String(init.body)) : null });
      if (u.pathname === "/v1/audit/rule-changes/revert") return json(200, { results: [{ seq: 8, ok: true }] });
      return json(200, { ok: true });
    }
    if (u.pathname !== "/v1/audit/activity") return json(404, { code: "not_found", why: "no such route", next: "" });
    const q = u.searchParams;
    if (q.get("limit") === "1") return json(200, { entries: [] }); // 外壳取事件起点
    queries.push(q);
    if (fail) return json(500, { code: "internal", why: "ledger is locked", next: "retry" });
    const before = Number(q.get("before") ?? Infinity);
    const view = q.get("view");
    const out = ROWS.filter((r) => r.seq < before && (!view || (view === "rules" ? !!r.change : view === "rejected" ? r.kind === "rejected" : view === "agents" ? r.who && (r.who as { kind: string }).kind === "agent" && r.kind !== "rejected" : true))
      && (!q.get("agent") || r.agent === q.get("agent")));
    const limit = Number(q.get("limit") ?? 50);
    const page = out.slice(0, limit);
    return json(200, { entries: page, before: out.length > limit ? page[page.length - 1].seq : 0 });
  }) as unknown as typeof fetch;
  return { impl, queries, posts };
}

function mount(fetchImpl: typeof fetch, at = "/audit") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[at]}>
      <App features={[feature]} fetchImpl={withSession(fetchImpl)} />
    </MemoryRouter>,
  );
}
const list = async () => within(await screen.findByRole("list", { name: "操作记录" }));

beforeEach(() => sessionStorage.clear());
afterEach(() => localStorage.removeItem("apa.raw"));

describe("诊断 › 操作记录（Agent 改动、规矩改动并入）", () => {
  it("一行一句话：谁 · 做了什么 · 在哪件事上；运行写的行主语是执行者（点进执行者详情），旁边链到这次运行", async () => {
    mount(server().impl);
    const r = await list();
    await waitFor(() => expect(r.getAllByRole("listitem")).toHaveLength(4));
    expect(r.getByRole("link", { name: "团队执行者" })).toHaveAttribute("href", "/executors/team");
    expect(r.getByRole("link", { name: "看这次运行" })).toHaveAttribute("href", "/runs/run_1");
    expect(r.getAllByRole("link", { name: "写周报" })[0]).toHaveAttribute("href", "/items/itm_a");
  });

  it("递话那条写成可读文字：递给谁、内容首行，全文折叠；不铺原始 JSON", async () => {
    const long = "先把第三步做完，再回头补测试。".repeat(12);
    ROWS.unshift(row(10, { kind: "run", args: { state: "steered" }, who: who("owner"),
      change: { seq: 10, command: "run.steer", object: "itm_a", after: { run_id: "run_1", executor: "team", text: long + "\n第二行补充" }, revert: { ok: false, why: "not_possible" } } }));
    try {
      mount(server().impl);
      const r = await list();
      await waitFor(() => expect(r.getAllByRole("listitem")).toHaveLength(5));
      const li = r.getAllByRole("listitem")[0];
      expect(li).toHaveTextContent("递给 team：先把第三步做完");
      expect(within(li).getByRole("link", { name: "team" })).toHaveAttribute("href", "/executors/team");
      expect(li).not.toHaveTextContent("run_id");
      expect(li.querySelector(".pair")).toBeNull();
      expect(within(li).getByText("看全文")).toBeInTheDocument();
      expect(li.querySelector("details")!.textContent).toContain("第二行补充");
    } finally {
      ROWS.shift();
    }
  });

  it("视图走服务端 ?view=：Agent 做的、规矩改动、被挡下的；旧地址的 ?agent= 照常带上", async () => {
    const s = server();
    mount(s.impl, "/audit?agent=hermes");
    await list();
    expect(s.queries.at(-1)?.get("agent")).toBe("hermes");
    await userEvent.click(screen.getByRole("button", { name: "规矩改动" }));
    await waitFor(() => expect(s.queries.at(-1)?.get("view")).toBe("rules"));
    const r = await list();
    await waitFor(() => expect(r.getAllByRole("listitem")).toHaveLength(1));
    expect(r.getByText("改前")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "被挡下的" }));
    await waitFor(() => expect(s.queries.at(-1)?.get("view")).toBe("rejected"));
  });

  it("规矩改动按次撤回、按 Agent 全部撤回，都交给原有接口", async () => {
    const s = server();
    mount(s.impl, "/audit?view=rules&agent=hermes");
    const r = await list();
    await userEvent.click(await r.findByRole("button", { name: "撤回" }));
    await userEvent.click(r.getByRole("button", { name: "确认" }));
    await waitFor(() => expect(s.posts.map((p) => p.url)).toContain("/v1/audit/rule-changes/8/revert"));
    await userEvent.click(screen.getByRole("button", { name: "撤回 Hermes 的全部规矩改动" }));
    await userEvent.click(screen.getByRole("button", { name: "确认全部撤回" }));
    await waitFor(() => expect(s.posts.at(-1)).toEqual({ url: "/v1/audit/rule-changes/revert", body: { agent: "hermes" } }));
    expect(await screen.findByRole("status")).toHaveTextContent("撤回了 1 条");
  });

  it("Agent 对事项的改动按次撤销：先说明只撤 APA 里的改动，确认后 POST /items/{id}/revert", async () => {
    const s = server();
    mount(s.impl, "/audit?view=agents");
    const r = await list();
    await userEvent.click(await r.findByRole("button", { name: "撤销" }));
    expect(r.getByText(/只撤销 APA 里的改动/)).toBeInTheDocument();
    await userEvent.click(r.getByRole("button", { name: "确认" }));
    await waitFor(() => expect(s.posts.at(-1)).toEqual({ url: "/v1/items/itm_a/revert", body: { event: 7 } }));
  });

  it("Agent 替本人标的已读按次撤销：说明回到今天页，确认后 POST /deliveries/{id}/unread 并带理由", async () => {
    const s = server();
    ROWS.push(row(5, { args: { type: "delivery.read" }, object: "batch-result:run_9", who: who("agent", "cred_y"), agent: "pi",
      steps: [{ seq: 5, type: "delivery.read", reason: "本人在对话里说已经处理过了" }], revert: { ok: true } }));
    try {
      mount(s.impl, "/audit?agent=pi");
      const r = await list();
      expect(await r.findByText("把一条提醒标为已读")).toBeInTheDocument();
      // 替本人处理的行标明是 Agent 替你处理，并写出它给的依据（§11.6）。
      expect(r.getByTestId("proxy-5")).toHaveTextContent("Agent 替你处理 依据：本人在对话里说已经处理过了");
      await userEvent.click(r.getByRole("button", { name: "撤销" }));
      expect(r.getByText("这条提醒回到今天页，等你自己看。")).toBeInTheDocument();
      await userEvent.click(r.getByRole("button", { name: "确认" }));
      await waitFor(() => expect(s.posts.at(-1)).toEqual({ url: "/v1/deliveries/batch-result%3Arun_9/unread", body: { reason: "本人在操作记录里撤销" } }));
    } finally {
      ROWS.pop();
    }
  });

  it("一页装得下时没有「更早的」", async () => {
    const s = server();
    mount(s.impl, "/audit?view=");
    await list();
    expect(screen.queryByRole("button", { name: "更早的" })).not.toBeInTheDocument(); // 一页装得下
  });

  it("出错时显示服务端原因，不留旧列表", async () => {
    mount(server(true).impl);
    expect((await screen.findAllByText(/ledger is locked/)).length).toBeGreaterThan(0);
    expect(screen.queryByRole("list", { name: "操作记录" })).not.toBeInTheDocument();
  });
});
