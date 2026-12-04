import { render, screen, waitFor, within } from "@testing-library/react";
import { openItemSections } from "../trace/testing";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { App } from "../../app/App";
import { withSession } from "../../app/test-session";
import { feature } from "./index";

// 事项的讨论：发言按时间成流，回复挂在被回复的那条下；作者写「你」或 Agent 的名字（不露凭据 id）；
// 派出去的子事项在流里写它现在的阶段；回复写入带 reply_to。测试边界替身按 api/items、api/why 的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const at = (m: number) => new Date(Date.UTC(2030, 0, 2, 1, m)).toISOString();

function server(withRun = false, steer = false) {
  const progress = [
    { id: "p1", text: "先查一下日志", actor: "owner", at: at(0) },
    { id: "p2", text: "日志里是缓存过期", actor: "cred_hermes", at: at(5), reply_to: "p1" },
    { id: "p3", text: "好，那就改配置", actor: "owner", at: at(9), reply_to: "p2" },
    { id: "p4", text: "另起一条：周五前上线", actor: "owner", at: at(12) },
    // 被 @ 的执行者交回的回复：作者是运行凭据，显示那次运行的执行者
    { id: "p5", text: "已改好配置：\n- 改了 `cache.ttl`\n- [PR](https://example.com/pr/1)", actor: "run:run_1", at: at(15), reply_to: "p1" },
  ];
  const posts: unknown[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const m = init.method ?? "GET";
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/items") return json(200, { items: [] });
    if (url === "/v1/settings/tokens") return json(200, { credentials: [{ id: "cred_hermes", harness: "hermes" }] });
    if (url === "/v1/settings/commands") return json(200, { declarations: [{ harness: "hermes", declaration: { name: { zh: "小黑", en: "Hei" } } }] });
    if (url === "/v1/items/itm_a" && m === "GET") return json(200, { item: { id: "itm_a", phase: "open", version: 3, kind: "task", title: "修登录超时" }, relations: [], progress, correlation_keys: [] });
    if (url === "/v1/items/itm_c") return json(200, { item: { id: "itm_c", phase: "waiting", version: 1, kind: "delegation", title: "子任务：改配置" }, relations: [], progress: [], correlation_keys: [] });
    if (url === "/v1/items/itm_a/trace") return json(200, { entries: [
      ...(!withRun ? [] : [{ at: at(5), who: { kind: "agent", name: "run:run_9" }, kind: "progress", args: { id: "p2", text: "日志里是缓存过期" }, run: { id: "run_9", executor: "exe_1", name: "构建机 · Codex", model: "opus", model_from: "once", thinking_from: "own", state: "running" }, steps: [] },
      { at: at(14), who: { kind: "owner" }, kind: "run", args: { state: "stopped" }, run: { id: "run_9", executor: "exe_1", name: "构建机 · Codex", state: "stopped" }, steps: [] }]),
      // 子事项的派出与开工交给子事项区，不进讨论；交回已写成同一时刻的发言（p5）的也不再另起一行
      { at: at(10), who: { kind: "agent", name: "cred_hermes" }, kind: "delegated", args: { assignee: "exe_1" }, item: { id: "itm_c", title: "子任务：改配置" }, steps: [] },
      { at: at(10), who: { kind: "agent", name: "cred_hermes" }, kind: "dispatched", args: { executor: "exe_1" }, item: { id: "itm_c", title: "子任务：改配置" }, steps: [] },
      { at: at(15), who: { kind: "agent", name: "run:run_1" }, kind: "reported", args: { assignee: "exe_1", phase: "done" }, item: { id: "itm_c", title: "子任务：改配置" }, steps: [] },
      // 同一次派活让本事项转「等待中」：完整经过里并进派出那一行
      { at: at(10), who: { kind: "agent", name: "cred_hermes" }, kind: "phase", args: { to: "waiting", waiting_kind: "executor", waiting_ref: "exe_1" }, steps: [{ seq: 41, type: "item.phase_changed", object: "itm_a", actor: { type: "agent", principal: "cred_hermes", via: "cli" }, at: at(10) }] },
      // 没有同一时刻发言的交回（如本事项那时已结束）留在流里，写子事项现在的阶段
      { at: at(11), who: { kind: "agent", name: "cred_hermes" }, kind: "reported", args: { assignee: "exe_1", phase: "open" }, item: { id: "itm_c", title: "子任务：改配置" }, steps: [] },
      { at: at(12), who: { kind: "owner" }, kind: "progress", args: { id: "p4", text: "另起一条：周五前上线", mentions: [{ target: "exe_1", kind: "executor", state: "running", item: "itm_c", ...(steer && { run: "run_7", steerable: true }) }, { target: "team-quick", kind: "executor", state: "replied" }, { target: "session:main", kind: "main", state: "delivered" }] }, steps: [] },
    ] });
    // 子事项自己的经过：它的交回行带回执全文
    if (url === "/v1/items/itm_c/trace") return json(200, { entries: [
      { at: at(10), who: { kind: "agent", name: "cred_hermes" }, kind: "delegated", args: { assignee: "exe_1" }, steps: [] },
      { at: at(15), who: { kind: "agent", name: "run:run_1" }, kind: "reported", args: { assignee: "exe_1", phase: "done", outcome: "done", text: "已改好配置\n\n- 验证：重启后不再超时" }, steps: [] },
    ] });
    if (url === "/v1/executors") return json(200, { executors: [{ id: "exe_1", kind: "external-cli", label: "构建机 · Codex" }, { id: "team-quick", kind: "external-cli", label: "team-quick" }] });
    if (url === "/v1/runs/run_1") return json(200, { id: "run_1", executor: "exe_1", agent_name: "旧名字" });
    if (url === "/v1/items/itm_a/mentionable") return json(200, { candidates: [
      { id: "session:main", kind: "main", ok: true },
      { id: "exe_1", kind: "executor", label: "构建机 · Codex", host: "build-1", ok: false, reason: "busy" },
      { id: "exe_2", kind: "executor", label: "笔记本 · Claude", host: "laptop", remote: true, ok: true },
      { id: "exe_3", kind: "executor", host: "nas", ok: true },
    ] });
    if (url === "/v1/runs/run_7/steer" && m === "POST") {
      const b = JSON.parse(String(init.body));
      posts.push({ steer: b });
      progress.push({ id: "p" + (progress.length + 1), text: b.text, actor: "owner", at: at(20), reply_to: b.reply_to });
      return json(200, { run: "run_7", item: "itm_a", target: "itm_c", comment: progress[progress.length - 1].id, delivered: false, fault: "steer_failed" });
    }
    if (url === "/v1/items/itm_a/comments" && m === "POST") {
      const b = JSON.parse(String(init.body));
      posts.push(b);
      if (b.mentions?.includes("exe_3")) return json(409, { code: "conflict", why: "exe_3 busy", next: "wait for it" });
      progress.push({ id: "p" + (progress.length + 1), text: b.text, actor: "owner", at: at(20), ...(b.reply_to && { reply_to: b.reply_to }) });
      return json(201, { comment: progress[progress.length - 1] });
    }
    return json(404, { code: "not_found", why: "no such route in this fake", next: "-" });
  }) as unknown as typeof fetch;
  return { impl, posts };
}

