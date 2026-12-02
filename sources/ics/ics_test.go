package ics

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// allowLocal lets a test reach its own httptest server (loopback is refused in production).
func allowLocal(t *testing.T) {
	t.Helper()
	old := publicAddr
	publicAddr = func(netip.Addr) bool { return true }
	t.Cleanup(func() { publicAddr = old })
}

func fixNow(t *testing.T, at string) {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	old := now
	now = func() time.Time { return ts }
	t.Cleanup(func() { now = old })
}

// feed serves body (swappable) with an ETag, answering If-None-Match with 304; it records the conditional headers.
type feed struct {
	mu    sync.Mutex
	body  string
	conds []string
}

func (f *feed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conds = append(f.conds, r.Header.Get("If-None-Match"))
	etag := `"` + digestOf(f.body) + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	_, _ = w.Write([]byte(f.body))
}

func digestOf(s string) string { return instance{title: s}.digest() }

func fixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/fixture.ics")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type result struct {
	code   int
	events []map[string]any
	cursor string
	stderr string
}

func run(t *testing.T, cfg map[string]any, cur string) result {
	t.Helper()
	in, _ := json.Marshal(map[string]any{"config": cfg, "cursor": cur})
	var out, errb bytes.Buffer
	code := Run(context.Background(), bytes.NewReader(in), &out, &errb)
	r := result{code: code, stderr: errb.String()}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, l := range lines {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %d is not JSON: %q", i, l)
		}
		if c, ok := m["cursor"].(string); ok && i == len(lines)-1 {
			r.cursor = c
			continue
		}
		r.events = append(r.events, m)
	}
	return r
}

func byKey(evs []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, e := range evs {
		out[e["correlation_keys"].([]any)[0].(string)] = e
	}
	return out
}

// The fixture covers a TZID event with escapes and folding, an all-day event with a malformed line, a weekly rule with
// an EXDATE and an override, a cancelled event never shown before, a Windows time zone, an event without UID and one
// outside the window.
func TestPullExpandsTheFeed(t *testing.T) {
	allowLocal(t)
	fixNow(t, "2026-12-02T00:00:00Z")
	srv := httptest.NewServer(&feed{body: fixture(t)})
	defer srv.Close()

	r := run(t, map[string]any{"url": srv.URL}, "")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	got := byKey(r.events)
	want := []string{"single-1@test|", "holiday-1@test|", "win-1@test|",
		"weekly-1@test|2026-11-30T02:00:00Z", "weekly-1@test|2026-12-14T02:00:00Z", "weekly-1@test|2026-12-21T02:00:00Z",
		"weekly-1@test|2026-12-28T02:00:00Z", "weekly-1@test|2027-01-04T02:00:00Z"}
	if len(got) != len(want) {
		t.Fatalf("got %d events %v, want %d", len(got), keys(got), len(want))
	}
	for _, k := range want {
		if got[k] == nil {
			t.Fatalf("missing %s in %v", k, keys(got))
		}
		if got[k]["type"] != "event.created" {
			t.Fatalf("%s type %v", k, got[k]["type"])
		}
	}
	if got["weekly-1@test|2026-12-07T02:00:00Z"] != nil || got["cancelled-1@test|"] != nil {
		t.Fatal("the EXDATE instance and the never-shown cancelled event must not be written")
	}
	s := got["single-1@test|"]
	if s["subject"] != "Design review, round 2" || s["starts_at"] != "2026-12-03T09:00:00+08:00" || s["ends_at"] != "2026-12-03T10:00:00+08:00" ||
		s["occurred_at"] != "2026-12-03T01:00:00Z" || s["link"] != "https://example.com/meet" || s["sender"] != "Ann <ann@example.com>" {
		t.Fatalf("single event: %v", s)
	}
	if d := s["detail"].(string); !strings.HasPrefix(d, "Line one\nLine two") || !strings.Contains(d, "so that unfolding") {
		t.Fatalf("detail not unescaped and unfolded: %q", d)
	}
	if h := s["headers"].(map[string]any); h["Location"] != "Room 4" || h["Start"] != "2026-12-03T09:00:00+08:00" {
		t.Fatalf("headers: %v", h)
	}
	h := got["holiday-1@test|"]
	if h["all_day"] != true || h["starts_at"] != "2026-12-25" || h["ends_at"] != "2026-12-26" {
		t.Fatalf("all-day event: %v", h)
	}
	if m := got["weekly-1@test|2026-12-14T02:00:00Z"]; m["subject"] != "Standup (moved)" || m["starts_at"] != "2026-12-14T06:00:00Z" {
		t.Fatalf("override not applied: %v", m)
	}
	if w := got["win-1@test|"]; w["starts_at"] != "2026-12-04T14:00:00+08:00" || w["ends_at"] != "2026-12-04T14:45:00+08:00" {
		t.Fatalf("windows zone or duration: %v", w)
	}
	if !strings.Contains(r.stderr, "skipped 1 events") {
		t.Fatalf("the event without UID should be reported: %q", r.stderr)
	}
	if r.cursor == "" {
		t.Fatal("no cursor")
	}
}

