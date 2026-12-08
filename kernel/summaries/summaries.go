// Package summaries 是简报"知会"一节的资料（digest.go）：摘要出口（then: digest）的来源事件，按简报汇入一次（设计 §9.3）。
//
// 内核不起草摘要（§8.1）：事项的一句话摘要由写入方（本人或 Agent）填写，没有时各处按标题显示；材料修订的变更摘要
// 由提交方随修订给出（revision.summarize 仍可补），没有时取修订理由。
package summaries

import "github.com/xiaohei-info/awesome-personal-agent/kernel/store"

// Module 登记本包的表。summaries_cursor 是已取消的摘要起草游标（结构只增不改，§16.5）：不再读写。
var Module = store.Module{Name: "summaries", Migrations: []store.Migration{{
	Version: 1, Name: "create-summaries-cursor",
	SQL: `CREATE TABLE summaries_cursor (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	seq INTEGER NOT NULL
);
INSERT INTO summaries_cursor (id, seq) SELECT 1, COALESCE(MAX(seq), 0) FROM eventlog_event;`,
}, {
	// 简报"知会"一节已汇入过的摘要出口事件：每条只汇入一次（设计 §9.3）。
	Version: 2, Ledger: 3, Name: "ledger-v3-summaries-digested",
	SQL: `CREATE TABLE summaries_digested (
	event TEXT PRIMARY KEY,
	brief TEXT NOT NULL,
	at INTEGER NOT NULL
);`,
}}}
