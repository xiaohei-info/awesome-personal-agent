package domain

import (
	"path"
	"strings"
)

// PathMatch reports whether file matches pattern (the paths of the small-change rule and the release train, §6.5):
// segments separated by /, each matched as path.Match does, and a ** segment matches any number of segments. A pattern
// without a slash matches the file name at any depth (*.md). Case-sensitive.
func PathMatch(pattern, file string) bool {
	pattern, file = strings.Trim(pattern, "/"), strings.TrimPrefix(file, "/")
	if !strings.Contains(pattern, "/") && pattern != "**" {
		ok, _ := path.Match(pattern, path.Base(file))
		return ok
	}
	return matchSegs(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchSegs(ps, fs []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			for i := 0; i <= len(fs); i++ {
				if matchSegs(ps[1:], fs[i:]) {
					return true
				}
			}
			return false
		}
		if len(fs) == 0 {
			return false
		}
		if ok, _ := path.Match(ps[0], fs[0]); !ok {
			return false
		}
		ps, fs = ps[1:], fs[1:]
	}
	return len(fs) == 0
}

// ValidPathPattern reports whether pattern is a usable path pattern (non-empty, well-formed for path.Match).
func ValidPathPattern(pattern string) bool {
	p := strings.Trim(strings.TrimSpace(pattern), "/")
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}
