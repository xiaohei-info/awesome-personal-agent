package paseo_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
)

// Each wrapper carries its own self-test against a fake paseo CLI, fake git and fake agent records;
// neither needs paseo, ssh or Hermes installed.
func TestWrappersSelftest(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	for _, name := range []string{"paseo-apa", "paseo-apa-usage"} {
		out, err := exec.Command(py, "-I", name, "--selftest").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "selftest ok") {
			t.Errorf("%s --selftest: %v\n%s", name, err, out)
		}
	}
}

// The shipped example must be accepted by the kernel's own parser, with the pieces the wrapper relies on:
// await and cancel find the run by label, 75/4/3 are the codes it exits with, and usage.json is the file it writes.
func TestExampleDeclarationIsAcceptedByKernel(t *testing.T) {
	data, err := os.ReadFile("declaration.example.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := executors.ParseDeclaration(data)
	if err != nil {
		t.Fatal(err)
	}
	h := d.Headless
	if d.Harness != "paseo" || h.Await == nil || h.Cancel == nil || h.Session.Extract != "$.agentId" || h.Usage == nil || h.Usage.File != "usage.json" {
		t.Fatalf("unexpected declaration: %+v", d)
	}
	for _, key := range []string{"unreachable", "gone", "not_started", executors.ExitCapacity} {
		if len(h.ExitCodes[key]) != 1 {
			t.Errorf("exit_codes.%s: %v", key, h.ExitCodes[key])
		}
	}
	if !h.Means(executors.ExitCapacity, 1, nil, []byte("429 Too Many Requests")) ||
		h.Means(executors.ExitCapacity, 1, nil, []byte("syntax error")) ||
		h.Means(executors.ExitCapacity, 1, []byte("rate limit discussion in transcript"), nil) {
		t.Fatalf("capacity matching failed: %v", h.ExitOutput)
	}
}
