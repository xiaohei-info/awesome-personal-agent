import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 测试边界替身：按 api/projects、api/settings/exec、api/items 的契约应答。
// allowed_executors 只能走 PUT /settings/projects/{id}/allowed-executors（PATCH 带它会被拒），错误体见附录 B.3。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const err = (status: number, code: string, why: string) => json(status, { code, why, next: "fix the input" });

interface P { id: string; name: string; intro?: string; tags?: string[]; status: string; system_role?: string; repos?: { remote: string; checkouts?: { host: string; path: string }[] }[]; allowed_executors: string[] | null }

function server(opts: { putDenied?: boolean; withInbox?: boolean; legacyMatch?: boolean; ownerRole?: boolean; draft?: boolean; draftPool?: boolean; draftRoles?: Record<string, string | (string | string[])[]>; drift?: "open" | "decided"; customRole?: boolean; presets?: { id: string; title: string; role_executor: Record<string, string[]>; note?: string }[] } = {}) {
  const projects: (P & { allowed_executor_match?: { host?: string }[] })[] = [
    { id: "p_work", name: "acc-work", intro: "工作", tags: ["work"], status: "active", allowed_executors: ["work-host.cli"], repos: [{ remote: "git@h:a/b.git", checkouts: [{ host: "m1", path: "/src/b" }] }] },
    { id: "p_open", name: "acc-open", status: "active", allowed_executors: null, ...(opts.legacyMatch ? { allowed_executor_match: [{ host: "work-host" }] } : {}) },
    ...(opts.withInbox ? [{ id: "prj_inbox", name: "Inbox", status: "active", system_role: "inbox", allowed_executors: null }] : []),
  ];
  const calls: { method: string; path: string; body?: any; csrf: string | null }[] = [];
  // Agent 提的自动推进草案（api/projects automation-draft）：确认（带 draft 的 PUT）或丢弃后没有了。
  let draft: {
    id: string;
    autonomy: Record<string, string>;
    role_executor: Record<string, string | (string | string[])[]>;
    small_change?: unknown;
    release_train?: unknown;
    reason: string;
    by: string;
    agent?: string;
    at: string;
  } | null = opts.draft ? { id: "drf_1", autonomy: { merge_own: "auto", deploy: "owner" }, role_executor: opts.draftRoles ?? { reviewer: opts.draftPool ? ["work-host.cli", "other-host.cli"] : "work-host.cli" }, release_train: { quiet_min: 45 },
    reason: "部署要先问你", by: "dlg", agent: "agentx", at: "2030-01-08T02:00:00Z" } : null;
  if (draft) (projects[0] as P & { automation_draft?: unknown }).automation_draft = { id: draft.id };
  const settle = () => { draft = null; delete (projects[0] as P & { automation_draft?: unknown }).automation_draft; };
  // 规范（api/materials、api/agentsmd）：p_work 有一份生效的规范和一条待确认的修改；仓库检查过且过期。
  const lastCheck: Record<string, string> = { state: opts.drift ? "drift" : "stale", file_hash: "f", host: "m1", checked_at: "t", ...(opts.drift === "open" ? { open_item: "itm_d" } : {}) };
  const mats: { id: string; project: string; kind: string; title: string; current_rev?: string }[] = [{ id: "mat_g", project: "p_work", kind: "guideline", title: "acc-work 规范", current_rev: "r1" }];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(init.body as string) : undefined;
    const h = (init.headers ?? {}) as Record<string, string>;
    calls.push({ method, path: url, body, csrf: h["X-CSRF-Token"] ?? null });
    if (url === "/v1/projects" && method === "GET") return json(200, { projects });
    if (url === "/v1/projects" && method === "POST") {
      if (!body.name) return err(400, "invalid_request", "name is required");
      const p: P = { id: "p_new", name: body.name, status: "active", allowed_executors: null, intro: body.intro, tags: body.tags };
      projects.push(p);
      return json(201, p);
    }
    const u = new URL(url, "http://x");
    if (u.pathname === "/v1/materials" && method === "GET") return json(200, { materials: mats.filter((m) => m.project === u.searchParams.get("project")) });
    if (u.pathname === "/v1/materials" && method === "POST") {
      mats.push({ id: "mat_new", project: body.project, kind: body.kind, title: body.title });
      return json(201, { material: "mat_new", revision: "r_new", state: "proposed" });
    }
    if (u.pathname === "/v1/materials/mat_g") return json(200, { material: mats[0], revision: { id: "r1", content: "# AGENTS.md\n\n## 权威顺序\n\n- 设计文档优先" } });
    if (u.pathname === "/v1/materials/mat_new") return json(200, { material: mats.find((m) => m.id === "mat_new"), revision: null });
    if (u.pathname === "/v1/materials/mat_g/revisions") return json(200, { revisions: [
      { id: "r1", material: "mat_g", seq: 1, content: "# AGENTS.md", actor: { type: "human", principal: "owner" }, reason: "导入", based_on: "", state: "current", at: "t" },
      { id: "r2", material: "mat_g", seq: 2, content: "# AGENTS.md\n- 新规矩", actor: { type: "agent", principal: "wrk" }, reason: "补规矩", based_on: "r1", state: "proposed", at: "t" },
    ] });
    if (u.pathname === "/v1/materials/mat_new/revisions") return json(200, { revisions: [] });
    if (u.pathname === "/v1/agents-md") return json(200, { content: "x", hash: "h", rendered_at: "t", last_check: lastCheck });
    if (url === "/v1/executors") return json(200, { executors: [{ id: "work-host.cli", kind: "external-cli", host: "work-host" }, { id: "other-host.cli", kind: "external-cli" }] });
    if (url.startsWith("/v1/items?project=")) {
      const id = new URL(url, "http://x").searchParams.get("project");
      return json(200, { items: id === "p_work" ? [
        { id: "item_1", phase: "open", version: 1, kind: "task", title: "项目内事项" },
        { id: "item_2", phase: "needs_input", version: 1, kind: "task", title: "等你拍板的事" },
        { id: "item_3", phase: "proposed", version: 1, kind: "task", title: "一条建议" },
        { id: "item_4", phase: "done", version: 1, kind: "task", title: "做完的事", project: "p_work" },
      ] : [] });
    }
    if (url === "/v1/items?phase=done") {
      return json(200, { items: [{ id: "item_4", phase: "done", version: 1, kind: "task", title: "做完的事", project: "p_work" }], done_at: { item_4: "2030-01-08T02:00:00Z" } });
    }
    if (u.pathname === "/v1/projects/p_work/automation-draft" && method === "PUT") {
      const next = {
        id: "drf_preset",
        autonomy: body.autonomy ?? {},
        role_executor: body.role_executor ?? {},
        small_change: body.small_change ?? null,
        release_train: body.release_train ?? null,
        reason: body.reason ?? "",
        by: "owner",
        at: "2030-01-08T03:00:00Z",
      };
      draft = next;
      (projects[0] as P & { automation_draft?: unknown }).automation_draft = { id: next.id };
      return json(200, { id: "p_work", draft: next });
    }
    if (u.pathname === "/v1/projects/p_work/automation-draft" && method === "DELETE") {
      if (!draft || u.searchParams.get("draft") !== draft.id) return err(409, "conflict", "not the pending draft");
      settle();
      return json(200, { id: "p_work", draft: null });
    }
    const au = url.match(/^\/v1\/settings\/projects\/([^/]+)\/automation$/);
    if (au) {
      // 内置 flow 包剧本声明的角色（api/projects 的 known_roles：排序去重）。
      const known_roles = ["acceptor", "deployer", "implementer", "planner", "responder", "reviewer", "reviewer_light", "verifier"];
      const eff = { small_change: { core_paths: [], low_risk_paths: [], max_files: 10, max_lines: 300 }, release_train: { quiet_min: 30, max_wait_hours: 24, runtime_paths: [], playbook: "release" } };
      if (method === "PUT") {
        if (body.draft) settle();
        const { draft: _confirmed, ...rest } = body;
        return json(200, { ...rest, effective: eff, draft: null, known_roles });
      }
      const roles = { reviewer: "work-host.cli", ...(opts.ownerRole ? { acceptor: "owner" } : {}), ...(opts.customRole ? { legacy_role: "work-host.cli" } : {}) };
      return json(200, { autonomy: { merge_own: "owner" }, role_executor: roles, small_change: null, release_train: null, effective: eff, draft, known_roles, automation_presets: opts.presets ?? [] });
    }
    if (url === "/v1/settings/autonomy") return json(200, { table: [{ row: "merge_own", value: "auto" }, { row: "deploy", value: "auto" }] });
    const a = url.match(/^\/v1\/settings\/projects\/([^/]+)\/allowed-executors$/);
    if (a && method === "PUT") {
      if (opts.putDenied) return err(403, "web_only", "allowed_executors can only be changed by the owner in the Web UI");
      const p = projects.find((x) => x.id === a[1])!;
      p.allowed_executors = body.executors;
      (p as P & { allowed_executor_match?: unknown }).allowed_executor_match = body.match;
      return json(200, { id: p.id, allowed_executors: p.allowed_executors, match: body.match });
    }
    const n = url.match(/^\/v1\/projects\/([^/]+)\/notify-session$/);
    if (n && method === "PUT") {
      if (/\s/.test(body.session)) return err(400, "invalid_request", "session: use at most 128 visible ASCII characters without spaces");
      const p = projects.find((x) => x.id === n[1])! as P & { notify_session?: string };
      p.notify_session = body.session || undefined;
      return json(200, { ...p });
    }
    const m = url.match(/^\/v1\/projects\/([^/]+)(\/repos)?$/);
    if (!m) return err(404, "not_found", "no such route");
    const p = projects.find((x) => x.id === m[1]);
    if (!p) return err(404, "not_found", "project not found");
    if (method === "GET") return json(200, p);
    if (m[2]) {
      if (body.op === "add_remote") p.repos = [...(p.repos ?? []), { remote: body.remote }];
      if (body.op === "update_remote") p.repos = p.repos!.map((r) => (r.remote === body.remote ? { ...r, base: body.base || undefined } : r));
      if (body.op === "remove_remote") p.repos = (p.repos ?? []).filter((r) => r.remote !== body.remote);
      if (body.op === "set_checkout") p.repos!.find((r) => r.remote === body.remote)!.checkouts = [{ host: body.host, path: body.path }];
      if (body.op === "remove_checkout") p.repos!.find((r) => r.remote === body.remote)!.checkouts = [];
      return json(200, p);
    }
    if ("allowed_executors" in body) return err(400, "invalid_request", "allowed_executors is not part of the project update");
    Object.assign(p, body);
    return json(200, p);
  }) as unknown as typeof fetch;
  return { impl, projects, calls, settle };
}

