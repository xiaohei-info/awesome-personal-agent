//go:build e2e

package feedgates

import (
	"os"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// TestMain removes the binaries baseline built when the test process ends.
func TestMain(m *testing.M) { os.Exit(baseline.Run(m)) }
