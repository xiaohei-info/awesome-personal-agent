package flow

import "github.com/xiaohei-info/awesome-personal-agent/kernel/store"

// Module is the flow engine's table (§7.3, W29): the cursor of the event log it has read up to. One row.
var Module = store.Module{Name: "flow", Migrations: []store.Migration{{
	Version: 1, Ledger: 25, Name: "ledger-v25-flow-cursor",
	SQL: `CREATE TABLE flow_cursor (id INTEGER PRIMARY KEY CHECK (id = 1), seq INTEGER NOT NULL);`,
}}}
