package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
)

// The declarations declare prints must pass the kernel's own declaration check (the contract with Appendix A.2).
func TestDeclarationsPassTheKernelCheck(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	_ = os.WriteFile(cfg, []byte(`{"profiles": [
	  {"harness": "apa-verify-ci", "executor": "verify-ci", "label": "CI check", "args": ["ci", "--required-only"]},
	  {"harness": "apa-verify-local", "executor": "verify-local", "label": "Local check",
	   "args": ["run", "--script", "scripts/check.sh", "--sandbox", "container", "--image", "img:1", "--", "-v"]},
	  {"harness": "apa-verify-probe", "executor": "verify-probe", "label": "Health", "args": ["probe", "--url", "https://svc.invalid/health"]}]}`), 0o600)
	c := runCLI("declare", "--config", cfg, "--bin", "/opt/bin/apa-verify")
	if c.code != 0 {
		t.Fatalf("exit %d: %s", c.code, c.err)
	}
	dec := json.NewDecoder(strings.NewReader(c.out))
	n := 0
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		d, err := executors.ParseDeclaration(raw)
		if err != nil {
			t.Fatalf("kernel refuses %s: %v", raw, err)
		}
		cmd := d.Headless.Command
		if cmd[0] != "/opt/bin/apa-verify" || !slices.Contains(cmd, "{turn_input}") || d.Headless.Report != "stdout" {
			t.Errorf("%s: command %v", d.Harness, cmd)
		}
		if d.Harness == "apa-verify-local" && strings.Join(cmd[len(cmd)-6:], " ") != "--input {turn_input} --run-dir {run_dir} -- -v" {
			t.Errorf("script arguments stay after --: %v", cmd)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("%d declarations, want 3", n)
	}
}

func TestDeclareRefusesBadProfiles(t *testing.T) {
	for name, p := range map[string]string{
		"unknown subcommand": `{"harness": "x", "executor": "x", "label": "x", "args": ["worktree"]}`,
		"unknown flag":       `{"harness": "x", "executor": "x", "label": "x", "args": ["ci", "--nope"]}`,
		"input in args":      `{"harness": "x", "executor": "x", "label": "x", "args": ["ci", "--input", "/tmp/i.json"]}`,
		"bad harness":        `{"harness": "X Y", "executor": "x", "label": "x", "args": ["ci"]}`,
	} {
		cfg := filepath.Join(t.TempDir(), "config.json")
		_ = os.WriteFile(cfg, []byte(`{"profiles": [`+p+`]}`), 0o600)
		if c := runCLI("declare", "--config", cfg, "--bin", "/opt/bin/apa-verify"); c.code != exitUsage || c.out != "" {
			t.Errorf("%s: exit %d, stdout %q", name, c.code, c.out)
		}
	}
	if c := runCLI("declare", "--config", filepath.Join(t.TempDir(), "none.json"), "--bin", "/opt/bin/apa-verify"); c.code != 0 ||
		!strings.Contains(c.out, `"apa-verify-ci"`) {
		t.Errorf("no configuration declares the standard CI check: %d %s %s", c.code, c.out, c.err)
	}
}
