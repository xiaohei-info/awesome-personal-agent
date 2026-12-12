import { withSession } from "../../app/test-session";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 测试边界替身：按 GET /v1/instances、GET /v1/packs、GET /v1/items?kind=interest、GET /v1/items?kind=brief&phase=done&origin_source=…、
// POST /v1/instances 与 GET /v1/executors 的契约应答（§7.3，W30）。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const interests = [
  { id: "itm_i1", kind: "interest", title: "Kids football club", phase: "open", spec: { focus: "fixtures", expires_at: "2030-01-15T08:00:00Z" } },
  { id: "itm_i2", kind: "interest", title: "Rust", phase: "proposed" },
];
const editions = [{ id: "itm_e1", kind: "brief", phase: "done", updated_at: "2030-01-02T08:10:00Z", origin: { source: "instance:ins_f" },
  spec: { batch: ["itm_i1"], checked: ["itm_i1"], sections: [{ interest: "itm_i1", title: "Spring fixtures out", body: "- First match on 3 March", sources: ["https://club.example.org/fixtures", "http://[bad"] }] } }];

function server(on: boolean, posts: unknown[]) {
  return (async (url: string, init?: RequestInit) => {
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/instances" && init?.method === "POST") {
      const b = JSON.parse(init.body as string);
      posts.push(b);
      return json(201, { id: "ins_f", pack: b.pack, params: b.params, enabled: true });
    }
    if (url === "/v1/instances") return json(200, { instances: on || posts.length ? [{ id: "ins_f", pack: "feed", params: { schedule: "0 8 * * *" }, enabled: true }] : [], agent_ready: true });
    if (url === "/v1/packs") return json(200, { packs: [{ name: "feed", instance_params: {}, default_instruction: "Write short articles." }] });
    if (url === "/v1/items?kind=interest") return json(200, { items: interests });
    if (url === `/v1/items?kind=brief&phase=done&origin_source=${encodeURIComponent("instance:ins_f")}`) return json(200, { items: editions });
    if (url.startsWith("/v1/executors?")) return json(200, { executors: [{ id: "hermes-research", kind: "external-cli", harness: "hermes-research", label: "Research" }], selected: { executor: "hermes-research", source: "default" } });
    if (url.startsWith("/v1/agents/")) return json(200, { card: { groups: {}, tool: "read" } });
    return json(404, { code: "not_found", why: "no such route", next: "" });
  }) as unknown as typeof fetch;
}

function mount(f: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(<MemoryRouter initialEntries={["/feed"]}><App features={[feature]} fetchImpl={withSession(f)} /></MemoryRouter>);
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
});
