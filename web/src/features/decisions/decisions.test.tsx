import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";
import { sortDecisions, type DecisionItem } from "./DecisionsPage";

// 测试边界替身：按 api/decisions、api/items、api/why 的契约应答（错误体见附录 B.3）。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function item(id: string, over: Partial<Omit<DecisionItem, "ask">> & { ask?: Partial<NonNullable<DecisionItem["ask"]>> } = {}): DecisionItem {
  const { ask, ...rest } = over;
  return {
    id, version: 1, phase: "needs_input", kind: "decision", title: "事项 " + id, priority: "normal",
    ask: { question: "问题 " + id, options: [{ id: "yes", label: "同意" }, { id: "no", label: "拒绝" }], ...ask },
    ...rest,
  };
}

function server(initial: DecisionItem[], decide?: (id: string, body: any) => Response, rejections: Record<string, unknown> = {}) {
  let items = initial;
  const calls: { method: string; path: string; body?: any; csrf: string | null }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    const csrf = (init.headers as Record<string, string> | undefined)?.["X-CSRF-Token"] ?? null;
    calls.push({ method, path: url, body, csrf });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url.startsWith("/v1/executors?")) return json(200, { executors: [{ id: "main", kind: "external-cli", label: "main" }, { id: "rev2", kind: "external-cli", label: "rev2" }], selected: { executor: "main", source: "main" } });
    // The list carries each card's asker (who asks, why): the page does not replay each item (GET /why/{id}).
    if (url === "/v1/items?phase=needs_input")
      return json(200, { items, last_rejections: rejections, askers: Object.fromEntries(items.map((i) => [i.id, { type: "decision.requested", reason: "合并前需要本人确认", actor: {} }])) });
    const why = url.match(/^\/v1\/why\/(.+)$/);
    if (why) return json(200, { id: why[1], steps: [{ seq: 1, type: "decision.requested", reason: "合并前需要本人确认", actor: {}, at: "", object: why[1], chain_depth: 0 }] });
    const d = url.match(/^\/v1\/items\/(.+)\/decide$/);
    if (d && method === "POST") {
      const res = decide?.(d[1], body);
      if (res) return res;
      items = items.filter((i) => i.id !== d[1]);
      return json(200, { id: d[1], version: 2, replayed: false });
    }
    return json(404, { code: "not_found", why: "no such route", next: "x" });
  }) as unknown as typeof fetch;
  return { impl, calls };
}

