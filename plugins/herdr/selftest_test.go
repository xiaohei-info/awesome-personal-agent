package herdr_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Each wrapper carries its own self-test against fake hc, fake agent records and a scripted ACP agent;
// none of them needs hc, pi, claude or Hermes installed.
func TestWrappersSelftest(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	for _, name := range []string{"herdr-apa", "herdr-acp", "herdr-apa-usage"} {
		out, err := exec.Command(py, "-I", name, "--selftest").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "selftest ok") {
			t.Errorf("%s --selftest: %v\n%s", name, err, out)
		}
	}
}
