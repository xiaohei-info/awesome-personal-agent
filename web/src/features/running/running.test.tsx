import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { feature as executors } from "../executors/index";

// 测试边界替身：GET /v1/runs/active、/v1/runs?executor=、/v1/executors、/v1/usage 按附录 B.2 的形状应答；POST /v1/runs/{id}/stop 记下调用。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const started = new Date(Date.now() - 65 * 60000).toISOString();
const run = { id: "run_1", category: "background", state: "running", target: "itm_1", executor: "team", agent_id: "paseo", agent_name: "团队执行者",
  configured_model: "opus", model_from: "executor", configured_thinking: "high", thinking_from: "once", started_at: started, permission_cap: "edit" };

function server() {
  const posts: string[] = [];
  let active: unknown[] = [
    { run, item: { id: "itm_1", title: "整理诊断页" }, executor: "team", label: "团队执行者", host: "mbp", origin: { kind: "mention" }, state: "running", since: started },
    { dispatch: "dsp_1", item: { id: "itm_2", title: "外面派的活" }, executor: "solo", state: "running", since: started, origin: { kind: "session" } },
  ];
  const impl = (async (url: string, init: RequestInit = {}) => {
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/runs/active") return json(200, { runs: active });
    if ((init.method ?? "GET") === "POST" && url === "/v1/runs/run_1/stop") {
      posts.push(url);
      active = active.slice(1);
      return json(200, { run: { ...run, state: "stopped" }, item: "itm_1" });
    }
    if (url === "/v1/executors") return json(200, { executors: [{ id: "team", kind: "external-cli", harness: "paseo", agent: "Paseo", label: "团队执行者", host: "mbp", remote: true, startable: true,
      overridable: { model: { label: { zh: "模型", en: "Model" }, choices: ["opus", "sonnet"] } }, overrides: { model: "opus" } }] });
    if (url.startsWith("/v1/runs?executor=team")) return json(200, { runs: [{ ...run, state: "succeeded", id: "run_0", finished_at: started }] });
    if (url.startsWith("/v1/usage")) return json(200, { rows: [{ part: "agent", agent: "团队执行者", requests: 2, input_tokens: 1000, output_tokens: 234 }] });
    return json(404, { code: "not_found", why: "no route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl, posts };
}

function mount(f: typeof fetch, at: string) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[at]}>
      <App features={[feature, executors]} fetchImpl={withSession(f)} />
    </MemoryRouter>,
  );
}
beforeEach(() => sessionStorage.clear());

describe("正在跑（界面设计 §9.11）", () => {
  it("侧栏常驻带数字；每行：执行者（点进详情）、在做哪件事（点进讨论）、谁发起、跑了多久、在哪、模型与思考档及出处", async () => {
    mount(server().impl, "/running");
    const nav = await screen.findByRole("navigation", { name: "主导航" });
    await waitFor(() => expect(within(nav).getByRole("link", { name: /正在跑/ })).toHaveTextContent("2"));
    const list = within(await screen.findByRole("list", { name: "正在跑的运行" }));
    expect(list.getByRole("link", { name: "团队执行者" })).toHaveAttribute("href", "/executors/team");
    expect(list.getByRole("link", { name: "整理诊断页" })).toHaveAttribute("href", "/items/itm_1#discussion");
    expect(list.getByText(/已跑 1h 5m · 发起 讨论里 @ · 在哪 mbp/)).toBeInTheDocument();
    expect(list.getByText("模型 opus（执行者默认） · 思考 high（本次指定）")).toBeInTheDocument();
    expect(list.getByRole("link", { name: "看这次运行" })).toHaveAttribute("href", "/runs/run_1");
    expect(list.getByText("执行者自己派出的，APA 只在跟")).toBeInTheDocument(); // 没有 Run 的派活不给停止
    expect(list.getAllByRole("button", { name: "停止" })).toHaveLength(1);
  });

  it("停止：行内先问一句，确认后 POST /runs/{id}/stop，列表随即重取", async () => {
    const s = server();
    mount(s.impl, "/running");
    const list = within(await screen.findByRole("list", { name: "正在跑的运行" }));
    await userEvent.click(list.getByRole("button", { name: "停止" }));
    expect(list.getByText(/事项保持原样，之后可以重跑或改派/)).toBeInTheDocument();
    await userEvent.click(list.getByRole("button", { name: "停止" }));
    await waitFor(() => expect(s.posts).toEqual(["/v1/runs/run_1/stop"]));
    await waitFor(() => expect(screen.queryByText("整理诊断页")).not.toBeInTheDocument());
  });
});

describe("执行者详情（/executors/<id>）", () => {
  it("声明与主机、默认的模型（可改）、在跑的活、最近的运行（点进轨迹）与用量", async () => {
    mount(server().impl, "/executors/team");
    expect(await screen.findByRole("heading", { name: "团队执行者" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "模型" })).toHaveValue("opus");
    expect(screen.getByText("不在本机（在 mbp 上）")).toBeInTheDocument();
    const running = within(screen.getByRole("region", { name: "在跑的活" }));
    expect(await running.findByRole("link", { name: "整理诊断页" })).toHaveAttribute("href", "/items/itm_1");
    const recent = within(screen.getByRole("region", { name: "最近的运行" }));
    expect((await recent.findAllByRole("link"))[0]).toHaveAttribute("href", "/runs/run_0");
    await waitFor(() => expect(screen.getByText("1,234")).toBeInTheDocument());
  });
});
