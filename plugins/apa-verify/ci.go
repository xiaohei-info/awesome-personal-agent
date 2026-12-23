package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The ci subcommand reads the checks of the work branch head from the code hosting platform's REST API (GitHub and
// GitHub Enterprise; Appendix D). The credential is the one the platform's official CLI holds (`gh auth token`); the
// plugin stores none. Replacing the platform means another hostAPI behind runCI; the summary rule is platform-free.

// tokenFor returns the API token for host; tests replace it.
var tokenFor = func(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", host).Output()
	if err != nil {
		return "" // unauthenticated: public repositories still work, with a lower rate limit
	}
	return strings.TrimSpace(string(out))
}

// remote is a parsed repository address.
type remote struct{ host, owner, name string }

// parseRemote accepts scp-like (git@host:o/r.git), ssh:// and http(s):// addresses.
func parseRemote(s string) (remote, error) {
	var host, path string
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		host, path = u.Hostname(), u.Path
	} else if at, rest, ok := strings.Cut(s, ":"); ok && !strings.Contains(at, "/") {
		_, host, _ = strings.Cut(at, "@")
		if host == "" {
			host = at
		}
		path = rest
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	if host == "" || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return remote{}, usageErr("cannot read owner and repository from %q", s)
	}
	return remote{host, parts[0], parts[1]}, nil
}

type hostAPI struct {
	base  string
	token string
	hc    *http.Client
}

func newHostAPI(r remote, apiURL string) hostAPI {
	if apiURL == "" {
		apiURL = "https://" + r.host + "/api/v3"
		if r.host == "github.com" {
			apiURL = "https://api.github.com"
		}
	}
	return hostAPI{base: strings.TrimSuffix(apiURL, "/"), token: tokenFor(r.host), hc: &http.Client{Timeout: 30 * time.Second}}
}

// get decodes the JSON at path into v; found is false on 404. Transport errors and 5xx are unreachable, rate limits
// are capacity, other statuses cannot be verified.
func (h hostAPI) get(path string, v any) (found bool, err error) {
	req, err := http.NewRequest(http.MethodGet, h.base+path, nil)
	if err != nil {
		return false, usageErr("%v", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	resp, err := h.hc.Do(req)
	if err != nil {
		return false, unreachable("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return false, unreachable("GET %s: %v", path, err)
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		if err := json.Unmarshal(body, v); err != nil {
			return false, usageErr("GET %s: %v", path, err)
		}
		return true, nil
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	case resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || bytes.Contains(bytes.ToLower(body), []byte("rate limit"))):
		return false, &exitError{code: exitCapacity, msg: "GET " + path + ": rate limited", retryAfter: retryAfter(resp.Header)}
	case resp.StatusCode >= 500:
		return false, unreachable("GET %s: HTTP %d", path, resp.StatusCode)
	default:
		return false, usageErr("GET %s: HTTP %d: %s", path, resp.StatusCode, clip(string(body), 300))
	}
}

const (
	perPage  = 100 // the API's largest page
	maxPages = 50  // 5000 entries per commit: a bound against a platform that never returns a short page
)

// pages reads every page of the list at path: page decodes one page with get and returns how many entries it held;
// a page shorter than perPage is the last. A missing list is an empty one.
func (h hostAPI) pages(path string, page func(get func(any) error) (int, error)) error {
	for n := 1; n <= maxPages; n++ {
		got, err := page(func(v any) error {
			_, err := h.get(fmt.Sprintf("%s?per_page=%d&page=%d", path, perPage, n), v)
			return err
		})
		if err != nil || got < perPage {
			return err
		}
	}
	return usageErr("GET %s: more than %d pages", path, maxPages)
}

func retryAfter(h http.Header) int {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
		return s
	}
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		if s := int(time.Until(time.Unix(reset, 0)).Seconds()); s > 0 {
			return s
		}
	}
	return 60
}

