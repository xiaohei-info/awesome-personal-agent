import { Navigate, useSearchParams } from "react-router-dom";
import type { Feature } from "../../app/registry";
import { CalendarPage } from "./CalendarPage";

// 日历挂在"今天"入口的页签里（今天、日历、简报，界面设计 §3.1）：它是事项的另一种读法，只读；已完成并在它下方（§9.13）。
const calendar: Feature = { id: "calendar", title: { zh: "日历", en: "Calendar" }, path: "calendar", order: 0.5, section: "today", element: <CalendarPage /> };

/** 旧的「已完成」页地址 /done?week=YYYY-MM-DD：落到日历的周视图那一周，定位到已完成。 */
function DoneRedirect() {
  const week = useSearchParams()[0].get("week");
  return <Navigate to={"/calendar?" + new URLSearchParams({ view: "week", ...(week && /^\d{4}-\d{2}-\d{2}$/.test(week) ? { date: week } : {}) }) + "#done"} replace />;
}
const done: Feature = { id: "done", title: { zh: "已完成", en: "Done" }, path: "done", hidden: true, element: <DoneRedirect /> };

export const features = [calendar, done];
export const feature = calendar;
