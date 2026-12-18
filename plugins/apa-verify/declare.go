package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Profile is one deterministic action of the host's configuration; each becomes its own declaration with a fixed
// argv that the owner confirms (blueprint §4.2). Nothing executable is read from the configuration at run time.
type Profile struct {
	Harness  string            `json:"harness"`
	Executor string            `json:"executor"`
	Label    string            `json:"label"`
	Name     map[string]string `json:"name,omitempty"`
	Args     []string          `json:"args"` // subcommand and its flags, without --input and --run-dir
}

type config struct {
	Profiles []Profile `json:"profiles"`
}

// defaultProfiles is used when the host has no configuration: the standard CI check.
var defaultProfiles = []Profile{{Harness: "apa-verify-ci", Executor: "verify-ci", Label: "CI check",
	Name: map[string]string{"zh": "CI 核验", "en": "CI check"}, Args: []string{"ci", "--required-only"}}}

var reHarness = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// declaration renders the standard declaration of a profile.
func declaration(bin string, p Profile) (map[string]any, error) {
	if !reHarness.MatchString(p.Harness) || p.Executor == "" || p.Label == "" || len(p.Args) == 0 {
		return nil, usageErr("profile %q needs harness (lowercase letters, digits, -), executor, label and args", p.Harness)
	}
	if !slices.Contains([]string{"ci", "run", "probe", "merged", "merge"}, p.Args[0]) {
		return nil, usageErr("profile %s: %q is not a verifying subcommand (ci, run, probe, merged, merge)", p.Harness, p.Args[0])
	}
	head, tail := p.Args, []string(nil)
	if i := slices.Index(p.Args, "--"); i >= 0 {
		head, tail = p.Args[:i], p.Args[i+1:]
	}
	fs, _, _ := flagsFor(p.Args[0])
	if err := fs.Parse(head[1:]); err != nil {
		return nil, usageErr("profile %s: %v (script arguments go after --)", p.Harness, err)
	}
	if fs.NArg() > 0 {
		return nil, usageErr("profile %s: unexpected argument %q (script arguments go after --)", p.Harness, fs.Arg(0))
	}
	var bad error
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "input" || f.Name == "run-dir" {
			bad = usageErr("profile %s: --%s is added by declare", p.Harness, f.Name)
		}
	})
	if bad != nil {
		return nil, bad
	}
	name := p.Name
	if len(name) == 0 {
		name = map[string]string{"zh": p.Label, "en": p.Label}
	}
	cmd := append(append([]string{bin}, head...), "--input", "{turn_input}", "--run-dir", "{run_dir}")
	if len(tail) > 0 {
		cmd = append(append(cmd, "--"), tail...)
	}
	return map[string]any{
		"harness": p.Harness,
		"name":    name,
		"headless": map[string]any{
			"command":        cmd,
			"report":         "stdout",
			"access":         map[string][]string{"read": {}},
			"exit_codes":     map[string][]int{"unreachable": {exitUnreachable}, "capacity": {exitCapacity}},
			"capacity_reset": map[string]string{"after_sec": "$.retry_after_sec"},
		},
		"executors": []map[string]string{{"id": p.Executor, "kind": "external-cli", "label": p.Label}},
	}, nil
}

func declare(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("declare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	home, _ := os.UserHomeDir()
	cfgPath := fs.String("config", filepath.Join(home, ".config", "apa-verify", "config.json"), "profiles of this host")
	bin := fs.String("bin", "", "absolute path of apa-verify in the declarations (default: this program)")
	submit := fs.Bool("submit", false, "submit each declaration with `apa declare -` (the owner confirms it on the Web)")
	apa := fs.String("apa", "apa", "the apa CLI")
	as := fs.String("as", "", "the Agent whose key submits (apa --as)")
	if err := fs.Parse(args); err != nil {
		return usageErr("%v", err)
	}
	if *bin == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		*bin = exe
	}
	if !filepath.IsAbs(*bin) {
		return usageErr("--bin must be absolute: APA starts the program without a shell")
	}
	var cfg config
	switch b, err := os.ReadFile(*cfgPath); {
	case errors.Is(err, os.ErrNotExist):
		cfg.Profiles = defaultProfiles
	case err != nil:
		return usageErr("read %s: %v", *cfgPath, err)
	default:
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return usageErr("%s: %v", *cfgPath, err)
		}
	}
	for _, p := range cfg.Profiles {
		d, err := declaration(*bin, p)
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(d, "", "  ")
		if !*submit {
			fmt.Fprintln(stdout, string(b))
			continue
		}
		argv := []string{"declare", "-"}
		if *as != "" {
			argv = append([]string{"--as", *as}, argv...)
		}
		cmd := exec.Command(*apa, argv...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(b), stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("apa declare %s: %v", p.Harness, err)
		}
		fmt.Fprintf(stdout, "submitted %s: confirm it on the Web\n", strings.TrimSpace(p.Harness))
	}
	return nil
}