// summarize is the CI summary rule (blueprint §4.5): with required names, only those count and a missing one is
// pending; any failure → fail; all pass → pass; no checks → fail once noneExpired, else pending; otherwise pending.
func summarize(checks []Check, required []string, noneExpired bool) (string, []Check) {
	if len(required) > 0 {
		var kept []Check
		for _, name := range required {
			i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == name })
			if i < 0 {
				kept = append(kept, Check{Name: name, State: "pending", Note: "not reported yet"})
			} else {
				kept = append(kept, checks[i])
			}
		}
		checks = kept
	}
	if len(checks) == 0 {
		if noneExpired {
			return "fail", nil
		}
		return "pending", nil
	}
	state := "pass"
	for _, c := range checks {
		if c.State == "fail" {
			return "fail", checks
		}
		if c.State == "pending" {
			state = "pending"
		}
	}
	return state, checks
}

func checkRunState(status, conclusion string) string {
	if status != "completed" {
		return "pending"
	}
	switch conclusion {
	case "success", "neutral", "skipped":
		return "pass"
	}
	return "fail" // failure, timed_out, cancelled, action_required, startup_failure, stale
}

func statusState(state string) string {
	switch state {
	case "success":
		return "pass"
	case "pending":
		return "pending"
	}
	return "fail" // failure, error
}

// ciState is one reading of the branch on the platform.
type ciState struct {
	head         string
	headAt       time.Time
	checks       []Check
	firstErr     map[string]string // failing check → first line of its output
	conflict     bool              // the open pull request has a merge conflict
	mergePending bool              // the platform is still computing whether it can merge
	baseSHA      string
}

