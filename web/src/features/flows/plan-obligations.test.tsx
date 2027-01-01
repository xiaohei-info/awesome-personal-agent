import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { withSession } from "../../app/test-session";
import { feature } from "./index";
import type { FlowView, PlanRevision, PlanRow, PlanUnitView, PlanView, TurnObligationsView } from "./types";

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const NOW = "2026-12-18T10:30:00Z";

function makeFlowView(): FlowView {
  return {
    id: "flw_plan",
    title: "订单服务重构",
    project: "prj_apa",
    phase: "waiting",
    created_at: "2026-12-18T08:00:00Z",
    updated_at: NOW,
    flow: {
      driver: "playbook",
      playbook: "design-plan",
      graph: {
        id: "design-plan",
        steps: [
          { id: "decompose", role: "planner" },
          { id: "units", expand: { unit: "unit-delivery", max_parallel: 4 }, on: { again: "increment", advance: "final_accept" } },
          { id: "final_accept", role: "acceptor" },
        ],
      },
      budget: { max_turns: 40, max_again: 10, max_idle: 6, max_parallel: 4, max_fixes: 5 },
      state: {
        step: "units",
        gen: 1,
        turns: 2,
        idle: 0,
        wait: { kind: "units", since: NOW },
        plan: { rev: 2 },
      },
    },
    subjects: [],
    turns: [
      {
        id: "trn_review_1",
        no: 1,
        gen: 1,
        step: "decompose",
        executor: "exe-a",
        phase: "done",
        conclusion: "advance",
        summary: "拆成 4 个单元",
        created_at: "2026-12-18T08:05:00Z",
        updated_at: "2026-12-18T08:15:00Z",
      },
    ],
    permits: [],
    guaranteed: true,
    units: [],
  };
}

function makePlanRows(): PlanRow[] {
  return [
    { id: "u1", item: "itm_u1", title: "数据表迁移", state: "done", phase: "done", depth: 0, seq: 1, weight: 2, repo: "repo-api" },
    { id: "u2", item: "itm_u2", title: "订单接口", state: "running", phase: "waiting", depth: 1, seq: 2, weight: 1, repo: "repo-api", deps: ["u1"], parked: true },
    { id: "fx1", item: "itm_fx1", title: "修复迁移索引", state: "running", phase: "open", depth: 1, seq: 3, weight: 1, repo: "repo-api", deps: ["u1"], fix_of: ["review/dfx-1234"], fix_for: "u1" },
    { id: "u3", item: "itm_u3", title: "管理端页面", state: "pending", phase: "waiting", depth: 2, seq: 4, weight: 0, repo: "repo-web", deps: ["u2"], held: true, complexity: "heavy" },
  ];
}

function makeUnitDetails(): Record<string, PlanUnitView> {
  const rows = makePlanRows();
  return {
    u2: {
      ...rows[1],
      body: "实现订单读写接口与幂等校验。",
      contract: { objective: "Expose /orders endpoints", non_goals: ["billing"] },
      inputs: ["orders-table"],
      outputs: ["orders-api"],
      scope: ["api/orders"],
      claims: [{ kind: "flow", id: "F1" }],
      rev: 1,
      dependents: ["u3"],
      progress: { id: "u2", title: "订单接口", item: "itm_u2", state: "running", phase: "waiting", step: "review" },
    },
    u3: {
      ...rows[3],
      body: "展示订单列表与筛选。",
      contract: { objective: "Orders list UI" },
      inputs: ["orders-api"],
      outputs: ["orders-ui"],
      scope: ["web/orders"],
      claims: [{ kind: "action", id: "A1" }],
      rev: 1,
      dependents: [],
      // Not started: no progress => no clickable unit flow link (avoids 404).
    },
  };
}

function makeRevisions(): PlanRevision[] {
  return [
    {
      seq: 10,
      at: "2026-12-18T08:15:00Z",
      type: "flow.plan_set",
      by: "system",
      payload: { rev: 1, units: 3, edges: 2 },
    },
    {
      seq: 22,
      at: "2026-12-18T09:20:00Z",
      type: "flow.plan_amended",
      by: "exe-a",
      reason: "修复 u1 遗漏索引",
      payload: { rev: 2, base_rev: 1, via: "work", ops: "add_unit:fx1(fix), add_dep:fx1->u2", handled: ["itm_u2"] },
    },
  ];
}

