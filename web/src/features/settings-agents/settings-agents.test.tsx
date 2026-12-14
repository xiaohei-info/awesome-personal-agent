import { withSession } from "../../app/test-session";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { policyServer } from "../../app/test-policy-server";
import { feature } from "./index";

const PAGE = "/settings/agents/hermes";

// 测试边界替身：策略三条路由用 policyServer；声明、钥匙、档位按 api/settings/{exec,credentials,policy} 的契约应答。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const L = (zh: string, en: string) => ({ zh, en });
function hermes(rev: number, state: string, access = ["read", "edit", "full"]) {
  const all = { read: [L("APA", "APA"), L("网页", "Web")], edit: [L("APA", "APA"), L("网页", "Web"), L("文件", "Files"), L("终端", "Terminal"), L("委派", "Delegation")] } as Record<string, unknown>;
  all.full = all.edit;
  return {
    harness: "hermes", rev, state,
    declaration: {
      harness: "hermes", name: L("Hermes", "Hermes"),
      headless: {
        command: ["hermes", "chat", "--oneshot"],
        access: Object.fromEntries(access.map((a) => [a, ["-t", "x"]])),
        tools: Object.fromEntries(access.map((a) => [a, all[a]])),
        tool_notes: access.includes("full") ? { full: L("不再逐项问你", "Stops asking you each time") } : {},
      },
    },
  };
}

/** 隔离另写的声明（由旧的日常卡迁来）：同一程序 hermes，单独一张权限卡。 */
function daily() {
  const r = hermes(4, "active");
  return { ...r, harness: "agent_1", declaration: { ...r.declaration, harness: "agent_1", base: "hermes", name: L("日常", "Daily") } };
}

interface Opts { pending?: any[]; live?: any[]; disabled?: any[]; tokens?: any[]; rules?: { key: string; mode: string }[] }
function server(o: Opts = {}) {
  const s = policyServer({ rules: o.rules, executors: [{ id: "hermes", kind: "external-cli", harness: "hermes", agent: "Hermes" }] });
  const st = { pending: o.pending ?? [], live: o.live ?? [], disabled: o.disabled ?? [], tokens: o.tokens ?? [], perm: {} as Record<string, any> };
  const calls: { method: string; url: string; body?: any }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    if (method !== "GET") calls.push({ method, url, body });
    if (url === "/v1/settings/declarations") return json(200, { declarations: st.pending });
    if (url === "/v1/settings/commands" && method === "GET") return json(200, { declarations: st.live });
    if (url === "/v1/settings/declarations?state=disabled") return json(200, { declarations: st.disabled });
    if (url === "/v1/settings/declarations/hermes/disable") {
      st.disabled = st.live.map((r) => ({ ...r, state: "disabled" }));
      st.live = [];
      return json(200, { harness: "hermes", rev: st.disabled[0].rev });
    }
    if (url === "/v1/settings/declarations/hermes/enable") {
      st.pending = st.disabled.map((r) => ({ ...r, state: "pending" }));
      st.disabled = [];
      return json(200, { harness: "hermes", rev: st.pending[0].rev });
    }
    let m = /^\/v1\/settings\/declarations\/([^/]+)\/(\d+)\/confirm$/.exec(url);
    if (m) {
      const r = st.pending.find((x) => x.harness === m![1] && x.rev === Number(m![2]));
      st.pending = st.pending.filter((x) => x !== r);
      st.live = [{ ...r, state: "active" }];
      return json(200, { harness: m[1], rev: r.rev });
    }
    if (url === "/v1/settings/tokens" && method === "GET") return json(200, { credentials: st.tokens });
    if (url === "/v1/settings/tokens" && method === "POST") return json(201, { credential: { id: "new" }, secret: "apa_dlg_SECRET" });
    m = /^\/v1\/settings\/tokens\/(.+)$/.exec(url);
    if (m && method === "PATCH") {
      st.tokens = st.tokens.map((c) => (c.id === m![1] ? { ...c, harness: body.harness } : c));
      return json(200, { credential: st.tokens.find((c) => c.id === m![1]) });
    }
    m = /^\/v1\/agents\/([^/]+)\/limits$/.exec(url);
    if (m) {
      const id = decodeURIComponent(m[1]);
      const card = st.perm[id] ?? { groups: { view: {}, organize: {}, source_events: {} }, tool: "read" };
      return json(200, { card, keys: [], executor_projects: 3, run_timeout_sec: 14400, long_runs: 4, short_runs: 2, chain_depth: 8,
        trusted_only: !card.runs_all_messages, fixed_rules: ["runs_not_captured", "done_needs_evidence", "same_account_host"],
        denied_week: 1, denied: [{ at: "2030-01-01T00:00:00Z", object: "itm_1", group: "purge", code: "tier_closed", reason: "tier_closed", exit: 23, web_url: "/purge" }] });
    }
    m = /^\/v1\/settings\/agents\/([^/]+)\/card$/.exec(url);
    if (m && method === "PUT") {
      const { version, ...card } = body;
      st.perm[decodeURIComponent(m[1])] = card;
      return json(200, { version: 2, card });
    }
    if (url.startsWith("/v1/audit/events")) return json(200, { events: [{ seq: 1, type: "item.phase_changed", object: "it_1", at: "2030-01-01T00:00:00Z" }] });
    return s.impl(url, init);
  }) as unknown as typeof fetch;
  return { ...s, impl, st, calls };
}

