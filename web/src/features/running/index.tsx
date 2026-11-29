import type { Feature } from "../../app/registry";
import { RunningPage } from "./RunningPage";

// 正在跑（界面设计 §9.11）：侧栏「工作」组里常驻，带在跑与排队的总数（灰色）。
export const feature: Feature = { id: "running", title: { zh: "正在跑", en: "Running" }, path: "running", order: 0, section: "running", badge: "running", element: <RunningPage /> };
