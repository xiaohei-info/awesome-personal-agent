import type { HTMLAttributes, ReactNode } from "react";

/**
 * 原样显示的文字（模板全文、命令、JSON、差异、来源原文）：保留换行与缩进，长行与长串（命令、路径、JSON）自动折行，
 * 宽度不超出所在的卡片或行，过高时在框内滚动（docs/web-ui.md §6.6）。页面不直接写 <pre>。
 */
export function PreText({ children, className, ...rest }: HTMLAttributes<HTMLPreElement> & { children: ReactNode; "data-testid"?: string }) {
  return <pre className={["pre-text", className].filter(Boolean).join(" ")} {...rest}>{children}</pre>;
}