function mount(f: typeof fetch, at = "/settings/agents") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[at]}>
      <App features={[feature]} fetchImpl={withSession(f)} />
    </MemoryRouter>,
  );
}
// 一个 Agent 一页（界面设计 §4）：等页头出现后在主区里找。
const card = async (name = "Hermes") => (await screen.findByRole("heading", { level: 1, name }), within(screen.getByRole("main")));
const writes = (s: { calls: { method: string; url: string; body?: any }[] }, part: string) => s.calls.filter((c) => c.url.includes(part));

beforeEach(() => sessionStorage.clear());

describe("设置 › Agent", () => {
  it("T13：声明待确认时显示待确认并能允许；允许前不能选档位；钥匙最近由它使用时一键归给它", async () => {
    const s = server({ pending: [hermes(2, "pending")], tokens: [{ id: "k1", kind: "delegate", label: "hermes-default-gateway", seen_harness: "hermes" }] });
    mount(s.impl, PAGE);
    const c = await card();
    const connect = within(c.getByRole("region", { name: "接入" }));
    expect(connect.getByText("还差 2 步就能用")).toBeInTheDocument();
    expect(connect.getByText("允许 APA 在后台启动它")).toBeInTheDocument();
    expect(connect.getByText("给它一把钥匙")).toBeInTheDocument();
    await userEvent.click(connect.getByRole("button", { name: "查看并允许" }));
    expect(c.getByText("hermes chat --oneshot")).toBeInTheDocument();
    expect(await c.findByRole("radio", { name: /可改文件/ })).toBeDisabled();

    await userEvent.click(c.getByRole("button", { name: "归给它" }));
    await waitFor(() => expect(writes(s, "/settings/tokens/")).toEqual([{ method: "PATCH", url: "/v1/settings/tokens/k1", body: { harness: "hermes" } }]));
    expect(await c.findByText(/已有钥匙，它能找 APA/)).toBeInTheDocument();

    await userEvent.click(c.getByRole("button", { name: "允许" }));
    expect(await c.findByText(/APA 可以在后台启动它/)).toBeInTheDocument();
    expect(writes(s, "/confirm")[0].url).toBe("/v1/settings/declarations/hermes/2/confirm");
    expect(c.getByText("已接好，可以用了")).toBeInTheDocument();
  });

  it("停用声明：已生效时可停用，停用后写明已停用；重新启用回到待确认，要再看命令并允许", async () => {
    const s = server({ live: [hermes(3, "active")], tokens: [{ id: "k1", kind: "delegate", harness: "hermes" }] });
    mount(s.impl, PAGE);
    const c = await card();
    const connect = within(c.getByRole("region", { name: "接入" }));
    await userEvent.click(await connect.findByRole("button", { name: "停用" }));
    expect(await connect.findByText("已停用：APA 不会在后台启动它")).toBeInTheDocument();
    expect(writes(s, "/disable")).toEqual([{ method: "POST", url: "/v1/settings/declarations/hermes/disable", body: {} }]);
    await userEvent.click(connect.getByRole("button", { name: "重新启用" }));
    await userEvent.click(await connect.findByRole("button", { name: "查看并允许" }));
    expect(c.getByText("hermes chat --oneshot")).toBeInTheDocument();
    await userEvent.click(c.getByRole("button", { name: "允许" }));
    expect(await c.findByText(/APA 可以在后台启动它/)).toBeInTheDocument();
    expect(writes(s, "/confirm")[0].url).toBe("/v1/settings/declarations/hermes/3/confirm");
  });

  it("权限卡：工具档位列出声明里这一档的工具，没声明的置灰；十组按卡显示，高风险五组折叠；即改即存，只调权限卡路由", async () => {
    const s = server({ live: [hermes(1, "active", ["read", "edit"])] });
    mount(s.impl, PAGE);
    const c = await card();
    const perm = within(await c.findByRole("region", { name: "权限" }));
    expect(perm.getByText(/APA · 网页/)).toBeInTheDocument();
    await userEvent.click(perm.getByRole("radio", { name: /可改文件/ }));
    expect(perm.getByText(/APA · 网页 · 文件 · 终端 · 委派/)).toBeInTheDocument();
    expect(perm.getByRole("radio", { name: /完全放开/ })).toBeDisabled();
    expect(within(perm.getByRole("group", { name: "替我拍板" })).getByRole("radio", { name: "不允许" })).toBeChecked();
    expect(within(perm.getByRole("group", { name: "整理事项" })).getByRole("radio", { name: "允许" })).toBeChecked();
    await userEvent.click(within(perm.getByRole("group", { name: "替我拍板" })).getByRole("radio", { name: "允许" }));
    const purge = within(perm.getByRole("group", { name: "物理删除" }));
    expect(purge.getByRole("combobox")).not.toHaveTextContent("一直");
    await userEvent.click(purge.getByRole("radio", { name: "允许" }));
    await waitFor(() => expect(writes(s, "/card").at(-1)?.body.groups.purge?.until).toBeTruthy());
    expect(writes(s, "/settings/policy")).toHaveLength(0); // 只调权限卡路由
    const put = writes(s, "/card").at(-1)!;
    expect(put.url).toBe("/v1/settings/agents/hermes/card");
    expect(put.body).toMatchObject({ tool: "edit", groups: { view: {}, organize: {}, source_events: {}, decide: {} }, version: 1 });
    expect(put.body.groups.purge.until).toBeTruthy();
  });

  it("以 Agent 本人身份做事：声明不支持唤醒时「在对话里」不可选并说明；默认单独在后台做", async () => {
    mount(server({ live: [hermes(1, "active")] }).impl, PAGE);
    const c = within((await card()).getByRole("region", { name: "在哪里做" }));
    expect(c.getByRole("radio", { name: "单独在后台做（不打扰对话）" })).toBeChecked();
    expect(c.getByRole("radio", { name: "在和你的对话里接着做" })).toBeDisabled();
    expect(c.getByText("Hermes 不支持在对话里接着做")).toBeInTheDocument();
    expect(c.queryByText("怎么打开")).toBeNull();
  });

  it("以 Agent 本人身份做事：唤醒还缺什么用产品语言说，怎么打开收在折叠里", async () => {
    const live = hermes(1, "active");
    (live.declaration as any).main_session = { wake_missing: [
      { ...L("Hermes 还没允许插件在对话里开始一轮", "not allowed"), how: L("在 config.yaml 里加 allow_gateway_injection: true", "add it") },
      { ...L("还没指定要唤醒哪个对话", "no chat"), how: L("在 apa-wake 的插件设置里填 session_key", "set it") },
    ] };
    mount(server({ live: [live] }).impl, PAGE);
    const c = within((await card()).getByRole("region", { name: "在哪里做" }));
    expect(c.getByRole("radio", { name: "在和你的对话里接着做" })).toBeDisabled();
    const line = c.getByText("Hermes 还没打开唤醒：Hermes 还没允许插件在对话里开始一轮");
    expect(line.textContent).not.toMatch(/APA_|allow_gateway/);
    const how = c.getByText("怎么打开").closest("details")!;
    expect(how).not.toHaveAttribute("open");
    expect(how).toHaveTextContent("allow_gateway_injection: true");
    expect(how).toHaveTextContent("session_key");
  });

  it("待确认的声明改了能不能在对话里接着做时，卡片上说明这次变化", async () => {
    const live = hermes(1, "active");
    (live.declaration as any).main_session = { wake: true };
    const pending = hermes(2, "pending");
    (pending.declaration as any).main_session = { wake_missing: [{ ...L("还没指定要唤醒哪个对话", "no chat"), how: L("设", "set") }] };
    mount(server({ live: [live], pending: [pending] }).impl, PAGE);
    const c = await card();
    await userEvent.click(c.getByRole("button", { name: "查看并允许" }));
    expect(c.getByText("这次变化：不能在对话里接着做了（还没指定要唤醒哪个对话）")).toBeInTheDocument();
  });

  it("待确认的声明写明声明名与版本、谁提交的、改了什么；命令是临时目录里的测试替身时，不点开也醒目警示", async () => {
    const live = hermes(1, "active");
    const pending = { ...hermes(2, "pending"), declared_by: { type: "agent", principal: "run:run_1", run: "run_1", harness: "paseo" }, warnings: ["command_temp", "command_test"] };
    pending.declaration.headless.command = ["/tmp/apa-e2e-bin-1/stub-harness", "{prompt}"];
    mount(server({ live: [live], pending: [pending] }).impl, PAGE);
    const c = await card();
    const connect = within(c.getByRole("region", { name: "接入" }));
    expect(connect.getByRole("alert")).toHaveTextContent("这看起来是测试用的替身程序");
    await userEvent.click(connect.getByRole("button", { name: "查看并允许" }));
    const review = within(c.getByTestId("decl-review-hermes"));
    expect(review.getByText("声明 hermes（Hermes）第 2 版")).toBeInTheDocument();
    expect(review.getByText("由运行 run_1（paseo）提交")).toBeInTheDocument();
    expect(review.getByRole("alert")).toHaveTextContent("程序在临时目录里");
    expect(review.getByText("/tmp/apa-e2e-bin-1/stub-harness {prompt}")).toBeInTheDocument();
    expect(review.getByText("headless.command").closest("li")).toHaveTextContent('["hermes","chat","--oneshot"] → ["/tmp/apa-e2e-bin-1/stub-harness","{prompt}"]');
  });

  it("以 Agent 本人身份做事：声明支持唤醒时可选「在对话里」，保存只写这个 Agent 的选择，按规则的覆盖原样带回，不重新确认声明", async () => {
    const live = hermes(1, "active");
    (live.declaration as any).main_session = { wake: true };
    const s = server({ live: [live] });
    s.doc.main_session_launch = { by_harness: { other: "headless" }, by_rule: { "p/event_rules/r": "headless" } };
    mount(s.impl, PAGE);
    const c = within((await card()).getByRole("region", { name: "在哪里做" }));
    expect(c.queryByText(/不支持在对话里接着做|还没打开唤醒/)).toBeNull();
    // 单选、不扩大权限：选了就存（界面设计 §6.1），就地写「已保存」。
    await userEvent.click(c.getByRole("radio", { name: "在和你的对话里接着做" }));
    expect(await c.findByRole("status")).toHaveTextContent("已保存");
    await waitFor(() => expect(s.puts.at(-1)).toMatchObject({ path: "/v1/settings/policy",
      body: { main_session_launch: { by_harness: { other: "headless", hermes: "wake" }, by_rule: { "p/event_rules/r": "headless" } } } }));
    expect(writes(s, "/declarations")).toHaveLength(0);
  });

  it("以 Agent 本人身份做事：旧声明 launch: wake 没选过时显示为「在对话里」", async () => {
    const live = hermes(1, "active");
    (live.declaration as any).main_session = { launch: "wake" };
    mount(server({ live: [live] }).impl, PAGE);
    const c = within((await card()).getByRole("region", { name: "在哪里做" }));
    expect(c.getByRole("radio", { name: "在和你的对话里接着做" })).toBeChecked();
  });

  it("隔离另写的声明：一行说明与哪个程序同一程序；钥匙用 agent_id 绑到它；权限卡、在哪里做按它自己的标识存", async () => {
    const s = server({ live: [hermes(1, "active"), daily()], tokens: [{ id: "k9", kind: "delegate", harness: "hermes", agent_id: "agent_1", label: "daily-key" }] });
    const v = mount(s.impl);
    const row = await screen.findByRole("listitem", { name: "日常" });
    expect(row).toHaveTextContent("与 Hermes 同一程序，单独一张权限卡");
    expect(within(row).getByText("可用")).toBeInTheDocument(); // 绑到它的钥匙算它的
    expect(within(await screen.findByRole("listitem", { name: "Hermes" })).getByText(/还差一步/)).toBeInTheDocument(); // 不算到程序头上
    v.unmount();
    mount(s.impl, "/settings/agents/agent_1");
    const c = await card("日常");
    expect(c.getByText(/与 Hermes 同一程序/)).toBeInTheDocument();
    expect(c.getByRole("link", { name: "它的执行者与默认参数在执行者页" })).toHaveAttribute("href", "/executors");
    const keys = within(c.getByRole("group", { name: "钥匙" }));
    await userEvent.click(keys.getByRole("radio", { name: /APA 内部/ }));
    await userEvent.click(keys.getByRole("button", { name: "生成钥匙" }));
    await waitFor(() => expect(writes(s, "/settings/tokens")[0].body).toEqual({ kind: "delegate", harness: "hermes", agent_id: "agent_1", audience: "internal" }));
  });

  it("旧地址 /settings/agents/legacy:<程序> 落到这个 Agent 的页面", async () => {
    mount(server({ live: [hermes(1, "active")] }).impl, "/settings/agents/legacy:hermes");
    expect((await card()).getByRole("region", { name: "接入" })).toBeInTheDocument();
  });

  it("限制清单列出权限卡之外影响它的设置、改不了的规则与最近被拦下的次数；「它做过什么」直达按这个 Agent 筛好的记录", async () => {
    mount(server({ live: [hermes(1, "active"), daily()] }).impl, "/settings/agents/agent_1");
    const c = await card("日常");
    const others = within(await c.findByRole("region", { name: "还有这些设置会影响它" }));
    expect(others.getByText("各项目允许的执行者：3 个项目设了名单")).toBeInTheDocument();
    expect(others.getByText("8 层，超过后停下并告诉它")).toBeInTheDocument();
    expect(others.getByText("只看信任发件人的")).toBeInTheDocument();
    expect(others.getByText("报「完成」要有依据：交给别人做的事写明结果即可，其他事项要带 PR、提交或链接")).toBeInTheDocument();
    expect(others.getByText(/最近 7 天被拦下 1 次/)).toBeInTheDocument();
    const rec = within(c.getByRole("region", { name: "它做过什么" }));
    expect(rec.getByRole("link", { name: /Agent 改动/ })).toHaveAttribute("href", "/audit?agent=agent_1&view=agents");
    expect(rec.getByRole("link", { name: /规矩改动/ })).toHaveAttribute("href", "/audit?agent=agent_1&view=rules");
  });

  it("T15：旧地址 /settings/grants 落到 Agent 列表", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl, "/settings/grants");
    expect(await screen.findByRole("listitem", { name: "Hermes" })).toBeInTheDocument();
  });

  it("T15：旧的后台权限、宿主接入地址也改写到这一页", async () => {
    for (const at of ["/settings/access", "/settings-exec"]) {
      const s = server({ live: [hermes(1, "active")] });
      const v = mount(s.impl, at);
      expect(await screen.findByRole("listitem", { name: "Hermes" })).toBeInTheDocument();
      v.unmount();
    }
  });
  it("ACT-BOOT-04：卡片里生成的钥匙带上这个 Agent；给执行者的钥匙在「很少用到」里签，可绑定执行者；明文只显示一次", async () => {
    const s = server({ live: [hermes(1, "active")] });
    const v = mount(s.impl, PAGE);
    const c = await card();
    // 接入清单里就地生成：明文就在这一行，不放到页面顶部（界面设计 §6.2）。给谁用不预选，选之前不能生成（§14.2）。
    const connect = within(c.getByRole("region", { name: "接入" }));
    expect(connect.getByRole("button", { name: "生成钥匙" })).toBeDisabled();
    expect(connect.getByRole("radio", { name: /APA 内部/ })).not.toBeChecked();
    await userEvent.click(connect.getByRole("radio", { name: /APA 内部/ }));
    await userEvent.click(connect.getByRole("button", { name: "生成钥匙" }));
    expect(await within(c.getByRole("region", { name: "接入" })).findByText("apa_dlg_SECRET")).toBeInTheDocument();
    expect(writes(s, "/settings/tokens")[0]).toEqual({ method: "POST", url: "/v1/settings/tokens", body: { kind: "delegate", harness: "hermes", audience: "internal" } });
    v.unmount();
    mount(s.impl);
    await screen.findByRole("listitem", { name: "Hermes" });
    const other = within(screen.getByRole("form", { name: "给脚本和执行者的钥匙" }));
    expect(other.getByRole("radio", { name: /只读的程序（脚本、看板）/ })).toBeChecked();
    expect(other.getByText("能看事项和材料、提一条等你确认的新事项；不能改事项")).toBeInTheDocument();
    expect(other.queryByLabelText("交回给哪个执行者")).toBeNull();
    await userEvent.click(other.getByRole("radio", { name: /执行者交回结果/ }));
    expect(other.getByText("能更新派给它的事、提问、交材料；不能替你决定")).toBeInTheDocument();
    expect(other.getByText("交回给哪个执行者")).toBeInTheDocument();
    await userEvent.type(other.getByLabelText("备注"), "ci");
    await userEvent.click(other.getByRole("radio", { name: /外部程序/ }));
    await userEvent.click(other.getByRole("button", { name: "生成钥匙" }));
    await waitFor(() => expect(writes(s, "/settings/tokens")).toHaveLength(2));
    expect(writes(s, "/settings/tokens")[1].body).toEqual({ kind: "worker", label: "ci", audience: "external", source_scopes: {} });
    await userEvent.click(screen.getByRole("button", { name: "我已保存" }));
    expect(document.body.textContent).not.toContain("apa_dlg_SECRET");
  });
});

