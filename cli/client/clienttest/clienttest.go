// Package clienttest gives tests a temporary APA_HOME holding a key, the way `apa login` would leave it.
// The CLI reads keys only from files (§17.4), so tests hand it a key the same way.
package clienttest

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
)

// Home returns a new temporary APA_HOME whose default login (credentials.json) is url + token.
func Home(t testing.TB, url, token string) string {
	t.Helper()
	home := t.TempDir()
	Key(t, home, "", url, token)
	return home
}

// Key writes a key into home: name "" is the default login, otherwise keys/<name>.json.
func Key(t testing.TB, home, name, url, token string) {
	t.Helper()
	if err := client.WriteKeyFile(client.KeyPath(home, name), client.Credentials{URL: url, Token: token}); err != nil {
		t.Fatal(err)
	}
}
