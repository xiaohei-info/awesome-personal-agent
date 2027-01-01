// Command apa-verify is the deterministic executor of APA flows (blueprint §4, Appendix A.2): one fixed argv per
// declaration, confirmed by the owner, started by the kernel like any headless executor with `headless.report: stdout`.
// It reads turn-input.json, checks one thing and prints one turn result (pass → advance, fail → again with findings,
// pending → wait) as the last line of stdout. It holds no APA key and writes nothing to the ledger.
//
// Exit codes: 0 a result was printed; 2 cannot verify (usage, configuration, object missing); 75 temporarily
// unreachable; 76 rate limited (stdout carries {"retry_after_sec": n}). The standard declarations map 75 and 76 to
// exit_codes.unreachable and exit_codes.capacity.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	exitUsage       = 2
	exitUnreachable = 75
	exitCapacity    = 76
)

// now is the clock; tests replace it.
var now = time.Now

// exitError ends the program without a turn result.
type exitError struct {
	code       int
	msg        string
	retryAfter int // seconds, only for exitCapacity
}

func (e *exitError) Error() string { return e.msg }

func usageErr(format string, a ...any) error {
	return &exitError{code: exitUsage, msg: fmt.Sprintf(format, a...)}
}

func unreachable(format string, a ...any) error {
	return &exitError{code: exitUnreachable, msg: fmt.Sprintf(format, a...)}
}

const usage = `usage: apa-verify <ci|run|probe|merged|merge> --input <turn-input.json> [--run-dir <dir>] [flags]
       apa-verify worktree [--item <id>] [--repo <remote>] [--checkout <dir>] [--base <branch>] [--worktrees-dir <dir>] -- <program> [args...]
       apa-verify declare [--config <file>] [--bin <path>] [--submit [--apa <apa>] [--as <agent>]]`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runIO(args, os.Stdin, stdout, stderr)
}

func runIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	if args[0] == "worktree" {
		return runWorktree(args[1:], stdin, stdout, stderr)
	}
	var err error
	if args[0] == "declare" {
		err = declare(args[1:], stdout)
	} else {
		err = check(args[0], args[1:], stdout)
	}
	var ee *exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		fmt.Fprintln(stderr, "apa-verify:", ee.msg)
		if ee.code == exitCapacity {
			b, _ := json.Marshal(map[string]int{"retry_after_sec": ee.retryAfter})
			fmt.Fprintln(stdout, string(b))
		}
		return ee.code
	default:
		fmt.Fprintln(stderr, "apa-verify:", err)
		return exitUsage
	}
}

// check runs one verifying subcommand and prints its turn result.
func check(cmd string, args []string, stdout io.Writer) error {
	fs, o, err := flagsFor(cmd)
	if err != nil {
		return err
	}
	if err := fs.Parse(args); err != nil {
		return usageErr("%v", err)
	}
	o.extra = fs.Args()
	if fs.Lookup("poll") != nil && o.poll <= 0 {
		return usageErr("--poll must be positive")
	}
	in, err := readInput(o.input)
	if err != nil {
		return err
	}
	rotateLogs(logsDir(), 14*24*time.Hour, 500<<20)
	var res Result
	switch cmd {
	case "ci":
		res, err = runCI(in, o)
	case "run":
		res, err = runScript(in, o, "run")
	case "probe":
		res, err = runProbe(in, o)
	case "merged":
		res, err = runMerged(in, o)
	case "merge":
		res, err = runMerge(in, o)
	}
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, string(b))
	return err
}

// opts holds the flags of every subcommand; each subcommand registers only its own.
type opts struct {
	input, runDir          string
	block, poll            time.Duration
	requiredOnly           bool
	noneAfter              time.Duration
	apiURL                 string
	script, sandbox, image string
	runtime                string
	timeout                time.Duration
	url                    string
	expectStatus           int
	strategy, via          string
	extra                  []string // arguments after --, passed to the script
}

