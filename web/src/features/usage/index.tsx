import { lazy, Suspense } from "react";
import { Skeleton } from "../../app/ui";
import { useT } from "../../app/i18n";
import type { Feature } from "../../app/registry";
import type { View } from "./UsagePage";
import { strings } from "./strings";

// 图表库只在打开用量页时下载。分块取不到（断网，或升级后旧页面还开着）时说明并给刷新按钮。
const Page = lazy(() => import("./UsagePage").then((m) => ({ default: m.UsagePage }), () => ({ default: LoadFailed })));

function LoadFailed() {
  const t = useT(strings);
  return (
    <main>
      <p role="alert">{t.loadFailed}</p>
      <button onClick={() => window.location.reload()}>{t.reload}</button>
    </main>
  );
}

function Loading() {
  const t = useT(strings);
  return <main><Skeleton shape="chart" label={t.loading} /></main>;
}

// 用量入口的四个页签：总览与三类（主文档 §8.6），地址见 VIEW_PATHS。
const tab = (view: View, id: string, path: string, order: number): Feature => ({
  id, title: { zh: strings.zh.views[view], en: strings.en.views[view] }, path, order, section: "usage",
  element: <Suspense fallback={<Loading />}><Page view={view} /></Suspense>,
});

export const features: Feature[] = [
  tab("all", "usage", "usage", 0),
  tab("internal", "usage-internal", "usage/internal", 1),
  tab("daily", "usage-daily", "usage/daily", 2),
  tab("delegated", "usage-delegated", "usage/delegated", 3),
];
