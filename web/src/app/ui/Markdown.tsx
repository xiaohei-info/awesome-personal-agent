import { memo, useMemo, useState, type ComponentProps, type ReactNode } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import { Link, useInRouterContext } from "react-router-dom";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { useT } from "../i18n";
import { strings } from "./strings";

// 全站正文的唯一渲染处（事项正文、讨论、建议、问题说明、来源摘要、材料、简报……）。解析交给 react-markdown + remark-gfm
// （表格、任务清单、嵌套列表、围栏代码、引用）；块级正文另加 remark-breaks 保留单个换行。不装 raw HTML 插件、不用 innerHTML：
// 正文里的 HTML 转成文本原样显示，不会执行。链接：http(s)/mailto 新窗口打开；以 / 开头的本站地址走站内路由；其余（javascript:、data:、
// 其他相对写法）只显示文字。图片是外部资源，点开之前不创建 <img>，打开页面不会向外发请求。换掉渲染库只改这一个文件（§18）。
const SAFE_LINK = /^(https?:\/\/|mailto:)/i;
const SITE_LINK = /^\/(?!\/)/;

type Node = { type: string; value?: string; children?: Node[] };
const text = (n: Node): string => n.value ?? (n.children ?? []).map(text).join("");

/** 原始 HTML 节点改成文本节点，让它原样显示而不是被丢掉。 */
function htmlAsText() {
  const walk = (n: Node) => {
    if (n.type === "html") n.type = "text";
    n.children?.forEach(walk);
  };
  return walk;
}

/** 正文开头若恰好重复了所在栏目的标题，就删掉这一个标题。 */
const dropFirstTitle = (title: string) => () => (root: Node) => {
  const h = root.children?.[0];
  if (h?.type === "heading" && text(h).trim() === title.trim()) root.children!.shift();
};

function SiteLink({ to, children }: { to: string; children: ReactNode }) {
  return useInRouterContext() ? <Link to={to}>{children}</Link> : <a href={to}>{children}</a>;
}

function MdLink({ href, children }: { href?: string; children?: ReactNode }) {
  if (href && SAFE_LINK.test(href)) return <a href={href} target="_blank" rel="noopener noreferrer">{children}</a>;
  if (href && SITE_LINK.test(href)) return <SiteLink to={href}>{children}</SiteLink>;
  return <>{children}</>;
}

function ExternalImage({ alt, src }: { alt: string; src: string }) {
  const t = useT(strings);
  const [shown, setShown] = useState(false);
  if (!/^https?:\/\//i.test(src)) return <span>{alt}</span>;
  if (shown) return <img alt={alt} src={src} referrerPolicy="no-referrer" />;
  return <button type="button" onClick={() => setShown(true)}>{t.loadImage(alt || src)}</button>;
}

const base: Components = {
  a: ({ href, children }) => <MdLink href={href}>{children}</MdLink>,
  img: ({ src, alt }) => <ExternalImage alt={alt ?? ""} src={typeof src === "string" ? src : ""} />,
  table: ({ children }) => <div className="md-table"><table>{children}</table></div>,
};
// 组件对象按 from 缓存：每次渲染换新函数会让 React 重建节点，丢掉「点开才加载的图片」等局部状态。
const byFrom = new Map<number, Components>();
function componentsFor(from: number): Components {
  let c = byFrom.get(from);
  if (!c) {
    c = { ...base };
    for (let n = 1; n <= 6; n++) {
      const T = `h${Math.min(6, n - 1 + from)}` as "h1";
      c[`h${n}` as "h1"] = ({ children }: ComponentProps<"h1">) => <T>{children}</T>;
    }
    byFrom.set(from, c);
  }
  return c;
}

const tidy = (s: string) => s.replace(/\r\n?/g, "\n");

/**
 * 块级正文。from：「#」对应的标题级别（嵌在页面里时下移，避免与页面标题抢层级）；
 * dropTitle：正文开头若恰好重复了所在栏目的标题，就不再画一遍。
 */
// Memoized: a page with dozens of bodies (discussion, trail) re-renders on every keystroke or refresh, and parsing
// markdown again is the expensive part. Props are plain strings and numbers, so shallow comparison is exact.
export const Markdown = memo(function Markdown({ source, from = 1, dropTitle, className }: { source: string; from?: number; dropTitle?: string; className?: string }) {
  const plugins = useMemo(() => [remarkGfm, remarkBreaks, htmlAsText, ...(dropTitle !== undefined ? [dropFirstTitle(dropTitle)] : [])], [dropTitle]);
  return (
    <div className={"markdown" + (className ? " " + className : "")}>
      <ReactMarkdown components={componentsFor(from)} remarkPlugins={plugins} urlTransform={(u) => u}>
        {tidy(source)}
      </ReactMarkdown>
    </div>
  );
});

// 行内：只留强调、删除线、行内代码与链接；段落、标题、列表、引用、代码块、表格去掉块级标记只留文字，换行当空格，图片只留替代文字。
const INLINE = ["strong", "em", "del", "code", "a", "img"];
const inline: Components = { a: base.a, img: ({ alt }) => <>{alt}</> };
const inlineText: Components = { a: ({ children }) => <>{children}</>, img: inline.img };
const inlinePlugins = [remarkGfm, htmlAsText];

/**
 * 行内正文：单行标题、列表行与表格单元格里的短摘要，不画成大字也不分段，截断交给所在容器。
 * links 为假时链接只留文字（所在行自己就是链接或按钮，不能再嵌一层）。
 */
export const MarkdownInline = memo(function MarkdownInline({ source, links = true, className }: { source: string; links?: boolean; className?: string }) {
  return (
    <span className={"md-inline" + (className ? " " + className : "")}>
      <ReactMarkdown components={links ? inline : inlineText} remarkPlugins={inlinePlugins} allowedElements={INLINE} unwrapDisallowed urlTransform={(u) => u}>
        {tidy(source)}
      </ReactMarkdown>
    </span>
  );
});
