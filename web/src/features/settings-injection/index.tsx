import type { Feature } from "../../app/registry";
import { SettingsInjectionPage, type InjectionSettings } from "./SettingsInjectionPage";
import { strings } from "./strings";

export const feature: Feature = {
  id: "settings-injection",
  title: { zh: "给 Agent 的说明", en: "What Agents are told" },
  path: "settings/injection",
  order: 9,
  section: "settings",
  summary: async (api, lang) => {
    const d = await api.get<InjectionSettings>("/settings/injection");
    return strings[lang].summary(!!d.standing_instructions, d.pending_reminders.due_window_hours);
  },
  element: <SettingsInjectionPage />,
};
