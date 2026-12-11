import { withSession } from "../../app/test-session";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { ASK_CLASS } from "../../app/ids";
import { feature } from "./index";

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const ROWS = ASK_CLASS.slice(5);
const ROUTINE = new Set(["owner.accept.review", "owner.close", "push_branch", "merge_own", "deploy", "release", "notify_external", "config_change"]);
const presets = {
  ask_me: Object.fromEntries(ROWS.map((r) => [r, "owner"])),
  routine: Object.fromEntries(ROWS.map((r) => [r, ROUTINE.has(r) ? "auto" : "owner"])),
  full: Object.fromEntries(ROWS.map((r) => [r, ["owner.scope", "owner.tradeoff", "merge_external", "delete_data", "spend"].includes(r) ? "owner" : "auto"])),
};

function server() {
  let doc = { preset: "routine", rows: { merge_own: "owner" } as Record<string, string>, supplement: "评审任务书必读 AGENTS.md", policy_version: 41 };
  const puts: any[] = [];
  const view = () => ({
    ...doc,
    presets,
    card_closed_agents: ["agt_x"],
    table: ROWS.map((r) => {
      const value = doc.rows[r] ?? (presets as any)[doc.preset][r];
      return { row: r, group: r.startsWith("owner.") ? "decision" : "effect", preset_value: (presets as any)[doc.preset][r], value,
        source: r in doc.rows ? "override" : "preset", card_closed_agents: value === "auto" ? ["agt_x"] : [], project_overrides: r === "deploy" ? 2 : 0 };
    }),
  });
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    if (url === "/v1/settings/autonomy" && method === "GET") return json(200, view());
    if (url === "/v1/settings/autonomy" && method === "PUT") {
      const body = JSON.parse(init.body as string);
      puts.push(body);
      doc = { preset: body.preset, rows: body.rows, supplement: body.supplement, policy_version: doc.policy_version + 1 };
      return json(200, { policy_version: doc.policy_version });
    }
    if (url.startsWith("/v1/projects")) return json(200, { projects: [] });
    return json(404, { code: "not_found", why: url, next: "" });
  }) as typeof fetch;
  return { impl, puts };
}

function open(impl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={["/settings/autonomy"]}>
      <App features={[feature]} fetchImpl={withSession(impl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => sessionStorage.clear());

describe("设置 › 自治约定", () => {
  it("预设、替我拍板 6 行、对外效果 10 行与补充说明；每行写明来源、被权限卡收紧的 Agent 与单独设置的项目", async () => {
    open(server().impl);
    expect(await screen.findByRole("button", { name: "常规自动", pressed: true })).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "替我拍板" })).getAllByRole("listitem")).toHaveLength(6);
    expect(within(screen.getByRole("region", { name: "对外效果" })).getAllByRole("listitem")).toHaveLength(10);
    const merge = within(screen.getByTestId("autonomy-merge_own"));
    expect(merge.getByText("合入自己的改动")).toBeInTheDocument();
    expect(merge.getByRole("button", { name: "本人定", pressed: true })).toBeInTheDocument();
    expect(merge.getByText(/已单独设置/)).toBeInTheDocument();
    const deploy = within(screen.getByTestId("autonomy-deploy"));
    expect(deploy.getByText(/来自预设/)).toBeInTheDocument();
    expect(deploy.getByText(/对这些 Agent 生效为本人定：agt_x/)).toBeInTheDocument();
    expect(deploy.getByRole("link", { name: "2 个项目单独设置" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "补充说明" })).toHaveValue("评审任务书必读 AGENTS.md");
    expect(screen.getByRole("status")).toHaveTextContent("没有改动");
    expect(screen.queryByText(/merge_own|owner\.close|routine/)).toBeNull();
  });

  it("改动先是草稿：显示几行会变，保存才发出；切预设列出会改的行；恢复预设去掉单独设置", async () => {
    const s = server();
    open(s.impl);
    const close = within(await screen.findByTestId("autonomy-owner.close"));
    await userEvent.click(close.getByRole("button", { name: "本人定" }));
    expect(screen.getByRole("status")).toHaveTextContent("有 1 行会变");
    expect(s.puts).toHaveLength(0);
    expect(screen.getByTestId("preset-diff-ask_me")).toHaveTextContent(/切换预设会改：.*接手他人新开或更新的 PR 评审/);
    await userEvent.click(within(screen.getByTestId("autonomy-merge_own")).getByRole("button", { name: "恢复预设" }));
    expect(screen.getByRole("status")).toHaveTextContent("有 2 行会变");
    await userEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(s.puts.at(-1)).toEqual({ preset: "routine", rows: { "owner.close": "owner" }, supplement: "评审任务书必读 AGENTS.md", version: 41 }));
    expect(await screen.findByText("已保存，策略版本 42")).toBeInTheDocument();
    expect(within(screen.getByTestId("autonomy-merge_own")).getByRole("button", { name: "自动", pressed: true })).toBeInTheDocument();
  });

  it("草稿里改成自动的行（单行或切预设）当场提示被权限卡收紧的 Agent，不等保存", async () => {
    open(server().impl);
    const merge = within(await screen.findByTestId("autonomy-merge_own"));
    expect(merge.queryByText(/对这些 Agent 生效为本人定/)).toBeNull();
    await userEvent.click(merge.getByRole("button", { name: "自动" }));
    expect(merge.getByText(/对这些 Agent 生效为本人定：agt_x/)).toBeInTheDocument();
    const scope = within(screen.getByTestId("autonomy-owner.scope"));
    expect(scope.queryByText(/对这些 Agent 生效为本人定/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "全自动" }));
    expect(within(screen.getByTestId("autonomy-owner.accept.result")).getByText(/对这些 Agent 生效为本人定：agt_x/)).toBeInTheDocument();
    expect(scope.queryByText(/对这些 Agent 生效为本人定/)).toBeNull();
  });

  it("补充说明超长不发出", async () => {
    const s = server();
    open(s.impl);
    const box = await screen.findByRole("textbox", { name: "补充说明" });
    await userEvent.clear(box);
    await userEvent.click(box);
    await userEvent.paste("长".repeat(4001));
    expect(screen.getByRole("alert")).toHaveTextContent("补充说明最多 4000 个字");
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
    expect(s.puts).toHaveLength(0);
  });
});
