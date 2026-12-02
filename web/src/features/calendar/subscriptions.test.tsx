import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { extEntries, type CalendarEvent } from "./layout";
import { features } from "./index";

// 订阅的日历（主文档 §9.3"只上日历"，界面设计 §9.12）：取材、显示、开关与颜色、刷新与订阅。

const OFF = "+08:00";
const TODAY = "2030-01-09"; // 周三
const ev = (event: string, over: Partial<CalendarEvent>): CalendarEvent => ({ event, source: "src_cal_a", title: "日程 " + event, starts_at: TODAY, ...over });

describe("订阅日历的取材（extEntries）", () => {
  it("全天日程从开始排到结束日前一天；有钟点的按主机时区落日；跨天的首尾两天进时间格、中间整天进全天栏", () => {
    const m = extEntries([
      ev("hol", { starts_at: "2030-01-08", ends_at: "2030-01-10", all_day: true }),
      ev("meet", { starts_at: "2030-01-09T01:00:00Z", ends_at: "2030-01-09T02:30:00Z" }), // 主机 09:00–10:30
      ev("trip", { starts_at: "2030-01-09T14:00:00Z", ends_at: "2030-01-11T02:00:00Z" }), // 主机 01-09 22:00 → 01-11 10:00
      ev("late", { starts_at: "2030-01-09T16:30:00Z" }), // UTC 还是 9 号，主机已是 10 号 00:30
    ], OFF);
    const at = (d: string) => (m.get(d) ?? []).map((x) => `${x.ev.event}:${x.slot ? x.slot.join("-") : "allday"}`);
    expect(at("2030-01-08")).toEqual(["hol:allday"]);
    expect(at(TODAY)).toEqual(["hol:allday", "meet:540-630", "trip:1320-1440"]);
    expect(at("2030-01-10")).toEqual(["trip:allday", "late:30-30"]);
    expect(at("2030-01-11")).toEqual(["trip:0-600"]);
    expect(m.get("2030-01-08")![0]).toMatchObject({ cont: false, more: true });
    expect(m.get(TODAY)![0]).toMatchObject({ cont: true, more: false });
  });
});

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

interface Call { method: string; url: string; body?: unknown }

function server(events: CalendarEvent[]) {
  const calls: Call[] = [];
  const sources = [
    { id: "src_cal_a", name: "节假日", type: "pull", source_type: "calendar", handling_mode: "calendar_only", enabled: true, stats: { last_success_at: new Date(Date.now() - 5 * 60000).toISOString() } },
    { id: "src_cal_b", name: "课程表", type: "pull", source_type: "calendar", handling_mode: "calendar_only", enabled: true, stats: { consecutive_failures: 2, last_error: "HTTP 500" } },
    { id: "src_mail", name: "邮件", type: "script", source_type: "mail", handling_mode: "normal", enabled: true },
  ];
  const impl = (async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (url === "/v1/projects") return json({ projects: [] });
    if (url === "/v1/items?phase=done") return json({ items: [], done_at: {}, done_unknown: [] });
    if (url === "/v1/today") return json({ planned: [], due: [], pending: [], stale: [] });
    if (url.startsWith("/v1/items?")) return json({ items: [], today: TODAY, utc_offset: OFF });
    if (url === "/v1/sources" && method === "GET") return json({ sources });
    if (url.startsWith("/v1/calendar/events?")) return json({ events, today: TODAY, utc_offset: OFF });
    if (url === "/v1/sources" && method === "POST") return json({}, 201);
    if (/^\/v1\/sources\/[^/]+\/pull$/.test(url)) return json({ source: "x", run: "run_1" }, 202);
    if (url.startsWith("/v1/sources/") && method === "PATCH") return json({});
    return json({});
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(f: typeof fetch, path: string) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[path]}><App features={features} fetchImpl={withSession(f)} /></MemoryRouter>);
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});

