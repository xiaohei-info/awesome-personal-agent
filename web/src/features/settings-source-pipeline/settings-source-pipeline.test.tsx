import { withSession } from "../../app/test-session";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "../../app/App";
import { feature } from "./index";

// 卡片即改即存（界面设计 §6.1）：开关当场存，文字离开输入框时存。blur 让焦点离开输入框，再等这一轮存完。
const blur = async () => {
  act(() => (document.activeElement as HTMLElement | null)?.blur?.());
  await act(() => new Promise((r) => setTimeout(r, 30)));
};
const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function server(sp: Record<string, unknown> = {}) {
  let version = 5;
  let doc: Record<string, unknown> = { version, source_pipeline: sp };
  let bands: { template: string; source?: string; low: number; high: number }[] = [];
  const puts: { url: string; body: any }[] = [];
  const impl = (async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    if (url === "/v1/projects") return json(200, { projects: [] });
    if (url === "/v1/executors?runner=daily_review") return json(200, { executors: [{ id: "ops", kind: "external-cli", harness: "hermes", label: "值班助手", agent: "Hermes" }], selected: { executor: "ops", source: "default" } });
    if (url === "/v1/packs/inbound-triage/prompts/daily-review") return json(200, { body: "内置回看说明" });
    if (url === "/v1/executors?runner=source_batch") {
      return json(200, {
        executors: [
          { id: "agent_main", kind: "external-cli", harness: "hermes", label: "小黑", agent: "Hermes" },
          { id: "ops", kind: "external-cli", harness: "hermes", label: "值班助手", agent: "Hermes" },
          { id: "nohead", kind: "external-cli", harness: "hermes", label: "没声明的助手", agent: "Hermes", reason: "没有已确认的无头运行声明，APA 不知道怎么拉起它" },
          { id: "far", kind: "remote-agent", host: "mbp", harness: "paseo", label: "笔记本上的助手", remote: true, reason: "不在 APA 主机上" },
        ],
        selected: { executor: "agent_main", source: "default" },
      });
    }
    if (url === "/v1/packs/inbound-triage/prompts/triage-screen") return json(200, { body: "题面", criteria: "内置判断标准\n" });
    if (url === "/v1/packs/inbound-triage/prompts/triage-urgent") return json(200, { body: "急件题面", criteria: "内置急件标准\n" });
    if (url === "/v1/packs/inbound-triage/prompts/source-batch") return json(200, { body: "内置批处理说明" });
    if (url === "/v1/settings/source-pipeline" && method === "GET") return json(200, doc);
    if (url === "/v1/settings/source-pipeline" && method === "PUT") {
      const body = JSON.parse(init.body as string);
      puts.push({ url, body });
      doc = { ...doc, ...body, version: ++version }; // PUT 只替换体里出现的段
      return json(200, doc);
    }
    if (url === "/v1/settings/judgment" && method === "GET") return json(200, { version, bands, shadow: [], spot_check: { per_brief: 5 } });
    if (url === "/v1/settings/judgment" && method === "PUT") {
      const body = JSON.parse(init.body as string);
      puts.push({ url, body });
      bands = body.bands;
      return json(200, { version: ++version, bands });
    }
    if (url === "/v1/sources") return json(200, { sources: [{ id: "src_0a1b", name: "工作邮箱" }] });
    if (url === "/v1/rules") return json(200, { rules: [{ key: "mine/source_rules/hot", mode: "observe" }] });
    if (url === "/v1/packs") {
      return json(200, {
        packs: [{ name: "mine", source_rules: [
          { id: "noise", match: { source: "src_0a1b", event_type: ["mail.received"] }, where: [{ field: "subject", op: "contains", value: "验证码" }], then: "ignore" },
          { id: "hot", match: { source_type: "chat" }, where: [{ field: "sender", op: "prefix", value: "告警" }], then: "alert" },
          { id: "at", match: { source_type: "chat", event_type: ["chat.mention"] }, then: "proposed", urgent: true, on_update: "attach" },
        ] }],
      });
    }
    if (url === "/v1/settings/policy") return json(404, { code: "not_found", why: "no policy in unit double" });
    return json(404, { code: "not_found", why: url });
  }) as unknown as typeof fetch;
  return { impl, puts };
}

