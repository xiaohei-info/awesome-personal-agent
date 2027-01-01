import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../../app/App";
import { LEDGER_EVENT } from "../../app/running";
import { withSession } from "../../app/test-session";
import { resetOverviewMemory } from "./FlowsOverviewPage";
import { feature } from "./index";
import type { FlowSummary, FlowView } from "./types";

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const NOW = "2026-12-14T10:30:00Z";

function makeSummaryList(): FlowSummary[] {
  return [
    {
      id: "flw_multi",
      title: "Flow 总览与详情页多单元交付",
      project: "prj_apa",
      phase: "waiting",
      driver: "playbook",
      playbook: "plan-units",
      step: "units",
      step_index: 2,
      step_total: 5,
      gen: 1,
      turns: 1,
      max_turns: 20,
      wait: "units",
      risk: "normal",
      guaranteed: true,
      units: { total: 4, done: 1, running: 1, needs_owner: 1, pending: 1 },
      active_runs: [{ run: "run_u3", turn: "trn_u3", unit: "u3", unit_title: "通知渠道", step: "fix", executor: "exe-b", started_at: "2026-12-14T09:59:00Z" }],
      created_at: "2026-12-14T08:16:00Z",
      updated_at: NOW,
    },
    {
      id: "flw_u3",
      title: "u3 通知渠道",
      project: "prj_apa",
      phase: "open",
      driver: "playbook",
      playbook: "unit-delivery",
      step: "fix",
      gen: 1,
      turns: 4,
      parent_flow: "flw_multi",
      origin: "unit",
      risk: "normal",
      guaranteed: true,
      updated_at: NOW,
    },
    {
      id: "flw_need",
      title: "合并 PR #695",
      project: "prj_apa",
      phase: "needs_input",
      driver: "playbook",
      playbook: "change-delivery",
      step: "merge",
      step_index: 5,
      step_total: 6,
      gen: 1,
      turns: 4,
      max_turns: 20,
      subjects: ["PR #695"],
      ask_class: "merge_own",
      ask_summary: "批准合并自己的改动",
      risk: "needs_you",
      guaranteed: true,
      created_at: "2026-12-14T03:00:00Z",
      updated_at: NOW,
    },
    {
      id: "flw_norm",
      title: "定时任务调度改造",
      project: "prj_beta",
      phase: "waiting",
      driver: "playbook",
      playbook: "change-delivery",
      step: "implement",
      step_index: 1,
      step_total: 6,
      gen: 1,
      turns: 1,
      max_turns: 20,
      wait: "hold",
      risk: "normal",
      guaranteed: true,
      created_at: "2026-12-14T09:00:00Z",
      updated_at: NOW,
    },
  ];
}

function makeDetailView(): FlowView {
  return {
    id: "flw_multi",
    title: "Flow 总览与详情页多单元交付",
    project: "prj_apa",
    phase: "waiting",
    created_at: "2026-12-14T08:16:00Z",
    updated_at: NOW,
    subjects: ["Issue #703", "PR #706"],
    guaranteed: true,
    permits: [{ id: "pmt_1", effect: "push_branch", subject: "PR #706", state: "used", via: "autonomy" }],
    flow: {
      driver: "playbook",
      playbook: "plan-units",
      budget: { max_turns: 20, max_again: 3, max_idle: 2 },
      graph: {
        steps: [
          { id: "plan", role: "planner", on: { advance: "classify" } },
          { id: "classify", gate: "small_change", on: { pass: "review_light", fail: "units" } },
          { id: "review_light", role: "reviewer_light", on: { advance: "merge" } },
          { id: "units", expand: { unit: "unit-delivery" }, on: { advance: "accept" } },
          { id: "accept", role: "acceptor", on: { advance: "merge" } },
        ],
      },
      state: {
        step: "units",
        gen: 1,
        turns: 1,
        idle: 0,
        wait: { kind: "units", ref: "units" },
        change: { files: 28, additions: 1420, deletions: 86 },
      },
    },
    turns: [
      {
        id: "trn_1",
        no: 1,
        gen: 1,
        step: "plan",
        executor: "exe-a",
        phase: "done",
        conclusion: "advance",
        summary: "拆成 4 个独立单元",
        assumptions: ["复用现有索引"],
        rollback: "回滚单个分支",
        verification: "go test ./...",
        created_at: "2026-12-14T08:16:00Z",
        updated_at: "2026-12-14T08:30:00Z",
      },
    ],
    units: [
      {
        id: "u1",
        title: "数据结构",
        state: "done",
        item: "flw_u1",
        phase: "done",
        turns: 4,
        commit: "4f56d262",
      },
      {
        id: "u3",
        title: "通知渠道接入",
        state: "running",
        item: "flw_u3",
        phase: "open",
        step: "fix",
        steps: ["implement", "verify", "review", "fix"],
        turns: 4,
        max_turns: 12,
        rework: 1,
        max_rework: 3,
        idle: 0,
        max_idle: 2,
        open_blockers: 2,
        blockers: [
          { id: "B1", severity: "blocker", status: "open", evidence: "并发探针未限制上限" },
          { id: "B2", severity: "blocker", status: "open", evidence: "外部密钥过滤 last_action" },
        ],
        executor: "exe-b",
        turn_id: "trn_u3",
        turn_no: 2,
        run: {
          id: "run_u3",
          state: "running",
          started_at: "2026-12-14T09:59:00Z",
          model: "model-x",
          thinking: "medium",
          steerable: true,
        },
        failover: { to: "exe-a", role: "implementer", runner: "task" },
      },
      {
        id: "u4",
        title: "状态同步",
        state: "running",
        item: "flw_u4",
        phase: "open",
        step: "implement",
        steps: ["implement", "verify", "review", "fix"],
        turns: 1,
        max_turns: 12,
        executor: "exe-a",
        turn_id: "trn_u4",
        turn_no: 1,
        run: {
          id: "run_u4_queued",
          state: "queued",
        },
      },
      { id: "u5", title: "前端总览页", deps: ["u3"], state: "pending" },
      { id: "u6", title: "移动端抽屉", deps: ["u3"], state: "pending" },
    ],
  };
}

