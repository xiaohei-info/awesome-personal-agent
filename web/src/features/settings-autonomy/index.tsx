import type { Feature } from "../../app/registry";
import { SettingsAutonomyPage, type AutonomyDoc } from "./SettingsAutonomyPage";
import { strings } from "./strings";

export const feature: Feature = {
  id: "settings-autonomy",
  title: { zh: "自治约定", en: "Autonomy policy" },
  path: "settings/autonomy",
  order: 8,
  section: "settings",
  summary: async (api, lang) => {
    const d = await api.get<AutonomyDoc>("/settings/autonomy");
    return strings[lang].summary(strings[lang].preset[d.preset] ?? d.preset);
  },
  element: <SettingsAutonomyPage />,
};