function open(impl: typeof fetch) {
  sessionStorage.setItem("apa.csrf", "tok-1");
  return render(
    <MemoryRouter initialEntries={["/settings/source-pipeline"]}>
      <App features={[feature]} fetchImpl={withSession(impl)} />
    </MemoryRouter>,
  );
}

beforeEach(() => sessionStorage.clear());

describe("设置 › 来源处理", () => {
  it("按默认值渲染，不出现内核词或裸 id；改攒批条数、紧急开关和提示词按整段 PUT 保存", async () => {
    const s = server();
    open(s.impl);
    const main = await screen.findByRole("main");
    await screen.findByText("谁来处理");
    expect(main).not.toHaveTextContent(/source_pipeline|source_batch|triage-screen|triage-urgent|urgent_prompt|agent_main/);

    const sched = screen.getByRole("region", { name: "多久处理一次" });
    const batchInput = within(sched).getByLabelText(/攒够几条就处理/);
    await userEvent.clear(batchInput);
    await userEvent.type(batchInput, "5");
    await userEvent.click(within(sched).getByLabelText("开"));
    const threadInput = within(sched).getByLabelText(/同一会话的前几批/);
    expect(threadInput).toHaveValue(24);
    await userEvent.clear(threadInput);
    await userEvent.type(threadInput, "6");
    await blur();
    await waitFor(() =>
      expect(s.puts.at(-1)).toEqual({
        url: "/v1/settings/source-pipeline",
        body: { source_pipeline: { batch_size: 5, wait_minutes: 30, urgent_immediate: true, max_batch: 20, thread_window_minutes: 360 } },
      }),
    );

    await screen.findByDisplayValue("内置判断标准");
    const judgeCard = screen.getByRole("region", { name: "要不要处理：判断标准" });
    await userEvent.type(await screen.findByRole("textbox", { name: "要不要处理：判断标准" }), "  报销和合同都算紧急  ");
    await blur();
    await waitFor(() =>
      expect(s.puts.at(-1)?.body.source_pipeline.judge_prompt).toBe("内置判断标准  报销和合同都算紧急"),
    );
  });

  it("谁来处理：选执行者（不指定时跟随日常执行者），本机用不了的置灰并悬停写原因，不在本机的不进选择框、收在折叠分组里；选了就存 source_pipeline.executor", async () => {
    const s = server({ batch_size: 10 });
    open(s.impl);
    const card = await screen.findByRole("region", { name: "谁来处理" });
    const pick = await within(card).findByRole("combobox", { name: "处理的执行者" });
    const options = within(pick).getAllByRole("option");
    expect(options.map((o) => o.textContent)).toEqual(["跟随日常执行者（现在是 小黑）", "小黑", "值班助手", "没声明的助手 · 现在用不了"]);
    // 本机上现在用不了的置灰，悬停是接口给的原因；不在本机的不进选择框
    expect(options[3]).toBeDisabled();
    expect(options[3]).toHaveAttribute("title", "没有已确认的无头运行声明，APA 不知道怎么拉起它");
    const away = within(card).getByText("在其他机器上，只能用于委派和定时任务").closest("details")!;
    expect(away).not.toHaveAttribute("open");
    expect(within(away).getByText("笔记本上的助手 · 在 mbp 上")).toHaveAttribute("title", "不在 APA 主机上");
    await userEvent.selectOptions(pick, "ops");
    expect(within(card).getByRole("link", { name: "去看这个执行者" })).toHaveAttribute("href", "/executors/ops");
    await waitFor(() => expect(s.puts.at(-1)?.body).toEqual({ source_pipeline: { batch_size: 10, executor: "ops" } }));
  });

  it("每日回看：开关、开始时刻、每批条数与执行者只存 daily_review 段，来源处理的设置不动", async () => {
    const s = server({ batch_size: 10 });
    open(s.impl);
    const card = await screen.findByRole("region", { name: "什么时候回看" });
    const at = within(card).getByLabelText("每天几点开始");
    expect(at).toHaveValue("05:00");
    await userEvent.click(within(card).getByLabelText("暂停（对话先留着）"));
    await userEvent.clear(at);
    await userEvent.type(at, "06:30");
    await blur();
    await waitFor(() => expect(s.puts.at(-1)?.body).toEqual({ daily_review: { paused: true, at: "06:30", max_batch: 20 } }));
    const who = await screen.findByRole("region", { name: "谁来回看" });
    await userEvent.selectOptions(await within(who).findByRole("combobox"), "ops");
    await waitFor(() => expect(s.puts.at(-1)?.body).toEqual({ daily_review: { paused: true, at: "06:30", max_batch: 20, executor: "ops" } }));
    expect(await screen.findByDisplayValue("内置回看说明")).toBeInTheDocument();
  });

  it("本人身份单独保存，不混进判断标准", async () => {
    const s = server();
    open(s.impl);
    const card = await screen.findByRole("region", { name: "本人身份" });
    await userEvent.type(within(card).getByRole("textbox", { name: "本人身份" }), "  昵称阿江  ");
    await blur();
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline.owner_identity).toBe("昵称阿江"));
    expect(s.puts.at(-1)?.body.source_pipeline.judge_prompt).toBeUndefined();
  });

  it("提示词框填着生效的全文，写明跟随内置还是自定义；自定义时「恢复跟随内置」当场存空串，保存与内置相同的内容按没改过存", async () => {
    const s = server({ batch_prompt: "我的说明" });
    open(s.impl);
    expect(await screen.findByRole("textbox", { name: "要不要处理：判断标准" })).toHaveValue("内置判断标准");
    const judge = within(screen.getByRole("region", { name: "要不要处理：判断标准" }));
    expect(judge.getByText(/当前：跟随内置/)).toBeInTheDocument();
    expect(judge.queryByRole("button", { name: /恢复/ })).toBeNull();
    const box = await screen.findByRole("textbox", { name: "给处理 Agent 的说明" });
    const batch = within(screen.getByRole("region", { name: "给处理 Agent 的说明" }));
    expect(box).toHaveValue("我的说明");
    expect(batch.getByText(/当前：自定义/)).toBeInTheDocument();
    await userEvent.click(batch.getByRole("button", { name: "恢复跟随内置" }));
    expect(box).toHaveValue("内置批处理说明");
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline.batch_prompt).toBe(""));
    expect(s.puts).toHaveLength(1);
    expect(await batch.findByText(/当前：跟随内置/)).toBeInTheDocument();
    expect(box).toHaveValue("内置批处理说明");
  });

  it("急不急的判断标准单独一张卡：读内置全文，编辑只存 urgent_prompt，与内置一致存空串，自定义时可恢复跟随内置", async () => {
    const s = server();
    open(s.impl);
    const box = await screen.findByRole("textbox", { name: "急不急：判断标准" });
    expect(box).toHaveValue("内置急件标准");
    const card = within(screen.getByRole("region", { name: "急不急：判断标准" }));
    expect(card.getByText(/当前：跟随内置/)).toBeInTheDocument();

    await userEvent.type(box, "\n- 客户直接点名的");
    await blur();
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline.urgent_prompt).toBe("内置急件标准\n- 客户直接点名的"));
    expect(s.puts.at(-1)?.body.source_pipeline.judge_prompt).toBeUndefined();
    expect(await card.findByText(/当前：自定义/)).toBeInTheDocument();

    // 改回与内置一字不差：按没改过存空串。
    await userEvent.clear(box);
    await userEvent.type(box, "内置急件标准");
    await blur();
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline.urgent_prompt).toBe(""));
    expect(await card.findByText(/当前：跟随内置/)).toBeInTheDocument();
  });

  it("急不急的判断标准已自定义时，「恢复跟随内置」当场存空串，不动第一题的判断标准", async () => {
    const s = server({ urgent_prompt: "我的急件标准", judge_prompt: "我的判断标准" });
    open(s.impl);
    const box = await screen.findByRole("textbox", { name: "急不急：判断标准" });
    expect(box).toHaveValue("我的急件标准");
    const card = within(screen.getByRole("region", { name: "急不急：判断标准" }));
    expect(card.getByText(/当前：自定义/)).toBeInTheDocument();
    await userEvent.click(card.getByRole("button", { name: "恢复跟随内置" }));
    expect(box).toHaveValue("内置急件标准");
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline).toMatchObject({ urgent_prompt: "", judge_prompt: "我的判断标准" }));
    expect(s.puts).toHaveLength(1);
  });

  it("存的说明与内置正文一字不差也算自定义，「恢复跟随内置」照样清空", async () => {
    const s = server({ batch_prompt: "内置批处理说明" });
    open(s.impl);
    await screen.findByRole("textbox", { name: "给处理 Agent 的说明" });
    await userEvent.click(within(screen.getByRole("region", { name: "给处理 Agent 的说明" })).getByRole("button", { name: "恢复跟随内置" }));
    await waitFor(() => expect(s.puts.at(-1)?.body.source_pipeline.batch_prompt).toBe(""));
  });

  it("高级项：重试次数、每日上限与拿不准的范围各自校验与保存", async () => {
    const s = server({ batch_size: 10 });
    open(s.impl);
    await screen.findByText("高级");
    await userEvent.click(screen.getByText("高级"));

    const retryCard = screen.getByRole("region", { name: "重试与每日上限" });
    const retries = within(retryCard).getByLabelText(/失败后最多重试/);
    await userEvent.clear(retries);
    await userEvent.type(retries, "4");
    const daily = within(retryCard).getByLabelText(/每天最多处理/);
    await userEvent.clear(daily);
    await userEvent.type(daily, "15");
    await blur();
    await waitFor(() =>
      expect(s.puts.at(-1)?.body.source_pipeline).toMatchObject({ max_retries: 4, daily_batch_limit: 15 }),
    );

    const bandCard = screen.getByRole("region", { name: "要不要处理：拿不准的范围" });
    const lo = within(bandCard).getByLabelText("下限");
    await userEvent.clear(lo);
    await userEvent.type(lo, "0.2");
    await blur();
    await waitFor(() =>
      expect(s.puts.at(-1)).toEqual({
        url: "/v1/settings/judgment",
        body: { bands: [{ template: "triage-screen", low: 0.2, high: 0.55 }] },
      }),
    );
    // 急不急一题默认放行上限 0.55，单独保存，不盖掉另一题刚存的值。
    const urgent = screen.getByRole("region", { name: "急不急：拿不准的范围" });
    const hi = within(urgent).getByLabelText("上限");
    expect(hi).toHaveValue(0.55);
    await userEvent.clear(hi);
    await userEvent.type(hi, "0.9");
    await blur();
    await waitFor(() =>
      expect(s.puts.at(-1)?.body.bands).toEqual([
        { template: "triage-screen", low: 0.2, high: 0.55 },
        { template: "triage-urgent", low: 0.2, high: 0.9 },
      ]),
    );
  });

  it("越界数字被前端直接挡下，不发请求", async () => {
    const s = server();
    open(s.impl);
    const sched = await screen.findByRole("region", { name: "多久处理一次" });
    const batchInput = within(sched).getByLabelText(/攒够几条就处理/);
    await userEvent.clear(batchInput);
    await userEvent.type(batchInput, "500");
    await blur();
    expect(await within(sched).findByText(/没保存：.*1 到 100/)).toBeInTheDocument();
    expect(s.puts).toHaveLength(0);
  });

  it("只读列出当前生效的来源规则：来源名、条件与出口用产品语言，id 与原始写法只在高级里", async () => {
    open(server().impl);
    const box = await screen.findByRole("region", { name: "当前生效的来源规则" });
    const table = await within(box).findByRole("table");
    await waitFor(() => expect(table).toHaveTextContent("工作邮箱"));
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows[0]).toHaveTextContent("新邮件；且 标题包含「验证码」");
    expect(rows[0]).toHaveTextContent("不用看");
    expect(rows[1]).toHaveTextContent("即时消息");
    expect(rows[1]).toHaveTextContent("发件人开头是「告警」");
    expect(rows[1]).toHaveTextContent("观察中，还不会真的提醒");
    expect(rows[2]).toHaveTextContent("直接 @ 你或你的 Agent 的消息");
    expect(rows[2]).toHaveTextContent("直接进处理队列");
    expect(rows[2]).toHaveTextContent("按急件进队列，不问模型");
    expect(rows[1]).not.toHaveTextContent("按急件进队列");
    expect(table).not.toHaveTextContent(/src_0a1b|source_rules|mine\/|mail\.received/);
    expect(box.querySelector("details")).toHaveTextContent("mine/noise");
  });
});
