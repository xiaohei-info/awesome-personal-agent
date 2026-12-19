//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// Harness is the Agent whose executors play every role of the delivery playbooks.
const Harness = "df-play"

// Roles maps each role of design-plan, doc-plan, unit-delivery and release to its executor (all of Harness). Roles
// declared distinct_from each other get different executors.
var Roles = map[string]string{
	"planner": "df-planner", "plan_reviewer": "df-plan-rev", "acceptor": "df-acceptor", "integrator": "df-integrator",
	"implementer": "df-impl", "verifier": "df-verifier", "reviewer": "df-reviewer", "deployer": "df-deployer",
}

// WaitMax bounds every Until.
var WaitMax = 90 * time.Second

// playScript is the headless command of every executor of Harness: it hands the prompt to the test's player and prints
// what the player answers (first line: the exit code; the rest: stdout), so the test decides every turn in Go.
const playScript = `#!/bin/sh
p="$1"; shift
resp=$(printf '%%s' "$p" | curl -sS --max-time 900 -H "X-Args: $*" -H "X-Cwd: $PWD" --data-binary @- %q) || exit 70
code=$(printf '%%s\n' "$resp" | head -n 1)
printf '%%s\n' "$resp" | tail -n +2
exit "$code"
`

// Turn is one turn as the player sees it when its run starts.
type Turn struct {
	ID, Flow, Step, Executor string
	// Unit is the plan unit id when Flow is a unit (Parent its parent flow); Playbook the flow's playbook.
	Unit, Parent, Playbook string
	// Attempt counts the turns of this flow and step played so far, this one included (1 for the first).
	Attempt     int
	Obligations []flow.DerivedObligation
	Prompt      string
	Args        string // the run's other arguments, space separated (e.g. --repo=<remote>)
	Cwd         string // the run's working directory
}

// Reply is what the player does in a turn's run: report Result with the Agent's key (when not nil), then exit with
// Exit printing Stdout (default: a session line) and Stderr.
type Reply struct {
	Result *flow.Result
	Raw    string // a result as raw JSON, reported instead of Result (an older release's contract)
	Exit   int
	Stdout string
	Delay  time.Duration // how long the run stays up before it reports (lets parallel units overlap)
}

// Question is an owner question on a flow item.
type Question struct {
	Flow string
	View flow.View
}

// Rig is one isolated APA with a delivery project whose roles are played by the test.
type Rig struct {
	*baseline.Env
	Dir string
	Key string // the Agent key of Harness
	// Keys are the Agent keys of executors of other declarations (executor id → key): the player reports their turns
	// with them.
	Keys    map[string]string
	Project string
	// Scenario is what the executors play by default.
	Scenario Scenario
	// Play decides a turn; returning nil (or Play nil) plays Scenario.Default.
	Play func(Turn) *Reply
	// Owner answers a question on a flow; ok false leaves it. Nil: DefaultOwner.
	Owner func(Question) (string, bool)

	// Tolerant keeps a refused report from failing the test: in the crash drill a turn may be superseded while the
	// kernel was down.
	Tolerant bool
	// Restarts counts the times Until found the kernel gone (a commit fault killed it) and started it again.
	Restarts int

	// Tick runs on every poll of Until (e.g. to move the test clock past a wait).
	Tick func()

	mu        sync.Mutex
	restartMu sync.Mutex
	closed    atomic.Bool // the test ended: runs that call in now are refused at once
	unwatched bool
	gates     map[string]chan struct{}
	newBin    string
	attempts  map[string]int
	playing   map[string]int // parent flow → unit turns being played now
	peak      map[string]int
	flows     map[string]flow.Spec
	played    []Turn
	errs      []string
	srv       *httptest.Server
}

var (
	turnRe    = regexp.MustCompile(`flow report (itm_[0-9A-Za-z]+)`)
	anyTurnRe = regexp.MustCompile(`(itm_[0-9a-f]{16})`)
)

