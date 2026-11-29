import type { Dict } from "../../app/i18n";
import { common } from "../../app/strings";

// 正在跑：此刻排队与在跑的全部 Agent 后台运行（界面设计 §9.11）。
const zh = {
  ...common.zh,
  title: "正在跑",
  lede: "现在谁在替你做哪件事。点一行看这次运行做了什么。",
  empty: "现在没有在跑的",
  emptyNote: "交给执行者的事开工后会出现在这里，做完就离开。",
  list: "正在跑的运行",
  queued: "排队中",
  forItem: "在做",
  noItem: "没挂事项的派活",
  by: "发起",
  ran: "已跑",
  host: "在哪",
  thisHost: "本机",
  open: "看讨论",
  trail: "看这次运行",
  outside: "执行者自己派出的，APA 只在跟",
  steers: "追加的要求",
  steerCount: (n: number) => `追加要求 ${n} 条`,
  steerState: { queued: "排队中，开始后递", sending: "正在递", delivered: "已递到", failed: "没递到" } as Record<string, string>,
};
const en: typeof zh = {
  ...common.en,
  title: "Running",
  lede: "Who is working on what for you right now. Open a row to see what that run did.",
  empty: "Nothing is running",
  emptyNote: "Work you hand to an executor shows up here once it starts, and leaves when it is done.",
  list: "Runs in progress",
  queued: "Queued",
  forItem: "Working on",
  noItem: "Dispatch not attached to an item",
  by: "Started by",
  ran: "Running for",
  host: "Where",
  thisHost: "This machine",
  open: "Open discussion",
  trail: "Open this run",
  outside: "Dispatched by the executor itself; APA only follows it",
  steers: "Added instructions",
  steerCount: (n: number) => (n === 1 ? "1 added instruction" : `${n} added instructions`),
  steerState: { queued: "queued; handed over once it starts", sending: "handing over", delivered: "arrived", failed: "did not arrive" },
};
export const strings: Dict<typeof zh> = { zh, en };
