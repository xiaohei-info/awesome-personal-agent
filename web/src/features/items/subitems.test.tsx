import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { openItemSections, traceRoute } from "../trace/testing";

// 子事项区（界面设计 §9.4）：父子取自关系 parent（子 → 父），只列直接子级，进度不算已放弃的；子事项顶上链回父事项；
// 「关联」里不再重复列父子关系。替身按 api/items 的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
type It = Record<string, unknown> & { id: string };
const mk = (id: string, title: string, over: Record<string, unknown> = {}): It => ({ id, title, phase: "open", version: 1, kind: "task", updated_at: new Date().toISOString(), ...over });
const items = [
  mk("p", "父事项"),
  mk("c1", "子一", { phase: "done", kind: "delegation", assignee: "exe-a" }),
  mk("c2", "子二"),
  mk("c3", "子三", { phase: "dropped" }),
  mk("g", "孙事项"),
  ...Array.from({ length: 7 }, (_, n) => mk("m" + n, "多子 " + n)),
  mk("many", "有很多子事项"),
];
const rels = [
  { type: "parent", from: "c1", to: "p" }, { type: "parent", from: "c2", to: "p" }, { type: "parent", from: "c3", to: "p" },
  { type: "parent", from: "g", to: "c2" },
  ...Array.from({ length: 7 }, (_, n) => ({ type: "parent", from: "m" + n, to: "many" })),
];
const impl = (async (url: string) => {
  if (url === "/v1/projects") return json(200, { projects: [] });
  if (url === "/v1/executors") return json(200, { executors: [{ id: "exe-a", label: "甲执行者" }] });
  if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items });
  const tr = traceRoute(url, []);
  if (tr) return tr;
  if (/\/messages$/.test(url)) return json(200, { messages: [] });
  const m = url.match(/^\/v1\/items\/([^/]+)$/);
  const it = m && items.find((i) => i.id === m[1]);
  if (it) {
    // GET /items/{id} carries summaries of the items on the other end of its relations (linked).
    const mine = rels.filter((r) => r.from === it.id || r.to === it.id);
    const linked = mine.map((r) => items.find((i) => i.id === (r.from === it.id ? r.to : r.from))!);
    return json(200, { item: it, relations: mine, linked, progress: [] });
  }
  return json(404, { code: "not_found", why: "no route", next: "x" });
}) as unknown as typeof fetch;

function mount(path: string) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  openItemSections();
  return render(<MemoryRouter initialEntries={[path]}><App features={[feature]} fetchImpl={withSession(impl)} /></MemoryRouter>);
}
beforeEach(() => sessionStorage.clear());

describe("子事项区", () => {
  it("父事项列直接子级与进度（不算已放弃），整行点进子事项；子事项顶上链回父事项，并只列它自己的子级", async () => {
    const user = userEvent.setup();
    mount("/items/p");
    const sec = await screen.findByRole("region", { name: "子事项" });
    expect(within(sec).getByLabelText("已完成 1 件，共 2 件（不含已放弃）")).toHaveTextContent("1/2");
    expect(within(sec).getAllByRole("link").map((a) => a.textContent)).toEqual([expect.stringContaining("子一"), expect.stringContaining("子二"), expect.stringContaining("子三")]);
    await waitFor(() => expect(within(sec).getByRole("link", { name: /子一/ })).toHaveTextContent("甲执行者"));
    expect(within(sec).getByRole("img", { name: "已完成" })).toBeInTheDocument();
    expect(within(sec).queryByText("孙事项")).toBeNull(); // 只列直接子级
    expect(screen.queryByText(/所属事项/)).toBeNull();

    await user.click(within(sec).getByRole("link", { name: /子二/ }));
    expect(await screen.findByRole("heading", { level: 1, name: "子二" })).toBeInTheDocument();
    expect(screen.getByText("所属事项：")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "父事项" })).toHaveAttribute("href", "/items/p");
    const own = await screen.findByRole("region", { name: "子事项" });
    expect(within(own).getByRole("link", { name: /孙事项/ })).toHaveAttribute("href", "/items/g");
    expect(within(screen.getByRole("list", { name: "关系", hidden: true })).queryAllByRole("listitem", { hidden: true })).toHaveLength(0); // 父子不在「关联」里重复列
  });

  it("子事项多时先列 5 条，其余点开（只多一条时直接全列）", async () => {
    const user = userEvent.setup();
    mount("/items/many");
    const sec = await screen.findByRole("region", { name: "子事项" });
    expect(within(sec).getAllByRole("link")).toHaveLength(5);
    await user.click(within(sec).getByRole("button", { name: "还有 2 条" }));
    expect(within(sec).getAllByRole("link")).toHaveLength(7);
  });

  it("没有子事项时不显示这一区", async () => {
    mount("/items/g");
    await screen.findByRole("heading", { level: 1, name: "孙事项" });
    expect(screen.queryByRole("region", { name: "子事项" })).toBeNull();
  });
});
