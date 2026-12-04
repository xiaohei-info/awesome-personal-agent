import type { Feature } from "../../app/registry";
import { lazyPage } from "../../app/lazy";
import { strings } from "./strings";

export const feature: Feature = {
  id: "settings-vaults",
  title: { zh: "笔记库", en: "Note vaults" },
  path: "settings/note-vaults",
  order: 7.5,
  section: "settings",
  summary: async (api, lang) => strings[lang].summary((await api.get<{ vaults: unknown[] }>("/settings/note-vaults")).vaults.length),
  element: lazyPage(() => import("./SettingsVaultsPage").then((m) => m.SettingsVaultsPage)),
};
