import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { policyServer } from "../../app/test-policy-server";
import { feature } from "./index";

// 测试边界替身：按 GET /v1/instances、GET /v1/packs、GET /v1/items?kind=interest、GET /v1/items?kind=brief&phase=done&origin_source=…、
// POST /v1/instances、GET /v1/executors、GET/PUT /v1/settings/interests 与 GET /v1/settings/source-pipeline 的契约应答（§7.3，W30）。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const interests = [
  { id: "itm_i1", kind: "interest", title: "Kids football club", phase: "open", spec: { focus: "fixtures", expires_at: "2030-01-15T08:00:00Z" } },
  { id: "itm_i2", kind: "interest", title: "Rust", phase: "proposed" },
];
const editions = [{ id: "itm_e1", kind: "brief", phase: "done", updated_at: "2030-01-02T08:10:00Z", origin: { source: "instance:ins_f" },
  spec: { batch: ["itm_i1"], checked: ["itm_i1"], sections: [{ interest: "itm_i1", title: "Spring fixtures out", body: "- First match on 3 March", sources: ["https://club.example.org/fixtures", "http://[bad"] }] } }];

function server(on: boolean, posts: unknown[], puts: unknown[] = [], policy?: typeof fetch, failPut = false, patches: unknown[] = [], failPatch = false, deleted = "") {
  let setting = { discover: true, blocked_topics: ["crypto"] };
  const live = interests.filter((i) => i.id !== deleted).map((i) => ({ ...i, spec: { ...i.spec } }));
  return (async (url: string, init?: RequestInit) => {
    const itemMatch = /^\/v1\/items\/([^/]+)(\/transition)?$/.exec(url);
    if (itemMatch && init?.method === "PATCH") {
      const id = decodeURIComponent(itemMatch[1]);
      const b = JSON.parse(init.body as string);
      patches.push({ id, ...b });
      if (failPatch) return json(409, { code: "version_conflict", why: "the interest changed", next: "reload" });
      const it = live.find((i) => i.id === id);
      if (it) it.spec = { ...it.spec, ...b.spec };
      return json(200, { item: it });
    }
    if (itemMatch?.[2] && init?.method === "POST") {
      const id = decodeURIComponent(itemMatch[1]);
      const b = JSON.parse(init.body as string);
      patches.push({ id, transition: b });
      const it = live.find((i) => i.id === id);
      if (it) it.phase = b.to;
      return json(200, { item: it });
    }
    if (url === "/v1/items?kind=interest") return json(200, { items: live });
    if (url === "/v1/settings/interests" && init?.method === "PUT") {
      const b = JSON.parse(init.body as string);
      puts.push(b);
      if (failPut) return json(409, { code: "version_conflict", why: "the policy changed", next: "reload" });
      setting = b.interests;
      return json(200, { version: 3, interests: setting });
    }
    if (url === "/v1/settings/interests") return json(200, { version: 2, interests: setting });
    if (url === "/v1/settings/source-pipeline") return json(200, { version: 2, source_pipeline: { executor: "triage-bot" } });
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/instances" && init?.method === "POST") {
      const b = JSON.parse(init.body as string);
      posts.push(b);
      return json(201, { id: "ins_f", pack: b.pack, params: b.params, enabled: true });
    }
    if (url === "/v1/instances") return json(200, { instances: on || posts.length ? [{ id: "ins_f", pack: "feed", params: { schedule: "0 8 * * *" }, enabled: true }] : [], agent_ready: true });
    if (url === "/v1/packs") return json(200, { packs: [{ name: "feed", instance_params: {}, default_instruction: "Write short articles." }] });
    if (url === `/v1/items?kind=brief&phase=done&origin_source=${encodeURIComponent("instance:ins_f")}`) return json(200, { items: editions });
    if (url.startsWith("/v1/executors?")) return json(200, { executors: [{ id: "hermes-research", kind: "external-cli", harness: "hermes-research", label: "Research" }], selected: { executor: "hermes-research", source: "default" } });
    if (url.startsWith("/v1/agents/")) return json(200, { card: { groups: {}, tool: "read" } });
    if (policy) return policy(url, init);
    return json(404, { code: "not_found", why: "no such route", next: "" });
  }) as unknown as typeof fetch;
}

function mount(f: typeof fetch, at = "/feed") {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={[at]}><App features={[feature]} fetchImpl={withSession(f)} /></MemoryRouter>);
}

beforeEach(() => sessionStorage.clear());

