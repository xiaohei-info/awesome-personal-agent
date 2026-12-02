package proc

import "github.com/xiaohei-info/awesome-personal-agent/kernel/store"

// RetiredCredentialModule keeps the migrations of the removed per-run credential store registered, byte for byte:
// ledgers that already applied them must still pass the store's version gate (§16.5). Nothing reads or writes the
// table any more; identity is the Agent's own key (§14.2).
var RetiredCredentialModule = store.Module{Name: "runidentity", Migrations: []store.Migration{{
	Version: 1, Name: "create-run-credential",
	SQL: `CREATE TABLE runidentity_credential (
	run_id TEXT PRIMARY KEY,
	hash TEXT NOT NULL UNIQUE,
	created_at INTEGER NOT NULL,
	revoked_at INTEGER NOT NULL DEFAULT 0
);`,
}, {
	Version: 2, Name: "add-credential-expiry",
	SQL: `ALTER TABLE runidentity_credential ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;`,
}}}
