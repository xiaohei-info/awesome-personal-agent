import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../../app/App";
import { withSession } from "../../app/test-session";
import { features } from "./index";

// 替身只回答 GET /v1/usage，形状同附录 B.2。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const c = (requests: number, reported: number, input_tokens = 0, output_tokens = 0, cache_read_tokens = 0, cache_write_tokens = 0) => ({ requests, reported, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens });
const since = "2026-11-20T00:00:00Z";
const WEEK = {
  since,
  rows: [
    { part: "judge", class: "internal", purpose: "inbound_screen", model: "judge-model", ...c(3, 2, 1000, 20) },
    { part: "model", class: "internal", purpose: "tmpl_unknown_x", model: "gen-model", ...c(1, 1, 7, 8) },
    { part: "agent", class: "daily", purpose: "task", agent: "甲", ...c(2, 0) },
    { part: "agent", class: "delegated", purpose: "background", agent: "甲", model: "gen-model", ...c(1, 1, 100, 3, 60, 20) },
  ],
  slots: ["2026-11-20", "2026-11-21", "2026-11-22", "2026-11-23", "2026-11-24", "2026-11-25", "2026-11-26"],
  series: [
    { slot: "2026-11-25", part: "agent", class: "daily", ...c(2, 0) },
    { slot: "2026-11-26", part: "judge", class: "internal", ...c(3, 2, 1000, 20) },
    { slot: "2026-11-26", part: "model", class: "internal", ...c(1, 1, 7, 8) },
    { slot: "2026-11-26", part: "agent", class: "delegated", ...c(1, 1, 100, 3, 60, 20) },
  ],
};
const hours = Array.from({ length: 24 }, (_, h) => String(h).padStart(2, "0"));
let week: unknown = WEEK;
let asked: string[] = [];
const impl = (async (url: string) => {
  if (url === "/v1/projects") return json(200, { projects: [] });
  if (url.startsWith("/v1/usage?")) {
    asked.push(url);
    return json(200, url.endsWith("days=1") ? { since, rows: [], slots: hours, series: [] } : week);
  }
  return json(404, { code: "not_found", why: "no such route", next: "" });
}) as unknown as typeof fetch;

beforeEach(() => {
  sessionStorage.clear();
  sessionStorage.setItem("apa.csrf", "tok-1");
  week = WEEK;
  asked = [];
  // jsdom 不排版，图表容器量到 0 宽就不画：给一个固定尺寸。
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ width: 640, height: 220, top: 0, left: 0, right: 640, bottom: 220, x: 0, y: 0, toJSON: () => ({}) });
});
afterEach(() => void vi.restoreAllMocks());

const open = () =>
  render(
    <MemoryRouter initialEntries={["/usage"]}>
      <App features={features} fetchImpl={withSession(impl)} />
    </MemoryRouter>,
  );
const region = async (name: string) => within(await screen.findByRole("region", { name }));

