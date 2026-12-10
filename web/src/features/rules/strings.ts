import type { Dict } from "../../app/i18n";
import { common } from "../../app/strings";

// 有模式的能力包规则共用的文案（规则行、开关、本周试运行记录）：设置 › Agent ›「替我动手」与消息来源页共用。
const zh = {
  ...common.zh,
  hint: "试运行只记录，不动手。",
  mode: (name: string) => `${name}：开关`,
  week: (n: number) => (n ? `本周本来会做 ${n} 次 ›` : "本周还没触发"),
  hide: "收起",
  observations: (name: string) => `${name}：本来会做的事`,
  observed: (title: string, at: string) => `${at} · ${title}`,
};

const en: typeof zh = {
  ...common.en,
  hint: "Trial only records; it does nothing.",
  mode: (name) => `${name}: switch`,
  week: (n) => (n ? `Would have run ${n}× this week ›` : "Not triggered this week"),
  hide: "Hide",
  observations: (name) => `${name}: what it would have done`,
  observed: (title, at) => `${at} · ${title}`,
};

export const strings: Dict<typeof zh> = { zh, en };
