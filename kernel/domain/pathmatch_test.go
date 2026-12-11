package domain

import "testing"

func TestPathMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, file string
		want          bool
	}{
		{"web/**", "web/src/app/x.ts", true},
		{"web/**", "website/x", false},
		{"kernel/**", "kernel/a.go", true},
		{"*.md", "docs/deep/README.md", true},
		{"*.md", "docs/a.go", false},
		{"kernel/*/orders.go", "kernel/x/orders.go", true},
		{"kernel/*/orders.go", "kernel/x/y/orders.go", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"Docs/**", "docs/a.md", false},
	} {
		if got := PathMatch(c.pattern, c.file); got != c.want {
			t.Errorf("PathMatch(%q, %q) = %v, want %v", c.pattern, c.file, got, c.want)
		}
	}
	if ValidPathPattern("a/[") || ValidPathPattern(" ") || !ValidPathPattern("web/**") {
		t.Error("ValidPathPattern")
	}
}