function fakeServer(flowsRef: { list: FlowSummary[] }, detailRef: { view: FlowView }) {
  const calls: { method: string; url: string; body?: unknown }[] = [];
  const impl = (async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, url, body });
    if (url === "/v1/flows" && method === "GET") return json(200, { flows: flowsRef.list });
    if (url === "/v1/flows/flw_multi" && method === "GET") return json(200, detailRef.view);
    if (url.startsWith("/v1/runs/liveness")) {
      return json(200, {
        silent_after_sec: 900,
        runs: {
          run_u3: {
            state: "fresh",
            silent: true,
            last_activity_at: "2026-12-14T09:59:00Z",
            last_action: "bash (running): go test -race ./kernel/...",
          },
        },
      });
    }
    if (url === "/v1/projects") {
      return json(200, {
        projects: [
          { id: "prj_apa", name: "APA" },
          { id: "prj_beta", name: "示例项目" },
        ],
      });
    }
    if (url === "/v1/executors") {
      return json(200, {
        executors: [
          { id: "exe-b", label: "worker-b" },
          { id: "exe-a", label: "worker-a" },
        ],
      });
    }
    if (url === "/v1/runs/active") return json(200, { runs: [] });
    if (url === "/v1/flows/flw_u3/failover" && method === "POST") {
      flowsRef.list = flowsRef.list.map((f) => (f.id === "flw_multi" ? { ...f, active_runs: [] } : f));
      return json(200, { id: "flw_u3", turn: "trn_u3", to: "exe-a" });
    }
    if (url === "/v1/runs/run_u3/steer" && method === "POST") {
      return json(200, { delivered: true });
    }
    if (/^\/v1\/flows\/[^/]+\/(pause|resume|stop|budget)$/.test(url) && method === "POST") {
      return json(200, { id: "flw_u3" });
    }
    if (url === "/v1/runs/run_u3/stop" && method === "POST") {
      return json(200, { run: { id: "run_u3", state: "stopped" } });
    }
    if (url === "/v1/audit/activity?limit=1") return json(404, { code: "not_found" });
    return json(200, {});
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(path: string, impl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App features={[feature]} fetchImpl={withSession(impl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => {
  sessionStorage.clear();
  resetOverviewMemory();
});

describe("流程总览与详情页（#706）", () => {
  it("总览页只列顶层流程、按风险分组并把静默运行提升到卡住或出错，支持筛选与返回保留条件", async () => {
    const user = userEvent.setup();
    const scrollSpy = vi.spyOn(window, "scrollTo").mockImplementation(() => undefined);
    const flowsRef = { list: makeSummaryList() };
    const detailRef = { view: makeDetailView() };
    const srv = fakeServer(flowsRef, detailRef);

    mount("/flows", srv.impl);

    // Wait for liveness to settle so flw_multi lands in "卡住或出错" before asserting (avoids remount race, B2).
    const stuckSection = await screen.findByRole("region", { name: "卡住或出错" });
    expect(within(stuckSection).getByText("Flow 总览与详情页多单元交付")).toBeInTheDocument();
    expect(within(stuckSection).getByText(/u3 修复/)).toBeInTheDocument();
    expect(stuckSection.querySelector('.flow-strip[data-tone="bad"]')).not.toBeNull();
    expect(screen.queryByText("u3 通知渠道")).toBeNull();
    const nav = screen.getByRole("navigation", { name: "主导航" });
    expect(within(nav).getByRole("link", { name: /流程/ })).toHaveTextContent("流程3");

    const needsSection = screen.getByRole("region", { name: "等你" });
    expect(within(needsSection).getByText("合并 PR #695")).toBeInTheDocument();
    expect(needsSection.querySelector('.flow-strip[data-tone="warn"]')).not.toBeNull();

    const normalSection = screen.getByRole("region", { name: "正常推进" });
    expect(within(normalSection).getByText("定时任务调度改造")).toBeInTheDocument();

    // Filter by project APA -> 示例项目 card disappears.
    await user.selectOptions(screen.getByLabelText("按项目筛选"), "prj_apa");
    expect(screen.queryByText("定时任务调度改造")).toBeNull();
    expect(screen.getByText("Flow 总览与详情页多单元交付")).toBeInTheDocument();

    // Enter detail page and come back: project filter stays selected.
    Object.defineProperty(window, "scrollY", { value: 240, configurable: true });
    await user.click(screen.getByRole("link", { name: "Flow 总览与详情页多单元交付" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Flow 总览与详情页多单元交付" })).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: /返回流程列表/ }));
    const returnedStuck = await screen.findByRole("region", { name: "卡住或出错" });
    expect(within(returnedStuck).getByText("Flow 总览与详情页多单元交付")).toBeInTheDocument();
    expect((screen.getByLabelText("按项目筛选") as HTMLSelectElement).value).toBe("prj_apa");
    expect(screen.queryByText("定时任务调度改造")).toBeNull();
    scrollSpy.mockRestore();
  });

  it("详情页展示四态步骤条、自动检查与跳过原因、子单元内联进度与折叠待开始、无内核黑话，并联动 failover/steer/pause 与事件同步", async () => {
    const user = userEvent.setup();
    const flowsRef = { list: makeSummaryList() };
    const detailRef = { view: makeDetailView() };
    const srv = fakeServer(flowsRef, detailRef);

    mount("/flows/flw_multi", srv.impl);
    expect(await screen.findByRole("heading", { level: 1, name: "Flow 总览与详情页多单元交付" })).toBeInTheDocument();

    // 4-state step bar: done, skipped, current, pending.
    const stepper = screen.getAllByRole("list", { name: "流程步骤" })[0];
    expect(stepper.querySelector('[data-status="done"]')).toHaveTextContent("拆计划");
    expect(stepper.querySelector('[data-status="skipped"]')).toHaveTextContent("轻评审");
    expect(stepper.querySelector('[data-status="current"]')).toHaveTextContent("分单元做");
    expect(stepper.querySelector('[data-status="pending"]')).toHaveTextContent("验收");

    // Automatic gate check & explicit skip explanation.
    expect(screen.getByText("自动检查，没有跑回合")).toBeInTheDocument();
    expect(screen.getByText(/改动不算小（28 个文件 \+1420\/-86）/)).toBeInTheDocument();
    expect(screen.getByText(/已跳过：改动超出单步直出范围/)).toBeInTheDocument();

    // Pending units (u5, u6) are collapsed by default and can expand; unstarted units are not selectable (N8).
    expect(screen.getByText(/u5 前端总览页、u6 移动端抽屉 待开始/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "展开其余 2 个待开始单元" }));
    const u5Text = screen.getByText("u5 前端总览页");
    expect(u5Text).toBeInTheDocument();
    expect(u5Text.closest("button")).toBeNull();
    expect(u5Text.closest("li")?.getAttribute("data-selected")).toBeNull();

    // Liveness probes only running runs (run_u3), never queued runs (run_u4_queued) (B1).
    await waitFor(() =>
      expect(srv.calls.some((c) => c.method === "GET" && c.url.startsWith("/v1/runs/liveness"))).toBe(true),
    );
    const livenessCalls = srv.calls.filter((c) => c.method === "GET" && c.url.startsWith("/v1/runs/liveness"));
    expect(livenessCalls.every((c) => c.url.includes("run_u3") && !c.url.includes("run_u4_queued"))).toBe(true);

    // Inline unit progress & liveness alert & zero kernel jargon.
    expect(screen.getByText("返工 1/3")).toBeInTheDocument();
    expect(screen.getByText("未关阻塞 2")).toBeInTheDocument();
    expect(screen.getByText(/并发探针未限制上限/)).toBeInTheDocument();
    expect(screen.getByText("对外动作的批准")).toBeInTheDocument();
    expect(screen.queryByText(/世代|连续空转|效果许可/)).toBeNull();

    // Steer active unit run (#13.6).
    const steerInput = screen.getByLabelText("给当前回合追加要求或排查线索…");
    await user.type(steerInput, "先跑单个测试");
    await user.click(screen.getByRole("button", { name: "发送" }));
    await waitFor(() =>
      expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/runs/run_u3/steer")).toBe(true),
    );
    expect(await screen.findByText("已送达当前回合")).toBeInTheDocument();

    // Manual failover on the unit subflow (#704).
    await user.click(screen.getByRole("button", { name: "换到 worker-a 重跑" }));
    await waitFor(() =>
      expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/flows/flw_u3/failover")).toBe(true),
    );

    // Pause and grant +5 turns.
    await user.click(screen.getByRole("button", { name: "暂停" }));
    await waitFor(() =>
      expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/flows/flw_u3/pause")).toBe(true),
    );
    await user.click(screen.getByRole("button", { name: "再给 5 回合" }));
    await waitFor(() =>
      expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/flows/flw_u3/budget")).toBe(true),
    );

    // Real-time refresh triggered by LEDGER_EVENT (GET /v1/events) with no polling timer.
    const beforeGets = srv.calls.filter((c) => c.method === "GET" && c.url === "/v1/flows/flw_multi").length;
    act(() => {
      window.dispatchEvent(new CustomEvent(LEDGER_EVENT, { detail: ["flow.turn_started"] }));
    });
    await waitFor(() => {
      const afterGets = srv.calls.filter((c) => c.method === "GET" && c.url === "/v1/flows/flw_multi").length;
      expect(afterGets).toBeGreaterThan(beforeGets);
    });
  });

  it("详情页列出各角色当前的执行者、模型与思考档，按难度另设的单列一行", async () => {
    const view: FlowView = { ...makeDetailView(), roles: [
      { role: "implementer", executor: ["exe-a", "exe-b"], model: "claude-opus-5-5", thinking: "high" },
      { role: "implementer", complexity: "light", executor: "exe-b", thinking: "low" },
      { role: "reviewer" },
    ] };
    mount("/flows/flw_multi", fakeServer({ list: makeSummaryList() }, { view }).impl);
    const roles = (await screen.findByText("角色与执行者")).closest("details")!;
    await waitFor(() => expect(within(roles).getAllByRole("listitem", { hidden: true }).map((li) => li.textContent)).toEqual([
      "implementer worker-a、worker-b · Claude Opus 5.5 · 思考 high",
      "implementer 难度：轻 worker-b · 思考 low",
      "reviewer 未配置执行者",
    ]));
  });

  it("移动端点击底部操作按钮或单元打开底部抽屉，按 Esc 关闭", async () => {
    const user = userEvent.setup();
    const flowsRef = { list: makeSummaryList() };
    const detailRef = { view: makeDetailView() };
    const srv = fakeServer(flowsRef, detailRef);

    mount("/flows/flw_multi", srv.impl);
    await screen.findByRole("heading", { level: 1, name: "Flow 总览与详情页多单元交付" });

    await user.click(screen.getByRole("button", { name: /操作与状态/ }));
    const dialog = screen.getByRole("dialog", { name: "操作与状态" });
    expect(within(dialog).getByRole("button", { name: "换到 worker-a 重跑" })).toBeInTheDocument();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "操作与状态" })).toBeNull();
  });

  it("renders status badge, duration, and fallback hint for dropped turns without summary", async () => {
    const view = makeDetailView();
    view.turns = [
      {
        id: "t_plan_dropped",
        no: 1,
        gen: 1,
        step: "plan",
        executor: "worker-a",
        phase: "dropped",
        created_at: "2026-04-01T08:00:00Z",
        updated_at: "2026-04-01T08:02:00Z",
      },
      ...view.turns,
    ];
    const flowsRef = { list: makeSummaryList() };
    const detailRef = { view };
    const srv = fakeServer(flowsRef, detailRef);

    mount("/flows/flw_multi", srv.impl);
    await screen.findByRole("heading", { level: 1, name: "Flow 总览与详情页多单元交付" });

    expect(screen.getByText("未完成")).toBeInTheDocument();
    expect(screen.getByText("这一轮未完成（如运行出错或已切换执行者重跑）")).toBeInTheDocument();
    expect(screen.getByText(/2 分钟/)).toBeInTheDocument();
  });
});