describe("日历页的订阅", () => {
  const events = [
    ev("hol", { title: "元旦调休", starts_at: TODAY, ends_at: "2030-01-10", all_day: true }),
    ev("class", { source: "src_cal_b", title: "钢琴课", starts_at: "2030-01-09T01:00:00Z", ends_at: "2030-01-09T02:00:00Z", location: "琴房", link: "https://example.com/c" }),
  ];

  it("侧栏只列只上日历的来源，带同步状态；订阅条目按范围读、只读显示，点开是详情卡不是事项链接", async () => {
    const s = server(events);
    mount(s.impl, "/calendar?view=week&date=" + TODAY);
    const side = await screen.findByRole("complementary", { name: "日历与订阅" });
    expect(await within(side).findByText("节假日")).toBeInTheDocument();
    expect(within(side).getByText("课程表")).toBeInTheDocument();
    expect(within(side).queryByText("邮件")).toBeNull();
    expect(within(side).getByText("同步失败")).toBeInTheDocument();
    expect(within(side).getByText(/^更新于/)).toBeInTheDocument();
    await waitFor(() => expect(s.calls.some((c) => c.url === "/v1/calendar/events?from=2030-01-07&to=2030-01-13")).toBe(true));

    const piano = await screen.findByRole("button", { name: /钢琴课，2030-01-09 09:00 – 10:00，课程表/ });
    expect(screen.getByRole("button", { name: /元旦调休，2030-01-09，节假日/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /钢琴课/ })).toBeNull();
    await userEvent.click(piano);
    const card = await screen.findByRole("dialog", { name: "钢琴课" });
    expect(within(card).getByText("琴房")).toBeInTheDocument();
    expect(within(card).getByText("只读 · 来自订阅")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: /打开原日程/ })).toHaveAttribute("href", "https://example.com/c");
  });

  it("取消勾选就不画这个订阅，记在这台浏览器；颜色从菜单里换；刷新立即拉一次", async () => {
    const s = server(events);
    mount(s.impl, "/calendar?view=week&date=" + TODAY);
    await screen.findByRole("button", { name: /钢琴课/ });
    const side = screen.getByRole("complementary", { name: "日历与订阅" });
    await userEvent.click(within(side).getByRole("checkbox", { name: "课程表" }));
    expect(screen.queryByRole("button", { name: /钢琴课/ })).toBeNull();
    expect(JSON.parse(localStorage.getItem("apa.calendar.subs")!)).toMatchObject({ src_cal_b: { hidden: true } });

    const row = within(side).getByText("节假日").closest("li")!;
    expect(row.className).toContain("tone-green"); // 第一个订阅默认绿
    await userEvent.click(within(row).getByRole("button", { name: "「节假日」的更多操作" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /琥珀/ }));
    expect(within(side).getByText("节假日").closest("li")!.className).toContain("tone-amber");

    await userEvent.click(within(side).getByRole("button", { name: "刷新「节假日」" }));
    await waitFor(() => expect(s.calls.some((c) => c.method === "POST" && c.url === "/v1/sources/src_cal_a/pull")).toBe(true));
  });

  it("订阅：先登记成停用的 ics-source，设为只上日历，再启用并立即拉一次；地址不对不提交", async () => {
    const s = server([]);
    mount(s.impl, "/calendar?view=week&date=" + TODAY);
    const side = await screen.findByRole("complementary", { name: "日历与订阅" });
    await userEvent.click(within(side).getByRole("button", { name: "+ 订阅日历" }));
    const dlg = await screen.findByRole("dialog", { name: "订阅日历" });
    await userEvent.type(within(dlg).getByRole("textbox", { name: /订阅地址/ }), "ftp://example.com/x.ics");
    await userEvent.click(within(dlg).getByRole("button", { name: "订阅日历" }));
    expect(await within(dlg).findByText(/订阅地址要以/)).toBeInTheDocument();
    expect(s.calls.some((c) => c.method === "POST" && c.url === "/v1/sources")).toBe(false);

    const url = within(dlg).getByRole("textbox", { name: /订阅地址/ });
    await userEvent.clear(url);
    await userEvent.type(url, "webcal://cal.example.com/holidays.ics");
    await userEvent.click(within(dlg).getByRole("button", { name: "订阅日历" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "订阅日历" })).toBeNull());
    const writes = s.calls.filter((c) => c.method !== "GET");
    expect(writes.map((c) => `${c.method} ${c.url.replace(/src_cal_[0-9a-f]+/, "ID")}`)).toEqual([
      "POST /v1/sources", "PATCH /v1/sources/ID", "PATCH /v1/sources/ID", "POST /v1/sources/ID/pull"]);
    expect(writes[0].body).toMatchObject({ name: "cal.example.com", type: "pull", command: "ics-source", source_type: "calendar", schedule: "1h", enabled: false,
      config: { url: "webcal://cal.example.com/holidays.ics" } });
    expect(writes[1].body).toEqual({ handling_mode: "calendar_only" });
    expect(writes[2].body).toEqual({ enabled: true });
  });
});
