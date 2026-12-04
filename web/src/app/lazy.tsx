import { Suspense, lazy, type ComponentType, type ReactNode } from "react";
import { useT } from "./i18n";
import { common } from "./strings";
import { Skeleton } from "./ui";

// Pages that are rarely the first thing opened (settings, status) are split out of the main bundle and fetched
// when first shown. A chunk that cannot be fetched (offline, or an old page left open across an upgrade) says so
// and offers a reload.

function LoadFailed() {
  const t = useT(common);
  return (
    <main>
      <p role="alert">{t.pageLoadFailed}</p>
      <button onClick={() => window.location.reload()}>{t.reload}</button>
    </main>
  );
}

function Loading() {
  const t = useT(common);
  return <main><Skeleton label={t.loading} /></main>;
}

/** The element of a page loaded on first use: load resolves the page component (import("./Page").then((m) => m.Page)). */
export function lazyPage(load: () => Promise<ComponentType>): ReactNode {
  const Page = lazy(() => load().then((c) => ({ default: c }), () => ({ default: LoadFailed as ComponentType })));
  return <Suspense fallback={<Loading />}><Page /></Suspense>;
}
