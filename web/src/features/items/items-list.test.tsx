import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 事项列表 = 工作台任务库的对等页：按项目分组、先阶段后优先级的默认排序、行上排时间 / 记进展 / 完成，写完原位反映。
// 替身按 api/items 的契约应答：GET /items、GET /items/{id}、PATCH（If-Match）、POST transition。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, any>;
const mk = (id: string, over: It = {}): It => ({ id, phase: "open", version: 1, kind: "task", title: "事项 " + id, ...over });

function server(list: It[]) {
  const items = new Map(list.map((i) => [i.id, { ...i }]));
  const calls: { method: string; path: string; body?: any; ifMatch?: string }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    calls.push({ method, path: url, body, ifMatch: (init.headers as Record<string, string> | undefined)?.["If-Match"] });
    if (url === "/v1/projects") return json(200, { projects: [{ id: "p-work", name: "工作" }, { id: "p-home", name: "家务" }] });
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items: [...items.values()] });
    const m = /^\/v1\/items\/([^/]+)(\/transition|\/comments)?$/.exec(url);
    const it = m && items.get(m[1]);
    if (!it) return json(404, { code: "not_found", why: "no route", next: "x" });
    if (method === "GET") return json(200, { item: it, relations: [] });
    if (m![2] === "/comments") return json(201, { id: it.id });
    if (m![2]) it.phase = body.to;
    else for (const [k, v] of Object.entries(body)) if (k !== "reason") it[k] = v;
    it.version++;
    return json(200, { id: it.id, version: it.version });
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function Where() {
  return <output data-testid="where">{useLocation().search}</output>;
}
// 默认打开是「进行中」；这里的用例看全部阶段，从「全部」进（默认那一档见文末「默认筛选」）。
function mount(f: typeof fetch, path = "/items?phase=all") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[path]}><App features={[feature]} fetchImpl={withSession(f)} /><Where /></MemoryRouter>);
}
const writes = (s: ReturnType<typeof server>) => s.calls.filter((c) => c.method !== "GET");
// 行上的按钮：行首圆圈没有文字，用它的无障碍名（完成）。
const btns = (el: HTMLElement) => within(el).getAllByRole("button").map((b) => b.textContent || b.getAttribute("aria-label"));
const titles = (region: HTMLElement) => within(region).getAllByRole("listitem").map((li) => li.querySelector("a")!.textContent);
beforeEach(() => sessionStorage.clear());