// A second run over an unchanged feed writes nothing; an edited event is event.updated with a new id and the same
// correlation key; an event removed from the feed while still in the window is event.cancelled.
func TestPullWritesOnlyChanges(t *testing.T) {
	allowLocal(t)
	fixNow(t, "2026-12-02T00:00:00Z")
	f := &feed{body: fixture(t)}
	srv := httptest.NewServer(f)
	defer srv.Close()
	cfg := map[string]any{"url": srv.URL}
	first := run(t, cfg, "")

	fixNow(t, "2026-12-03T06:00:00Z") // more than a day later: a full fetch, not a 304
	again := run(t, cfg, first.cursor)
	if again.code != ExitOK || len(again.events) != 0 {
		t.Fatalf("unchanged feed wrote %d events (exit %d): %v", len(again.events), again.code, again.events)
	}

	f.mu.Lock()
	f.body = strings.Replace(f.body, "LOCATION:Room 4", "LOCATION:Room 7", 1)
	f.body = strings.Replace(f.body, "SUMMARY:Christmas Day", "SUMMARY:Christmas", 1)
	f.body = strings.Replace(f.body, "UID:win-1@test", "UID:win-2@test", 1)
	f.mu.Unlock()
	fixNow(t, "2026-12-04T07:00:00Z")
	changed := run(t, cfg, again.cursor)
	got := byKey(changed.events)
	old := byKey(first.events)
	if len(got) != 4 {
		t.Fatalf("want 2 updates, 1 cancellation, 1 new; got %v", changed.events)
	}
	if e := got["single-1@test|"]; e["type"] != "event.updated" || e["id"] == old["single-1@test|"]["id"] {
		t.Fatalf("edited event: %v", e)
	}
	if e := got["holiday-1@test|"]; e["type"] != "event.updated" || e["subject"] != "Christmas" {
		t.Fatalf("renamed event: %v", e)
	}
	if e := got["win-1@test|"]; e["type"] != "event.cancelled" || e["subject"] != "Windows zone" {
		t.Fatalf("removed event: %v", e)
	}
	if e := got["win-2@test|"]; e["type"] != "event.created" {
		t.Fatalf("new event: %v", e)
	}
}

// Within a day of the last full expansion the program sends the ETag back; a 304 writes only the cursor.
func TestPullUsesConditionalRequests(t *testing.T) {
	allowLocal(t)
	fixNow(t, "2026-12-02T00:00:00Z")
	f := &feed{body: fixture(t)}
	srv := httptest.NewServer(f)
	defer srv.Close()
	cfg := map[string]any{"url": srv.URL}
	first := run(t, cfg, "")
	fixNow(t, "2026-12-02T01:00:00Z")
	second := run(t, cfg, first.cursor)
	if second.code != ExitOK || len(second.events) != 0 || second.cursor != first.cursor {
		t.Fatalf("304 should give the same cursor and no events: exit %d, %d events", second.code, len(second.events))
	}
	if f.conds[1] == "" {
		t.Fatal("the second fetch did not send If-None-Match")
	}
	fixNow(t, "2026-12-03T02:00:00Z")
	run(t, cfg, second.cursor)
	if f.conds[2] != "" {
		t.Fatal("after a day the feed must be fetched in full, without If-None-Match")
	}
}

