import { describe, expect, it } from "vitest";

// 排版守线（docs/web-ui.md §6.6）：页面渲染长正文、截断长文本、原样显示文字、显示事项状态，一律走 app/ui 的共用件，页面不另写一套。
// jsdom 不排版，量不出撑屏与溢出；这里读页面源码与样式文本，新页面绕开共用件时 CI（vitest --run src/app）失败。
const tsx = import.meta.glob(["../features/**/*.tsx", "!../features/**/*.test.tsx"], { query: "?raw", import: "default", eager: true }) as Record<string, string>;
const css = import.meta.glob("../features/**/*.css", { query: "?raw", import: "default", eager: true }) as Record<string, string>;
const uiCss = (import.meta.glob("./ui/ui.css", { query: "?raw", import: "default", eager: true }) as Record<string, string>)["./ui/ui.css"];
const strip = (s: string) => s.replace(/\/\*[\s\S]*?\*\//g, "");

/** 整篇文档的阅读页：材料正文、托管材料、简报正文，本身就是「看全文」的地方，可以直接用 Markdown。 */
const FULL_DOCUMENT = new Set([
  "../features/materials/MaterialsPage.tsx",
  "../features/materials-hosted/HostedMaterial.tsx",
  "../features/materials-hosted/ProjectMaterials.tsx",
  "../features/briefs/BriefBody.tsx",
]);

describe("长内容与状态走共用件", () => {
  it("页面渲染块级正文用 LongText（带收起），不直接用 Markdown；整篇文档的阅读页除外", () => {
    const bad = Object.entries(tsx)
      .filter(([f, s]) => !FULL_DOCUMENT.has(f) && (/<Markdown[\s>]/.test(s) || /import\s*\{[^}]*\bMarkdown\b[^}]*\}\s*from\s*"[./]*app\/ui"/.test(s)))
      .map(([f]) => f);
    expect(bad, "改用 LongText（app/ui/feedback.tsx），或确属整篇文档阅读页时加进 FULL_DOCUMENT").toEqual([]);
  });

  it("页面样式不自写截断与收起（line-clamp、text-overflow、-webkit-box），单行用 .line-1、多行用 Clamp", () => {
    const bad = [
      ...Object.entries(css).filter(([, s]) => /line-clamp|text-overflow|-webkit-box/.test(strip(s))).map(([f]) => f),
      ...Object.entries(tsx).filter(([, s]) => /(WebkitLineClamp|lineClamp|textOverflow)\s*:/.test(s)).map(([f]) => f),
    ];
    expect(bad).toEqual([]);
  });

  it("事项阶段用状态图标（StatusIcon、StatusTag），页面不再用 <Val k=\"phase\"> 或自画状态圆圈", () => {
    const bad = Object.entries(tsx).filter(([, s]) => /<Val\s+k="phase"/.test(s) || /className="[^"]*status-circle/.test(s) && !/StatusIcon/.test(s)).map(([f]) => f);
    expect(bad).toEqual([]);
  });

  it("原样显示的文字用 PreText（自动折行、不撑宽、过高框内滚动），页面不直接写 <pre>", () => {
    const bad = Object.entries(tsx).filter(([, s]) => /<pre[\s>]/.test(s)).map(([f]) => f);
    expect(bad, "改用 PreText（app/ui/PreText.tsx）").toEqual([]);
    const rule = /\.pre-text\s*\{([^}]*)\}/.exec(uiCss)?.[1] ?? "";
    for (const d of ["white-space: pre-wrap", "overflow-wrap: anywhere", "max-width: 100%", "min-width: 0", "overflow: auto"]) expect(rule).toContain(d);
  });
});
