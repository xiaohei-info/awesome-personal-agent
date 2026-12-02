package ics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Fetch limits (Appendix D): one subscription body is at most maxBody bytes after decompression, a fetch takes at most
// fetchTimeout including redirects, and at most maxRedirects redirects are followed.
const (
	maxBody      = 10 << 20
	maxRedirects = 5
)

// fetchTimeout bounds one fetch including redirects; a variable so tests can shorten it.
var fetchTimeout = 30 * time.Second

// errBlocked marks an address the subscription may not reach (loopback, private, link-local and other non-public ranges).
var errBlocked = errors.New("address is not a public internet address")

// blockedPrefixes are the ranges a subscription may not reach on top of what netip classifies as loopback, private,
// link-local, multicast or unspecified: "this network", carrier-grade NAT, IETF protocol assignments, documentation,
// benchmarking, reserved and the IPv6 discard, documentation and NAT64 ranges. NAT64 is blocked because it can wrap
// an IPv4 private address.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32", "100::/64", "2001:db8::/32", "64:ff9b::/96", "64:ff9b:1::/48"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// EnvAllowCIDRs carries the host configuration ics_allow_cidrs: comma-separated ranges a subscription may reach even
// though they are not public (a fake-ip DNS resolver, a calendar on the local network). Unset means public only.
const EnvAllowCIDRs = "APA_ICS_ALLOW_CIDRS"

// allowCIDRs are the ranges from EnvAllowCIDRs, read once per run by pull.
var allowCIDRs []netip.Prefix

// parseAllowCIDRs reads the value of EnvAllowCIDRs; an empty value allows nothing extra.
func parseAllowCIDRs(v string) ([]netip.Prefix, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("%s is not a list of CIDR ranges: %q", EnvAllowCIDRs, part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// publicAddr reports whether a subscription may connect to a: a public address, or one inside a range the host
// allows. Tests replace it to reach a local test server.
var publicAddr = func(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range allowCIDRs {
		if p.Contains(a) {
			return true
		}
	}
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// normalizeURL accepts http, https, webcal and webcals; webcal(s) is the calendar subscription spelling of https.
// It returns the URL to fetch and a display form without credentials or query for error messages.
func normalizeURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("config.url is not a valid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "webcal", "webcals":
		u.Scheme = "https"
	case "http", "https":
		u.Scheme = strings.ToLower(u.Scheme)
	default:
		return nil, errors.New("config.url must be an http, https, webcal or webcals address")
	}
	if u.Hostname() == "" {
		return nil, errors.New("config.url has no host")
	}
	return u, nil
}

// display is the URL as it may appear in diagnostics: scheme, host and path, without credentials or query (private
// calendar links often carry their secret in either).
func display(u *url.URL) string { return u.Scheme + "://" + u.Host + u.EscapedPath() }

// checkAddr refuses to connect to a non-public address; it runs on the resolved address of every connection.
func checkAddr(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !publicAddr(a) {
		return fmt.Errorf("%w: %s", errBlocked, host)
	}
	return nil
}

// dialOverride lets tests connect a public-looking address to a local server while the address check still runs on
// the original address. It is nil in production.
var dialOverride func(ctx context.Context, network, addr string) (net.Conn, error)

// client builds the HTTP client for one fetch. It never uses a proxy (a proxy would hide the real destination from the
// address check), checks every resolved address at connect time (so DNS rebinding and redirects to internal hosts are
// refused too), and follows at most maxRedirects redirects to http or https only.
func client() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: checkAddr}
	dial := dialer.DialContext
	if dialOverride != nil {
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if err := checkAddr(network, addr, nil); err != nil {
				return nil, err
			}
			return dialOverride(ctx, network, addr)
		}
	}
	tr := &http.Transport{Proxy: nil, DialContext: dial, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true}
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects { // via holds the requests made so far, so redirect n is refused when n > maxRedirects
			return fmt.Errorf("more than %d redirects", maxRedirects)
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("redirect to %s is not allowed", req.URL.Scheme)
		}
		return nil
	}}
}

// validators are the cache validators of the last full fetch, sent back so an unchanged calendar answers 304.
type validators struct {
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
}

// fetched is one fetch result: NotModified with no body, or the body and the new validators.
type fetched struct {
	Body        []byte
	NotModified bool
	Validators  validators
}

// fetch downloads the subscription. HTTP 401 and 403 are configuration failures (exit 2), 404 and 410 permanent
// (exit 3), everything else that fails is transient (exit 1). Errors name only the display URL.
func fetch(ctx context.Context, u *url.URL, cond *validators) (fetched, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fetched{}, fail(ExitBadConfig, "config.url is not valid: %s", display(u))
	}
	req.Header.Set("Accept", "text/calendar, text/plain;q=0.8, */*;q=0.5")
	req.Header.Set("User-Agent", "apa-ics-source")
	if cond != nil {
		if cond.ETag != "" {
			req.Header.Set("If-None-Match", cond.ETag)
		}
		if cond.LastModified != "" {
			req.Header.Set("If-Modified-Since", cond.LastModified)
		}
	}
	resp, err := client().Do(req)
	if err != nil {
		if errors.Is(err, errBlocked) {
			return fetched{}, fail(ExitBadConfig, "%s: refused to connect: %v", display(u), errBlocked)
		}
		return fetched{}, fail(ExitTransient, "%s is unreachable: %v", display(u), scrub(err, u))
	}
	defer resp.Body.Close()
	switch s := resp.StatusCode; {
	case s == http.StatusNotModified && cond != nil:
		return fetched{NotModified: true, Validators: *cond}, nil
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return fetched{}, fail(ExitAuth, "%s refused access: HTTP %d", display(u), s)
	case s == http.StatusNotFound || s == http.StatusGone:
		return fetched{}, fail(ExitPermanent, "%s no longer exists: HTTP %d", display(u), s)
	case s != http.StatusOK:
		return fetched{}, fail(ExitTransient, "%s returned HTTP %d", display(u), s)
	}
	if resp.ContentLength > maxBody {
		return fetched{}, fail(ExitTransient, "%s is larger than %d bytes", display(u), maxBody)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fetched{}, fail(ExitTransient, "reading %s failed: %v", display(u), scrub(err, u))
	}
	if len(b) > maxBody {
		return fetched{}, fail(ExitTransient, "%s is larger than %d bytes", display(u), maxBody)
	}
	return fetched{Body: b, Validators: validators{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified")}}, nil
}

// scrub removes every URL (which may carry a secret) from a transport error: the subscription URL, and the URL a
// *url.Error names, which after a redirect is the redirect target (not u). Only scheme, host and path are kept.
func scrub(err error, u *url.URL) string {
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) && ue.URL != "" {
		shown := "<url>"
		if t, perr := url.Parse(ue.URL); perr == nil && t.Host != "" {
			shown = display(t)
		}
		msg = strings.ReplaceAll(msg, ue.URL, shown)
	}
	return strings.ReplaceAll(msg, u.String(), display(u))
}