func TestPullMapsFailures(t *testing.T) {
	allowLocal(t)
	fixNow(t, "2026-12-02T00:00:00Z")
	status := func(code int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	}
	for code, exit := range map[int]int{401: ExitAuth, 403: ExitAuth, 404: ExitPermanent, 410: ExitPermanent, 500: ExitTransient, 429: ExitTransient} {
		srv := status(code)
		r := run(t, map[string]any{"url": srv.URL + "/secret?token=abc"}, "")
		srv.Close()
		if r.code != exit || len(r.events) != 0 || r.cursor != "" {
			t.Fatalf("HTTP %d: exit %d, stdout %v", code, r.code, r.events)
		}
		if strings.Contains(r.stderr, "token=abc") {
			t.Fatalf("diagnostics leak the query: %q", r.stderr)
		}
	}
	notCal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>login</html>")) }))
	defer notCal.Close()
	if r := run(t, map[string]any{"url": notCal.URL}, ""); r.code != ExitTransient || r.cursor != "" {
		t.Fatalf("a non-calendar body: exit %d", r.code)
	}
}

func TestPullLimitsSizeAndTime(t *testing.T) {
	allowLocal(t)
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("X"), maxBody+10)) // no Content-Length up front: chunked
	}))
	defer big.Close()
	if r := run(t, map[string]any{"url": big.URL}, ""); r.code != ExitTransient || !strings.Contains(r.stderr, "larger than") {
		t.Fatalf("oversized body: exit %d %q", r.code, r.stderr)
	}
	old := fetchTimeout
	fetchTimeout = 200 * time.Millisecond
	defer func() { fetchTimeout = old }()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer slow.Close()
	start := time.Now()
	if r := run(t, map[string]any{"url": slow.URL}, ""); r.code != ExitTransient || time.Since(start) > 2*time.Second {
		t.Fatalf("slow server: exit %d after %v", r.code, time.Since(start))
	}
}

// Loopback, private and link-local destinations are refused at connect time, including the cloud metadata address;
// bad schemes and missing URLs are configuration errors.
func TestPullRefusesInternalAddresses(t *testing.T) {
	srv := httptest.NewServer(&feed{body: fixture(t)})
	defer srv.Close()
	if r := run(t, map[string]any{"url": srv.URL}, ""); r.code != ExitBadConfig || !strings.Contains(r.stderr, "refused") {
		t.Fatalf("loopback: exit %d %q", r.code, r.stderr)
	}
	if r := run(t, map[string]any{"url": "webcal://localhost:1/cal.ics"}, ""); r.code != ExitBadConfig {
		t.Fatalf("localhost via webcal: exit %d %q", r.code, r.stderr)
	}
	for _, u := range []string{"", "ftp://example.com/a.ics", "file:///etc/passwd", "https:///nohost"} {
		if r := run(t, map[string]any{"url": u}, ""); r.code != ExitBadConfig {
			t.Fatalf("%q: exit %d", u, r.code)
		}
	}
	// 内网样例按仓库的个人信息扫描写成占位或拼接形式（tests/release 的"内网地址"规则）。
	for addr, ok := range map[string]bool{"127.0.0.1": false, "10.255.255.1": false, "172." + "16.0.1": false, "192." + "168.1.1": false, "169.254.169.254": false,
		"100.64.0.0": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "64:ff9b::a00:1": false,
		"8.8.8.8": true, "2606:4700:4700::1111": true} {
		if publicAddr(netip.MustParseAddr(addr)) != ok {
			t.Fatalf("publicAddr(%s) != %v", addr, ok)
		}
	}
}

// The host configuration ics_allow_cidrs (APA_ICS_ALLOW_CIDRS) lets a subscription reach ranges that are otherwise
// refused, such as fake-ip DNS answers; addresses outside the listed ranges stay refused, and a malformed list is a
// configuration error. Unset, the check is public-only.
func TestPullAllowsHostConfiguredRanges(t *testing.T) {
	t.Cleanup(func() { allowCIDRs = nil })
	srv := httptest.NewServer(&feed{body: fixture(t)})
	defer srv.Close()
	t.Setenv(EnvAllowCIDRs, "127.0.0.0/8, fd00:696e::/32")
	if r := run(t, map[string]any{"url": srv.URL}, ""); r.code != ExitOK || len(r.events) == 0 {
		t.Fatalf("allowed loopback range: exit %d %q", r.code, r.stderr)
	}
	for addr, ok := range map[string]bool{"127.0.0.1": true, "::ffff:127.0.0.1": true, "fd00:696e::5": true,
		"fd00:696f::5": false, "0.0.10.5": false, "169.254.169.254": false, "8.8.8.8": true} {
		if publicAddr(netip.MustParseAddr(addr)) != ok {
			t.Fatalf("with allowed ranges publicAddr(%s) != %v", addr, ok)
		}
	}
	t.Setenv(EnvAllowCIDRs, "0.0.0.0/8,intranet")
	if r := run(t, map[string]any{"url": srv.URL}, ""); r.code != ExitBadConfig || !strings.Contains(r.stderr, EnvAllowCIDRs) {
		t.Fatalf("malformed ranges: exit %d %q", r.code, r.stderr)
	}
	t.Setenv(EnvAllowCIDRs, "")
	if r := run(t, map[string]any{"url": srv.URL}, ""); r.code != ExitBadConfig || !strings.Contains(r.stderr, "refused") {
		t.Fatalf("unset must stay public-only: exit %d %q", r.code, r.stderr)
	}
}