function mount(fetchImpl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={["/decisions"]}>
      <App features={[feature]} fetchImpl={withSession(fetchImpl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => sessionStorage.clear());

const rej = (over: object = {}) => ({ seq: 9, at: "2030-01-01T00:00:00Z", actor: { type: "agent", principal: "DEL", via: "cli" }, code: "tier_closed", reason: "tier_closed", why: "the Agent's tier does not open this", ...over });

describe("排序", () => {
  it("先按截止（无截止最后），再按优先级", () => {
    const a = item("a", { priority: "low", ask: { deadline: "2030-01-02T00:00:00Z" } });
    const b = item("b", { priority: "urgent" });
    const c = item("c", { priority: "normal", ask: { deadline: "2030-01-01T00:00:00Z" } });
    const d = item("d", { priority: "high", ask: { deadline: "2030-01-01T00:00:00Z" } });
    expect(sortDecisions([a, b, c, d]).map((i) => i.id)).toEqual(["d", "c", "a", "b"]);
  });
});

describe("决策待办页（flow-decision-answer）", () => {
  it("卡片展示问题、选项、推荐、截止，并按截止排序", async () => {
    const s = server([
      item("late", { ask: { question: "晚的", deadline: "2031-01-01T00:00:00Z" } }),
      item("soon", { ask: { question: "早的", deadline: "2030-01-01T00:00:00Z", recommend: "yes" } }),
    ]);
    mount(s.impl);
    const cards = await screen.findAllByRole("article");
    expect(cards.map((c) => within(c).getByRole("heading").textContent)).toEqual(["早的", "晚的"]);
    expect(within(cards[0]).getByRole("button", { name: /同意.*推荐/ })).toBeInTheDocument();
    expect(within(cards[0]).getByText(/截止/)).toBeInTheDocument();
  });

  it("本人选择选项：POST decide 带 choice 与 CSRF，答完从待办消失", async () => {
    const s = server([item("a"), item("b")]);
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "同意" }));
    await screen.findByText("问题 b");
    expect(screen.queryByText("问题 a")).not.toBeInTheDocument();
    const w = s.calls.find((c) => c.method === "POST" && c.path === "/v1/items/a/decide")!;
    expect(w.body).toEqual({ choice: "yes" });
    expect(w.csrf).toBe("tok-1");
  });

  it("别的想法：free_text 时可提交文字；空文字不提交；不允许自由文本时不出现", async () => {
    const s = server([item("a", { ask: { free_text: true } }), item("b")]);
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    expect(within(card).getByRole("button", { name: "提交想法" })).toBeDisabled();
    await userEvent.type(within(card).getByLabelText("别的想法"), "再等一周");
    await userEvent.click(within(card).getByRole("button", { name: "提交想法" }));
    await screen.findByText("问题 b");
    expect(s.calls.find((c) => c.path === "/v1/items/a/decide")!.body).toEqual({ text: "再等一周" });
    const b = screen.getByText("问题 b").closest("article")!;
    expect(within(b).queryByLabelText("别的想法")).not.toBeInTheDocument();
  });

  it("流程交回的「换执行者」：点它先选执行者，回答带上执行者 id；别的选项照常只交选项", async () => {
    const opts = [{ id: "more_turns", label: "再给 5 回合" }, { id: "change_executor", label: "换执行者" }, { id: "end", label: "结束" }];
    const s = server([item("a", { ask: { code: "flow_budget_exhausted", free_text: true, options: opts } }), item("b")]);
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: /换执行者/ }));
    expect(s.calls.some((c) => c.method === "POST")).toBe(false);
    const confirm = within(card).getByRole("button", { name: "换成它" });
    expect(confirm).toBeDisabled();
    await userEvent.selectOptions(await within(card).findByLabelText("换成哪个执行者"), "rev2");
    await userEvent.click(confirm);
    await screen.findByText("问题 b");
    expect(s.calls.find((c) => c.path === "/v1/items/a/decide")!.body).toEqual({ choice: "change_executor", text: "rev2" });
  });

  it("剧本环节回合的交回：「换执行者」按这一回合的运行方式选人，任务型可选不在本机的执行者；协调者流程照旧主会话", async () => {
    const opts = [{ id: "retry", label: "再试一回合" }, { id: "change_executor", label: "换执行者" }, { id: "end", label: "结束" }];
    const s = server([item("a", { ask: { code: "flow_step_failed", params: { reason: "executor_unavailable", runner: "task" }, free_text: true, options: opts } }),
      item("b", { ask: { code: "flow_idle", free_text: true, options: opts } })]);
    mount(s.impl);
    for (const id of ["a", "b"]) {
      const card = (await screen.findByText("问题 " + id)).closest("article")!;
      await userEvent.click(within(card).getByRole("button", { name: /换执行者/ }));
      await within(card).findByLabelText("换成哪个执行者");
    }
    const reads = s.calls.filter((c) => c.path.startsWith("/v1/executors?")).map((c) => new URLSearchParams(c.path.split("?")[1]));
    expect(reads.some((q) => q.get("runner") === "task" && q.get("cross_host") === "true")).toBe(true);
    expect(reads.some((q) => q.get("runner") === "main_session" && !q.has("cross_host"))).toBe(true);
  });

  it("谁在问、为什么问：默认展开，取列表带的 asker 显示原因，不逐张读 /why；列表与导航汇总共用一次读取（界面设计 §5.2）", async () => {
    const s = server([item("a"), item("b")]);
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    expect(await within(card).findByText(/合并前需要本人确认/)).toBeInTheDocument();
    expect(s.calls.some((c) => c.path.startsWith("/v1/why/"))).toBe(false);
    expect(s.calls.filter((c) => c.path === "/v1/items?phase=needs_input")).toHaveLength(1);
  });

  it("答完收成一行回执，带查看事项的链接", async () => {
    const s = server([item("a"), item("b")]);
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "同意" }));
    const receipt = await screen.findByText(/已回答：同意/);
    expect(within(receipt.closest("li")!).getByRole("link", { name: "查看事项" })).toHaveAttribute("href", "/items/a");
  });

  it("后到的回答（409）：显示服务端原因并刷新列表", async () => {
    const s = server([item("a")], () => json(409, { code: "conflict", why: "the decision was already resolved or is not waiting for an answer", next: "read the item's ask.resolution" }));
    mount(s.impl);
    const card = (await screen.findByText("问题 a")).closest("article")!;
    await userEvent.click(within(card).getByRole("button", { name: "同意" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("already resolved");
    expect(s.calls.filter((c) => c.path === "/v1/items?phase=needs_input").length).toBeGreaterThan(1);
  });

  it("空列表与加载失败各有状态", async () => {
    mount(server([]).impl);
    expect(await screen.findByText("没有等你决定的事")).toBeInTheDocument();
  });

  it("列表读取失败：显示错误并可重试", async () => {
    let fail = true;
    const s = server([item("a")]);
    const impl = ((url: string, init?: RequestInit) =>
      fail && url.startsWith("/v1/items") ? Promise.resolve(json(500, { code: "internal", why: "boom", next: "retry" })) : s.impl(url, init)) as typeof fetch;
    mount(impl);
    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    fail = false;
    await userEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("问题 a")).toBeInTheDocument();
  });
});