// Options tune NewRig.
type Options struct {
	Config   string            // extra config.yaml lines
	Roles    map[string]string // overrides of Roles (role → executor id, which must be declared in Executors)
	Extra    []string          // more executor ids of Harness
	Args     []string          // more arguments of the executors' command template (e.g. "--repo={repo}")
	ServeEnv []string          // environment of the first apa serve (the crash drill's commit fault)
	Packs    map[string]string // data packs to install before serving: "<pack>/<file>" → content
	Watchdog bool              // start the kernel again whenever it dies (the crash drill)
	Bin      string            // the apa binary of the first serve (an older release); Upgrade switches to the test build
}

// ExitCapacity is the exit code the executors declare for quota and rate limits (exit_codes.capacity).
const ExitCapacity = 76

// NewRig starts apa serve, the player and the project acc-delivery mapped to Roles with routine autonomy, where
// merge_own and deploy are automatic in the project and the Agent's card opens "Decide for me".
func NewRig(t testing.TB, o Options) *Rig {
	t.Helper()
	e := baseline.New(t)
	if o.Bin != "" {
		e.Bin["apa"], o.Bin = o.Bin, e.Bin["apa"]
	}
	e.Init()
	for name, body := range o.Packs {
		p := filepath.Join(e.Home, "packs", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.ServeEnv = o.ServeEnv
	e.ServeWith("max_subprocesses: 16\n" + o.Config)
	e.IssueCredentials()
	r := &Rig{Env: e, Dir: t.TempDir(), Keys: map[string]string{}, attempts: map[string]int{}, playing: map[string]int{}, peak: map[string]int{}, flows: map[string]flow.Spec{},
		gates: map[string]chan struct{}{}, newBin: o.Bin}
	if o.Watchdog {
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		go r.watch(stop)
	}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serveTurn))
	t.Cleanup(r.srv.Close)
	t.Cleanup(func() { r.closed.Store(true); r.openGates() }) // runs first: no run is left waiting on the player
	script := filepath.Join(r.Dir, "play.sh")
	if err := os.WriteFile(script, []byte(fmt.Sprintf(playScript, r.srv.URL+"/turn")), 0o755); err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for k, v := range Roles {
		roles[k] = v
	}
	for k, v := range o.Roles {
		roles[k] = v
	}
	var ex []map[string]any
	seen := map[string]bool{}
	for _, id := range append(values(roles), o.Extra...) {
		if !seen[id] {
			seen[id] = true
			ex = append(ex, map[string]any{"id": id, "kind": "external-cli"})
		}
	}
	headless := map[string]any{"command": append([]string{script, "{prompt}"}, o.Args...), "session": map[string]any{"extract": "$.session_id"},
		"access": map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}}}
	if o.Bin == "" { // an older release does not know the capacity keys
		headless["exit_codes"], headless["capacity_reset"] = map[string]any{"capacity": []int{ExitCapacity}}, map[string]any{"after_sec": "$.retry_after_sec"}
	}
	r.Declare(map[string]any{"harness": Harness, "headless": headless, "executors": ex})
	r.Key = e.AgentKey(Harness)
	e.SetTier(Harness, "decide")
	var p struct {
		ID string `json:"id"`
	}
	r.WebJSON("POST", "/projects", `{"name":"acc-delivery"}`, 201, &p)
	r.Project = p.ID
	r.WebOK("POST", "/projects/"+p.ID+"/repos", `{"op":"add_remote","remote":"`+e.LocalRepo+`"}`, 200)
	e.Reauth()
	r.WebOK("PUT", "/settings/autonomy", `{"preset":"routine","rows":{},"supplement":"","reason":"delivery e2e"}`, 200)
	r.Automation(roles)
	return r
}