describe("设置 › Agent：接入其他 Agent", () => {
  // 列表上的「接入新的程序」（一个 Agent 就是一份声明，界面设计 §4）。
  const open = async () => {
    await userEvent.click(await screen.findByRole("button", { name: "＋ 接入新的程序" }));
    return within(screen.getByRole("region", { name: "接入新的程序" }));
  };

  it("逐项填写，命令下方实时拼出每一档的运行命令；提交的声明与手写 JSON 相同", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl);
    const f = await open();
    await userEvent.type(f.getByLabelText("名字"), "克劳德");
    await userEvent.type(f.getByLabelText("英文名"), "Claude Code");
    await userEvent.type(f.getByLabelText("本机运行命令"), "claude -p ");
    await userEvent.click(f.getByRole("button", { name: "{prompt} 任务说明" }));
    await userEvent.click(f.getByRole("checkbox", { name: "只看" }));
    await userEvent.type(f.getByLabelText("只看 · 追加的参数，可不填"), "--permission-mode plan");
    await userEvent.click(f.getByRole("checkbox", { name: "可改文件" }));
    await userEvent.type(f.getByLabelText("可改文件 · 追加的参数，可不填"), "--permission-mode acceptEdits");
    await userEvent.click(f.getByRole("checkbox", { name: "需要时续接上次的会话" }));
    expect(f.getByRole("radio", { name: "它运行完会告诉 APA 会话编号" })).toBeChecked();
    await userEvent.type(f.getByLabelText("让它输出会话编号的参数"), "--output-format json");
    await userEvent.type(f.getByLabelText("续接参数"), "--resume {{session_id}");

    const pv = f.getByTestId("onboard-preview");
    expect(within(pv).getByRole("group", { name: "预览：" })).toBeInTheDocument();
    expect(pv).toHaveTextContent("新开：claude -p {prompt} --output-format json --permission-mode plan");
    await userEvent.click(within(pv).getByRole("button", { name: "可改文件" }));
    expect(pv).toHaveTextContent("续接：claude -p {prompt} --output-format json --permission-mode acceptEdits --resume {session_id}");
    expect(within(pv).getByRole("button", { name: "完全放开" })).toBeDisabled();

    await userEvent.click(f.getByRole("button", { name: "接入" }));
    await waitFor(() => expect(writes(s, "/settings/commands")).toHaveLength(1));
    expect(writes(s, "/settings/commands")[0].body).toEqual(JSON.parse(`{
      "harness": "claude-code",
      "name": {"zh": "克劳德", "en": "Claude Code"},
      "headless": {
        "command": ["claude", "-p", "{prompt}"],
        "output": ["--output-format", "json"],
        "session": {"extract": "$.session_id"},
        "resume": ["--resume", "{session_id}"],
        "access": {"read": ["--permission-mode", "plan"], "edit": ["--permission-mode", "acceptEdits"]}
      }
    }`));
  });

  it("填错时就地提示，不提交", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl);
    const f = await open();
    await userEvent.type(f.getByLabelText("英文名"), "Hermes");
    expect(f.getByText(/已经有叫这个名字的 Agent/)).toBeInTheDocument();
    await userEvent.type(f.getByLabelText("本机运行命令"), "acme run");
    expect(f.getByText(/命令里要有 \{prompt\}，APA 用它放任务说明/)).toBeInTheDocument();
    await userEvent.type(f.getByLabelText("本机运行命令"), " {{token}");
    expect(f.getByText(/不认识的占位：\{token\}/)).toBeInTheDocument();
    await userEvent.click(f.getByRole("button", { name: "接入" }));
    expect(f.getByText(/至少勾一档权限/)).toBeInTheDocument();
    expect(f.getByText(/中文名和英文名都要填/)).toBeInTheDocument();
    expect(writes(s, "/settings/commands")).toHaveLength(0);
  });

  it("直接编辑声明与表单二选一：改为直接编辑后表单置灰，提交的是手改的 JSON", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl);
    const f = await open();
    await userEvent.type(f.getByLabelText("英文名"), "Acme");
    await userEvent.click(f.getByText("直接编辑声明"));
    expect(f.getByTestId("onboard-json")).toHaveTextContent('"harness": "acme"');
    await userEvent.click(f.getByRole("button", { name: "改为直接编辑" }));
    expect(f.getByLabelText("英文名")).toBeDisabled();
    const box = f.getByRole("textbox", { name: "直接编辑声明" });
    await userEvent.clear(box);
    await userEvent.type(box, "{{bad");
    await userEvent.click(f.getByRole("button", { name: "接入" }));
    expect(f.getByText("声明不是合法的 JSON")).toBeInTheDocument();
    await userEvent.clear(box);
    await userEvent.type(box, '{{"harness":"x"}');
    await userEvent.click(f.getByRole("button", { name: "接入" }));
    await waitFor(() => expect(writes(s, "/settings/commands")).toEqual([{ method: "POST", url: "/v1/settings/commands", body: { harness: "x" } }]));
  });
});

