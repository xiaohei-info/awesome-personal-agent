import { withSession } from "../../app/test-session";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { resetToasts, undoLatest } from "../../app/ui";
import { feature } from "./index";

// 看板（界面设计 §9.4、决定 115）：列规则、拖放与「移到…」、撤销、窄屏。替身按 api/items 的契约应答，
// 进入条件照内核：进等待要 waiting_on，委派进完成要 evidence，进等你决定要已有问题。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, any>;
const mk = (id: string, over: It = {}): It => ({ id, phase: "open", version: 1, kind: "task", title: "事项 " + id, project: "p-work", ...over });

function server(list: It[]) {
  const items = new Map(list.map((i) => [i.id, { ...i }]));
  const calls: { method: string; path: string; body?: any; ifMatch?: string }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    calls.push({ method, path: url, body, ifMatch: (init.headers as Record<string, string> | undefined)?.["If-Match"] });
    if (url === "/v1/projects") return json(200, { projects: [{ id: "p-work", name: "工作" }] });
    if (url === "/v1/items?phase=done") return json(200, { items: [...items.values()].filter((i) => i.phase === "done"), done_at: Object.fromEntries([...items.values()].filter((i) => i.done_at).map((i) => [i.id, i.done_at])) });
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items: [...items.values()] });
    const m = /^\/v1\/items\/([^/]+)(\/transition)?$/.exec(url);
    const it = m && items.get(m[1]);
    if (!it) return json(404, { code: "not_found", why: "no route", next: "x" });
    if (method === "GET") return json(200, { item: it, relations: [] });
    if ((init.headers as Record<string, string>)["If-Match"] !== String(it.version)) return json(409, { code: "conflict", why: "version mismatch", next: "reload" });
    if (body.to === "waiting" && !body.waiting_on?.ref) return json(400, { code: "invalid_request", why: "waiting_on is required", next: "x" });
    if (body.to === "done" && it.kind === "delegation" && !body.evidence) return json(400, { code: "invalid_request", why: "evidence is required", next: "x" });
    it.phase = body.to;
    it.waiting_on = body.waiting_on;
    it.version++;
    return json(200, { id: it.id, version: it.version });
  }) as unknown as typeof fetch;
  return { impl, calls, items };
}

function Where() {
  return <output data-testid="where">{useLocation().search}</output>;
}
function mount(f: typeof fetch, path = "/items?layout=board") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[path]}><App features={[feature]} fetchImpl={withSession(f)} /><Where /></MemoryRouter>);
}
const writes = (s: ReturnType<typeof server>) => s.calls.filter((c) => c.method !== "GET");
const col = (name: string) => screen.getByRole("region", { name });
const card = (title: string) => screen.getByRole("link", { name: title }).closest("li")!;
const drag = (title: string, to: string) => {
  const data = new Map<string, string>();
  const dataTransfer = { setData: (k: string, v: string) => data.set(k, v), getData: (k: string) => data.get(k) ?? "", effectAllowed: "", dropEffect: "" };
  fireEvent.dragStart(card(title), { dataTransfer });
  fireEvent.dragOver(col(to), { dataTransfer });
  fireEvent.drop(col(to), { dataTransfer });
};
beforeEach(() => { sessionStorage.clear(); resetToasts(); });

