//go:build apa_testclock

package client

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// testBuild marks the test build (-tags apa_testclock, used by e2e). It locks the CLI away from a live deployment (§20.4):
// APA_HOME must be set and lie under the system temp directory, a key may not point at the default port, and every request
// says it comes from a test build so that a release kernel refuses it.
const testBuild = true

const defaultPort = "7777"

func buildLock(env Env) error {
	home := env.Getenv("APA_HOME")
	if home == "" {
		return usage("this is a test build of apa and APA_HOME is not set", "test builds only run against a temporary APA_HOME; set APA_HOME to a directory under the system temp directory")
	}
	if !underTemp(home) {
		return usage("this is a test build of apa and APA_HOME is not under the system temp directory", "point APA_HOME at a temporary directory; a test build never touches a real deployment")
	}
	return nil
}

func underTemp(p string) bool {
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	abs = resolve(abs)
	for _, root := range []string{os.TempDir(), "/tmp"} {
		r := resolve(filepath.Clean(root))
		if rel, err := filepath.Rel(r, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// resolve follows symlinks of the longest existing prefix (macOS /var -> /private/var), so a not-yet-created APA_HOME still compares.
func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir, base := filepath.Split(p)
	if dir == "" || dir == p {
		return p
	}
	return filepath.Join(resolve(filepath.Clean(dir)), base)
}

func urlLock(raw string) error {
	if u, err := url.Parse(raw); err == nil && u.Port() == defaultPort {
		return usage("this is a test build of apa and the key points at the default port "+defaultPort, "test kernels listen on their own port; a test build never talks to a deployment on the default port")
	}
	return nil
}