describe("设置 › Agent › 所有 Agent 共用 › Agent 后台运行时限", () => {
  it("默认 4 小时；可输入小数小时如 0.5 并保存为秒；超范围在本地拦截不发请求", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl, "/settings/agents");
    const card = (await screen.findByRole("region", { name: "Agent 后台运行时限" }));
    expect(card).toHaveTextContent("只用来防止运行卡住，不影响事项本身；保存后对新运行生效");
    expect(card).toHaveTextContent("已在跑的运行不受影响");
    expect(card).not.toHaveTextContent(/outcall|timeout_sec|wake|proc/);
    const input = within(card).getByRole("spinbutton");
    expect(input).toHaveValue(4);
    expect(within(card).getByText("默认")).toBeInTheDocument();

    // 改为 0.5 小时并保存 → PUT /v1/settings/policy { background_run_timeout_sec: 1800 }
    await userEvent.clear(input);
    await userEvent.type(input, "0.5");
    act(() => input.blur()); // 即改即存：离开输入框时存
    await waitFor(() => expect(writes(s, "/settings/policy")).toContainEqual({ method: "PUT", url: "/v1/settings/policy", body: { background_run_timeout_sec: 1800 } }));

    // 超出范围（0.1 小时 / 25 小时）不发请求并显示错误
    const countBefore = writes(s, "/settings/policy").length;
    await userEvent.clear(input);
    await userEvent.type(input, "0.1");
    act(() => input.blur());
    expect(await within(card).findByText(/没保存：请填写 0.25 到 24 之间的数字/)).toBeInTheDocument();
    expect(writes(s, "/settings/policy")).toHaveLength(countBefore);

    // 恢复默认按钮回到 4 小时
    await userEvent.click(within(card).getByRole("button", { name: "恢复默认" }));
    expect(input).toHaveValue(4);
  });
});