function mount(fetchImpl: typeof fetch, path = "/projects") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App features={[feature]} fetchImpl={withSession(fetchImpl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => sessionStorage.clear());

describe("项目页", () => {
  it("列出项目并显示服务端错误", async () => {
    mount(server().impl);
    expect(await screen.findByRole("link", { name: "acc-work" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "acc-open" })).toBeInTheDocument();
  });

  it("新建项目：点开再填，带 CSRF 提交，建好进新项目页；缺名称时显示服务端原因", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl);
    await screen.findByRole("link", { name: "acc-work" });
    expect(screen.queryByLabelText("名称")).toBeNull(); // 点开再填
    await u.click(screen.getByRole("button", { name: "＋ 新建项目" }));
    expect(screen.getByLabelText("名称")).toHaveFocus();
    await u.click(screen.getByRole("button", { name: "创建" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("name is required");
    await u.type(screen.getByLabelText("名称"), "acc-new");
    await u.type(screen.getByLabelText("标签（逗号分隔）"), "a, b");
    await u.click(screen.getByRole("button", { name: "创建" }));
    // 建好直接进新项目的页面
    expect(await screen.findByRole("heading", { level: 1, name: "acc-new" })).toBeInTheDocument();
    const post = s.calls.filter((c) => c.method === "POST" && c.body?.name === "acc-new")[0];
    expect(post.csrf).toBe("tok-1");
    expect(post.body.tags).toEqual(["a", "b"]);
  });

  it("编辑项目：PATCH 不含 allowed_executors", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const name = await screen.findByLabelText("名称");
    await u.clear(name);
    await u.type(name, "acc-work2");
    await u.selectOptions(screen.getByLabelText("状态"), "paused");
    await u.click(screen.getByRole("button", { name: "保存项目" }));
    await waitFor(() => expect(s.projects[0].name).toBe("acc-work2"));
    const patch = s.calls.find((c) => c.method === "PATCH")!;
    expect(patch.body).toMatchObject({ name: "acc-work2", status: "paused" });
    expect(patch.body).not.toHaveProperty("allowed_executors");
    expect(s.projects[0].status).toBe("paused");
  });

  it("收件会话：单独保存与清空，服务端拒绝时显示原因", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const save = async (v: string) => {
      const input = await screen.findByLabelText("收件会话", { selector: "input" });
      await u.clear(input);
      if (v) await u.type(input, v);
      await u.click(screen.getByRole("button", { name: "保存收件会话" }));
    };
    const puts = () => s.calls.filter((c) => c.path === "/v1/projects/p_work/notify-session").map((c) => c.body);
    await save(" th_trader ");
    await waitFor(() => expect((s.projects[0] as { notify_session?: string }).notify_session).toBe("th_trader"));
    await save("two words");
    expect(await screen.findByRole("alert")).toHaveTextContent("without spaces");
    await save("");
    await waitFor(() => expect(puts()).toEqual([{ session: "th_trader" }, { session: "two words" }, { session: "" }]));
  });

  it("记下待办默认开启、没有开关，保存项目不发 capture；项目页不再逐个选聊天内容的外发范围，在「设置 › 模型」里选（§14.14）", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    await screen.findByLabelText("名称");
    expect(screen.queryByRole("checkbox", { name: "从聊天里自动记下待办" })).not.toBeInTheDocument();
    await u.click(screen.getByRole("button", { name: "保存项目" }));
    await waitFor(() => expect(s.calls.some((c) => c.method === "PATCH" && c.path === "/v1/projects/p_work")).toBe(true));
    expect(s.calls.find((c) => c.method === "PATCH" && c.path === "/v1/projects/p_work")!.body).not.toHaveProperty("capture");
    expect(screen.queryByRole("radiogroup", { name: "聊天内容发给外部模型时" })).not.toBeInTheDocument();
    expect(s.calls.some((c) => c.path.endsWith("/capture-outbound"))).toBe(false);
  });

  it("repos：添加/删除远程地址、设置检出，显示服务端状态", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const repos = () => within(screen.getByRole("region", { name: "仓库" })); // 规范卡片也列仓库
    expect(await screen.findByRole("region", { name: "仓库" })).toBeInTheDocument();
    expect(await repos().findByText("git@h:a/b.git")).toBeInTheDocument();
    expect(repos().getByText("m1:/src/b")).toBeInTheDocument();
    await u.type(screen.getByLabelText("远程地址"), "git@h:c/d.git");
    await u.click(screen.getByRole("button", { name: "添加仓库" }));
    expect(await repos().findByText("git@h:c/d.git")).toBeInTheDocument();
    const repo = repos().getByText("git@h:c/d.git").closest("li")!;
    await u.type(within(repo).getByLabelText("主机名"), "m2");
    await u.type(within(repo).getByLabelText("路径"), "/src/d");
    await u.click(within(repo).getByRole("button", { name: "设置检出" }));
    expect(await repos().findByText("m2:/src/d")).toBeInTheDocument();
    const base = within(repo).getByLabelText("基线分支");
    await u.type(base, " temp/b ");
    await u.click(within(repo).getByRole("button", { name: "保存基线分支" }));
    await u.clear(base);
    await u.click(within(repo).getByRole("button", { name: "保存基线分支" }));
    await waitFor(() => expect(s.calls.filter((c) => c.body?.op === "update_remote").map((c) => c.body)).toEqual(
      ["temp/b", ""].map((b) => ({ op: "update_remote", remote: "git@h:c/d.git", base: b }))));
    await u.click(within(repos().getByText("git@h:a/b.git").closest("li")!).getByRole("button", { name: "删除仓库" }));
    await waitFor(() => expect(repos().queryByText("git@h:a/b.git")).not.toBeInTheDocument());
  });

  it("允许的执行者：经 settings 路由 PUT；不限制发 null，限制不选发 []", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const other = await screen.findByRole("checkbox", { name: /^other-host\.cli/ });
    expect(screen.getByRole("checkbox", { name: /^work-host\.cli/ })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "work-host.cli · 外部命令行工具 · work-host" })).toBeInTheDocument(); // 名称 · 种类 · 主机
    expect(other).not.toBeChecked();
    await u.click(other);
    await u.click(screen.getByRole("button", { name: "保存执行者" }));
    await waitFor(() => expect(s.projects[0].allowed_executors).toEqual(["work-host.cli", "other-host.cli"]));
    expect(s.calls.find((c) => c.method === "PUT")!.csrf).toBe("tok-1");

    await u.click(screen.getByLabelText("谁都可以"));
    await u.click(screen.getByRole("button", { name: "保存执行者" }));
    await waitFor(() => expect(s.projects[0].allowed_executors).toBeNull());

    await u.click(screen.getByLabelText("只能派给："));
    await u.click(screen.getByRole("checkbox", { name: /^work-host\.cli/ })); // 取消
    await u.click(screen.getByRole("checkbox", { name: /^other-host\.cli/ })); // 取消
    expect(screen.getByText("只能派给你自己")).toBeInTheDocument(); // 一个都不选的后果当场可见（§14.7）
    await u.click(screen.getByRole("button", { name: "保存执行者" }));
    await waitFor(() => expect(s.projects[0].allowed_executors).toEqual([]));
  });

  it("允许的执行者按机器：勾选机器 → PUT 带 match；只按机器时不提示只能派给你自己", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    await u.click(await screen.findByRole("checkbox", { name: /^work-host\.cli/ })); // 取消按 id
    await u.click(screen.getByRole("checkbox", { name: "work-host" })); // 按机器
    expect(screen.queryByText("只能派给你自己")).not.toBeInTheDocument();
    expect(screen.getByText("机器和 Agent 由 Agent 自己报告")).toBeInTheDocument();
    await u.click(screen.getByRole("button", { name: "保存执行者" }));
    await waitFor(() => expect(s.calls.find((c) => c.method === "PUT")!.body).toEqual({ executors: [], match: [{ host: "work-host" }] }));
  });

  it("自动推进：角色映射、与全局不同的自治覆盖、小改动规则与发版列车整体 PUT；不在允许名单内的执行者标出且不能保存", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    expect(within(sec).getByTestId("project-autonomy-merge_own")).toHaveTextContent("全局：自动");
    await u.selectOptions(within(sec).getByLabelText("加一行覆盖"), "deploy");
    await u.click(within(sec).getByRole("button", { name: "添加" }));
    expect(within(sec).getByTestId("project-autonomy-deploy")).toBeInTheDocument();
    await u.type(within(sec).getByRole("textbox", { name: "核心路径（碰到就评审）" }), "kernel/orders/**{enter}");
    await u.type(within(sec).getByLabelText("安静多少分钟发车"), "45");
    await u.click(within(sec).getByRole("button", { name: "＋ 加一个角色" }));
    await u.selectOptions(within(sec).getAllByLabelText(/^角色/)[1], "implementer");
    await u.selectOptions(within(sec).getAllByLabelText(/执行者/)[1], "other-host.cli");
    expect(within(sec).getByText("不在项目允许的执行者内")).toBeInTheDocument();
    expect(within(sec).getByRole("button", { name: "保存自动推进" })).toBeDisabled();
    await u.selectOptions(within(sec).getAllByLabelText(/执行者/)[1], "work-host.cli");
    await u.click(within(sec).getByRole("button", { name: "保存自动推进" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    const put = s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!;
    expect(put.body).toEqual({
      autonomy: { merge_own: "owner", deploy: "owner" },
      role_executor: { reviewer: "work-host.cli", implementer: "work-host.cli" },
      small_change: { core_paths: ["kernel/orders/**"] },
      release_train: { quiet_min: 45 },
    });
  });

  it("自动推进：角色从剧本角色下拉里选（带说明，别行已用的不列）；自定义角色手填，已存的未知角色照常显示与保存", async () => {
    const s = server({ customRole: true });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    // 已存的 legacy_role 不在 known_roles 里：下拉停在"自定义角色…"，文本框里是它的名字。
    const [legacy] = within(sec).getAllByLabelText(/^角色/) as HTMLSelectElement[];
    expect(legacy).toHaveValue(":custom");
    expect(within(sec).getByRole("textbox", { name: "自定义角色名" })).toHaveValue("legacy_role");
    await u.click(within(sec).getByRole("button", { name: "＋ 加一个角色" }));
    const added = within(sec).getAllByLabelText(/^角色/)[2];
    expect(within(added).getByRole("option", { name: "responder · 对外回话/发评" })).toBeInTheDocument();
    expect(within(added).queryByRole("option", { name: "reviewer · 重评审" })).not.toBeInTheDocument();
    expect(within(sec).getByRole("button", { name: "保存自动推进" })).toBeDisabled();
    await u.selectOptions(added, "自定义角色…");
    await u.type(within(sec).getAllByRole("textbox", { name: "自定义角色名" })[1], "triage_bot");
    await u.selectOptions(within(sec).getAllByLabelText(/执行者/)[2], "work-host.cli");
    await u.click(within(sec).getByRole("button", { name: "保存自动推进" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    expect(s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!.body.role_executor)
      .toEqual({ legacy_role: "work-host.cli", reviewer: "work-host.cli", triage_bot: "work-host.cli" });
  });

  it("自动推进草案：页头提示，列出相对生效设置的改动，表单装入草案；改一项后确认生效带草案 id", async () => {
    const s = server({ draft: true });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    expect(await screen.findByText("Agent 提了一份自动推进设置，等你确认")).toBeInTheDocument();
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const note = within(sec).getByRole("note", { name: "有一份草案等你确认" });
    expect(within(note).getByText("部署要先问你")).toBeInTheDocument();
    // 改了的：merge_own 问我 → 自动、deploy 默认 → 问我、发车分钟 默认 → 45；reviewer 没变，不列。
    const changes = within(note).getByRole("list", { name: "草案改动" });
    expect(within(changes).getAllByRole("listitem")).toHaveLength(3);
    expect(changes).toHaveTextContent("问我 → 自动");
    expect(changes).toHaveTextContent("默认 → 45");
    expect(within(sec).getByTestId("project-autonomy-deploy")).toBeInTheDocument();
    const quiet = within(sec).getByLabelText("安静多少分钟发车");
    await u.clear(quiet);
    await u.type(quiet, "50");
    await u.click(within(sec).getByRole("button", { name: "确认生效" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    const put = s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!;
    expect(put.body).toEqual({
      autonomy: { merge_own: "auto", deploy: "owner" },
      role_executor: { reviewer: "work-host.cli" },
      small_change: {},
      release_train: { quiet_min: 50 },
      draft: "drf_1",
    });
    expect(within(sec).queryByRole("note")).not.toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText("Agent 提了一份自动推进设置，等你确认")).not.toBeInTheDocument());
  });

  it("自动推进：一个角色的执行者分档，同档可加、可移除，可加备用档、整档调顺序；按最短形式保存（一个 id、一档的列表、多档的列表）", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const role = within(sec).getByTestId("project-role-0");
    const puts = () => s.calls.filter((c) => c.method === "PUT" && c.path.endsWith("/automation"));
    const save = async (n: number) => {
      await u.click(within(sec).getByRole("button", { name: "保存自动推进" }));
      await waitFor(() => expect(puts()).toHaveLength(n));
    };
    // 同一档再加一个：同一角色里已选的执行者不再列出；一档两人存为列表。
    await u.click(within(role).getByRole("button", { name: "＋ 这一档再加一个" }));
    const second = within(role).getByLabelText("执行者 reviewer 1.2");
    expect(within(second).queryByRole("option", { name: "work-host.cli" })).not.toBeInTheDocument();
    await u.selectOptions(second, "other-host.cli");
    await save(1);
    expect(puts()[0].body.role_executor).toEqual({ reviewer: ["work-host.cli", "other-host.cli"] });
    // 第一个"移除"移除整个角色，其后是每个执行者的：把 other-host.cli 移出首选，放进一档备用。
    await u.click(within(role).getAllByRole("button", { name: "移除" })[2]);
    await u.click(within(role).getByRole("button", { name: "＋ 加一档备用" }));
    expect(within(role).getByRole("listitem", { name: "reviewer 备用 1" })).toBeInTheDocument();
    await u.selectOptions(within(role).getByLabelText("执行者 reviewer 2.1"), "other-host.cli");
    await save(2);
    expect(puts()[1].body.role_executor).toEqual({ reviewer: [["work-host.cli"], ["other-host.cli"]] });
    // 备用档整档上移成首选。
    await u.click(within(role).getAllByRole("button", { name: "上移" })[1]);
    expect(within(role).getByLabelText("执行者 reviewer 1.1")).toHaveValue("other-host.cli");
    await save(3);
    expect(puts()[2].body.role_executor).toEqual({ reviewer: [["other-host.cli"], ["work-host.cli"]] });
    // 移除首选里唯一的执行者：空档去掉，备用顶上，只剩一个时存为单个 id。
    await u.click(within(role).getAllByRole("button", { name: "移除" })[1]);
    expect(within(role).queryByRole("listitem", { name: "reviewer 备用 1" })).not.toBeInTheDocument();
    await save(4);
    expect(puts()[3].body.role_executor).toEqual({ reviewer: "work-host.cli" });
  });

  it("自动推进草案：角色的执行者池按顺序列出改动，表单装入每个顺位，确认时原样带上", async () => {
    const s = server({ draft: true, draftPool: true });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const changes = within(within(sec).getByRole("note")).getByRole("list", { name: "草案改动" });
    expect(changes).toHaveTextContent("work-host.cli → work-host.cli, other-host.cli");
    expect(within(sec).getByLabelText("执行者 reviewer 1.2")).toHaveValue("other-host.cli");
    await u.click(within(sec).getByRole("button", { name: "确认生效" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    expect(s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!.body.role_executor).toEqual({ reviewer: ["work-host.cli", "other-host.cli"] });
  });

  it("自动推进草案：分档的池在改动里按档列出，表单装入各档，确认时原样带上", async () => {
    const s = server({ draft: true, draftRoles: { reviewer: [["work-host.cli"], "other-host.cli"] } });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const changes = within(within(sec).getByRole("note")).getByRole("list", { name: "草案改动" });
    expect(changes).toHaveTextContent("work-host.cli → work-host.cli › other-host.cli");
    expect(within(sec).getByLabelText("执行者 reviewer 2.1")).toHaveValue("other-host.cli");
    await u.click(within(sec).getByRole("button", { name: "确认生效" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    expect(s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!.body.role_executor).toEqual({ reviewer: [["work-host.cli"], ["other-host.cli"]] });
  });

  it("自动推进草案：新增或去掉的角色在改动里显示为默认", async () => {
    mount(server({ draft: true, draftRoles: { implementer: ["work-host.cli", "other-host.cli"] } }).impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const changes = within(within(sec).getByRole("note")).getByRole("list", { name: "草案改动" });
    expect(within(changes).getByText("角色 implementer").parentElement).toHaveTextContent("默认 → work-host.cli, other-host.cli");
    expect(within(changes).getByText("角色 reviewer").parentElement).toHaveTextContent("work-host.cli → 默认");
  });

  it("自动推进：一个角色各档合计最多 16 个执行者，满了不再给加", async () => {
    const u = userEvent.setup();
    mount(server().impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    const role = within(sec).getByTestId("project-role-0");
    for (let n = 1; n < 15; n++) await u.click(within(role).getByRole("button", { name: "＋ 这一档再加一个" }));
    await u.click(within(role).getByRole("button", { name: "＋ 加一档备用" }));
    expect(within(role).getByLabelText("执行者 reviewer 2.1")).toBeInTheDocument();
    expect(within(role).queryByRole("button", { name: "＋ 这一档再加一个" })).not.toBeInTheDocument();
    expect(within(role).queryByRole("button", { name: "＋ 加一档备用" })).not.toBeInTheDocument();
    await u.click(within(role).getAllByRole("button", { name: "移除" })[16]);
    expect(within(role).getByRole("button", { name: "＋ 加一档备用" })).toBeInTheDocument();
  });

  it("自动推进草案：丢弃后表单回到生效的设置，什么都不保存", async () => {
    const s = server({ draft: true });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    await within(sec).findByRole("note");
    await u.click(within(sec).getByRole("button", { name: "丢弃草案" }));
    await waitFor(() => expect(within(sec).queryByRole("note")).not.toBeInTheDocument());
    expect(s.calls.some((c) => c.method === "DELETE" && c.path === "/v1/projects/p_work/automation-draft?draft=drf_1")).toBe(true);
    expect(within(sec).queryByTestId("project-autonomy-deploy")).not.toBeInTheDocument();
    expect(within(sec).getByRole("button", { name: "保存自动推进" })).toBeEnabled();
    expect(s.calls.some((c) => c.method === "PUT" && c.path.endsWith("/automation"))).toBe(false);
  });

  it("自动推进草案：草案在此期间被撤走时丢弃得到 409，表单与页头提示随之同步", async () => {
    const s = server({ draft: true });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    expect(await screen.findByText("Agent 提了一份自动推进设置，等你确认")).toBeInTheDocument();
    const sec = await screen.findByRole("region", { name: "自动推进" });
    await within(sec).findByRole("note");
    s.settle(); // 另一处已确认或丢弃了这份草案
    await u.click(within(sec).getByRole("button", { name: "丢弃草案" }));
    await waitFor(() => expect(within(sec).queryByRole("note")).not.toBeInTheDocument());
    await waitFor(() => expect(screen.queryByText("Agent 提了一份自动推进设置，等你确认")).not.toBeInTheDocument());
    expect(within(sec).queryByTestId("project-autonomy-deploy")).not.toBeInTheDocument();
  });

  it("自动推进：本人的执行者在受限项目里也允许，能保存", async () => {
    const u = userEvent.setup();
    const s = server({ ownerRole: true });
    mount(s.impl, "/projects/p_work");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    expect(within(sec).queryByText("不在项目允许的执行者内")).not.toBeInTheDocument();
    await u.click(within(sec).getByRole("button", { name: "保存自动推进" }));
    await waitFor(() => expect(within(sec).getByText("已保存")).toBeInTheDocument());
    expect(s.calls.find((c) => c.method === "PUT" && c.path.endsWith("/automation"))!.body.role_executor).toEqual({ acceptor: "owner", reviewer: "work-host.cli" });
  });

  it("只有旧的按维度匹配规则的项目：名单外的执行者标出且不能保存", async () => {
    mount(server({ legacyMatch: true }).impl, "/projects/p_open");
    const sec = await screen.findByRole("region", { name: "自动推进" });
    expect(within(sec).getByText("不在项目允许的执行者内")).toBeInTheDocument();
    expect(within(sec).getByRole("button", { name: "保存自动推进" })).toBeDisabled();
  });

  it("允许的执行者被拒（非 Web）：显示原因，页面状态不变", async () => {
    const u = userEvent.setup();
    mount(server({ putDenied: true }).impl, "/projects/p_work");
    await u.click(await screen.findByRole("checkbox", { name: /^other-host\.cli/ }));
    await u.click(screen.getByRole("button", { name: "保存执行者" }));
    expect(await screen.findByText(/only be changed by the owner/)).toBeInTheDocument();
  });

  it("事项视图：按阶段分组（等你决定在前），建议只给条数，已完成收起并写完成那天", async () => {
    const s = server();
    mount(s.impl, "/projects/p_work");
    expect(await screen.findByRole("link", { name: "项目内事项" })).toHaveAttribute("href", "/items/item_1");
    const heads = within(screen.getByRole("main")).getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(heads.slice(0, 3)).toEqual(["项目规范", "等你决定 1", "进行中 1"]);
    expect(screen.queryByRole("link", { name: "一条建议" })).toBeNull();
    expect(screen.getByText(/另有 1 条建议还没处理/)).toBeInTheDocument();
    expect(await screen.findByText("已完成（1）")).toBeInTheDocument();
    expect(screen.getByText(/2030-01-08 完成/)).toBeInTheDocument();
    expect(s.calls.some((c) => c.path === "/v1/items?project=p_work")).toBe(true);
  });

  it("规范卡片：规范就是项目描述，正文、各仓库的检查状态与待确认条数；编辑与确认复用材料详情", async () => {
    mount(server().impl, "/projects/p_work");
    const card = within(await screen.findByRole("region", { name: "项目规范" }));
    expect(await card.findByText("设计文档优先")).toBeInTheDocument();
    expect(card.getByText(/Agent 在这个项目里干活都会读到它/)).toBeInTheDocument();
    const repos = within(card.getByRole("list", { name: "各仓库的 AGENTS.md" }));
    expect(await repos.findByText("过期")).toBeInTheDocument();
    expect(repos.getByText(/apa agents sync/)).toBeInTheDocument();
    expect(await card.findByText("1 条修改等你确认")).toBeInTheDocument();
    // 有待确认的修改时"编辑与修订"展开，就是材料页的详情：diff 与确认按钮，生效仍由服务端判定。
    expect(await card.findByTestId("diff-r2")).toHaveTextContent("新规矩");
    expect(card.getByRole("button", { name: "确认生效" })).toBeInTheDocument();
  });

  it("规范卡片：被手改只在有未决的手改事项时才指向「等你决定」；已处理的不再催", async () => {
    const open = mount(server({ drift: "open" }).impl, "/projects/p_work");
    const l1 = within(await screen.findByRole("list", { name: "各仓库的 AGENTS.md" }));
    expect(await l1.findByRole("link", { name: "去等你决定里处理" })).toBeInTheDocument();
    open.unmount();
    mount(server({ drift: "decided" }).impl, "/projects/p_work");
    const l2 = within(await screen.findByRole("list", { name: "各仓库的 AGENTS.md" }));
    expect(await l2.findByText("被手改")).toBeInTheDocument();
    expect(l2.queryByRole("link", { name: "去等你决定里处理" })).toBeNull();
  });

  it("规范卡片：没有规范时可新建（提交即待确认），有仓库时提示怎样导入手写的 AGENTS.md", async () => {
    const s = server();
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_open");
    const card = within(await screen.findByRole("region", { name: "项目规范" }));
    expect(await card.findByText("这个项目还没有规范。")).toBeInTheDocument();
    expect(card.queryByText(/apa agents check/)).toBeNull(); // 没有仓库不提导入
    await u.click(card.getByRole("button", { name: "新建规范" }));
    const post = s.calls.find((c) => c.method === "POST" && c.path === "/v1/materials");
    expect(post?.body).toMatchObject({ kind: "guideline", project: "p_open", title: "acc-open 规范" });
    expect(post?.body.content).toContain("## 处理规则");
    expect(await card.findByText("已提交，等你确认后生效")).toBeInTheDocument();
  });

  it("空项目：事项视图显示空状态；不存在的项目显示错误", async () => {
    const s = server();
    const { unmount } = mount(s.impl, "/projects/p_open");
    expect(await screen.findByText("这个项目还没有事项")).toBeInTheDocument();
    unmount();
    mount(s.impl, "/projects/nope");
    expect(await screen.findByRole("alert")).toHaveTextContent("project not found");
  });

  it("内置 Inbox 在项目列表置顶并带内置徽章；详情隐藏仓库并锁定活跃状态", async () => {
    const s = server({ withInbox: true });
    const u = userEvent.setup();
    const { unmount } = mount(s.impl, "/projects");
    const items = await within(await screen.findByRole("list", { name: "项目列表" })).findAllByRole("listitem");
    expect(items[0]).toHaveTextContent("Inbox");
    expect(items[0]).toHaveTextContent("内置");
    unmount();

    mount(s.impl, "/projects/prj_inbox");
    expect(await screen.findByRole("heading", { level: 1 })).toHaveTextContent(/Inbox.*内置/);
    expect(screen.queryByRole("region", { name: "仓库" })).not.toBeInTheDocument();
    await u.click(screen.getByText("项目设置：名称、收件会话、执行者"));
    expect(screen.getByText(/内置 Inbox 始终保持活跃/)).toBeInTheDocument();
    expect(screen.queryByLabelText("状态")).not.toBeInTheDocument();
  });

  it("自动推进：从能力包预设一键填入角色池，走待确认草案路径且不绕过确认", async () => {
    const s = server({
      presets: [
        {
          id: "verify-ci",
          title: "托管仓：CI 核验与确定性合并",
          role_executor: { verifier: ["work-host.cli"], integrator: ["work-host.cli"] },
          note: "合并执行者的权限卡需开「替我拍板」，才能无人值守集成",
        },
      ],
    });
    const u = userEvent.setup();
    mount(s.impl, "/projects/p_work");
    const auto = within(await screen.findByRole("region", { name: "自动推进" }));

    await u.selectOptions(auto.getByRole("combobox", { name: "从预设填入" }), "verify-ci");
    expect(auto.getByText(/权限卡需开「替我拍板」/)).toBeInTheDocument();

    await u.click(auto.getByRole("button", { name: "填入为待确认草案" }));

    // 必须走 PUT /v1/projects/{id}/automation-draft，不能直接写 /settings/projects/{id}/automation
    await waitFor(() => expect(s.calls.some((c) => c.method === "PUT" && c.path === "/v1/projects/p_work/automation-draft")).toBe(true));
    expect(s.calls.some((c) => c.method === "PUT" && c.path === "/v1/settings/projects/p_work/automation")).toBe(false);
    const propose = s.calls.find((c) => c.method === "PUT" && c.path === "/v1/projects/p_work/automation-draft")!;
    expect(propose.body.role_executor).toMatchObject({ reviewer: "work-host.cli", verifier: "work-host.cli", integrator: "work-host.cli" });
    expect(propose.body.reason).toContain("托管仓：CI 核验与确定性合并");

    // 草案已出现，需本人点「确认生效」才会写设置
    expect(await auto.findByRole("note", { name: "有一份草案等你确认" })).toBeInTheDocument();
    await u.click(auto.getByRole("button", { name: "确认生效" }));
    await waitFor(() => expect(s.calls.some((c) => c.method === "PUT" && c.path === "/v1/settings/projects/p_work/automation")).toBe(true));
    const confirm = s.calls.find((c) => c.method === "PUT" && c.path === "/v1/settings/projects/p_work/automation")!;
    expect(confirm.body.draft).toBe("drf_preset");
  });
});
