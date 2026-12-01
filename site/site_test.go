// Package site holds the static product homepage; this test keeps it self-contained and its two languages in step.
package site

import (
	"os"
	"regexp"
	"testing"
)

func TestHomepage(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)

	// Every translatable key used in the markup has a Chinese entry, and no entry is orphaned.
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`data-i18n(?:-alt|-aria|-href)?="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		used[m[1]] = true
	}
	zh := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([A-Za-z0-9]+(?:\.[A-Za-z0-9]+)?)": "`).FindAllStringSubmatch(page, -1) {
		zh[m[1]] = true
	}
	for k := range used {
		if !zh[k] {
			t.Errorf("key %q has no Chinese text", k)
		}
	}
	for k := range zh {
		if !used[k] {
			t.Errorf("Chinese text %q is not used", k)
		}
	}

	// No third-party scripts, styles, fonts or images: the page loads nothing but its own files.
	if m := regexp.MustCompile(`(?i)<(?:script|img|link|iframe)\b[^>]*\b(?:src|href)="(?:https?:)?//[^"]*"`).FindString(page); m != "" {
		t.Errorf("external resource: %s", m)
	}
	if m := regexp.MustCompile(`(?i)url\((?:'|")?(?:https?:)?//`).FindString(page); m != "" {
		t.Errorf("external resource in CSS: %s", m)
	}

	for _, m := range regexp.MustCompile(`src="(assets/[^"]+)"`).FindAllStringSubmatch(page, -1) {
		if _, err := os.Stat(m[1]); err != nil {
			t.Errorf("missing asset %s", m[1])
		}
	}
}