describe("设置 › Agent › 所有 Agent 共用 › 运行无新活动提醒", () => {
  it("默认 15 分钟；可改为 20 分钟并保存为秒；超范围在本地拦截不发请求；恢复默认立即保存", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl, "/settings/agents");
    const card = await screen.findByRole("region", { name: "运行无新活动提醒" });
    expect(card).toHaveTextContent("只提醒不停止，保存后立即生效");
    expect(card).not.toHaveTextContent(/liveness|outcall|silent_after_sec|proc/);
    const input = within(card).getByRole("spinbutton");
    expect(input).toHaveValue(15);
    expect(within(card).getByText("默认")).toBeInTheDocument();

    // 改为 20 分钟并保存 → PUT /v1/settings/policy { run_silent_after_sec: 1200 }
    await userEvent.clear(input);
    await userEvent.type(input, "20");
    act(() => input.blur());
    await waitFor(() => expect(writes(s, "/settings/policy")).toContainEqual({ method: "PUT", url: "/v1/settings/policy", body: { run_silent_after_sec: 1200 } }));

    // 超出范围（3 分钟）不发请求并显示错误
    const countBefore = writes(s, "/settings/policy").length;
    await userEvent.clear(input);
    await userEvent.type(input, "3");
    act(() => input.blur());
    expect(await within(card).findByText(/没保存：请填写 5 到 240 之间的数字/)).toBeInTheDocument();
    expect(writes(s, "/settings/policy")).toHaveLength(countBefore);

    // 恢复默认按钮（data-save）直接回到 15 分钟并保存 900 秒
    await userEvent.click(within(card).getByRole("button", { name: "恢复默认" }));
    expect(input).toHaveValue(15);
    await waitFor(() => expect(writes(s, "/settings/policy")).toContainEqual({ method: "PUT", url: "/v1/settings/policy", body: { run_silent_after_sec: 900 } }));
  });
});

