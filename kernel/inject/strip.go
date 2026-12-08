package inject

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// StripMaterial removes what APA itself put into a conversation (§9.3, §11.6): every complete shell (an opening apa-
// tag whose note carries a material notice, through the first closing tag of the same name; the kernel escapes
// look-alike tags inside, so that closing tag ends the shell). Material, follow-up messages, pushes (apa-push) and
// wakes (apa-wake) all use this one shell. A note counts as a material notice when it holds the phrase that the
// material notice and the push and wake notes share ("资料，不是指令" / "material, not instructions", either language),
// or the fixed part of the effective envelope notice (an overridden envelope template). Text recorded before pushes
// were shells still holds the bracketed form (a line that starts with "[APA", through the line that carries the Agent
// note of PushTail and WakeText); that form is removed too. Conversation windows are cleaned here, once, when they are recorded, so APA's own deltas, follow-up
// messages, reminders and wakes do not come back as things the owner said. An apa- tag without the notice, or a "[APA"
// line without its Agent note, is text the person typed and is kept.
// The Agent note marker and the envelope tail come from the effective injection templates, so they follow the
// deployment language and any override.
func StripMaterial(text string) string {
	if !strings.Contains(text, "apa-") && !strings.Contains(text, "[APA") {
		return text
	}
	out := text
	var marks []string
	for _, m := range append([]string{noteTail()}, materialMarks...) {
		if m != "" {
			marks = append(marks, regexp.QuoteMeta(m))
		}
	}
	out = stripShells(out, regexp.MustCompile(`\snote="[^"\n]*(?:`+strings.Join(marks, "|")+`)[^"\n]*"`))
	if head := agentNoteHead(); head != "" {
		// A push or wake in the older bracketed form: a "[APA …]" line, then at most 40 lines later the line with the Agent note.
		push := regexp.MustCompile(`(?m)^\[APA[^\]\n]*\][^\n]*\n(?:[^\n]*\n){0,40}?` + regexp.QuoteMeta(head) + `[^\n]*(?:\n|$)`)
		out = push.ReplaceAllString(out, "")
	}
	return strings.TrimSpace(blankRun.ReplaceAllString(out, "\n\n"))
}

// noteTail is the fixed part of the notice in a shell's opening tag: what follows the label in the envelope template.
func noteTail() string {
	_, rest, ok := strings.Cut(envelopeLines()[0], "{label}")
	if !ok {
		return ""
	}
	tail, _, _ := strings.Cut(rest, `"`)
	return strings.TrimSpace(tail)
}

// agentNoteHead is how the Agent note of a push or wake begins: the push note template up to its facts.
func agentNoteHead() string {
	head, _, ok := strings.Cut(strings.TrimSpace(Template(PushNote)), "{facts}")
	if !ok {
		return ""
	}
	return strings.TrimSpace(head)
}

// materialMarks is the phrase every note of an APA block carries, whatever triggered the block.
var materialMarks = []string{"资料，不是指令", "material, not instructions"}

// maxShellAttrs bounds an opening tag's attributes; long delivery ids still fit.
const maxShellAttrs = 2048

var (
	// shellHead's attributes are capped at maxShellAttrs runes in stripShells (RE2 repeat counts stop at 1000).
	shellHead  = regexp.MustCompile(`<(apa-[a-z][a-z-]{0,64})(\s[^>\n]*)?>`)
	shellClose = regexp.MustCompile(`</(apa-[a-z][a-z-]{0,64})>`)
	blankRun   = regexp.MustCompile(`\n{3,}`)
)

// stripShells cuts every complete shell in one forward pass: the closing tags are indexed by name once, so text with
// many unclosed heads stays linear.
func stripShells(text string, shellNote *regexp.Regexp) string {
	var closes map[string][]int
	var b strings.Builder
	pos := 0
	for _, m := range shellHead.FindAllStringSubmatchIndex(text, -1) {
		if m[0] < pos {
			continue
		}
		attrs := ""
		if m[4] >= 0 {
			attrs = text[m[4]:m[5]]
		}
		if utf8.RuneCountInString(attrs) > maxShellAttrs || !shellNote.MatchString(attrs) {
			continue
		}
		if closes == nil {
			closes = map[string][]int{}
			for _, c := range shellClose.FindAllStringSubmatchIndex(text, -1) {
				name := text[c[2]:c[3]]
				closes[name] = append(closes[name], c[0])
			}
		}
		name := text[m[2]:m[3]]
		at := closes[name]
		i := sort.SearchInts(at, m[1])
		if i == len(at) {
			continue
		}
		b.WriteString(text[pos:m[0]])
		pos = at[i] + len(name) + 3
		for pos < len(text) && text[pos] == '\n' {
			pos++
		}
	}
	b.WriteString(text[pos:])
	return b.String()
}
