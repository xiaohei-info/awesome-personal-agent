import { withSession } from "../../app/test-session";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 事项页上一次运行的提示（LastRunNote）：超时与没跑起来说法不同，链到那一次运行的轨迹。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function mount(runs: any[]) {
  const item = { id: "i1", version: 1, kind: "task", phase: "open", title: "跟进需求" };
  const impl = (async (url: string) => {
    if (url.startsWith("/v1/runs?")) return json(200, { runs });
    if (url.startsWith("/v1/executors?")) return json(200, { executors: [], selected: { executor: "", source: "main" } });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (/\/messages$/.test(url)) return json(200, { messages: [] });
    if (url.endsWith("/trace")) return json(200, { entries: [] });
    if (url === "/v1/items" || url.startsWith("/v1/items?")) return json(200, { items: [item] });
    if (url === "/v1/items/i1") return json(200, { item, relations: [] });
    return json(404, { code: "not_found", why: "no route", next: "" });
  }) as unknown as typeof fetch;
  sessionStorage.setItem("apa.csrf", "tok-1");
  render(<MemoryRouter initialEntries={["/items/i1"]}><App features={[feature]} fetchImpl={withSession(impl)} /></MemoryRouter>);
}

describe("事项 › 上一次运行的提示", () => {
  beforeEach(() => sessionStorage.clear());

  it("超时：说明因超时停止、事项状态未变可继续，不说「结果没有落账」，链到这次运行", async () => {
    mount([{ id: "run_1", state: "timeout", fault: { code: "timeout", params: { timeout: "14400" } } }]);
    const note = await screen.findByRole("note");
    expect(note).toHaveTextContent("一条 Agent 后台运行因超时停止（超过 4 小时）。");
    expect(note).toHaveTextContent("事项状态未变，可以继续。");
    expect(note).not.toHaveTextContent(/结果没有落账|没跑起来|事项没被修改/);
    expect(within(note).getByRole("link", { name: "看这次运行" })).toHaveAttribute("href", "/runs/run_1");
  });

  it("非超时故障：提示没跑起来、结果没有落账", async () => {
    mount([{ id: "run_2", state: "failed", fault: { code: "exec_denied", params: { exit: "126" } } }]);
    const note = await screen.findByRole("note");
    expect(note).toHaveTextContent("Agent 上次没跑起来：执行程序无法启动（没有运行权限）。");
    expect(note).toHaveTextContent("结果没有落账，这件事没被修改。");
  });
});
