import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { CappedList, Clamp, LongText } from "./feedback";
import { StatusIcon, statusOf } from "./StatusIcon";

// 共用的长内容件（docs/web-ui.md §6.6）：超过行数才给开关、开关可来回切；条数上限；状态图标的合成与读屏名字。
// jsdom 不排版：用 scrollHeight 模拟内容高度（行高按回退值 23px 算）。
let height = 0;
beforeAll(() => {
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", { configurable: true, get() { return (this as HTMLElement).classList.contains("clamp-body") ? height : 0; } });
});
afterAll(() => {
  delete (HTMLElement.prototype as { scrollHeight?: number }).scrollHeight; // 退回 Element.prototype 上的原值
});
afterEach(() => {
  height = 0;
});

describe("Clamp / LongText", () => {
  it("没超过行数：原样显示，没有开关", () => {
    height = 23 * 3;
    render(<Clamp lines={3}>短</Clamp>);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("超过行数：收起并给「展开全文」，点了展开、再点收起", async () => {
    height = 23 * 20;
    const { container } = render(<LongText source={"很长的回报\n\n第二段"} lines={4} />);
    const clamp = container.querySelector(".clamp")!;
    expect(clamp).toHaveAttribute("data-clamped", "true");
    expect(clamp).toHaveStyle({ "--clamp-h": "92px" });
    await userEvent.click(screen.getByRole("button", { name: "展开全文" }));
    expect(clamp).not.toHaveAttribute("data-clamped");
    expect(screen.getByRole("button", { name: "收起" })).toHaveAttribute("aria-expanded", "true");
  });

  it("4 行以上的块只多出一行不收（不值得多点一下）；1 行摘要多出就收，开关在同一行", () => {
    height = 23 * 5;
    const { unmount } = render(<Clamp lines={4}>x</Clamp>);
    expect(screen.queryByRole("button")).toBeNull();
    unmount();
    height = 23 * 2;
    const { container } = render(<Clamp lines={1} more="看全文">x</Clamp>);
    expect(container.querySelector(".clamp")).toHaveAttribute("data-lines", "1");
    expect(screen.getByRole("button", { name: "看全文" })).toBeInTheDocument();
  });
});

describe("CappedList", () => {
  const items = ["a", "b", "c", "d", "e", "f", "g"];
  it("先列前 limit 条，「还有 n 条」展开全部，可再收起", async () => {
    render(<CappedList label="列表" items={items} limit={3} render={(x) => <li key={x}>{x}</li>} />);
    const list = screen.getByRole("list", { name: "列表" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);
    await userEvent.click(screen.getByRole("button", { name: "还有 4 条" }));
    expect(within(list).getAllByRole("listitem")).toHaveLength(7);
    await userEvent.click(screen.getByRole("button", { name: "收起" }));
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);
  });

  it("只多一条时直接全列，不为一条放开关", () => {
    render(<CappedList label="列表" items={items.slice(0, 4)} limit={3} render={(x) => <li key={x}>{x}</li>} />);
    expect(screen.getAllByRole("listitem")).toHaveLength(4);
    expect(screen.queryByRole("button")).toBeNull();
  });
});

describe("状态图标", () => {
  it("合成：结束与建议看阶段；其余卡住 > 等你决定 > 待验收 > 在跑 > 等待 > 进行中", () => {
    expect(statusOf("done", { stuck: true, running: true })).toBe("done");
    expect(statusOf("proposed", { running: true })).toBe("proposed");
    expect(statusOf("needs_input", { stuck: true })).toBe("stuck");
    expect(statusOf("needs_input", { running: true })).toBe("needs_input");
    expect(statusOf("open", { review: true, running: true })).toBe("review");
    expect(statusOf("waiting", { running: true })).toBe("running");
    expect(statusOf("waiting")).toBe("waiting");
    expect(statusOf("open")).toBe("open");
  });

  it("带中文状态名（读屏与悬停）；label 为假时只画图", () => {
    const { container } = render(<><StatusIcon status="stuck" /><StatusIcon status="running" label={false} /></>);
    expect(screen.getByRole("img", { name: "卡住了" })).toHaveAttribute("data-status", "stuck");
    expect(container.querySelector('[data-status="running"]')).toHaveAttribute("aria-hidden", "true");
  });
});