describe("事项看板", () => {
  it("列表与看板可切换，选择记在地址 layout=board；列按阶段，等你决定在最左；建议只给条数；已放下默认隐藏", async () => {
    const user = userEvent.setup();
    mount(server([mk("a", { title: "甲" }), mk("q", { phase: "needs_input", title: "选供应商" }), mk("p", { phase: "proposed", title: "新建议" }), mk("x", { phase: "dropped", title: "不做了" })]).impl, "/items");
    await user.click(await screen.findByRole("button", { name: "看板" }));
    expect(screen.getByTestId("where")).toHaveTextContent("layout=board");
    const board = await screen.findByRole("group", { name: "看板" });
    expect(within(board).getAllByRole("region").map((r) => r.getAttribute("aria-label"))).toEqual(["等你决定", "待验收", "进行中", "等待", "已完成", "建议"]);
    expect(within(col("进行中")).getByRole("link", { name: "甲" })).toBeInTheDocument();
    expect(within(col("建议")).queryByRole("link", { name: "新建议" })).toBeNull();
    expect(within(col("建议")).getByRole("link", { name: "去看建议" })).toHaveAttribute("href", "/proposals");
    expect(within(col("等你决定")).getByRole("link", { name: "去回答" })).toBeInTheDocument();
    expect(screen.queryByText("不做了")).toBeNull();
    await user.click(screen.getByRole("checkbox", { name: "显示已放下" }));
    expect(within(col("已放下")).getByRole("link", { name: "不做了" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "列表" }));
    expect(screen.getByTestId("where")).not.toHaveTextContent("layout=board");
  });

  it("拖到进行中以外的列走 transition（If-Match、看板理由）；撤销是反向转移回原阶段", async () => {
    const s = server([mk("a", { title: "甲", version: 3, phase: "waiting", waiting_on: { kind: "human", ref: "老王" } })]);
    mount(s.impl);
    await screen.findByRole("link", { name: "甲" });
    drag("甲", "进行中");
    await waitFor(() => expect(writes(s)[0]).toEqual({ method: "POST", path: "/v1/items/a/transition", body: { to: "open", reason: "在事项列表的看板上移动" }, ifMatch: "3" }));
    await waitFor(() => expect(within(col("进行中")).getByRole("link", { name: "甲" })).toBeInTheDocument());
    await act(async () => void undoLatest());
    await waitFor(() => expect(writes(s)[1]).toMatchObject({ body: { to: "waiting", waiting_on: { kind: "human", ref: "老王" } }, ifMatch: "4" }));
    await waitFor(() => expect(within(col("等待")).getByRole("link", { name: "甲" })).toBeInTheDocument());
  });

  it("等你决定与待验收不能拖入拖出，建议不能拖入；不发请求、给出原因", async () => {
    const s = server([mk("a", { title: "甲" }), mk("q", { phase: "needs_input", title: "选供应商" }), mk("r", { phase: "review", title: "交回的活" })]);
    mount(s.impl);
    await screen.findByRole("link", { name: "甲" });
    expect(card("选供应商")).not.toHaveAttribute("draggable");
    drag("甲", "等你决定");
    expect(await screen.findByText("需要先有问题，不能拖进等你决定")).toBeInTheDocument();
    drag("甲", "建议");
    expect(await screen.findByText("不能拖回建议")).toBeInTheDocument();
    expect(within(card("选供应商")).queryByRole("button", { name: "移到…" })).toBeNull();
    expect(card("交回的活")).not.toHaveAttribute("draggable");
    expect(within(card("交回的活")).getByRole("link", { name: "去验收" })).toHaveAttribute("href", "/items/r");
    expect(within(card("交回的活")).queryByRole("button", { name: "移到…" })).toBeNull();
    drag("甲", "待验收");
    expect(await screen.findByText("待验收由执行者做完交回，不能拖进来")).toBeInTheDocument();
    expect(writes(s)).toEqual([]);
  });

  it("拖到等待：松手时选等谁，取消就留在原处；委派拖到已完成要填完成依据；放下先确认", async () => {
    const user = userEvent.setup();
    const s = server([mk("a", { title: "甲" }), mk("d", { title: "委派活", kind: "delegation" }), mk("c", { title: "丙" })]);
    mount(s.impl);
    await screen.findByRole("link", { name: "甲" });
    drag("甲", "等待");
    const ask = await screen.findByRole("dialog", { name: "把「甲」移到等待" });
    await user.click(within(ask).getByRole("button", { name: "取消" }));
    expect(writes(s)).toEqual([]);
    expect(within(col("进行中")).getByRole("link", { name: "甲" })).toBeInTheDocument();

    drag("甲", "等待");
    const ask2 = await screen.findByRole("dialog", { name: "把「甲」移到等待" });
    await user.type(within(ask2).getByLabelText("等待对象"), "供应商");
    await user.click(within(ask2).getByRole("button", { name: "移到等待" }));
    await waitFor(() => expect(writes(s)[0].body).toMatchObject({ to: "waiting", waiting_on: { kind: "human", ref: "供应商" } }));
    await waitFor(() => expect(within(col("等待")).getByRole("link", { name: "甲" })).toBeInTheDocument());

    drag("委派活", "已完成");
    const ev = await screen.findByRole("dialog", { name: "把「委派活」移到已完成" });
    await user.type(within(ev).getByLabelText("结果证据"), "https://x.example/pr/1");
    await user.click(within(ev).getByRole("button", { name: "移到已完成" }));
    await waitFor(() => expect(writes(s)[1].body).toMatchObject({ to: "done", evidence: "https://x.example/pr/1" }));

    // 「移到…」菜单（键盘与读屏也能用）：放下先确认。
    await user.click(within(card("丙")).getByRole("button", { name: "移到…" }));
    await user.click(screen.getByRole("menuitem", { name: "已放下" }));
    const drop = await screen.findByRole("dialog", { name: "把「丙」移到已放下" });
    expect(drop).toHaveTextContent("不会真正抹掉记录");
    await user.click(within(drop).getByRole("button", { name: "移到已放下" }));
    await waitFor(() => expect(writes(s)[2].body).toMatchObject({ to: "dropped" }));
  });

  it("失败（版本冲突）时卡片回到服务端的阶段并显示原因", async () => {
    const s = server([mk("a", { title: "甲" })]);
    mount(s.impl);
    await screen.findByRole("link", { name: "甲" });
    s.items.get("a")!.version = 9; // 别处刚改过
    drag("甲", "已完成");
    expect(await screen.findByText(/version mismatch/)).toBeInTheDocument();
    await waitFor(() => expect(within(col("进行中")).getByRole("link", { name: "甲" })).toBeInTheDocument());
  });

  it("已完成只显示最近完成的 20 件", async () => {
    const done = Array.from({ length: 25 }, (_, n) => mk("d" + n, { phase: "done", title: "完成 " + n, done_at: `2030-01-${String(n + 1).padStart(2, "0")}T00:00:00Z` }));
    mount(server(done).impl);
    const c = await screen.findByRole("region", { name: "已完成" });
    await waitFor(() => expect(within(c).getByText("共 25 件，只显示最近完成的 20 件")).toBeInTheDocument());
    await waitFor(() => expect(within(c).queryByRole("link", { name: "完成 0", hidden: true })).toBeNull());
    expect(within(c).getByRole("link", { name: "完成 24", hidden: true })).toBeInTheDocument();
  });

  it("窄屏：各列竖排，卡片不可拖，只用「移到…」", async () => {
    const mq = window.matchMedia;
    window.matchMedia = ((q: string) => ({ matches: true, media: q, addEventListener: () => {}, removeEventListener: () => {} })) as unknown as typeof window.matchMedia;
    try {
      const user = userEvent.setup();
      const s = server([mk("a", { title: "甲" })]);
      mount(s.impl);
      const board = await screen.findByRole("group", { name: "看板" });
      expect(board).toHaveClass("narrow");
      expect(card("甲")).not.toHaveAttribute("draggable");
      await user.click(within(card("甲")).getByRole("button", { name: "移到…" }));
      await user.click(screen.getByRole("menuitem", { name: "已完成" }));
      await waitFor(() => expect(writes(s)[0].body).toMatchObject({ to: "done" }));
    } finally {
      window.matchMedia = mq;
    }
  });
});
