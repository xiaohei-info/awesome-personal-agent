package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Result is the subset of the turn result contract (main document §7.3) this plugin prints.
type Result struct {
	Conclusion   string    `json:"conclusion"`
	Summary      string    `json:"summary"`
	Verification string    `json:"verification,omitempty"`
	Evidence     []string  `json:"evidence,omitempty"`
	Findings     []Finding `json:"findings,omitempty"`
	Wait         *Wait     `json:"wait,omitempty"`
	Progress     Progress  `json:"progress"`
}

type Finding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Status   string `json:"status"`
	Evidence string `json:"evidence,omitempty"`
}

type Wait struct {
	Until time.Time `json:"until"`
}

type Progress struct {
	Progressed bool `json:"progressed"`
}

// Check is one verified thing: a CI check, a script, a probe, a repository's merge.
type Check struct {
	Name  string
	State string // pass | fail | pending
	Head  string // the commit it applies to, empty when none
	Note  string // conclusion detail, link or error line
}

const (
	maxEvidence      = 10
	maxEvidenceRunes = 500
	maxFindingBytes  = 16 << 10
	maxSummaryRunes  = 4000
)

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// verification renders "<label>:<check>=<state>@<head>; …".
func verification(label string, cs []Check) string {
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		p := label + ":" + c.Name + "=" + c.State
		if c.Head != "" {
			p += "@" + c.Head
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "; ")
}

func evidenceOf(cs []Check, extra ...string) []string {
	var ev []string
	for _, c := range cs {
		e := c.Name + "=" + c.State
		if c.Head != "" {
			e += " @" + c.Head
		}
		if c.Note != "" {
			e += " " + c.Note
		}
		ev = append(ev, e)
	}
	ev = append(ev, extra...)
	if len(ev) > maxEvidence {
		ev = append(ev[:maxEvidence-1], fmt.Sprintf("… and %d more", len(ev)-maxEvidence+1))
	}
	for i := range ev {
		ev[i] = clip(ev[i], maxEvidenceRunes)
	}
	return ev
}

func pass(label, summary string, cs []Check, extra ...string) Result {
	return Result{Conclusion: "advance", Summary: clip(summary, maxSummaryRunes), Verification: verification(label, cs),
		Evidence: evidenceOf(cs, extra...), Progress: Progress{Progressed: true}}
}

func fail(summary string, cs []Check, findings []Finding, extra ...string) Result {
	for i := range findings {
		if len(findings[i].Evidence) > maxFindingBytes { // keep the end: the failure is usually last
			e := findings[i].Evidence
			cut := len(e) - maxFindingBytes
			for cut < len(e) && !utf8.RuneStart(e[cut]) {
				cut++
			}
			findings[i].Evidence = e[cut:]
		}
	}
	return Result{Conclusion: "again", Summary: clip(summary, maxSummaryRunes), Evidence: evidenceOf(cs, extra...),
		Findings: findings, Progress: Progress{Progressed: true}}
}

func finding(id, evidence string) Finding {
	return Finding{ID: id, Severity: "blocker", Status: "open", Evidence: evidence}
}

// pendingMark is the evidence line that counts consecutive pending results of one step; the backoff reads it back
// from the previous result of the same step in turn-input.json, so the plugin keeps no state between turns.
const pendingMark = "apa-verify:pending="

var pendingBackoff = []time.Duration{60 * time.Second, 120 * time.Second, 300 * time.Second}

func pending(in Input, summary string, cs []Check) Result {
	n := 1
	if prev, ok := in.Results[in.Step]; ok && prev.Conclusion == "wait" {
		for _, e := range prev.Evidence {
			if v, ok := strings.CutPrefix(e, pendingMark); ok {
				if k, err := strconv.Atoi(v); err == nil && k > 0 {
					n = k + 1
				}
			}
		}
	}
	until := now().Add(pendingBackoff[min(n, len(pendingBackoff))-1]).UTC().Truncate(time.Second)
	ev := evidenceOf(cs)
	if len(ev) == maxEvidence {
		ev = ev[:maxEvidence-1]
	}
	return Result{Conclusion: "wait", Summary: clip(summary, maxSummaryRunes), Evidence: append(ev, pendingMark+strconv.Itoa(n)),
		Wait: &Wait{Until: until}, Progress: Progress{Progressed: false}}
}

// poll repeats probe while it reports pending, within budget, sleeping every in between.
func poll(budget, every time.Duration, probe func() (pending bool, err error)) error {
	end := now().Add(budget)
	for {
		p, err := probe()
		if err != nil || !p || now().Add(every).After(end) {
			return err
		}
		time.Sleep(every)
	}
}

var (
	reTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?|\b\d{1,2}:\d{2}:\d{2}(?:\.\d+)?\b`)
	reAbsPath   = regexp.MustCompile(`(^|[\s('"=\[])(?:/[^/\s:'"()\[\]]+)+/`)
	reHex       = regexp.MustCompile(`\b(?:0x)?[0-9a-fA-F]{7,}\b`)
	reDigits    = regexp.MustCompile(`\d+`)
	reSpace     = regexp.MustCompile(`\s+`)
)

// normalize drops what changes between runs of the same failure: times, absolute path prefixes, hex ids and numbers.
func normalize(s string) string {
	s = reTimestamp.ReplaceAllString(s, "<t>")
	s = reAbsPath.ReplaceAllString(s, "$1")
	s = reHex.ReplaceAllString(s, "<h>")
	s = reDigits.ReplaceAllString(s, "0")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// signature is the 8-hex failure signature (blueprint §4.4): the check name, the sorted failing jobs or cases and the
// normalized first error line. The same failure gives the same id, so a recurrence trips the flow's fingerprint
// breaker; a new failure of the same check gives a new id.
func signature(check string, cases []string, firstErr string) string {
	cs := slices.Clone(cases)
	sort.Strings(cs)
	cs = slices.Compact(cs)
	h := sha256.Sum256([]byte(check + "\x00" + strings.Join(cs, "\x01") + "\x00" + normalize(firstErr)))
	return hex.EncodeToString(h[:])[:8]
}

var (
	reCase  = regexp.MustCompile(`^\s*--- FAIL: (\S+)|^FAIL\s+(\S+)\s|^FAILED (\S+)`)
	reError = regexp.MustCompile(`(?i)\b(error|fail(ed|ure)?|panic|exception)\b`)
)

// failureOf reads the failing cases (Go test and pytest forms) and the first error line from a log.
func failureOf(lines []string) (cases []string, firstErr string) {
	for _, l := range lines {
		if m := reCase.FindStringSubmatch(l); m != nil {
			cases = append(cases, m[1]+m[2]+m[3])
		}
		if firstErr == "" && reError.MatchString(l) {
			firstErr = strings.TrimSpace(l)
		}
	}
	return cases, firstErr
}

// rotateLogs keeps the logs directory to maxAge and maxBytes: expired files first, then oldest first.
func rotateLogs(dir string, maxAge time.Duration, maxBytes int64) {
	type file struct {
		path string
		mod  time.Time
		size int64
	}
	var files []file
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if now().Sub(info.ModTime()) > maxAge {
				_ = os.Remove(p)
				return nil
			}
			files = append(files, file{p, info.ModTime(), info.Size()})
			total += info.Size()
		}
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if total <= maxBytes {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}