func flagsFor(cmd string) (*flag.FlagSet, *opts, error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := &opts{}
	fs.StringVar(&o.input, "input", "", "turn-input.json written by the kernel ({turn_input})")
	fs.StringVar(&o.runDir, "run-dir", "", "the run directory ({run_dir}); the full log goes there")
	script := func(defTimeout time.Duration) {
		fs.StringVar(&o.script, "script", "", "the script to run")
		fs.StringVar(&o.sandbox, "sandbox", "host", "host | container")
		fs.StringVar(&o.image, "image", "", "container image (--sandbox container)")
		fs.StringVar(&o.runtime, "runtime", "docker", "container runtime CLI")
		fs.DurationVar(&o.timeout, "timeout", defTimeout, "time limit; the run deadline minus 60 s caps it")
	}
	polling := func() {
		fs.DurationVar(&o.block, "block", 600*time.Second, "how long to keep polling a pending result before reporting wait")
		fs.DurationVar(&o.poll, "poll", 30*time.Second, "poll interval while pending")
	}
	switch cmd {
	case "ci":
		polling()
		fs.BoolVar(&o.requiredOnly, "required-only", false, "only the checks the base branch requires")
		fs.DurationVar(&o.noneAfter, "none-after", 10*time.Minute, "no checks this long after the head commit is a failure")
		fs.StringVar(&o.apiURL, "api-url", "", "REST API base URL (default from the repository host)")
	case "run":
		script(30 * time.Minute)
	case "probe":
		script(5 * time.Minute)
		fs.StringVar(&o.url, "url", "", "HTTP health check URL")
		fs.IntVar(&o.expectStatus, "expect-status", 0, "expected status code (default any 2xx)")
	case "merged":
		polling()
	case "merge":
		polling()
		fs.StringVar(&o.strategy, "strategy", "merge", "merge | ff-only | squash (squash writes the APA-Merged-* trailers)")
		fs.StringVar(&o.via, "flow-via", "git", "how a flow turn merges: git (push directly) | pr (through a pull request); unit turns always use git")
	default:
		return nil, nil, usageErr("unknown subcommand %q\n%s", cmd, usage)
	}
	return fs, o, nil
}

// Input is turn-input.json (blueprint §4.3), v1, v2 (flow_base is set) or v3 (flow_bases is); only the fields this plugin
// reads.
type Input struct {
	V           int                   `json:"v"`
	Flow        string                `json:"flow"`
	Item        string                `json:"item"`
	Step        string                `json:"step"`
	Deadline    *time.Time            `json:"deadline"`
	Repo        string                `json:"repo"`
	Checkout    string                `json:"checkout"`
	BaseBranch  string                `json:"base_branch"`
	Integration string                `json:"integration"`
	FlowBase    string                `json:"flow_base"`  // the flow's base branch; empty is the repository's default branch
	FlowBases   map[string]string     `json:"flow_bases"` // v3: the flow's base branch by repository, instead of flow_base
	Repos       []string              `json:"repos"`
	Unit        *InputUnit            `json:"unit"`
	Results     map[string]PrevResult `json:"results"`
}

// InputUnit is the unit a unit turn delivers. Scope holds the unit's hierarchical scope keys ('/'-separated path
// prefixes, no wildcards); when present, run checks that the work branch changes nothing outside them.
type InputUnit struct {
	Repo  string   `json:"repo"`
	Scope []string `json:"scope"`
}

// PrevResult is the latest result of a step in this generation, as the kernel copies it into the turn input.
type PrevResult struct {
	Conclusion     string   `json:"conclusion"`
	Verification   string   `json:"verification"`
	Evidence       []string `json:"evidence"`
	ReviewedCommit string   `json:"reviewed_commit"`
}

func readInput(path string) (Input, error) {
	var in Input
	if path == "" {
		return in, usageErr("--input is required (the declaration passes {turn_input}; it is empty outside flow turns)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return in, usageErr("read turn input: %v", err)
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return in, usageErr("turn input: %v", err)
	}
	if in.V < 1 || in.V > 3 {
		return in, usageErr("turn input version %d is not supported (want 1 to 3)", in.V)
	}
	return in, nil
}

// budget is how long a check may block: at most limit, and never past the run deadline minus 60 s.
func (in Input) budget(limit time.Duration) time.Duration {
	if in.Deadline != nil {
		limit = min(limit, in.Deadline.Sub(now())-60*time.Second)
	}
	return max(limit, 0)
}

// branch is the work branch of the turn's flow item (workspace convention, Appendix A.2).
func (in Input) branch() string { return "apa/" + in.Item }

func apaHome() string {
	home := os.Getenv("APA_HOME")
	if home == "" {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, ".apa")
	}
	return home
}

func pluginDir() string { return filepath.Join(apaHome(), "plugins", "apa-verify") }

func logsDir() string { return filepath.Join(pluginDir(), "logs") }