func values(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// Automation sets the project's role mapping (role → executor, or a JSON pool) with merge_own and deploy automatic.
func (r *Rig) Automation(roles map[string]string) {
	r.T.Helper()
	b, _ := json.Marshal(map[string]any{"autonomy": map[string]string{"merge_own": "auto", "deploy": "auto"}, "role_executor": roles})
	r.WebOK("PUT", "/settings/projects/"+r.Project+"/automation", string(b), 200)
}

// Declare submits a declaration with the delegate key and confirms it on the Web.
func (r *Rig) Declare(decl map[string]any) {
	r.T.Helper()
	b, _ := json.Marshal(decl)
	res := r.Apa(r.DEL, string(b), "declare", "-")
	var out struct {
		Rev int `json:"rev"`
	}
	if res.Code != 0 || json.Unmarshal([]byte(res.Stdout), &out) != nil || out.Rev < 1 {
		r.T.Fatalf("declare %v: exit %d %s%s", decl["harness"], res.Code, res.Stdout, res.Stderr)
	}
	r.WebOK("POST", fmt.Sprintf("/settings/declarations/%s/%d/confirm", decl["harness"], out.Rev), "", 200)
}

// WebOK is an owner request on the Web; the status must be want.
func (r *Rig) WebOK(method, path, body string, want int) string {
	r.T.Helper()
	res := r.Web(method, "/v1"+path, body)
	if res.Code != want {
		r.T.Fatalf("Web %s %s: HTTP %d (want %d) %s", method, path, res.Code, want, res.Body)
	}
	return res.Body
}

// WebJSON is WebOK decoding the body into v.
func (r *Rig) WebJSON(method, path, body string, want int, v any) {
	r.T.Helper()
	if err := json.Unmarshal([]byte(r.WebOK(method, path, body, want)), v); err != nil {
		r.T.Fatalf("%s %s: %v", method, path, err)
	}
}

// AgentDo is a request with the Agent key of Harness.
func (r *Rig) AgentDo(method, path, body string) baseline.Resp {
	r.T.Helper()
	return r.APIRaw(method, "/v1"+path, body, r.Key)
}

// NewItem creates an open task in the project.
func (r *Rig) NewItem(title string) string {
	r.T.Helper()
	var it struct {
		ID string `json:"id"`
	}
	b, _ := json.Marshal(map[string]string{"kind": "task", "title": title, "phase": "open", "project": r.Project})
	r.WebJSON("POST", "/items", string(b), 201, &it)
	return it.ID
}

// Start creates an item and starts playbook on it (extra merged into the flow.start body).
func (r *Rig) Start(title, playbook string, extra map[string]any) string {
	r.T.Helper()
	id := r.NewItem(title)
	in := map[string]any{"item": id, "playbook": playbook}
	for k, v := range extra {
		in[k] = v
	}
	b, _ := json.Marshal(in)
	r.WebOK("POST", "/flows", string(b), 201)
	return id
}

// Flow reads a flow view.
func (r *Rig) Flow(id string) flow.View {
	r.T.Helper()
	var v flow.View
	r.WebJSON("GET", "/flows/"+id, "", 200, &v)
	return v
}

// Plan reads the plan view of a parent flow (all units).
func (r *Rig) Plan(id string) flow.PlanView {
	r.T.Helper()
	var v flow.PlanView
	r.WebJSON("GET", "/flows/"+id+"/plan?limit=500", "", 200, &v)
	return v
}

// Unit is the item of a plan unit.
func (r *Rig) Unit(parent, unit string) string {
	r.T.Helper()
	for _, u := range r.Plan(parent).Units {
		if u.ID == unit {
			return u.Item
		}
	}
	r.T.Fatalf("flow %s has no unit %s", parent, unit)
	return ""
}

// Until polls cond, answering owner questions on the way, for at most WaitMax.
func (r *Rig) Until(what string, cond func() bool) {
	r.T.Helper()
	deadline := time.Now().Add(WaitMax)
	for {
		r.restartMu.Lock()
		if !r.unwatched && !r.Alive() {
			r.Restart()
		}
		r.restartMu.Unlock()
		if r.Tick != nil {
			r.Tick()
		}
		r.answer()
		if cond() {
			r.failOnPlayerErrors()
			return
		}
		if time.Now().After(deadline) {
			log := r.ServiceLog()
			if len(log) > 6000 {
				log = log[len(log)-6000:]
			}
			r.T.Fatalf("did not see within %v: %s\nplayer errors: %v\nflows:\n%s\nkernel log tail: %s", WaitMax, what, r.errors(), r.Dump(), log)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// Restart starts the kernel again on the same home without the extra serve environment (the crash drill's fault).
func (r *Rig) Restart() {
	r.T.Helper()
	r.ServeEnv = nil
	r.StopKernel()
	r.StartKernelAgain()
	r.Restarts++
}

// watch starts the kernel again when it dies (a commit fault), until stop.
func (r *Rig) watch(stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(100 * time.Millisecond):
		}
		r.restartMu.Lock()
		if !r.unwatched && !r.Alive() {
			r.Restart()
		}
		r.restartMu.Unlock()
	}
}

// Unwatch stops restarting the kernel when it is gone (before the test stops it on purpose).
func (r *Rig) Unwatch() {
	r.restartMu.Lock()
	r.unwatched = true
	r.restartMu.Unlock()
}

// Upgrade stops the kernel of the older binary given in Options.Bin and serves the same home with the test build.
func (r *Rig) Upgrade() {
	r.T.Helper()
	r.StopKernel()
	r.Bin["apa"] = r.newBin
	r.StartKernelAgain()
}

// Gate blocks the calling player until Open(name).
func (r *Rig) Gate(name string) {
	r.mu.Lock()
	ch, ok := r.gates[name]
	if !ok {
		ch = make(chan struct{})
		r.gates[name] = ch
	}
	r.mu.Unlock()
	<-ch
}

// Open releases Gate(name), now and later.
func (r *Rig) Open(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.gates[name]; !ok {
		ch = make(chan struct{})
		close(ch)
		r.gates[name] = ch
	} else {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

func (r *Rig) openGates() {
	r.mu.Lock()
	var names []string
	for n := range r.gates {
		names = append(names, n)
	}
	r.mu.Unlock()
	for _, n := range names {
		r.Open(n)
	}
}

// Phase waits until the flow is in phase.
func (r *Rig) Phase(id, phase string) flow.View {
	r.T.Helper()
	var v flow.View
	r.Until("flow "+id+" in phase "+phase, func() bool { v = r.Flow(id); return string(v.Phase) == phase })
	return v
}

// ToReview waits for the flow at the release train station, lets the quiet window pass and waits until the release
// carries the flow to the owner's review.
func (r *Rig) ToReview(id string) {
	r.T.Helper()
	r.AtStation(id)
	r.TCAdvance(31 * 60)
	r.Phase(id, "review")
}

// AtStation waits until the flow waits for the release train.
func (r *Rig) AtStation(id string) {
	r.T.Helper()
	r.Until("flow "+id+" at the release train station", func() bool {
		w := r.Flow(id).Flow.State.Wait
		return w != nil && w.Kind == flow.WaitTrain
	})
}

func (r *Rig) failOnPlayerErrors() {
	r.T.Helper()
	if errs := r.errors(); len(errs) > 0 {
		r.T.Fatalf("player errors: %s", strings.Join(errs, "\n"))
	}
}

func (r *Rig) errors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errs...)
}

func (r *Rig) fail(format string, a ...any) {
	r.mu.Lock()
	r.errs = append(r.errs, fmt.Sprintf(format, a...))
	r.mu.Unlock()
}

// answer lets the owner answer every open question on a flow.
func (r *Rig) answer() {
	var l struct {
		Flows []flow.Summary `json:"flows"`
	}
	res, err := r.TryWeb("GET", "/v1/flows", "", nil)
	if err != nil || res.Code != 200 || json.Unmarshal([]byte(res.Body), &l) != nil {
		return
	}
	for _, s := range l.Flows {
		if s.Phase != "needs_input" {
			continue
		}
		var v flow.View
		res, err := r.TryWeb("GET", "/v1/flows/"+s.ID, "", nil)
		if err != nil || res.Code != 200 || json.Unmarshal([]byte(res.Body), &v) != nil || v.Ask == nil || v.Ask.Resolution != nil {
			continue
		}
		owner := r.Owner
		if owner == nil {
			owner = DefaultOwner
		}
		choice, ok := owner(Question{Flow: s.ID, View: v})
		if !ok {
			continue
		}
		b, _ := json.Marshal(map[string]string{"choice": choice})
		if res, err := r.Retry("POST", "/v1/items/"+s.ID+"/decide", string(b), "", fmt.Sprintf("df-decide-%s-%d", s.ID, v.UpdatedAt.UnixNano())); err != nil || res.Code != 200 {
			r.fail("owner answer %s on %s: %v HTTP %d %s", choice, s.ID, err, res.Code, res.Body)
		}
	}
}

// Dump describes every flow (phase, step, wait, question, last turn) for failure messages.
func (r *Rig) Dump() string {
	var l struct {
		Flows []flow.Summary `json:"flows"`
	}
	res := r.Web("GET", "/v1/flows", "")
	if json.Unmarshal([]byte(res.Body), &l) != nil {
		return res.Body
	}
	var b strings.Builder
	for _, s := range l.Flows {
		var v flow.View
		_ = json.Unmarshal([]byte(r.Web("GET", "/v1/flows/"+s.ID, "").Body), &v)
		ask, last := "", ""
		if v.Ask != nil {
			ask = fmt.Sprintf("%s %v", v.Ask.Code, v.Ask.Params)
		}
		if n := len(v.Turns); n > 0 {
			last = fmt.Sprintf("%+v", v.Turns[n-1])
		}
		w, _ := json.Marshal(v.Flow.State.Wait)
		fmt.Fprintf(&b, "  %s %s %s unit=%s step=%s turns=%d wait=%s ask=%s last=%s\n", s.ID, s.Playbook, v.Phase, v.Flow.Unit, v.Flow.State.Step, v.Flow.State.Turns, w, ask, last)
	}
	return b.String()
}

// DefaultOwner takes the first option of a flow decision (confirm: start on the plan) and leaves anything else.
func DefaultOwner(q Question) (string, bool) {
	a := q.View.Ask
	if a.Code == "flow_decision" && len(a.Options) > 0 {
		return a.Options[0].ID, true
	}
	return "", false
}

// Played returns the turns played so far.
func (r *Rig) Played() []Turn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Turn(nil), r.played...)
}