function makeObligations(): TurnObligationsView {
  return {
    turn: "trn_review_1",
    flow: "flw_plan",
    step: "decompose",
    ref: {
      blob: "apa://blob/abcd",
      count: 4,
      digest: "abcd",
      truncated: 2,
      unresolved: ["design_doc:$.missing[]"],
      invalid: ["bad-id (contains whitespace)"],
    },
    obligations: [
      { id: "dim:authority", text: "核对权限边界", category: "static" },
      { id: "flow:F1", text: "主下单流程", category: "acceptance" },
      { id: "flow:F2", text: "退款流程", category: "acceptance" },
      { id: "flow:F3", text: "导出对账", category: "acceptance" },
    ],
    answers: [
      { id: "dim:authority", status: "pass", locator: "file:api/orders.go#L42" },
      { id: "flow:F1", status: "fail", note: "缺少幂等键校验" },
      { id: "flow:F2", status: "na", note: "本期不涉及退款能力" },
    ],
    verdict: {
      met: false,
      missing: 1,
      failed: 1,
      invalid: 0,
      examples: ["flow:F1: fail", "flow:F3: missing"],
    },
  };
}

function makeServer(opts: {
  pageSize?: number;
  amendQueue?: Response[];
  onAmend409Rev?: number;
} = {}) {
  const rows = makePlanRows();
  const details = makeUnitDetails();
  const revisions = makeRevisions();
  const obligations = makeObligations();
  const calls: { method: string; url: string; body?: any; idemKey?: string | null }[] = [];
  let rev = 2;
  const queue = [...(opts.amendQueue ?? [])];

  const fetchImpl = (async (input: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const headers = (init.headers ?? {}) as Record<string, string>;
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    calls.push({ method, url: input, body, idemKey: headers["Idempotency-Key"] ?? null });

    const u = new URL(input, "http://test");
    if (u.pathname === "/v1/projects") return json(200, { projects: [{ id: "prj_apa", name: "APA" }] });
    if (u.pathname === "/v1/executors") return json(200, { executors: [{ id: "exe-a", label: "Agent A" }] });
    if (u.pathname === "/v1/runs") return json(200, { runs: [] });
    if (u.pathname === "/v1/flows") return json(200, { flows: [] });
    if (u.pathname === "/v1/flows/flw_plan") {
      const fv = makeFlowView();
      fv.flow.state.plan = { rev };
      return json(200, fv);
    }
    if (u.pathname === "/v1/flows/flw_plan/plan") {
      const st = u.searchParams.get("state") ?? "";
      const repo = u.searchParams.get("repo") ?? "";
      const cursor = u.searchParams.get("cursor") ?? "";
      const filtered = rows.filter((r) => (!st || r.state === st) && (!repo || r.repo === repo));
      const counts: Record<string, number> = {};
      for (const r of rows) counts[r.state] = (counts[r.state] ?? 0) + 1;
      let page = filtered;
      let next_cursor: string | undefined;
      if (opts.pageSize && opts.pageSize > 0) {
        const start = cursor ? filtered.findIndex((r) => `${r.depth}.${r.seq}` === cursor) + 1 : 0;
        page = filtered.slice(start, start + opts.pageSize);
        if (start + opts.pageSize < filtered.length && page.length > 0) {
          const last = page[page.length - 1];
          next_cursor = `${last.depth}.${last.seq}`;
        }
      }
      const plan: PlanView = {
        flow: "flw_plan",
        rev,
        counts,
        fixes: { used: 1, max: 5 },
        total: filtered.length,
        units: page,
        ...(next_cursor ? { next_cursor } : {}),
      };
      return json(200, plan);
    }
    const unitMatch = u.pathname.match(/^\/v1\/flows\/flw_plan\/plan\/units\/([^/]+)$/);
    if (unitMatch) {
      const d = details[decodeURIComponent(unitMatch[1])];
      return d ? json(200, d) : json(404, { code: "not_found", why: "no unit", next: "check" });
    }
    if (u.pathname === "/v1/flows/flw_plan/plan/revisions") {
      return json(200, { revisions });
    }
    if (u.pathname === "/v1/flows/flw_plan/amend" && method === "POST") {
      const next = queue.shift();
      if (next) {
        if (next.status === 409 && opts.onAmend409Rev != null) rev = opts.onAmend409Rev;
        return next;
      }
      rev += 1;
      return json(200, { id: "flw_plan", rev, via: "owner" });
    }
    if (u.pathname === "/v1/turns/trn_review_1/obligations") {
      return json(200, obligations);
    }
    return json(200, { items: [], pending: [], counts: {} });
  }) as unknown as typeof fetch;

  return { fetchImpl, calls };
}