// A redirect to a non-http scheme is refused; webcal is fetched over https.
func TestURLRules(t *testing.T) {
	u, err := normalizeURL("webcal://cal.example.com/feed.ics?k=1")
	if err != nil || u.Scheme != "https" || display(u) != "https://cal.example.com/feed.ics" {
		t.Fatalf("webcal: %v %v", u, err)
	}
	allowLocal(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	}))
	defer srv.Close()
	if r := run(t, map[string]any{"url": srv.URL}, ""); r.code != ExitTransient || len(r.events) != 0 {
		t.Fatalf("redirect to file: exit %d", r.code)
	}
}

func TestParseDuration(t *testing.T) {
	for s, want := range map[string]time.Duration{"PT1H30M": 90 * time.Minute, "P1D": 24 * time.Hour, "P2W": 14 * 24 * time.Hour, "-PT15M": -15 * time.Minute, "P1DT2H": 26 * time.Hour} {
		if d, err := parseDuration(s); err != nil || d != want {
			t.Fatalf("%s: %v %v", s, d, err)
		}
	}
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// reachLocal makes the public-looking address 8.8.8.8 connect to srv while the real address check (publicAddr is not
// replaced) still runs on the address the client asked for.
func reachLocal(t *testing.T, srv *httptest.Server) {
	t.Helper()
	target := strings.TrimPrefix(srv.URL, "http://")
	dialOverride = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	t.Cleanup(func() { dialOverride = nil })
}

// A public server may redirect to an internal or metadata address: the redirect target is refused at connect time, and
// neither the error nor the diagnostics carry the redirect URL's secret.
func TestPullRefusesRedirectToInternalAddress(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/?token=SECRET", http.StatusFound)
	}))
	defer srv.Close()
	reachLocal(t, srv)
	r := run(t, map[string]any{"url": "http://8.8.8.8/cal.ics?key=SECRET"}, "")
	if r.code != ExitBadConfig || !strings.Contains(r.stderr, "refused") || hits != 1 {
		t.Fatalf("redirect to metadata address: exit %d hits %d %q", r.code, hits, r.stderr)
	}
	if strings.Contains(r.stderr, "SECRET") {
		t.Fatalf("secret leaked: %q", r.stderr)
	}
}

// Five redirects are followed; the sixth is refused, and the URL it points to stays out of the error.
func TestPullStopsAfterFiveRedirects(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, fmt.Sprintf("http://8.8.8.8/hop%d?token=SECRET", hits), http.StatusFound)
	}))
	defer srv.Close()
	reachLocal(t, srv)
	r := run(t, map[string]any{"url": "http://8.8.8.8/cal.ics"}, "")
	if r.code != ExitTransient || !strings.Contains(r.stderr, "redirects") || hits != maxRedirects+1 {
		t.Fatalf("redirect chain: exit %d hits %d %q", r.code, hits, r.stderr)
	}
	if strings.Contains(r.stderr, "SECRET") {
		t.Fatalf("secret leaked: %q", r.stderr)
	}
}

// A small compressed body that expands beyond the limit is refused (decompression bomb).
func TestPullRefusesDecompressionBomb(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(bytes.Repeat([]byte("X"), maxBody+1024)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() > maxBody/10 {
		t.Fatalf("test body is not a bomb: %d bytes", buf.Len())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()
	reachLocal(t, srv)
	if r := run(t, map[string]any{"url": "http://8.8.8.8/cal.ics"}, ""); r.code != ExitTransient || !strings.Contains(r.stderr, "larger than") {
		t.Fatalf("decompression bomb: exit %d %q", r.code, r.stderr)
	}
}
