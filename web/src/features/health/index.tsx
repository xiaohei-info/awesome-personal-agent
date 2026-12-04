import type { Feature } from "../../app/registry";
import { lazyPage } from "../../app/lazy";

export const feature: Feature = { id: "health", title: { zh: "状态", en: "Status" }, path: "health", order: 0, section: "diag", element: lazyPage(() => import("./HealthPage").then((m) => m.HealthPage)) };