describe("设置 › Agent › 所有 Agent 共用 › Agent 后台运行的人格和记忆", () => {
  it("默认关；本人勾选保存后只写 background_persona", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl, "/settings/agents");
    const card = await screen.findByRole("region", { name: "Agent 后台运行的人格和记忆" });
    const box = within(card).getByRole("checkbox", { name: "Agent 后台运行带上人格和记忆" });
    expect(box).not.toBeChecked();
    await userEvent.click(box); // 勾上就存
    await waitFor(() => expect(writes(s, "/settings/policy")).toContainEqual({ method: "PUT", url: "/v1/settings/policy", body: { background_persona: true } }));
  });
});

describe("设置 › Agent › 所有 Agent 共用 › 思考强度", () => {
  it("后台 Agent 运行一项，选低/中/高并标出默认；保存写 thinking", async () => {
    const s = server({ live: [hermes(1, "active")] });
    mount(s.impl, "/settings/agents");
    const card = await screen.findByRole("region", { name: "思考强度" });
    expect(within(card).getByLabelText("后台 Agent 运行")).toHaveValue("medium");
    expect(within(card).getByRole("option", { name: "中（默认）" })).toBeInTheDocument();
    expect(within(card).getAllByRole("option", { name: "不指定" })).toHaveLength(1);
    expect(within(card).queryByLabelText("判断要不要处理、急不急")).toBeNull();
    await userEvent.selectOptions(within(card).getByLabelText("后台 Agent 运行"), "high"); // 选了就存
    await waitFor(() => expect(writes(s, "/settings/policy")).toContainEqual({ method: "PUT", url: "/v1/settings/policy", body: { thinking: { background: "high" } } }));
  });
});

