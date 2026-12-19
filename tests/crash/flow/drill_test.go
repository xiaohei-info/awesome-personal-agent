//go:build e2e

// Package flowcrash is the flow crash drill (blueprint §8.1 V1): the delivery of deliveryflow.Drill runs on the real
// apa binary (test build) once per fault point and fault, with APA_TEST_COMMIT_FAULT killing the kernel before or
// after the point's commit or losing its reply; the kernel is started again on the same ledger and the delivery must
// end exactly as without the fault, with every invariant holding on the way.
//
// Each of the 21 combinations runs APA_CRASH_COUNT times (default 1; the release workflow runs 20); the combinations
// listed as known failures run only with APA_CRASH_STRICT=1:
//
//	npm --prefix web ci && npm --prefix web run build
//	APA_CRASH_COUNT=20 go test -tags e2e -count=1 -parallel 4 -timeout 120m ./tests/crash/flow/...
package flowcrash

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
	deliveryflow "github.com/xiaohei-info/awesome-personal-agent/tests/e2e/delivery_flow"
)

// The drill's settings, read before baseline.Run clears the APA_ variables of the environment.
var crashCount, crashStrict = os.Getenv("APA_CRASH_COUNT"), os.Getenv("APA_CRASH_STRICT") == "1"

// TestMain removes the binaries baseline built when the test process ends.
func TestMain(m *testing.M) { os.Exit(baseline.Run(m)) }

func count(t *testing.T) int {
	v := crashCount
	if v == "" {
		return 1
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("APA_CRASH_COUNT must be a positive integer, got %q", v)
	}
	return n
}

// knownFailing are the combinations characterized as real bugs in docs/known-failures.md. They are skipped unless
// APA_CRASH_STRICT=1, so every other combination still guards the kernel.
var knownFailing = map[string]string{
	"settle-capacity/before": "docs/known-failures.md entry 24: a run settled by the outcall invoker but not recorded by background is lost after a restart",
}

func TestFlowCrashDrill(t *testing.T) {
	n := count(t)
	strict := crashStrict
	for _, p := range deliveryflow.DrillPoints {
		for _, f := range deliveryflow.DrillFaults {
			for i := 1; i <= n; i++ {
				t.Run(fmt.Sprintf("%s/%s/%d", p.Name, f, i), func(t *testing.T) {
					if why, known := knownFailing[p.Name+"/"+f]; known && !strict {
						t.Skip(why)
					}
					t.Parallel()
					r := deliveryflow.DrillRig(t, "APA_TEST_COMMIT_FAULT="+p.Rule+",at="+f)
					y, got := deliveryflow.Drill(r)
					switch {
					case f != "lost" && r.Restarts == 0:
						t.Fatalf("the fault %s at %s never killed the kernel", f, p.Rule)
					case f == "lost" && !strings.Contains(r.ServiceLog(), "commit fault"):
						t.Fatalf("the fault lost at %s never fired", p.Rule)
					}
					if got != deliveryflow.DrillOutcome {
						t.Fatalf("outcome after the fault:\n got %s\nwant %s", got, deliveryflow.DrillOutcome)
					}
					r.CheckDrill(y)
					r.CheckLedger()
				})
			}
		}
	}
}