describe("事项列表（对齐工作台任务库）", () => {
  it("按项目分组，组按项目顺序、没归项目的排最后；组内先阶段（进行中→等你决定→在等→建议→已完成）再优先级", async () => {
    mount(server([
      mk("h1", { project: "p-home", title: "交电费" }),
      mk("w-done", { project: "p-work", phase: "done", title: "已交的周报" }),
      mk("w-low", { project: "p-work", priority: "low", title: "整理书签" }),
      mk("w-wait", { project: "p-work", phase: "waiting", title: "等报价" }),
      mk("w-high", { project: "p-work", priority: "high", title: "修线上问题" }),
      mk("w-ask", { project: "p-work", phase: "needs_input", title: "选供应商" }),
      mk("w-new", { project: "p-work", phase: "proposed", title: "新建议" }),
      mk("n1", { title: "看牙" }),
    ]).impl);
    const list = await screen.findByRole("group", { name: "事项列表" });
    await waitFor(() => expect(within(list).getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["工作 6", "家务 1", "未归项目 1"]));
    expect(titles(within(list).getByRole("region", { name: "工作" }))).toEqual(["修线上问题", "整理书签", "选供应商", "等报价", "新建议", "已交的周报"]);
  });

  it("选了别的排序：仍按项目分组，组内照服务端给的顺序", async () => {
    mount(server([mk("a", { project: "p-work", priority: "low", title: "甲" }), mk("b", { project: "p-work", priority: "high", title: "乙" })]).impl, "/items?sort=updated");
    const work = await screen.findByRole("region", { name: "工作" });
    expect(titles(work)).toEqual(["甲", "乙"]);
  });

  it("行上完成：发 transition（带 If-Match 与在事项列表完成的理由），只重读这一件、不重取列表；按新阶段就地重排到组尾，显示已完成、按钮消失", async () => {
    const s = server([mk("a", { project: "p-work", version: 4, title: "甲" }), mk("b", { project: "p-work", title: "乙" })]);
    mount(s.impl);
    const user = userEvent.setup();
    const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
    await user.click(within(row).getByRole("button", { name: "完成" }));
    await waitFor(() => expect(writes(s)).toEqual([{ method: "POST", path: "/v1/items/a/transition", body: { to: "done", reason: "在事项列表完成" }, ifMatch: "4" }]));
    await waitFor(() => expect(titles(screen.getByRole("region", { name: "工作" }))).toEqual(["乙", "甲"])); // 已完成排到组尾
    const done = screen.getByRole("link", { name: "甲" }).closest("li")!;
    expect(within(done).getByText("已完成")).toBeInTheDocument();
    expect(within(done).queryByRole("button")).toBeNull();
    expect(s.calls.filter((c) => c.path === "/v1/items?fields=summary")).toHaveLength(1);
    expect(s.calls.filter((c) => c.path === "/v1/items/a")).toEqual([{ method: "GET", path: "/v1/items/a", body: undefined, ifMatch: undefined }]);
  });

  it("行上记进展：与今天页同一个按钮与输入框，写一次进展、只重读这一件，行还在", async () => {
    const s = server([mk("a", { project: "p-work", title: "甲" })]);
    mount(s.impl);
    const user = userEvent.setup();
    const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
    expect(btns(row)).toEqual(["完成", "排时间", "记进展", "更多"]);
    await user.click(within(row).getByRole("button", { name: "记进展" }));
    await user.type(within(within(row).getByRole("group", { name: "记进展：甲" })).getByLabelText("进展"), "联调通过");
    await user.click(within(row).getByRole("button", { name: "保存" }));
    await waitFor(() => expect(writes(s)).toEqual([{ method: "POST", path: "/v1/items/a/comments", body: { text: "联调通过" }, ifMatch: undefined }]));
    await waitFor(() => expect(within(row).queryByRole("group", { name: "记进展：甲" })).toBeNull());
    expect(s.calls.filter((c) => c.path === "/v1/items?fields=summary")).toHaveLength(1);
  });

  it("行上排时间：只填日期不定时，写计划日期一项；行上原位显示新计划；建议与已结束的事没有行内操作", async () => {
    const s = server([mk("a", { project: "p-work", title: "甲" }), mk("p", { project: "p-work", phase: "proposed", title: "建议" }), mk("d", { project: "p-work", phase: "dropped", title: "不做的" })]);
    mount(s.impl);
    const user = userEvent.setup();
    const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
    await user.click(within(row).getByRole("button", { name: "排时间" }));
    const form = within(row).getByRole("form", { name: "排时间：甲" });
    await user.clear(within(form).getByLabelText("计划日期"));
    await user.type(within(form).getByLabelText("计划日期"), "2031-02-03");
    await user.click(within(form).getByRole("button", { name: "确定" }));
    await waitFor(() => expect(writes(s)).toEqual([{ method: "PATCH", path: "/v1/items/a", body: { planned_for: "2031-02-03", reason: "在事项列表排时间" }, ifMatch: "1" }]));
    expect(await within(row).findByText(/计划 2031-02-03/)).toBeInTheDocument();
    expect(within(screen.getByRole("link", { name: "建议" }).closest("li")!).queryByRole("button")).toBeNull();
  });

  it("已放弃的事没有行内操作（默认列表里看不到，筛出来才有）", async () => {
    mount(server([mk("a", { title: "甲" }), mk("d", { phase: "dropped", title: "不做的" })]).impl, "/items?phase=dropped");
    expect(within((await screen.findByRole("link", { name: "不做的" })).closest("li")!).queryByRole("button")).toBeNull();
  });

  it("版本对不上（409）：行上显示服务端原因并重读这一件，不留本地假状态", async () => {
    const s = server([mk("a", { project: "p-work", title: "甲" })]);
    const conflict = (async (url: string, init: RequestInit = {}) =>
      (init.method === "POST" ? json(409, { code: "conflict", why: "version moved", next: "reload" }) : s.impl(url, init))) as unknown as typeof fetch;
    mount(conflict);
    const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
    await userEvent.click(within(row).getByRole("button", { name: "完成" }));
    // 圆圈完成失败走右下角的提示条（与今天页一致）；这一件照服务端重读，圆圈还在。
    expect(await screen.findByText(/version moved/)).toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "完成" })).toBeInTheDocument();
  });

  it("筛选与页码写在地址里：从地址带进来的筛选生效，改筛选写回地址并回到第一页", async () => {
    mount(server([mk("a", { project: "p-work", title: "甲" }), mk("b", { project: "p-home", title: "乙" })]).impl, "/items?project=p-home&page=2");
    expect(await screen.findByRole("link", { name: "乙" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "甲" })).toBeNull();
    await userEvent.selectOptions(screen.getByLabelText("项目"), "");
    expect(screen.getByTestId("where").textContent).toBe("");
    await userEvent.selectOptions(screen.getByLabelText("项目"), "p-work");
    expect(screen.getByTestId("where").textContent).toBe("?project=p-work");
  });

  it("默认列表不含已放弃，并提示隐藏了几件；阶段筛选里选已放弃能切出来，已放弃按中性样式（不带朱砂类）", async () => {
    mount(server([mk("a", { title: "甲" }), mk("d1", { phase: "dropped", title: "弃一" }), mk("d2", { phase: "dropped", title: "弃二" })]).impl);
    await screen.findByRole("link", { name: "甲" });
    expect(screen.queryByRole("link", { name: "弃一" })).toBeNull();
    expect(screen.getByText(/已隐藏 2 件已放弃/)).toBeInTheDocument();
    expect(screen.getByLabelText("阶段")).toHaveTextContent("已放弃 (2)");
    await userEvent.selectOptions(screen.getByLabelText("阶段"), "dropped");
    const row = (await screen.findByRole("link", { name: "弃一" })).closest("li")!;
    expect(screen.queryByRole("link", { name: "甲" })).toBeNull();
    expect(screen.getByTestId("where").textContent).toBe("?phase=dropped");
    expect(row).toHaveAttribute("data-phase", "dropped");
    expect(row.querySelector(".danger, .bad")).toBeNull();
    expect(screen.queryByText(/已隐藏/)).toBeNull();
  });

  it("行上删除：更多 → 删除… 只展开确认（写清移到已放弃、可找回、不抹掉记录），没确认不发请求；确认才转到已放弃，行随即从默认列表消失", async () => {
    const s = server([mk("a", { project: "p-work", version: 3, title: "甲" }), mk("b", { project: "p-work", title: "乙" })]);
    mount(s.impl);
    const user = userEvent.setup();
    const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
    await user.click(within(row).getByRole("button", { name: "更多" }));
    await user.click(within(row).getByRole("button", { name: "删除…" }));
    const ask = within(row).getByRole("group", { name: "删除：甲" });
    expect(ask).toHaveTextContent("会移到已放弃，之后还能从已放弃里找回，不会真正抹掉记录");
    expect(within(ask).getByRole("button", { name: "确认删除" })).not.toHaveClass("danger");
    expect(writes(s)).toEqual([]);
    await user.click(within(ask).getByRole("button", { name: "取消" }));
    expect(writes(s)).toEqual([]);
    await user.click(within(row).getByRole("button", { name: "删除…" }));
    await user.click(within(row).getByRole("button", { name: "确认删除" }));
    await waitFor(() => expect(writes(s)).toEqual([{ method: "POST", path: "/v1/items/a/transition", body: { to: "dropped", reason: "在事项列表删除（移到已放弃）" }, ifMatch: "3" }]));
    await waitFor(() => expect(screen.queryByRole("link", { name: "甲" })).toBeNull());
    expect(screen.getByRole("link", { name: "乙" })).toBeInTheDocument();
    expect(screen.getByText(/已隐藏 1 件已放弃/)).toBeInTheDocument();
  });

  it("窄屏（ACT-WBN-16）：行上只露出主操作与「更多」菜单，次要动作收进菜单且支持键盘导航、Esc、点外部关闭", async () => {
    const mm = window.matchMedia;
    window.matchMedia = ((q: string) => ({ matches: q === "(max-width: 820px)", media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
    try {
      const s = server([
        mk("a", { project: "p-work", version: 2, title: "甲" }),
        mk("d", { project: "p-work", kind: "delegation", title: "委派件" }),
      ]);
      mount(s.impl);
      const user = userEvent.setup();
      const row = (await screen.findByRole("link", { name: "甲" })).closest("li")!;
      expect(btns(row)).toEqual(["完成", "更多"]);

      const delegationRow = screen.getByRole("link", { name: "委派件" }).closest("li")!;
      expect(btns(delegationRow)).toEqual(["更多"]);

      const more = within(row).getByRole("button", { name: "更多" });
      expect(more).toHaveAttribute("aria-haspopup", "menu");
      expect(more).toHaveAttribute("aria-expanded", "false");

      await user.click(more);
      expect(more).toHaveAttribute("aria-expanded", "true");
      const menu = within(row).getByRole("menu", { name: "更多操作：甲" });
      const items = within(menu).getAllByRole("menuitem");
      expect(items.map((x) => x.textContent)).toEqual(["排时间", "记进展", "删除…"]);
      expect(items[0]).toHaveFocus();

      await user.keyboard("{ArrowDown}");
      expect(items[1]).toHaveFocus();
      await user.keyboard("{End}");
      expect(items[2]).toHaveFocus();
      await user.keyboard("{ArrowDown}");
      expect(items[0]).toHaveFocus();
      await user.keyboard("{ArrowUp}");
      expect(items[2]).toHaveFocus();
      await user.keyboard("{Home}");
      expect(items[0]).toHaveFocus();

      await user.keyboard("{Escape}");
      expect(within(row).queryByRole("menu")).toBeNull();
      expect(more).toHaveAttribute("aria-expanded", "false");
      expect(more).toHaveFocus();

      await user.keyboard("{ArrowUp}");
      const menu2 = within(row).getByRole("menu", { name: "更多操作：甲" });
      expect(within(menu2).getAllByRole("menuitem")[2]).toHaveFocus();

      await user.click(screen.getByRole("heading", { level: 1 }));
      expect(within(row).queryByRole("menu")).toBeNull();

      await user.click(more);
      await user.click(within(within(row).getByRole("menu")).getByRole("menuitem", { name: "记进展" }));
      expect(within(row).queryByRole("menu")).toBeNull();
      const prog = within(row).getByRole("group", { name: "记进展：甲" });
      expect(within(prog).getByLabelText("进展")).toHaveFocus();
      await user.type(within(prog).getByLabelText("进展"), "窄屏进度");
      await user.click(within(prog).getByRole("button", { name: "保存" }));
      await waitFor(() => expect(writes(s)).toEqual([{ method: "POST", path: "/v1/items/a/comments", body: { text: "窄屏进度" }, ifMatch: undefined }]));

      await user.click(more);
      await user.click(within(within(row).getByRole("menu")).getByRole("menuitem", { name: "删除…" }));
      const ask = within(row).getByRole("group", { name: "删除：甲" });
      expect(ask).toHaveFocus();
      await user.click(within(ask).getByRole("button", { name: "取消" }));
      expect(within(row).queryByRole("group", { name: "删除：甲" })).toBeNull();
      expect(writes(s)).toHaveLength(1);
    } finally {
      window.matchMedia = mm;
    }
  });
});

// 事项页默认显示「进行中」（open，不含等待中、等你决定）：本人改了阶段写进地址，刷新与返回保持；从侧栏点「事项」回到默认。
describe("默认筛选：进行中", () => {
  const list = () => [
    mk("o1", { title: "在做的" }),
    mk("w1", { phase: "waiting", title: "等回复" }),
    mk("n1", { phase: "needs_input", title: "等你定" }),
    mk("d1", { phase: "done", title: "做完的" }),
  ];
  const shownTitles = () => within(screen.getByRole("group", { name: "事项列表" })).getAllByRole("listitem").map((li) => li.querySelector("a")!.textContent);

  it("打开 /items 只列进行中，阶段选择器停在「进行中」，正在筛一行写明", async () => {
    mount(server(list()).impl, "/items");
    await screen.findByRole("link", { name: "在做的" });
    expect(shownTitles()).toEqual(["在做的"]);
    expect(screen.getByLabelText("阶段")).toHaveValue("open");
    expect(screen.getByRole("button", { name: "去掉筛选：阶段" })).toHaveTextContent("阶段：进行中");
    expect(screen.getByTestId("where")).toHaveTextContent(/^$/);
  });

  it("改成别的阶段或全部：写进地址（phase=waiting / phase=all），带着这个地址重开仍是所选", async () => {
    const s = server(list());
    const { unmount } = mount(s.impl, "/items");
    await screen.findByRole("link", { name: "在做的" });
    await userEvent.selectOptions(screen.getByLabelText("阶段"), "waiting");
    expect(screen.getByTestId("where")).toHaveTextContent("?phase=waiting");
    expect(shownTitles()).toEqual(["等回复"]);
    await userEvent.selectOptions(screen.getByLabelText("阶段"), "");
    expect(screen.getByTestId("where")).toHaveTextContent("?phase=all");
    expect(shownTitles()).toEqual(["在做的", "等你定", "等回复", "做完的"]);
    unmount();
    mount(s.impl, "/items?phase=all"); // 刷新：地址带着所选
    await screen.findByRole("link", { name: "做完的" });
    expect(screen.getByLabelText("阶段")).toHaveValue("");
  });

  it("去掉阶段筛选或清除全部就是「全部」，不落回进行中", async () => {
    mount(server(list()).impl, "/items");
    await screen.findByRole("link", { name: "在做的" });
    await userEvent.click(screen.getByRole("button", { name: "清除全部" }));
    expect(screen.getByTestId("where")).toHaveTextContent("?phase=all");
    expect(shownTitles()).toHaveLength(4);
  });

  it("从侧栏点「事项」进入：回到默认的进行中", async () => {
    mount(server(list()).impl, "/items?phase=waiting");
    await screen.findByRole("link", { name: "等回复" });
    await userEvent.click(within(screen.getByRole("navigation", { name: "主导航" })).getByRole("link", { name: /^事项/ }));
    await screen.findByRole("link", { name: "在做的" });
    expect(screen.getByTestId("where")).toHaveTextContent(/^$/);
    expect(shownTitles()).toEqual(["在做的"]);
  });

  it("未结事项标出计划过期未办（badge warn）与截止已逾期（badge bad），已完成不标", async () => {
    const s = server([
      mk("p1", { title: "计划过期", phase: "open", planned_for: "2000-01-02" }),
      mk("d1", { title: "截止逾期", phase: "open", deadline: "2000-01-03T18:00:00+08:00" }),
      mk("done1", { title: "已完成旧项", phase: "done", planned_for: "2000-01-02", deadline: "2000-01-03T18:00:00+08:00" }),
    ]);
    mount(s.impl, "/items?phase=all");
    await screen.findByRole("link", { name: "计划过期" });
    const badges = (title: string) =>
      [...screen.getByRole("link", { name: title }).closest("li")!.querySelectorAll(".reasons > .badge")].map((x) => `${x.className}|${x.textContent}`);
    expect(badges("计划过期")).toEqual(["badge warn|过期未办 · 计划 2000-01-02"]);
    expect(badges("截止逾期")).toEqual([expect.stringMatching(/^badge bad\|已逾期 · 截止 2000-01-03/)]);
    expect(badges("已完成旧项")).toEqual([]);
  });
});