func readCI(h hostAPI, r remote, branch, base string, required *[]string, requiredOnly bool) (ciState, error) {
	var st ciState
	repo := "/repos/" + r.owner + "/" + r.name
	var br struct {
		Commit struct {
			SHA    string `json:"sha"`
			Commit struct {
				Committer struct {
					Date time.Time `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		} `json:"commit"`
	}
	found, err := h.get(repo+"/branches/"+escapeRef(branch), &br)
	if err != nil {
		return st, err
	}
	if !found {
		return st, usageErr("branch %s not found in %s/%s (push it before verifying)", branch, r.owner, r.name)
	}
	st.head, st.headAt = br.Commit.SHA, br.Commit.Commit.Committer.Date
	if requiredOnly && *required == nil {
		var bb struct {
			Protection struct {
				RequiredStatusChecks struct {
					Contexts []string `json:"contexts"`
				} `json:"required_status_checks"`
			} `json:"protection"`
		}
		if _, err := h.get(repo+"/branches/"+escapeRef(base), &bb); err != nil {
			return st, err
		}
		*required = append([]string{}, bb.Protection.RequiredStatusChecks.Contexts...)
	}
	st.firstErr = map[string]string{}
	err = h.pages(repo+"/commits/"+st.head+"/check-runs", func(get func(any) error) (int, error) {
		var runs struct {
			CheckRuns []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
				Output     struct {
					Title   string `json:"title"`
					Summary string `json:"summary"`
				} `json:"output"`
			} `json:"check_runs"`
		}
		if err := get(&runs); err != nil {
			return 0, err
		}
		for _, c := range runs.CheckRuns {
			s := checkRunState(c.Status, c.Conclusion)
			st.checks = append(st.checks, Check{Name: c.Name, State: s, Head: st.head, Note: c.HTMLURL})
			if s == "fail" {
				st.firstErr[c.Name] = firstLine(c.Output.Title + "\n" + c.Output.Summary)
			}
		}
		return len(runs.CheckRuns), nil
	})
	if err != nil {
		return st, err
	}
	err = h.pages(repo+"/commits/"+st.head+"/status", func(get func(any) error) (int, error) {
		var combined struct {
			Statuses []struct {
				Context     string `json:"context"`
				State       string `json:"state"`
				Description string `json:"description"`
				TargetURL   string `json:"target_url"`
			} `json:"statuses"`
		}
		if err := get(&combined); err != nil {
			return 0, err
		}
		for _, s := range combined.Statuses {
			state := statusState(s.State)
			st.checks = append(st.checks, Check{Name: s.Context, State: state, Head: st.head, Note: s.TargetURL})
			if state == "fail" {
				st.firstErr[s.Context] = firstLine(s.Description)
			}
		}
		return len(combined.Statuses), nil
	})
	if err != nil {
		return st, err
	}
	var pulls []struct {
		Number int `json:"number"`
	}
	q := url.Values{"state": {"open"}, "head": {r.owner + ":" + branch}, "base": {base}}
	if _, err := h.get(repo+"/pulls?"+q.Encode(), &pulls); err != nil {
		return st, err
	}
	if len(pulls) > 0 {
		var pr struct {
			Mergeable      *bool  `json:"mergeable"`
			MergeableState string `json:"mergeable_state"`
			Base           struct {
				SHA string `json:"sha"`
			} `json:"base"`
		}
		if _, err := h.get(fmt.Sprintf("%s/pulls/%d", repo, pulls[0].Number), &pr); err != nil {
			return st, err
		}
		st.mergePending = pr.Mergeable == nil
		st.conflict = pr.Mergeable != nil && !*pr.Mergeable && pr.MergeableState == "dirty"
		st.baseSHA = pr.Base.SHA
	}
	return st, nil
}

// escapeRef escapes each segment of a branch name and keeps its slashes, as the branches endpoint expects.
func escapeRef(b string) string {
	seg := strings.Split(b, "/")
	for i := range seg {
		seg[i] = url.PathEscape(seg[i])
	}
	return strings.Join(seg, "/")
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

func runCI(in Input, o *opts) (Result, error) {
	if in.Repo == "" || in.Item == "" {
		return Result{}, usageErr("ci needs repo and item in the turn input")
	}
	r, err := parseRemote(in.Repo)
	if err != nil {
		return Result{}, err
	}
	h := newHostAPI(r, o.apiURL)
	branch, base := in.branch(), cmp.Or(in.BaseBranch, in.FlowBase)
	if in.Unit != nil && in.Integration != "" { // a unit's pull request targets it, also while units start from the flow's base
		base = in.Integration
	}
	if base == "" {
		var info struct {
			DefaultBranch string `json:"default_branch"`
		}
		found, err := h.get("/repos/"+r.owner+"/"+r.name, &info)
		if err != nil {
			return Result{}, err
		}
		if !found {
			return Result{}, usageErr("repository %s/%s not found", r.owner, r.name)
		}
		base = info.DefaultBranch
	}
	var required []string
	var st ciState
	var state string
	var considered []Check
	err = poll(in.budget(o.block), o.poll, func() (bool, error) {
		var err error
		if st, err = readCI(h, r, branch, base, &required, o.requiredOnly); err != nil {
			return false, err
		}
		state, considered = summarize(st.checks, required, now().Sub(st.headAt) > o.noneAfter)
		return !st.conflict && (state == "pending" || state == "pass" && st.mergePending), nil
	})
	if err != nil {
		return Result{}, err
	}
	head := " of " + branch + "@" + short(st.head)
	var findings []Finding
	if state == "fail" {
		var names, lines []string
		for _, c := range considered {
			if c.State == "fail" {
				names = append(names, c.Name)
				lines = append(lines, c.Name+": "+st.firstErr[c.Name]+" "+c.Note)
			}
		}
		first := ""
		if len(names) > 0 {
			slices.Sort(names)
			first = st.firstErr[names[0]]
		} else {
			lines = append(lines, fmt.Sprintf("no checks reported within %s of the head commit", o.noneAfter))
		}
		findings = append(findings, finding("ci:"+signature("ci", names, first), strings.Join(lines, "\n")))
	}
	if st.conflict {
		findings = append(findings, finding("conflict:"+signature("conflict", []string{base, st.baseSHA}, ""),
			fmt.Sprintf("%s conflicts with %s at %s: rebase it onto %s", branch, base, short(st.baseSHA), base)))
	}
	switch {
	case len(findings) > 0:
		return fail("CI failed"+head, considered, findings), nil
	case state == "pending" || st.mergePending:
		return pending(in, "CI pending"+head, considered), nil
	}
	return pass("ci", "CI passed"+head, considered), nil
}

func short(sha string) string { return sha[:min(len(sha), 12)] }