describe("用量", () => {
  it("总览默认近 7 天：数字卡、三类占比、图、按来源与模型；缓存不重复计、部分未回报有标记、不出现内核取值", async () => {
    const { container } = open();
    const tokens = await region("总 Token");
    expect(asked).toEqual(["/v1/usage?days=7"]);
    expect(tokens.getByText("1,138")).toBeInTheDocument(); // 输入已含缓存，不再叠加
    expect((await region("次数")).getByText("3 次未回报用量")).toBeInTheDocument();
    expect((await region("缓存读取占比")).getByText("5.5%")).toBeInTheDocument(); // 60 /（60 + 1027），分母不含缓存写
    expect((await region("主要去向")).getByText("APA 内部请求")).toBeInTheDocument();
    const shares = await region("三类占比");
    expect(shares.getByRole("link", { name: "APA 内部请求" }).parentElement).toHaveTextContent("90.9% · 1035"); // 1035 / 1138
    expect(shares.getByRole("link", { name: "日常 Agent 处理" }).parentElement).toHaveTextContent("0% · 0");
    expect(shares.getByRole("link", { name: "任务型 Agent" }).parentElement).toHaveTextContent("9.1% · 103");
    expect(shares.queryByText("未归类")).toBeNull();
    expect(container.querySelectorAll(".usage-unreported")).toHaveLength(2); // 11-25、11-26 柱顶
    expect((await region("每日 Token")).getByText("新输入")).toBeInTheDocument();
    const uses = await region("按来源");
    expect(uses.getByText("简报与定时任务").parentElement).toHaveTextContent("2 次 · 该 Agent 未回报用量");
    expect(uses.getByText("其他")).toBeInTheDocument();
    expect(uses.getByText("甲")).toBeInTheDocument(); // 任务型按执行者称呼
    expect((await region("按模型")).getByText("默认模型").parentElement).toHaveTextContent("未回报用量");
    const row = within(screen.getByRole("table", { name: "按来源与模型", hidden: true })).getByRole("row", { name: /简报与定时任务/, hidden: true });
    expect(row).toHaveTextContent(/^日常 Agent 处理简报与定时任务默认模型220(未回报){5}$/); // 没回报的不写 0；未提供一列为 0
    expect(document.body.textContent).not.toMatch(/inbound_screen|tmpl_unknown_x/);

    await userEvent.click((await region("每日 Token")).getByRole("button", { name: "按类别" }));
    expect((await region("每日 Token")).getByText("日常 Agent 处理")).toBeInTheDocument();
  });

  it("三个页签各自只看一类，合计与总览的占比一致；任务型按执行者，内部按用途", async () => {
    open();
    await region("三类占比");
    await userEvent.click(within(screen.getByRole("navigation", { name: /用量/ })).getByRole("link", { name: "任务型 Agent" }));
    expect((await region("总 Token")).getByText("103")).toBeInTheDocument();
    expect((await region("按执行者")).getByText("甲")).toBeInTheDocument();
    expect(screen.queryByText("简报与定时任务")).toBeNull();
    expect(screen.queryByRole("region", { name: "三类占比" })).toBeNull();

    await userEvent.click(within(screen.getByRole("navigation", { name: /用量/ })).getByRole("link", { name: "APA 内部请求" }));
    expect((await region("总 Token")).getByText("1,035")).toBeInTheDocument();
    expect((await region("按用途")).getByText("其他")).toBeInTheDocument();

    await userEvent.click(within(screen.getByRole("navigation", { name: /用量/ })).getByRole("link", { name: "日常 Agent 处理" }));
    expect((await region("总 Token")).getByText("未回报用量")).toBeInTheDocument();
    expect((await region("按运行类型")).getByText("简报与定时任务")).toBeInTheDocument();
    expect(asked).toEqual(["/v1/usage?days=7"]); // 换页签不重取，时间段跟着走
  });

  it("归不进三类的单列未归类，只在总览出现，计入总数", async () => {
    const odd = { part: "agent", class: "unclassified", purpose: "background", agent: "丙", ...c(1, 1, 50, 0) };
    week = { ...WEEK, rows: [...WEEK.rows, odd], series: [...WEEK.series, { slot: "2026-11-26", part: "agent", class: "unclassified", ...c(1, 1, 50, 0) }] };
    open();
    expect((await region("总 Token")).getByText("1,188")).toBeInTheDocument();
    expect((await region("三类占比")).getByText("未归类").parentElement).toHaveTextContent("4.2% · 50");
    expect((await region("按来源")).getByText("丙 · Agent 后台运行")).toBeInTheDocument();
  });

  it("全部未回报：写未回报、图按次数画，不写 0", async () => {
    week = { since, rows: [WEEK.rows[2]], slots: WEEK.slots, series: [WEEK.series[0]] };
    open();
    const tokens = await region("总 Token");
    expect(tokens.getByText("未回报用量")).toBeInTheDocument();
    expect((await region("每日次数")).getByRole("note")).toHaveTextContent("图按次数画");
    expect((await region("按模型")).getByText("默认模型").parentElement).toHaveTextContent("2 次 · 未回报用量");
    expect(screen.queryByRole("region", { name: "每日 Token" })).toBeNull();
  });

  it("执行者没提供用量：写未提供，与未回报分开计，不写 0", async () => {
    const noSource = { part: "agent", class: "daily", purpose: "task", agent: "乙", ...c(2, 0), undeclared: 2 };
    week = { since, rows: [noSource, WEEK.rows[3]], slots: WEEK.slots,
      series: [{ slot: "2026-11-25", part: "agent", class: "daily", ...c(2, 0), undeclared: 2 }, WEEK.series[3]] };
    open();
    expect((await region("次数")).getByText("2 次未提供用量")).toBeInTheDocument();
    expect(screen.queryByText(/次未回报用量/)).toBeNull();
    expect((await region("按来源")).getByText("简报与定时任务").parentElement).toHaveTextContent("2 次 · 该 Agent 未提供用量");
    const row = within(screen.getByRole("table", { name: "按来源与模型", hidden: true })).getByRole("row", { name: /简报与定时任务/, hidden: true });
    expect(row).toHaveTextContent(/默认模型202(未提供){5}$/);
  });

  it("今天没有记录：空态并可切回近 7 天；读取失败可重试", async () => {
    open();
    await region("总 Token");
    await userEvent.click(screen.getByLabelText("今天"));
    expect(await screen.findByText("这段时间还没有记录")).toBeInTheDocument();
    week = undefined; // 空响应体：读取失败
    await userEvent.click(screen.getByRole("button", { name: "看近 7 天" }));
    expect(await screen.findByRole("button", { name: "重试" })).toBeInTheDocument();
    week = WEEK;
    await userEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByRole("region", { name: "总 Token" })).toBeInTheDocument();
  });
});
