package headless_test

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	kcontext "github.com/xiaohei-info/awesome-personal-agent/kernel/context"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
)

// The shipped Alma declaration must be accepted by the kernel's own parser,
// with read/edit/full tiers, session/resume, cancel, usage.json, and exit codes.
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
	if d.Harness != "alma" || h.Session.Extract != "$.session_id" || h.FinalText != "$.text" || len(h.Resume) == 0 {
		t.Fatalf("unexpected declaration: %+v", d)
	}
	if h.Usage == nil || h.Usage.File != "usage.json" || h.Usage.Input != "$.input_tokens" || h.Usage.Output != "$.output_tokens" {
		t.Fatalf("unexpected usage contract: %+v", h.Usage)
	}
	if h.Cancel == nil || len(h.Cancel.Command) == 0 {
		t.Fatalf("cancel command must be declared: %+v", h.Cancel)
	}
	for _, tier := range []string{"read", "edit", "full"} {
		if h.Access[tier] == nil || len(h.Tools[tier]) == 0 {
			t.Errorf("tier %s missing flags or tools", tier)
		}
	}
	if d.Name == nil || d.Name.Zh != "Alma" || d.Name.En != "Alma" || len(h.Tools["edit"]) != 3 || len(h.Tools["full"]) != 4 || h.ToolNotes["full"].Zh == "" {
		t.Fatalf("name/tools for the Agent card: %+v %+v %+v", d.Name, h.Tools, h.ToolNotes)
	}
	if !slices.Contains(h.ExitCodes[executors.ExitUnreachable], 75) || !slices.Contains(h.ExitCodes[executors.ExitGone], 4) || !slices.Contains(h.ExitCodes[executors.ExitCapacity], 1) {
		t.Fatalf("unexpected exit codes: %v", h.ExitCodes)
	}
	if !h.Means(executors.ExitCapacity, 1, nil, []byte("HTTP 429 Too Many Requests")) ||
		h.Means(executors.ExitCapacity, 1, nil, []byte("Error: model timeout")) ||
		h.Means(executors.ExitCapacity, 1, []byte("discussed rate limit and quota exceeded"), nil) {
		t.Fatalf("capacity matching failed: %v", h.ExitOutput[executors.ExitCapacity])
	}

	cases := map[string]struct {
		code   int
		stderr string
		want   bool
	}{
		"deleted thread":   {2, "Error: Thread not found: th_123 (session_missing)", true},
		"other error":      {1, "Error: model timeout", false},
		"alma unreachable": {75, "Alma server unreachable at http://127.0.0.1:23001", false},
		"wrong code":       {1, "Thread not found", false},
	}
	for name, c := range cases {
		if got := h.Means("session_missing", c.code, nil, []byte(c.stderr)); got != c.want {
			t.Errorf("%s: session_missing = %v, want %v", name, got, c.want)
		}
	}

	// File itself declares no wake; the plugin fills main_session dynamically at submission time.
	if d.MainSession == nil || d.MainSession.CanWake() || d.MainSession.Launch != "" {
		t.Fatalf("main_session must declare no wake and no launch choice: %+v", d.MainSession)
	}
	// The exporter is named by the link install.sh sets in the bin directory, not a path: the declaration stays the same
	// across upgrades, and the owner turns it on in Web (confirming the declaration registers no source).
	if c := d.ConversationExport; c == nil || c.Command != "alma-apa-export" || c.Every() != "1h" || c.Name == nil {
		t.Fatalf("conversation_export: %+v", c)
	}
	if got := executors.ExportSourceID(d.Harness); got != "src_alma_conversations" {
		t.Fatalf("source id %s", got)
	}
}

// The plugin adds overrides.model with the models discovered from Alma; the kernel must accept it.
func TestDeclarationWithModelOverrideIsAccepted(t *testing.T) {
	data, err := os.ReadFile("declaration.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	choices := []string{"local:llama-3", "magpie:claude-haiku-5-5"}
	body["overrides"] = map[string]any{"model": map[string]any{
		"label": map[string]string{"zh": "模型", "en": "Model"}, "args": []string{"--model", "{model}"}, "choices": choices, "role": "model",
	}}
	data, _ = json.Marshal(body)
	d, err := executors.ParseDeclaration(data)
	if err != nil {
		t.Fatal(err)
	}
	o := d.Overrides["model"]
	if o.Role != executors.RoleModel || !slices.Equal(o.Choices, choices) || !slices.Equal(o.Args, []string{"--model", "{model}"}) {
		t.Fatalf("unexpected override: %+v", o)
	}
	if err := d.CheckOverrides(map[string]string{"model": "magpie:claude-haiku-5-5"}); err != nil {
		t.Fatal(err)
	}
}

// The injector reports the standing-instruction version it ships with; it must follow the kernel's.
func TestInstructionVersionMatchesKernel(t *testing.T) {
	src, err := os.ReadFile("../lib/inject.mjs")
	if err != nil {
		t.Fatal(err)
	}
	want := "export const INSTRUCTION_VERSION = " + strconv.Itoa(kcontext.InstructionVersion) + ";"
	if !strings.Contains(string(src), want) {
		t.Fatalf("lib/inject.mjs must declare %q", want)
	}
}
