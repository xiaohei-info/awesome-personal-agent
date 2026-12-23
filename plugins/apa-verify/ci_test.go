package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// platform is a local stand-in for the hosting API, answering with recorded response shapes.
type platform struct {
	mu        sync.Mutex
	headAt    time.Time
	runs      []map[string]any
	statuses  []map[string]any
	required  []string
	pulls     bool
	mergeable any // true, false or nil
	baseSHA   string
	status    int // forced status for every request, 0 = normal
	header    http.Header
	tokens    []string
}

const head = "0123456789abcdef0123456789abcdef01234567"

func (p *platform) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.tokens = append(p.tokens, r.Header.Get("Authorization"))
		if p.status != 0 {
			for k, v := range p.header {
				w.Header()[k] = v
			}
			w.WriteHeader(p.status)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		var v any
		switch path := r.URL.Path; {
		case path == "/repos/o/r":
			v = map[string]any{"default_branch": "main"}
		case path == "/repos/o/r/branches/apa/itm_u":
			v = map[string]any{"commit": map[string]any{"sha": head, "commit": map[string]any{"committer": map[string]any{"date": p.headAt}}}}
		case path == "/repos/o/r/branches/apa/itm_root-integration":
			v = map[string]any{"protection": map[string]any{"required_status_checks": map[string]any{"contexts": p.required}}}
		case path == "/repos/o/r/commits/"+head+"/check-runs":
			v = map[string]any{"check_runs": page(r, p.runs), "total_count": len(p.runs)}
		case path == "/repos/o/r/commits/"+head+"/status":
			v = map[string]any{"statuses": page(r, p.statuses), "total_count": len(p.statuses)}
		case path == "/repos/o/r/pulls":
			if q := r.URL.Query(); q.Get("head") != "o:apa/itm_u" || q.Get("base") != "apa/itm_root-integration" {
				t.Errorf("pull query %v", q)
			}
			v = []any{}
			if p.pulls {
				v = []any{map[string]any{"number": 7}}
			}
		case path == "/repos/o/r/pulls/7":
			state := "clean"
			if p.mergeable == false {
				state = "dirty"
			}
			v = map[string]any{"mergeable": p.mergeable, "mergeable_state": state, "base": map[string]any{"sha": p.baseSHA}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	tokenFor = func(string) string { return "tok" }
	t.Cleanup(func() { tokenFor = func(string) string { return "" } })
	return srv.URL
}

// page answers one page of a list as the API does: per_page entries (30 when not asked) of page (1 when not asked).
func page(r *http.Request, all []map[string]any) []map[string]any {
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, n = cmp.Or(size, 30), cmp.Or(n, 1)
	lo, hi := min((n-1)*size, len(all)), min(n*size, len(all))
	return append([]map[string]any{}, all[lo:hi]...)
}

func checkRun(name, status, conclusion, title string) map[string]any {
	return map[string]any{"name": name, "status": status, "conclusion": conclusion, "html_url": "https://ci.invalid/" + name,
		"output": map[string]any{"title": title, "summary": ""}}
}

func ciInput(t *testing.T) string {
	return writeInput(t, map[string]any{"item": "itm_u", "step": "verify", "repo": "git@github.com:o/r.git",
		"base_branch": "apa/itm_root-integration", "unit": map[string]any{"id": "u", "repo": "git@github.com:o/r.git"}})
}

func ciRun(t *testing.T, api string, extra ...string) cli {
	return runCLI(append([]string{"ci", "--input", ciInput(t), "--api-url", api, "--block", "0"}, extra...)...)
}

func TestCIPassFailAndPending(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now()}
	api := p.serve(t)

	p.runs = []map[string]any{checkRun("test", "completed", "success", ""), checkRun("lint", "completed", "skipped", "")}
	p.statuses = []map[string]any{{"context": "deploy/preview", "state": "success"}}
	r := ciRun(t, api).last(t)
	if r.Conclusion != "advance" || !strings.Contains(r.Verification, "ci:test=pass@"+head) || !r.Progress.Progressed {
		t.Fatalf("pass: %+v", r)
	}
	if p.tokens[0] != "Bearer tok" {
		t.Errorf("the platform CLI's token is sent: %q", p.tokens[0])
	}

	p.runs[0] = checkRun("test", "completed", "failure", "TestA failed at 10:00:01")
	r = ciRun(t, api).last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || !strings.HasPrefix(r.Findings[0].ID, "ci:") ||
		r.Findings[0].Severity != "blocker" || r.Findings[0].Status != "open" {
		t.Fatalf("fail: %+v", r)
	}
	first := r.Findings[0].ID
	p.runs[0] = checkRun("test", "completed", "failure", "TestA failed at 11:59:59")
	if id := ciRun(t, api).last(t).Findings[0].ID; id != first {
		t.Errorf("the same failure later keeps its id: %s vs %s", id, first)
	}
	p.runs[1] = checkRun("lint", "completed", "failure", "gofmt")
	if id := ciRun(t, api).last(t).Findings[0].ID; id == first {
		t.Errorf("a new failing job gives a new id")
	}

	p.runs = []map[string]any{checkRun("test", "in_progress", "", "")}
	p.statuses = nil
	r = ciRun(t, api).last(t)
	if r.Conclusion != "wait" || r.Wait == nil || r.Progress.Progressed {
		t.Fatalf("pending: %+v", r)
	}
}

// A failing check or status beyond the first page still fails CI.
func TestCIReadsEveryPage(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now()}
	api := p.serve(t)
	for i := range 2*perPage + 5 {
		p.runs = append(p.runs, checkRun(fmt.Sprintf("job-%03d", i), "completed", "success", ""))
		p.statuses = append(p.statuses, map[string]any{"context": fmt.Sprintf("status-%03d", i), "state": "success"})
	}
	if r := ciRun(t, api).last(t); r.Conclusion != "advance" {
		t.Fatalf("all pass: %+v", r)
	}
	p.runs[2*perPage+3] = checkRun("job-late", "completed", "failure", "boom")
	r := ciRun(t, api).last(t)
	if r.Conclusion != "again" || !strings.Contains(r.Findings[0].Evidence, "job-late: boom") {
		t.Fatalf("a failing check run on page 3: %+v", r)
	}
	p.runs[2*perPage+3] = checkRun("job-late", "completed", "success", "")
	p.statuses[perPage+1] = map[string]any{"context": "status-late", "state": "failure", "description": "red"}
	if r := ciRun(t, api).last(t); r.Conclusion != "again" || !strings.Contains(r.Findings[0].Evidence, "status-late: red") {
		t.Fatalf("a failing status on page 2: %+v", r)
	}
}

