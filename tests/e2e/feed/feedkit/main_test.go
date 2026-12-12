//go:build e2e

package feedkit

import (
	"os"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// TestMain is the guard every package that imports baseline has (tools/redline e2e-testmain): this package holds no
// tests of its own, but a test binary built from it must not be re-run by baseline's reaper.
func TestMain(m *testing.M) { os.Exit(baseline.Run(m)) }
