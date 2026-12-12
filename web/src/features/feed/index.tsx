import type { Feature } from "../../app/registry";
import { FeedPage } from "./FeedPage";

// 资讯页（§7.3 "Interests and the feed"，W30）：兴趣、资讯日程与文章都在这一页。
export const feature: Feature = { id: "feed", title: { zh: "资讯", en: "Feed" }, path: "feed", order: 2, section: "today", element: <FeedPage /> };
