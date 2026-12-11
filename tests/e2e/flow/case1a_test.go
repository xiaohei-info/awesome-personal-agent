//go:build e2e

package flow

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

const waitMax = 60 * time.Second

// accFlowPack is a data pack with the source rule of Case 1A: a chat mention starts a coordinator flow led by the main
// executor; the criterion is the pack prompt reply-in-thread.
var accFlowPack = map[string]string{
	"pack.yaml": `name: acc-flow
version: 1.0.0
description: Case 1A acceptance pack
source_rules:
  - id: mention-flow
    match: {source_type: acc-chat, event_type: [chat.mention]}
    then: start_flow
    flow: {coordinator: main, until_template: reply-in-thread}
`,
	"prompts/reply-in-thread.md": "---\nagent: task\n---\nThe review verdict is posted back in the chat thread.\n",
}

// chatScript is a script source: each run prints the events in out-<source>.jsonl, then a cursor line.
const chatScript = `#!/bin/sh
D="$1"; S="$2"
cat > /dev/null
[ -f "$D/out-$S.jsonl" ] && cat "$D/out-$S.jsonl"
echo '{"cursor":"'"$(date +%s%N)"'"}'
`

type fx struct {
	*baseline.Env
	t   *testing.T
	w   string
	key string // the main Agent's own key (the coordinator in the main session)
}

func (f *fx) webOK(method, path, body string, want int) string {
	f.t.Helper()
	r := f.Web(method, "/v1"+path, body)
	if r.Code != want {
		f.t.Fatalf("Web %s %s: HTTP %d (want %d) %s", method, path, r.Code, want, r.Body)
	}
	return r.Body
}

func (f *fx) apa(token, stdin string, want int, args ...string) string {
	f.t.Helper()
	r := f.Apa(token, stdin, args...)
	if r.Code != want {
		f.t.Fatalf("apa %s: exit %d (want %d)\n%s%s", strings.Join(args, " "), r.Code, want, r.Stdout, r.Stderr)
	}
	return r.Stdout
}

func (f *fx) until(what string, cond func() bool) {
	f.t.Helper()
	if !f.WaitFor(waitMax, cond) {
		log := f.ServiceLog()
		if len(log) > 4000 {
			log = log[len(log)-4000:]
		}
		f.t.Fatalf("did not see within %v: %s\nkernel log tail: %s", waitMax, what, log)
	}
}

func (f *fx) step(name string, fn func()) {
	f.t.Helper()
	parent := f.t
	ok := parent.Run(name, func(t *testing.T) {
		f.t, f.Env.T = t, t
		defer func() { f.t, f.Env.T = parent, parent }()
		fn()
	})
	if !ok {
		parent.Fatalf("%s failed; the flow does not go on", name)
	}
}

type flowView struct {
	ID    string `json:"id"`
	Phase string `json:"phase"`
	Flow  struct {
		Coordinator string `json:"coordinator"`
		State       struct {
			Gen       int      `json:"gen"`
			Turns     int      `json:"turns"`
			Delivered []string `json:"delivered"`
			Turn      *struct {
				ID string `json:"id"`
			} `json:"turn"`
			Wait *struct {
				Kind     string   `json:"kind"`
				Children []string `json:"children"`
			} `json:"wait"`
		} `json:"state"`
	} `json:"flow"`
	Turns []struct {
		ID         string `json:"id"`
		Conclusion string `json:"conclusion"`
	} `json:"turns"`
	Permits []struct {
		Effect string `json:"effect"`
		State  string `json:"state"`
		Via    string `json:"via"`
	} `json:"permits"`
	Guaranteed bool `json:"guaranteed"`
}

