import type { Feature } from "../../app/registry";
import { LANG_NAMES } from "../../app/strings";
import { lazyPage } from "../../app/lazy";
import { strings } from "./strings";

export const feature: Feature = {
  id: "settings-general",
  title: { zh: "通用", en: "General" },
  path: "settings/general",
  order: 0,
  section: "settings",
  summary: async (_api, lang) => strings[lang].summary(LANG_NAMES[lang]),
  element: lazyPage(() => import("./SettingsGeneralPage").then((m) => m.SettingsGeneralPage)),
};
