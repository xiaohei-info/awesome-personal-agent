import { Route, Routes } from "react-router-dom";
import type { Feature } from "../../app/registry";
import { FlowDetailPage } from "./FlowDetailPage";
import { FlowsOverviewPage } from "./FlowsOverviewPage";

function FlowsRoutes() {
  return (
    <Routes>
      <Route index element={<FlowsOverviewPage />} />
      <Route path=":id" element={<FlowDetailPage />} />
    </Routes>
  );
}

export const feature: Feature = {
  id: "flows",
  title: { zh: "流程", en: "Flows" },
  path: "flows",
  section: "flows",
  badge: "flows",
  order: 10,
  element: <FlowsRoutes />,
};