function mount(f: typeof fetch, at = "/items/itm_a") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  openItemSections();
  return render(<MemoryRouter initialEntries={[at]}><App features={[feature]} fetchImpl={withSession(f)} /></MemoryRouter>);
}

describe("事项的讨论", () => {
  it("回复挂在被回复的那条下（楼中楼），作者写你或 Agent 的名字；子事项的派出、开工与已成发言的交回不进流，没有发言的交回写子事项现在的阶段", async () => {
    mount(server().impl);
    const stream = await screen.findByRole("list", { name: "讨论" });
    const top = [...stream.children] as HTMLElement[];
    // 顶层：第一条发言、没有对应发言的那次交回、另起的一条；回复不在顶层。
    expect(top.map((li) => li.className)).toEqual(["comment", "stream-event", "comment"]);
    expect(top[1]).toHaveAttribute("data-kind", "reported");
    expect(stream.querySelectorAll('[data-kind="delegated"], [data-kind="dispatched"]')).toHaveLength(0);
    expect(stream.querySelectorAll('[data-kind="reported"]')).toHaveLength(1);
    const first = top[0];
    expect(within(first).getByRole("list", { name: "对 你 的回复" })).toHaveTextContent("日志里是缓存过期");
    const agentReply = first.querySelector('[data-comment="p2"]') as HTMLElement;
    await waitFor(() => expect(within(agentReply).getByText("小黑")).toBeInTheDocument());
    expect(agentReply).not.toHaveTextContent("cred_hermes");
    expect(within(agentReply).getByRole("list", { name: "对 小黑 的回复" })).toHaveTextContent("好，那就改配置");
    expect(await within(top[1]).findByText("等待中")).toBeInTheDocument();
    const runReply = first.querySelector('[data-comment="p5"]') as HTMLElement;
    await waitFor(() => expect(within(runReply).getByText("构建机 · Codex")).toBeInTheDocument());
    expect(runReply).not.toHaveTextContent("run_1");
    // 发言按 Markdown 渲染：列表、行内代码、外链
    expect(within(runReply).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["改了 cache.ttl", "PR"]);
    expect(within(runReply).getByRole("link", { name: "PR" })).toHaveAttribute("target", "_blank");
  });

  it("@：输入 @ 弹出主会话与执行者（含别的机器上的），在跑的置灰写原因；键盘选中成小标签，发送带 mentions；发言下写 @ 了谁、各自怎样", async () => {
    const s = server();
    mount(s.impl);
    const user = userEvent.setup();
    const stream = await screen.findByRole("list", { name: "讨论" });
    // 已有的 @ 状态：执行者在跑（链到它的子事项）、主会话已送达；不露 id
    const states = within(stream.querySelector('[data-comment="p4"]') as HTMLElement).getByRole("list", { name: "@ 了谁" });
    await waitFor(() => expect(states).toHaveTextContent("@构建机 · Codex · 在跑"));
    expect(states).toHaveTextContent("@主 Agent · 已送达");
    expect(states).toHaveTextContent("@team-quick · 已回复"); // 名字与 id 相同也是名字，不写「未命名执行者」
    expect(within(states).getByRole("link")).toHaveAttribute("href", "/items/itm_c");
    expect(states).not.toHaveTextContent("exe_1");

    const box = screen.getAllByRole("combobox", { name: "发言" }).at(-1)!;
    await user.type(box, "请看一下 @");
    const pop = await screen.findByRole("listbox", { name: "@ 谁" });
    await waitFor(() => expect(within(pop).getAllByRole("option").map((o) => o.textContent)).toEqual([
      "主主 Agent", "构构建机 · Codex这件事上还在跑", "笔笔记本 · Claude在 laptop", "未未命名执行者nas",
    ]));
    expect(within(pop).getAllByRole("option")[1]).toHaveAttribute("aria-disabled", "true");
    const scrolled = vi.fn();
    Element.prototype.scrollIntoView = scrolled;
    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(scrolled.mock.contexts.at(-1)).toBe(within(pop).getAllByRole("option")[2]); // 弹层内滚动：移到的那项滚进可见区
    await user.keyboard("{Enter}"); // 第 2 项置灰、选不上；落到第 3 项
    expect(screen.queryByRole("listbox", { name: "@ 谁" })).toBeNull();
    expect(screen.getByRole("list", { name: "这条要 @ 的" })).toHaveTextContent("@笔记本 · Claude");
    expect(box).toHaveValue("请看一下 ");
    await user.type(box, "@笔");
    expect(within(await screen.findByRole("listbox", { name: "@ 谁" })).queryAllByRole("option")).toHaveLength(0); // 已选的不再列
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "发送并叫 1 个来做" }));
    await waitFor(() => expect(s.posts.at(-1)).toEqual({ text: "请看一下 @笔", mentions: ["exe_2"] }));
  });

  it("@ 的对象叫不动（服务端 409）：整条不生效，原因写在输入框下，文字与小标签都留着", async () => {
    const s = server();
    mount(s.impl);
    const user = userEvent.setup();
    await screen.findByRole("list", { name: "讨论" });
    const box = screen.getAllByRole("combobox", { name: "发言" }).at(-1)!;
    await user.type(box, "@nas");
    await user.keyboard("{Enter}");
    await user.type(box, "跑一下");
    await user.click(screen.getByRole("button", { name: "发送并叫 1 个来做" }));
    expect((await screen.findAllByText(/exe_3 busy/)).length).toBeGreaterThan(0);
    expect(box).toHaveValue("跑一下");
    expect(screen.getByRole("list", { name: "这条要 @ 的" })).toHaveTextContent("@未命名执行者");
  });

  it("点回复写一条带 reply_to，写完出现在被回复的那条下面；顶部输入框写的不带", async () => {
    const s = server();
    mount(s.impl);
    const user = userEvent.setup();
    const stream = await screen.findByRole("list", { name: "讨论" });
    const last = stream.querySelector('[data-comment="p4"]') as HTMLElement;
    await user.click(within(last).getByRole("button", { name: "回复" }));
    await user.type(within(last).getByRole("combobox", { name: "回复 你" }), "收到");
    await user.click(within(last).getByRole("button", { name: "发送" }));
    await waitFor(() => expect(s.posts).toEqual([{ text: "收到", reply_to: "p4" }]));
    await waitFor(() => expect(within(stream.querySelector('[data-comment="p4"]') as HTMLElement).getByRole("list", { name: "对 你 的回复" })).toHaveTextContent("收到"));

    await user.type(screen.getAllByRole("combobox", { name: "发言" }).at(-1)!, "新的一条{Meta>}{Enter}{/Meta}");
    await waitFor(() => expect(s.posts).toEqual([{ text: "收到", reply_to: "p4" }, { text: "新的一条" }]));
  });

  it("子事项页：自己的交回行带回执全文（父事项已结束时这里是唯一的阅读处）", async () => {
    mount(server().impl, "/items/itm_c");
    const stream = await screen.findByRole("list", { name: "讨论" });
    const own = await waitFor(() => stream.querySelector('[data-kind="reported"]') as HTMLElement);
    expect(own).toHaveTextContent("已改好配置");
    expect(within(own).getByRole("listitem")).toHaveTextContent("验证：重启后不再超时");
    // 本事项自己的派活行照旧留在讨论里
    expect(stream.querySelector('[data-kind="delegated"]')).not.toBeNull();
  });

  it("完整经过：讨论里已有的发言缩成一行并链到那条，同一时刻的「等待中」并进派出行，子事项的派出与交回仍在", async () => {
    mount(server().impl);
    const trace = await screen.findByRole("list", { name: "处理经过" });
    const said = await waitFor(() => trace.querySelector('li[data-kind="progress"]') as HTMLElement);
    expect(said.querySelector(".line-1")).toHaveTextContent("另起一条：周五前上线");
    const go = within(said).getByRole("link", { name: "看讨论里这条" });
    expect(go).toHaveAttribute("href", "/items/itm_a#c-p4");
    expect(document.getElementById("c-p4")).toHaveAttribute("data-comment", "p4");
    expect(trace.querySelector('li[data-kind="phase"]')).toBeNull();
    expect(trace.querySelector('li[data-kind="delegated"]')).toHaveTextContent("本事项改成「等待中」");
    expect(trace.querySelectorAll('li[data-kind="dispatched"], li[data-kind="reported"]')).toHaveLength(3);
    await userEvent.click(go);
  });

  it("运行写的发言：作者名点进执行者详情，旁边小字写这次回复的模型与思考档；停下运行的那一行进流，写明谁停的", async () => {
    mount(server(true).impl);
    const stream = within(await screen.findByRole("list", { name: "讨论" }));
    await stream.findByText("日志里是缓存过期");
    const reply = stream.getByText("日志里是缓存过期").closest("li")!;
    expect(within(reply).getAllByRole("link", { name: "构建机 · Codex" })[0]).toHaveAttribute("href", "/executors/exe_1");
    expect(within(reply).getByText("Opus（本次指定） · 思考：执行者自带")).toBeInTheDocument();
    expect(stream.getByText(/停下了这次运行/)).toBeInTheDocument();
  });
  it("回复在跑的 @：默认勾着「同时递给正在跑的 …」，发送走 POST /runs/{run}/steer 并带 reply_to；没递到在那条下写一次；取消勾选照常发言", async () => {
    const { impl, posts } = server(false, true);
    mount(impl);
    const stream = await screen.findByRole("list", { name: "讨论" });
    const p4 = await waitFor(() => stream.querySelector('[data-comment="p4"]') as HTMLElement);
    await userEvent.click(within(p4).getByRole("button", { name: "回复" }));
    const hand = await within(p4).findByRole("checkbox", { name: /同时递给正在跑的 构建机 · Codex/ });
    expect(hand).toBeChecked();
    await userEvent.type(within(p4).getByRole("combobox"), "也看看重试");
    await userEvent.click(within(p4).getByRole("button", { name: "发送" }));
    await waitFor(() => expect(posts).toContainEqual({ steer: { text: "也看看重试", reply_to: "p4" } }));
    expect(await screen.findByText("没递到：已记在讨论里，运行照常进行。")).toBeInTheDocument();

    await userEvent.click(within(p4).getAllByRole("button", { name: "回复" })[0]); // 刚递的那条已挂在 p4 下面
    await userEvent.click(await within(p4).findByRole("checkbox", { name: /同时递给/ }));
    await userEvent.type(within(p4).getByRole("combobox"), "只是记一下");
    await userEvent.click(within(p4).getByRole("button", { name: "发送" }));
    await waitFor(() => expect(posts).toContainEqual({ text: "只是记一下", reply_to: "p4" }));
  });
});
