package headless_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
)

// The shipped declaration must be accepted by the kernel's own parser, with the tiers and session/resume the kernel uses.
func TestDeclarationIsAcceptedByKernel(t *testing.T) {
	data, err := os.ReadFile("declaration.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := executors.ParseDeclaration(data)
	if err != nil {
		t.Fatal(err)
	}
	h := d.Headless
	if d.Harness != "hermes" || h.Session.Extract != "$.session_id" || h.FinalText != "$.text" || len(h.Resume) == 0 {
		t.Fatalf("unexpected declaration: %+v", d)
	}
	for _, tier := range []string{"read", "edit", "full"} {
		if h.Access[tier] == nil || len(h.Tools[tier]) == 0 {
			t.Errorf("tier %s missing flags or tools", tier)
		}
	}
	// The tool list shown to the owner must match the -t toolsets: edit/full grant a terminal.
	if d.Name == nil || d.Name.Zh != "Hermes" || len(h.Tools["edit"]) != 3 || h.Tools["edit"][2].Zh != "终端" || h.ToolNotes["full"].Zh == "" {
		t.Fatalf("name/tools for the Agent card: %+v %+v %+v", d.Name, h.Tools, h.ToolNotes)
	}
	// Hermes exits 1 on every failure; only the measured "No session found" text marks a lost session.
	lost := map[string]struct {
		code   int
		stderr string
		want   bool
	}{
		"deleted or unknown session": {1, "Error: No session found matching 'local-0f3a'. Use 'hermes sessions list' to see available sessions", true},
		"model endpoint unreachable": {1, "custom didn't respond in time on any of 3 attempts\n\nProvider said: Connection error.", false},
		"storage error":              {1, "Error: storage_unavailable", false},
		"resume with changed flags":  {2, "Error: Resume retains gateway session policy; creation overrides are unsupported on resume. -t/--toolsets differs", true},
		"other usage error":          {2, "Error: Unsupported gateway CLI options: --x", false},
		"interrupted":                {130, "No session found matching 'x'", false},
	}
	for name, c := range lost {
		if got := h.Means("session_missing", c.code, nil, []byte(c.stderr)); got != c.want {
			t.Errorf("%s: session_missing = %v, want %v", name, got, c.want)
		}
	}
	if !slices.Contains(h.ExitCodes[executors.ExitCapacity], 1) || !h.Means(executors.ExitCapacity, 1, nil, []byte("Error code: 429 rate_limit_error")) ||
		h.Means(executors.ExitCapacity, 1, nil, []byte("Error: storage_unavailable")) ||
		h.Means(executors.ExitCapacity, 1, nil, []byte("Error: No session found matching 'local-0f3a'")) ||
		h.Means(executors.ExitCapacity, 1, []byte("we discussed rate limit and overloaded servers"), nil) {
		t.Fatalf("unexpected capacity declaration: %v %v", h.ExitCodes, h.ExitOutput)
	}
	// The file states no wake: the plugin fills main_session from apa-wake's readiness, never a launch choice.
	if d.MainSession == nil || d.MainSession.CanWake() || d.MainSession.Launch != "" {
		t.Fatalf("main_session must declare no wake and no launch choice: %+v", d.MainSession)
	}
	// The exporter is named by the link install.sh sets in the bin directory, not a path: the declaration stays the same
	// across upgrades, and the owner turns it on in Web (confirming the declaration registers no source).
	if c := d.ConversationExport; c == nil || c.Command != "hermes-apa-export" || c.Every() != "1h" || c.Name == nil {
		t.Fatalf("conversation_export: %+v", c)
	}
	if got := executors.ExportSourceID(d.Harness); got != "src_hermes_conversations" {
		t.Fatalf("source id %s", got)
	}
}

// The plugin adds headless.check when it submits (by the apa-tools link, apa-headless/__init__.py check_command); the kernel must
// accept that shape, and 4 is the declared "gone" the check exits with (tools/dispatch.py check).
func TestSubmittedCheckIsAcceptedByKernel(t *testing.T) {
	data, err := os.ReadFile("declaration.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	body["headless"].(map[string]any)["check"] = map[string]any{"command": []string{"/usr/bin/python3", "/h/.hermes/plugins/apa-tools/check.py", "--paseo", "/bin/paseo", "{handle}"}}
	data, _ = json.Marshal(body)
	d, err := executors.ParseDeclaration(data)
	if err != nil {
		t.Fatal(err)
	}
	if argv := d.Headless.CheckArgv(`{"mech":"paseo"}`, ""); argv[len(argv)-1] != `{"mech":"paseo"}` || !slices.Contains(d.Headless.ExitCodes[executors.ExitGone], 4) {
		t.Fatalf("check argv %q, exit codes %v", argv, d.Headless.ExitCodes)
	}
}

// The plugin submits headless.command wrapped in run.py (apa-headless/__init__.py run_command): the kernel must accept that
// shape and expand {run_dir} in it; the declaration names no credential and no run context.
func TestSubmittedRunWrapperIsAcceptedByKernel(t *testing.T) {
	data, err := os.ReadFile("declaration.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	h := body["headless"].(map[string]any)
	if _, ok := h["credential"]; ok {
		t.Fatal("the declaration must not ask for a credential")
	}
	hermes := h["command"].([]any)
	h["command"] = append([]any{"/usr/bin/python3", "/h/.hermes/plugins/apa-headless/run.py", "--state", "/h/.hermes/apa-state", "--run-dir", "{run_dir}", "--"}, hermes...)
	data, _ = json.Marshal(body)
	d, err := executors.ParseDeclaration(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Headless.Command; len(got) != 7+len(hermes) || got[5] != "{run_dir}" || got[7] != "hermes" {
		t.Fatalf("command %q", got)
	}
}