describe("键盘拍板", () => {
  it("1–9 选当前卡的第 N 个选项，J/K 切换卡；原因默认可见；焦点在输入框时不生效", async () => {
    const s = server([item("a", { ask: { free_text: true } }), item("b")]);
    mount(s.impl);
    const a = (await screen.findByText("问题 a")).closest("article")!;
    expect(a).toHaveClass("focus");
    await userEvent.type(within(a).getByLabelText("别的想法"), "2j");
    expect(s.calls.some((c) => c.method === "POST")).toBe(false);
    expect(a).toHaveClass("focus");
    (document.activeElement as HTMLElement).blur();

    expect(await within(a).findByText(/合并前需要本人确认/)).toBeInTheDocument();

    await userEvent.keyboard("j");
    const b = screen.getByText("问题 b").closest("article")!;
    expect(b).toHaveClass("focus");
    expect(a).not.toHaveClass("focus");
    await userEvent.keyboard("2");
    await waitFor(() => expect(screen.queryByText("问题 b")).not.toBeInTheDocument());
    expect(s.calls.find((c) => c.path === "/v1/items/b/decide")!.body).toEqual({ choice: "no" });

    await userEvent.keyboard("k1"); // 只剩一张卡：焦点回到它
    await screen.findByText("没有等你决定的事");
    expect(s.calls.find((c) => c.path === "/v1/items/a/decide")!.body).toEqual({ choice: "yes" });
  });

  it("标题给出待决数量，导航显示同样的数量", async () => {
    mount(server([item("a"), item("b")]).impl);
    expect(await screen.findByRole("heading", { level: 1, name: "2 件事等你决定" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "等你决定 2" })).toBeInTheDocument();
  });
});