func (f *fx) flow(id string) flowView {
	f.t.Helper()
	var v flowView
	if err := json.Unmarshal([]byte(f.webOK("GET", "/flows/"+id, "", 200)), &v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

type flowSummary struct {
	ID string `json:"id"`
}

func (f *fx) flows() []flowSummary {
	f.t.Helper()
	var out struct {
		Flows []flowSummary `json:"flows"`
	}
	if err := json.Unmarshal([]byte(f.webOK("GET", "/flows", "", 200)), &out); err != nil {
		f.t.Fatal(err)
	}
	return out.Flows
}

type delivery struct {
	ID    string `json:"id"`
	Class string `json:"class"`
	Item  string `json:"item"`
	Run   string `json:"run"`
	Turn  string `json:"turn"`
	Flow  string `json:"flow"`
	Text  string `json:"text"`
	Ver   int64  `json:"version"`
}

// claim plays the gateway plugin with the main Agent's key: one delivery or nil.
func (f *fx) claim() *delivery {
	f.t.Helper()
	r := f.APIRaw("GET", "/v1/deliveries/next?wait=1", "", f.key)
	if r.Code == 204 {
		return nil
	}
	if r.Code != 200 {
		f.t.Fatalf("claim: HTTP %d %s", r.Code, r.Body)
	}
	var d delivery
	if err := json.Unmarshal([]byte(r.Body), &d); err != nil {
		f.t.Fatal(err)
	}
	if ack := f.APIRaw("POST", "/v1/deliveries/"+url.PathEscape(d.ID)+"/ack", fmt.Sprintf(`{"version":%d,"external_ref":"main-session"}`, d.Ver), f.key); ack.Code != 200 {
		f.t.Fatalf("ack %s: HTTP %d %s", d.ID, ack.Code, ack.Body)
	}
	return &d
}

// countDeliveries counts the deliveries whose id starts with prefix, read from the ledger.
func (f *fx) countDeliveries(prefix string) int {
	f.t.Helper()
	out, err := exec.Command("sqlite3", "-readonly", filepath.Join(f.Home, "ledger.db"),
		fmt.Sprintf(`SELECT COUNT(*) FROM delivery_delivery WHERE substr(id, 1, %d) = '%s'`, len(prefix), prefix)).CombinedOutput()
	if err != nil {
		f.t.Fatalf("sqlite3: %v %s", err, out)
	}
	var n int
	fmt.Sscan(strings.TrimSpace(string(out)), &n)
	return n
}

// Case 1A (W29 design §10.2): a chat mention → source rule start_flow → a coordinator flow led by the main executor,
// woken in the main session; the coordinator gets a permit to reply, delegates a review and waits; the review's
// result is not pushed (no delegation: delivery) and comes back in exactly one new wake turn; the coordinator replies
// and the rule-started flow ends done.
func TestCase1AMentionFlow(t *testing.T) {
	e := baseline.New(t)
	e.Init()
	for name, body := range accFlowPack {
		p := filepath.Join(e.Home, "packs", "acc-flow", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.Serve()
	e.IssueCredentials()
	e.CreateProjects()
	e.WireEndpoints()
	e.DeclareStubHarness()
	f := &fx{Env: e, t: t, w: t.TempDir()}
	var flowID, t1, t2, child string

	f.step("setup: the main executor wakes the main session; routine autonomy; the rule is on", func() {
		decl, _ := json.Marshal(map[string]any{"harness": "acc-main",
			"headless": map[string]any{"command": []string{e.Bin["stub-harness"], "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
				"access": map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}}},
			"main_session": map[string]any{"launch": "wake"},
			"executors":    []map[string]any{{"id": "acc-main", "kind": "external-cli"}}})
		var out struct {
			Rev int `json:"rev"`
		}
		if err := json.Unmarshal([]byte(f.apa(e.DEL, string(decl), 0, "declare", "-")), &out); err != nil || out.Rev < 1 {
			t.Fatalf("declare acc-main: %v", err)
		}
		f.webOK("POST", "/settings/declarations/acc-main/"+fmt.Sprint(out.Rev)+"/confirm", "", 200)
		f.key = e.AgentKey("acc-main")
		e.SetTier("acc-main", "decide")
		f.webOK("PUT", "/settings/policy", `{"main_executor":"acc-main","default_executor":"work-host.cli"}`, 200)
		e.Reauth()
		f.webOK("PUT", "/settings/autonomy", `{"preset":"routine","rows":{},"supplement":"","reason":"case 1a"}`, 200)
		f.webOK("PATCH", "/rules/"+url.PathEscape("acc-flow/source_rules/mention-flow")+"/mode", `{"mode":"auto"}`, 200)
		script := filepath.Join(f.w, "chat.sh")
		if err := os.WriteFile(script, []byte(chatScript), 0o755); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"id": "src_chat", "name": "src_chat", "type": "script", "source_type": "acc-chat", "dedupe_domain": "chat",
			"command": "/bin/sh " + script + " " + f.w + " src_chat", "schedule": "1s", "timeout": 30})
		f.webOK("POST", "/sources", string(body), 201)
	})

	f.step("1-2: the mention starts one flow, the first turn wakes the main session", func() {
		line := fmt.Sprintf(`{"id":"m1","type":"chat.mention","subject":"@me please get PR 12 reviewed","summary":"review PR 12 and answer here","occurred_at":%q,"correlation_keys":["chat:thread:t1","chat:msg:m1"]}`,
			time.Now().UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(f.w, "out-src_chat.jsonl"), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.until("a flow started from the mention", func() bool { return len(f.flows()) == 1 })
		_ = os.WriteFile(filepath.Join(f.w, "out-src_chat.jsonl"), nil, 0o644)
		flowID = f.flows()[0].ID
		if v := f.flow(flowID); v.Flow.Coordinator != "acc-main" {
			t.Fatalf("coordinator %q, want the main executor", v.Flow.Coordinator)
		}
		var d *delivery
		f.until("the wake delivery of turn 1", func() bool { d = f.claim(); return d != nil && d.Turn != "" })
		t1 = d.Turn
		if d.Class != "wake" || d.Flow != flowID || !strings.Contains(d.Text, "apa flow report "+t1) {
			t.Fatalf("turn 1 delivery: %+v", d)
		}
		if got := f.flow(flowID); got.Phase != "open" || got.Flow.State.Turn == nil || got.Flow.State.Turn.ID != t1 || !got.Guaranteed {
			t.Fatalf("flow after turn 1 started: %+v", got)
		}
		if brief := f.apa(f.key, "", 0, "item", "show", t1); !strings.Contains(brief, "The review verdict is posted back") {
			t.Fatalf("turn 1 brief lacks the criterion: %s", brief)
		}
	})

	f.step("3: the coordinator gets a reply permit, delegates a review and waits for it", func() {
		var p struct {
			State string `json:"state"`
			Via   string `json:"via"`
		}
		if err := json.Unmarshal([]byte(f.apa(f.key, "", 0, "flow", "permit", flowID, "--effect", "notify_external", "--subject", "chat:thread:t1")), &p); err != nil ||
			p.State != "granted" || p.Via != "autonomy" {
			t.Fatalf("reply permit: %+v %v", p, err)
		}
		out := f.apa(f.key, "", 0, "delegate", "--parent", flowID, "--assignee", "work-host.cli", "--start", "--title", "review PR 12 STUB_MODE=summary-only")
		var c struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(out), &c); err != nil || c.ID == "" {
			t.Fatalf("delegate: %s", out)
		}
		child = c.ID
		if got := f.flow(flowID); got.Phase != "open" {
			t.Fatalf("delegating moved the flow to %s", got.Phase)
		}
		f.apa(f.key, `{"conclusion":"wait","summary":"asked work-host to review PR 12","progress":{"progressed":true,"actions":["delegated the review"]},"wait":{"children":"all"}}`,
			0, "flow", "report", t1, "--file", "-")
	})

	f.step("4: the review ends; no delegation result is pushed; exactly one new turn carries it", func() {
		f.until("turn 2 started after the review", func() bool { return f.flow(flowID).Flow.State.Turns == 2 })
		var d *delivery
		f.until("the wake delivery of turn 2", func() bool { d = f.claim(); return d != nil && d.Turn != "" && d.Turn != t1 })
		t2 = d.Turn
		if n := f.countDeliveries("delegation:"); n != 0 {
			t.Fatalf("delegation result deliveries = %d, want 0", n)
		}
		if brief := f.apa(f.key, "", 0, "item", "show", t2); !strings.Contains(brief, child) {
			t.Fatalf("turn 2 brief lacks the review outcome: %s", brief)
		}
		if got := f.flow(flowID); len(got.Flow.State.Delivered) != 1 || !got.Guaranteed {
			t.Fatalf("flow after turn 2 started: %+v", got)
		}
	})

	f.step("5: the coordinator replies with the reply permit and finishes; the rule-started flow is done", func() {
		f.apa(f.key, `{"conclusion":"done","summary":"posted the review verdict in the thread","verification":"reply message in chat:thread:t1","progress":{"progressed":true}}`,
			0, "flow", "report", t2, "--file", "-")
		f.until("the flow is done", func() bool { return f.flow(flowID).Phase == "done" })
		v := f.flow(flowID)
		if len(v.Permits) != 1 || v.Permits[0].Effect != "notify_external" || len(v.Turns) != 2 {
			t.Fatalf("finished flow: %+v", v)
		}
		if n := f.countDeliveries("wake_"); n != 2 {
			t.Fatalf("wake deliveries of the flow = %d, want 2", n)
		}
		if f.claim() != nil {
			t.Fatal("a third wake after the flow finished")
		}
	})
}
