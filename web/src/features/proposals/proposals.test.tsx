import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature as decisions } from "../decisions";
import { feature } from "./index";

// 测试边界替身：按 api/items（phase 过滤）与 api/decisions（accept/dismiss）的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

interface P { id: string; phase: string; version?: number; title: string; proposal?: { recommend?: string; attach_to?: string; reason?: string; low_confidence: boolean; sources?: string[] }; summary?: string; project?: string; priority?: string; origin?: { source: string; actor?: string }; ask?: unknown;
  deadline?: string | null; planned_for?: string; planned_slot?: string; ext?: Record<string, string> }
const prop = (id: string, over: Partial<P> = {}): P => ({ id, phase: "proposed", title: "建议 " + id, ...over });

function server(initial: P[], write?: (path: string, body: any) => Response | undefined, rejections: Record<string, unknown> = {}) {
  let items = initial;
  const calls: { method: string; path: string; body?: any; csrf: string | null; ifMatch: string | null }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    const hdrs = init.headers as Record<string, string> | undefined;
    calls.push({ method, path: url, body, csrf: hdrs?.["X-CSRF-Token"] ?? null, ifMatch: hdrs?.["If-Match"] ?? null });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/sources") return json(200, { sources: [{ id: "src_mail_qq", name: "QQ 邮箱" }] });
    const q = url.match(/^\/v1\/items\?phase=(\w+)$/);
    if (q) return json(200, { items: items.filter((i) => i.phase === q[1]), last_rejections: rejections });
    if (url === "/v1/proposals/batch" && method === "POST") {
      const res = write?.(url, body);
      if (res) return res;
      return json(200, { results: [] });
    }
    const patch = url.match(/^\/v1\/items\/([^/]+)$/);
    if (patch && method === "PATCH") {
      const res = write?.(url, body);
      if (res) return res;
      items = items.map((i) => (i.id === patch[1] ? { ...i, ...body, version: (i.version ?? 0) + 1 } : i));
      return json(200, { item: items.find((i) => i.id === patch[1]) });
    }
    const w = url.match(/^\/v1\/items\/(.+)\/(accept|dismiss|attach)$/);
    if (w && method === "POST") {
      const res = write?.(url, body);
      if (res) return res;
      items = items.filter((i) => i.id !== w[1]);
      return json(200, { id: w[1], version: 2, replayed: false });
    }
    return json(404, { code: "not_found", why: "no such route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(fetchImpl: typeof fetch, path = "/proposals") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App features={[decisions, feature]} fetchImpl={withSession(fetchImpl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => sessionStorage.clear());

const rej = (over: object = {}) => ({ seq: 9, at: "2030-01-01T00:00:00Z", actor: { type: "agent", principal: "DEL", via: "cli" }, code: "basis_required", why: "the grant does not cover this action", grant: "grt_bad", ...over });


describe("建议流页（flow-proposal-triage）", () => {
  it("卡片显示来源带来的截止、计划日期与时段并标来历；接受前可就地改（PATCH 带 If-Match）", async () => {
    const s = server([prop("a", { version: 3, deadline: "2026-12-02T23:59:59+08:00", planned_for: "2026-12-03", planned_slot: "09:00 - 10:30",
      ext: { source_deadline: "2026-12-02T23:59:59+08:00", source_planned_for: "2026-12-03", source_planned_slot: "09:00 - 10:30" } })]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    expect(within(card).getByText(/截止 2026-12-02/)).toBeInTheDocument();
    expect(within(card).getByText(/计划日期 2026-12-03/)).toBeInTheDocument();
    expect(within(card).getByText(/时段 09:00 - 10:30/)).toBeInTheDocument();
    expect(within(card).getAllByText(/来自来源/).length).toBe(3);

    await userEvent.click(within(card).getByRole("button", { name: "改时间" }));
    const date = within(card).getByLabelText("计划日期") as HTMLInputElement;
    await userEvent.clear(date);
    await userEvent.type(date, "2026-12-20");
    await userEvent.click(within(card).getByRole("button", { name: "保存时间" }));
    await waitFor(() => expect(s.calls.some((c) => c.method === "PATCH" && c.path === "/v1/items/a")).toBe(true));
    const patch = s.calls.find((c) => c.method === "PATCH" && c.path === "/v1/items/a")!;
    expect(patch.body.planned_for).toBe("2026-12-20");
    expect(patch.ifMatch).toBe("3");
  });

  it("ACT-PROP-01：只列 proposed 事项，请求 phase=proposed，不与决策待办混在一起", async () => {
    const s = server([prop("a", { project: "acc-open", origin: { source: "agent", actor: "observer" } }), prop("n", { phase: "needs_input", title: "决策 n" })]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    expect(within(card).getByText(/acc-open/)).toBeInTheDocument();
    expect(screen.queryByText("决策 n")).not.toBeInTheDocument();
    expect(s.calls.some((c) => c.path === "/v1/items?phase=proposed")).toBe(true);
    // 导航上的待决数会读一次 needs_input；建议流页自己不读
    expect(s.calls.filter((c) => c.path === "/v1/items?phase=needs_input").length).toBeLessThanOrEqual(1);
  });

  it("ACT-PROP-01：决策待办页不出现建议", async () => {
    const s = server([prop("a"), prop("n", { phase: "needs_input", title: "决策 n", ask: { question: "问 n", options: [] } })]);
    mount(s.impl, "/decisions");
    await screen.findByText("问 n");
    expect(screen.queryByText("建议 a")).not.toBeInTheDocument();
  });

  it("ACT-PROP-03：接受 → POST accept 带 CSRF，离开建议流", async () => {
    const s = server([prop("a"), prop("b")]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    await userEvent.click(within(card).getByRole("button", { name: "确认接受" }));
    await screen.findByText("建议 b");
    expect(screen.queryByText("建议 a")).not.toBeInTheDocument();
    const w = s.calls.find((c) => c.method === "POST" && c.path === "/v1/items/a/accept")!;
    expect(w.csrf).toBe("tok-1");
  });

  it("点接受先弹排期框：回显已有排期；填日期后先 PATCH（If-Match）再接受；取消不接受", async () => {
    const s = server([prop("a", { version: 3, planned_for: "2026-12-03" }), prop("b")]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    const dlg = within(card).getByRole("dialog");
    expect(within(dlg).getByLabelText("计划日期")).toHaveValue("2026-12-03");
    await userEvent.click(within(dlg).getByRole("button", { name: "取消" }));
    expect(within(card).queryByRole("dialog")).not.toBeInTheDocument();
    expect(s.calls.some((c) => c.path.endsWith("/accept") || c.method === "PATCH")).toBe(false);

    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    const date = within(within(card).getByRole("dialog")).getByLabelText("计划日期");
    await userEvent.clear(date);
    await userEvent.type(date, "2026-12-09");
    await userEvent.click(within(card).getByRole("button", { name: "确认接受" }));
    await waitFor(() => expect(screen.queryByText("建议 a")).not.toBeInTheDocument());
    const i = s.calls.findIndex((c) => c.method === "PATCH");
    expect(s.calls[i]).toMatchObject({ path: "/v1/items/a", ifMatch: "3", body: { planned_for: "2026-12-09" } });
    expect(s.calls.findIndex((c) => c.path === "/v1/items/a/accept")).toBeGreaterThan(i);
  });

  it("接受弹窗里不填排期直接确认：只接受不 PATCH；PATCH 失败则留在框里不接受", async () => {
    const s = server([prop("a", { version: 1 }), prop("b", { version: 1 })], (url, body) => (url === "/v1/items/b" && body ? json(409, { code: "conflict", why: "stale version", next: "x" }) : undefined));
    mount(s.impl);
    const b = (await screen.findByText("建议 b")).closest("article")!;
    await userEvent.click(within(b).getByRole("button", { name: "接受" }));
    await userEvent.type(within(b).getByLabelText("计划日期"), "2026-12-09");
    await userEvent.click(within(b).getByRole("button", { name: "确认接受" }));
    expect(await within(b).findByText(/内容已被改动（stale version）/)).toBeInTheDocument();
    expect(within(b).getByRole("dialog")).toBeInTheDocument();
    expect(s.calls.some((c) => c.path === "/v1/items/b/accept")).toBe(false);

    const a = screen.getByText("建议 a").closest("article")!;
    await userEvent.click(within(a).getByRole("button", { name: "接受" }));
    await userEvent.click(within(a).getByRole("button", { name: "确认接受" }));
    await waitFor(() => expect(s.calls.some((c) => c.path === "/v1/items/a/accept")).toBe(true));
    expect(s.calls.some((c) => c.method === "PATCH" && c.path === "/v1/items/a")).toBe(false);
  });

  it("单条操作失败：提示出现在这张卡片里并获得焦点（403/404/409），确认框还在、可以重试", async () => {
    for (const [status, code] of [[403, "permission_denied"], [404, "not_found"], [409, "conflict"]] as const) {
      let fail = true;
      const s = server([prop("a"), prop("b")], () => (fail ? json(status, { code, why: "refused " + status, next: "x" }) : undefined));
      const { unmount } = mount(s.impl);
      const card = (await screen.findByText("建议 a")).closest("article")!;
      await userEvent.click(within(card).getByRole("button", { name: "忽略" }));
      await userEvent.click(within(card).getByRole("button", { name: "确认忽略" }));
      const alert = await within(card).findByRole("alert");
      expect(alert).toHaveTextContent("refused " + status);
      expect(alert).toHaveFocus();
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      fail = false;
      await userEvent.click(within(card).getByRole("button", { name: "确认忽略" }));
      await waitFor(() => expect(screen.queryByText("建议 a")).not.toBeInTheDocument());
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      unmount();
    }
  });

  it("失败后这条已被别处处理掉、卡片没了：提示改在页面顶部", async () => {
    const list = [prop("a"), prop("b")];
    const s = server(list, () => (list.splice(0, 1), json(409, { code: "conflict", why: "already handled", next: "x" })));
    // 服务端列表与 list 同一个数组：失败后重新加载就看不到 a 了
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    await userEvent.click(within(card).getByRole("button", { name: "确认接受" }));
    await waitFor(() => expect(screen.queryByText("建议 a")).not.toBeInTheDocument());
    expect(screen.getByRole("alert")).toHaveTextContent("already handled");
  });

  it("ACT-PROP-04：忽略的理由选填；有理由时随 dismiss 提交，离开建议流", async () => {
    const s = server([prop("a"), prop("b")]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "忽略" }));
    await userEvent.type(within(card).getByLabelText("忽略原因（选填）"), "重复");
    await userEvent.click(within(card).getByRole("button", { name: "确认忽略" }));
    await screen.findByText("建议 b");
    expect(screen.queryByText("建议 a")).not.toBeInTheDocument();
    expect(s.calls.find((c) => c.path === "/v1/items/a/dismiss")!.body).toEqual({ reason: "重复" });
    expect(s.calls.some((c) => c.path === "/v1/items/a/accept")).toBe(false);
  });

  it("ACT-PROP-04：不填理由也能忽略，请求体不带 reason", async () => {
    const s = server([prop("a"), prop("b")]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "忽略" }));
    await userEvent.type(within(card).getByLabelText("忽略原因（选填）"), "   ");
    await userEvent.click(within(card).getByRole("button", { name: "确认忽略" }));
    await screen.findByText("建议 b");
    expect(s.calls.find((c) => c.path === "/v1/items/a/dismiss")!.body).toEqual({});
  });

  it("已被别处处理（409）：显示服务端原因并刷新列表", async () => {
    const s = server([prop("a")], () => json(409, { code: "conflict", why: "the item is not a pending proposal", next: "re-read the item; the first answer stands" }));
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    await userEvent.click(within(card).getByRole("button", { name: "确认接受" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("not a pending proposal");
    expect(s.calls.filter((c) => c.path === "/v1/items?phase=proposed").length).toBeGreaterThan(1);
  });

  it("空列表", async () => {
    mount(server([]).impl);
    expect(await screen.findByText("建议都处理完了")).toBeInTheDocument();
  });

  it("读取失败：显示错误并可重试", async () => {
    let fail = true;
    const s = server([prop("a")]);
    const impl = ((url: string, init?: RequestInit) =>
      fail && url.startsWith("/v1/items") ? Promise.resolve(json(500, { code: "internal", why: "boom", next: "retry" })) : s.impl(url, init)) as typeof fetch;
    mount(impl);
    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    fail = false;
    await userEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("建议 a")).toBeInTheDocument();
  });
});

describe("被拒绝的处理（ACT-PROP-05、flow-proposal-triage）", () => {
  it("标明这次被拒绝的处理与原因；阶段不变仍可由本人接受", async () => {
    const s = server([prop("a"), prop("b")], undefined, { a: rej({ why: "no basis for dismiss" }) });
    mount(s.impl);
    const a = await screen.findByRole("article", { name: "建议 a" });
    const note = within(a).getByRole("note", { name: "被拒绝的处理" });
    expect(note).toHaveTextContent("no basis for dismiss");
    expect(within(note).getByRole("link", { name: "去看它的权限卡" })).toHaveAttribute("href", "/settings/agents#permission-overview");
    expect(within(screen.getByRole("article", { name: "建议 b" })).queryByRole("note")).toBeNull();
    expect(within(a).getByRole("button", { name: "接受" })).toBeEnabled();
  });
});

describe("建议流：推荐、理由、来源数与把握低（ACT-PROP-10、ACT-PRH-07）", () => {
  it("ACT-PRH-07：显示推荐处置、理由、来源数；把握低的有标记，没有推荐的不显示推荐标记", async () => {
    const s = server([
      prop("r", { proposal: { recommend: "dismiss", reason: "群发通知，与你无关", low_confidence: false, sources: ["prh-rec-dismiss"] } }),
      prop("u", { proposal: { low_confidence: true, sources: ["e1", "e2"] } }),
      prop("d"),
    ]);
    mount(s.impl);
    const r = await screen.findByRole("article", { name: "建议 r" });
    expect(within(r).getByText(/推荐：忽略/)).toBeInTheDocument();
    expect(within(r).getByText(/群发通知，与你无关/)).toBeInTheDocument();
    expect(within(r).queryByText(/合并自/), "单条不显合并徽章").toBeNull();
    expect(within(r).queryByText("把握低")).toBeNull();
    const u = screen.getByRole("article", { name: "建议 u" });
    expect(within(u).getByText("把握低")).toBeInTheDocument();
    expect(within(u).getByText("合并自 2 条")).toBeInTheDocument();
    expect(within(u).queryByText(/推荐：/)).toBeNull();
    expect(within(screen.getByRole("article", { name: "建议 d" })).queryByText(/推荐：/)).toBeNull();
  });

  it("ACT-PROP-10：每条有接受、忽略、补到已有事项三个操作，页顶不再有「按推荐处理」", async () => {
    mount(server([prop("d")]).impl);
    const d = await screen.findByRole("article", { name: "建议 d" });
    for (const n of ["接受", "忽略", "补到已有事项"]) expect(within(d).getByRole("button", { name: n })).toBeEnabled();
    expect(screen.queryByRole("button", { name: /按推荐处理/ })).toBeNull();
  });
});

describe("补到已有事项（ACT-PRH-10）", () => {
  it("候选取自 open 事项；选定确认 → POST attach {to}，建议离开建议流", async () => {
    const s = server([prop("a"), prop("b"), prop("t3", { phase: "open", title: "T3 事项" }), prop("t9", { phase: "done", title: "已完成事项" })]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "补到已有事项" }));
    const combo = within(card).getByRole("combobox", { name: "补到哪个事项" });
    await waitFor(() => expect(combo).not.toBeDisabled());
    await userEvent.click(combo);
    expect(await within(card).findByRole("option", { name: "T3 事项" })).toBeInTheDocument();
    expect(within(card).queryByRole("option", { name: "已完成事项" })).toBeNull();
    const confirm = within(card).getByRole("button", { name: "确认补到" });
    expect(confirm).toBeDisabled();
    await userEvent.click(within(card).getByRole("option", { name: "T3 事项" }));
    await userEvent.click(confirm);
    await screen.findByText("建议 b");
    expect(screen.queryByText("建议 a")).not.toBeInTheDocument();
    const w = s.calls.find((c) => c.path === "/v1/items/a/attach")!;
    expect(w.body).toEqual({ to: "t3" });
    expect(w.csrf).toBe("tok-1");
  });

  it("推荐补到某事项时默认选中该候选", async () => {
    const s = server([prop("a", { proposal: { recommend: "attach", attach_to: "t3", reason: "同一件事", low_confidence: false, sources: ["e"] } }), prop("t3", { phase: "open", title: "T3 事项" })]);
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "补到已有事项" }));
    const combo = within(card).getByRole("combobox", { name: "补到哪个事项" });
    await waitFor(() => expect(combo).toHaveValue("T3 事项"));
    await userEvent.click(combo);
    expect(await within(card).findByRole("option", { name: "T3 事项" })).toBeInTheDocument();
  });

  it("目标已终结（409）：显示服务端原因，建议仍在", async () => {
    const s = server([prop("a"), prop("t3", { phase: "open", title: "T3 事项" })], (u) => (u.endsWith("/attach") ? json(409, { code: "conflict", why: "the target item is closed", next: "pick another" }) : undefined));
    mount(s.impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "补到已有事项" }));
    const combo = within(card).getByRole("combobox", { name: "补到哪个事项" });
    await waitFor(() => expect(combo).not.toBeDisabled());
    await userEvent.click(combo);
    await userEvent.click(await within(card).findByRole("option", { name: "T3 事项" }));
    await userEvent.click(within(card).getByRole("button", { name: "确认补到" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("target item is closed");
    expect(screen.getByText("建议 a")).toBeInTheDocument();
  });

  it("补到已有事项支持按项目名与事项标题搜索并展示所属项目", async () => {
    const base = server([
      prop("a"),
      prop("t1", { phase: "open", title: "修复登录超时", project: "prj_apa" }),
      prop("t2", { phase: "open", title: "周报整理", project: "prj_inbox" }),
    ]);
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/projects") {
        return json(200, { projects: [{ id: "prj_inbox", name: "Inbox", system_role: "inbox" }, { id: "prj_apa", name: "APA" }] });
      }
      return base.impl(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = (await screen.findByText("建议 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "补到已有事项" }));
    const combo = within(card).getByRole("combobox", { name: "补到哪个事项" });
    await waitFor(() => expect(combo).not.toBeDisabled());
    await userEvent.type(combo, "apa");
    expect(within(card).getByRole("option", { name: /修复登录超时/ })).toHaveTextContent("APA");
    expect(within(card).queryByRole("option", { name: /周报整理/ })).toBeNull();
    await userEvent.clear(combo);
    await userEvent.type(combo, "不存在");
    expect(within(card).getByText("没有匹配的事项")).toBeInTheDocument();
    await userEvent.keyboard("{Escape}");
    expect(within(card).queryByRole("listbox")).toBeNull();
    await userEvent.click(combo);
    await userEvent.keyboard("{ArrowDown}{Enter}");
    expect(combo).toHaveValue("周报整理");
  });
});


describe("建议合并：展开看来源与依据，一键拆分（§9.3）", () => {
  it("展开列出每个来源的名字、时间、原话与合并依据；点「拆出来」发 POST /source-events/{id}/split，回执指向新建议", async () => {
    const merged = prop("m", { origin: { source: "src_mail_qq" }, proposal: { low_confidence: false, sources: ["e1", "e2"],
      merges: [{ event: "e2", source: "src_wx", title: "AgentSafe 资产确认", by: "classifier", score: 0.72, judgment: "jdg_1", at: "2030-01-01T00:00:00Z" }] } as any });
    const s = server([merged]);
    const base = s.impl;
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/sources") return json(200, { sources: [{ id: "src_mail_qq", name: "QQ 邮箱" }, { id: "src_wx", name: "微信" }] });
      if (url === "/v1/source-events/e1") return json(200, { event: { id: "e1", source_id: "src_mail_qq", subject: "确认 AgentSafe AI 资产", occurred_at: "2030-01-01T00:00:00Z" } });
      if (url === "/v1/source-events/e2") return json(200, { event: { id: "e2", source_id: "src_wx", subject: "AgentSafe", occurred_at: "2030-01-01T01:00:00Z" } });
      if (url === "/v1/source-events/e2/split") { (base as any)(url, init); return json(200, { item: "n1" }); }
      return base(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = await screen.findByRole("article", { name: "建议 m" });
    await userEvent.click(within(card).getByText("合并自 2 条"));
    const wx = await within(card).findByRole("listitem", { name: "微信" });
    expect(wx).toHaveTextContent("打分模型判断为同一件事，自动合并 · 标题相似度 0.72 · 合并于");
    expect(within(card).getByRole("listitem", { name: "QQ 邮箱" })).toHaveTextContent("最先到，建出这条");
    expect(within(within(card).getByRole("listitem", { name: "QQ 邮箱" })).queryByRole("button", { name: "拆出来" })).toBeNull();
    await userEvent.click(within(wx).getByRole("button", { name: "拆出来" }));
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/source-events/e2/split")).toMatchObject({ method: "POST", body: { from: "m" }, csrf: "tok-1" }));
    expect(await screen.findByText(/已拆成单独的一条建议/)).toBeInTheDocument();
    expect(document.querySelector("main")!.textContent, "界面不出现来源 id").not.toMatch(/src_/);
  });
});

describe("兴趣候选的依据（§9.3，W30）", () => {
  it("卡上可展开依据：按来源计数、写明跨几天、逐条链到原文；依据不当成合并来源", async () => {
    const cand = prop("i", { kind: "interest", spec: { evidence: ["e1", "e2", "e3"] } } as any);
    const s = server([cand]);
    const base = s.impl;
    const ev = (id: string, at: string) => json(200, { event: { id, source_id: "src_mail_qq", subject: "训练安排 " + id, occurred_at: at } });
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/source-events/e1") return ev("e1", "2030-01-01T09:00:00Z");
      if (url === "/v1/source-events/e2") return ev("e2", "2030-01-02T09:00:00Z");
      if (url === "/v1/source-events/e3") return ev("e3", "2030-01-02T10:00:00Z");
      return base(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = await screen.findByRole("article", { name: "建议 i" });
    expect(within(card).queryByText(/合并自/)).toBeNull();
    await userEvent.click(within(card).getByText("依据 3 条来源消息"));
    expect(await within(card).findByText("QQ 邮箱 3 条 · 跨 2 天")).toBeInTheDocument();
    const first = within(card).getByRole("listitem", { name: "训练安排 e1" });
    expect(within(first).getByRole("link", { name: "原文" })).toHaveAttribute("href", "/sources/events/e1");
  });

  it("重复的依据 id 只算一次、只读一次；读取中反复展开不重复请求", async () => {
    const cand = prop("i", { kind: "interest", spec: { evidence: ["e1", "e2", "e2", "e3"] } } as any);
    const base = server([cand]).impl;
    const calls: string[] = [];
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url.startsWith("/v1/source-events/")) {
        calls.push(url);
        await held;
        const id = url.slice("/v1/source-events/".length);
        return json(200, { event: { id, source_id: "src_mail_qq", subject: "训练安排 " + id, occurred_at: "2030-01-0" + (id === "e1" ? 1 : 2) + "T09:00:00Z" } });
      }
      return base(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = await screen.findByRole("article", { name: "建议 i" });
    const summary = within(card).getByText("依据 3 条来源消息");
    await userEvent.click(summary);
    await userEvent.click(summary);
    await userEvent.click(summary);
    release();
    expect(await within(card).findByText("QQ 邮箱 3 条 · 跨 2 天")).toBeInTheDocument();
    expect(calls.sort()).toEqual(["/v1/source-events/e1", "/v1/source-events/e2", "/v1/source-events/e3"]);
    expect(within(card).getAllByRole("listitem")).toHaveLength(3);
  });
});

describe("合并建议的归类记录：过程可追溯、可撤销（§9.3）", () => {
  const merged = prop("m", { origin: { source: "src_mail_qq" }, proposal: { low_confidence: false, sources: ["e1", "e2"],
    merges: [{ event: "e2", source: "src_wx", title: "AgentSafe 资产确认", by: "generate", score: 0.81, why: "同一个资产编号 B18630823", batch: "mb_1", item: "f1", at: "2030-01-01T02:00:00Z" }] } as any });
  function withMerge() {
    const s = server([merged]);
    const base = s.impl;
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/sources") return json(200, { sources: [{ id: "src_mail_qq", name: "QQ 邮箱" }, { id: "src_wx", name: "微信" }, { id: "src_dx", name: "大象" }] });
      if (url === "/v1/source-events/e1") return json(200, { event: { id: "e1", source_id: "src_mail_qq", subject: "确认 AgentSafe AI 资产", occurred_at: "2030-01-01T00:00:00Z", link: "https://mail.example/1" } });
      if (url === "/v1/source-events/e2") return json(200, { event: { id: "e2", source_id: "src_wx", subject: "AgentSafe", summary: "@我 资产 B18630823 要确认", occurred_at: "2030-01-01T01:00:00Z" } });
      if (url === "/v1/items/f1") return json(200, { item: { id: "f1", phase: "dropped", title: "AgentSafe 资产确认", proposal: { low_confidence: false, sources: ["e2"] } } });
      if (url.endsWith("/unmerge")) { (base as any)(url, init); return json(200, { item: url.split("/")[3] }); }
      return base(url, init);
    }) as unknown as typeof fetch;
    return { impl, calls: s.calls };
  }

  it("展开来源：每条的来源、时间、原话或链接，合并时刻、判断方与理由；「撤销合并」发 POST /items/{被折叠的那条}/unmerge", async () => {
    const s = withMerge();
    mount(s.impl);
    const card = await screen.findByRole("article", { name: "建议 m" });
    await userEvent.click(within(card).getByText("合并自 2 条"));
    // 批量归类折进来的那条（f1）整组列出：组头写它连同几条消息并进这条、哪一批、谁判断、相似度与理由，组里是它带来的消息。
    const fold = await within(card).findByRole("listitem", { name: "「AgentSafe 资产确认」并进来的几条" });
    expect(fold).toHaveTextContent("「AgentSafe 资产确认」连同 1 条消息 → 这条");
    expect(fold).toHaveTextContent("那批自动归类 · 写作模型判断为同一件事，自动合并（与生成事项和建议相同） · 标题相似度 0.81");
    expect(fold).toHaveTextContent("理由：同一个资产编号 B18630823");
    const wx = within(fold).getByRole("listitem", { name: "微信" });
    expect(wx).toHaveTextContent("@我 资产 B18630823 要确认");
    expect(wx).toHaveTextContent("最先到，建出「AgentSafe 资产确认」");
    expect(within(card).getByRole("listitem", { name: "QQ 邮箱" })).toHaveTextContent("最先到，建出这条 · 原文 · 链接");
    await userEvent.click(within(fold).getByRole("button", { name: "撤销合并" }));
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/items/f1/unmerge")).toMatchObject({ method: "POST", csrf: "tok-1" }));
    expect(await screen.findByText(/已撤销合并，它回到了建议里/)).toBeInTheDocument();
  });

  it("从哪几条合来：展开列出 proposal.absorbed 的原始标题、来源、建立时间与怎么合的；没有消息的迁移建议也列；撤销合并后随之消失", async () => {
    let absorbed = [
      { item: "itm_v", title: "整理报销单据（清单）", source: "agent:vault-migrate", ref: "todo-migrate:abc", created_at: "2030-01-01T00:00:00Z", action: "duplicate", at: "2030-01-02T00:00:00Z" },
      { item: "itm_g", title: "fix: 报销导出", source: "src_mail_qq", ref: "https://git.example/org/web/pull/7", created_at: "2030-01-01T02:00:00Z", action: "merge", at: "2030-01-02T00:00:00Z" },
    ];
    const s = server([]);
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/items?phase=proposed") return json(200, { items: [prop("t", { proposal: { low_confidence: false, absorbed } as any })], last_rejections: {} });
      if (url === "/v1/items/itm_v/unmerge") { (s.impl as any)(url, init); absorbed = absorbed.filter((a) => a.item !== "itm_v"); return json(200, { item: "itm_v" }); }
      return s.impl(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = await screen.findByRole("article", { name: "建议 t" });
    await userEvent.click(within(card).getByText("合并自 3 条"));
    const v = within(card).getByRole("listitem", { name: "整理报销单据（清单）" });
    expect(v).toHaveTextContent("agent:vault-migrate");
    expect(v).toHaveTextContent("建于 " + new Date("2030-01-01T00:00:00Z").toLocaleString());
    expect(v).toHaveTextContent("判定重复");
    const g = within(card).getByRole("listitem", { name: "fix: 报销导出" });
    expect(g).toHaveTextContent("QQ 邮箱");
    expect(within(g).getByRole("link", { name: "链接" })).toHaveAttribute("href", "https://git.example/org/web/pull/7");
    await userEvent.click(within(v).getByRole("button", { name: "撤销合并" }));
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/items/itm_v/unmerge")).toMatchObject({ method: "POST", csrf: "tok-1" }));
    await waitFor(() => expect(within(screen.getByRole("article", { name: "建议 t" })).queryByText("整理报销单据（清单）")).toBeNull());
    expect(screen.getByRole("article", { name: "建议 t" })).toHaveTextContent("合并自 2 条");
  });

});

describe("合并结果写成「N 条消息 → 这一条」（线上 2026-11-23 PR #227 那批的形状）", () => {
  const names = [{ id: "src_mail_icloud", name: "iCloud 邮件" }, { id: "src_mail", name: "邮件" }, { id: "src_github", name: "GitHub" }];
  const at = (m: number) => `2030-01-01T06:${String(m).padStart(2, "0")}:00Z`;
  const ev = (id: string, source_id: string, subject: string, m: number, over: object = {}) => ({ id, source_id, subject, occurred_at: at(m), ...over });
  function mountWith(items: P[], events: Record<string, object>, extra: Record<string, unknown> = {}) {
    const s = server(items);
    const impl = (async (url: string, init: RequestInit = {}) => {
      if (url === "/v1/sources") return json(200, { sources: names });
      const e = url.match(/^\/v1\/source-events\/([^/]+)$/);
      if (e) return json(200, { event: events[e[1]] });
      if (url in extra) return json(200, extra[url]);
      if (url.endsWith("/unmerge")) { (s.impl as any)(url, init); return json(200, { item: url.split("/")[3] }); }
      return s.impl(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    return s;
  }
  const noIds = () => expect(document.querySelector("main")!.textContent, "界面不出现裸 id").not.toMatch(/itm_|sev_|src_|mb_|run_|jdg_/);

  it("改后：6 条在生成时就按同一链接合成 1 条，逐条写来源、时间、怎么进来的、相似度与理由，没有折叠组", async () => {
    const key = { merge_key: "link:https://github.com/org/app/pull/227", link: "https://github.com/org/app/pull/227" };
    const rule = (event: string, source: string, m: number) => ({ event, source, title: "评审 PR #227", by: "merge_key", at: at(m) });
    const y = prop("itm_y", { title: "审阅 PR #227", origin: { source: "src_mail_icloud" }, proposal: { low_confidence: false,
      sources: ["sev_1", "sev_2", "sev_3", "sev_4", "sev_5", "sev_6"],
      merges: [rule("sev_2", "src_mail_icloud", 8), rule("sev_3", "src_mail", 21), rule("sev_6", "src_github", 29)] } as any });
    mountWith([y], {
      sev_1: ev("sev_1", "src_mail_icloud", "Re: [org/app] 卡片移到最上方 (PR #227)", 0, key),
      sev_2: ev("sev_2", "src_mail_icloud", "[org/app] 卡片移到最上方 (PR #227)", 0, key),
      sev_3: ev("sev_3", "src_mail", "[org/app] 卡片移到最上方 (PR #227)", 0, key),
      sev_4: ev("sev_4", "src_mail", "Re: [org/app] 卡片移到最上方 (PR #227)", 0, { ...key, disposition: "attached" }),
      sev_5: ev("sev_5", "src_mail", "Re: [org/app] 卡片移到最上方 (PR #227)", 6, { ...key, disposition: "attached" }),
      sev_6: ev("sev_6", "src_github", "feat(desktop): 卡片移到最上方", 0, key),
    });
    const card = await screen.findByRole("article", { name: "审阅 PR #227" });
    await userEvent.click(within(card).getByText("合并自 6 条"));
    expect(await within(card).findByText("iCloud 邮件 2 条 · 邮件 3 条 · GitHub 1 条")).toBeInTheDocument();
    const [first, second] = within(card).getAllByRole("listitem", { name: "iCloud 邮件" });
    expect(first).toHaveTextContent("最先到，建出这条 · 原文 · 链接");
    expect(second).toHaveTextContent("链接相同（github.com/org/app/pull/227），规则合入这条 · 相似度：键相同，不用算 · 合并于");
    const mails = within(card).getAllByRole("listitem", { name: "邮件" });
    expect(mails[1]).toHaveTextContent("同一件事的后续消息，挂到这条 · 原文 · 链接");
    expect(within(card).getByRole("listitem", { name: "GitHub" })).toHaveTextContent("规则合入这条");
    expect(within(card).queryByRole("button", { name: "撤销合并" }), "规则当场合并的没有折叠组").toBeNull();
    expect(within(card).getAllByRole("button", { name: "拆出来" })).toHaveLength(5);
    expect(first).toHaveAttribute("title", "sev_1"); // 悬停看全值
    noIds();
  });

  it("改前：跨批的两跳串成一组——「评审…」连同它的 4 条（其中 1 条此前按标题与发件人合入它）→ 这条；撤销合并仍发 POST /items/{被折叠的那条}/unmerge", async () => {
    const sweep = (event: string, source: string, item: string, score: number, why: string) => ({ event, source, title: "x", by: "generate", score, why, batch: "mb_1", item, at: at(57) });
    const y = prop("itm_y", { title: "审阅 PR #227", origin: { source: "src_mail_icloud" }, proposal: { low_confidence: false,
      sources: ["sev_y", "sev_a1", "sev_a2", "sev_a3", "sev_a4", "sev_w1"],
      merges: [...["sev_a1", "sev_a2", "sev_a3", "sev_a4"].map((e, i) => sweep(e, i ? "src_mail" : "src_mail_icloud", "itm_x", 0.93, "都是 PR #227 的评审请求")),
        sweep("sev_w1", "src_github", "itm_w", 0.47, "同一个 PR 的平台通知")] } as any });
    const s = mountWith([y], {
      sev_y: ev("sev_y", "src_mail_icloud", "Re: [org/app] 卡片 (PR #227)", 0),
      sev_a1: ev("sev_a1", "src_mail_icloud", "[org/app] 卡片 (PR #227)", 0, { merge_key: "title:[org/app] 卡片 (pr #227)" }),
      sev_a2: ev("sev_a2", "src_mail", "[org/app] 卡片 (PR #227)", 0, { merge_key: "title:[org/app] 卡片 (pr #227)" }),
      sev_a3: ev("sev_a3", "src_mail", "Re: [org/app] 卡片 (PR #227)", 0, { disposition: "attached" }),
      sev_a4: ev("sev_a4", "src_mail", "Re: [org/app] 卡片 (PR #227)", 6, { disposition: "attached" }),
      sev_w1: ev("sev_w1", "src_github", "feat(desktop): 卡片", 0, { link: "https://github.com/org/app/pull/227" }),
    }, {
      "/v1/items/itm_x": { item: { id: "itm_x", phase: "dropped", title: "评审 PR #227", proposal: { low_confidence: false, sources: ["sev_a1", "sev_a2", "sev_a3", "sev_a4"],
        merges: [{ event: "sev_a2", source: "src_mail", title: "x", by: "merge_key", at: at(47) }] } } },
      "/v1/items/itm_w": { item: { id: "itm_w", phase: "dropped", title: "feat(desktop): 卡片", proposal: { low_confidence: false, sources: ["sev_w1"] } } },
    });
    const card = await screen.findByRole("article", { name: "审阅 PR #227" });
    await userEvent.click(within(card).getByText("合并自 6 条"));
    const x = await within(card).findByRole("listitem", { name: "「评审 PR #227」并进来的几条" });
    expect(x).toHaveTextContent("「评审 PR #227」连同 4 条消息 → 这条");
    expect(x).toHaveTextContent("那批自动归类 · 写作模型判断为同一件事，自动合并（与生成事项和建议相同） · 标题相似度 0.93");
    expect(x).toHaveTextContent("理由：都是 PR #227 的评审请求");
    const inner = within(x).getAllByRole("listitem");
    expect(inner.map((li) => li.getAttribute("aria-label"))).toEqual(["iCloud 邮件", "邮件", "邮件", "邮件"]);
    expect(inner[0]).toHaveTextContent("最先到，建出「评审 PR #227」");
    expect(inner[1]).toHaveTextContent("标题和发件人都相同，规则合入「评审 PR #227」 · 相似度：键相同，不用算 · 合并于");
    expect(inner[2]).toHaveTextContent("同一件事的后续消息，挂到「评审 PR #227」");
    const w = within(card).getByRole("listitem", { name: "「feat(desktop): 卡片」并进来的几条" });
    expect(w).toHaveTextContent("「feat(desktop): 卡片」连同 1 条消息 → 这条");
    expect(w).toHaveTextContent("标题相似度 0.47");
    expect(within(card).getAllByRole("listitem", { name: "iCloud 邮件" })[0]).toHaveTextContent("最先到，建出这条");
    noIds();
    await userEvent.click(within(x).getAllByRole("button", { name: "撤销合并" })[0]);
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/items/itm_x/unmerge")).toMatchObject({ method: "POST", csrf: "tok-1" }));
    expect(await screen.findByText(/已撤销合并，它回到了建议里/)).toBeInTheDocument();
  });

  it("修复后：折叠时被折那条名下的消息全部搬过来——平台上 PR 的 3 条更新随 pr.opened 一起进组，按到达先后列", async () => {
    const sweep = (event: string, source: string, item: string, score: number, why: string) => ({ event, source, title: "x", by: "generate", score, why, batch: "mb_1", item, at: at(57) });
    const ws = ["sev_w1", "sev_w2", "sev_w3", "sev_w4"];
    const y = prop("itm_y", { title: "审阅 PR #227", origin: { source: "src_mail_icloud" }, proposal: { low_confidence: false,
      sources: ["sev_y", "sev_a1", "sev_a2", "sev_a3", "sev_a4", ...ws],
      merges: [...["sev_a1", "sev_a2", "sev_a3", "sev_a4"].map((e, i) => sweep(e, i ? "src_mail" : "src_mail_icloud", "itm_x", 0.93, "都是 PR #227 的评审请求")),
        ...ws.map((e) => sweep(e, "src_github", "itm_w", 0.47, "同一个 PR 的平台通知"))] } as any });
    const gh = { link: "https://github.com/org/app/pull/227" };
    mountWith([y], {
      sev_y: ev("sev_y", "src_mail_icloud", "Re: [org/app] 卡片 (PR #227)", 0),
      sev_a1: ev("sev_a1", "src_mail_icloud", "[org/app] 卡片 (PR #227)", 0),
      sev_a2: ev("sev_a2", "src_mail", "[org/app] 卡片 (PR #227)", 0, { merge_key: "title:[org/app] 卡片 (pr #227)" }),
      sev_a3: ev("sev_a3", "src_mail", "Re: [org/app] 卡片 (PR #227)", 0, { disposition: "attached" }),
      sev_a4: ev("sev_a4", "src_mail", "Re: [org/app] 卡片 (PR #227)", 6, { disposition: "attached" }),
      sev_w1: ev("sev_w1", "src_github", "feat(desktop): 卡片", 0, gh),
      sev_w2: ev("sev_w2", "src_github", "PR #227 已合并", 31, { ...gh, disposition: "attached" }),
      sev_w3: ev("sev_w3", "src_github", "PR #227 有新提交", 31, { ...gh, disposition: "attached" }),
      sev_w4: ev("sev_w4", "src_github", "请你评审 PR #227", 32, { ...gh, disposition: "attached" }),
    }, {
      "/v1/items/itm_x": { item: { id: "itm_x", phase: "dropped", title: "评审 PR #227", proposal: { low_confidence: false, sources: ["sev_a1", "sev_a2", "sev_a3", "sev_a4"] } } },
      "/v1/items/itm_w": { item: { id: "itm_w", phase: "dropped", title: "feat(desktop): 卡片", proposal: { low_confidence: false, sources: ["sev_w1"] } } },
    });
    const card = await screen.findByRole("article", { name: "审阅 PR #227" });
    await userEvent.click(within(card).getByText("合并自 9 条"));
    expect(await within(card).findByText("iCloud 邮件 2 条 · 邮件 3 条 · GitHub 4 条")).toBeInTheDocument();
    const w = within(card).getByRole("listitem", { name: "「feat(desktop): 卡片」并进来的几条" });
    expect(w).toHaveTextContent("「feat(desktop): 卡片」连同 4 条消息 → 这条");
    const inner = within(w).getAllByRole("listitem");
    expect(inner.map((li) => li.getAttribute("title"))).toEqual(ws);
    expect(inner[0]).toHaveTextContent("feat(desktop): 卡片");
    expect(inner[0]).toHaveTextContent("最先到，建出「feat(desktop): 卡片」 · 原文 · 链接");
    expect(inner[1]).toHaveTextContent("PR #227 已合并");
    expect(inner[1]).toHaveTextContent("同一件事的后续消息，挂到「feat(desktop): 卡片」 · 原文 · 链接");
    expect(inner[3]).toHaveTextContent("请你评审 PR #227");
    expect(within(w).getByRole("button", { name: "撤销合并" })).toBeInTheDocument();
    noIds();
  });

});

// 降噪（主文档 §7.2）：需要拍板的置顶不折叠；代码托管通知默认收起、一键展开、同一对象合组；批量忽略二次确认、带幂等键、可撤销。
// 建议页的分组（主文档 §7.2）：分组由内核现算，随 GET /items?phase=proposed 的 groups 给出；本页只按它摆放、折叠与算条数。
describe("建议页按主题分组：组头、折叠、按组与跨组批量", () => {
  const PR7 = "/o/r/pull/7";
  const merged = { event: "sev_m7", type: "pr.merged", at: "2030-01-02T00:00:00Z" };
  const items = [
    { ...prop("dec", { title: "要不要接这个邀约", origin: { source: "src_mail_qq" } }), kind: "decision" } as P,
    prop("urg", { title: "今天 16:00 前回复", origin: { source: "src_mail_qq" }, proposal: { low_confidence: false, urgent: true } as any }),
    prop("c1", { title: "修复 main 分支 CI build 失败", origin: { source: "src_mail_qq" } }),
    prop("c2", { title: "[o/app] Run failed: ci - main", origin: { source: "src_mail_qq" } }),
    prop("r1", { title: "评审 PR #12：导出", origin: { source: "src_mail_qq" } }),
    prop("r2", { title: "PR #12 请求评审（再次提醒）", origin: { source: "src_gh" } }),
    prop("gh7", { title: "PR 7 开了", origin: { source: "src_gh" } }),
    prop("ml7", { title: "Re: PR 7 的邮件", origin: { source: "src_mail_qq" } }),
    prop("gh8", { title: "feat: 新页面", origin: { source: "src_gh" } }),
    prop("h1", { title: "调研 一", origin: { source: "agent:vault-migrate" } }),
    prop("h2", { title: "调研 二", origin: { source: "agent:vault-archive" } }),
    prop("m1", { title: "普通邮件一", origin: { source: "src_mail_qq" } }),
    prop("m2", { title: "普通邮件二", origin: { source: "src_mail_qq" } }),
  ].map((p, n) => ({ ...p, created_at: `2030-01-01T${String(n).padStart(2, "0")}:00:00Z` }));
  const at = (id: string) => items.find((i) => i.id === id)!.created_at as string;
  const g = (key: string, kind: string, ids: string[], extra: object = {}) => ({ key, kind, items: ids, first: at(ids[0]), last: at(ids[ids.length - 1]), ...extra });
  const origins = { gh7: { type: "pr.opened", object: PR7, ended: merged }, ml7: { type: "mail.received", object: PR7, ended: merged }, gh8: { type: "pr.opened", object: "/o/r/pull/8" } };
  const groups = [
    g("pinned", "pinned", ["dec", "urg"]),
    g("topic:ci_failure", "topic", ["c1", "c2"], { topic: "ci_failure" }),
    g("topic:review_request", "topic", ["r1", "r2"], { topic: "review_request", bundles: [["r1", "r2"]] }),
    g("hosted", "hosted", ["gh7", "ml7", "gh8"]),
    g("history", "history", ["h1", "h2"]),
    g("rest", "rest", ["m1", "m2"]),
  ];
  // 替身按 POST /proposals/batch 的契约应答：selected 逐条处理（接受时同一份的合进首条），结果带批次与撤销截止；undo 按批改回。
  function backend(batch?: (body: any, key: string) => Response | undefined, seed: Record<string, { batch?: string; reason?: string; at: string }> = {}) {
    let live = items.filter((i) => !seed[i.id]);
    const dismissed: Record<string, { batch?: string; reason?: string; at: string }> = { ...seed };
    const done: Record<string, string> = {};
    let n = 0;
    const calls: { method: string; path: string; body?: any; key?: string }[] = [];
    const impl = (async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? "GET";
      const body = init.body ? JSON.parse(init.body as string) : undefined;
      calls.push({ method, path: url, body, key: (init.headers as Record<string, string> | undefined)?.["Idempotency-Key"] });
      if (url === "/v1/projects") return json(200, { projects: [] });
      if (url === "/v1/sources") return json(200, { sources: [{ id: "src_gh", name: "GitHub" }, { id: "src_mail_qq", name: "QQ 邮箱" }] });
      const has = (id: string) => live.some((i) => i.id === id);
      if (url === "/v1/items?phase=proposed")
        return json(200, { items: live, last_rejections: {}, origins, groups: groups.map((x) => ({ ...x, items: x.items.filter(has) })).filter((x) => x.items.length) });
      if (url === "/v1/items?phase=dropped") return json(200, { items: items.filter((i) => dismissed[i.id]), last_rejections: {}, dismissals: dismissed });
      if (url === "/v1/proposals/batch") {
        const r = batch?.(body, calls.at(-1)!.key!);
        if (r) return r;
        if (body.mode === "undo") {
          const ids = [...Object.keys(dismissed).filter((id) => dismissed[id].batch === body.batch), ...Object.keys(done).filter((id) => done[id] === body.batch)];
          ids.forEach((id) => { delete dismissed[id]; delete done[id]; });
          live = items.filter((i) => live.includes(i) || ids.includes(i.id));
          return json(200, { results: ids.map((id) => ({ id, do: "undo", ok: true, batch: body.batch })) });
        }
        const b = "pb_" + String(++n).padStart(12, "0");
        const ids: string[] = body.mode === "selected" || body.mode === "ended" ? body.filter.ids : body.actions.map((a: any) => a.id);
        const ok = ids.filter((id) => body.mode !== "ended" || (origins as any)[id]?.ended);
        live = live.filter((i) => !ok.includes(i.id));
        if (body.do === "accept") ok.forEach((id) => (done[id] = b));
        else ok.forEach((id) => (dismissed[id] = { batch: b, reason: body.reason ?? "r", at: "2030-01-03T00:00:00Z" }));
        const until = body.do === "accept" ? { undo_until: new Date(Date.now() + 30 * 60e3).toISOString() } : {};
        return json(200, { results: ids.map((id) => (ok.includes(id)
          ? { id, do: body.do === "accept" && id === "r2" ? "merge" : body.do ?? "dismiss", ok: true, batch: b, ...(body.do === "accept" && id === "r2" && { into: "r1" }), ...until }
          : { id, do: "dismiss", ok: false, code: "conflict", why: "the upstream object is not verifiably merged or closed; left as is", batch: b })) });
      }
      return json(404, { code: "not_found", why: url, next: "x" });
    }) as unknown as typeof fetch;
    return { impl, calls };
  }
  const box = async (name: string) => (await screen.findByRole("group", { name })) as HTMLDetailsElement;
  const posts = (calls: { path: string; body?: any; key?: string }[]) => calls.filter((c) => c.path === "/v1/proposals/batch");

  it("需要拍板的置顶不折叠；每个主题组默认收起，组头是可读主题名、条数、最早与最新时间，悬停看完整说明；同一条只出现一次；不出现英文主题名、内核术语与裸 id", async () => {
    mount(backend().impl);
    const pinned = await screen.findByRole("region", { name: "需要你拍板" });
    expect(within(pinned).getAllByRole("article").map((a) => a.getAttribute("aria-label"))).toEqual(["要不要接这个邀约", "今天 16:00 前回复"]);
    expect(within(pinned).queryByRole("checkbox")).toBeNull(); // 需要拍板的不进批量
    const ci = await box("CI 失败通知");
    expect(ci.open).toBe(false);
    const head = ci.querySelector("summary")!;
    expect(head).toHaveTextContent(`CI 失败通知 · 2 条 · 最早 ${new Date(at("c1")).toLocaleString()} · 最新 ${new Date(at("c2")).toLocaleString()}`);
    expect(head.getAttribute("title")).toContain("标题写着构建或 CI 失败的通知");
    expect(head.getAttribute("title")).toContain("共 2 条");
    for (const name of ["PR 评审请求", "代码托管通知", "历史清单"]) expect((await box(name)).open).toBe(false);
    const rest = screen.getByRole("region", { name: "其余" });
    expect(within(rest).getAllByRole("article").map((a) => a.getAttribute("aria-label"))).toEqual(["普通邮件一", "普通邮件二"]);
    for (const i of items) expect(screen.getAllByRole("article", { name: i.title })).toHaveLength(1);
    // 展开后逐条可见，按时间先后
    await userEvent.click(head);
    expect(within(ci).getAllByRole("article").map((a) => a.getAttribute("aria-label"))).toEqual(["修复 main 分支 CI build 失败", "[o/app] Run failed: ci - main"]);
    const text = document.querySelector("main")!.textContent!;
    expect(text).not.toMatch(/src_|ci_failure|review_request|topic:|merge_key|pb_|\bc1\b|\br1\b|proposal/);
  });

  it("按组一键接受：确认里写明条数与会新建几个事项（同一件事的合成一个）；带幂等键发 selected accept；结果提示里能在时限内撤销", async () => {
    const s = backend();
    mount(s.impl);
    const rv = await box("PR 评审请求");
    await userEvent.click(rv.querySelector("summary")!);
    expect(rv).toHaveTextContent("其中 2 条指向同一件事（「评审 PR #12：导出」），接受时合成 1 个事项");
    await userEvent.click(within(rv).getByRole("button", { name: "接受这一组 2 条…" }));
    expect(within(rv).getByRole("group", { name: "确认批量处理" })).toHaveTextContent("将接受 2 条，新建 1 个事项（同一件事的 2 条合成 1 个）");
    expect(posts(s.calls)).toHaveLength(0);
    await userEvent.click(within(rv).getByRole("button", { name: "确认接受 2 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(1));
    expect(posts(s.calls)[0].body).toEqual({ mode: "selected", do: "accept", filter: { ids: ["r1", "r2"] } });
    expect(posts(s.calls)[0].key).toMatch(/^[0-9a-f-]{36}$/);
    const res = await screen.findByRole("status", { name: "批量处理结果" });
    expect(res).toHaveTextContent("已处理 2 条");
    await waitFor(() => expect(screen.queryByRole("group", { name: "PR 评审请求" })).toBeNull());
    await userEvent.click(within(res).getByRole("button", { name: /^撤销这一批（.+ 前可撤销）…$/ }));
    expect(within(res).getByRole("group", { name: "确认批量处理" })).toHaveTextContent("这批 2 条改回建议，合并的拆回；之后改过的不动");
    await userEvent.click(within(res).getByRole("button", { name: "确认撤销 2 条" }));
    await waitFor(() => expect(posts(s.calls).map((c) => c.body).at(-1)).toEqual({ mode: "undo", batch: "pb_000000000001" }));
    expect(await screen.findByRole("status", { name: "批量撤销" })).toHaveTextContent("已改回建议 2 条");
    expect(await box("PR 评审请求")).toBeInTheDocument(); // 回到原来的组
  });

  it("按组一键忽略：原因选填，填了随请求提交、不填不带；已忽略里按批列出", async () => {
    const s = backend();
    mount(s.impl);
    const ci = await box("CI 失败通知");
    await userEvent.click(ci.querySelector("summary")!);
    await userEvent.click(within(ci).getByRole("button", { name: "忽略这一组 2 条…" }));
    const ask = within(ci).getByRole("group", { name: "确认批量处理" });
    expect(ask).toHaveTextContent("将忽略 2 条；可在「已忽略」里按批撤销");
    await userEvent.type(within(ask).getByLabelText("忽略原因（选填）"), "已修好");
    await userEvent.click(within(ask).getByRole("button", { name: "确认忽略 2 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(1));
    expect(posts(s.calls)[0].body).toEqual({ mode: "selected", do: "dismiss", filter: { ids: ["c1", "c2"] }, reason: "已修好" });
    const hist = await box("历史清单");
    await userEvent.click(hist.querySelector("summary")!);
    expect(within(within(hist).getByRole("region", { name: "agent:vault-migrate" })).getAllByRole("article")).toHaveLength(1);
    await userEvent.click(within(hist).getByRole("button", { name: "忽略这一组 2 条…" }));
    await userEvent.click(within(hist).getByRole("button", { name: "确认忽略 2 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(2));
    expect(posts(s.calls)[1].body).toEqual({ mode: "selected", do: "dismiss", filter: { ids: ["h1", "h2"] } });
    await userEvent.selectOptions(screen.getByLabelText("显示"), "ignored");
    const shown = await screen.findAllByRole("region", { name: `${new Date("2030-01-03T00:00:00Z").toLocaleString()} 批量忽略 2 条` });
    expect(shown).toHaveLength(2); // 两次批量各一批
    expect(shown[0]).toHaveTextContent("理由：已修好");
  });

  it("跨组多选：勾选几组里的几条与其余的一条，确认写明新建几个事项（只选到同一件事的一条时不合并）；一次请求处理所选", async () => {
    const s = backend();
    mount(s.impl);
    for (const name of ["CI 失败通知", "PR 评审请求"]) await userEvent.click((await box(name)).querySelector("summary")!);
    await userEvent.click(screen.getByRole("checkbox", { name: "选中「修复 main 分支 CI build 失败」" }));
    await userEvent.click(screen.getByRole("checkbox", { name: "选中「评审 PR #12：导出」" }));
    await userEvent.click(screen.getByRole("checkbox", { name: "选中「普通邮件一」" }));
    const bar = screen.getByRole("region", { name: "已选中的建议" });
    expect(bar).toHaveTextContent("已选 3 条");
    await userEvent.click(within(bar).getByRole("button", { name: "接受所选 3 条…" }));
    expect(within(bar).getByRole("group", { name: "确认批量处理" })).toHaveTextContent("将接受 3 条，新建 3 个事项（每条 1 个）");
    await userEvent.click(within(bar).getByRole("button", { name: "取消" }));
    await userEvent.click(screen.getByRole("checkbox", { name: "选中「PR #12 请求评审（再次提醒）」" }));
    await userEvent.click(within(bar).getByRole("button", { name: "接受所选 4 条…" }));
    expect(within(bar).getByRole("group", { name: "确认批量处理" })).toHaveTextContent("将接受 4 条，新建 3 个事项（同一件事的 2 条合成 1 个）");
    await userEvent.click(within(bar).getByRole("button", { name: "确认接受 4 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(1));
    expect(posts(s.calls)[0].body).toEqual({ mode: "selected", do: "accept", filter: { ids: ["c1", "r1", "m1", "r2"] } });
    await waitFor(() => expect(screen.queryByRole("region", { name: "已选中的建议" })).toBeNull()); // 处理完清空选择
  });

  it("多选操作条：在「其余」里勾一条就出现在列表之后（吸底）；有全选与取消选择，写明拍板项不在多选里；全选后批量忽略、批量并入都生效", async () => {
    const s = backend();
    const impl = (async (url: string, init?: RequestInit) =>
      url === "/v1/items?phase=open" ? json(200, { items: [{ id: "t3", phase: "open", title: "T3 事项" }] }) : s.impl(url, init)) as unknown as typeof fetch;
    mount(impl);
    const rest = await screen.findByRole("region", { name: "其余" });
    expect(screen.queryByRole("region", { name: "已选中的建议" })).toBeNull();
    await userEvent.click(within(rest).getByRole("checkbox", { name: "选中「普通邮件一」" }));
    const bar = screen.getByRole("region", { name: "已选中的建议" });
    expect(bar).toHaveClass("sticky-bar");
    // 放在所有列表之后：sticky 的 bottom 才能把它钉在视口底部
    expect(rest.compareDocumentPosition(bar) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(bar).toHaveTextContent("已选 1 条");
    expect(bar).toHaveTextContent("「需要你拍板」的建议不在多选里，请逐条处理");
    await userEvent.click(within(bar).getByRole("button", { name: "取消选择" }));
    expect(screen.queryByRole("region", { name: "已选中的建议" })).toBeNull();

    await userEvent.click(within(rest).getByRole("checkbox", { name: "选中「普通邮件二」" }));
    await userEvent.click(within(screen.getByRole("region", { name: "已选中的建议" })).getByRole("button", { name: /^全选（\d+ 条）$/ }));
    const all = screen.getByRole("region", { name: "已选中的建议" });
    const n = items.length - 2; // 两条拍板项不可选
    expect(all).toHaveTextContent(`已选 ${n} 条`);
    expect(within(all).queryByRole("button", { name: /^全选/ })).toBeNull();
    await userEvent.click(within(all).getByRole("button", { name: `忽略所选 ${n} 条…` }));
    await userEvent.click(within(all).getByRole("button", { name: `确认忽略 ${n} 条` }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(1));
    expect(posts(s.calls)[0].body.mode).toBe("selected");
    expect(posts(s.calls)[0].body.do).toBe("dismiss");
    expect(posts(s.calls)[0].body.filter.ids).toHaveLength(n);
    await userEvent.click(within(await screen.findByRole("status", { name: "批量处理结果" })).getByRole("button", { name: "撤销" }));
    await userEvent.click(screen.getByRole("button", { name: `确认撤销 ${n} 条` }));
    await screen.findByRole("status", { name: "批量撤销" });

    const rest2 = await screen.findByRole("region", { name: "其余" });
    await userEvent.click(within(rest2).getByRole("checkbox", { name: "选中「普通邮件一」" }));
    await userEvent.click(within(rest2).getByRole("checkbox", { name: "选中「普通邮件二」" }));
    const bar2 = screen.getByRole("region", { name: "已选中的建议" });
    await userEvent.click(within(bar2).getByRole("button", { name: "所选 2 条并入已有事项…" }));
    const combo = within(bar2).getByRole("combobox", { name: "补到哪个事项" });
    await waitFor(() => expect(combo).not.toBeDisabled());
    await userEvent.click(combo);
    await userEvent.click(await within(bar2).findByRole("option", { name: "T3 事项" }));
    expect(bar2).toHaveTextContent("并入不能按批撤销");
    await userEvent.click(within(bar2).getByRole("button", { name: "确认并入 2 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(3));
    expect(posts(s.calls)[2].body).toEqual({ mode: "explicit", actions: [{ id: "m1", do: "attach", to: "t3" }, { id: "m2", do: "attach", to: "t3" }] });
    expect(posts(s.calls)[2].key).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("建议标题可点：进同一个事项详情，返回回到建议页；操作按钮不变", async () => {
    mount(backend().impl);
    const rest = await screen.findByRole("region", { name: "其余" });
    const card = within(rest).getByRole("article", { name: "普通邮件一" });
    expect(within(card).getByRole("link", { name: "普通邮件一" })).toHaveAttribute("href", "/items/m1");
    for (const n of ["接受", "忽略", "补到已有事项"]) expect(within(card).getByRole("button", { name: n })).toBeInTheDocument();
  });

  it("跳过的逐条写明原因（可读标签，悬停看服务端原文）；没有确知结果时留在确认里，重发用同一个幂等键", async () => {
    let fail = true;
    const s = backend((body) => {
      if (body.mode !== "selected") return undefined;
      if (fail) return json(500, { code: "internal", why: "boom", next: "retry" });
      return json(200, { results: [{ id: "c1", do: "dismiss", ok: true, batch: "pb_000000000009" }, { id: "c2", do: "dismiss", ok: false, skip: "handled", code: "conflict", why: "the item is not a pending proposal", batch: "pb_000000000009" }] });
    });
    mount(s.impl);
    const ci = await box("CI 失败通知");
    await userEvent.click(ci.querySelector("summary")!);
    await userEvent.click(within(ci).getByRole("button", { name: "忽略这一组 2 条…" }));
    await userEvent.click(within(ci).getByRole("button", { name: "确认忽略 2 条" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    fail = false;
    await userEvent.click(within(ci).getByRole("button", { name: "确认忽略 2 条" }));
    const res = await screen.findByRole("status", { name: "批量处理结果" });
    expect(res).toHaveTextContent("已处理 1 条，跳过 1 条");
    const row = within(res).getByRole("listitem");
    expect(row).toHaveTextContent("[o/app] Run failed: ci - main：别处已经处理了，跳过");
    expect(row).toHaveAttribute("title", "the item is not a pending proposal");
    expect(posts(s.calls)).toHaveLength(2);
    expect(posts(s.calls)[1].key).toBe(posts(s.calls)[0].key);
    expect(within(res).getByRole("button", { name: "撤销" })).toBeInTheDocument(); // 只有忽略：不限时
  });

  it("代码托管通知：同一 PR 的合成一小组，组头写可读编号与已合并时间（悬停看路径），组内列出来源与时间；忽略已合并或关闭的照旧", async () => {
    const s = backend();
    mount(s.impl);
    const hosted = await box("代码托管通知");
    await userEvent.click(hosted.querySelector("summary")!);
    const pr = within(hosted).getByRole("region", { name: "PR #7" });
    const h = within(pr).getAllByRole("heading")[0];
    expect(h).toHaveTextContent("PR #7 · 2 条 · 已合并");
    expect(h).toHaveAttribute("title", PR7);
    const rows = within(within(pr).getByRole("list", { name: "这一组的来源与时间" })).getAllByRole("listitem");
    expect(rows.map((r) => r.textContent)).toEqual([
      `GitHub · ${new Date(at("gh7")).toLocaleString()} · PR 7 开了`,
      `QQ 邮箱 · ${new Date(at("ml7")).toLocaleString()} · Re: PR 7 的邮件`,
    ]);
    await userEvent.click(within(hosted).getByRole("button", { name: "忽略已合并或关闭的 2 条…" }));
    expect(within(hosted).getByRole("group", { name: "确认批量处理" })).toHaveTextContent("将忽略已合并 2 条、已关闭 0 条，依据事件写进理由；另有 1 条拿不准，不动");
    await userEvent.click(within(hosted).getByRole("button", { name: "确认忽略 2 条" }));
    await waitFor(() => expect(posts(s.calls)).toHaveLength(1));
    expect(posts(s.calls)[0].body).toEqual({ mode: "ended", filter: { ids: ["gh7", "ml7"] } });
  });


  it("已忽略：按批列出，按批撤销要二次确认；撤销后回到原来的组与折叠", async () => {
    const when = "2030-01-03T08:00:00Z";
    const s = backend(undefined, { c1: { batch: "pb_aaaaaaaaaaaa", reason: "已修好", at: when }, c2: { batch: "pb_aaaaaaaaaaaa", reason: "已修好", at: when }, m2: { reason: "不需要", at: "2030-01-01T08:00:00Z" } });
    mount(s.impl);
    await screen.findByRole("region", { name: "其余" });
    expect(screen.queryByRole("group", { name: "CI 失败通知" })).toBeNull();
    await userEvent.selectOptions(screen.getByLabelText("显示"), "ignored");
    const batch = await screen.findByRole("region", { name: `${new Date(when).toLocaleString()} 批量忽略 2 条` });
    expect(batch).toHaveTextContent("理由：已修好");
    expect(within(screen.getByRole("region", { name: "逐条忽略的 1 条" })).queryByRole("button")).toBeNull();
    await userEvent.click(within(batch).getByRole("button", { name: "撤销这一批（2 条）…" }));
    expect(posts(s.calls)).toHaveLength(0);
    await userEvent.click(within(batch).getByRole("button", { name: "确认撤销 2 条" }));
    await waitFor(() => expect(posts(s.calls).map((c) => c.body)).toEqual([{ mode: "undo", batch: "pb_aaaaaaaaaaaa" }]));
    await userEvent.selectOptions(screen.getByLabelText("显示"), "pending");
    const ci = await box("CI 失败通知");
    expect(ci.open).toBe(false);
    expect(within(ci).getAllByRole("article")).toHaveLength(2);
  });

  it("旧服务端没给分组时：全部逐条列出，一条都不折叠", async () => {
    mount(server(items.filter((i) => ["m1", "m2", "c1", "c2"].includes(i.id))).impl);
    await screen.findByRole("article", { name: "普通邮件一" });
    expect(screen.queryAllByRole("group")).toHaveLength(0);
    expect(screen.getAllByRole("article")).toHaveLength(4);
  });
});

describe("整合出来的那条能看到从哪几条合来（§9.3）", () => {
  it("整合的卡片列出原标题、原摘要与原消息，撤销提示整组还原", async () => {
    const items = [
      prop("p220", { title: "aiteam PR #220 评审请求", origin: { source: "src_mail_qq" }, proposal: { low_confidence: false,
        integrated: { title: "评审 aiteam PR #220", summary: "原摘要", members: ["p220", "x220"], at: "2030-01-02T00:00:00Z" },
        absorbed: [{ item: "x220", title: "审阅 PR #220：企业端技能", summary: "BflyT 请你审阅 PR #220", events: ["sev_a", "sev_b"], source: "src_mail_qq", action: "merge", at: "2030-01-02T00:00:00Z" }] } as any }),
    ];
    mount(server(items).impl);
    const card = await screen.findByRole("article", { name: "aiteam PR #220 评审请求" });
    await userEvent.click(within(card).getByText("合并自 2 条"));
    const row = within(card).getByRole("listitem", { name: "审阅 PR #220：企业端技能" });
    expect(within(row).getByRole("link", { name: "看原消息（2）" })).toHaveAttribute("href", "/sources/events/sev_a");
    expect(within(row).getByRole("link", { name: "审阅 PR #220：企业端技能" })).toHaveAttribute("href", "/items/x220");
    expect(within(row).getByRole("button", { name: "撤销合并" })).toHaveAttribute("title", expect.stringContaining("整组还原"));
  });

  it("建议卡片展示归属项目；改选项目发送 PATCH /v1/items/{id} 带 If-Match 并刷新后再接受", async () => {
    const patches: { path: string; body: any; ifMatch: string | null }[] = [];
    let items: (P & { version: number })[] = [{ ...prop("p1", { title: "整理文档", project: "prj_inbox" }), version: 3 }];
    const base = server([]);
    const impl = (async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? "GET";
      if (url === "/v1/projects") {
        return json(200, { projects: [{ id: "prj_inbox", name: "Inbox", system_role: "inbox" }, { id: "prj_apa", name: "APA" }] });
      }
      if (url === "/v1/items?phase=proposed") {
        return json(200, { items, last_rejections: {} });
      }
      if (url === "/v1/items/p1" && method === "PATCH") {
        const body = JSON.parse(init.body as string);
        patches.push({ path: url, body, ifMatch: (init.headers as Record<string, string> | undefined)?.["If-Match"] ?? null });
        items = [{ ...items[0], project: body.project, version: 4 }];
        return json(200, { id: "p1", version: 4 });
      }
      if (url === "/v1/items/p1/accept" && method === "POST") {
        const accepted = items[0];
        items = [];
        expect(accepted.project).toBe("prj_apa");
        return json(200, { id: "p1", version: 5, replayed: false });
      }
      return base.impl(url, init);
    }) as unknown as typeof fetch;
    mount(impl);
    const card = (await screen.findByText("整理文档")).closest("article")!;
    const pick = within(card).getByLabelText("修改「整理文档」的归属项目");
    expect(pick).toHaveValue("prj_inbox");
    await userEvent.selectOptions(pick, "prj_apa");
    await waitFor(() => expect(patches).toEqual([{ path: "/v1/items/p1", body: { project: "prj_apa", reason: "在建议页调整归属项目" }, ifMatch: "3" }]));
    await userEvent.click(within(card).getByRole("button", { name: "接受" }));
    await userEvent.click(within(card).getByRole("button", { name: "确认接受" }));
    expect(await screen.findByText("建议都处理完了")).toBeInTheDocument();
  });
});

describe("建议页瘦身：单一「合并自 N 条」与 360px 窄屏（主文档 §7.2）", () => {
  const at = "2030-01-01T00:00:00Z";
  const absorbed = [
    { item: "itm_a", title: "修复清理脚本并验证", source: "src_mail_qq", ref: "https://git.example/org/web/pull/9", created_at: at, action: "merge", at },
    { item: "itm_b", title: "手动验证清理结果", events: ["sev_b"], source: "src_mail_qq", created_at: at, action: "merge", at },
  ];
  const items = [
    prop("m", { title: "建议 m", origin: { source: "src_mail_qq" }, proposal: { low_confidence: false, absorb: undefined, absorbed } as any }),
    prop("a", { title: "建议 a", origin: { source: "src_mail_qq" }, proposal: { low_confidence: false, sources: ["e1"] } }),
  ];
  const mountCards = () => mount(server(items).impl);

  it("合并过的卡片只有一个「合并自 N 条」折叠块：点开原地列源建议，再点收起；单条的建议不显示徽章", async () => {
    mountCards();
    const m = await screen.findByRole("article", { name: "建议 m" });
    const folds = m.querySelectorAll("details");
    expect(folds).toHaveLength(1); // 不再同时出现「从 N 条建议合来」与「N 条消息 → 这一条」两个块
    const fold = m.querySelector("details")!;
    expect(within(fold).getByText("合并自 3 条")).toBeInTheDocument(); // 载体自己 + 2 条被折叠的
    expect(fold.open).toBe(false);
    await userEvent.click(within(fold).getByText("合并自 3 条"));
    expect(fold.open).toBe(true);
    expect(within(m).getByRole("listitem", { name: "修复清理脚本并验证" })).toHaveTextContent("QQ 邮箱 · 建于");
    expect(within(m).getByRole("listitem", { name: "手动验证清理结果" })).toHaveTextContent("看原消息（1）");
    await userEvent.click(within(fold).getByText("合并自 3 条"));
    expect(fold.open).toBe(false);
    const a = screen.getByRole("article", { name: "建议 a" });
    expect(within(a).queryByText(/合并自/)).toBeNull();
  });

  it("360px：卡上只并排接受、忽略、更多三个按钮；次要动作进「更多」菜单，方向键进出、Esc 归还焦点", async () => {
    const mm = window.matchMedia;
    window.matchMedia = ((q: string) => ({ matches: true, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
    try {
      const s = server(items);
      const base = s.impl;
      const impl = (async (url: string, init: RequestInit = {}) => {
        if (url === "/v1/projects") return json(200, { projects: [{ id: "prj_apa", name: "APA" }] });
        return base(url, init);
      }) as unknown as typeof fetch;
      mount(impl);
      const card = await screen.findByRole("article", { name: "建议 m" });
      const actions = card.querySelector(".actions")!;
      expect(within(actions as HTMLElement).getAllByRole("button").map((b) => b.textContent)).toEqual(["接受", "忽略", "更多"]);
      // 展开「合并自 N 条」时也不横向溢出：每一行都是 act-row > div（把长标题与链接限制在卡片宽度内）
      expect(actions).toHaveClass("card-actions");
      await userEvent.click(within(card).getByText("合并自 3 条"));
      for (const li of within(card).getAllByRole("listitem")) expect(li.querySelector(":scope > div")).not.toBeNull();
      expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(360);
      const more = within(actions as HTMLElement).getByRole("button", { name: "更多" });
      more.focus();
      await userEvent.keyboard("{ArrowDown}");
      const menu = await screen.findByRole("menu", { name: "「建议 m」的更多操作" });
      expect(document.activeElement).toBe(within(menu).getByRole("menuitem", { name: "补到已有事项" }));
      await userEvent.keyboard("{ArrowDown}");
      expect(document.activeElement).toBe(within(menu).getByRole("menuitem", { name: "目标项目" }));
      await userEvent.keyboard("{Home}");
      expect(document.activeElement).toBe(within(menu).getByRole("menuitem", { name: "补到已有事项" }));
      await userEvent.keyboard("{End}");
      expect(document.activeElement).toBe(within(menu).getByRole("menuitem", { name: "目标项目" }));
      await userEvent.keyboard("{Escape}");
      expect(screen.queryByRole("menu")).toBeNull();
      expect(document.activeElement).toBe(more);
      // 选「目标项目」后展开就地选择器（自动聚焦），不换页
      await userEvent.click(more);
      await userEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "目标项目" }));
      const pick = within(card).getByLabelText("修改「建议 m」的归属项目");
      expect(pick).toHaveValue("");
      expect(document.activeElement).toBe(pick);
    } finally {
      window.matchMedia = mm;
    }
  });

  it("地址带 ?project= 时只列该项目的建议，顶部写正在筛并可一键清除", async () => {
    const user = userEvent.setup();
    mount(server([prop("a", { project: "prj_apa", title: "APA 的建议" }), prop("b", { project: "prj_other", title: "别处的建议" })]).impl, "/proposals?project=prj_apa");
    expect(await screen.findByText("APA 的建议")).toBeInTheDocument();
    expect(screen.queryByText("别处的建议")).toBeNull();
    const bar = screen.getByLabelText("正在筛：");
    expect(bar).toHaveTextContent("项目：");
    expect(screen.getByLabelText("项目")).toHaveValue("prj_apa");
    await user.click(within(bar).getByRole("button", { name: "清除全部" }));
    expect(await screen.findByText("别处的建议")).toBeInTheDocument();
    expect(screen.queryByLabelText("正在筛：")).toBeNull();
  });

  it("筛选下一条都没有时说明并给清除筛选", async () => {
    const user = userEvent.setup();
    mount(server([prop("b", { project: "prj_other", title: "别处的建议" })]).impl, "/proposals?project=prj_apa");
    await user.click(await screen.findByRole("button", { name: "清除筛选" }));
    expect(await screen.findByText("别处的建议")).toBeInTheDocument();
  });
});