describe("资讯页", () => {
  it("没开启时给「开启资讯」与安全提示，开启即建每天 08:00 的 feed 日程", async () => {
    const posts: unknown[] = [];
    mount(server(false, posts));
    await userEvent.click(await screen.findByRole("button", { name: /开启资讯|Turn on the feed/ }));
    await waitFor(() => expect(posts).toEqual([{ pack: "feed", params: { schedule: "0 8 * * *" } }]));
  });

  it("开启后日程卡带执行者控件与安全提示，兴趣与文章（标题、正文、来源链接）都在本页", async () => {
    mount(server(true, []));
    expect(await screen.findByRole("note")).toHaveTextContent(/远端执行者|another machine/);
    expect(await screen.findByRole("article", { name: "Spring fixtures out" })).toHaveTextContent(/First match on 3 March/);
    expect(screen.getByRole("link", { name: "club.example.org" })).toHaveAttribute("href", "https://club.example.org/fixtures");
    expect(screen.getByRole("link", { name: "http://[bad" })).toBeInTheDocument(); // a link that does not parse is shown as written, not a crash
    expect(screen.getByRole("list", { name: /兴趣列表|Interests/ })).toHaveTextContent(/Kids football club/);
    expect(screen.getByRole("link", { name: /去建议页处理|Handle in Proposals/ })).toBeInTheDocument();
  });

  it("屏蔽话题在本页增删，PUT 整段 interests，发现开关原样带回；带空格的话题不被拆开", async () => {
    const puts: unknown[] = [];
    mount(server(true, [], puts));
    const box = await screen.findByRole("textbox", { name: /屏蔽话题|Blocked topics/ });
    expect(screen.getByRole("group", { name: /屏蔽话题|Blocked topics/ })).toHaveTextContent("crypto");
    await userEvent.type(box, "kids football{Enter}");
    await waitFor(() => expect(puts).toEqual([{ interests: { discover: true, blocked_topics: ["crypto", "kids football"] } }]), { timeout: 3000 });
  });

  it("发现开关与屏蔽话题是同一份 interests：先关发现再加话题，第二次 PUT 带着关掉的开关；写明由来源处理的执行者运行", async () => {
    const puts: unknown[] = [];
    mount(server(true, [], puts));
    const box = await screen.findByRole("checkbox", { name: /你关心的主题领域|topic areas you care about/ });
    expect(box).toBeChecked();
    expect(screen.getByRole("link", { name: /triage-bot/ })).toHaveAttribute("href", "/settings/source-pipeline");
    await userEvent.click(box);
    await waitFor(() => expect(puts).toEqual([{ interests: { discover: false, blocked_topics: ["crypto"] } }]));
    await userEvent.type(screen.getByRole("textbox", { name: /屏蔽话题|Blocked topics/ }), "kids football{Enter}");
    await waitFor(() => expect(puts[1]).toEqual({ interests: { discover: false, blocked_topics: ["crypto", "kids football"] } }), { timeout: 3000 });
    expect(screen.getByRole("checkbox", { name: /你关心的主题领域|topic areas you care about/ })).not.toBeChecked();
  });

  it("保存 interests 失败时显示没保存上，草稿里的开关与话题原样保留", async () => {
    const puts: unknown[] = [];
    mount(server(true, [], puts, undefined, true));
    const box = await screen.findByRole("checkbox", { name: /你关心的主题领域|topic areas you care about/ });
    await userEvent.type(screen.getByRole("textbox", { name: /屏蔽话题|Blocked topics/ }), "kids football{Enter}");
    await userEvent.click(box);
    await waitFor(() => expect(puts.length).toBeGreaterThan(0));
    const card = screen.getByRole("region", { name: /自动发现兴趣与屏蔽话题|Automatic discovery and blocked topics/ });
    await waitFor(() => expect(card.querySelector('[data-state="failed"]')).not.toBeNull(), { timeout: 3000 });
    expect(box).not.toBeChecked();
    expect(within(card).getByRole("group", { name: /屏蔽话题|Blocked topics/ })).toHaveTextContent(/crypto.*kids football/);
  });

  it("日程卡带结果与没出来两个单选；资讯通知只读显示当前选择并链到设置 › 提醒与推送", async () => {
    const p = policyServer({ instances: [{ id: "ins_f", pack: "feed", params: { schedule: "0 8 * * *" }, enabled: true }] });
    const { container } = mount(server(true, [], [], p.impl));
    await waitFor(() => expect(container.querySelector('[data-reminder="instance:ins_f"]')).not.toBeNull());
    expect(container.querySelector('[data-reminder="instance_failed:ins_f"]')).not.toBeNull();
    expect(container.querySelector('[data-reminder="feed_notice"]')).toBeNull(); // the only edit location is Settings › Reminders and push
    const line = await screen.findByLabelText(/资讯通知|Feed notices/);
    expect(line).toHaveAttribute("data-notice-choice", "off");
    expect(within(line).getByRole("link")).toHaveAttribute("href", "/settings/notify#reminder-feed_notice");
  });

  it("从提醒总览带着日程实例行的锚点进来时日程卡展开，直接进来时收着", async () => {
    const p = policyServer({ instances: [{ id: "ins_f", pack: "feed", params: { schedule: "0 8 * * *" }, enabled: true }] });
    for (const [at, open] of [["/feed#reminder-instance_failed:ins_f", true], ["/feed#reminder-instance:ins_f", true], ["/feed", false]] as const) {
      const { container, unmount } = mount(server(true, [], [], p.impl), at);
      await waitFor(() => expect(container.querySelector('[data-reminder="instance:ins_f"]')).not.toBeNull());
      expect(container.querySelector("details.panel")!.hasAttribute("open")).toBe(open);
      unmount();
    }
  });

  it("文章下的「少来这类」把反馈追加进该兴趣的 spec.avoid，保留已有内容；再试一次接着追加而不是覆盖", async () => {
    const patches: unknown[] = [];
    mount(server(true, [], [], undefined, false, patches));
    const article = await screen.findByRole("article", { name: "Spring fixtures out" });
    await userEvent.click(within(article).getByRole("button", { name: /少来这类|Less of this/ }));
    await userEvent.type(within(article).getByRole("textbox"), "too many schedule changes");
    await userEvent.click(within(article).getByRole("button", { name: /提交|Submit/ }));
    await waitFor(() => expect(patches).toEqual([{ id: "itm_i1", spec: { focus: "fixtures", expires_at: "2030-01-15T08:00:00Z", avoid: "too many schedule changes" } }]));

    // A second note appends after the first, not overwriting it.
    const article2 = await screen.findByRole("article", { name: "Spring fixtures out" });
    await userEvent.click(within(article2).getByRole("button", { name: /少来这类|Less of this/ }));
    await userEvent.type(within(article2).getByRole("textbox"), "second note");
    await userEvent.click(within(article2).getByRole("button", { name: /提交|Submit/ }));
    await waitFor(() => expect(patches[1]).toEqual({ id: "itm_i1", spec: { focus: "fixtures", expires_at: "2030-01-15T08:00:00Z", avoid: "too many schedule changes\nsecond note" } }));
  });

  it("「少来这类」提交失败时表单与已输入的内容保留，提交成功后才关闭并清空", async () => {
    const patches: unknown[] = [];
    mount(server(true, [], [], undefined, false, patches, true));
    const article = await screen.findByRole("article", { name: "Spring fixtures out" });
    await userEvent.click(within(article).getByRole("button", { name: /少来这类|Less of this/ }));
    await userEvent.type(within(article).getByRole("textbox"), "keep my words");
    await userEvent.click(within(article).getByRole("button", { name: /提交|Submit/ }));
    await waitFor(() => expect(patches).toHaveLength(1));
    const form = await screen.findByRole("form", { name: /少来这类|Less of this/ });
    expect(within(form).getByRole("textbox")).toHaveValue("keep my words");
    expect(within(form).getByRole("button", { name: /提交|Submit/ })).toBeEnabled();
  });

  it("对应的兴趣已被删除时，只隐藏依赖兴趣的两项，仍可去讨论", async () => {
    mount(server(true, [], [], undefined, false, [], false, "itm_i1"));
    const article = await screen.findByRole("article", { name: "Spring fixtures out" });
    expect(within(article).queryByRole("button", { name: /少来这类|Less of this/ })).toBeNull();
    expect(within(article).queryByRole("button", { name: /停止这个兴趣|Stop this interest/ })).toBeNull();
    expect(within(article).getByRole("link", { name: /去讨论|Go to discussion/ })).toHaveAttribute("href", "/items/itm_e1#discussion");
  });

  it("文章下的「停止这个兴趣」把该兴趣转为 dropped；已停止的不再显示这个按钮", async () => {
    const patches: unknown[] = [];
    mount(server(true, [], [], undefined, false, patches));
    const article = await screen.findByRole("article", { name: "Spring fixtures out" });
    await userEvent.click(within(article).getByRole("button", { name: /停止这个兴趣|Stop this interest/ }));
    await waitFor(() => expect(patches).toEqual([{ id: "itm_i1", transition: { to: "dropped", reason: "feedback: stop following" } }]));
    const after = await screen.findByRole("article", { name: "Spring fixtures out" });
    expect(within(after).queryByRole("button", { name: /停止这个兴趣|Stop this interest/ })).toBeNull();
  });

  it("文章下的「去讨论」链到该期刊事项的讨论视图", async () => {
    mount(server(true, []));
    const article = await screen.findByRole("article", { name: "Spring fixtures out" });
    expect(within(article).getByRole("link", { name: /去讨论|Go to discussion/ })).toHaveAttribute("href", "/items/itm_e1#discussion");
  });
});