function renderFlow(fetchImpl: typeof fetch, path = "/flows/flw_plan") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App fetchImpl={withSession(fetchImpl)} features={[feature]} />
    </MemoryRouter>,
  );
}

describe("Flow 2.0 计划页签与回合义务只读展示（WU16）", () => {
  it("按 depth 分组展示单元、修复预算 used/max、筛选、Peek 抽屉（无 progress 不链子流程）、攒批 amend 与修订历史", async () => {
    const srv = makeServer();
    const u = userEvent.setup();
    renderFlow(srv.fetchImpl);

    await screen.findByRole("heading", { level: 1, name: "订单服务重构" });
    await u.click(screen.getByRole("tab", { name: "计划" }));

    // 页头显示修订版本与修复预算 used / max
    expect(await screen.findByText("第 2 版")).toBeInTheDocument();
    expect(screen.getByText("修复预算 1 / 5")).toBeInTheDocument();

    // 按 depth 分组渲染 + 行标记（id、标题、仓、权重、修复 fix_for、搁置、停放）
    const d0 = screen.getByRole("region", { name: "第 0 层 · 1 个单元" });
    expect(within(d0).getByText("数据表迁移")).toBeInTheDocument();
    expect(within(d0).getByText("权重 2")).toBeInTheDocument();

    const d1 = screen.getByRole("region", { name: "第 1 层 · 2 个单元" });
    expect(within(d1).getByText("已停放")).toBeInTheDocument();
    expect(within(d1).getByText("修复 u1")).toBeInTheDocument();

    const d2 = screen.getByRole("region", { name: "第 2 层 · 1 个单元" });
    expect(within(d2).getByText("已搁置")).toBeInTheDocument();
    expect(within(d2).getByText("难度：重")).toBeInTheDocument();
    expect(within(d2).getByText("repo-web")).toBeInTheDocument();

    // 按状态与仓筛选调用带查询参数的 GET /v1/flows/{id}/plan
    await u.selectOptions(screen.getByRole("combobox", { name: "按仓库筛选" }), "repo-web");
    await waitFor(() => expect(srv.calls.some((c) => c.url === "/v1/flows/flw_plan/plan?repo=repo-web")).toBe(true));
    expect(screen.queryByText("数据表迁移")).not.toBeInTheDocument();
    expect(screen.getByText("管理端页面")).toBeInTheDocument();

    // 恢复全部仓
    await u.selectOptions(screen.getByRole("combobox", { name: "按仓库筛选" }), "");
    await screen.findByText("数据表迁移");

    // 点击已启动单元 u2：打开 Peek 抽屉，展示说明与契约 PreText、通用字段、上下游、可点子流程链接
    await u.click(screen.getByRole("button", { name: /订单接口/ }));
    const peek = await screen.findByRole("complementary", { name: /订单接口/ });
    expect(await within(peek).findByText("实现订单读写接口与幂等校验。")).toBeInTheDocument();
    expect(within(peek).getByText(/"Expose \/orders endpoints"/)).toBeInTheDocument();
    expect(within(peek).getByText("orders-table")).toBeInTheDocument();
    expect(within(peek).getByText("flow:F1")).toBeInTheDocument();
    expect(within(peek).getByRole("link", { name: "打开子单元详情" })).toHaveAttribute("href", "/flows/itm_u2");

    // 跳转到下游未启动单元 u3：progress == null 时不展示可点子流程链接，避免 404
    await u.click(within(peek).getByRole("button", { name: "u3" }));
    expect(await within(peek).findByText("展示订单列表与筛选。")).toBeInTheDocument();
    expect(within(peek).queryByRole("link", { name: "打开子单元详情" })).toBeNull();
    expect(within(peek).getByText("尚未启动子流程")).toBeInTheDocument();

    // 在抽屉里攒一批 ops：解除搁置 + 加依赖 + 放弃（带 satisfies_dependents）
    await u.click(within(peek).getByRole("button", { name: "解除搁置" }));
    await u.selectOptions(within(peek).getByRole("combobox", { name: "新增上游依赖" }), "fx1");
    await u.click(within(peek).getByRole("button", { name: "加依赖" }));
    await u.click(within(peek).getByRole("checkbox", { name: "放弃时视为满足下游" }));
    await u.click(within(peek).getByRole("button", { name: "放弃单元" }));

    // 再通过「新增单元」表单追加一个 add_unit op
    await u.click(screen.getByRole("button", { name: "＋ 新增单元" }));
    const form = screen.getByRole("form", { name: "新增单元" });
    await u.type(within(form).getByLabelText("单元 ID"), "u4");
    await u.type(within(form).getByLabelText("标题"), "对账脚本");
    await u.type(within(form).getByLabelText("说明"), "补齐每日对账脚本。");
    await u.type(within(form).getByLabelText("上游依赖（逗号分隔）"), "u1");
    await u.click(within(form).getByRole("button", { name: "加入待提交修订" }));

    // 统一填写原因并一次提交整批 ops（带 base_rev 与 Idempotency-Key）
    const batch = screen.getByRole("region", { name: "待提交修订（4 项）" });
    await u.type(within(batch).getByLabelText("修订原因（可选）"), "调整前端并补对账");
    await u.click(within(batch).getByRole("button", { name: "提交修订" }));

    await waitFor(() => expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/flows/flw_plan/amend")).toBe(true));
    const amendCall = srv.calls.find((c) => c.method === "POST" && c.url === "/v1/flows/flw_plan/amend")!;
    expect(amendCall.idemKey).toMatch(/^amend-/);
    expect(amendCall.body).toEqual({
      base_rev: 2,
      reason: "调整前端并补对账",
      ops: [
        { op: "hold_unit", unit: "u3", held: false },
        { op: "add_dep", from: "fx1", to: "u3" },
        { op: "abandon_unit", unit: "u3", satisfies_dependents: true },
        { op: "add_unit", id: "u4", title: "对账脚本", brief: "补齐每日对账脚本。", purpose: "scope", deps: ["u1"] },
      ],
    });

    // 展开可折叠修订历史，懒加载 GET /v1/flows/{id}/plan/revisions
    expect(srv.calls.some((c) => c.url === "/v1/flows/flw_plan/plan/revisions")).toBe(false);
    await u.click(screen.getByText("修订历史"));
    expect(await screen.findByText("落地 3 个单元，2 条依赖")).toBeInTheDocument();
    expect(screen.getByText("add_unit:fx1(fix), add_dep:fx1->u2")).toBeInTheDocument();
    expect(screen.getByText("处理了 1 份停放报告")).toBeInTheDocument();
  });

  it("回合详情中只读展示义务清单、四态应答、locator/note、verdict 摘要与截断/未解析/非法提示", async () => {
    const srv = makeServer();
    const u = userEvent.setup();
    renderFlow(srv.fetchImpl);

    await screen.findByRole("heading", { level: 1, name: "订单服务重构" });
    // 未展开前不请求 /turns/{id}/obligations
    expect(srv.calls.some((c) => c.url === "/v1/turns/trn_review_1/obligations")).toBe(false);

    await u.click(screen.getByText("义务清单"));
    expect(await screen.findByText("义务未全部满足")).toBeInTheDocument();
    expect(screen.getByText("缺失 1 · 失败 1 · 无效 0")).toBeInTheDocument();
    expect(screen.getByText("超出上限，已截断 2 条")).toBeInTheDocument();
    expect(screen.getByText("存在未解析来源或路径")).toBeInTheDocument();
    expect(screen.getByText("design_doc:$.missing[]")).toBeInTheDocument();
    expect(screen.getByText("存在非法义务 ID")).toBeInTheDocument();
    expect(screen.getByText("bad-id (contains whitespace)")).toBeInTheDocument();

    // 四种应答状态与 locator/note
    expect(screen.getByText("通过")).toBeInTheDocument();
    expect(screen.getByText("file:api/orders.go#L42")).toBeInTheDocument();
    expect(screen.getByText("失败")).toBeInTheDocument();
    expect(screen.getByText("缺少幂等键校验")).toBeInTheDocument();
    expect(screen.getByText("不适用")).toBeInTheDocument();
    expect(screen.getByText("本期不涉及退款能力")).toBeInTheDocument();
    expect(screen.getByText("未应答")).toBeInTheDocument();
  });

  it("新增单元表单支持真实 unit_contract 与 claims JSON，非法输入本地报错拦住", async () => {
    const srv = makeServer();
    const u = userEvent.setup();
    renderFlow(srv.fetchImpl, "/flows/flw_plan?tab=plan");

    await screen.findByText("第 2 版");
    await u.click(screen.getByRole("button", { name: "＋ 新增单元" }));
    const form = screen.getByRole("form", { name: "新增单元" });
    await u.type(within(form).getByLabelText("单元 ID"), "u5");
    await u.type(within(form).getByLabelText("标题"), "报表导出");
    await u.type(within(form).getByLabelText("说明"), "实现 CSV 导出接口。");

    const contractBox = within(form).getByLabelText("契约（JSON 对象，可选）");
    const claimsBox = within(form).getByLabelText("认领项（JSON 数组，可选）");

    // 非法 contract（数组/语法错）阻止提交并提示
    fireEvent.change(contractBox, { target: { value: "[1, 2]" } });
    await u.click(within(form).getByRole("button", { name: "加入待提交修订" }));
    expect(within(form).getByRole("alert")).toHaveTextContent("契约必须是合法的 JSON 对象");
    expect(screen.queryByRole("region", { name: /待提交修订/ })).toBeNull();

    // 填入真实 unit_contract 载荷，但 claims 非法时阻止提交
    const realContract = {
      objective: "Export orders as CSV",
      source_of_truth: ["design_doc#export"],
      non_goals: ["Excel formatting"],
      verification_notes: "Run export handler unit tests",
    };
    fireEvent.change(contractBox, { target: { value: JSON.stringify(realContract) } });
    fireEvent.change(claimsBox, { target: { value: '[{"kind":"flow"}]' } });
    await u.click(within(form).getByRole("button", { name: "加入待提交修订" }));
    expect(within(form).getByRole("alert")).toHaveTextContent("认领项必须是 JSON 数组");

    // 填入合法 claims 后加入暂存并提交，验证请求体带完整 contract 与 claims
    fireEvent.change(claimsBox, { target: { value: '[{"kind":"flow","id":"F3"}]' } });
    await u.click(within(form).getByRole("button", { name: "加入待提交修订" }));

    const batch = screen.getByRole("region", { name: "待提交修订（1 项）" });
    await u.click(within(batch).getByRole("button", { name: "提交修订" }));
    await waitFor(() => expect(srv.calls.some((c) => c.method === "POST" && c.url === "/v1/flows/flw_plan/amend")).toBe(true));
    const amendCall = srv.calls.find((c) => c.method === "POST" && c.url === "/v1/flows/flw_plan/amend")!;
    expect(amendCall.body.ops).toEqual([
      {
        op: "add_unit",
        id: "u5",
        title: "报表导出",
        brief: "实现 CSV 导出接口。",
        purpose: "scope",
        contract: realContract,
        claims: [{ kind: "flow", id: "F3" }],
      },
    ]);
  });

  it("amend 失败保留暂存、改 reason 刷新 Idempotency-Key、409 自动重载刷新 base_rev 并可一键重试，且抽屉不做前端状态猜测", async () => {
    const srv = makeServer({
      amendQueue: [
        json(400, { code: "invalid_request", why: "unit u2 is running", next: "remove invalid op" }),
        json(409, { code: "conflict", reason: "plan_rev_changed", why: "plan moved to rev 3", next: "reload and retry" }),
      ],
      onAmend409Rev: 3,
    });
    const u = userEvent.setup();
    renderFlow(srv.fetchImpl, "/flows/flw_plan?tab=plan");

    await screen.findByText("第 2 版");

    // 点击 running 状态单元 u2：抽屉不做前端状态机猜测，依然统一展示操作入口，由服务端判定
    await u.click(screen.getByRole("button", { name: /订单接口/ }));
    const peek = await screen.findByRole("complementary", { name: /订单接口/ });
    await within(peek).findByText("实现订单读写接口与幂等校验。");
    await u.click(within(peek).getByRole("button", { name: "搁置" }));

    const batch = screen.getByRole("region", { name: "待提交修订（1 项）" });
    await u.type(within(batch).getByLabelText("修订原因（可选）"), "先暂停");
    await u.click(within(batch).getByRole("button", { name: "提交修订" }));

    // 1) 400 失败：展示服务端错误，暂存保留
    expect(await within(batch).findByRole("alert")).toHaveTextContent(/unit u2 is running/);
    expect(screen.getByRole("region", { name: "待提交修订（1 项）" })).toBeInTheDocument();

    // 2) 修改 reason 会刷新 Idempotency-Key，再提交触发 409 plan_rev_changed
    await u.type(within(batch).getByLabelText("修订原因（可选）"), "重审");
    await u.click(within(batch).getByRole("button", { name: "提交修订" }));

    // 409 自动重拉计划刷新到第 3 版，并保留暂存 ops 供一键重试
    await waitFor(() => expect(within(batch).getByRole("alert")).toHaveTextContent(/plan moved to rev 3/));
    expect(await screen.findByText("第 3 版")).toBeInTheDocument();
    expect(within(batch).getByText(/计划已刷新到第 3 版/)).toBeInTheDocument();

    // 3) 一键重试：带上刷新后的 base_rev=3 与全新 Idempotency-Key 并成功
    await u.click(within(batch).getByRole("button", { name: "提交修订" }));
    await waitFor(() => expect(screen.queryByRole("region", { name: /待提交修订/ })).toBeNull());

    const amends = srv.calls.filter((c) => c.method === "POST" && c.url === "/v1/flows/flw_plan/amend");
    expect(amends).toHaveLength(3);
    expect(amends[0].body.base_rev).toBe(2);
    expect(amends[1].body.base_rev).toBe(2);
    expect(amends[2].body.base_rev).toBe(3);
    // 改 reason 后 key 变化，409 重载后重试 key 也变化
    expect(amends[1].idemKey).not.toBe(amends[0].idemKey);
    expect(amends[2].idemKey).not.toBe(amends[1].idemKey);
  });

  it("计划分页：点击加载更多按 cursor 拉取并追加后续单元，无下一页时收起按钮", async () => {
    const srv = makeServer({ pageSize: 2 });
    const u = userEvent.setup();
    renderFlow(srv.fetchImpl, "/flows/flw_plan?tab=plan");

    expect(await screen.findByText("数据表迁移")).toBeInTheDocument();
    expect(screen.getByText("订单接口")).toBeInTheDocument();
    expect(screen.queryByText("管理端页面")).toBeNull();

    const moreBtn = screen.getByRole("button", { name: "加载更多" });
    await u.click(moreBtn);

    expect(await screen.findByText("管理端页面")).toBeInTheDocument();
    expect(screen.getByText("修复迁移索引")).toBeInTheDocument();
    // 第一页内容保留
    expect(screen.getByText("数据表迁移")).toBeInTheDocument();
    expect(srv.calls.some((c) => c.url === "/v1/flows/flw_plan/plan?cursor=1.2")).toBe(true);
    expect(screen.queryByRole("button", { name: "加载更多" })).toBeNull();
  });
});
