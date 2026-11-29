import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { Markdown, MarkdownInline } from "./Markdown";
import css from "../styles.css?raw";

// 全站正文渲染（app/ui/Markdown.tsx）的契约：不执行 HTML、链接按规则放行、行内去掉块级标记、长内容不撑破布局。
const LONG = "a".repeat(400);
const inRouter = (node: React.ReactNode) => render(<MemoryRouter>{node}</MemoryRouter>);

describe("Markdown", () => {
  it("HTML 与脚本只显示为文本，不执行、不建元素", () => {
    const { container } = inRouter(<Markdown source={'<script>window.__md = 1</script>\n\n<img src="x" onerror="window.__md = 2">'} />);
    expect(container.querySelector("script, img")).toBeNull();
    expect(container).toHaveTextContent("<script>window.__md = 1</script>");
    expect((window as { __md?: number }).__md).toBeUndefined();
  });

  it("外链新窗口打开带 noopener；本站地址走站内路由；其余协议只显示文字", () => {
    inRouter(<Markdown source="[外](https://example.com) [站内](/items/itm_1) [坏](javascript:alert(1)) [数据](data:text/html,x)" />);
    expect(screen.getByRole("link", { name: "外" })).toHaveAttribute("target", "_blank");
    expect(screen.getByRole("link", { name: "外" })).toHaveAttribute("rel", expect.stringContaining("noopener"));
    expect(screen.getByRole("link", { name: "站内" })).toHaveAttribute("href", "/items/itm_1");
    expect(screen.getByRole("link", { name: "站内" })).not.toHaveAttribute("target");
    expect(screen.queryByRole("link", { name: /坏|数据/ })).toBeNull();
    expect(screen.getByText(/坏 数据/)).toBeInTheDocument();
  });

  it("不在路由里时本站地址退回普通链接", () => {
    render(<Markdown source="[站内](/items/itm_1)" />);
    expect(screen.getByRole("link", { name: "站内" })).toHaveAttribute("href", "/items/itm_1");
  });

  it("标题、列表、引用、代码块、表格按结构渲染；表格包一层可横向滚动的框", () => {
    const { container } = inRouter(<Markdown source={"## 标题\n- 一\n- 二\n\n> 引用\n\n```\ncode\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |"} />);
    expect(screen.getByRole("heading", { level: 2, name: "标题" })).toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(container.querySelector("blockquote")).toHaveTextContent("引用");
    expect(container.querySelector("pre code")).toHaveTextContent("code");
    expect(container.querySelector(".md-table > table")).not.toBeNull();
  });

  it("长无空格串留在正文容器里，样式让它就地折行，代码块与表格在自己的框里横向滚动", () => {
    const { container } = inRouter(<Markdown source={`${LONG}\n\n\`\`\`\n${LONG}\n\`\`\``} />);
    expect(container.querySelector(".markdown > p")).toHaveTextContent(LONG);
    // jsdom 不排版：检查样式表里的规则（真实浏览器里的宽度见截图核对）
    const rule = (sel: string) => new RegExp(`(^|\\n)${sel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\{([^}]*)\\}`).exec(css)?.[2] ?? "";
    expect(rule(".markdown")).toMatch(/overflow-wrap:\s*anywhere/);
    expect(rule(".markdown")).toMatch(/min-width:\s*0/);
    expect(rule(".markdown pre")).toMatch(/max-width:\s*100%/);
    expect(rule("pre")).toMatch(/overflow-x:\s*auto/);
    expect(rule(".md-table")).toMatch(/overflow-x:\s*auto/);
    expect(rule(".md-inline")).toMatch(/overflow-wrap:\s*anywhere/);
  });
});

describe("MarkdownInline", () => {
  it("去掉块级标记：标题不画成大字、列表与代码块只留文字，强调与行内代码保留", () => {
    const { container } = inRouter(<MarkdownInline source={"# 大标题\n\n- 一\n- 二\n\n**重点** 与 `id`\n\n```\nblock\n```"} />);
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("list")).toBeNull();
    expect(container.querySelector("p, pre, ul, li, h1")).toBeNull();
    expect(container.querySelector("strong")).toHaveTextContent("重点");
    expect(container.querySelector(".md-inline")).toHaveTextContent(/大标题\s+一\s+二\s+重点 与 id\s+block/);
  });

  it("links 为假时链接只留文字（所在行自己是链接或按钮）；HTML 不执行", () => {
    const { container } = inRouter(<MarkdownInline source={"[打开](https://example.com) <script>window.__mdi = 1</script>"} links={false} />);
    expect(screen.queryByRole("link")).toBeNull();
    expect(container).toHaveTextContent("打开 <script>window.__mdi = 1</script>");
    expect(container.querySelector("script")).toBeNull();
  });
});