func TestCIPollsUntilPendingSettles(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now(), runs: []map[string]any{checkRun("test", "queued", "", "")}}
	api := p.serve(t)
	go func() {
		time.Sleep(30 * time.Millisecond)
		p.mu.Lock()
		p.runs = []map[string]any{checkRun("test", "completed", "success", "")}
		p.mu.Unlock()
	}()
	r := runCLI("ci", "--input", ciInput(t), "--api-url", api, "--block", "5s", "--poll", "10ms").last(t)
	if r.Conclusion != "advance" {
		t.Fatalf("a check finishing while polling passes: %+v", r)
	}
}

func TestCIRequiredOnlyAndNoChecks(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now(), required: []string{"test"}, runs: []map[string]any{checkRun("optional", "completed", "failure", "x")}}
	api := p.serve(t)
	if r := ciRun(t, api, "--required-only").last(t); r.Conclusion != "wait" {
		t.Fatalf("a required check not reported yet is pending, the optional failure ignored: %+v", r)
	}
	p.runs = append(p.runs, checkRun("test", "completed", "success", ""))
	if r := ciRun(t, api, "--required-only").last(t); r.Conclusion != "advance" || strings.Contains(r.Verification, "optional") {
		t.Fatalf("required pass: %+v", r)
	}

	p.runs, p.required = nil, nil
	if r := ciRun(t, api).last(t); r.Conclusion != "wait" {
		t.Fatalf("no checks yet is pending: %+v", r)
	}
	p.headAt = time.Now().Add(-time.Hour)
	if r := ciRun(t, api, "--none-after", "10m").last(t); r.Conclusion != "again" || len(r.Findings) != 1 {
		t.Fatalf("no checks after --none-after fails: %+v", r)
	}
}