describe("被拒绝的替你回答（档位没放开，设计 §14.3）", () => {
  it("标明谁被拒、按口径说原因、给你来处理与去放开档位；没有拒绝的卡片不带标注", async () => {
    mount(server([item("a"), item("b")], undefined, { a: rej() }).impl);
    const a = (await screen.findByRole("article", { name: "事项 a" }));
    const note = within(a).getByRole("note", { name: "被拒绝的替你回答" });
    expect(note).toHaveTextContent("DEL");
    expect(note).toHaveTextContent("它的权限卡上这一组没开");
    expect(note).toHaveTextContent("the Agent's tier does not open this");
    expect(within(note).getByRole("link", { name: "你来处理" })).toHaveAttribute("href", "/items/a");
    expect(within(note).getByRole("link", { name: "去看它的权限卡" })).toHaveAttribute("href", "/settings/agents#permission-overview");
    expect(within(screen.getByRole("article", { name: "事项 b" })).queryByRole("note")).toBeNull();
  });

  it("切换前的旧拒绝记录（缺原话）照旧能读，同样指向档位", async () => {
    mount(server([item("a")], undefined, { a: rej({ code: "basis_required", reason: undefined, why: "needs the owner's words" }) }).impl);
    const note = await screen.findByRole("note", { name: "被拒绝的替你回答" });
    expect(note).toHaveTextContent("这一项需要你本人决定");
    expect(within(note).getByRole("link", { name: "去看它的权限卡" })).toBeInTheDocument();
  });
});

// 2026-11-20 根因整改：内核问题按类别码说人话；只有一个选项的旧卡给明确的收尾「我知道了」。
describe("内核问题的类别码与旧格式", () => {
  it("带类别码的问题按词表显示，原文收在详情里", async () => {
    mount(server([item("k", { ask: { question: "任务型运行未完成：stdout 摘要的结果是 \"blocked\"", code: "task_incomplete", params: { detail: "stdout 摘要的结果是 \"blocked\"" } } })]).impl);
    const card = await screen.findByRole("article", { name: "事项 k" });
    expect(within(card).getByRole("heading", { name: "Agent 跑完了，但结果没有写回这件事（没落账）" })).toBeInTheDocument();
    expect(within(card).getByText("详情").closest("details")).toHaveTextContent("blocked");
  });
  it("只有一个选项、不能写别的想法的旧卡：显示「我知道了」，点它回答那个选项", async () => {
    const s = server([item("one", { ask: { question: "代理 x 执行 item.update 被拒绝", options: [{ id: "continue", label: "继续" }] } })]);
    mount(s.impl);
    const card = await screen.findByRole("article", { name: "事项 one" });
    expect(within(card).queryByRole("button", { name: /继续/ })).toBeNull();
    await userEvent.click(within(card).getByRole("button", { name: "我知道了" }));
    await waitFor(() => expect(s.calls.find((c) => c.method === "POST")?.body).toEqual({ choice: "continue" }));
  });
  it("豁免阻塞的问题：标题列出选项会豁免的键；同一版计划又被退回时列出挡住的键", async () => {
    const options = [{ id: "waive", label: "接受" }, { id: "fix", label: "先修" }];
    mount(server([
      item("a", { ask: { code: "flow_decision", params: { class: "owner.accept.result", waives: "接受: final_accept/F1" }, options } }),
      item("b", { ask: { code: "flow_idle", params: { reason: "unchanged", step: "final_accept", blockers: "final_accept/F2", waivable: "1" }, options } }),
      item("c", { ask: { code: "flow_idle", params: { reason: "unchanged", step: "review", blockers: "review/F3" }, options: [options[1]] } }),
    ]).impl);
    expect(await screen.findByRole("heading", { name: /接受: final_accept\/F1/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /又被同样退回了（final_accept\/F2）。接受这些问题继续/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /（review\/F3）/ })).not.toHaveTextContent("接受");
  });
  it("flow_plan_change：不标仅限本人（决定 159），展示操作摘要与 delta 链接，支持应用/不应用并附说明", async () => {
    const s = server([
      item("flw_chg", {
        ask: {
          code: "flow_plan_change",
          question: "这次计划修订改了流程的业务范围，要应用吗？",
          params: {
            rev: "3",
            base_rev: "2",
            by: "exe-planner",
            ops: "add_unit:u4(scope)",
            delta_blob: "apa://blob/0123456789abcdef",
          },
          options: [{ id: "apply", label: "应用" }, { id: "decline", label: "不应用" }],
          free_text: true,
        },
      }),
    ]);
    const u = userEvent.setup();
    mount(s.impl);
    const card = await screen.findByRole("article", { name: "事项 flw_chg" });
    expect(within(card).getByRole("heading", { name: /这次计划修订改了流程的业务范围（add_unit:u4\(scope\)）/ })).toBeInTheDocument();
    expect(within(card).queryByText("只有你能做")).toBeNull();
    expect(within(card).getByText("第 2 版 → 第 3 版")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "查看完整变更" })).toHaveAttribute("href", "/v1/blobs/0123456789abcdef");
    expect(within(card).getByRole("link", { name: "查看计划" })).toHaveAttribute("href", "/flows/flw_chg?tab=plan");
    await u.type(within(card).getByRole("textbox", { name: "别的想法" }), "先不做 u4");
    await u.click(within(card).getByRole("button", { name: /不应用/ }));
    await waitFor(() => expect(s.calls.find((c) => c.method === "POST")?.body).toEqual({ choice: "decline", text: "先不做 u4" }));
  });
});