// Peak is the most unit turns of a parent flow played at once.
func (r *Rig) Peak(parent string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peak[parent]
}

// Attempts is how many turns of a flow's step were played.
func (r *Rig) Attempts(flowID, step string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts[flowID+"/"+step]
}

// spec is the flow's spec as first read: only its static parts (unit, parent flow, playbook) are used.
func (r *Rig) spec(id string) (flow.Spec, bool) {
	r.mu.Lock()
	sp, ok := r.flows[id]
	r.mu.Unlock()
	if ok {
		return sp, true
	}
	res, err := r.Retry("GET", "/v1/flows/"+url.PathEscape(id), "", "", "")
	var v flow.View
	if err != nil || res.Code != 200 || json.Unmarshal([]byte(res.Body), &v) != nil {
		return flow.Spec{}, false
	}
	r.mu.Lock()
	r.flows[id] = v.Flow
	r.mu.Unlock()
	return v.Flow, true
}

// serveTurn is the player: one request per run.
func (r *Rig) serveTurn(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	prompt := string(body)
	if r.closed.Load() {
		fmt.Fprint(w, "3\n")
		return
	}
	m := turnRe.FindStringSubmatch(prompt)
	if m == nil { // a cross-host turn's prompt names the turn first
		m = anyTurnRe.FindStringSubmatch(prompt)
	}
	if m == nil {
		r.fail("a run without a flow turn: %.200s", prompt)
		fmt.Fprint(w, "3\n")
		return
	}
	var ti struct {
		Item struct {
			Spec struct {
				Turn flow.TurnSpec `json:"turn"`
			} `json:"spec"`
		} `json:"item"`
	}
	res, err := r.Retry("GET", "/v1/items/"+m[1], "", r.Key, "")
	if err != nil || res.Code != 200 || json.Unmarshal([]byte(res.Body), &ti) != nil || ti.Item.Spec.Turn.Flow == "" {
		r.fail("turn %s: %v HTTP %d %s", m[1], err, res.Code, res.Body)
		fmt.Fprint(w, "3\n")
		return
	}
	ts := ti.Item.Spec.Turn
	var ob flow.TurnObligationsView // an older release has no obligations (404)
	if res, err := r.Retry("GET", "/v1/turns/"+m[1]+"/obligations", "", r.Key, ""); err == nil && res.Code == 200 {
		_ = json.Unmarshal([]byte(res.Body), &ob)
	}
	sp, _ := r.spec(ts.Flow)
	t := Turn{ID: m[1], Flow: ts.Flow, Step: ts.Step, Executor: ts.Executor, Unit: sp.Unit, Parent: sp.ParentFlow, Playbook: sp.Playbook,
		Obligations: ob.Obligations, Prompt: prompt, Args: req.Header.Get("X-Args"), Cwd: req.Header.Get("X-Cwd")}
	r.mu.Lock()
	r.attempts[t.Flow+"/"+t.Step]++
	t.Attempt = r.attempts[t.Flow+"/"+t.Step]
	r.played = append(r.played, t)
	if t.Parent != "" {
		r.playing[t.Parent]++
		r.peak[t.Parent] = max(r.peak[t.Parent], r.playing[t.Parent])
	}
	r.mu.Unlock()
	defer func() {
		if t.Parent != "" {
			r.mu.Lock()
			r.playing[t.Parent]--
			r.mu.Unlock()
		}
	}()
	var rep *Reply
	if r.Play != nil {
		rep = r.Play(t)
	}
	if rep == nil {
		rep = &Reply{Result: r.Scenario.Default(t)}
	}
	time.Sleep(rep.Delay)
	if rep.Result != nil || rep.Raw != "" {
		b, _ := json.Marshal(rep.Result)
		if rep.Raw != "" {
			b = []byte(rep.Raw)
		}
		key := r.Key
		if k := r.Keys[t.Executor]; k != "" {
			key = k
		}
		res, err := r.Retry("POST", "/v1/turns/"+t.ID+"/result", string(b), key, fmt.Sprintf("df-report-%s-%d", t.ID, t.Attempt))
		if (err != nil || res.Code != 200) && !r.Tolerant {
			r.fail("report %s (%s/%s #%d): %v HTTP %d %s", t.ID, t.Flow, t.Step, t.Attempt, err, res.Code, res.Body)
		}
	}
	out := rep.Stdout
	if out == "" && rep.Exit == 0 {
		out = `{"session_id":"df-` + t.ID + `","outcome":"done"}`
	}
	fmt.Fprintf(w, "%d\n%s", rep.Exit, out)
}

// Retry sends a request (token empty: the owner's Web session; key non-empty: the Idempotency-Key) and sends it again
// with the same key while the kernel is unreachable or answers 5xx, for at most WaitMax: a lost reply is retried as a
// client would. It never fails the test, so the player can use it.
func (r *Rig) Retry(method, path, body, token, key string) (baseline.Resp, error) {
	hdr := map[string]string{}
	if key != "" {
		hdr["Idempotency-Key"] = key
	}
	deadline := time.Now().Add(WaitMax)
	for {
		var res baseline.Resp
		var err error
		if token == "" {
			res, err = r.TryWeb(method, path, body, hdr)
		} else {
			res, err = r.TryAPI(method, path, body, token, hdr)
		}
		if err == nil && res.Code < 500 || time.Now().After(deadline) || r.closed.Load() {
			return res, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Report reports a result for a turn with the Agent's key (outside the player), returning the HTTP response.
func (r *Rig) Report(turn string, res flow.Result) baseline.Resp {
	r.T.Helper()
	b, _ := json.Marshal(res)
	return r.AgentDo("POST", "/turns/"+turn+"/result", string(b))
}
