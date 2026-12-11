package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// parsedEvent 是通过必填校验的标准事件（§9.2）。
type parsedEvent struct {
	ID              string    `json:"id"`
	Type            string    `json:"type"`
	Subject         string    `json:"subject"`
	Summary         string    `json:"summary,omitempty"`
	Detail          string    `json:"detail,omitempty"`
	Link            string    `json:"link,omitempty"`
	OccurredAt      time.Time `json:"occurred_at"`
	CorrelationKeys []string  `json:"correlation_keys,omitempty"`
	Sender          string    `json:"sender,omitempty"`
	SenderVerified  bool      `json:"sender_verified,omitempty"`
	// 统一时间字段（§9.2）：可选，写法是 YYYY-MM-DD 或 RFC3339；旧来源程序不带它们时照常入账。
	DueAt    string `json:"due_at,omitempty"`
	StartsAt string `json:"starts_at,omitempty"`
	EndsAt   string `json:"ends_at,omitempty"`
	AllDay   bool   `json:"all_day,omitempty"`
	// 契约 v2 的三个可选字段（§9.2）；不带它们的旧来源程序照常工作，契约版本号不变。
	Metrics  map[string]float64    `json:"metrics,omitempty"`
	Items    []domain.EventMessage `json:"items,omitempty"`
	MergeKey string                `json:"merge_key,omitempty"`
	// Version is the subject's version (W29, §9.2), such as a pull request's head commit; optional. A program writes it
	// as "version"; inside the kernel it travels as subject_version, because command inputs may not carry a key named
	// version (the optimistic version is the kernel's).
	Version string `json:"subject_version,omitempty"`
	// 来源原文字段（§9.2）：都可选，不带的来源程序照常工作；不截断，上限只有单条事件的 max_source_event_mb。
	Original    *Original       `json:"original,omitempty"`
	Headers     map[string]any  `json:"headers,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	Content     *Declared       `json:"content,omitempty"`
}

const (
	maxItems      = 200
	maxMetricName = 64
)

// Reject 是一条没有入账的输出行及原因（来源页可查）。
type Reject struct {
	SourceID string    `json:"source_id"`
	RunID    string    `json:"run_id"`
	Line     int       `json:"line"`
	Reason   string    `json:"reason"`
	Raw      string    `json:"raw"`
	At       time.Time `json:"at"`
}

type parsed struct {
	events   []parsedEvent
	rejects  []Reject // SourceID、RunID、At 由落账时补
	cursor   string
	cursorOK bool
	targets  []Target // the targets the program reported beside the cursor (§9.2); only read with a valid cursor
}

// Target is one source target a program reported on its last line (§9.2, W29): a group, page or subscription it read,
// with the outcome of that read.
type Target struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
}

// Statuses a program reports for a target.
const (
	TargetOK        = "ok"
	TargetTransient = "transient"
	TargetGone      = "gone"
	TargetDenied    = "denied"
)

// Limits of the targets a program reports: ids and codes are names, not text.
const (
	maxTargets  = 1000
	maxTargetID = 256
	maxVersion  = 256
)

const (
	rawLimit   = 512
	maxRejects = 1000 // 单次留痕的坏行数：输出上限是几十 MB，坏行不能换算成几千万条记录
)

// parse 解析 stdout：每行一个标准事件，末个非空行是 {"cursor":"…"}。
// 末行不是合法游标时 cursorOK 为假，其余事件照常返回。原文总量超过 maxEvent 字节的事件整行拒收（event_too_large），不截取一段入账。
func parse(stdout []byte, maxEvent int) parsed {
	var p parsed
	lines := bytes.Split(stdout, []byte("\n"))
	type numbered struct {
		n    int
		text []byte
	}
	var ls []numbered
	for i, l := range lines {
		if l = bytes.TrimSpace(l); len(l) > 0 {
			ls = append(ls, numbered{i + 1, l})
		}
	}
	if n := len(ls); n > 0 {
		if c, ts, ok := asCursor(ls[n-1].text); ok {
			p.cursor, p.cursorOK, p.targets = c, true, ts
			ls = ls[:n-1]
		}
	}
	for _, l := range ls {
		ev, err := asEvent(l.text)
		if err == nil {
			if reason := tooLarge(ev, maxEvent); reason != "" {
				err = errors.New(reason)
			}
		}
		if err != nil {
			if len(p.rejects) == maxRejects {
				continue
			}
			raw := string(l.text)
			if len(raw) > rawLimit {
				raw = raw[:rawLimit]
			}
			p.rejects = append(p.rejects, Reject{Line: l.n, Reason: err.Error(), Raw: raw})
			continue
		}
		p.events = append(p.events, ev)
	}
	return p
}

// asCursor reads the last line {"cursor": "…"}, which may also carry "targets" (§9.2). Malformed target entries are left
// out one by one: a bad report on one group must not hold the cursor of the whole source.
func asCursor(l []byte) (string, []Target, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(l, &m) != nil || len(m) == 0 || len(m) > 2 {
		return "", nil, false
	}
	var c string
	if raw, ok := m["cursor"]; !ok || json.Unmarshal(raw, &c) != nil || c == "" {
		return "", nil, false
	}
	raw, has := m["targets"]
	if len(m) == 2 && !has {
		return "", nil, false
	}
	var all []Target
	if has && json.Unmarshal(raw, &all) != nil {
		all = nil
	}
	var ts []Target
	seen := map[string]bool{}
	for _, t := range all {
		if !validTarget(t) || seen[t.ID] || len(ts) == maxTargets {
			continue
		}
		seen[t.ID] = true
		ts = append(ts, t)
	}
	return c, ts, true
}

func validTarget(t Target) bool {
	switch t.Status {
	case TargetOK, TargetTransient, TargetGone, TargetDenied:
	default:
		return false
	}
	return name(t.ID, maxTargetID) && (t.Code == "" || name(t.Code, maxTargetID))
}

// name reports whether s is a non-empty name of at most n bytes without whitespace or control characters.
func name(s string, n int) bool {
	return s != "" && len(s) <= n && strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }) < 0
}

func asEvent(l []byte) (parsedEvent, error) {
	var ev parsedEvent
	if err := json.Unmarshal(l, &ev); err != nil {
		if _, ok := err.(*json.SyntaxError); ok {
			return ev, fmt.Errorf("not a JSON object")
		}
		return ev, fmt.Errorf("bad field: %v", err)
	}
	var contract struct {
		Version string `json:"version"`
	}
	if ev.Version == "" && json.Unmarshal(l, &contract) == nil {
		ev.Version = contract.Version
	}
	var missing []string
	for _, f := range []struct{ name, v string }{{"id", ev.ID}, {"type", ev.Type}, {"subject", ev.Subject}} {
		if strings.TrimSpace(f.v) == "" {
			missing = append(missing, f.name)
		}
	}
	if ev.OccurredAt.IsZero() {
		missing = append(missing, "occurred_at")
	}
	if len(missing) > 0 {
		return ev, fmt.Errorf("missing required field: %s", strings.Join(missing, ", "))
	}
	return ev, validateV2(ev)
}

// validateV2 校验可选字段；非法时整行拒收。items[] 超过 200 条的处置（REQ-K09-2）本版不做，按拒收处理，来源程序应拆成多条事件。
func validateV2(ev parsedEvent) error {
	for name, v := range ev.Metrics {
		if name == "" || utf8.RuneCountInString(name) > maxMetricName {
			return fmt.Errorf("bad field: metrics name must be 1-%d characters", maxMetricName)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("bad field: metrics.%s is not a finite number", name)
		}
	}
	if ev.Version != "" && !name(ev.Version, maxVersion) {
		return fmt.Errorf("bad field: version must be 1-%d bytes without whitespace", maxVersion)
	}
	if len(ev.Items) > maxItems {
		return fmt.Errorf("bad field: items has %d entries, at most %d", len(ev.Items), maxItems)
	}
	// text 可以为空（图片、文件、语音消息）：一条没有文字的消息不能让同一事件里的其他消息一起被拒收（§9.2）。
	for i, m := range ev.Items {
		for j, a := range m.Attachments {
			if strings.TrimSpace(a.Kind) == "" {
				return fmt.Errorf("bad field: items[%d].attachments[%d].kind is empty", i, j)
			}
		}
	}
	if err := validateTimes(ev); err != nil {
		return err
	}
	return validateRaw(ev)
}

// validateTimes 校验统一时间字段：只认 YYYY-MM-DD 与 RFC3339；有 ends_at 必须有 starts_at 且不早于它；
// 标为全天时起止都只到日。格式不合的事件整行拒收，与 metrics、items 同一处置。
func validateTimes(ev parsedEvent) error {
	parse := func(name, s string) (domain.EventTime, error) {
		t, ok := domain.ParseEventTime(s)
		if !ok {
			return t, fmt.Errorf("bad field: %s must be YYYY-MM-DD or RFC3339, got %q", name, s)
		}
		return t, nil
	}
	var due, start, end domain.EventTime
	var hasStart, hasEnd bool
	for _, f := range []struct {
		name string
		s    string
		dst  *domain.EventTime
	}{{"due_at", ev.DueAt, &due}, {"starts_at", ev.StartsAt, &start}, {"ends_at", ev.EndsAt, &end}} {
		if strings.TrimSpace(f.s) == "" {
			continue
		}
		t, err := parse(f.name, f.s)
		if err != nil {
			return err
		}
		*f.dst = t
		switch f.name {
		case "starts_at":
			hasStart = true
		case "ends_at":
			hasEnd = true
		}
	}
	switch {
	case hasEnd && !hasStart:
		return fmt.Errorf("bad field: ends_at requires starts_at")
	case hasEnd && end.At.Before(start.At):
		return fmt.Errorf("bad field: ends_at must not be before starts_at")
	case ev.AllDay && !hasStart:
		return fmt.Errorf("bad field: all_day requires starts_at")
	case ev.AllDay && (!start.DateOnly || (hasEnd && !end.DateOnly)):
		return fmt.Errorf("bad field: all_day requires date-only starts_at and ends_at")
	}
	return nil
}