describe("待验收", () => {
  function reviewServer() {
    let reviews = [{ id: "r1", title: "排行榜已上线", version: 3, phase: "review" }, { id: "r2", title: "切换带单员", version: 5, phase: "review" }];
    const calls: { method: string; path: string; body?: any; ifMatch?: string }[] = [];
    const impl = (async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? "GET";
      const body = init.body ? JSON.parse(init.body as string) : undefined;
      calls.push({ method, path: url, body, ifMatch: (init.headers as Record<string, string> | undefined)?.["If-Match"] });
      if (url === "/v1/projects") return json(200, { projects: [] });
      if (url === "/v1/items?phase=needs_input") return json(200, { items: [] });
      if (url === "/v1/items?phase=review") return json(200, { items: reviews });
      const tr = url.match(/^\/v1\/items\/(.+)\/transition$/);
      if (tr && method === "POST") {
        reviews = reviews.filter((r) => r.id !== tr[1]);
        return json(200, { id: tr[1], version: 9 });
      }
      if (/^\/v1\/items\/.+\/comments$/.test(url) && method === "POST") return json(201, { id: "c" });
      return json(404, { code: "not_found", why: "no such route", next: "x" });
    }) as unknown as typeof fetch;
    return { impl, calls };
  }

  it("与问题同属等你决定：通过转完成；退回要写意见，意见作理由并记进讨论", async () => {
    const s = reviewServer();
    mount(s.impl);
    const sec = within(await screen.findByRole("region", { name: "待验收" }));
    const first = sec.getByRole("link", { name: "排行榜已上线" }).closest("li") as HTMLElement;
    await userEvent.click(within(first).getByRole("button", { name: "验收通过" }));
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/items/r1/transition")).toMatchObject({ body: { to: "done", reason: "本人验收通过", evidence: "本人验收通过" }, ifMatch: "3" }));
    const second = sec.getByRole("link", { name: "切换带单员" }).closest("li") as HTMLElement;
    await userEvent.click(within(second).getByRole("button", { name: "退回" }));
    await userEvent.type(within(second).getByRole("textbox", { name: /哪里不行/ }), "带单员名单没更新");
    await userEvent.click(within(second).getByRole("button", { name: "退回去改" }));
    await waitFor(() => expect(s.calls.find((c) => c.path === "/v1/items/r2/comments")?.body).toEqual({ text: "带单员名单没更新" }));
    expect(s.calls.find((c) => c.path === "/v1/items/r2/transition")?.body).toEqual({ to: "open", reason: "带单员名单没更新" });
  });
});
