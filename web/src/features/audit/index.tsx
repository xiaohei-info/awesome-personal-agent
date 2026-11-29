import type { Feature } from "../../app/registry";
import { AuditPage } from "./AuditPage";

// 诊断 › 操作记录：原「Agent 改动」「规矩改动」并成这里的两个视图（?view=agents、?view=rules）；旧地址改写到这里，查询串保留。
export const feature: Feature = { id: "audit", title: { zh: "操作记录", en: "Activity log" }, path: "audit", order: 1, section: "diag", aliases: ["agent-changes", "rule-changes"], element: <AuditPage /> };
