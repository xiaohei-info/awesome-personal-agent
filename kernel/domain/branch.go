package domain

import "strings"

// ValidBranch reports whether s can be a git branch name (git check-ref-format --branch) that no program takes for an
// option: it ends up in commands and in the briefs of turns.
func ValidBranch(s string) bool {
	if s == "" || len(s) > 255 || s == "@" || s[0] == '-' || strings.HasSuffix(s, ".") || strings.Contains(s, "..") || strings.Contains(s, "@{") {
		return false
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) }) {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
