package domain

import "testing"

func TestValidBranch(t *testing.T) {
	for _, s := range []string{"main", "feature/constellation", "temp/ai-4c2b41ec", "fix#1", "a=b", "分支"} {
		if !ValidBranch(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", "-x", "a b", "a\nb", "a..b", "/a", "a/", "a//b", "a/.b", "a.lock", "a.", "@", "a@{1}", "a:b", "a*", `a\b`} {
		if ValidBranch(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