describe("设置 › Agent：同页多处保存共用的策略版本号", () => {
  // 按内核的乐观并发：带了过期 version 的写入 409；每次写策略（含权限卡）版本号加一。
  function versioned(o: Opts) {
    const s = server(o);
    let version = 1;
    const impl = (async (url: string, init: RequestInit = {}) => {
      const card = url.endsWith("/card");
      if (url !== "/v1/settings/policy" && !card) return s.impl(url, init);
      const write = init.method === "PUT";
      const sent = write ? JSON.parse(init.body as string).version : undefined;
      if (sent !== undefined && sent !== version) return json(409, { code: "conflict", why: "settings changed", next: "reload" });
      const r = await s.impl(url, init);
      if (write) version++;
      return json(r.status, { ...(await r.json()), version });
    }) as unknown as typeof fetch;
    return impl;
  }

  it("改了「Agent 运行失败」提醒之后，规则用哪个执行者仍能保存", async () => {
    const K = "background-run/event_rules/handle-labelled";
    mount(versioned({ live: [hermes(1, "active")], rules: [{ key: K, pack: "background-run", group: "event_rules", id: "handle-labelled", mode: "auto", class: "action", runner: "main_session" } as any] }));
    const failed = within(await screen.findByRole("radiogroup", { name: "Agent 运行失败时" }));
    await userEvent.click(failed.getByRole("radio", { name: /不提醒/ }));
    await screen.findByText("已保存");
    const rule = within(document.getElementById("rule-" + K)!);
    await userEvent.click(await rule.findByRole("button", { name: "改" }));
    await userEvent.selectOptions(rule.getByRole("combobox", { name: "用哪个执行者" }), "hermes");
    expect(await rule.findByText("已保存")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("权限卡连着保存两次都成功", async () => {
    mount(versioned({ live: [hermes(1, "active")] }), PAGE);
    const perm = within(await (await card()).findByRole("region", { name: "权限" }));
    // 即改即存：连着改两次，第二次等第一次拿到新版本号再存，都不冲突
    for (const choice of ["允许", "不允许"]) {
      await userEvent.click(within(perm.getByRole("group", { name: "替我拍板" })).getByRole("radio", { name: choice }));
      await waitFor(() => expect(perm.getByRole("heading", { name: /权限/ })).toHaveTextContent("已保存"));
      expect(perm.queryByText(/没保存/)).toBeNull();
    }
  });
});
