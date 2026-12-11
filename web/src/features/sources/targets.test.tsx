import { withSession } from "../../app/test-session";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { SessionProvider } from "../../app/session";
import { feature } from "./index";
import { Targets } from "./Targets";

// 测试边界替身：按 GET /sources/{id}/targets 与 POST …/targets/{target}/restore|exclude 的契约应答（附录 B.2，W29）。
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const CHAT = { id: "src_chat", name: "群聊", type: "pull", enabled: true, sender: { trust: "verified", hint: { zh: "open_id", en: "open_id" } } };

function backend() {
  type T = { source: string; target: string; state: string; status?: string; code?: string; fails?: number; since?: string; probe_after?: string; updated_at?: string };
  let targets: T[] = [
    { source: "src_chat", target: "oc_ok", state: "ok", status: "ok", updated_at: "2026-12-01T00:00:00Z" },
    { source: "src_chat", target: "oc_bad", state: "failing", status: "transient", code: "PAGE_NOT_READY", fails: 2 },
    { source: "src_chat", target: "oc_gone", state: "quarantined", status: "transient", code: "PAGE_NOT_READY", fails: 3, since: "2026-12-01T00:00:00Z", probe_after: "2026-12-02T00:00:00Z" },
    { source: "src_chat", target: "oc_old", state: "quarantined", status: "gone", since: "2026-11-01T00:00:00Z", probe_after: "2026-12-02T00:00:00Z" },
  ];
  const posts: string[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const u = new URL(url, "http://x");
    if (u.pathname === "/v1/sources") return json(200, { sources: [CHAT] });
    if (u.pathname === "/v1/health") return json(200, { signals: [] });
    if (u.pathname === "/v1/settings/allowlists") return json(200, { version: 1, forward_allowlist: {}, channel_answerers: {} });
    if (u.pathname === "/v1/sources/src_chat/targets") return json(200, { targets });
    const m = u.pathname.match(/^\/v1\/sources\/src_chat\/targets\/([^/]+)\/(restore|exclude)$/);
    if (m && method === "POST") {
      posts.push(m[2] + " " + m[1]);
      targets = m[2] === "restore"
        ? targets.map((t) => (t.target === m[1] ? { ...t, state: "ok", fails: 0 } : t))
        : targets.filter((t) => t.target !== m[1]);
      return json(200, {});
    }
    if (u.pathname.endsWith("/events")) return json(200, { events: [] });
    if (u.pathname.endsWith("/rejects")) return json(200, { rejects: [] });
    return json(200, {});
  }) as unknown as typeof fetch;
  return { impl, posts };
}

beforeEach(() => sessionStorage.clear());

describe("来源 › 子目标（W29）", () => {
  it("列出子目标的状态；隔离的可取消隔离或两步确认后永久排除，以服务端回读为准", async () => {
    const b = backend();
    sessionStorage.setItem("apa.csrf", "tok-1");
    render(
      <MemoryRouter initialEntries={["/sources?open=src_chat"]}>
        <App features={[feature]} fetchImpl={withSession(b.impl)} />
      </MemoryRouter>,
    );
    const sec = within(await screen.findByRole("region", { name: "子目标" }));
    expect(sec.getByText("oc_ok").closest("li")).toHaveTextContent("正常");
    expect(sec.getByText("oc_bad").closest("li")).toHaveTextContent("连续 2 次读不到");
    const gone = within(sec.getByText("oc_gone").closest("li")!);
    expect(gone.getByText(/已隔离/)).toBeInTheDocument();
    expect(gone.getByText(/PAGE_NOT_READY/)).toBeInTheDocument();
    expect(within(sec.getByText("oc_ok").closest("li")!).queryByRole("button")).toBeNull();

    await userEvent.click(gone.getByRole("button", { name: "取消隔离" }));
    expect(await sec.findByText("oc_gone").then((el) => el.closest("li"))).toHaveTextContent("正常");

    const old = within(sec.getByText("oc_old").closest("li")!);
    await userEvent.click(old.getByRole("button", { name: "永久排除" }));
    expect(b.posts).toEqual(["restore oc_gone"]); // 第一下只展开确认
    await userEvent.click(within(sec.getByText("oc_old").closest("li")!).getByRole("button", { name: "永久排除" }));
    expect(await screen.findByRole("region", { name: "子目标" })).not.toHaveTextContent("oc_old");
    expect(b.posts).toEqual(["restore oc_gone", "exclude oc_old"]);
  });
});

describe("来源 › 子目标：切换来源（W29）", () => {
  it("换了来源，上一个来源的子目标与展开的确认立刻不显示；上一个来源迟到的应答不覆盖", async () => {
    sessionStorage.setItem("apa.csrf", "tok-1");
    let releaseA: (() => void) | undefined;
    let releaseB: (() => void) | undefined;
    const row = (source: string, target: string) => ({ source, target, state: "quarantined", status: "gone", since: "2026-12-01T00:00:00Z", probe_after: "2026-12-02T00:00:00Z" });
    let firstA = true;
    const f = (async (url: string) => {
      if (url === "/v1/projects") return json(200, { projects: [] });
      if (url === "/v1/sources/src_a/targets") {
        if (firstA) return (firstA = false), json(200, { targets: [row("src_a", "oc_a")] });
        return new Promise<Response>((r) => (releaseA = () => r(json(200, { targets: [row("src_a", "oc_late")] }))));
      }
      if (url === "/v1/sources/src_b/targets") return new Promise<Response>((r) => (releaseB = () => r(json(200, { targets: [row("src_b", "oc_b")] }))));
      return json(200, {});
    }) as unknown as typeof fetch;
    const view = (source: string) => <SessionProvider fetchImpl={withSession(f)}><Targets source={source} /></SessionProvider>;
    const { rerender } = render(view("src_a"));
    const a = within(await screen.findByRole("region", { name: "子目标" }));
    await userEvent.click(a.getByRole("button", { name: "永久排除" }));
    expect(screen.getByText(/oc_a/)).toBeInTheDocument();

    rerender(view("src_b"));
    expect(screen.queryByText("oc_a")).toBeNull();
    expect(screen.queryByRole("region", { name: "子目标" })).toBeNull();
    releaseB?.();
    expect(await screen.findByText("oc_b")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "永久排除" })).toHaveLength(1); // the confirmation of src_a is not open on src_b

    rerender(view("src_a"));
    rerender(view("src_b"));
    releaseA?.();
    releaseB?.();
    expect(await screen.findByText("oc_b")).toBeInTheDocument();
    expect(screen.queryByText("oc_late")).toBeNull();
  });
});