func TestCIMergeConflict(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now(), runs: []map[string]any{checkRun("test", "completed", "success", "")}, pulls: true}
	api := p.serve(t)
	p.mergeable = false
	r := ciRun(t, api).last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || !strings.HasPrefix(r.Findings[0].ID, "conflict:") {
		t.Fatalf("conflict: %+v", r)
	}
	p.baseSHA = "1111111111111111111111111111111111111111"
	if id := ciRun(t, api).last(t).Findings[0].ID; id == r.Findings[0].ID {
		t.Errorf("a conflict with another base head gives a new id: %s", id)
	}

	p.runs = nil // no checks yet: a conflict still ends the polling at once
	start := time.Now()
	r = runCLI("ci", "--input", ciInput(t), "--api-url", api, "--block", "1m", "--poll", "10ms").last(t)
	if time.Since(start) > 5*time.Second || r.Conclusion != "again" || len(r.Findings) != 1 || !strings.HasPrefix(r.Findings[0].ID, "conflict:") {
		t.Fatalf("conflict without checks: %+v after %s", r, time.Since(start))
	}
	p.runs = []map[string]any{checkRun("test", "completed", "success", "")}

	p.mergeable = nil
	if r := ciRun(t, api).last(t); r.Conclusion != "wait" {
		t.Fatalf("mergeability still computed is pending: %+v", r)
	}
	p.mergeable = true
	if r := ciRun(t, api).last(t); r.Conclusion != "advance" {
		t.Fatalf("mergeable: %+v", r)
	}
}

func TestCIExitCodes(t *testing.T) {
	isolate(t)
	p := &platform{status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"42"}}}
	api := p.serve(t)
	c := ciRun(t, api)
	if c.code != exitCapacity || strings.TrimSpace(c.out) != `{"retry_after_sec":42}` {
		t.Fatalf("rate limit: exit %d stdout %q", c.code, c.out)
	}
	p.status, p.header = http.StatusBadGateway, nil
	if c := ciRun(t, api); c.code != exitUnreachable || c.out != "" {
		t.Fatalf("5xx: exit %d stdout %q", c.code, c.out)
	}
	p.status = 0
	if c := runCLI("ci", "--input", ciInput(t), "--api-url", api, "--poll", "0"); c.code != exitUsage {
		t.Fatalf("--poll 0: exit %d", c.code)
	}
	in := writeInput(t, map[string]any{"item": "itm_missing", "repo": "https://github.com/o/r", "base_branch": "main"})
	if c := runCLI("ci", "--input", in, "--api-url", api); c.code != exitUsage || c.out != "" {
		t.Fatalf("missing branch cannot be verified: exit %d", c.code)
	}
	if c := runCLI("ci", "--input", in, "--api-url", "http://127.0.0.1:1"); c.code != exitUnreachable {
		t.Fatalf("connection refused: exit %d", c.code)
	}
}

func TestParseRemote(t *testing.T) {
	for _, s := range []string{"git@github.com:o/r.git", "https://github.com/o/r", "ssh://git@github.com:22/o/r.git", "https://github.com/o/r.git/"} {
		if r, err := parseRemote(s); err != nil || r != (remote{"github.com", "o", "r"}) {
			t.Errorf("%s: %+v %v", s, r, err)
		}
	}
	if _, err := parseRemote("/srv/git/r.git"); err == nil {
		t.Error("a local path has no owner")
	}
}

// The first units of a flow with a base branch start from that branch, but their pull requests target the integration
// branch: ci reads the pull request (the platform checks the query) and the required checks there.
func TestCIOfAUnitStartedFromTheFlowBase(t *testing.T) {
	isolate(t)
	p := &platform{headAt: time.Now(), required: []string{"test"}, pulls: true, mergeable: false, baseSHA: "abc"}
	p.runs = []map[string]any{checkRun("test", "completed", "success", ""), checkRun("optional", "completed", "failure", "")}
	in := writeInput(t, map[string]any{"item": "itm_u", "step": "verify", "repo": "git@github.com:o/r.git", "base_branch": "feature/x",
		"flow_base": "feature/x", "integration": "apa/itm_root-integration", "unit": map[string]any{"id": "u", "repo": "git@github.com:o/r.git"}})
	r := runCLI("ci", "--required-only", "--input", in, "--api-url", p.serve(t), "--block", "0").last(t)
	if r.Conclusion != "again" || len(r.Findings) != 1 || !strings.HasPrefix(r.Findings[0].ID, "conflict:") {
		t.Fatalf("want only the conflict with the integration branch: %+v", r)
	}
}
