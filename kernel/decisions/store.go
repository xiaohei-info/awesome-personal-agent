package decisions

import "github.com/xiaohei-info/awesome-personal-agent/kernel/store"

// Module is this module's first own table (§7.2, W29): effect permits. A permit is asked, granted, denied, used or
// revoked; expiry is not written, it is read from expires_at (no row is written for a state that did not change).
// The subject index serves the fact check and "answered before, not asked again"; the flow index the flow view; the via
// index the "Decided for you" list.
var Module = store.Module{Name: "decisions", Migrations: []store.Migration{{
	Version: 1, Ledger: 25, Name: "ledger-v25-decision-permit",
	SQL: `CREATE TABLE decision_permit (
	id TEXT PRIMARY KEY,
	flow TEXT NOT NULL,
	turn TEXT NOT NULL DEFAULT '',
	effect TEXT NOT NULL,
	subject TEXT NOT NULL,
	version TEXT NOT NULL DEFAULT '',
	gen INTEGER NOT NULL,
	state TEXT NOT NULL,
	via TEXT NOT NULL,
	question TEXT NOT NULL DEFAULT '',
	basis TEXT NOT NULL,
	created_at TEXT NOT NULL,
	decided_at TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL DEFAULT '',
	used_event INTEGER NOT NULL DEFAULT 0,
	revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX decision_permit_subject ON decision_permit(subject, effect, state);
CREATE INDEX decision_permit_flow ON decision_permit(flow, created_at);
CREATE INDEX decision_permit_via ON decision_permit(via, created_at);`,
}}}
